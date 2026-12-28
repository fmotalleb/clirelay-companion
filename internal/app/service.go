package app

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/localapi"
	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
)

func (a application) service(ctx context.Context, command string, args []string) error {
	if err := parse(a.flags("service "+command), args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	switch command {
	case "install":
		mode, err := vault.ReadMode(a.dir)
		if err != nil {
			return errors.New("run cliagent setup before installing the service")
		}
		if mode == "passphrase" {
			return errors.New("automatic startup requires platform protection or an external Linux key file")
		}
		binary, err := a.register()
		if err != nil {
			return err
		}
		return a.installService(ctx, binary)
	case "start", "stop", "status", "uninstall":
	default:
		return errors.New("unknown service command")
	}
	if runtime.GOOS == "windows" && (command == "stop" || command == "uninstall") {
		if err := a.stopWindows(ctx, command == "uninstall"); err != nil {
			return err
		}
		if command == "stop" {
			return nil
		}
	}
	message, err := platform.Service(ctx, command, "")
	if err != nil {
		return err
	}
	if message != "" {
		fmt.Fprintln(a.out, message)
	} else {
		fmt.Fprintln(a.out, "Service operation completed.")
	}
	return nil
}

func (a application) installService(ctx context.Context, binary string) error {
	message, err := platform.Service(ctx, "install", binary)
	if err != nil {
		return fmt.Errorf("could not install service: %w", err)
	}
	fmt.Fprintln(a.out, message)
	if _, err := platform.Service(ctx, "start", ""); err != nil {
		return fmt.Errorf("service installed but could not start: %w", err)
	}
	store, data, err := a.open(false)
	if err != nil {
		return err
	}
	defer store.Close()
	client := localapi.New(data.Config.Port, data.Token)
	for {
		_, err := client.Status(ctx)
		if err == nil {
			fmt.Fprintln(a.out, "Daemon is listening.")
			return nil
		}
		if !errors.Is(err, localapi.ErrUnreachable) || !wait(ctx, 250*time.Millisecond) {
			return fmt.Errorf("service installed but daemon readiness could not be confirmed: %w", err)
		}
	}
}

func (a application) stopWindows(ctx context.Context, uninstall bool) error {
	state, err := platform.Service(ctx, "status", "")
	if err != nil {
		return err
	}
	if uninstall && state != "Windows user logon task running" && state != "Windows user logon task queued" {
		return nil
	}
	store, data, err := a.open(true)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := localapi.New(data.Config.Port, data.Token).Stop(ctx); err != nil {
		return err
	}
	for state == "Windows user logon task running" || state == "Windows user logon task queued" {
		if !wait(ctx, 250*time.Millisecond) {
			return ctx.Err()
		}
		state, err = platform.Service(ctx, "status", "")
		if err != nil {
			return err
		}
	}
	fmt.Fprintln(a.out, "Daemon stopped.")
	return nil
}
