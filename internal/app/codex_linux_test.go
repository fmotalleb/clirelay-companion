package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/localapi"
	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"github.com/fmotalleb/clirelay-companion/internal/portal"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
)

func TestConfigureWhileDaemonIsRunning(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	t.Setenv("HOME", home)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v0/management/public/usage/summary":
			io.WriteString(w, `{"found":true}`)
		case "/v0/portal/auth/login":
			writeSession(w, "test", "refresh", time.Now().Add(time.Hour))
		case "/v0/portal/auth/me":
			io.WriteString(w, `{"user":{"id":"user-a"}}`)
		case "/v0/portal/api-keys":
			io.WriteString(w, `{"items":[{"id":"one","is_default":true},{"id":"two","quota-limits":{"requests":{"day":20}},"quota-usage":{"total":{"requests":{"day":4}}}}]}`)
		case "/v0/portal/api-keys/one/secret", "/v0/portal/api-keys/two/secret":
			id := strings.Split(r.URL.Path, "/")[4]
			fmt.Fprintf(w, `{"id":"%s","key":"synthetic-%s"}`, id, id)
		case "/v1/models":
			io.WriteString(w, `{"data":[{"id":"model-9","created":1},{"id":"model-6.9","created":2},{"id":"model-6.10","created":2}]}`)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	transport := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	defer func() { http.DefaultTransport = transport }()
	dir := filepath.Join(home, "agent")
	keyFile := filepath.Join(home, "key")
	if err := os.WriteFile(keyFile, bytes.Repeat([]byte{1}, 32), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := vault.Create(dir, vault.Options{KeyFile: keyFile})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	port := unusedPort(t)
	data := &vault.Data{
		Config: vault.Config{Portal: server.URL, Username: "test", Port: port, Threshold: 15, Monitor: false},
		Token:  "test-token", Session: portal.Session{User: portal.Account{ID: "user-a"}, Access: "test", Expires: time.Now().Add(time.Hour)},
	}
	if err := store.Save(data); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	checks := 0
	daemon := application{dir: dir, err: io.Discard, out: io.Discard, startupCheck: func(ctx context.Context, _ *slog.Logger) {
		checks++
		// Simulate waiting for a notification click across vault reloads.
		<-ctx.Done()
	}}
	done := make(chan error, 1)
	go func() { done <- daemon.daemon(ctx, false) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		if checks != 1 {
			t.Errorf("got %d startup update checks, want one", checks)
		}
	}()
	client := localapi.New(port, data.Token)
	ready := func(threshold float64) localapi.Status {
		t.Helper()
		for {
			status, err := client.Status(ctx)
			if err == nil && status.State == "monitoring_disabled" && status.Threshold == threshold {
				return status
			}
			if !wait(ctx, 10*time.Millisecond) {
				t.Fatalf("daemon failed to resume: %+v, %v", status, err)
			}
		}
	}
	started := ready(15).StartedAt
	var output bytes.Buffer
	in, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	environment := "synthetic-existing"
	deny := false
	cli := application{dir: dir, in: in, out: &output, err: &output, environment: func(_ context.Context, verb, key string) error {
		switch verb {
		case "status":
			if environment == "" {
				return platform.ErrEnvironmentMissing
			}
			if key != environment {
				return platform.ErrEnvironmentExists
			}
		case "replace":
			if deny {
				return errors.New("elevation declined")
			}
			environment = key
		case "restore":
			if key != environment {
				t.Error("removed unowned environment setting")
			}
			environment = ""
		default:
			t.Fatalf("unexpected environment operation: %s", verb)
		}
		return nil
	}}
	run := func(args ...string) error { return cli.run(ctx, args) }
	if err := run("codex", "configure", "--allow-machine-env"); err == nil {
		t.Fatal("unapproved environment replacement succeeded")
	}
	if environment != "synthetic-existing" {
		t.Fatal("environment changed without authorization")
	}
	if err := run("codex", "configure", "--allow-machine-env", "--replace-env"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(home, "clirelay.config.toml"))
	if err != nil || !strings.Contains(string(raw), "/v1/") || !strings.Contains(string(raw), "model-6.10") || environment != "synthetic-one" {
		t.Fatalf("unexpected CLI config: %s, %v", raw, err)
	}
	deny = true
	replace := []string{"codex", "configure", "--mode", "desktop", "--key-id", "two", "--model", "model-9", "--allow-machine-env", "--replace-env"}
	if err := run(replace...); err == nil {
		t.Fatal("failed elevation should have failed the operation")
	}
	if _, err := os.Stat(filepath.Join(home, "clirelay.config.toml")); err != nil {
		t.Fatal("old profile was lost on error")
	}
	deny = false
	if err := run(replace...); err != nil {
		t.Fatal(err)
	}
	if environment != "synthetic-two" {
		t.Fatal("new key missing")
	}
	if _, err := os.Stat(filepath.Join(home, "clirelay.config.toml")); !os.IsNotExist(err) {
		t.Fatal("old profile still exists")
	}
	if err := run("codex", "status"); err != nil {
		t.Fatal(err)
	}
	// Repeat setup with a running daemon. First inherit the older desktop
	// registration, then reuse the newly saved preferences without flags.
	for _, args := range [][]string{
		{"setup", "--non-interactive", "--codex-cli", "--profile", "work"},
		{"setup", "--non-interactive"},
	} {
		cli.reader = bufio.NewReader(strings.NewReader("synthetic-password\n"))
		if err := run(args...); err != nil {
			t.Fatal(err)
		}
		saved, err := store.Reload()
		if err != nil {
			t.Fatal(err)
		}
		if saved.Setup == nil || !saved.Setup.Desktop || !saved.Setup.CLI || saved.Setup.Service ||
			saved.Config.Port != port || saved.Config.Monitor || saved.Config.KeyID != "two" ||
			saved.Codex == nil || saved.Codex.Profile != "work" || saved.Codex.Model != "model-9" {
			t.Fatal("setup did not remember the existing settings")
		}
		for _, file := range []string{"work.config.toml", "config.toml"} {
			raw, err := os.ReadFile(filepath.Join(home, file))
			if err != nil || !bytes.Contains(raw, []byte("model_provider = 'work'")) {
				t.Fatalf("incorrect shared provider in %s: %s, %v", file, raw, err)
			}
		}
	}
	if err := run("config", "update", "--monitor=true"); err != nil {
		t.Fatal(err)
	}
	for {
		snap, err := client.Quota(ctx)
		if err == nil && !snap.Stale && len(snap.Buckets) == 1 && snap.Buckets[0].KeyID == "two" {
			break
		}
		if !wait(ctx, 10*time.Millisecond) {
			t.Fatal("daemon did not resume polling the newly selected key")
		}
	}
	if err := run("codex", "configure", "--mode", "both", "--profile", "team"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "team.config.toml")); err != nil {
		t.Fatal(err)
	}
	if err := run("codex", "restore"); err != nil {
		t.Fatal(err)
	}
	if environment != "" {
		t.Fatal("key not removed")
	}
	if err := run("config", "update", "--threshold", "30", "--monitor=false"); err != nil {
		t.Fatal(err)
	}
	if !ready(30).StartedAt.Equal(started) {
		t.Fatal("daemon restarted")
	}
	newPort := unusedPort(t)
	if err := run("config", "update", "--port", strconv.Itoa(newPort)); err != nil {
		t.Fatal(err)
	}
	client = localapi.New(newPort, data.Token)
	if !ready(30).StartedAt.Equal(started) {
		t.Fatal("daemon restarted on port update")
	}
	if strings.Contains(output.String(), "synthetic-") {
		t.Fatal("secret appeared in output")
	}
}

func TestPromptForExistingEnvironment(t *testing.T) {
	for _, accept := range []bool{true, false} {
		answer := "n\n"
		if accept {
			answer = "y\n"
		}
		var output bytes.Buffer
		cli := application{err: &output, reader: bufio.NewReader(strings.NewReader(answer)), environment: func(context.Context, string, string) error { return platform.ErrEnvironmentExists }}
		action, err := cli.environmentAction(context.Background(), nil, "synthetic-key", codexOptions{allowMachineEnv: true}, true)
		if !strings.Contains(output.String(), "Replace") || strings.Contains(output.String(), "synthetic-key") {
			t.Fatal("missing or unsafe replacement prompt")
		}
		if accept != (err == nil && action == "replace") {
			t.Fatalf("unexpected prompt outcome: %q %v", action, err)
		}
	}
}
