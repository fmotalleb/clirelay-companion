package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/localapi"
	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
)

// edit serializes interactive writers and requests a handoff from a running
// daemon. It never interrupts a refresh that is consuming a single-use token.
func (a application) edit(ctx context.Context, pass []byte) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	gate, err := vault.EditLock(ctx, a.dir)
	if err != nil {
		return nil, err
	}
	unlock, err := vault.Lock(a.dir)
	if err == nil {
		return func() { unlock(); gate() }, nil
	}
	if !errors.Is(err, vault.ErrBusy) {
		gate()
		return nil, err
	}

	store, data, err := vault.Open(a.dir, pass)
	if err != nil {
		gate()
		return nil, err
	}
	store.Close()
	client := localapi.New(data.Config.Port, data.Token)
	fmt.Fprintln(a.err, "Pausing quota polling for the update. The daemon will resume automatically.")
	legacy := false
	err = client.Pause(ctx)
	if errors.Is(err, localapi.ErrLegacyDaemon) {
		state, statusErr := platform.Service(ctx, "status", "")
		if statusErr != nil || !(strings.HasSuffix(state, ", active") || strings.HasSuffix(state, "task running")) {
			gate()
			return nil, errors.New("the running foreground daemon predates live updates. Restart it once with the new binary")
		}
		fmt.Fprintln(a.err, "Restarting the older cliagent service to apply the update.")
		err = client.Stop(ctx)
		legacy = err == nil
	}
	if err != nil {
		gate()
		return nil, err
	}
	unlock, err = vault.WaitLock(ctx, a.dir)
	if err != nil {
		gate()
		return nil, err
	}
	return func() {
		unlock()
		gate()
		if legacy {
			restartCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if _, err := platform.Service(restartCtx, "start", ""); err != nil {
				fmt.Fprintln(a.err, "Could not restart the service:", err)
			}
		}
	}, nil
}

func (a application) editPassphrase(fromStdin bool) ([]byte, error) {
	mode, err := vault.ReadMode(a.dir)
	if err != nil || mode != "passphrase" {
		return nil, nil
	}
	return a.secret("Vault passphrase: ", !fromStdin)
}
