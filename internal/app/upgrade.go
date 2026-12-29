package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/fmotalleb/clirelay-companion/internal/platform"
	"github.com/fmotalleb/clirelay-companion/internal/update"
)

type upgradePlan struct {
	source, dest      string
	installed, target string
	yes, system       bool
	release           *update.Release
}

func (a application) upgrade(ctx context.Context, args []string) error {
	f := a.flags("upgrade")
	offline := f.Bool("offline", false, "use only this executable and skip GitHub checks and downloads")
	yes := f.Bool("yes", false, "approve the upgrade without prompting")
	system := f.Bool("system", false, "upgrade /usr/local/bin/cliagent on Linux")
	if err := parse(f, args); err != nil {
		return err
	}
	dest, err := platform.CommandPath(*system)
	if err != nil {
		return err
	}
	installed, err := update.Installed(dest)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("cliagent is not installed at " + dest + ". Run install-command first")
	}
	if err != nil {
		return err
	}
	if installed == "" {
		return errors.New("cannot compare the installed development build with a release")
	}
	source, err := os.Executable()
	if err != nil {
		return err
	}
	plan := upgradePlan{source: source, dest: dest, installed: installed, target: update.Current(), yes: *yes, system: *system}
	return a.runUpgrade(ctx, plan, *offline)
}

func (a application) runUpgrade(ctx context.Context, plan upgradePlan, offline bool) error {
	if offline {
		if plan.target == "" {
			return errors.New("this development build has no comparable version")
		}
	} else {
		fmt.Fprintln(a.err, "Checking GitHub for a stable cliagent release.")
		release, err := update.Latest(ctx)
		if err != nil {
			return fmt.Errorf("%w. Run cliagent upgrade --offline to use only this executable", err)
		}
		// A downloaded copy can itself be out of date. Prefer it only when
		// it is at least as new as the latest stable release.
		if plan.target == "" || update.Newer(release.Version, plan.target) {
			plan.target, plan.release = release.Version, &release
		}
	}
	if !update.Newer(plan.target, plan.installed) {
		if offline {
			fmt.Fprintf(a.out, "Installed cliagent %s is already at least as new as this copy (%s).\n", plan.installed, plan.target)
		} else {
			fmt.Fprintln(a.out, "cliagent", plan.installed, "is up to date.")
		}
		return nil
	}
	return a.applyUpgrade(ctx, plan)
}

// offerUpgrade handles a freshly downloaded executable, without a network
// request. Leave machine-readable commands and unattended setup alone.
func (a application) offerUpgrade(ctx context.Context, args []string) error {
	if len(args) > 1 && args[0] == "config" && args[1] == "show" {
		return nil
	}
	if len(args) > 0 {
		switch args[0] {
		case "upgrade", "daemon", "version", "--version", "help", "--help", "-h", "install-command":
			return nil
		}
	}
	for _, arg := range args {
		flag, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if flag == "json" || flag == "non-interactive" || arg == "-h" || arg == "--help" {
			return nil
		}
	}
	dest, err := platform.CommandPath(false)
	if err != nil {
		return nil
	}
	source, err := os.Executable()
	if err != nil || sameFile(source, dest) {
		return nil
	}
	installed, err := update.Installed(dest)
	current := update.Current()
	if err != nil || !update.Newer(current, installed) {
		return nil
	}
	return a.applyUpgrade(ctx, upgradePlan{source: source, dest: dest, installed: installed, target: current})
}

func (a application) applyUpgrade(ctx context.Context, plan upgradePlan) error {
	if !update.Newer(plan.target, plan.installed) {
		return errors.New("upgrade requires a newer cliagent version")
	}
	if !plan.yes {
		prompt := fmt.Sprintf("Upgrade %s from %s to %s", plan.dest, plan.installed, plan.target)
		if plan.release != nil {
			prompt += " using the GitHub release"
		}
		if !plan.system {
			prompt += " and restart the user service if active"
		}
		ok, err := a.confirm(prompt+"?", false)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(a.err, "Keeping cliagent", plan.installed)
			return nil
		}
	}
	source := plan.source
	if release := plan.release; release != nil {
		dir, err := os.MkdirTemp("", "cliagent-upgrade-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		fmt.Fprintln(a.err, "Downloading and verifying", release.Name)
		source, err = release.Stage(ctx, dir)
		if err != nil {
			return err
		}
	}
	if v, err := update.Installed(source); err != nil || v != plan.target {
		return errors.New("upgrade source changed or is not a matching cliagent binary")
	}
	if v, err := update.Installed(plan.dest); err != nil || v != plan.installed {
		return errors.New("the installation changed, retry the upgrade")
	}
	restart := false
	if !plan.system {
		check, cancel := context.WithTimeout(ctx, 3*time.Second)
		status, err := platform.Service(check, "status", "")
		cancel()
		restart = err == nil && (strings.HasSuffix(status, ", active") || strings.HasSuffix(status, "task running"))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if restart {
		fmt.Fprintln(a.err, "Stopping the active cliagent service for the upgrade.")
		if err := a.service(ctx, "stop", nil); err != nil {
			return err
		}
	}
	_, installErr := platform.InstallBinary(source, plan.dest)
	if installErr == nil {
		fmt.Fprintf(a.out, "Upgraded cliagent from %s to %s at %s.\n", plan.installed, plan.target, plan.dest)
	}
	if restart {
		// Bring the service back even if replacing the executable failed.
		return errors.Join(installErr, a.service(context.WithoutCancel(ctx), "start", nil))
	}
	if installErr == nil {
		fmt.Fprintln(a.out, "Restart any foreground daemon to use the new binary.")
	}
	return installErr
}

func checkForUpdates(ctx context.Context, log *slog.Logger) {
	installed := update.Current()
	if path, err := platform.CommandPath(false); err == nil {
		if v, err := update.Installed(path); err == nil && v != "" {
			installed = v
		}
	}
	checkRelease(ctx, log, installed)
}

func checkRelease(ctx context.Context, log *slog.Logger, installed string) {
	if installed == "" {
		return
	}
	release, err := update.Latest(ctx)
	if errors.Is(err, update.ErrNoRelease) || ctx.Err() != nil {
		return
	}
	if err != nil {
		log.Warn("update check failed", "error", err)
		return
	}
	if !update.Newer(release.Version, installed) {
		return
	}
	log.Info("cliagent update available", "installed", installed, "latest", release.Version, "command", "cliagent upgrade")
	body := fmt.Sprintf("cliagent %s is available. Click to download or run cliagent upgrade.", release.Version)
	clicked, err := platform.NotifyUpdate(ctx, "CLIRelay Companion update", body)
	if err != nil && ctx.Err() == nil {
		log.Warn("update notification unavailable", "error", err)
	}
	if !clicked || ctx.Err() != nil {
		return
	}
	dir, err := platform.Downloads()
	var path string
	if err == nil {
		path, err = release.Save(ctx, dir)
	}
	if ctx.Err() != nil {
		return
	}
	title := "cliagent update downloaded"
	body = "Extract the archive in Downloads, then run the extracted cliagent with upgrade --offline."
	if err != nil {
		log.Warn("update download failed", "error", err)
		title = "cliagent download failed"
		body = "Run cliagent upgrade to retry."
	} else {
		log.Info("downloaded verified cliagent update", "path", path)
	}
	notifyCtx, cancel := context.WithTimeout(ctx, platform.NotifyTimeout())
	defer cancel()
	_ = platform.Notify(notifyCtx, title, body)
}
