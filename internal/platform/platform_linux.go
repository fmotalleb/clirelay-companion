package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/files"
	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

func SessionBus(ctx context.Context) (*dbus.Conn, error) {
	address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if address == "" {
		dir := os.Getenv("XDG_RUNTIME_DIR")
		if dir == "" {
			dir = "/run/user/" + strconv.Itoa(os.Geteuid())
		}
		address = "unix:path=" + filepath.Join(dir, "bus")
	}
	for part := range strings.SplitSeq(address, ";") {
		if !strings.HasPrefix(part, "unix:") {
			return nil, errors.New("a local Unix D-Bus session is required")
		}
	}
	conn, err := dbus.Connect(address, dbus.WithContext(ctx))
	if err != nil {
		return nil, errors.New("user D-Bus session unavailable")
	}
	return conn, nil
}

func CommandPath(system bool) (string, error) {
	if system {
		return "/usr/local/bin/cliagent", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "bin", "cliagent"), nil
}

func InstallCommand() (string, error) {
	path, err := CommandPath(false)
	if err != nil {
		return "", err
	}
	return installBinary(path)
}

func InstallSystemCommand() (string, error) {
	if os.Geteuid() != 0 {
		return "", errors.New("run install-command --system as root to install in /usr/local/bin")
	}
	path, _ := CommandPath(true)
	return installBinary(path)
}

const unitName = "cliagent.service"
const manager = "org.freedesktop.systemd1.Manager"
const unitMarker = "# Managed by cliagent\n"

func quoteSystemd(arg string) string {
	arg = strings.NewReplacer("%", "%%", "$", "$$", "\\", "\\\\", "\"", "\\\"", "\n", "\\n", "\r", "\\r", "\t", "\\t").Replace(arg)
	return "\"" + arg + "\""
}

func Service(ctx context.Context, action, binary string) (string, error) {
	cfg, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	unitPath := filepath.Join(cfg, "systemd", "user", unitName)
	bus, err := SessionBus(ctx)
	if err != nil {
		return "", errors.New("systemd user service unavailable; run cliagent daemon in the foreground")
	}
	defer bus.Close()
	mgr := bus.Object("org.freedesktop.systemd1", "/org/freedesktop/systemd1")
	call := func(method string, args ...any) *dbus.Call {
		return mgr.CallWithContext(ctx, manager+"."+method, 0, args...)
	}
	if action == "install" || action == "uninstall" {
		old, err := os.ReadFile(unitPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err == nil && !bytes.HasPrefix(old, []byte(unitMarker)) {
			return "", errors.New("an unmanaged cliagent.service already exists")
		}
	}
	switch action {
	case "install":
		if err := os.MkdirAll(filepath.Dir(unitPath), 0755); err != nil {
			return "", err
		}
		unit := unitMarker + "[Unit]\nDescription=CLIRelay Companion\n\n[Service]\nType=exec\nExecStart=" + quoteSystemd(binary) +
			" daemon --background\nRestart=on-failure\nRestartSec=10\nUMask=0077\n\n[Install]\nWantedBy=default.target\n"
		if err := files.Write(unitPath, []byte(unit), 0644); err != nil {
			return "", err
		}
		if err := call("EnableUnitFiles", []string{unitName}, false, false).Err; err != nil {
			return "", err
		}
		if err := call("Reload").Err; err != nil {
			return "", err
		}
		return "systemd user service enabled", nil
	case "start", "stop":
		method := "StartUnit"
		if action == "stop" {
			method = "StopUnit"
		}
		return "", systemdJob(ctx, bus, mgr, method)
	case "uninstall":
		if _, err := os.Stat(unitPath); errors.Is(err, os.ErrNotExist) {
			return "systemd user service already absent", nil
		}
		if err := systemdJob(ctx, bus, mgr, "StopUnit"); err != nil && !isMissingUnit(err) {
			return "", err
		}
		if err := call("DisableUnitFiles", []string{unitName}, false).Err; err != nil {
			return "", err
		}
		if err := os.Remove(unitPath); err != nil {
			return "", err
		}
		return "systemd user service removed", call("Reload").Err
	case "status":
		var enabled string
		if err := call("GetUnitFileState", unitName).Store(&enabled); err != nil {
			if isMissingUnit(err) {
				return "systemd user service is not installed", nil
			}
			return "", err
		}
		var unit dbus.ObjectPath
		if err := call("GetUnit", unitName).Store(&unit); err != nil {
			if isMissingUnit(err) {
				return enabled + ", inactive", nil
			}
			return "", err
		}
		state, err := bus.Object("org.freedesktop.systemd1", unit).GetProperty("org.freedesktop.systemd1.Unit.ActiveState")
		if err != nil {
			return "", err
		}
		return enabled + ", " + fmt.Sprint(state.Value()), nil
	default:
		return "", errors.New("unknown service command")
	}
}

func isMissingUnit(err error) bool {
	var dbusErr dbus.Error
	if errors.As(err, &dbusErr) {
		return dbusErr.Name == "org.freedesktop.systemd1.NoSuchUnit" || dbusErr.Name == "org.freedesktop.DBus.Error.FileNotFound"
	}
	return false
}

func systemdJob(ctx context.Context, bus *dbus.Conn, mgr dbus.BusObject, method string) error {
	signals := make(chan *dbus.Signal, 32)
	bus.Signal(signals)
	defer bus.RemoveSignal(signals)
	if err := bus.AddMatchSignalContext(ctx, dbus.WithMatchSender("org.freedesktop.systemd1"),
		dbus.WithMatchInterface(manager), dbus.WithMatchMember("JobRemoved")); err != nil {
		return err
	}
	if err := mgr.CallWithContext(ctx, manager+".Subscribe", 0).Err; err != nil {
		return err
	}
	var job dbus.ObjectPath
	if err := mgr.CallWithContext(ctx, manager+"."+method, 0, unitName, "replace").Store(&job); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case signal, ok := <-signals:
			if !ok {
				return errors.New("systemd connection closed before the job finished")
			}
			if len(signal.Body) != 4 || signal.Body[1] != job {
				continue
			}
			if signal.Body[3] != "done" {
				return errors.New("systemd did not complete the service operation")
			}
			return nil
		}
	}
}

