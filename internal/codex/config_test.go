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
	state := &vault.CodexState{Home: dir, Model: "relay-model", Mode: "both", Gateway: "https://relay.example/v1"}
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
	if doc["model"] != "existing" || doc["model_provider"] != nil || providerIn(doc, "clirelay") != nil {
		t.Fatalf("unexpected restored config: %#v", doc)
	}
}

func TestCLIProfileIsIsolatedAndRestoreRefusesUserEdits(t *testing.T) {
	state := &vault.CodexState{Home: t.TempDir(), Model: "relay-model", Mode: "cli", Gateway: "https://relay.example/v1"}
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

func TestMigrateDesktopRegistrationAndChangeModes(t *testing.T) {
	dir := t.TempDir()
	old := &vault.CodexState{Home: dir, ProviderID: "clirelay-companion", Gateway: "https://relay.example/v1", Model: "v1", Mode: "desktop"}
	const defaults = "model = 'existing'\nmodel_provider = 'other'\n"
	if err := os.WriteFile(path(old), append([]byte(defaults), block(old)...), 0600); err != nil {
		t.Fatal(err)
	}
	if Status(old) == nil {
		t.Fatal("inactive legacy desktop registration reported as active")
	}
	for _, mode := range []string{"desktop", "both", "cli", "both", "desktop"} {
		next := &vault.CodexState{Home: dir, Gateway: "https://relay.example/v1", Model: "latest", Mode: mode, Profile: "my-profile"}
		changes, err := Prepare(old, next)
		if err != nil {
			t.Fatal(err)
		}
		if err := changes.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := Status(next); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		doc, err := document(raw)
		if err != nil {
			t.Fatal(err)
		}
		if mode == "cli" {
			if doc["model"] != "existing" || doc["model_provider"] != "other" {
				t.Fatal("CLI mode changed the defaults")
			}
		} else if doc["model"] != "latest" || doc["model_provider"] != "my-profile" ||
			providerIn(doc, "clirelay-companion") != nil ||
			providerIn(doc, "my-profile").(map[string]any)["name"] != "my-profile" ||
			providerIn(doc, "my-profile").(map[string]any)["base_url"] != "https://relay.example/v1/" {
			t.Fatalf("desktop defaults or URL missing: %s", raw)
		}
		if _, err := os.Stat(profilePath(next)); (mode == "desktop") != os.IsNotExist(err) {
			t.Fatalf("unexpected profile in %s: %v", mode, err)
		}
		old = next
	}
	if err := Apply(old, true); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path(old))
	if err != nil || string(raw) != defaults {
		t.Fatalf("incorrect restore: %q %v", raw, err)
	}
}

func TestProfileNames(t *testing.T) {
	if Profile(nil) != "clirelay" {
		t.Fatal("invalid profile default")
	}
	for _, name := range []string{"", "openai", "ollama", "../other", "x.y", "a/b", "a\\b", "a b"} {
		if ValidateProfile(name) == nil {
			t.Fatalf("invalid profile %q accepted", name)
		}
	}
}

func TestReconfigureLegacyProfileWithManualURLFix(t *testing.T) {
	old := &vault.CodexState{Home: t.TempDir(), Mode: "cli", ProviderID: "clirelay-companion", Gateway: "https://relay.example/v1", Model: "old"}
	fixed := *old
	fixed.Gateway += "/"
	if err := os.WriteFile(path(old), profile(&fixed), 0600); err != nil {
		t.Fatal(err)
	}
	next := &vault.CodexState{Home: old.Home, Mode: "desktop", Profile: ProfileName, Gateway: fixed.Gateway, Model: "new"}
	changes, err := Prepare(old, next)
	if err != nil {
		t.Fatal(err)
	}
	if err := changes.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := Status(next); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path(old)); !os.IsNotExist(err) {
		t.Fatal("previous CLI profile remained after switching to desktop")
	}
}

func TestReconfigurePreservesDesktopSelectionForRestore(t *testing.T) {
	first := &vault.CodexState{Home: t.TempDir(), Gateway: "https://relay.example/v1", Mode: "desktop", Model: "original"}
	if err := Apply(first, false); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path(first))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path(first), bytes.Replace(raw, []byte("original"), []byte("chosen-in-desktop"), 1), 0600); err != nil {
		t.Fatal(err)
	}
	second := *first
	second.Model = "latest"
	changes, err := Prepare(first, &second)
	if err != nil {
		t.Fatal(err)
	}
	if err := changes.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := Status(&second); err != nil {
		t.Fatal(err)
	}
	if err := Apply(&second, true); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(path(first))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := document(raw)
	if err != nil || doc["model"] != "chosen-in-desktop" || doc["model_provider"] != nil {
		t.Fatal("restore lost a user selection")
	}
}

func TestSharedNameMigratesExistingProfileAndProvider(t *testing.T) {
	for _, name := range []string{"clirelay", "team", "clirelay-companion"} {
		t.Run(name, func(t *testing.T) {
			old := &vault.CodexState{
				Home: t.TempDir(), Mode: "both", ActiveDefaults: true, Profile: name,
				ProviderID: "clirelay-companion", Model: "model", Gateway: "https://relay.example/v1/",
			}
			legacy := "model = 'model'\nmodel_provider = 'clirelay-companion'\n"
			if err := os.WriteFile(profilePath(old), []byte(legacy), 0600); err != nil {
				t.Fatal(err)
			}
			base := append([]byte(legacy), block(old)...)
			if !bytes.Contains(base, []byte("CLIRelay Companion")) {
				t.Fatal("legacy display name missing")
			}
			if err := os.WriteFile(path(old), base, 0600); err != nil {
				t.Fatal(err)
			}
			if err := Status(old); err != nil {
				t.Fatal(err)
			}
			next := *old
			if name == "clirelay" {
				next.Profile = ""
			}
			changes, err := Prepare(old, &next)
			if err != nil {
				t.Fatal(err)
			}
			if err := changes.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := Status(&next); err != nil {
				t.Fatal(err)
			}
			for _, file := range []string{"config.toml", name + ".config.toml"} {
				raw, err := os.ReadFile(filepath.Join(old.Home, file))
				if err != nil {
					t.Fatal(err)
				}
				doc, err := document(raw)
				if err != nil || doc["model_provider"] != name {
					t.Fatalf("unexpected selector in %s: %s, %v", file, raw, err)
				}
				if file == "config.toml" {
					provider, _ := providerIn(doc, name).(map[string]any)
					if provider["name"] != name || bytes.Contains(raw, []byte("CLIRelay Companion")) {
						t.Fatalf("unexpected provider: %s", raw)
					}
				}
			}
			if err := Apply(&next, true); err != nil {
				t.Fatal(err)
			}
		})
	}
}
