package app

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/portal"
	"github.com/fmotalleb/clirelay-companion/internal/quota"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
)

type setupOptions struct {
	conf                                        vault.Config
	noninteractive, passphrase, passphraseStdin bool
	vault.SetupPreferences
	keyFile string
	codexOptions
}

func (o *setupOptions) defaults(saved *vault.Data, given map[string]bool) {
	// Fresh unattended installs require explicit Codex and startup flags.
	yes := !o.noninteractive
	prefs := vault.SetupPreferences{CLI: yes, Desktop: yes, Service: yes}
	if saved != nil {
		if !given["portal"] {
			o.conf.Portal = saved.Config.Portal
		}
		if !given["username"] {
			o.conf.Username = saved.Config.Username
		}
		if !given["port"] {
			o.conf.Port = saved.Config.Port
		}
		if !given["monitor"] {
			o.conf.Monitor = saved.Config.Monitor
		}
		if !given["threshold"] {
			o.conf.Threshold = saved.Config.Threshold
		}
		if saved.Setup != nil {
			prefs = *saved.Setup
		} else if saved.Codex != nil {
			// Vaults written before setup answers were saved still have a mode.
			prefs.CLI = saved.Codex.Mode != "desktop"
			prefs.Desktop = saved.Codex.Mode != "cli"
		}
	}
	if !given["codex-cli"] {
		o.CLI = prefs.CLI
	}
	if !given["codex-desktop"] {
		o.Desktop = prefs.Desktop
	}
	if !given["service"] {
		o.Service = prefs.Service
	}
}

func (a application) promptAccount(o *setupOptions, given map[string]bool) error {
	for _, field := range []struct {
		flag, label string
		value       *string
	}{
		{"portal", "CLIRelay portal URL", &o.conf.Portal},
		{"username", "Username", &o.conf.Username},
	} {
		if given[field.flag] {
			continue
		}
		prompt := field.label
		if *field.value != "" {
			prompt += " [" + *field.value + "]"
		}
		value, err := a.line(prompt + ": ")
		if err != nil {
			return err
		}
		if value != "" {
			*field.value = value
		}
	}
	return nil
}

func (a application) promptChoices(o *setupOptions, given map[string]bool, manualUnlock bool) error {
	for _, choice := range []struct {
		flag, prompt string
		value        *bool
	}{
		{"codex-cli", "Configure Codex CLI?", &o.CLI},
		{"codex-desktop", "Configure Codex desktop?", &o.Desktop},
		{"service", "Install and enable startup at login?", &o.Service},
		{"monitor", "Enable quota monitoring?", &o.conf.Monitor},
	} {
		if given[choice.flag] {
			continue
		}
		if choice.flag == "service" && manualUnlock {
			fmt.Fprintln(a.err, "Skipping automatic startup because the vault requires a passphrase.")
			continue
		}
		answer, err := a.confirm(choice.prompt, *choice.value)
		if err != nil {
			return err
		}
		*choice.value = answer
	}
	if !given["threshold"] {
		raw, err := a.line(fmt.Sprintf("Notification threshold in percent [%g]: ", o.conf.Threshold))
		if err != nil {
			return err
		}
		if raw != "" {
			o.conf.Threshold, err = strconv.ParseFloat(raw, 64)
			if err != nil {
				return errors.New("invalid notification threshold")
			}
		}
	}
	return nil
}

