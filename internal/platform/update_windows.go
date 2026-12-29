package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/fmotalleb/clirelay-companion/internal/files"
	"github.com/fmotalleb/clirelay-companion/internal/update"
	"golang.org/x/sys/windows"
)

const updateIcon = 2
const updateMessage = 0x8001 // WM_APP + 1
var updateClicked = make(chan struct{}, 1)

func Downloads() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_Downloads, 0)
}

func NotifyUpdate(ctx context.Context, title, body string) (bool, error) {
	if err := showNotification(ctx, title, body, updateIcon); err != nil {
		return false, err
	}
	defer func() {
		data := notifyData{Window: windowHandle.Load(), ID: updateIcon}
		data.Size = uint32(unsafe.Sizeof(data))
		notifyIcon.Call(2, uintptr(unsafe.Pointer(&data)))
	}()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-updateClicked:
		return true, nil
	}
}

// A running Windows image may be renamed even when it cannot be replaced.
// Stage the new image before moving the old one and restore it on failure.
func copyExecutable(source, dest string) error {
	cleanupPreviousImages(dest)
	err := files.Copy(source, dest)
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return err
	}
	if _, statErr := os.Stat(dest); statErr != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dest), ".cliagent-upgrade-")
	if err != nil {
		return err
	}
	defer os.Remove(stage)
	next, old := filepath.Join(stage, "new.exe"), filepath.Join(stage, "old.exe")
	defer os.Remove(next)
	if err := files.Copy(source, next); err != nil {
		return err
	}
	if err := os.Rename(dest, old); err != nil {
		return err
	}
	if err := os.Rename(next, dest); err != nil {
		return errors.Join(err, os.Rename(old, dest))
	}
	// If Windows still has the old image mapped, retry cleanup on the
	// next upgrade. Never discard the backup when rollback failed.
	_ = os.Remove(old)
	return nil
}

func cleanupPreviousImages(dest string) {
	if _, err := update.Installed(dest); err != nil {
		return
	}
	dir := filepath.Dir(dest)
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), ".cliagent-upgrade-") {
			continue
		}
		stage := filepath.Join(dir, entry.Name())
		old := filepath.Join(stage, "old.exe")
		if _, err := update.Installed(old); err == nil {
			_ = os.Remove(old)
			_ = os.Remove(stage)
		}
	}
}
