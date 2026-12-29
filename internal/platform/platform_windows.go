package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const machineEnvironment = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`

var (
	user32             = windows.NewLazySystemDLL("user32.dll")
	kernel32           = windows.NewLazySystemDLL("kernel32.dll")
	shell32            = windows.NewLazySystemDLL("shell32.dll")
	sendMessageTimeout = user32.NewProc("SendMessageTimeoutW")
	notifyIcon         = shell32.NewProc("Shell_NotifyIconW")
	windowHandle       atomic.Uintptr
)

func CommandPath(system bool) (string, error) {
	if system {
		return "", errors.New("use current-user command installation on Windows")
	}
	dir, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cliagent", "bin", ExecutableName()), nil
}

func InstallCommand() (string, error) {
	pathname, err := CommandPath(false)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(pathname)
	exe, err := installBinary(pathname)
	if err != nil {
		return "", err
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, "Environment", registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return "", err
	}
	defer k.Close()
	path, kind, err := k.GetStringValue("Path")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return "", err
	}
	for part := range strings.SplitSeq(path, ";") {
		expanded, err := registry.ExpandString(strings.Trim(strings.TrimSpace(part), "\""))
		if err == nil && strings.EqualFold(filepath.Clean(expanded), dir) {
			return exe, nil
		}
	}
	if path != "" && !strings.HasSuffix(path, ";") {
		path += ";"
	}
	path += dir
	if kind == registry.EXPAND_SZ {
		err = k.SetExpandStringValue("Path", path)
	} else {
		err = k.SetStringValue("Path", path)
	}
	if err != nil {
		return "", err
	}
	broadcastEnvironment()
	return exe, nil
}

func InstallSystemCommand() (string, error) {
	return "", errors.New("use current-user command installation on Windows")
}

func broadcastEnvironment() {
	label, _ := windows.UTF16PtrFromString("Environment")
	sendMessageTimeout.Call(0xffff, 0x001a, 0, uintptr(unsafe.Pointer(label)), 2, 1500, 0)
	runtime.KeepAlive(label)
}

func Environment(ctx context.Context, action, key string) error {
	if !validEnvironmentKey(key) {
		return errors.New("key has unsupported characters or exceeds the 1024-character setx limit")
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, machineEnvironment, registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	actual, _, err := k.GetStringValue(environmentName)
	k.Close()
	exists := err == nil
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	if exists && actual != key && action != "replace" {
		return ErrEnvironmentExists
	}
	if action == "status" {
		if !exists {
			return ErrEnvironmentMissing
		}
		return nil
	}
	if action == "check" {
		if exists {
			return ErrEnvironmentExists
		}
		return nil
	}
	if action == "restore" && !exists || action == "set" && exists {
		return nil
	}
	switch action {
	case "set", "replace":
		dir, err := windows.GetSystemDirectory()
		if err != nil {
			return err
		}
		path := filepath.Join(dir, "setx.exe")
		if windows.GetCurrentProcessToken().IsElevated() {
			err = exec.CommandContext(ctx, path, environmentName, key, "/M").Run()
		} else {
			err = elevate(path, environmentName+" "+key+" /M")
		}
		if err != nil {
			return errors.New("setx could not register the machine-wide key, check the Windows elevation prompt")
		}
		if err := Environment(ctx, "status", key); err != nil {
			return err
		}
	case "restore":
		if !windows.GetCurrentProcessToken().IsElevated() {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			digest := sha256.Sum256([]byte(key))
			return elevate(exe, "internal-environment restore "+hex.EncodeToString(digest[:]))
		}
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, machineEnvironment, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			return err
		}
		defer k.Close()
		actual, _, err := k.GetStringValue(environmentName)
		if err != nil || actual != key {
			return errors.New("machine-wide CLIRELAY_API_KEY changed before restore")
		}
		if err := k.DeleteValue(environmentName); err != nil {
			return err
		}
	default:
		return errors.New("invalid environment operation")
	}
	broadcastEnvironment()
	return nil
}

// Use the native UAC prompt and wait for completion before committing TOML.
func elevate(path, args string) error {
	type shellExecuteInfo struct {
		Size, Mask                        uint32
		Window                            uintptr
		Verb, File, Parameters, Directory *uint16
		Show                              int32
		Instance, IDList                  uintptr
		Class                             *uint16
		ClassKey                          uintptr
		HotKey                            uint32
		Icon                              uintptr
		Process                           windows.Handle
	}
	info := shellExecuteInfo{Mask: 0x40 | 0x100, Verb: windows.StringToUTF16Ptr("runas"), File: windows.StringToUTF16Ptr(path), Parameters: windows.StringToUTF16Ptr(args)}
	info.Size = uint32(unsafe.Sizeof(info))
	ok, _, _ := shell32.NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 || info.Process == 0 {
		return errors.New("Windows elevation was cancelled or unavailable")
	}
	defer windows.CloseHandle(info.Process)
	if _, err := windows.WaitForSingleObject(info.Process, windows.INFINITE); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.Process, &code); err != nil || code != 0 {
		return errors.New("elevated environment operation failed")
	}
	return nil
}

func EnvironmentHelper(args []string) error {
	if !windows.GetCurrentProcessToken().IsElevated() || len(args) != 2 || args[0] != "restore" {
		return errors.New("invalid environment helper invocation")
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, machineEnvironment, registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	key, _, err := k.GetStringValue(environmentName)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(key))
	if hex.EncodeToString(digest[:]) != args[1] {
		return ErrEnvironmentExists
	}
	return Environment(context.Background(), "restore", key)
}

type automation struct{ values []*ole.VARIANT }

func (a *automation) capture(v *ole.VARIANT, err error) (*ole.VARIANT, error) {
	if v != nil {
		a.values = append(a.values, v)
	}
	return v, err
}

func (a *automation) close() {
	for i := len(a.values) - 1; i >= 0; i-- {
		_ = a.values[i].Clear()
	}
}

func (a *automation) method(d *ole.IDispatch, name string, args ...any) (*ole.VARIANT, error) {
	return a.capture(oleutil.CallMethod(d, name, args...))
}

func (a *automation) property(d *ole.IDispatch, name string) (*ole.VARIANT, error) {
	return a.capture(oleutil.GetProperty(d, name))
}

func (a *automation) object(v *ole.VARIANT, err error) (*ole.IDispatch, error) {
	if err != nil {
		return nil, err
	}
	if v == nil || v.ToIDispatch() == nil {
		return nil, errors.New("Task Scheduler returned an invalid COM object")
	}
	return v.ToIDispatch(), nil
}

func (a *automation) set(d *ole.IDispatch, name string, value any) error {
	_, err := a.capture(oleutil.PutProperty(d, name, value))
	return err
}

func Service(ctx context.Context, action, binary string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		var hr *ole.OleError
		if !errors.As(err, &hr) || hr.Code() != 1 {
			return "", err
		}
	}
	defer ole.CoUninitialize()
	raw, err := oleutil.CreateObject("Schedule.Service")
	if err != nil {
		return "", err
	}
	defer raw.Release()
	svc, err := raw.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return "", err
	}
	defer svc.Release()
	a := &automation{}
	defer a.close()
	if _, err := a.method(svc, "Connect"); err != nil {
		return "", err
	}
	folder, err := a.object(a.method(svc, "GetFolder", `\`))
	if err != nil {
		return "", err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	sid := user.User.Sid.String()
	name := "CLIRelay Companion " + sid
	if action == "install" {
		return "Windows user logon task installed", installTask(a, svc, folder, binary, sid, name)
	}
	task, err := a.object(a.method(folder, "GetTask", name))
	if err != nil {
		var hr *ole.OleError
		if errors.As(err, &hr) && uint32(hr.Code()) == 0x80070002 {
			if action == "status" || action == "uninstall" {
				return "Windows user logon task is absent", nil
			}
			return "", errors.New("install the Windows user logon task first")
		}
		return "", err
	}
	switch action {
	case "start":
		_, err = a.method(task, "Run", nil)
		return "Windows user logon task started", err
	case "status":
		state, err := a.property(task, "State")
		if err != nil {
			return "", err
		}
		states := map[int64]string{0: "unknown", 1: "disabled", 2: "queued", 3: "ready", 4: "running"}
		return "Windows user logon task " + states[state.Val], nil
	case "uninstall":
		state, err := a.property(task, "State")
		if err != nil {
			return "", err
		}
		if state.Val == 4 || state.Val == 2 {
			return "", errors.New("stop the running Windows user logon task before uninstalling")
		}
		_, err = a.method(folder, "DeleteTask", name, int32(0))
		return "Windows user logon task removed", err
	default:
		return "", errors.New("use the authenticated daemon endpoint to stop the Windows task")
	}
}

func installTask(a *automation, svc, folder *ole.IDispatch, binary, sid, name string) error {
	task, err := a.object(a.method(svc, "NewTask", int32(0)))
	if err != nil {
		return err
	}
	principal, err := a.object(a.property(task, "Principal"))
	if err != nil {
		return err
	}
	settings, err := a.object(a.property(task, "Settings"))
	if err != nil {
		return err
	}
	triggers, err := a.object(a.property(task, "Triggers"))
	if err != nil {
		return err
	}
	logon, err := a.object(a.method(triggers, "Create", int32(9)))
	if err != nil {
		return err
	}
	actions, err := a.object(a.property(task, "Actions"))
	if err != nil {
		return err
	}
	run, err := a.object(a.method(actions, "Create", int32(0)))
	if err != nil {
		return err
	}
	for _, cfg := range []struct {
		obj   *ole.IDispatch
		field string
		value any
	}{
		{principal, "UserId", sid}, {principal, "LogonType", int32(3)}, {principal, "RunLevel", int32(0)},
		{settings, "ExecutionTimeLimit", "PT0S"}, {settings, "RestartInterval", "PT1M"}, {settings, "RestartCount", int32(3)},
		{settings, "MultipleInstances", int32(2)}, {settings, "DisallowStartIfOnBatteries", false}, {settings, "StopIfGoingOnBatteries", false},
		{logon, "UserId", sid}, {run, "Path", binary}, {run, "Arguments", "daemon --background"}, {run, "WorkingDirectory", filepath.Dir(binary)},
	} {
		if err := a.set(cfg.obj, cfg.field, cfg.value); err != nil {
			return fmt.Errorf("could not configure task property %s: %w", cfg.field, err)
		}
	}
	_, err = a.method(folder, "RegisterTaskDefinition", name, task, int32(6), sid, nil, int32(3), nil)
	return err
}

type notifyData struct {
	Size                uint32
	Window              uintptr
	ID, Flags, Callback uint32
	Icon                uintptr
	Tip                 [128]uint16
	State, StateMask    uint32
	Info                [256]uint16
	TimeoutOrVersion    uint32
	Title               [64]uint16
	InfoFlags           uint32
	GUID                windows.GUID
	BalloonIcon         uintptr
}

func Notify(ctx context.Context, title, body string) error {
	return showNotification(ctx, title, body, 1)
}

func showNotification(ctx context.Context, title, body string, id uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	handle := windowHandle.Load()
	if handle == 0 {
		return errors.New("Windows notification session unavailable")
	}
	data := notifyData{Window: handle, ID: id, Flags: 0x2 | 0x4 | 0x10, InfoFlags: 2}
	if id == updateIcon {
		data.Flags |= 1 // NIF_MESSAGE
		data.Callback = updateMessage
		data.InfoFlags = 1
	}
	data.Size = uint32(unsafe.Sizeof(data))
	data.Icon, _, _ = user32.NewProc("LoadIconW").Call(0, 32516)
	copy(data.Tip[:], windows.StringToUTF16("CLIRelay Companion"))
	copy(data.Title[:len(data.Title)-1], windows.StringToUTF16(title))
	copy(data.Info[:len(data.Info)-1], windows.StringToUTF16(body))
	ok, _, _ := notifyIcon.Call(1, uintptr(unsafe.Pointer(&data)))
	if ok == 0 {
		ok, _, _ = notifyIcon.Call(0, uintptr(unsafe.Pointer(&data)))
	}
	if ok == 0 {
		return errors.New("Windows shell could not accept the notification")
	}
	return nil
}

type windowClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClassExtra, WindowExtra            int32
	Instance, Icon, Cursor, Background uintptr
	Menu, Name                         *uint16
	SmallIcon                          uintptr
}

type windowMessage struct {
	Window         uintptr
	Message        uint32
	WParam, LParam uintptr
	Time           uint32
	X, Y           int32
	Private        uint32
}

func SessionShutdown(cancel context.CancelFunc) func() {
	ready, done := make(chan uintptr, 1), make(chan struct{})
	go runMessageWindow(cancel, ready, done)
	handle := <-ready
	return func() {
		if handle != 0 {
			user32.NewProc("PostMessageW").Call(handle, 0x0010, 0, 0)
		}
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}
}

func runMessageWindow(cancel context.CancelFunc, ready chan<- uintptr, done chan<- struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(done)
	name, _ := windows.UTF16PtrFromString("CLIRelayCompanionEvents")
	instance, _, _ := kernel32.NewProc("GetModuleHandleW").Call(0)
	def := user32.NewProc("DefWindowProcW")
	proc := windows.NewCallback(func(hwnd uintptr, msg uint32, wparam, lparam uintptr) uintptr {
		switch msg {
		case updateMessage:
			if wparam == updateIcon && lparam == 0x405 { // NIN_BALLOONUSERCLICK
				select {
				case updateClicked <- struct{}{}:
				default:
				}
			}
			return 0
		case 0x0011:
			return 1 // WM_QUERYENDSESSION
		case 0x0016: // WM_ENDSESSION
			if wparam != 0 {
				cancel()
			}
			return 0
		case 0x0010: // WM_CLOSE
			data := notifyData{Window: hwnd, ID: 1}
			data.Size = uint32(unsafe.Sizeof(data))
			notifyIcon.Call(2, uintptr(unsafe.Pointer(&data)))
			data.ID = updateIcon
			notifyIcon.Call(2, uintptr(unsafe.Pointer(&data)))
			user32.NewProc("DestroyWindow").Call(hwnd)
			return 0
		case 2: // WM_DESTROY
			user32.NewProc("PostQuitMessage").Call(0)
			return 0
		}
		res, _, _ := def.Call(hwnd, uintptr(msg), wparam, lparam)
		return res
	})
	class := windowClass{Proc: proc, Instance: instance, Name: name}
	class.Size = uint32(unsafe.Sizeof(class))
	atom, _, _ := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&class)))
	if atom == 0 {
		ready <- 0
		return
	}
	defer user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(name)), instance)
	handle, _, _ := user32.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, 0, instance, 0)
	windowHandle.Store(handle)
	defer windowHandle.Store(0)
	ready <- handle
	if handle == 0 {
		return
	}
	get := user32.NewProc("GetMessageW")
	dispatch := user32.NewProc("DispatchMessageW")
	for {
		var msg windowMessage
		result, _, _ := get.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(result) <= 0 {
			return
		}
		dispatch.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func ShutdownSignals() []os.Signal { return []os.Signal{os.Interrupt} }
func ExecutableName() string       { return "cliagent.exe" }
func NotifyTimeout() time.Duration { return 5 * time.Second }

func DetachConsole() {
	var processes [1]uint32
	count, _, _ := kernel32.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&processes[0])), 1)
	if count == 1 && processes[0] == uint32(os.Getpid()) {
		kernel32.NewProc("FreeConsole").Call()
	}
}
