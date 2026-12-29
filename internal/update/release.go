package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const repo = "fmotalleb/clirelay-companion"
const latestURL = "https://api.github.com/repos/" + repo + "/releases/latest"
const releasesURL = "https://github.com/" + repo + "/releases/"
const sizeLimit = 64 << 20

var ErrNoRelease = errors.New("no stable cliagent release is published")
var errAPILimited = errors.New("GitHub API access limited")

type Release struct {
	Version string
	Name    string
	base    string
}

func get(ctx context.Context, address string, limit int64) ([]byte, error) {
	client := http.Client{
		Timeout: 90 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			host := req.URL.Hostname()
			if len(via) > 5 || req.URL.Scheme != "https" || req.URL.User != nil ||
				(host != "github.com" && !strings.HasSuffix(host, ".githubusercontent.com")) {
				return errors.New("unexpected release redirect")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "cliagent-updater")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("could not reach GitHub for cliagent updates")
	}
	defer resp.Body.Close()
	if address == latestURL && resp.StatusCode == http.StatusNotFound {
		return nil, ErrNoRelease
	}
	if address == latestURL && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) {
		return nil, errAPILimited
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub update request returned HTTP %d", resp.StatusCode)
	}
	return readLimited(resp.Body, limit)
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("could not read release data within size limit")
	}
	return b, nil
}

func Latest(ctx context.Context) (Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	b, err := get(ctx, latestURL, 2<<20)
	if errors.Is(err, errAPILimited) {
		return latestFromDownload(ctx)
	}
	if err != nil {
		return Release{}, err
	}
	return selectRelease(b, runtime.GOOS, runtime.GOARCH)
}

// GitHub redirects the public latest download to a tag-specific asset. Read
// only that first redirect so the checksum and archive stay on the same tag.
func latestFromDownload(ctx context.Context) (Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, releasesURL+"latest/download/checksums.txt", nil)
	if err != nil {
		return Release{}, err
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	location, err := resp.Location()
	if err != nil || resp.StatusCode != http.StatusFound {
		return Release{}, errAPILimited
	}
	path, ok := strings.CutPrefix(location.String(), releasesURL+"download/")
	if !ok || !strings.HasSuffix(path, "/checksums.txt") {
		return Release{}, errors.New("unexpected GitHub release location")
	}
	tag, err := url.PathUnescape(strings.TrimSuffix(path, "/checksums.txt"))
	if err != nil {
		return Release{}, err
	}
	return platformRelease(tag, runtime.GOOS, runtime.GOARCH)
}

func selectRelease(b []byte, system, arch string) (Release, error) {
	var info struct {
		Tag               string `json:"tag_name"`
		Draft, Prerelease bool
		Assets            []struct{ Name string }
	}
	if json.Unmarshal(b, &info) != nil {
		return Release{}, errors.New("invalid GitHub release response")
	}
	if info.Draft || info.Prerelease {
		return Release{}, ErrNoRelease
	}
	release, err := platformRelease(info.Tag, system, arch)
	if err != nil {
		return Release{}, err
	}
	var binary, sums bool
	for _, a := range info.Assets {
		binary = binary || a.Name == release.Name
		sums = sums || a.Name == "checksums.txt"
	}
	if !binary || !sums {
		return Release{}, fmt.Errorf("missing %s or checksums.txt in release %s", release.Name, release.Version)
	}
	return release, nil
}

func platformRelease(tag, system, arch string) (Release, error) {
	v := normalize(tag)
	if v == "" || semver.Prerelease(v) != "" {
		return Release{}, ErrNoRelease
	}
	suffix := ".tar.gz"
	if system == "windows" {
		suffix = ".zip"
	}
	name := "cliagent_" + v[1:] + "_" + system + "_" + arch + suffix
	// Construct both URLs from the fixed upstream repository. Never follow
	// arbitrary asset URLs supplied in the release metadata.
	return Release{Version: v, Name: name, base: releasesURL + "download/" + url.PathEscape(tag) + "/"}, nil
}

func (r Release) download(ctx context.Context) ([]byte, error) {
	sums, err := get(ctx, r.base+"checksums.txt", 256<<10)
	if err != nil {
		return nil, err
	}
	var want []byte
	for line := range strings.SplitSeq(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[1] == r.Name {
			want, err = hex.DecodeString(fields[0])
			break
		}
	}
	if err != nil || len(want) != sha256.Size {
		return nil, errors.New("release has no valid SHA-256 checksum for " + r.Name)
	}
	data, err := get(ctx, r.base+url.PathEscape(r.Name), sizeLimit)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if !bytes.Equal(sum[:], want) {
		return nil, errors.New("cliagent archive checksum mismatch")
	}
	return data, nil
}

// Save downloads a verified archive without overwriting a user's file.
func (r Release) Save(ctx context.Context, dir string) (string, error) {
	b, err := r.download(ctx)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, r.Name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		f, err = os.CreateTemp(dir, "*-"+r.Name)
	}
	if err != nil {
		return "", err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// Stage writes only the expected executable into a private temporary directory.
// Archive paths and permissions are never used as filesystem instructions.
func (r Release) Stage(ctx context.Context, dir string) (string, error) {
	b, err := r.download(ctx)
	if err != nil {
		return "", err
	}
	exe, err := unpack(b, runtime.GOOS)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "cliagent")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	if err := os.WriteFile(path, exe, 0700); err != nil {
		return "", err
	}
	v, err := Installed(path)
	if err != nil || v != r.Version {
		return "", errors.New("downloaded executable does not match the cliagent release")
	}
	return path, nil
}

func unpack(data []byte, system string) ([]byte, error) {
	invalid := errors.New("invalid cliagent release archive")
	if system == "windows" {
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil || len(z.File) != 1 || z.File[0].Name != "cliagent.exe" || !z.File[0].Mode().IsRegular() {
			return nil, invalid
		}
		f, err := z.File[0].Open()
		if err != nil {
			return nil, invalid
		}
		defer f.Close()
		return readLimited(f, sizeLimit)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, invalid
	}
	defer gz.Close()
	t := tar.NewReader(io.LimitReader(gz, sizeLimit+(1<<20)))
	h, err := t.Next()
	if err != nil || h.Name != "cliagent" || h.Typeflag != tar.TypeReg {
		return nil, invalid
	}
	exe, err := readLimited(t, sizeLimit)
	if err != nil {
		return nil, err
	}
	if _, err = t.Next(); err != io.EOF {
		return nil, invalid
	}
	return exe, nil
}
