# CLIRelay Companion

`cliagent` signs in to a regular CLIRelay account, polls account and selected Codex key quotas every five minutes, and sends a desktop notification when a quota bucket drops below the configured threshold. The default threshold is 15%.

## Set up

Run `cliagent.exe setup` on Windows or `./cliagent setup` on Linux from the downloaded binary. Enter the portal URL, username, and password. The agent accepts the portal page URL ending in `/manage/apikey-lookup` or the HTTPS deployment base. It validates the account before saving. The portal password is discarded after sign-in.

On Windows, setup adds the installed binary's directory to the current user's `PATH`. On Linux, setup installs `~/.local/bin/cliagent`. If your login doesn't include that directory on `PATH`, add it to your login configuration or explicitly run `sudo ./cliagent install-command --system` to install it in `/usr/local/bin`.

For automation, use `cliagent setup --non-interactive --portal https://relay.example --username alice` and supply the portal password on the first line of stdin. Use `--service` for automatic startup, `--monitor=false` to turn off polling, and `--threshold` and `--port` to change the defaults. Run `cliagent setup --help` for all options.

## Run and inspect

- `cliagent daemon` runs in the foreground. Setup can also enable a Windows logon task or an optional systemd user service on Linux.
- `cliagent service install` enables startup and starts the daemon. Use `service start`, `service stop`, `service status`, or `service uninstall` to manage it. The Windows task runs when the owning user is logged in.
- `cliagent status`, `cliagent quota [--json]`, and `cliagent events` query the running daemon. The most recent successful quota snapshot remains readable when upstream requests fail.
- `cliagent config show` and `cliagent config validate` inspect saved settings. Stop the daemon for `config update` or a new `setup`, then start it again. If the daemon reports `reauth_required`, run setup to create a new session.

Background logs are written to `daemon.log` under the agent's user configuration directory. The agent reports unavailable desktop notifications in the event history, which also works in headless sessions.

## Codex

Run `cliagent codex configure --mode cli|desktop|both` with the daemon stopped. Use `--key-id` to choose a key and `--model` to choose a model exposed by the gateway. The CLI uses `codex --profile clirelay` for CLI-only setup. Desktop-only setup adds a gateway to select in the desktop app. Selecting both replaces the shared default provider and model with the selected gateway and model. Use `cliagent codex status` to inspect the setup. Use `cliagent codex restore` to remove settings the agent applied. Stop the daemon before configuring or restoring.

The integration sets `CLIRELAY_API_KEY` in the **machine-wide plaintext environment**. Other accounts on the machine may be able to read the key. On Windows, open an elevated terminal as the same user because setup uses `setx /M`, which also receives the key in its arguments. On Linux, setup uses `sudo` to update `/etc/environment`. Sign out of the OS and sign back in after configuration or restore. Linux clients need a login environment that reads `/etc/environment`. Non-interactive Codex setup requires `--allow-machine-env`.

## Vault and localhost API

The agent keeps encrypted state under `$XDG_CONFIG_HOME/cliagent` or `~/.config/cliagent` on Linux and `%AppData%\cliagent` on Windows. Windows uses current-user DPAPI. Linux defaults to the unlocked Secret Service collection. For unattended headless Linux, pass `--vault-key-file` with an operator-provisioned file containing 32 random bytes, outside the agent directory with owner-only access. Alternatively, `--vault-passphrase` prompts for a passphrase and requires an interactive foreground daemon. In non-interactive setup, `--vault-passphrase-stdin` reads the vault passphrase from the second stdin line.

Stop the daemon before using `cliagent config rotate-vault`. To change the Linux protection method, pass `--vault-key-file` or `--vault-passphrase`. To migrate from a passphrase to automatic startup, rotate to an external key file or to the platform vault, then install the service. Keep a secure copy of an external key file if recovery is needed. If the protection key is lost, stop the daemon, move `vault.json` to a safe location and run setup again. Any Codex configuration and machine-wide key left by the old vault must be removed manually before reconfiguring.

The daemon binds to `127.0.0.1:18765` by default. Every route requires an `Authorization: Bearer <token>` header. To use your own local API client, run `cliagent config export-api-token` to export the token to an owner-only file inside the agent directory. Remove that export when it is no longer needed. The API returns account and quota metadata.

| Route | Response |
| --- | --- |
| `GET /api/v1/status` | Polling state, latest error, and next scheduled poll |
| `GET /api/v1/quota` | Cached quota buckets, timestamp, and stale flag. Returns `503` until a snapshot is available. |
| `GET /api/v1/account` | Portal URL, username, and selected key ID |
| `GET /api/v1/health` | Daemon liveness |
| `GET /api/v1/events` | Recent quota alerts and related events |
| `POST /api/v1/control/stop` | Graceful daemon shutdown |

## Build and verify

Use Go 1.27.5 or newer. Build one binary per target with `CGO_ENABLED=0 go build -trimpath -o cliagent ./cmd/cliagent` on Linux or `go build -trimpath -o cliagent.exe ./cmd/cliagent` on Windows. For cross-builds, set `GOOS` to `linux` or `windows` and `GOARCH` to `amd64` or `arm64`. Run `go test -race ./...` on Linux with loopback access to exercise setup, refresh, quota caching, and shutdown against a TLS fixture. Native login tasks, desktop notifications, and a streamed Codex request through a real deployment should also be checked on the target systems before release.
