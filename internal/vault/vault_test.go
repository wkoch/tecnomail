package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tecnomail/internal/triage"
)

func TestEncryptedStoreRequiresPasswordAfterRestart(t *testing.T) {
	dir := t.TempDir()
	const password = "senha longa do painel"
	const marker = "senha IMAP e mensagem de teste em texto claro"
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Setup(password); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *triage.State) error {
		s.Secret = marker
		s.Ingest([]triage.Message{{UID: 4, Body: marker}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := Reset(dir); err == nil {
		t.Fatal("reset permitted with the vault running")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(marker)) || bytes.Contains(raw, []byte(password)) {
		t.Fatal("the SQLite file contains plaintext")
	}
	store, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Snapshot(); !errors.Is(err, ErrLocked) {
		t.Fatalf("expected locked vault, got %v", err)
	}
	if err := store.Unlock("senha errada, mas longa"); !errors.Is(err, ErrLogin) {
		t.Fatalf("wrong password check: %v", err)
	}
	if err := store.Unlock(password); err != nil {
		t.Fatal(err)
	}
	s, err := store.Snapshot()
	if err != nil || s.Secret != marker || len(s.Items) != 1 {
		t.Fatalf("encrypted state did not survive restart: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Reset(dir); err != nil {
		t.Fatal(err)
	}
	store, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if initialized, err := store.Initialized(); err != nil || initialized {
		t.Fatalf("reset did not clear initialization: %v", err)
	}
}

func TestCiphertextModificationFailsAuthentication(t *testing.T) {
	key := randBytes(32)
	payload, err := encode(key, triage.NewState())
	if err != nil {
		t.Fatal(err)
	}
	payload[len(payload)-1] ^= 1
	if _, err := decrypt(key, payload); err == nil {
		t.Fatal("modified ciphertext accepted")
	}
}

func TestV1VaultUpgradePreservesDataAndProtectsJournal(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const password = "sintetica antiga longa"
	salt := randBytes(16)
	key := derive(password, salt)
	defer clear(key)
	aead := encryption(key)
	nonce := randBytes(aead.NonceSize())
	payload := aead.Seal(nonce, nonce, []byte(`{"Login":"original@example.org","Secret":"synthetic","Items":{},"Cursors":{},"Rules":{}}`), []byte(legacyAAD))
	if _, err := store.db.Exec("INSERT INTO vault VALUES(1,?,?)", salt, payload); err != nil {
		t.Fatal(err)
	}
	if err := store.Unlock(password); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *triage.State) error {
		if s.Login != "original@example.org" || s.RemoteWrites {
			t.Fatal("invalid data after upgrade")
		}
		s.MailOperations = map[string]triage.MailOperation{"pending": {ID: "pending", Status: triage.MailUncertain}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRow("SELECT payload FROM vault WHERE id=1").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if _, err := aead.Open(nil, payload[:aead.NonceSize()], payload[aead.NonceSize():], []byte(legacyAAD)); err == nil {
		t.Fatal("obsolete app could access and drop the new journal")
	}
}

func TestVaultV2JournalCanBeDecoded(t *testing.T) {
	key := randBytes(32)
	aead := encryption(key)
	nonce := randBytes(aead.NonceSize())
	data := []byte(`{"MailOperations":{"example":{"ID":"example","Status":"uncertain"}}}`)
	payload := aead.Seal(nonce, nonce, data, []byte(priorAAD))
	got, err := decrypt(key, payload)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("could not read the 0.2 vault: %v", err)
	}
}

func TestRejectedUpdateLeavesEncryptedStateIntact(t *testing.T) {
	store, err := Demo(triage.NewState())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rejected := errors.New("synthetic rollback")
	if err := store.Update(func(state *triage.State) error {
		state.Secret = "never persist this"
		state.Items["invalid"] = triage.Item{}
		return rejected
	}); !errors.Is(err, rejected) {
		t.Fatalf("callback error was lost: %v", err)
	}
	state, err := store.Snapshot()
	if err != nil || state.Secret != "" || len(state.Items) != 0 {
		t.Fatalf("a rejected transaction was saved: %v", err)
	}
}
