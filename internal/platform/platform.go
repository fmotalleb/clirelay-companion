package platform

import (
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/fmotalleb/clirelay-companion/internal/update"
)

var ErrEnvironmentExists = errors.New("machine-wide CLIRELAY_API_KEY already exists")
var ErrEnvironmentMissing = errors.New("machine-wide CLIRELAY_API_KEY is absent")

const environmentName = "CLIRELAY_API_KEY"

func validEnvironmentKey(key string) bool {
	if len(key) == 0 || len(key) > 1024 {
		return false
	}
	for _, ch := range key {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
			ch == '_' || ch == '-' || ch == '.') {
			return false
		}
	}
	return true
}

func installBinary(dest string) (string, error) {
	source, err := os.Executable()
	if err != nil {
		return "", err
	}
	return InstallBinary(source, dest)
}

func InstallBinary(source, dest string) (string, error) {
	origin, err := os.Stat(source)
	if err != nil {
		return "", err
	}
	if existing, err := os.Lstat(dest); err == nil {
		if os.SameFile(origin, existing) {
			return dest, nil
		}
		if existing.Mode().IsRegular() && origin.Size() == existing.Size() {
			oldHash, oldErr := binaryHash(dest)
			newHash, newErr := binaryHash(source)
			if oldErr == nil && newErr == nil && oldHash == newHash {
				return dest, nil
			}
		}
		v, err := update.Installed(dest)
		if err != nil {
			return "", err
		}
		if v != "" {
			next, err := update.Installed(source)
			if err != nil {
				return "", err
			}
			if next == "" || update.Newer(v, next) {
				return "", errors.New("refusing to downgrade installed cliagent " + v)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return "", err
	}
	if err := copyExecutable(source, dest); err != nil {
		return "", err
	}
	return dest, nil
}

func binaryHash(path string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	file, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer file.Close()
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	copy(sum[:], hash.Sum(nil))
	return sum, err
}
