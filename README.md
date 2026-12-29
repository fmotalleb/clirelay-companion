# CLIRelay Companion

`cliagent` signs in to a regular CLIRelay account, polls account and selected Codex key quotas every five minutes, and sends a desktop notification when a quota bucket drops below the configured threshold. The default threshold is 15%.

## Install

Run one command to install the latest stable `cliagent` for your user on AMD64 or ARM64. Both scripts verify the archive against the release's SHA-256 checksum before running `cliagent install-command`.

**Linux (Bash)**

```bash
(installer=$(curl -fsSL https://raw.githubusercontent.com/fmotalleb/clirelay-companion/master/install.sh) && bash -c "$installer")
```

**Windows (PowerShell)**

```powershell
irm https://raw.githubusercontent.com/fmotalleb/clirelay-companion/master/install.ps1 | iex
```

On Linux, the command installs to `~/.local/bin/cliagent`. If that directory is missing from `PATH`, add `export PATH="$HOME/.local/bin:$PATH"` to your shell profile. On Windows, the installer adds `%LOCALAPPDATA%\cliagent\bin` to your user `PATH`. Open a new terminal after installation.

For a manual install, download the matching archive from [GitHub Releases](https://github.com/fmotalleb/clirelay-companion/releases), verify its SHA-256 digest against `checksums.txt` and extract the executable. Run `./cliagent` on Linux or `.\cliagent.exe` on Windows to start setup if no copy is installed. For a system-wide Linux install, run `sudo ./cliagent install-command --system` to install in `/usr/local/bin`.

## Set up

Run `cliagent setup` to sign in and configure the agent. With no arguments, cliagent starts setup on first use. If the executable you launched is newer than the installed copy, it follows the normal `upgrade` flow, including the GitHub check and confirmation prompt. Otherwise it shows help. Use `cliagent --help` to skip these checks.

Enter the portal URL, username, and password. The agent accepts an HTTP or HTTPS deployment base or the portal page URL ending in `/manage/apikey-lookup`. It validates the account before saving. The portal password is discarded after sign-in.

On first interactive setup, Enter selects **Yes** for Codex CLI, Codex desktop, startup at login and quota monitoring. The separate prompt to store or replace the machine-wide API key also defaults to **Yes** during setup. Review that prompt carefully because other local users may read the key. Passphrase-protected vaults skip automatic startup.

Run `cliagent setup` again to edit your settings. The encrypted vault supplies the previous portal, username, port, monitoring settings, startup choice and Codex choices, including No answers. Press Enter to keep a suggested value. Supply your portal password each time. Explicit flags override saved defaults. To remove a previously installed integration, use `cliagent codex restore` or `cliagent service uninstall`.

The agent preserves the URL scheme for portal requests and the Codex gateway. For example, `http://localhost:8317` produces `http://localhost:8317/v1/`. HTTP sends passwords, session tokens, and API keys without transport encryption. Use HTTPS over untrusted networks.

For automation, use `cliagent setup --non-interactive --portal https://relay.example --username alice` and supply the portal password on the first line of stdin. On a fresh unattended install, opt in with `--codex-cli`, `--codex-desktop` and `--service`. Later unattended runs reuse saved choices for omitted flags. Use `--monitor=false` to turn off polling, and `--threshold` and `--port` to change the defaults. Run `cliagent setup --help` for all options.

## Upgrade

Run `cliagent version` to see the version of the executable you launched. By default, `cliagent upgrade` checks GitHub for the latest stable release even when run from a downloaded copy. If the running copy is outdated, cliagent downloads the newer release after confirmation. Otherwise it uses the running copy. It only replaces the installed command when the selected version is newer.

To skip GitHub entirely during the upgrade, extract a downloaded release and run `./cliagent upgrade --offline` on Linux or `.\cliagent.exe upgrade --offline` on Windows. If an online check fails, the installation stays unchanged and you can retry with `--offline`.

Review the versions and destination before confirming. Pressing Enter keeps the current installation. Use `--yes` for unattended upgrades or `--system` with appropriate permissions for a Linux installation in `/usr/local/bin`. A newer copy also offers to upgrade the installed command before interactive commands such as `setup`. The upgrade preserves your configuration and restarts an active managed user service. Restart a foreground daemon manually.

At each daemon startup, including automatic login startup, cliagent checks the public GitHub Releases API once in the background. This check sends no portal credentials. If a newer stable version is available, click the desktop notification to save the matching archive in Downloads. The click only downloads the archive. Extract it and run the upgrade command above to install it. On desktops without notification actions, run `cliagent upgrade` directly.

Both download paths verify the archive against the SHA-256 digest in the release's `checksums.txt`. The installer also checks the executable's Go package, platform and version before replacement. Development builds without comparable version metadata cannot be upgraded automatically.

## Run and inspect

- `cliagent daemon` runs in the foreground. Setup can also enable a Windows logon task or an optional systemd user service on Linux.
- `cliagent service install` enables startup and starts the daemon. Use `service start`, `service stop`, `service status`, or `service uninstall` to manage it. The Windows task runs when the owning user is logged in.
- `cliagent status`, `cliagent quota [--json]`, and `cliagent events` query the running daemon. The most recent successful quota snapshot remains readable when upstream requests fail.
- `cliagent config show` and `cliagent config validate` inspect saved settings. You can run `config update`, `setup`, and Codex commands while the daemon runs. It finishes any active poll, serves the cached quota during the change, and reloads the vault when the command exits. An older foreground daemon needs a one-time restart with the updated binary. If the daemon reports `reauth_required`, run setup to create a new session.

Background logs are written to `daemon.log` under the agent's user configuration directory. The agent reports unavailable desktop notifications in the event history, which also works in headless sessions.

## GNOME Shell top bar

The top bar shows the **lowest remaining account quota**. Click the indicator to see usage, reset times when available, and the last update. Key limits are excluded.

| Current quota | Low quota | Stale data |
| :---: | :---: | :---: |
| [![GNOME Shell quota menu showing 39% of the token quota remaining](docs/gnome-quota.png)](docs/gnome-quota.png) | [![Red quota bar with 8% of the token quota remaining](docs/gnome-quota-low.png)](docs/gnome-quota-low.png) | [![Amber quota bars with a warning icon and the last update time](docs/gnome-quota-stale.png)](docs/gnome-quota-stale.png) |

The bar turns red below 15% and amber for stale data. A dash means no account quota is available. The extension retries automatically.

On GNOME Shell 45–51, download `clirelay-quota.shell-extension.zip` from [GitHub Releases](https://github.com/fmotalleb/clirelay-companion/releases). Run `gnome-extensions install clirelay-quota.shell-extension.zip` in the download directory, then enable **CLIRelay Quota** in Extensions.

The extension finds your installed `cliagent` automatically, including in `~/.local/bin`. It runs `cliagent quota --json` on startup, once a minute and when you open the menu. This reads the running daemon's cache using your existing port and vault. No token export or extension settings are needed. Passphrase-only vaults cannot be unlocked from GNOME Shell.

### Enable without signing out

If **CLIRelay Quota** is missing from Extensions after a first install, you can register and enable it in the current session using Looking Glass. This workaround uses internal GNOME APIs and was tested on GNOME Shell 51 with Wayland.

1. Press **Alt+F2**, type `lg`, and press **Enter** to open Looking Glass.
2. In the **Evaluator** tab, paste the following line and press **Enter**.

   ```javascript
   const u = 'clirelay-quota@fmotalleb.github.com', m = Main.extensionManager; if (!m.lookup(u)) await m.loadExtension(m.createExtensionObject(u, Gio.File.new_for_path(global.userdatadir + '/extensions/' + u), 2)); m.enableExtension(u)
   ```

3. Press **Esc** to close Looking Glass. The quota indicator should appear in the top bar.

If Looking Glass is unavailable or the command fails, sign out and back in, then enable **CLIRelay Quota** in Extensions.

## Codex

Run `cliagent codex configure --mode desktop` to set the active model and provider in the shared Codex configuration. This also changes the defaults for CLI sessions that read the same file. Restart the desktop app and open a new chat.

| Mode | Configuration |
| --- | --- |
| `--mode cli` | Writes a named profile. Run `codex --profile clirelay` to use it. |
| `--mode desktop` | Sets the top-level `model` and `model_provider` in `config.toml`. |
| `--mode both` | Sets the shared defaults and writes a named CLI profile. |

The CLI profile and desktop provider share one name, initially `clirelay`. Pass `--profile team` to setup or configure to use `team` for the desktop provider and `codex --profile team` for the CLI. Re-run setup or configure to migrate an older `clirelay-companion` provider.

Setup reuses the selected profile, key and model when still available. Use `--key-id` or `--model` to change them. First setup, standalone `codex configure` and setup after a model disappears suggest the newest model by its `created` timestamp. For equal or missing timestamps, cliagent compares numeric versions in model IDs.

Re-run configure to change modes, refresh a rotated key, or migrate an earlier provider URL to `/v1/`. The agent checks the new settings before replacing its previous configuration. Use `cliagent codex status` to check the active settings and `cliagent codex restore` to remove the managed profile and provider and recover prior defaults.

The integration sets `CLIRELAY_API_KEY` in the **machine-wide plaintext environment**. Other accounts on the machine may be able to read the key. Windows prompts for elevation to run `setx /M`, which receives the key in its arguments. Linux uses `sudo` to update `/etc/environment`. If a key already exists, the agent asks before replacing it. A matching key already managed by cliagent can be reused. Replacement discards the previous machine-wide value. Sign out and back in after a key change so Codex inherits it. Linux clients need a login environment that reads `/etc/environment`.

For non-interactive configuration, pass `--allow-machine-env` to authorize machine-wide key storage. Add `--replace-env` to authorize replacing an existing value.

## Vault and localhost API

The agent keeps encrypted state under `$XDG_CONFIG_HOME/cliagent` or `~/.config/cliagent` on Linux and `%AppData%\cliagent` on Windows. Windows uses current-user DPAPI. Linux defaults to the unlocked Secret Service collection. For unattended headless Linux, pass `--vault-key-file` with an operator-provisioned file containing 32 random bytes, outside the agent directory with owner-only access. Alternatively, `--vault-passphrase` prompts for a passphrase and requires an interactive foreground daemon. In non-interactive setup, `--vault-passphrase-stdin` reads the vault passphrase from the second stdin line.

Use `cliagent config rotate-vault` to rotate vault protection. Switching to a new passphrase requires an interactive unlock. To change the Linux protection method, pass `--vault-key-file` or `--vault-passphrase`. To migrate from a passphrase to automatic startup, rotate to an external key file or to the platform vault, then install the service. Keep a secure copy of an external key file if recovery is needed. If the protection key is lost, stop the daemon, move `vault.json` to a safe location and run setup again. Any Codex configuration and machine-wide key left by the old vault must be removed manually before reconfiguring.

The daemon listens at `http://127.0.0.1:18765/api/v1` by default. Every route requires an `Authorization: Bearer <token>` header. Run `cliagent config export-api-token` to export the local token for your own client. See the [daemon API reference](docs/daemon-api.md) for Linux and Windows examples, response fields, polling states and errors.

| Route | Response |
| --- | --- |
| `GET /api/v1/status` | Polling state, latest error, and next scheduled poll |
| `GET /api/v1/quota` | Cached quota buckets, timestamp, and stale flag. Returns `503` until a snapshot is available. |
| `GET /api/v1/account` | Portal URL, username, and selected key ID |
| `GET /api/v1/health` | Daemon liveness |
| `GET /api/v1/events` | Recent quota alerts and related events |
| `POST /api/v1/control/pause` | Coordinate a vault update with the CLI and resume automatically |
| `POST /api/v1/control/stop` | Graceful daemon shutdown |

## Release

The [GitHub Actions workflow](.github/workflows/release.yml) runs when you push a version tag such as `v1.2.3`, `1.2.3` or `v1.2.3-rc.1`. Push the workflow to `master` before pushing the tag. After the race tests pass, [GoReleaser](.goreleaser.yml) publishes a GitHub Release with Linux `.tar.gz` and Windows `.zip` archives for AMD64 and ARM64, plus `checksums.txt`. Each archive contains one executable. Tags with a prerelease suffix produce GitHub prereleases.

If the tag exists but no run started, open [Actions → Release](https://github.com/fmotalleb/clirelay-companion/actions/workflows/release.yml), select **Run workflow**, keep `master` as the workflow branch and enter the existing tag in **tag**. The workflow tests and builds the tagged commit, even when `master` has moved on. Leave the tag in place. Pushing an unchanged tag again does not generate a new push event.

GoReleaser also packages the GNOME extension as a separate ZIP and includes its digest in `checksums.txt`. To verify packaging locally without publishing, run `goreleaser check` and `goreleaser release --snapshot --clean` with GoReleaser v2.18.0 and Info-ZIP installed. The second command replaces the contents of `dist/` and writes `clirelay-quota.shell-extension.zip` in the repository root.

Release builds embed their version in the Go build tags so the installer can identify an existing binary without executing it. Keep the archive names, version tag and checksum filename in sync with the updater.

## Build and verify

To build just the extension, run `gnome-extensions pack --force --extra-source=quota.js gnome-extension`. This produces `clirelay-quota@fmotalleb.github.com.shell-extension.zip`. Run its quota tests with `node gnome-extension/quota.test.mjs` using Node.js 22.7 or later.

To include the Linux notification click and dismissal tests, run `CLIAGENT_TEST_BUS=1 dbus-run-session -- go test -race ./...` in a terminal. This uses an isolated D-Bus session and a simulated notification service.

Use Go 1.27.5 or newer. Build one binary per target with `CGO_ENABLED=0 go build -trimpath -o cliagent ./cmd/cliagent` on Linux or `go build -trimpath -o cliagent.exe ./cmd/cliagent` on Windows. For cross-builds, set `GOOS` to `linux` or `windows` and `GOARCH` to `amd64` or `arm64`. Run `go test -race ./...` on Linux with loopback access to exercise setup, refresh, quota caching, and shutdown against a TLS fixture. Native login tasks, desktop notifications, and a streamed Codex request through a real deployment should also be checked on the target systems before release.
