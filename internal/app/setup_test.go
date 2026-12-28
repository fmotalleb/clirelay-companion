package app

import (
	"bufio"
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
)

func TestInteractiveSetupDefaults(t *testing.T) {
	var output bytes.Buffer
	app := application{reader: bufio.NewReader(strings.NewReader("\n\n\n\n\n\n")), err: &output}
	o := setupOptions{conf: vault.Config{Monitor: true, Threshold: vault.DefaultThreshold}}
	o.defaults(nil, nil)
	if err := app.promptChoices(&o, nil, false); err != nil {
		t.Fatal(err)
	}
	if !o.CLI || !o.Desktop || !o.Service || !o.conf.Monitor || o.conf.Threshold != 15 || strings.Count(output.String(), "[Y/n]") != 4 {
		t.Fatalf("unexpected first-run choices: %s", output.String())
	}
	app.environment = func(context.Context, string, string) error { return platform.ErrEnvironmentExists }
	action, err := app.environmentAction(context.Background(), nil, "example", codexOptions{fromSetup: true}, true)
	if err != nil || action != "replace" || !strings.Contains(output.String(), "Replace") {
		t.Fatalf("expected setup to ask before replacing the key: %s %v", output.String(), err)
	}
}

func TestRepeatSetupPrompts(t *testing.T) {
	saved := &vault.Data{
		Config: vault.Config{Portal: "https://relay.example", Username: "alice", Port: 12345, Threshold: 22.5},
		Setup:  &vault.SetupPreferences{Desktop: true},
	}
	var output bytes.Buffer
	app := application{reader: bufio.NewReader(strings.NewReader("\n\n\n\n\n\n\n")), err: &output}
	o := setupOptions{conf: vault.Config{Monitor: true, Threshold: 15}}
	o.defaults(saved, nil)
	if err := app.promptAccount(&o, nil); err != nil {
		t.Fatal(err)
	}
	if err := app.promptChoices(&o, nil, false); err != nil {
		t.Fatal(err)
	}
	if o.conf != saved.Config || o.SetupPreferences != *saved.Setup {
		t.Fatal("blank answers did not preserve saved choices")
	}
	for _, want := range []string{"[https://relay.example]", "[alice]", "CLI? [y/N]", "desktop? [Y/n]", "login? [y/N]", "monitoring? [y/N]", "[22.5]"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing %q in %s", want, output.String())
		}
	}

	given := map[string]bool{"portal": true, "codex-desktop": true, "monitor": true, "port": true}
	o = setupOptions{conf: vault.Config{Portal: "https://new.example", Port: 54321, Monitor: true}}
	o.defaults(saved, given)
	app.reader = bufio.NewReader(strings.NewReader("bob\ny\ny\n10\n"))
	if err := app.promptAccount(&o, given); err != nil {
		t.Fatal(err)
	}
	if err := app.promptChoices(&o, given, false); err != nil {
		t.Fatal(err)
	}
	if o.conf.Portal != "https://new.example" || o.conf.Username != "bob" || o.conf.Port != 54321 ||
		!o.CLI || o.Desktop || !o.Service || !o.conf.Monitor || o.conf.Threshold != 10 {
		t.Fatal("explicit flags or new answers lost")
	}
}
