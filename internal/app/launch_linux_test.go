package app

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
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

func TestBareLaunchUpgrade(t *testing.T) {
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	requests := 0
	http.DefaultTransport = releaseTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		if req.URL.Path != "/repos/fmotalleb/clirelay-companion/releases/latest" {
			t.Fatalf("unexpected request before confirmation: %s", req.URL)
		}
		body := `{"tag_name":"v2.0.0","assets":[{"name":"checksums.txt"},{"name":"cliagent_2.0.0_linux_amd64.tar.gz"},{"name":"cliagent_2.0.0_linux_arm64.tar.gz"}]}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})

	for _, running := range []string{"v1.0.0", "v1.5.0", ""} {
		var out, stderr bytes.Buffer
		a := application{out: &out, err: &stderr}
		plan := upgradePlan{dest: "installed", installed: "v1.5.0", target: running}
		if err := a.bareLaunch(t.Context(), plan); err != nil || out.String() != usage || stderr.Len() != 0 || requests != 0 {
			t.Fatalf("expected only help for %q, got %q %q %v", running, out.String(), stderr.String(), err)
		}
	}

	var out, stderr bytes.Buffer
	a := application{out: &out, err: &stderr, reader: bufio.NewReader(strings.NewReader("n\n"))}
	plan := upgradePlan{source: "download", dest: "installed", installed: "v1.5.0", target: "v1.6.0"}
	if err := a.bareLaunch(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	if requests != 1 || out.Len() != 0 || !strings.Contains(stderr.String(), "to v2.0.0 using the GitHub release") ||
		!strings.Contains(stderr.String(), "Keeping cliagent v1.5.0") {
		t.Fatalf("expected one upgrade offer and no help, got %q %q", out.String(), stderr.String())
	}
}
