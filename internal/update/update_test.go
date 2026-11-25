package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type release struct {
	manifest  []byte
	signature []byte
	binary    []byte
}

func publish(t *testing.T, key ed25519.PrivateKey, version, product string, binary []byte) *release {
	t.Helper()
	sum := sha256.Sum256(binary)
	data, err := json.Marshal(Manifest{Product: product, Version: version, Assets: map[string]Asset{
		"tecnomail-test": {Size: int64(len(binary)), SHA256: hex.EncodeToString(sum[:])}}})
	if err != nil {
		t.Fatal(err)
	}
	return &release{manifest: data, binary: binary,
		signature: []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, data)))}
}

// fixture serves *served and installs over a stand-in executable.
func fixture(t *testing.T, served **release, public ed25519.PublicKey) *Updater {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			http.Error(w, "Bad credentials", http.StatusUnauthorized)
			return
		}
		asset := r.Header.Get("Accept") == "application/octet-stream"
		switch {
		case r.URL.Path == "/releases/latest":
			// A hostile download address must be ignored.
			w.Write([]byte(`{"assets":[{"id":1,"name":"update.json","url":"https://example.org/steal"},` +
				`{"id":2,"name":"update.json.sig"},{"id":3,"name":"tecnomail-test"}]}`))
		case asset && r.URL.Path == "/releases/assets/1":
			w.Write((*served).manifest)
		case asset && r.URL.Path == "/releases/assets/2":
			w.Write((*served).signature)
		case asset && r.URL.Path == "/releases/assets/3":
			w.Write((*served).binary)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	target := filepath.Join(t.TempDir(), "tecnomail")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Updater{current: "1.1.9", base: server.URL, token: "test-token", key: public, client: server.Client(),
		target: target, asset: "tecnomail-test", restart: make(chan struct{}, 1),
		probe: func(context.Context, string) (string, error) { return "1.2.0", nil }}
}

func contents(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// onlyTargets fails if a download was left beside the executable.
func onlyTargets(t *testing.T, u *Updater, want int) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(u.target))
	if err != nil || len(entries) != want {
		t.Fatalf("program folder holds %v, want %d files (%v)", entries, want, err)
	}
}

func TestInstallsSignedNewerRelease(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(nil)
	served := publish(t, private, "1.2.0", "tecnomail", []byte("new binary"))
	u := fixture(t, &served, public)
	ctx := context.Background()
	if err := u.Install(ctx); err == nil {
		t.Fatal("installed before any check")
	}
	if got, err := u.Check(ctx); err != nil || got != "1.2.0" || u.Available() != "1.2.0" {
		t.Fatalf("check: %q, %v", got, err)
	}
	if err := u.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if contents(t, u.target) != "new binary" || contents(t, u.target+oldSuffix) != "old" {
		t.Fatal("executable was not swapped keeping the previous one")
	}
	onlyTargets(t, u, 2)
	if u.Available() != "" || u.Install(ctx) == nil {
		t.Fatal("an installed version was offered again")
	}
	u.RequestRestart()
	u.RequestRestart()
	select {
	case <-u.Restart():
	case <-time.After(time.Second):
		t.Fatal("restart was not delivered")
	}
}

func TestRefusesUntrustedManifests(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(nil)
	_, stranger, _ := ed25519.GenerateKey(nil)
	tampered := publish(t, private, "1.2.0", "tecnomail", []byte("x"))
	tampered.manifest = []byte(strings.Replace(string(tampered.manifest), "1.2.0", "9.9.9", 1))
	huge := publish(t, private, "1.2.0", "tecnomail", []byte("x"))
	huge.manifest = make([]byte, maxManifest+1)
	for name, served := range map[string]*release{
		"foreign key":   publish(t, stranger, "1.2.0", "tecnomail", []byte("x")),
		"tampered":      tampered,
		"other product": publish(t, private, "1.2.0", "outro", []byte("x")),
		"bad version":   publish(t, private, "1.2", "tecnomail", []byte("x")),
		"oversized":     huge,
	} {
		u := fixture(t, &served, public)
		if got, err := u.Check(context.Background()); err == nil || got != "" || u.Available() != "" {
			t.Errorf("%s was accepted: %q", name, got)
		}
	}
	for _, version := range []string{"1.1.9", "1.0.0", "0.9.0"} {
		served := publish(t, private, version, "tecnomail", []byte("x"))
		u := fixture(t, &served, public)
		if got, err := u.Check(context.Background()); err != nil || got != "" {
			t.Errorf("%s offered over 1.1.9: %q, %v", version, got, err)
		}
	}
}

func TestFailedInstallKeepsCurrentExecutable(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(nil)
	for name, spoil := range map[string]func(*Updater, *release){
		"altered binary":   func(_ *Updater, r *release) { r.binary = []byte("evil binary") },
		"longer binary":    func(_ *Updater, r *release) { r.binary = append(r.binary, '!') },
		"missing platform": func(u *Updater, _ *release) { u.asset = "tecnomail-other" },
		"wrong version": func(u *Updater, _ *release) {
			u.probe = func(context.Context, string) (string, error) { return "1.1.9", nil }
		},
	} {
		served := publish(t, private, "1.2.0", "tecnomail", []byte("new binary"))
		u := fixture(t, &served, public)
		if _, err := u.Check(context.Background()); err != nil {
			t.Fatal(err)
		}
		spoil(u, served)
		if err := u.Install(context.Background()); err == nil {
			t.Errorf("%s was installed", name)
		}
		if contents(t, u.target) != "old" {
			t.Errorf("%s damaged the executable", name)
		}
		onlyTargets(t, u, 1)
	}
}

func TestRejectedTokenIsExplained(t *testing.T) {
	public, private, _ := ed25519.GenerateKey(nil)
	served := publish(t, private, "1.2.0", "tecnomail", []byte("x"))
	u := fixture(t, &served, public)
	u.token = "expired"
	if _, err := u.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "expirou") {
		t.Fatalf("unexpected result: %v", err)
	}
}

func TestSwapRollsBack(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "tecnomail")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := swap(filepath.Join(dir, "missing"), target); err == nil || contents(t, target) != "old" {
		t.Fatal("a failed swap did not restore the executable")
	}
}

func TestRedirectsStayOnGitHub(t *testing.T) {
	for address, allowed := range map[string]bool{
		"https://github.com/a/b":                         true,
		"https://api.github.com/repositories/1":          true,
		"https://release-assets.githubusercontent.com/x": true,
		"http://github.com/a/b":                          false,
		"https://githubusercontent.com.example.org/x":    false,
		"https://example.org/x":                          false,
	} {
		r := httptest.NewRequest("GET", address, nil)
		if got := checkRedirect(r, nil) == nil; got != allowed {
			t.Errorf("%s allowed=%v", address, got)
		}
	}
}

func TestDevelopmentBuildsAndKeys(t *testing.T) {
	if u, err := New(); err == nil || u != nil {
		t.Fatal("a development build offered to update itself")
	}
	public, _, _ := ed25519.GenerateKey(nil)
	encoded := base64.StdEncoding.EncodeToString(public)
	if got, err := ParsePublicKey("# comment\n\n" + encoded + "\n"); err != nil || !got.Equal(public) {
		t.Fatal(err)
	}
	for _, text := range []string{"", "# only", "abc"} {
		if _, err := ParsePublicKey(text); err == nil {
			t.Errorf("%q accepted as a key", text)
		}
	}
	if AssetName("windows", "amd64") != "tecnomail-windows-amd64.exe" || AssetName("linux", "amd64") != "tecnomail-linux-amd64" {
		t.Fatal("asset names changed; published releases would stop matching")
	}
}
