// Package update locates and verifies cliagent release artifacts.
package update

import (
	"debug/buildinfo"
	"errors"
	"os"
	"runtime"
	"runtime/debug"
	"strings"

	"golang.org/x/mod/semver"
)

const command = "github.com/fmotalleb/clirelay-companion/cmd/cliagent"

// The release build tag survives stripping and -trimpath. Read it from both
// binaries without executing an installed or newly downloaded program.
func version(info *debug.BuildInfo) string {
	for _, setting := range info.Settings {
		if setting.Key == "-tags" {
			for tag := range strings.SplitSeq(setting.Value, ",") {
				if v, ok := strings.CutPrefix(tag, "cliagent_version_"); ok {
					return normalize(v)
				}
			}
		}
	}
	return normalize(info.Main.Version)
}

func normalize(tag string) string {
	v := "v" + strings.TrimPrefix(tag, "v")
	if semver.IsValid(v) && strings.Count(v, ".") >= 2 {
		return v
	}
	return ""
}

func Current() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return version(info)
	}
	return ""
}

// Installed returns os.ErrNotExist for a missing installation. A recognized
// development binary without comparable version metadata has an empty version.
func Installed(path string) (string, error) {
	stat, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !stat.Mode().IsRegular() {
		return "", errors.New("the command destination is not a regular file")
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil || info.Path != command {
		return "", errors.New("the command destination is occupied by another program")
	}
	for _, setting := range info.Settings {
		if setting.Key == "GOOS" && setting.Value != runtime.GOOS ||
			setting.Key == "GOARCH" && setting.Value != runtime.GOARCH {
			return "", errors.New("cliagent binary is for a different platform")
		}
	}
	return version(info), nil
}

func Newer(candidate, installed string) bool {
	return semver.IsValid(candidate) && semver.IsValid(installed) && semver.Compare(candidate, installed) > 0
}
