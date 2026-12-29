package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fmotalleb/clirelay-companion/internal/platform"
)

func TestBareLaunch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("PATH", home)
	input, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()

	expectHelp := func(args ...string) {
		t.Helper()
		var out, stderr bytes.Buffer
		if code := Run(t.Context(), args, input, &out, &stderr); code != 0 || out.String() != usage || stderr.Len() != 0 {
			t.Fatalf("expected help for %q, got %d %q %q", args, code, out.String(), stderr.String())
		}
	}
	for _, help := range []string{"help", "-h", "--help"} {
		expectHelp(help)
	}

	// A non-terminal first launch must enter setup without reading secrets.
	t.Run("first launch", func(t *testing.T) {
		system, _ := platform.CommandPath(true)
		if _, err := os.Stat(system); err == nil {
			t.Skip("system installation is visible")
		}
		if err := os.WriteFile(filepath.Join(home, "cliagent"), []byte("unrelated program"), 0755); err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		if code := Run(t.Context(), nil, input, &out, &stderr); code == 0 || out.Len() != 0 || !strings.Contains(stderr.String(), "cliagent setup --non-interactive") {
			t.Fatalf("expected setup, got %d %q %q", code, out.String(), stderr.String())
		}
	})

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path, err := platform.CommandPath(false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, path); err != nil {
		t.Fatal(err)
	}
	// No vault or PATH entry is needed for an installed command to show help.
	expectHelp()
}
