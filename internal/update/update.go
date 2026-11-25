// Package update replaces the running executable with a newer signed release.
//
// A release carries the binaries, a manifest (update.json) listing their sizes
// and SHA-256 digests, and an Ed25519 signature of that manifest. Nothing is
// installed unless the signature matches a public key compiled into the program.
package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// These are set by the release build through -ldflags -X. A "dev" build never
// updates itself.
var (
	Version    = "dev"
	Repository = "wkoch/tecnomail"
	// Token reads releases of a private repository. Anyone holding the binary
	// can extract it, so it must grant read-only access to that repository.
	Token = ""
)

//go:embed pubkey.txt
var publicKeyFile string

const (
	ManifestName  = "update.json"
	SignatureName = "update.json.sig"

	maxManifest  = 64 << 10
	maxRelease   = 1 << 20
	maxBinary    = 128 << 20
	oldSuffix    = ".old"
	checkTimeout = 6 * time.Second
	fetchTimeout = 3 * time.Minute
)

// Asset describes one published binary.
type Asset struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest is the signed description of a release.
type Manifest struct {
	Product string           `json:"product"`
	Version string           `json:"version"`
	Assets  map[string]Asset `json:"assets"`
}

// AssetName is the release file for a platform.
func AssetName(goos, goarch string) string {
	name := "tecnomail-" + goos + "-" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// ParsePublicKey reads a base64 Ed25519 public key, ignoring # comments.
func ParsePublicKey(text string) (ed25519.PublicKey, error) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, err := base64.StdEncoding.DecodeString(line)
		if err != nil || len(key) != ed25519.PublicKeySize {
			return nil, errors.New("chave pública de atualização inválida")
		}
		return key, nil
	}
	return nil, errors.New("chave pública de atualização ausente")
}

// Updater checks for and installs releases. Its methods are safe for
// concurrent use.
type Updater struct {
	current string
	base    string
	token   string
	key     ed25519.PublicKey
	client  *http.Client
	target  string
	asset   string
	probe   func(context.Context, string) (string, error)

	installing sync.Mutex
	mu         sync.Mutex
	latest     *Manifest
	assets     map[string]int64
	installed  bool
	restart    chan struct{}
}

// New returns the updater for this build, or an error explaining why this build
// cannot update itself.
func New() (*Updater, error) {
	if _, ok := parseVersion(Version); !ok {
		return nil, errors.New("versão de desenvolvimento não se atualiza")
	}
	key, err := ParsePublicKey(publicKeyFile)
	if err != nil {
		return nil, err
	}
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "linux" && runtime.GOOS != "windows") {
		return nil, errors.New("não há atualização publicada para esta plataforma")
	}
	target, err := Executable()
	if err != nil {
		return nil, err
	}
	return &Updater{current: Version, base: "https://api.github.com/repos/" + Repository, token: Token,
		key: key, client: &http.Client{CheckRedirect: checkRedirect}, target: target,
		asset: AssetName(runtime.GOOS, runtime.GOARCH), probe: probeVersion,
		restart: make(chan struct{}, 1)}, nil
}

// Executable is the file that an update replaces, with symlinks resolved.
func Executable() (string, error) {
	path, err := os.Executable()
	if err == nil {
		path, err = filepath.EvalSymlinks(path)
	}
	if err != nil {
		return "", errors.New("não foi possível localizar o executável")
	}
	// After a swap Linux may report the previous file name.
	return strings.TrimSuffix(path, oldSuffix), nil
}

func checkRedirect(next *http.Request, via []*http.Request) error {
	host := next.URL.Hostname()
	if len(via) >= 5 || next.URL.Scheme != "https" ||
		(host != "github.com" && host != "api.github.com" && !strings.HasSuffix(host, ".githubusercontent.com")) {
		return errors.New("redirecionamento de atualização recusado")
	}
	return nil
}

// Current is the running version.
func (u *Updater) Current() string { return u.current }

// Available is the newer version found by the last check, or "".
func (u *Updater) Available() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.latest == nil || u.installed {
		return ""
	}
	return u.latest.Version
}

// Restart delivers one value after an installed update asks for a new process.
func (u *Updater) Restart() <-chan struct{} { return u.restart }

// RequestRestart asks the application to shut down and start the new binary.
func (u *Updater) RequestRestart() {
	select {
	case u.restart <- struct{}{}:
	default:
	}
}

// Check fetches and verifies the latest manifest. It returns the newer version,
// or "" when this one is current.
func (u *Updater) Check(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	assets, err := u.release(ctx)
	if err != nil {
		return "", err
	}
	data, err := u.download(ctx, assets, ManifestName, maxManifest)
	if err != nil {
		return "", err
	}
	signature, err := u.download(ctx, assets, SignatureName, 1<<10)
	if err != nil {
		return "", err
	}
	manifest, err := u.verify(data, signature)
	if err != nil {
		return "", err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !newer(manifest.Version, u.current) {
		u.latest = nil
		return "", nil
	}
	u.latest, u.assets = manifest, assets
	return manifest.Version, nil
}

// release maps the file names of the latest release to their asset IDs.
func (u *Updater) release(ctx context.Context) (map[string]int64, error) {
	body, err := u.open(ctx, u.base+"/releases/latest", "application/vnd.github+json")
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var latest struct {
		Assets []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(body, maxRelease)).Decode(&latest); err != nil {
		return nil, errors.New("resposta de atualização inválida")
	}
	assets := map[string]int64{}
	for _, asset := range latest.Assets {
		assets[asset.Name] = asset.ID
	}
	return assets, nil
}

// openAsset builds the address from the ID alone, so a response can never send
// the token to another server.
func (u *Updater) openAsset(ctx context.Context, assets map[string]int64, name string) (io.ReadCloser, error) {
	id, ok := assets[name]
	if !ok {
		return nil, fmt.Errorf("a versão publicada não traz o arquivo %s", name)
	}
	return u.open(ctx, u.base+"/releases/assets/"+strconv.FormatInt(id, 10), "application/octet-stream")
}

func (u *Updater) verify(data, signature []byte) (*Manifest, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(signature)))
	if err != nil || !ed25519.Verify(u.key, data, raw) {
		return nil, errors.New("a assinatura da atualização não confere")
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil || manifest.Product != "tecnomail" {
		return nil, errors.New("manifesto de atualização inválido")
	}
	if _, ok := parseVersion(manifest.Version); !ok {
		return nil, errors.New("manifesto de atualização inválido")
	}
	return &manifest, nil
}

