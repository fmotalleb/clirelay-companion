package codex

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fmotalleb/clirelay-companion/internal/vault"
)

func TestSharedConfigRestoresAndPreservesOtherSettings(t *testing.T) {
	dir := t.TempDir()
	state := &vault.CodexState{Home: dir, ProviderID: ProviderID, Model: "relay-model", Mode: "both", Gateway: "https://relay.example/v1"}
	config := filepath.Join(dir, "config.toml")
	const original = "# My defaults\nmodel = 'existing' # selected previously\n[model_providers]\n\n[model_providers.other]\nbase_url = 'https://other.example'\n"
	if err := os.WriteFile(config, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Plan(state); err != nil {
		t.Fatal(err)
	}
	if err := Apply(state, false); err != nil {
		t.Fatal(err)
	}
	if err := Status(state); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(config, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("\n[example]\nvalue = 42 # user edit\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(state, true); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte("[model_providers.other]\nbase_url = 'https://other.example'")) ||
		!bytes.Contains(raw, []byte("# selected previously")) || !bytes.Contains(raw, []byte("# user edit")) {
		t.Fatalf("user settings or comments lost:\n%s", raw)
	}
	doc, err := document(raw)
	if err != nil {
		t.Fatal(err)
	}
	if doc["model"] != "existing" || doc["model_provider"] != nil || providerIn(doc, ProviderID) != nil {
		t.Fatalf("unexpected restored config: %#v", doc)
	}
}

func TestCLIProfileIsIsolatedAndRestoreRefusesUserEdits(t *testing.T) {
	state := &vault.CodexState{Home: t.TempDir(), ProviderID: ProviderID, Model: "relay-model", Mode: "cli", Gateway: "https://relay.example/v1"}
	config := filepath.Join(state.Home, "config.toml")
	before := []byte("model = 'original'\n")
	if err := os.WriteFile(config, before, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Plan(state); err != nil {
		t.Fatal(err)
	}
	if err := Apply(state, false); err != nil {
		t.Fatal(err)
	}
	if err := Status(state); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(config)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("base config changed")
	}
	raw, err := os.ReadFile(path(state))
	if err != nil {
		t.Fatal(err)
	}
	modified := strings.Replace(string(raw), "relay-model", "different-model", 1)
	if err := os.WriteFile(path(state), []byte(modified), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Apply(state, true); err == nil {
		t.Fatal("restore overwrote a user-edited profile")
	}
	if err := os.WriteFile(path(state), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Apply(state, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path(state)); !os.IsNotExist(err) {
		t.Fatalf("profile still exists: %v", err)
	}
}
