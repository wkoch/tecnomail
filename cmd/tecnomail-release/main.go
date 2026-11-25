// Command tecnomail-release creates the signing key and signs the manifest that
// installed copies of Tecnomail verify before updating themselves.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"tecnomail/internal/update"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("use: tecnomail-release keygen | sign")
	}
	configDir, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	keyPath := flags.String("key", filepath.Join(configDir, "tecnomail-release", "signing.key"), "chave privada de assinatura")
	public := flags.String("public", "internal/update/pubkey.txt", "chave pública embutida no programa")
	version := flags.String("version", "", "versão MAJOR.MINOR.PATCH")
	dir := flags.String("dir", "dist", "pasta com os binários")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	switch args[0] {
	case "keygen":
		return keygen(*keyPath, *public)
	case "sign":
		return sign(*keyPath, *public, *version, *dir)
	}
	return errors.New("use: tecnomail-release keygen | sign")
}

// keygen never overwrites a key: losing it strands every installed copy.
func keygen(keyPath, publicPath string) error {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("não foi possível criar %s (uma chave existente nunca é sobrescrita): %w", keyPath, err)
	}
	_, err = fmt.Fprintln(file, base64.StdEncoding.EncodeToString(private.Seed()))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	text := "# Chave pública Ed25519 das atualizações (base64).\n" + base64.StdEncoding.EncodeToString(public) + "\n"
	if err := os.WriteFile(publicPath, []byte(text), 0o644); err != nil {
		return err
	}
	fmt.Printf("Chave privada: %s (faça uma cópia segura e não a publique)\nChave pública: %s (inclua no commit)\n", keyPath, publicPath)
	return nil
}

func sign(keyPath, publicPath, version, dir string) error {
	if version == "" {
		return errors.New("informe -version")
	}
	encoded, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("chave de assinatura indisponível, gere com make signing-key: %w", err)
	}
	seed, err := base64.StdEncoding.DecodeString(string(trimNewline(encoded)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return errors.New("chave de assinatura inválida")
	}
	private := ed25519.NewKeyFromSeed(seed)
	text, err := os.ReadFile(publicPath)
	if err != nil {
		return err
	}
	public, err := update.ParsePublicKey(string(text))
	if err != nil {
		return err
	}
	if !public.Equal(private.Public()) {
		return errors.New("a chave privada não corresponde à chave pública embutida")
	}
	manifest := update.Manifest{Product: "tecnomail", Version: version, Assets: map[string]update.Asset{}}
	for _, goos := range []string{"linux", "windows"} {
		name := update.AssetName(goos, "amd64")
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		manifest.Assets[name] = update.Asset{Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(private, data)) + "\n"
	return errors.Join(
		os.WriteFile(filepath.Join(dir, update.ManifestName), data, 0o644),
		os.WriteFile(filepath.Join(dir, update.SignatureName), []byte(signature), 0o644))
}

func trimNewline(data []byte) []byte {
	for len(data) > 0 && (data[len(data)-1] == '\n' || data[len(data)-1] == '\r') {
		data = data[:len(data)-1]
	}
	return data
}
