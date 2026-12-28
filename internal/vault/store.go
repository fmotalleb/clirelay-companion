package vault

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/files"
	"github.com/fmotalleb/clirelay-companion/internal/portal"
	"github.com/fmotalleb/clirelay-companion/internal/quota"
	"github.com/gofrs/flock"
	"golang.org/x/crypto/argon2"
)

const DefaultPort = 18765
const DefaultThreshold = 15
const version = 1

type Config struct {
	Portal    string  `json:"portal"`
	Username  string  `json:"username"`
	Port      int     `json:"port"`
	Monitor   bool    `json:"monitor"`
	Threshold float64 `json:"threshold"`
	KeyID     string  `json:"key_id,omitempty"`
}

// SetupPreferences records choices that cannot be inferred from the active
// configuration. Skipping an integration during setup leaves it installed.
type SetupPreferences struct {
	CLI     bool `json:"cli"`
	Desktop bool `json:"desktop"`
	Service bool `json:"service"`
}

type CodexState struct {
	Home           string  `json:"home"`
	Profile        string  `json:"profile,omitempty"`
	ActiveDefaults bool    `json:"active_defaults,omitempty"`
	ProviderID     string  `json:"provider_id"`
	ProviderName   string  `json:"provider_name,omitempty"`
	Model          string  `json:"model"`
	Mode           string  `json:"mode"`
	Gateway        string  `json:"gateway"`
	BeforeProvider *string `json:"before_provider,omitempty"`
	BeforeModel    *string `json:"before_model,omitempty"`
	Key            string  `json:"key"`
}

type Data struct {
	Setup   *SetupPreferences `json:"setup,omitempty"`
	Config  Config            `json:"config"`
	Session portal.Session    `json:"session"`
	Token   string            `json:"local_token"`
	Quota   quota.State       `json:"quota"`
	Codex   *CodexState       `json:"codex,omitempty"`
	Reauth  bool              `json:"reauth_required,omitempty"`
}

type Options struct {
	KeyFile    string
	Passphrase []byte
}

type envelope struct {
	Version   int    `json:"version"`
	Mode      string `json:"mode"`
	Reference string `json:"reference,omitempty"`
	Material  []byte `json:"material,omitempty"`
	Payload   []byte `json:"payload"`
}

type Store struct {
	dir    string
	header envelope
	key    []byte
}

func DefaultDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cliagent"), nil
}

func (c Config) Validate() error {
	if _, err := portal.BaseURL(c.Portal); err != nil {
		return err
	}
	if c.Username == "" {
		return errors.New("username is required")
	}
	if c.Port < 1 || c.Port > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	if !(c.Threshold > 0 && c.Threshold <= 100) {
		return errors.New("threshold must be greater than 0 and at most 100")
	}
	return nil
}

