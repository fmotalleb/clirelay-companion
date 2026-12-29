package platform

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/fmotalleb/clirelay-companion/internal/files"
	"github.com/godbus/dbus/v5"
)

func copyExecutable(source, dest string) error { return files.Copy(source, dest) }

func Downloads() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if config, err := os.UserConfigDir(); err == nil {
		raw, _ := os.ReadFile(filepath.Join(config, "user-dirs.dirs"))
		for line := range strings.SplitSeq(string(raw), "\n") {
			value, ok := strings.CutPrefix(strings.TrimSpace(line), "XDG_DOWNLOAD_DIR=")
			if !ok {
				continue
			}
			path, err := strconv.Unquote(value)
			if err != nil {
				continue
			}
			if strings.HasPrefix(path, "$HOME/") {
				path = filepath.Join(home, path[len("$HOME/"):])
			}
			if filepath.IsAbs(path) {
				return path, nil
			}
		}
	}
	return filepath.Join(home, "Downloads"), nil
}

// NotifyUpdate waits for the action on this notification only. A desktop
// without action support still displays the CLI upgrade instructions.
func NotifyUpdate(ctx context.Context, title, body string) (bool, error) {
	bus, err := SessionBus(ctx)
	if err != nil {
		return false, err
	}
	defer bus.Close()
	const name = "org.freedesktop.Notifications"
	const path = "/org/freedesktop/Notifications"
	ch := make(chan *dbus.Signal, 8)
	bus.Signal(ch)
	defer bus.RemoveSignal(ch)
	call, cancel := context.WithTimeout(ctx, NotifyTimeout())
	defer cancel()
	if err := bus.AddMatchSignalContext(call, dbus.WithMatchSender(name), dbus.WithMatchInterface(name), dbus.WithMatchObjectPath(path)); err != nil {
		return false, err
	}
	var id uint32
	err = bus.Object(name, path).CallWithContext(call, name+".Notify", 0, "CLIRelay Companion", uint32(0), "software-update-available", title, body, []string{"default", "Download"}, map[string]dbus.Variant{}, int32(-1)).Store(&id)
	if err != nil {
		return false, err
	}
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case sig, ok := <-ch:
			if !ok {
				return false, nil
			}
			if len(sig.Body) < 2 || sig.Body[0] != id {
				continue
			}
			switch sig.Name {
			case name + ".ActionInvoked":
				if sig.Body[1] == "default" {
					return true, nil
				}
			case name + ".NotificationClosed":
				return false, nil
			}
		}
	}
}
