package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/files"
	"github.com/fmotalleb/clirelay-companion/internal/localapi"
	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"github.com/fmotalleb/clirelay-companion/internal/update"
	"github.com/fmotalleb/clirelay-companion/internal/vault"
	"golang.org/x/term"
)

type application struct {
	startupCheck func(context.Context, *slog.Logger)
	environment  func(context.Context, string, string) error
	dir          string
	in           *os.File
	reader       *bufio.Reader
	out, err     io.Writer
}

func Run(ctx context.Context, args []string, in *os.File, out, errOut io.Writer) int {
	if len(args) > 0 && args[0] == "internal-environment" {
		if err := platform.EnvironmentHelper(args[1:]); err != nil {
			fmt.Fprintln(errOut, err)
			return 1
		}
		return 0
	}
	a := application{startupCheck: checkForUpdates, in: in, reader: bufio.NewReaderSize(in, 8192), out: out, err: errOut}
	dir, err := vault.DefaultDir()
	if err == nil {
		a.dir = dir
		if len(args) > 0 && a.tty() {
			err = a.offerUpgrade(ctx, args)
		}
		if err == nil {
			err = a.run(ctx, args)
		}
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(errOut, "cliagent:", err)
		return 1
	}
	return 0
}

const usage = `Usage: cliagent <command> [options]
  setup                          Sign in and configure the agent
  daemon                         Run the background agent in the foreground
  status | quota [--json] | events
  config show | update | validate | rotate-vault | export-api-token
  service install | uninstall | start | stop | status
  codex configure | status | restore
  version                        Print the running binary version
  upgrade [--offline] [--yes] [--system]
                                 Check GitHub or use only this binary offline
  install-command [--system]     Register cliagent on PATH
`

func (a application) run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return a.bareLaunch(ctx, detectInstallation())
	}
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(a.out, usage)
		return nil
	}
	name, args := args[0], args[1:]
	switch name {
	case "version", "--version":
		v := update.Current()
		if v == "" {
			v = "development"
		}
		fmt.Fprintln(a.out, "cliagent", v)
		return nil
	case "upgrade":
		return a.upgrade(ctx, args)
	case "setup":
		return a.setup(ctx, args)
	case "daemon":
		f := a.flags(name)
		background := f.Bool("background", false, "use non-interactive service mode and file logging")
		if err := parse(f, args); err != nil {
			return err
		}
		return a.daemon(ctx, *background)
	case "status", "quota", "events":
		return a.inspect(ctx, name, args)
	case "config", "service", "codex":
		if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
			fmt.Fprint(a.out, usage)
			return nil
		}
		switch name {
		case "config":
			return a.config(ctx, args[0], args[1:])
		case "service":
			return a.service(ctx, args[0], args[1:])
		default:
			return a.codex(ctx, args[0], args[1:])
		}
	case "install-command":
		f := a.flags(name)
		system := f.Bool("system", false, "install the executable under /usr/local/bin on Linux")
		if err := parse(f, args); err != nil {
			return err
		}
		if dest, err := platform.CommandPath(*system); err == nil {
			if v, err := update.Installed(dest); err == nil && update.Newer(update.Current(), v) {
				if *system {
					return a.upgrade(ctx, []string{"--offline", "--system"})
				}
				return a.upgrade(ctx, []string{"--offline"})
			}
		}
		if *system {
			path, err := platform.InstallSystemCommand()
			if err == nil {
				fmt.Fprintln(a.out, "Installed", path)
			}
			return err
		}
		_, err := a.register()
		return err
	default:
		return errors.New("unknown command; run cliagent --help")
	}
}

func (a application) bareLaunch(ctx context.Context, plan upgradePlan) error {
	if plan.dest == "" {
		fmt.Fprintln(a.err, "cliagent is not installed. Starting setup.")
		return a.setup(ctx, nil)
	}
	if update.Newer(plan.target, plan.installed) {
		return a.runUpgrade(ctx, plan, false)
	}
	fmt.Fprint(a.out, usage)
	return nil
}

// Prefer the managed user installation even before a new login picks up PATH.
func detectInstallation() upgradePlan {
	exe, _ := os.Executable()
	current := update.Current()
	user, _ := platform.CommandPath(false)
	system, _ := platform.CommandPath(true)
	found, err := exec.LookPath(platform.ExecutableName())
	if err != nil {
		found = ""
	}
	for _, path := range []string{user, system, found} {
		if path == "" {
			continue
		}
		if sameFile(exe, path) {
			return upgradePlan{source: exe, dest: path, installed: current, target: current}
		}
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			if installed, err := update.Installed(resolved); err == nil {
				return upgradePlan{source: exe, dest: resolved, installed: installed, target: current, system: path != user}
			}
		}
	}
	return upgradePlan{}
}