func (a application) setup(ctx context.Context, args []string) error {
	f := a.flags("setup")
	o := setupOptions{}
	o.fromSetup = true
	f.StringVar(&o.conf.Portal, "portal", "", "HTTP or HTTPS CLIRelay portal URL")
	f.StringVar(&o.conf.Username, "username", "", "CLIRelay username")
	f.IntVar(&o.conf.Port, "port", vault.DefaultPort, "loopback REST port")
	f.BoolVar(&o.conf.Monitor, "monitor", true, "enable quota monitoring")
	f.Float64Var(&o.conf.Threshold, "threshold", vault.DefaultThreshold, "quota notification threshold in percent")
	f.BoolVar(&o.CLI, "codex-cli", false, "configure Codex CLI (initial interactive default yes)")
	f.BoolVar(&o.Desktop, "codex-desktop", false, "configure Codex desktop (initial interactive default yes)")
	f.BoolVar(&o.Service, "service", false, "install and start the user service (initial interactive default yes)")
	f.BoolVar(&o.noninteractive, "non-interactive", false, "read the portal password from the first stdin line")
	f.BoolVar(&o.passphrase, "vault-passphrase", false, "use a passphrase-protected vault")
	f.BoolVar(&o.passphraseStdin, "vault-passphrase-stdin", false, "read the vault passphrase from the second stdin line")
	o.codexOptions.flags(f)
	f.StringVar(&o.keyFile, "vault-key-file", "", "Linux external file containing a 32-byte vault key")
	if err := parse(f, args); err != nil {
		return err
	}
	if !o.noninteractive && !a.tty() {
		return errors.New("run cliagent setup --non-interactive when supplying setup input through stdin")
	}

	if o.passphraseStdin && !o.noninteractive {
		return errors.New("--vault-passphrase-stdin requires --non-interactive")
	}
	if o.passphrase && o.noninteractive && !o.passphraseStdin {
		return errors.New("use --vault-passphrase-stdin for non-interactive passphrase setup")
	}

	mode, err := vault.ReadMode(a.dir)
	existing := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if existing && o.passphrase && mode != "passphrase" {
		return errors.New("use config rotate-vault to change protection for an existing vault")
	}
	if existing && mode == "passphrase" && o.noninteractive && !o.passphraseStdin {
		return errors.New("provide --vault-passphrase-stdin to unlock the existing vault")
	}
	// Keep stdin order stable even when the saved defaults need unlocking.
	var password []byte
	if mode == "passphrase" && o.passphraseStdin {
		password, err = a.secret("Password: ", false)
		if err != nil {
			return err
		}
	}
	defer func() { clear(password) }()
	pass, err := a.editPassphrase(o.passphraseStdin)
	if err != nil {
		return err
	}
	defer clear(pass)
	var store *vault.Store
	var data *vault.Data
	if existing {
		store, data, err = vault.Open(a.dir, pass)
		if err != nil {
			return err
		}
		defer store.Close()
	}
	given := make(map[string]bool)
	f.Visit(func(f *flag.Flag) { given[f.Name] = true })
	o.defaults(data, given)
	manualUnlock := mode == "passphrase" || o.passphrase || o.passphraseStdin
	if manualUnlock && !given["service"] {
		o.Service = false
	}
	if o.Service && manualUnlock {
		return errors.New("automatic startup requires platform vault protection or an external Linux key file")
	}
	if !o.noninteractive {
		if err := a.promptAccount(&o, given); err != nil {
			return err
		}
	}
	o.conf.Username = strings.TrimSpace(o.conf.Username)
	o.conf.Portal, err = portal.BaseURL(o.conf.Portal)
	if err != nil {
		return err
	}
	if err := o.conf.Validate(); err != nil {
		return err
	}
	if strings.HasPrefix(o.conf.Portal, "http://") {
		fmt.Fprintln(a.err, "Warning: HTTP sends your password, session tokens, and API keys without transport encryption.")
	}
	if password == nil {
		password, err = a.secret("Password: ", !o.noninteractive)
		if err != nil {
			return err
		}
	}
	if !o.noninteractive {
		if err := a.promptChoices(&o, given, manualUnlock); err != nil {
			return err
		}
		if err := o.conf.Validate(); err != nil {
			return err
		}
	}
	client, err := portal.New(o.conf.Portal)
	if err != nil {
		return err
	}
	session, err := client.Login(ctx, o.conf.Username, string(password))
	clear(password)
	if err != nil {
		return err
	}
	account, err := client.Account(ctx, session.Access)
	if err != nil {
		return err
	}
	if account.ID != session.User.ID {
		return errors.New("portal returned inconsistent account identity")
	}
	if o.conf.Monitor {
		if _, err := client.Summary(ctx, session.Access); err != nil {
			return err
		}
	}
	release, err := a.edit(ctx, pass)
	if err != nil {
		return err
	}
	unlock := sync.OnceFunc(release)
	defer unlock()
	_, checkErr := vault.ReadMode(a.dir)
	if (checkErr == nil) != existing {
		return errors.New("another setup changed the vault during authentication, retry setup")
	}
	if existing {
		// The daemon may have refreshed the session or quota during the prompts.
		data, err = store.Reload()
		if err != nil {
			return err
		}
		if err := checkPort(data.Config.Port, o.conf.Port); err != nil {
			return err
		}
		if o.keyFile != "" {
			path, err := filepath.Abs(o.keyFile)
			if err != nil || store.KeyFile() != path {
				return errors.New("use config rotate-vault to change the protection key file")
			}
		}
	} else {
		opts, err := a.protection(o.keyFile, o.passphrase || o.passphraseStdin, o.passphraseStdin)
		if err != nil {
			return err
		}
		store, err = vault.Create(a.dir, opts)
		clear(opts.Passphrase)
		if err != nil {
			return err
		}
		defer store.Close()
		token, err := vault.NewToken()
		if err != nil {
			return err
		}
		data = &vault.Data{Token: token}
	}
	if data.Session.User.ID == account.ID && data.Config.Portal == o.conf.Portal {
		o.conf.KeyID = data.Config.KeyID
	} else {
		if data.Codex != nil {
			fmt.Fprintln(a.err, "The portal account changed. Restoring the previous Codex settings first.")
			if err := a.restoreCodex(ctx, store, data); err != nil {
				return err
			}
		}
		data.Quota = quota.State{}
	}
	data.Setup = &o.SetupPreferences
	data.Config, data.Session, data.Reauth = o.conf, session, false
	if err := store.Save(data); err != nil {
		return err
	}
	fmt.Fprintln(a.out, "Portal credentials validated and encrypted setup saved.")

	bin, registrationErr := a.register()
	var codexErr, serviceErr error
	if o.CLI || o.Desktop {
		mode := "cli"
		if o.Desktop {
			mode = "desktop"
		}
		if o.CLI && o.Desktop {
			mode = "both"
		}
		o.mode = mode
		codexErr = a.configureCodex(ctx, store, data, o.codexOptions, !o.noninteractive)
	}
	unlock()
	if o.Service {
		if registrationErr != nil {
			serviceErr = errors.New("install the CLI command before enabling service startup")
		} else {
			serviceCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			serviceErr = a.installService(serviceCtx, bin)
		}
	}
	return errors.Join(registrationErr, codexErr, serviceErr)
}

func (a application) protection(keyFile string, passphrase, fromStdin bool) (vault.Options, error) {
	opts := vault.Options{KeyFile: keyFile}
	if !passphrase {
		return opts, nil
	}
	if keyFile != "" {
		return opts, errors.New("choose an external vault key file or a passphrase")
	}
	pass, err := a.secret("New vault passphrase: ", !fromStdin)
	if err != nil {
		return opts, err
	}
	if !fromStdin {
		again, err := a.secret("Confirm vault passphrase: ", true)
		match := bytes.Equal(pass, again)
		clear(again)
		if err != nil || !match {
			clear(pass)
			return opts, errors.New("vault passphrases did not match")
		}
	}
	opts.Passphrase = pass
	return opts, nil
}
