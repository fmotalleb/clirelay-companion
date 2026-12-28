package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/codex"
	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"github.com/fmotalleb/clirelay-companion/internal/portal"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
)

func (a application) codex(ctx context.Context, command string, args []string) error {
	f := a.flags("codex " + command)
	var mode, keyID, model string
	var acknowledge bool
	if command == "configure" {
		f.StringVar(&mode, "mode", "", "configure cli, desktop, or both")
		f.StringVar(&keyID, "key-id", "", "select an active CLIRelay key by ID")
		f.StringVar(&model, "model", "", "gateway model ID")
		f.BoolVar(&acknowledge, "allow-machine-env", false, "acknowledge the machine-wide plaintext environment key")
	}
	if err := parse(f, args); err != nil {
		return err
	}
	if command != "status" {
		unlock, err := vault.Lock(a.dir)
		if err != nil {
			return err
		}
		defer unlock()
	}
	store, data, err := a.open(true)
	if err != nil {
		return err
	}
	defer store.Close()
	switch command {
	case "configure":
		if mode == "" && data.Codex != nil {
			mode = data.Codex.Mode
		}
		if mode == "" {
			mode = "cli"
		}
		return a.configureCodex(ctx, store, data, mode, keyID, model, a.tty(), acknowledge)
	case "status":
		if data.Codex == nil {
			return errors.New("Codex has no cliagent configuration")
		}
		if err := codex.Status(data.Codex); err != nil {
			return err
		}
		if err := platform.Environment(ctx, "status", data.Codex.Key); err != nil {
			return err
		}
		fmt.Fprintf(a.out, "Codex %s configured for %s.\n", data.Codex.Mode, data.Codex.Model)
		if os.Getenv("CLIRELAY_API_KEY") != data.Codex.Key {
			fmt.Fprintln(a.out, "This process has no matching environment variable. Sign out and back in.")
		}
		return nil
	case "restore":
		if data.Codex == nil {
			return errors.New("Codex has no cliagent configuration")
		}
		if err := codex.Preview(data.Codex, true); err != nil {
			return err
		}
		if err := platform.Environment(ctx, "restore", data.Codex.Key); err != nil {
			return err
		}
		if err := codex.Apply(data.Codex, true); err != nil {
			return err
		}
		data.Codex, data.Config.KeyID = nil, ""
		if err := store.Save(data); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Codex settings restored. Sign out and back in to clear the inherited key.")
		return nil
	default:
		return errors.New("unknown Codex command")
	}
}

func (a application) configureCodex(ctx context.Context, store *vault.Store, data *vault.Data, mode, keyID, model string, interactive, acknowledge bool) error {
	if !codex.ValidMode(mode) {
		return errors.New("Codex mode must be cli, desktop, or both")
	}
	if !acknowledge {
		if !interactive {
			return errors.New("use --allow-machine-env to acknowledge machine-wide key storage")
		}
		ok, err := a.confirm("Store the key in the machine-wide environment? Other local users may read it. On Windows setx also receives it as an argument.", false)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("Codex configuration cancelled")
		}
	}
	if data.Codex != nil {
		if mode != data.Codex.Mode || model != "" && model != data.Codex.Model ||
			keyID != "" && keyID != data.Config.KeyID {
			return errors.New("restore the existing Codex settings before changing mode, key, or model")
		}
	} else {
		if err := a.planCodex(ctx, store, data, mode, keyID, model, interactive); err != nil {
			return err
		}
	}
	state := data.Codex
	if err := codex.Preview(state, false); err != nil {
		return err
	}
	if err := platform.Environment(ctx, "set", state.Key); err != nil {
		return err
	}
	if err := codex.Apply(state, false); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Codex configured.", codex.Guidance(state))
	return nil
}

func (a application) planCodex(ctx context.Context, store *vault.Store, data *vault.Data, mode, keyID, model string, interactive bool) error {
	client, err := portal.New(data.Config.Portal)
	if err != nil {
		return err
	}
	var key portal.Key
	var secret string
	err = client.Authenticated(ctx, &data.Session, func(next portal.Session) error {
		data.Session = next
		return store.Save(data)
	}, func(token string) error {
		keys, err := client.Keys(ctx, token)
		if err != nil {
			return err
		}
		key, err = a.selectKey(keys, keyID, interactive)
		if err != nil {
			return err
		}
		secret, err = client.Secret(ctx, token, key.ID)
		return err
	})
	if err != nil {
		return err
	}
	models, err := client.Models(ctx, secret)
	if err != nil {
		return err
	}
	if model == "" {
		switch {
		case len(models) == 1:
			model = models[0]
		case interactive:
			fmt.Fprintln(a.out, "Available model IDs:")
			for _, id := range models {
				fmt.Fprintf(a.out, "  %q\n", id)
			}
			model, err = a.line("Codex model ID: ")
			if err != nil {
				return err
			}
		default:
			return errors.New("the key can use multiple models; specify --model")
		}
	}
	if !slices.Contains(models, model) {
		return errors.New("the selected model is not available for this key")
	}
	home, err := codex.Home()
	if err != nil {
		return err
	}
	state := &vault.CodexState{Home: home, ProviderID: codex.ProviderID, Model: model, Mode: mode, Gateway: client.GatewayURL(), Key: secret}
	if err := codex.Plan(state); err != nil {
		return err
	}
	if err := platform.Environment(ctx, "check", secret); err != nil {
		return err
	}
	// Save the original settings before touching either external destination so
	// configure and restore can recover from a partial operation.
	data.Config.KeyID = key.ID
	data.Codex = state
	return store.Save(data)
}

func (a application) selectKey(keys []portal.Key, id string, interactive bool) (portal.Key, error) {
	keys = slices.DeleteFunc(keys, func(k portal.Key) bool { return !k.Active(time.Now()) })
	if id == "" && len(keys) == 1 {
		return keys[0], nil
	}
	if id == "" {
		for _, k := range keys {
			if k.Default {
				return k, nil
			}
		}
		if len(keys) == 0 {
			return portal.Key{}, errors.New("no active, unexpired portal keys; create or enable a key in the portal")
		}
		if !interactive {
			return portal.Key{}, errors.New("several active keys are available; specify --key-id")
		}
		fmt.Fprintln(a.out, "Active key IDs:")
		for _, k := range keys {
			fmt.Fprintf(a.out, "  %q\n", k.ID)
		}
		raw, err := a.line("Key ID: ")
		if err != nil {
			return portal.Key{}, err
		}
		id = strings.TrimSpace(raw)
	}
	for _, k := range keys {
		if k.ID == id {
			return k, nil
		}
	}
	return portal.Key{}, errors.New("the selected portal key is unavailable")
}