func (a application) flags(name string) *flag.FlagSet {
	// The standard parser echoes rejected flag values by default. Error output
	// goes through parse so secret-looking input cannot end up in diagnostics.
	f := flag.NewFlagSet("cliagent "+name, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.Usage = func() {
		f.SetOutput(a.out)
		defer f.SetOutput(io.Discard)
		fmt.Fprintf(a.out, "Usage: %s [options]\n", f.Name())
		f.PrintDefaults()
	}
	return f
}

func parse(f *flag.FlagSet, args []string) error {
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return fmt.Errorf("invalid arguments; run %s --help", f.Name())
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments; run %s --help", f.Name())
	}
	return nil
}

func (a application) register() (string, error) {
	// Setup or service installation must not bypass a declined upgrade.
	if dest, err := platform.CommandPath(false); err == nil {
		if v, err := update.Installed(dest); err == nil && v != "" && v != update.Current() {
			fmt.Fprintf(a.err, "Keeping installed cliagent %s at %s. Use cliagent upgrade to change versions.\n", v, dest)
			return dest, nil
		}
	}
	fmt.Fprintln(a.err, "Registering cliagent.")
	bin, err := platform.InstallCommand()
	if err != nil {
		return "", err
	}
	found, err := exec.LookPath(platform.ExecutableName())
	if err != nil || !sameFile(found, bin) {
		fmt.Fprintf(a.out, "Installed %s. Open a new session and ensure %s is on PATH.\n", bin, filepath.Dir(bin))
	} else {
		fmt.Fprintln(a.out, "Registered", bin)
	}
	return bin, nil
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

func (a application) json(value any) error {
	enc := json.NewEncoder(a.out)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func (a application) tty() bool { return term.IsTerminal(int(a.in.Fd())) }

func (a application) line(prompt string) (string, error) {
	fmt.Fprint(a.err, prompt)
	raw, err := a.reader.ReadSlice('\n')
	if err != nil {
		return "", errors.New("input cancelled or too long")
	}
	return strings.TrimSpace(string(raw)), nil
}

func (a application) secret(prompt string, hidden bool) ([]byte, error) {
	if hidden {
		if !a.tty() {
			return nil, errors.New("a terminal is required for hidden input")
		}
		fmt.Fprint(a.err, prompt)
		value, err := term.ReadPassword(int(a.in.Fd()))
		fmt.Fprintln(a.err)
		if err != nil {
			return nil, errors.New("password input cancelled")
		}
		if len(value) == 0 || len(value) > 4096 {
			clear(value)
			return nil, errors.New("secret length must be 1 to 4096 bytes")
		}
		return value, nil
	}
	line, err := a.reader.ReadSlice('\n')
	if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
		clear(line)
		return nil, errors.New("could not read secret from stdin")
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
	clear(line)
	if len(value) == 0 || len(value) > 4096 {
		return nil, errors.New("secret length must be 1 to 4096 bytes")
	}
	return []byte(value), nil
}

func (a application) confirm(prompt string, defaultYes bool) (bool, error) {
	suffix := " [y/N] "
	if defaultYes {
		suffix = " [Y/n] "
	}
	for {
		raw, err := a.line(prompt + suffix)
		if err != nil {
			return false, err
		}
		switch strings.ToLower(raw) {
		case "":
			return defaultYes, nil
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		case "q", "quit", "cancel":
			return false, errors.New("setup cancelled")
		}
	}
}

func (a application) open(prompt bool) (*vault.Store, *vault.Data, error) {
	mode, err := vault.ReadMode(a.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, errors.New("run cliagent setup first")
	}
	if err != nil {
		return nil, nil, err
	}
	var pass []byte
	if mode == "passphrase" {
		if !prompt || !a.tty() {
			return nil, nil, errors.New("passphrase vault locked; open it interactively in a terminal")
		}
		pass, err = a.secret("Vault passphrase: ", true)
		if err != nil {
			return nil, nil, err
		}
		defer clear(pass)
	}
	return vault.Open(a.dir, pass)
}

func (a application) inspect(ctx context.Context, command string, args []string) error {
	f := a.flags(command)
	asJSON := command != "quota"
	if command == "quota" {
		f.BoolVar(&asJSON, "json", false, "print the cached snapshot as JSON")
	}
	if err := parse(f, args); err != nil {
		return err
	}
	store, data, err := a.open(true)
	if err != nil {
		return err
	}
	defer store.Close()
	client := localapi.New(data.Config.Port, data.Token)
	switch command {
	case "status":
		status, err := client.Status(ctx)
		if err != nil {
			return err
		}
		return a.json(status)
	case "events":
		events, err := client.Events(ctx)
		if err != nil {
			return err
		}
		return a.json(events)
	default:
		snapshot, err := client.Quota(ctx)
		if err != nil {
			return err
		}
		if asJSON {
			return a.json(snapshot)
		}
		stale := ""
		if snapshot.Stale {
			stale = " (stale)"
		}
		fmt.Fprintf(a.out, "Quota observed %s%s\n", snapshot.At.Local().Format(time.RFC3339), stale)
		if snapshot.KeyUnavailable {
			fmt.Fprintln(a.out, "Selected key is unavailable.")
		}
		if len(snapshot.Buckets) == 0 {
			fmt.Fprintln(a.out, "No quota limits reported.")
		}
		for _, bucket := range snapshot.Buckets {
			scope := bucket.Scope
			if bucket.KeyID != "" {
				scope += " " + bucket.KeyID
			}
			if bucket.RuleID != "" {
				scope += " rule " + bucket.RuleID
			}
			fmt.Fprintf(a.out, "%s / %s / %s: %.1f%% remaining (%g used of %g)\n",
				scope, bucket.Metric, bucket.Window, bucket.RemainingPercent, bucket.Used, bucket.Limit)
		}
		return nil
	}
}

func (a application) config(ctx context.Context, command string, args []string) error {
	f := a.flags("config " + command)
	var port int
	var threshold float64
	var monitor, passphrase bool
	var keyFile string
	if command == "update" {
		f.IntVar(&port, "port", vault.DefaultPort, "loopback REST port")
		f.Float64Var(&threshold, "threshold", vault.DefaultThreshold, "low quota threshold in percent")
		f.BoolVar(&monitor, "monitor", true, "enable quota monitoring")
	}
	if command == "rotate-vault" {
		f.StringVar(&keyFile, "vault-key-file", "", "Linux external 32-byte key file")
		f.BoolVar(&passphrase, "vault-passphrase", false, "prompt for a new vault passphrase")
	}
	if err := parse(f, args); err != nil {
		return err
	}
	switch command {
	case "show", "validate", "update", "rotate-vault", "export-api-token":
	default:
		return errors.New("unknown config command")
	}
	var pass []byte
	var err error
	if command == "update" || command == "rotate-vault" {
		if command == "update" && f.NFlag() == 0 {
			return errors.New("specify --port, --threshold, or --monitor")
		}
		pass, err = a.editPassphrase(false)
		if err != nil {
			return err
		}
		defer clear(pass)
		unlock, err := a.edit(ctx, pass)
		if err != nil {
			return err
		}
		defer unlock()
	}
	var store *vault.Store
	var data *vault.Data
	if pass != nil {
		store, data, err = vault.Open(a.dir, pass)
	} else {
		store, data, err = a.open(true)
	}
	if err != nil {
		return err
	}
	defer store.Close()
	switch command {
	case "show":
		return a.json(data.Config)
	case "validate":
		fmt.Fprintln(a.out, "Configuration and encrypted vault are valid.")
	case "export-api-token":
		path := filepath.Join(a.dir, "api-token")
		if err := files.Write(path, []byte(data.Token+"\n"), 0600); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Exported the local REST token to", path)
	case "rotate-vault":
		if passphrase {
			fmt.Fprintln(a.err, "A new passphrase requires an interactive unlock. A background daemon will stop until you run cliagent daemon in a terminal.")
		}
		opts, err := a.protection(keyFile, passphrase, false)
		if err != nil {
			return err
		}
		defer clear(opts.Passphrase)
		next, err := vault.Create(a.dir, opts)
		if err != nil {
			return err
		}
		defer next.Close()
		if err := next.Save(data); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Vault protection rotated.")
		if err := store.Retire(); err != nil {
			return fmt.Errorf("vault rotated but the previous protection key could not be removed: %w", err)
		}
	case "update":
		oldPort := data.Config.Port
		f.Visit(func(opt *flag.Flag) {
			switch opt.Name {
			case "port":
				data.Config.Port = port
			case "threshold":
				data.Config.Threshold = threshold
			case "monitor":
				data.Config.Monitor = monitor
			}
		})
		if err := data.Config.Validate(); err != nil {
			return err
		}
		if err := checkPort(oldPort, data.Config.Port); err != nil {
			return err
		}
		if err := store.Save(data); err != nil {
			return err
		}
		fmt.Fprintln(a.out, "Configuration saved.")
	}
	return nil
}

func checkPort(old, next int) error {
	if old == next {
		return nil
	}
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", next))
	if err != nil {
		return fmt.Errorf("cannot move the daemon to port %d: %w", next, err)
	}
	return listener.Close()
}