// Install downloads the version found by Check and swaps it in place of the
// executable. The running process keeps the old code until it restarts.
func (u *Updater) Install(ctx context.Context) error {
	if !u.installing.TryLock() {
		return errors.New("uma atualização já está em andamento")
	}
	defer u.installing.Unlock()
	u.mu.Lock()
	manifest, assets, installed := u.latest, u.assets, u.installed
	u.mu.Unlock()
	if manifest == nil || installed {
		return errors.New("não há atualização para instalar")
	}
	asset, ok := manifest.Assets[u.asset]
	digest, err := hex.DecodeString(asset.SHA256)
	if !ok || err != nil || len(digest) != sha256.Size || asset.Size <= 0 || asset.Size > maxBinary {
		return errors.New("a versão publicada não traz um arquivo válido para este sistema")
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	// The temporary file lives beside the target so the final rename is atomic.
	pattern := ".tecnomail-update-*" + filepath.Ext(u.asset)
	file, err := os.CreateTemp(filepath.Dir(u.target), pattern)
	if err != nil {
		return errors.New("sem permissão para gravar na pasta do programa")
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	defer file.Close()

	body, err := u.openAsset(ctx, assets, u.asset)
	if err != nil {
		return err
	}
	defer body.Close()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(body, asset.Size+1))
	if err != nil {
		return errors.New("o download da atualização foi interrompido")
	}
	if size != asset.Size || hex.EncodeToString(hash.Sum(nil)) != hex.EncodeToString(digest) {
		return errors.New("o arquivo baixado não confere com o manifesto assinado")
	}
	if err := errors.Join(file.Chmod(0o755), file.Sync(), file.Close()); err != nil {
		return errors.New("não foi possível gravar a atualização")
	}
	if got, err := u.probe(ctx, temporary); err != nil || got != manifest.Version {
		return errors.New("o novo executável não passou na verificação de partida")
	}
	if err := swap(temporary, u.target); err != nil {
		return err
	}
	u.mu.Lock()
	u.installed = true
	u.mu.Unlock()
	return nil
}

// swap moves the current executable aside, which Windows allows even while it
// runs, and puts the new one in its place.
func swap(fresh, target string) error {
	previous := target + oldSuffix
	os.Remove(previous)
	if err := os.Rename(target, previous); err != nil {
		return errors.New("não foi possível substituir o executável")
	}
	if err := os.Rename(fresh, target); err != nil {
		if os.Rename(previous, target) != nil {
			return fmt.Errorf("a troca falhou. Renomeie %s para recuperar o programa", previous)
		}
		return errors.New("não foi possível substituir o executável")
	}
	return nil
}

// Cleanup removes the executable left behind by an earlier update.
func Cleanup() {
	if target, err := Executable(); err == nil {
		os.Remove(target + oldSuffix)
	}
}

func probeVersion(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-version").Output()
	return strings.TrimSpace(string(out)), err
}

func (u *Updater) open(ctx context.Context, address, accept string) (io.ReadCloser, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errors.New("endereço de atualização inválido")
	}
	request.Header.Set("User-Agent", "tecnomail-update")
	request.Header.Set("Accept", accept)
	if u.token != "" {
		// net/http drops this header when GitHub redirects to its file host.
		request.Header.Set("Authorization", "Bearer "+u.token)
	}
	response, err := u.client.Do(request)
	if err != nil {
		return nil, errors.New("não foi possível consultar o servidor de atualizações")
	}
	if response.StatusCode == http.StatusOK {
		return response.Body, nil
	}
	response.Body.Close()
	switch response.StatusCode {
	case http.StatusUnauthorized:
		return nil, errors.New("o token de atualização foi recusado ou expirou")
	case http.StatusNotFound:
		return nil, errors.New("nenhuma versão publicada, ou o token não alcança o repositório")
	}
	return nil, fmt.Errorf("o servidor de atualizações respondeu %d", response.StatusCode)
}

func (u *Updater) download(ctx context.Context, assets map[string]int64, name string, limit int64) ([]byte, error) {
	body, err := u.openAsset(ctx, assets, name)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("resposta de atualização inválida")
	}
	return data, nil
}

// Watch checks periodically until ctx ends. Failures wait for the next round.
func (u *Updater) Watch(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		u.Check(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// parseVersion accepts exactly MAJOR.MINOR.PATCH.
func parseVersion(text string) (version [3]int, ok bool) {
	parts := strings.Split(text, ".")
	if len(parts) != 3 {
		return version, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || strconv.Itoa(n) != part {
			return version, false
		}
		version[i] = n
	}
	return version, true
}

func newer(candidate, current string) bool {
	a, okA := parseVersion(candidate)
	b, okB := parseVersion(current)
	if !okA || !okB {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}
