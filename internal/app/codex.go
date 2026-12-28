package app

import (
	"context"
	"errors"
	"flag"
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

type codexOptions struct {
	mode, profile, keyID, model string
	allowMachineEnv, replaceEnv bool
	fromSetup                   bool
}

func (o *codexOptions) flags(f *flag.FlagSet) {
	f.StringVar(&o.profile, "profile", "", "shared Codex CLI profile and desktop provider name (default clirelay)")
	f.StringVar(&o.model, "model", "", "gateway model ID (default newest available)")
	f.StringVar(&o.keyID, "key-id", "", "select an active CLIRelay key by ID")
	f.BoolVar(&o.allowMachineEnv, "allow-machine-env", false, "acknowledge the machine-wide plaintext environment key")
	f.BoolVar(&o.replaceEnv, "replace-env", false, "allow replacement of an existing machine-wide CLIRELAY_API_KEY")
}

func (a application) codex(ctx context.Context, command string, args []string) error {
	f := a.flags("codex " + command)
	var opts codexOptions
	switch command {
	case "configure":
		f.StringVar(&opts.mode, "mode", "", "configure cli, desktop, or both")
		opts.flags(f)
	case "restore", "status":
	default:
		return errors.New("unknown Codex command")
	}
	if err := parse(f, args); err != nil {
		return err
	}
	if opts.mode != "" && !codex.ValidMode(opts.mode) {
		return errors.New("Codex mode must be cli, desktop, or both")
	}
	if opts.profile != "" {
		if err := codex.ValidateProfile(opts.profile); err != nil {
			return err
		}
	}
	if command == "status" {
		store, data, err := a.open(true)
		if err != nil {
			return err
		}
		defer store.Close()
		if data.Codex == nil {
			return errors.New("Codex has no cliagent configuration")
		}
		if err := codex.Status(data.Codex); err != nil {
			return err
		}
		if err := a.env(ctx, "status", data.Codex.Key); err != nil {
			return err
		}
		fmt.Fprintf(a.out, "Codex %s configured for %s.\n", data.Codex.Mode, data.Codex.Model)
		fmt.Fprintln(a.out, "Codex profile:", codex.Profile(data.Codex))
		if data.Codex.ProviderID != codex.Profile(data.Codex) {
			fmt.Fprintln(a.out, "Legacy provider:", data.Codex.ProviderID)
		}
		if os.Getenv("CLIRELAY_API_KEY") != data.Codex.Key {
			fmt.Fprintln(a.out, "This process has no matching environment variable. Sign out and back in.")
		}
		return nil
	}
	if _, err := vault.ReadMode(a.dir); errors.Is(err, os.ErrNotExist) {
		if command == "restore" {
			return errors.New("Codex has no cliagent configuration")
		}
		if !a.tty() {
			return errors.New("run cliagent setup first")
		}
		fmt.Fprintln(a.err, "Sign in to CLIRelay first. Starting setup.")
		setupArgs := []string{
			"--profile", opts.profile, "--model", opts.model, "--key-id", opts.keyID,
			"--allow-machine-env=" + fmt.Sprint(opts.allowMachineEnv),
			"--replace-env=" + fmt.Sprint(opts.replaceEnv),
		}
		if opts.mode != "" {
			setupArgs = append(setupArgs, "--codex-cli="+fmt.Sprint(opts.mode != "desktop"), "--codex-desktop="+fmt.Sprint(opts.mode != "cli"))
		}
		return a.setup(ctx, setupArgs)
	}
	pass, err := a.editPassphrase(false)
	if err != nil {
		return err
	}
	defer clear(pass)
	unlock, err := a.edit(ctx, pass)
	if err != nil {
		return err
	}
	defer unlock()
	store, data, err := vault.Open(a.dir, pass)
	if err != nil {
		return err
	}
	defer store.Close()
	if command == "restore" {
		return a.restoreCodex(ctx, store, data)
	}
	return a.configureCodex(ctx, store, data, opts, a.tty())
}

func (a application) env(ctx context.Context, action, key string) error {
	if a.environment != nil {
		return a.environment(ctx, action, key)
	}
	return platform.Environment(ctx, action, key)
}

func (a application) restoreCodex(ctx context.Context, store *vault.Store, data *vault.Data) error {
	if data.Codex == nil {
		return errors.New("Codex has no cliagent configuration")
	}
	changes, err := codex.Prepare(data.Codex, nil)
	if err != nil {
		return err
	}
	if err := changes.Commit(); err != nil {
		return err
	}
	err = a.env(ctx, "status", data.Codex.Key)
	if err == nil {
		fmt.Fprintln(a.err, "Removing the managed machine-wide CLIRELAY_API_KEY. Your system may request elevation.")
		err = a.env(ctx, "restore", data.Codex.Key)
	}
	if errors.Is(err, platform.ErrEnvironmentExists) {
		fmt.Fprintln(a.err, "Keeping the machine-wide key because it was changed outside cliagent.")
	} else if err != nil && !errors.Is(err, platform.ErrEnvironmentMissing) {
		return errors.Join(err, changes.Rollback())
	}
	data.Codex, data.Config.KeyID = nil, ""
	if data.Setup != nil {
		data.Setup.CLI, data.Setup.Desktop = false, false
	}
	if err := store.Save(data); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Codex settings restored. Sign out and back in to refresh the environment.")
	return nil
}

func (a application) configureCodex(ctx context.Context, store *vault.Store, data *vault.Data, o codexOptions, interactive bool) error {
	if o.mode == "" && data.Codex != nil {
		o.mode = data.Codex.Mode
	}
	if o.mode == "" {
		o.mode = "cli"
	}
	if !codex.ValidMode(o.mode) {
		return errors.New("Codex mode must be cli, desktop, or both")
	}
	if o.profile == "" {
		o.profile = codex.Profile(data.Codex)
		if interactive {
			name, err := a.line("Codex profile [" + o.profile + "]: ")
			if err != nil {
				return err
			}
			if name != "" {
				o.profile = name
			}
		}
	}
	if err := codex.ValidateProfile(o.profile); err != nil {
		return err
	}
	client, err := portal.New(data.Config.Portal)
	if err != nil {
		return err
	}
	key, secret, err := a.codexKey(ctx, client, store, data, o.keyID, interactive)
	if errors.Is(err, portal.ErrReauthenticate) && interactive {
		fmt.Fprintln(a.err, "Your portal session expired. Signing in again as", data.Config.Username)
		var password []byte
		password, err = a.secret("Portal password: ", true)
		if err != nil {
			return err
		}
		var session portal.Session
		session, err = client.Login(ctx, data.Config.Username, string(password))
		clear(password)
		if err != nil {
			return err
		}
		if session.User.ID != data.Session.User.ID {
			return errors.New("portal account identity changed")
		}
		data.Session, data.Reauth = session, false
		if err := store.Save(data); err != nil {
			return err
		}
		key, secret, err = a.codexKey(ctx, client, store, data, o.keyID, interactive)
	}
	if err != nil {
		return err
	}
	models, err := client.Models(ctx, secret)
	if err != nil {
		return err
	}
	if o.model == "" {
		o.model = models[0]
		if o.fromSetup && data.Codex != nil && slices.Contains(models, data.Codex.Model) {
			o.model = data.Codex.Model
		}
		if interactive && len(models) > 1 {
			fmt.Fprintln(a.out, "Available model IDs:")
			for _, id := range models {
				fmt.Fprintf(a.out, "  %q\n", id)
			}
			raw, err := a.line(fmt.Sprintf("Codex model ID [%s]: ", o.model))
			if err != nil {
				return err
			}
			if raw != "" {
				o.model = raw
			}
		}
	}
	if !slices.Contains(models, o.model) {
		return errors.New("the selected model is not available for this key")
	}
	home, err := codex.Home()
	if err != nil {
		return err
	}
	state := &vault.CodexState{Home: home, Profile: o.profile, Model: o.model, Mode: o.mode, Gateway: client.GatewayURL(), Key: secret}
	changes, err := codex.Prepare(data.Codex, state)
	if err != nil {
		return err
	}
	action, err := a.environmentAction(ctx, data.Codex, secret, o, interactive)
	if err != nil {
		return err
	}
	if o.mode != "cli" {
		fmt.Fprintf(a.err, "Setting the shared Codex desktop and CLI defaults to %s and %s.\n", o.profile, o.model)
	}
	if data.Codex != nil {
		fmt.Fprintln(a.err, "Updating the previous cliagent Codex settings.")
	}
	if err := changes.Commit(); err != nil {
		return err
	}
	// Record ownership before elevation. If the terminal is interrupted at
	// the prompt, another configure or restore can recognize the new files.
	previous := *data
	if data.Setup != nil {
		prefs := *data.Setup
		prefs.CLI, prefs.Desktop = o.mode != "desktop", o.mode != "cli"
		data.Setup = &prefs
	}
	data.Config.KeyID = key.ID
	data.Codex = state
	data.Reauth = false
	if err := store.Save(data); err != nil {
		*data = previous
		return errors.Join(err, changes.Rollback())
	}
	if action != "" {
		fmt.Fprintln(a.err, "Writing the machine-wide CLIRELAY_API_KEY. Your system may request elevation.")
		if err := a.env(ctx, action, secret); err != nil {
			*data = previous
			return errors.Join(err, changes.Rollback(), store.Save(data))
		}
	}
	fmt.Fprintln(a.out, "Codex configured for", state.Model+".", codex.Guidance(state))
	if action != "" || os.Getenv("CLIRELAY_API_KEY") != secret {
		fmt.Fprintln(a.out, "Sign out of your OS session and back in so Codex inherits the new environment variable.")
	}
	return nil
}

func (a application) environmentAction(ctx context.Context, old *vault.CodexState, key string, o codexOptions, interactive bool) (string, error) {
	err := a.env(ctx, "status", key)
	if err == nil && old != nil && old.Key == key && !o.replaceEnv {
		fmt.Fprintln(a.err, "The installed CLIRELAY_API_KEY already matches the selected key. Keeping it.")
		return "", nil
	}
	exists := err == nil || errors.Is(err, platform.ErrEnvironmentExists)
	if !exists && !errors.Is(err, platform.ErrEnvironmentMissing) {
		return "", err
	}
	action := "set"
	if exists {
		action = "replace"
	}
	if o.allowMachineEnv && (!exists || o.replaceEnv) {
		return action, nil
	}
	if !interactive {
		if exists {
			return "", errors.New("CLIRELAY_API_KEY exists. Use --allow-machine-env --replace-env to replace it")
		}
		return "", errors.New("use --allow-machine-env to acknowledge machine-wide key storage")
	}
	prompt := "Store the key in the machine-wide environment?"
	if exists {
		prompt = "CLIRELAY_API_KEY already exists. Replace the previous machine-wide value with the selected key?"
	}
	ok, err := a.confirm(prompt+" Other local users may read it. On Windows setx also receives it as an argument.", o.fromSetup)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New("Codex configuration cancelled")
	}
	return action, nil
}

func (a application) codexKey(ctx context.Context, client *portal.Client, store *vault.Store, data *vault.Data, id string, interactive bool) (portal.Key, string, error) {
	var key portal.Key
	var secret string
	err := client.Authenticated(ctx, &data.Session, func(next portal.Session) error {
		data.Session = next
		return store.Save(data)
	}, func(token string) error {
		keys, err := client.Keys(ctx, token)
		if err != nil {
			return err
		}
		if id == "" && data.Config.KeyID != "" {
			for _, k := range keys {
				if k.ID == data.Config.KeyID && k.Active(time.Now()) {
					id = k.ID
					break
				}
			}
		}
		key, err = a.selectKey(keys, id, interactive)
		if err != nil {
			return err
		}
		secret, err = client.Secret(ctx, token, key.ID)
		return err
	})
	return key, secret, err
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
