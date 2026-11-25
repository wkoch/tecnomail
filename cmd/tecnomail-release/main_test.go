package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"tecnomail/internal/update"
)

func TestKeygenAndSign(t *testing.T) {
	dir := t.TempDir()
	key, public := filepath.Join(dir, "private", "signing.key"), filepath.Join(dir, "pubkey.txt")
	flags := []string{"-key", key, "-public", public, "-dir", dir}
	if err := run(append([]string{"keygen"}, flags...)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(key); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatal("private key is readable by others", err)
	}
	if run(append([]string{"keygen"}, flags...)) == nil {
		t.Fatal("an existing signing key was overwritten")
	}
	for _, goos := range []string{"linux", "windows"} {
		if err := os.WriteFile(filepath.Join(dir, update.AssetName(goos, "amd64")), []byte(goos), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(append([]string{"sign", "-version", "1.0.0"}, flags...)); err != nil {
		t.Fatal(err)
	}
	text, _ := os.ReadFile(public)
	parsed, err := update.ParsePublicKey(string(text))
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := os.ReadFile(filepath.Join(dir, update.ManifestName))
	signature, _ := os.ReadFile(filepath.Join(dir, update.SignatureName))
	raw, err := base64.StdEncoding.DecodeString(string(trimNewline(signature)))
	if err != nil || !ed25519.Verify(parsed, manifest, raw) {
		t.Fatal("signature does not verify with the published key", err)
	}
}
