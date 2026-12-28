package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/localapi"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
)

func TestSetupRefreshAndDaemonCache(t *testing.T) {
	t.Run("https", func(t *testing.T) { testSetupRefreshAndDaemonCache(t, true) })
	t.Run("http", func(t *testing.T) { testSetupRefreshAndDaemonCache(t, false) })
}

func testSetupRefreshAndDaemonCache(t *testing.T, useTLS bool) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(home, "missing-bus"))
	port := unusedPort(t)
	var refreshes, summaries atomic.Int32
	newServer := httptest.NewServer
	if useTLS {
		newServer = httptest.NewTLSServer
	}
	server := newServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v0/portal/auth/login":
			if r.Method != "POST" {
				t.Error("wrong login method")
			}
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["username"] != "sample-user" || body["password"] != "synthetic-password" {
				t.Error("wrong login request")
			}
			writeSession(w, "cpt_initial", "cpr_initial", time.Now().Add(time.Hour))
		case "/v0/portal/auth/me":
			if r.Method != "GET" {
				t.Error("wrong account method")
			}
			io.WriteString(w, `{"user":{"id":"user-a","username":"sample-user"}}`)
		case "/v0/management/public/usage/summary":
			call := summaries.Add(1)
			if r.Method != "POST" {
				t.Error("wrong summary method")
			}
			if call == 4 {
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(http.StatusTooManyRequests)
				io.WriteString(w, `{"error":"public lookup rate limit exceeded"}`)
				return
			}
			if call == 2 || call == 5 {
				want := "Bearer cpt_initial"
				if call == 5 {
					want = "Bearer cpt_rotated"
				}
				if r.Header.Get("Authorization") != want {
					t.Error("unexpected access token")
				}
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, `{"error":{"code":"session_expired"}}`)
				return
			}
			if call >= 3 && r.Header.Get("Authorization") != "Bearer cpt_rotated" {
				t.Error("rotated access token was not used")
			}
			io.WriteString(w, `{"found":true,"quota-scopes":[{"scope":"account","quota-limits":{"requests":{"day":100}},"quota-usage":{"total":{"requests":{"day":96}}}}]}`)
		case "/v0/portal/auth/refresh":
			call := refreshes.Add(1)
			var body map[string]string
			want := "cpr_initial"
			if call == 2 {
				want = "cpr_rotated"
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["refresh_token"] != want {
				t.Error("wrong refresh request")
			}
			if call == 2 {
				w.WriteHeader(http.StatusUnauthorized)
				io.WriteString(w, `{"error":{"code":"session_revoked"}}`)
				return
			}
			writeSession(w, "cpt_rotated", "cpr_rotated", time.Now().Add(time.Hour))
		default:
			t.Error("unexpected portal route", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	original := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	defer func() { http.DefaultTransport = original }()

	input, err := os.CreateTemp(t.TempDir(), "input")
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	if _, err := input.WriteString("synthetic-password\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(home, "operator-key")
	if err := os.WriteFile(keyFile, bytes.Repeat([]byte{0x92}, 32), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	exit := Run(ctx, []string{"setup", "--non-interactive", "--portal", server.URL + "/manage/apikey-lookup",
		"--username", "sample-user", "--port", strconv.Itoa(port), "--vault-key-file", keyFile}, input, &stdout, &stderr)
	if exit != 0 {
		t.Fatalf("setup failed: %s", stderr.String())
	}
	wantWarning := !useTLS
	if bytes.Contains(stderr.Bytes(), []byte("without transport encryption")) != wantWarning {
		t.Fatalf("unexpected transport warning: %s", stderr.String())
	}
	bin := filepath.Join(home, ".local", "bin", "cliagent")
	info, err := os.Stat(bin)
	if err != nil || info.Mode().Perm()&0100 == 0 {
		t.Fatal("cliagent was not registered in the user bin directory")
	}
	if bytes.Contains(stdout.Bytes(), []byte("synthetic-password")) || bytes.Contains(stderr.Bytes(), []byte("synthetic-password")) {
		t.Fatal("setup printed the password")
	}

	dir, err := vault.DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	app := application{dir: dir, in: input, out: io.Discard, err: io.Discard}
	store, data, err := app.open(false)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	api := localapi.New(port, data.Token)
	var daemon chan error
	start := func() {
		ch := make(chan error, 1)
		daemon = ch
		go func() { ch <- app.daemon(ctx, false) }()
	}
	stop := func() {
		t.Helper()
		if err := api.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-daemon; err != nil {
			t.Fatal(err)
		}
		daemon = nil
	}
	start()
	selectReady := func() localapi.Quota {
		t.Helper()
		for {
			select {
			case err := <-daemon:
				t.Fatalf("daemon exited during startup: %v", err)
			default:
			}
			result, err := api.Quota(ctx)
			if err == nil && !result.Stale {
				return result
			}
			if !wait(ctx, 20*time.Millisecond) {
				t.Fatal("daemon did not publish a fresh quota snapshot")
			}
		}
	}
	defer func() {
		cancel()
		if daemon != nil {
			select {
			case <-daemon:
			case <-time.After(time.Second):
			}
		}
	}()
	result := selectReady()
	if len(result.Buckets) != 1 || result.Buckets[0].RemainingPercent != 4 {
		t.Fatalf("unexpected quota: %+v", result)
	}
	if _, err := api.Quota(ctx); err != nil {
		t.Fatal(err)
	}
	if refreshes.Load() != 1 || summaries.Load() != 3 {
		t.Fatalf("unexpected upstream request totals: refresh=%d, summary=%d", refreshes.Load(), summaries.Load())
	}
	events, err := api.Events(ctx)
	if err != nil || len(events) != 2 || events[0].Kind != "quota_low" || events[1].Kind != "notification_unavailable" {
		t.Fatalf("unexpected events: %+v, %v", events, err)
	}
	stop()

	waitStatus := func(state string) localapi.Status {
		t.Helper()
		for {
			status, err := api.Status(ctx)
			if err == nil && status.State == state {
				return status
			}
			if !wait(ctx, 20*time.Millisecond) {
				t.Fatalf("daemon did not enter %s state: %v", state, err)
			}
		}
	}
	start()
	status := waitStatus("retrying")
	if status.NextPollAt == nil || time.Until(*status.NextPollAt) < 110*time.Second {
		t.Fatalf("daemon ignored Retry-After: %+v", status)
	}
	if cached, err := api.Quota(ctx); err != nil || !cached.Stale || !cached.At.Equal(result.At) {
		t.Fatalf("rate limiting lost the cached quota: %+v, %v", cached, err)
	}
	stop()
	start()
	waitStatus("reauth_required")
	stop()

	store, data, err = app.open(false)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if data.Session.Refresh != "cpr_rotated" || data.Quota.Snapshot == nil || len(data.Quota.Below) != 1 || !data.Reauth {
		t.Fatal("rotated session and quota state did not survive shutdown")
	}
}

func writeSession(w http.ResponseWriter, access, refresh string, expiry time.Time) {
	fmt.Fprintf(w, `{"access_token":%q,"refresh_token":%q,"expires_at":%q,"refresh_expires_at":%q,"user":{"id":"user-a","username":"sample-user"}}`,
		access, refresh, expiry.UTC().Format(time.RFC3339), expiry.Add(time.Hour).UTC().Format(time.RFC3339))
}

func unusedPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestRepeatPassphraseSetup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v0/portal/auth/login":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["username"] != "sample-user" || body["password"] != "synthetic-password" {
				t.Error("setup did not use the supplied password and saved username")
			}
			writeSession(w, "access", "refresh", time.Now().Add(time.Hour))
		case "/v0/portal/auth/me":
			io.WriteString(w, `{"user":{"id":"user-a","username":"sample-user"}}`)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	var output bytes.Buffer
	app := application{dir: filepath.Join(home, "agent"), out: &output, err: &output}
	for _, args := range [][]string{
		{"--portal", server.URL, "--username", "sample-user", "--threshold", "24", "--monitor=false"},
		nil,
	} {
		app.reader = bufio.NewReader(bytes.NewBufferString("synthetic-password\nsynthetic-passphrase\n"))
		if err := app.setup(t.Context(), append(args, "--non-interactive", "--vault-passphrase-stdin")); err != nil {
			t.Fatal(err)
		}
	}
	store, data, err := vault.Open(app.dir, []byte("synthetic-passphrase"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if data.Config.Monitor || data.Config.Threshold != 24 || data.Setup == nil || *data.Setup != (vault.SetupPreferences{}) {
		t.Fatal("saved preferences changed during unattended setup")
	}
	if bytes.Contains(output.Bytes(), []byte("synthetic-")) {
		t.Fatal("setup printed a password or passphrase")
	}
}
