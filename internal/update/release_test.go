package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	info := &debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20260101000000-012345678abc"}}
	if version(info) != info.Main.Version {
		t.Fatal("legacy module version missing")
	}
	info.Settings = []debug.BuildSetting{{Key: "-tags", Value: "other,cliagent_version_1.10.0"}}
	if version(info) != "v1.10.0" {
		t.Fatal("release version missing")
	}
	for _, tt := range []struct {
		next, old string
		want      bool
	}{
		{"v1.10.0", "v1.9.9", true}, {"v1.0.0", "v1.0.0-rc.1", true},
		{"v2.0.0-rc.2", "v2.0.0", false}, {"v1.0.0", "v1.0.0+dirty", false},
		{"v1.0.0", "v1.1.0", false}, {"v1.0.0", "", false}, {"", "v1.0.0", false},
	} {
		if Newer(tt.next, tt.old) != tt.want {
			t.Errorf("unexpected comparison %s vs %s", tt.next, tt.old)
		}
	}
}

func TestSelectPlatformRelease(t *testing.T) {
	for _, osName := range []string{"linux", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			suffix := ".tar.gz"
			if osName == "windows" {
				suffix = ".zip"
			}
			name := "cliagent_1.2.3_" + osName + "_" + arch + suffix
			raw := fmt.Sprintf(`{"tag_name":"1.2.3","assets":[{"name":"checksums.txt"},{"name":%q,"browser_download_url":"https://other.example/"}]}`, name)
			release, err := selectRelease([]byte(raw), osName, arch)
			if err != nil || release.Version != "v1.2.3" || release.Name != name || release.base != "https://github.com/fmotalleb/clirelay-companion/releases/download/1.2.3/" {
				t.Fatalf("unexpected release: %+v %v", release, err)
			}
			if _, err := selectRelease([]byte(raw), osName, "other"); err == nil {
				t.Fatal("accepted a missing platform")
			}
		}
	}
	for _, raw := range []string{`{"tag_name":"v1.0.0-rc.1"}`, `{"tag_name":"v1.0.0","draft":true}`, `{"tag_name":"v1.0.0","prerelease":true}`, `{"tag_name":"../bad"}`} {
		if _, err := selectRelease([]byte(raw), "linux", "amd64"); !errors.Is(err, ErrNoRelease) {
			t.Fatalf("accepted %s", raw)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestDownloadAndVerification(t *testing.T) {
	dir := t.TempDir()
	rel := Release{Name: "cliagent_1.2.3_linux_amd64.tar.gz", Version: "v1.2.3", base: "https://github.com/example/"}
	data := "verified archive"
	code := http.StatusOK
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
			t.Fatal("unexpected credentials")
		}
		var body string
		switch req.URL.String() {
		case rel.base + "checksums.txt":
			body = fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte("verified archive")), rel.Name)
		case rel.base + rel.Name:
			body = data
		case latestURL:
		default:
			t.Fatalf("unexpected request %s", req.URL)
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	path, err := rel.Save(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	other, err := rel.Save(t.Context(), dir)
	if err != nil || other == path {
		t.Fatal("overwrote previous download")
	}
	data = "changed"
	if _, err := rel.Save(t.Context(), dir); err == nil {
		t.Fatal("accepted a bad checksum")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 2 {
		t.Fatal("corrupt archive saved")
	}
	code = http.StatusNotFound
	if _, err := Latest(t.Context()); !errors.Is(err, ErrNoRelease) {
		t.Fatal("missing release should be ignored")
	}
}

func TestOnlyUnpackExpectedExecutable(t *testing.T) {
	for _, sys := range []string{"windows", "linux"} {
		for _, bad := range []bool{false, true} {
			name := "cliagent"
			if bad {
				name = "../cliagent"
			}
			var buf bytes.Buffer
			const payload = "test"
			if sys == "windows" {
				w := zip.NewWriter(&buf)
				f, err := w.Create(name + ".exe")
				if err != nil {
					t.Fatal(err)
				}
				if _, err = f.Write([]byte(payload)); err != nil {
					t.Fatal(err)
				}
				if err = w.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				gz := gzip.NewWriter(&buf)
				w := tar.NewWriter(gz)
				if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(payload))}); err != nil {
					t.Fatal(err)
				}
				if _, err := w.Write([]byte(payload)); err != nil {
					t.Fatal(err)
				}
				if err := w.Close(); err != nil {
					t.Fatal(err)
				}
				if err := gz.Close(); err != nil {
					t.Fatal(err)
				}
			}
			b, err := unpack(buf.Bytes(), sys)
			if bad != (err != nil) || (!bad && string(b) != payload) {
				t.Fatalf("unexpected %s archive result: %q %v", name, b, err)
			}
		}
	}
}

func TestLatestPublicDownloadFallback(t *testing.T) {
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	for _, tc := range []struct {
		location string
		valid    bool
	}{
		{releasesURL + "download/v1.2.3/checksums.txt", true},
		{releasesURL + "download/1.2.3/checksums.txt", true},
		{releasesURL + "download/v1.2.3-rc.1/checksums.txt", false},
		{releasesURL + "download/invalid/checksums.txt", false},
		{"https://other.example/download/v1.2.3/checksums.txt", false},
	} {
		http.DefaultTransport = roundTrip(func(req *http.Request) (*http.Response, error) {
			resp := &http.Response{Request: req, Body: http.NoBody, Header: make(http.Header)}
			switch req.URL.String() {
			case latestURL:
				resp.StatusCode = http.StatusForbidden
			case releasesURL + "latest/download/checksums.txt":
				if req.Method != http.MethodHead {
					t.Fatal("unexpected download")
				}
				resp.StatusCode = http.StatusFound
				resp.Header.Set("Location", tc.location)
			default:
				t.Fatalf("unexpected request %s", req.URL)
			}
			return resp, nil
		})
		got, err := Latest(t.Context())
		if tc.valid != (err == nil) || tc.valid && (got.Version != "v1.2.3" || got.base+"checksums.txt" != tc.location) {
			t.Errorf("unexpected fallback for %s: %+v %v", tc.location, got, err)
		}
	}
}
