package vault

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestVaultEncryptsAndDetectsWrongPassword(t *testing.T) {
	dir := t.TempDir()
	pass := []byte("a synthetic passphrase")
	store, err := Create(dir, Options{Passphrase: pass})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const token = "secret-synthetic-local-token"
	data := &Data{Config: Config{Portal: "https://test.example", Username: "test", Port: 18765, Threshold: 15}, Token: token}
	if err := store.Save(data); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "vault.json")
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(first, []byte(token)) {
		t.Fatal("token stored in plaintext")
	}
	if err := store.Save(data); err != nil {
		t.Fatal(err)
	}
	next, err := os.ReadFile(path)
	if err != nil || bytes.Equal(first, next) {
		t.Fatal("missing randomized encryption")
	}
	if wrong, _, err := Open(dir, []byte("the wrong passphrase")); err == nil {
		wrong.Close()
		t.Fatal("vault accepted an incorrect passphrase")
	}
	opened, actual, err := Open(dir, pass)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if actual.Token != token {
		t.Fatal("unexpected decrypted token")
	}
}
