package vault

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

func privateDir(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errors.New("agent directory must be a real directory")
	}
	return os.Chmod(path, 0700)
}

func fileKey(path string) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.New("cannot open external vault key file")
	}
	file := os.NewFile(uintptr(fd), filepath.Base(path))
	defer file.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG ||
		(st.Uid != 0 && st.Uid != uint32(os.Geteuid())) || st.Mode&0077 != 0 || st.Size != 32 {
		return nil, errors.New("vault key file must contain 32 raw bytes, be owned by you or root, and deny group and other access")
	}
	data := make([]byte, 32)
	if _, err := io.ReadFull(file, data); err != nil {
		clear(data)
		return nil, errors.New("cannot read vault key file")
	}
	return data, nil
}

type secret struct {
	Session     dbus.ObjectPath
	Parameters  []byte
	Value       []byte
	ContentType string
}

const secretName = "org.freedesktop.secrets"

func secretSession(ctx context.Context, bus *dbus.Conn) (dbus.ObjectPath, error) {
	var unused dbus.Variant
	var session dbus.ObjectPath
	err := bus.Object(secretName, "/org/freedesktop/secrets").CallWithContext(ctx,
		"org.freedesktop.Secret.Service.OpenSession", 0, "plain", dbus.MakeVariant("")).Store(&unused, &session)
	return session, err
}

func protect(key []byte) (string, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bus, err := platform.SessionBus(ctx)
	if err != nil {
		return "", nil, secretError()
	}
	defer bus.Close()
	session, err := secretSession(ctx, bus)
	if err != nil {
		return "", nil, secretError()
	}
	svc := bus.Object(secretName, "/org/freedesktop/secrets")
	var collection dbus.ObjectPath
	err = svc.CallWithContext(ctx, "org.freedesktop.Secret.Service.ReadAlias", 0, "default").Store(&collection)
	if err != nil || collection == "/" {
		return "", nil, secretError()
	}
	var item, prompt dbus.ObjectPath
	reference, err := NewToken()
	if err != nil {
		return "", nil, err
	}
	props := map[string]dbus.Variant{
		"org.freedesktop.Secret.Item.Label":      dbus.MakeVariant("CLIRelay Companion vault"),
		"org.freedesktop.Secret.Item.Attributes": dbus.MakeVariant(map[string]string{"application": "cliagent", "vault": reference}),
	}
	err = bus.Object(secretName, collection).CallWithContext(ctx, "org.freedesktop.Secret.Collection.CreateItem", 0,
		props, secret{session, []byte{}, key, "application/octet-stream"}, false).Store(&item, &prompt)
	if err != nil || item == "/" || prompt != "/" {
		return "", nil, secretError()
	}
	return reference, nil, nil
}

func unprotect(reference string, _ []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bus, err := platform.SessionBus(ctx)
	if err != nil {
		return nil, secretError()
	}
	defer bus.Close()
	session, err := secretSession(ctx, bus)
	if err != nil {
		return nil, secretError()
	}
	item, err := secretItem(ctx, bus, reference)
	if err != nil {
		return nil, err
	}
	var value secret
	if err := item.CallWithContext(ctx, "org.freedesktop.Secret.Item.GetSecret", 0, session).Store(&value); err != nil {
		return nil, secretError()
	}
	return value.Value, nil
}

func secretItem(ctx context.Context, bus *dbus.Conn, reference string) (dbus.BusObject, error) {
	var unlocked, locked []dbus.ObjectPath
	err := bus.Object(secretName, "/org/freedesktop/secrets").CallWithContext(ctx, "org.freedesktop.Secret.Service.SearchItems", 0,
		map[string]string{"application": "cliagent", "vault": reference}).Store(&unlocked, &locked)
	if err != nil || len(unlocked) != 1 || len(locked) != 0 {
		return nil, secretError()
	}
	return bus.Object(secretName, unlocked[0]), nil
}

func forget(reference string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bus, err := platform.SessionBus(ctx)
	if err != nil {
		return secretError()
	}
	defer bus.Close()
	item, err := secretItem(ctx, bus, reference)
	if err != nil {
		return err
	}
	var prompt dbus.ObjectPath
	if err := item.CallWithContext(ctx, "org.freedesktop.Secret.Item.Delete", 0).Store(&prompt); err != nil || prompt != "/" {
		return errors.New("could not delete the old Secret Service item")
	}
	return nil
}

func secretError() error {
	return errors.New("unlocked Linux Secret Service unavailable; unlock your login keyring or use --vault-key-file or --vault-passphrase for setup")
}
