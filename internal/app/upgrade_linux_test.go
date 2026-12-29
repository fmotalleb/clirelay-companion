package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"github.com/godbus/dbus/v5"
)

func TestUpgradeRequiresConsent(t *testing.T) {
	for _, answer := range []string{"n\n", "\n"} {
		var output bytes.Buffer
		a := application{out: &output, err: &output, reader: bufio.NewReader(strings.NewReader(answer))}
		err := a.applyUpgrade(t.Context(), upgradePlan{installed: "v1.0.0", target: "v2.0.0"})
		if err != nil || !strings.Contains(output.String(), "Keeping cliagent v1.0.0") {
			t.Fatalf("upgrade not declined: %s %v", output.String(), err)
		}
	}
}

func TestUpgradeRejectsUnrelatedFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dest, _ := platform.CommandPath(false)
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("unrelated"), 0755); err != nil {
		t.Fatal(err)
	}
	a := application{out: io.Discard, err: io.Discard}
	if err := a.upgrade(t.Context(), []string{"--yes"}); err == nil {
		t.Fatal("accepted unrelated binary")
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "unrelated" {
		t.Fatal("changed unrelated binary")
	}
}

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUpgradeSource(t *testing.T) {
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	// Use a stable upstream v2.0.0 and decline all prompts so any request
	// for an archive before confirmation fails the test.
	for _, tc := range []struct {
		name, running, installed string
		offline, unavailable     bool
		want                     string
	}{
		{"outdated download", "v1.5.0", "v1.0.0", false, false, "to v2.0.0 using the GitHub release"},
		{"older than installation", "v1.0.0", "v1.5.0", false, false, "to v2.0.0 using the GitHub release"},
		{"installed command", "v1.0.0", "v1.0.0", false, false, "to v2.0.0 using the GitHub release"},
		{"current download", "v2.0.0", "v1.0.0", false, false, "to v2.0.0 and restart"},
		{"newer download", "v2.1.0", "v1.0.0", false, false, "to v2.1.0 and restart"},
		{"already current", "v1.0.0", "v2.0.0", false, false, "is up to date"},
		{"no downgrade", "v2.0.0", "v3.0.0", false, false, "is up to date"},
		{"offline download", "v1.5.0", "v1.0.0", true, false, "to v1.5.0 and restart"},
		{"offline installed", "v1.0.0", "v1.0.0", true, false, "at least as new"},
		{"offline older", "v1.0.0", "v1.5.0", true, false, "at least as new"},
		{"failed check", "v1.5.0", "v1.0.0", false, true, "upgrade --offline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			http.DefaultTransport = releaseTransport(func(r *http.Request) (*http.Response, error) {
				requests++
				if tc.offline || r.URL.String() != "https://api.github.com/repos/fmotalleb/clirelay-companion/releases/latest" {
					t.Fatalf("unexpected request %s", r.URL)
				}
				status := http.StatusOK
				if tc.unavailable {
					status = http.StatusServiceUnavailable
				}
				body := fmt.Sprintf(`{"tag_name":"v2.0.0","assets":[{"name":"checksums.txt"},{"name":"cliagent_2.0.0_linux_%s.tar.gz"}]}`, runtime.GOARCH)
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			var output bytes.Buffer
			a := application{out: &output, err: &output, reader: bufio.NewReader(strings.NewReader("n\n"))}
			plan := upgradePlan{source: "download", dest: "installed", installed: tc.installed, target: tc.running}
			err := a.runUpgrade(t.Context(), plan, tc.offline)
			if tc.unavailable {
				if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(output.String(), "Upgrade installed") {
					t.Fatalf("unexpected failure: %s %v", output.String(), err)
				}
			} else if err != nil || !strings.Contains(output.String(), tc.want) {
				t.Fatalf("unexpected upgrade decision: %s %v", output.String(), err)
			}
			if !tc.offline && requests != 1 {
				t.Fatalf("got %d GitHub checks", requests)
			}
		})
	}
}

const notificationName = "org.freedesktop.Notifications"
const notificationPath = "/org/freedesktop/Notifications"

type notificationFixture struct {
	bus   *dbus.Conn
	click bool
}

func (f notificationFixture) Notify(_ string, _ uint32, _ string, _ string, body string, actions []string, _ map[string]dbus.Variant, _ int32) (uint32, *dbus.Error) {
	if len(actions) == 0 {
		return 43, nil
	}
	if actions[0] != "default" || !strings.Contains(body, "cliagent upgrade") {
		return 0, dbus.NewError("org.example.Invalid", nil)
	}
	// The unrelated click must not start a download.
	if err := f.bus.Emit(notificationPath, notificationName+".ActionInvoked", uint32(1), "default"); err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	var err error
	if f.click {
		err = f.bus.Emit(notificationPath, notificationName+".ActionInvoked", uint32(42), "default")
	} else {
		err = f.bus.Emit(notificationPath, notificationName+".NotificationClosed", uint32(42), uint32(2))
	}
	if err != nil {
		return 0, dbus.MakeFailedError(err)
	}
	return 42, nil
}

// Use an isolated session bus so the fixture never competes with a real desktop.
func TestUpdateNotification(t *testing.T) {
	if os.Getenv("CLIAGENT_TEST_BUS") != "1" {
		t.Skip("run with CLIAGENT_TEST_BUS=1 dbus-run-session -- go test ./internal/app")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	bus, err := platform.SessionBus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer bus.Close()
	reply, err := bus.RequestName(notificationName, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatal("test notification name unavailable", err)
	}
	const data = "verified test archive"
	name := "cliagent_2.0.0_linux_" + runtime.GOARCH + ".tar.gz"
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	for _, click := range []bool{false, true} {
		dir := t.TempDir()
		t.Setenv("HOME", dir)
		t.Setenv("XDG_CONFIG_HOME", dir)
		if err := os.WriteFile(filepath.Join(dir, "user-dirs.dirs"), []byte(`XDG_DOWNLOAD_DIR="$HOME/My Downloads"`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := bus.Export(notificationFixture{bus, click}, notificationPath, notificationName); err != nil {
			t.Fatal(err)
		}
		requests := 0
		http.DefaultTransport = releaseTransport(func(r *http.Request) (*http.Response, error) {
			requests++
			var body string
			switch r.URL.Path {
			case "/repos/fmotalleb/clirelay-companion/releases/latest":
				body = fmt.Sprintf(`{"tag_name":"v2.0.0","assets":[{"name":"checksums.txt"},{"name":%q}]}`, name)
			case "/fmotalleb/clirelay-companion/releases/download/v2.0.0/checksums.txt":
				body = fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(data)), name)
			case "/fmotalleb/clirelay-companion/releases/download/v2.0.0/" + name:
				body = data
			default:
				t.Fatal("unexpected request", r.URL)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		checkRelease(ctx, log, "v2.0.0")
		if requests != 1 {
			t.Fatal("already current installation triggered download")
		}
		checkRelease(ctx, log, "v1.0.0")
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		raw, err := os.ReadFile(filepath.Join(dir, "My Downloads", name))
		if click && (err != nil || string(raw) != data || requests != 4) {
			t.Fatalf("click failed: %v (%d requests)", err, requests)
		}
		if !click && (!os.IsNotExist(err) || requests != 2) {
			t.Fatal("dismissed notification downloaded a file")
		}
	}
}