func Notify(ctx context.Context, title, body string) error {
	bus, err := SessionBus(ctx)
	if err != nil {
		return err
	}
	defer bus.Close()
	return bus.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications").CallWithContext(ctx,
		"org.freedesktop.Notifications.Notify", 0, "CLIRelay Companion", uint32(0), "dialog-warning",
		title, body, []string{}, map[string]dbus.Variant{}, int32(-1)).Err
}

func Environment(ctx context.Context, action, key string) error {
	if !validEnvironmentKey(key) {
		return errors.New("key has unsupported characters for machine-wide environment installation")
	}
	if os.Geteuid() == 0 || action == "status" || action == "check" {
		return editEnvironment("/etc/environment", action, key)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/sudo", "--", exe, "internal-environment", action)
	cmd.Stdin = strings.NewReader(key + "\n")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return errors.New("machine-wide environment operation failed; check sudo or an existing CLIRELAY_API_KEY")
	}
	return nil
}

func EnvironmentHelper(args []string) error {
	if os.Geteuid() != 0 || len(args) != 1 {
		return errors.New("the environment helper requires root")
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 1026))
	if err != nil {
		return err
	}
	defer clear(data)
	key := strings.TrimSuffix(string(data), "\n")
	if !validEnvironmentKey(key) {
		return errors.New("invalid environment key format")
	}
	return editEnvironment("/etc/environment", args[0], key)
}

func editEnvironment(path, action, key string) error {
	if action != "status" && action != "check" {
		lock, err := os.OpenFile(path+".cliagent.lock", os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
		if err != nil {
			return err
		}
		defer lock.Close()
		if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
			return err
		}
	}
	mode := os.FileMode(0644)
	st, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var content []byte
	if err == nil {
		if !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 {
			return errors.New("unexpected /etc/environment file type or permissions")
		}
		mode = st.Mode().Perm()
		content, err = os.ReadFile(path)
		if err != nil {
			return err
		}
	}
	lines := strings.SplitAfter(string(content), "\n")
	line := environmentName + "=" + key
	found := -1
	for i, current := range lines {
		entry := strings.TrimSpace(current)
		if strings.HasPrefix(entry, "export ") || strings.HasPrefix(entry, "export\t") {
			entry = strings.TrimSpace(entry[len("export"):])
		}
		name, _, hasValue := strings.Cut(entry, "=")
		if !hasValue || strings.TrimSpace(name) != environmentName {
			continue
		}
		if action == "replace" {
			lines[i] = ""
			continue
		}
		if found >= 0 || strings.TrimRight(current, "\r\n") != line {
			return ErrEnvironmentExists
		}
		found = i
	}
	switch action {
	case "check":
		if found >= 0 {
			return ErrEnvironmentExists
		}
		return nil
	case "set", "replace":
		if action == "replace" {
			content = []byte(strings.Join(lines, ""))
		}
		if found >= 0 {
			return nil
		}
		var next bytes.Buffer
		next.Write(content)
		if len(content) > 0 && content[len(content)-1] != '\n' {
			next.WriteByte('\n')
		}
		next.WriteString(line + "\n")
		return files.Write(path, next.Bytes(), mode)
	case "restore":
		if found < 0 {
			return nil
		}
		lines[found] = ""
		return files.Write(path, []byte(strings.Join(lines, "")), mode)
	case "status":
		if found < 0 {
			return ErrEnvironmentMissing
		}
		return nil
	default:
		return errors.New("invalid environment operation")
	}
}

func ShutdownSignals() []os.Signal              { return []os.Signal{os.Interrupt, unix.SIGTERM} }
func SessionShutdown(context.CancelFunc) func() { return func() {} }
func ExecutableName() string                    { return "cliagent" }
func DetachConsole()                            {}

func NotifyTimeout() time.Duration { return 5 * time.Second }