func NewToken() (string, error) {
	raw, err := randomBytes(32)
	if err != nil {
		return "", err
	}
	defer clear(raw)
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func randomBytes(n int) ([]byte, error) {
	data := make([]byte, n)
	_, err := rand.Read(data)
	return data, err
}

var ErrBusy = errors.New("another operation is updating cliagent")
var ErrPassphrase = errors.New("vault is locked, enter the vault passphrase in a terminal")

func Lock(dir string) (func(), error) {
	return lockFile(nil, dir, "agent.lock")
}

func DaemonLock(dir string) (func(), error) {
	return lockFile(nil, dir, "daemon.lock")
}

func WaitLock(ctx context.Context, dir string) (func(), error) {
	return lockFile(ctx, dir, "agent.lock")
}

// Editors keep this lock until the daemon can safely reopen the vault.
// The OS releases it even if an interactive command is interrupted.
func EditLock(ctx context.Context, dir string) (func(), error) {
	return lockFile(ctx, dir, "edit.lock")
}

func lockFile(ctx context.Context, dir, name string) (func(), error) {
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(dir, name))
	var ok bool
	var err error
	if ctx == nil {
		ok, err = lock.TryLock()
	} else {
		ok, err = lock.TryLockContext(ctx, 50*time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrBusy
	}
	return sync.OnceFunc(func() { _ = lock.Close() }), nil
}

func ReadMode(dir string) (string, error) {
	var e envelope
	err := files.Read(filepath.Join(dir, "vault.json"), &e)
	return e.Mode, err
}

func Create(dir string, opts Options) (*Store, error) {
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, header: envelope{Version: version}}
	var err error
	switch {
	case opts.KeyFile != "" && len(opts.Passphrase) != 0:
		return nil, errors.New("select one vault protection method")
	case opts.KeyFile != "":
		path, err := filepath.Abs(opts.KeyFile)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || rel == "." || filepath.IsLocal(rel) {
			return nil, errors.New("vault key file must be outside the agent directory")
		}
		s.header.Mode, s.header.Reference = "file", path
		s.key, err = fileKey(path)
		if err != nil {
			return nil, err
		}
	case len(opts.Passphrase) != 0:
		if len(opts.Passphrase) < 12 {
			return nil, errors.New("use a vault passphrase of at least 12 bytes")
		}
		s.header.Mode = "passphrase"
		s.header.Material, err = randomBytes(16)
		if err == nil {
			s.key = passphraseKey(opts.Passphrase, s.header.Material)
		}
	default:
		s.header.Mode = "platform"
		s.key, err = randomBytes(32)
		if err == nil {
			s.header.Reference, s.header.Material, err = protect(s.key)
		}
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func Open(dir string, passphrase []byte) (*Store, *Data, error) {
	var e envelope
	if err := files.Read(filepath.Join(dir, "vault.json"), &e); err != nil {
		return nil, nil, err
	}
	if e.Version != version {
		return nil, nil, errors.New("unsupported vault version")
	}
	s := &Store{dir: dir, header: e}
	s.header.Payload = nil
	var err error
	switch e.Mode {
	case "file":
		s.key, err = fileKey(e.Reference)
	case "platform":
		s.key, err = unprotect(e.Reference, e.Material)
	case "passphrase":
		if len(e.Material) != 16 || len(passphrase) == 0 {
			return nil, nil, ErrPassphrase
		}
		s.key = passphraseKey(passphrase, e.Material)
	default:
		err = errors.New("unsupported vault protection")
	}
	if err != nil {
		return nil, nil, err
	}
	data, err := s.decode(e.Payload)
	if err != nil {
		s.Close()
		return nil, nil, err
	}
	return s, data, nil
}

func passphraseKey(pass, salt []byte) []byte { return argon2.IDKey(pass, salt, 3, 64*1024, 2, 32) }

func (s *Store) Close() { clear(s.key) }

func (s *Store) Retire() error {
	if s.header.Mode == "platform" {
		return forget(s.header.Reference)
	}
	return nil
}

func (s *Store) cipher() (cipher.AEAD, error) {
	if len(s.key) != 32 {
		return nil, errors.New("invalid vault key")
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Store) aad() []byte {
	data, _ := json.Marshal(s.header)
	return data
}

func (s *Store) Save(data *Data) error {
	aead, err := s.cipher()
	if err != nil {
		return err
	}
	plain, err := json.Marshal(data)
	if err != nil {
		return err
	}
	defer clear(plain)
	e := s.header
	e.Payload = aead.Seal(nil, nil, plain, s.aad())
	return files.JSON(filepath.Join(s.dir, "vault.json"), e)
}

func (s *Store) decode(payload []byte) (*Data, error) {
	aead, err := s.cipher()
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nil, payload, s.aad())
	if err != nil {
		return nil, errors.New("vault authentication failed; check its protection key or passphrase")
	}
	defer clear(plain)
	var result Data
	if json.Unmarshal(plain, &result) != nil || result.Token == "" {
		return nil, errors.New("invalid vault data")
	}
	if err := result.Config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid saved configuration: %w", err)
	}
	return &result, nil
}

// Reload reuses the unlocked key unless a concurrent rotation changed the vault.
func (s *Store) Reload() (*Data, error) {
	var e envelope
	if err := files.Read(filepath.Join(s.dir, "vault.json"), &e); err != nil {
		return nil, err
	}
	if e.Version != s.header.Version || e.Mode != s.header.Mode || e.Reference != s.header.Reference || !bytes.Equal(e.Material, s.header.Material) {
		next, data, err := Open(s.dir, nil)
		if err != nil {
			return nil, err
		}
		s.Close()
		*s = *next
		return data, nil
	}
	return s.decode(e.Payload)
}

func (s *Store) KeyFile() string {
	if s.header.Mode == "file" {
		return s.header.Reference
	}
	return ""
}
