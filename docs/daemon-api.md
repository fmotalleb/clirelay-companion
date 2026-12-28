# cliagent daemon API v1

Use this API to read the signed-in account's quota from another local program. Reads return the daemon's in-memory view immediately. They never trigger a CLIRelay request. For a one-off check, `cliagent quota --json` uses the same endpoint and handles authentication for you.

## Connect

1. Run `cliagent setup` and start the daemon with `cliagent service start` or `cliagent daemon` if it is not already running.
2. Check the port with `cliagent config show`. The default base URL is `http://127.0.0.1:18765/api/v1`. Use `cliagent config update --port 18766` to change it. Reconnect to the new port after the change.
3. Run `cliagent config export-api-token`. The command prints the path to a plaintext file containing the local token followed by a newline. On Linux the file is `${XDG_CONFIG_HOME:-$HOME/.config}/cliagent/api-token`. On Windows it is `%AppData%\cliagent\api-token`.
4. Read the file, trim the newline and send exactly one `Authorization: Bearer <token>` header on every request, including health checks. Use the local token here. Keep portal credentials and Codex keys out of these requests.

**Anyone with the token can read account metadata and stop the daemon.** Restrict access to the file and remove the export when finished. Deleting the file does not revoke copies of the token. Avoid logging the header or putting the token in a URL or command argument.

Connect directly to the IPv4 loopback address. The server requires the exact `Host: 127.0.0.1:<port>` header, so using `localhost` as the hostname fails. Requests with a nonempty `Origin` header or `Sec-Fetch-Site: cross-site` are rejected. Bypass HTTP proxies and disable redirects in your client.

### Linux example

After exporting the token, pass the header to curl over standard input. Replace the port if you changed it.

```sh
token_file="${XDG_CONFIG_HOME:-$HOME/.config}/cliagent/api-token"
printf 'Authorization: Bearer %s\n' "$(cat "$token_file")" |
  curl -q --noproxy '*' --header @- --fail-with-body http://127.0.0.1:18765/api/v1/quota
```

### Windows example

In PowerShell 7, after exporting the token, run the following commands.

```powershell
$tokenPath = Join-Path $env:APPDATA 'cliagent\api-token'
$headers = @{ Authorization = 'Bearer ' + (Get-Content -Raw $tokenPath).Trim() }
Invoke-RestMethod -Uri 'http://127.0.0.1:18765/api/v1/quota' -Headers $headers -NoProxy -MaximumRedirection 0
```

## Read endpoints

All paths below are relative to `/api/v1`. No request body or query parameters are needed. Successful reads return HTTP 200 with JSON. Responses use `Cache-Control: no-store`. Timestamps are RFC 3339 strings and may contain fractional seconds. Optional fields may be absent.

### GET /health

```json
{"status":"ok"}
```

This confirms the local HTTP server is responding. It also succeeds while monitoring is disabled or the portal is unreachable. Check `/status` for polling health.

### GET /status

```json
{
  "state": "ready",
  "monitoring": true,
  "threshold_percent": 15,
  "started_at": "2026-12-28T10:00:00Z",
  "next_poll_at": "2026-12-28T10:10:00Z"
}
```

`monitoring` reflects the configured preference. `started_at` is the daemon start time. The optional `next_poll_at` is the scheduled poll or retry time. The optional `error` string describes a problem for humans. Use `state` for program logic.

| State | Meaning and suggested action |
| --- | --- |
| `starting` | Initializing or reloading settings. Wait for a poll. |
| `ready` | The latest poll succeeded. Normal polling runs every five minutes. |
| `retrying` | A poll failed. The daemon backs off and respects upstream retry delays. |
| `reauth_required` | Sign in again with `cliagent setup` to resume polling. |
| `monitoring_disabled` | Enable polling with `cliagent config update --monitor=true`. |
| `configuring` | The CLI is updating settings. The daemon resumes automatically. |

### GET /quota

```json
{
  "observed_at": "2026-12-28T10:05:00Z",
  "buckets": [
    {
      "scope": "account",
      "metric": "requests",
      "window": "day",
      "limit": 100,
      "used": 90,
      "remaining_percent": 10
    },
    {
      "scope": "key",
      "key_id": "key-42",
      "rule_id": "rule-3",
      "metric": "tokens",
      "window": "5h",
      "limit": 50000,
      "used": 12500,
      "remaining_percent": 75,
      "resets_at": "2026-12-28T12:00:00Z"
    }
  ],
  "stale": false
}
```

- `observed_at` records the last successful observation. Use it to assess the age of the data. `stale: true` means the daemon is serving a previous snapshot, for example after a restart or a failed poll. A stale snapshot still returns HTTP 200.
- Before any snapshot is available, the response is HTTP 503 with `{"error":"quota_unavailable"}`. Check `/status` for the reason. A successful response with `buckets: []` means the portal supplied no usable limits.
- Optional `key_unavailable: true` means the selected key was absent or inactive at observation time. Account buckets can still be available.
- Identify each bucket by `scope` (`account` or `key`), optional `key_id` and `rule_id`, `metric` and `window`. Buckets can overlap. Do not sum them.
- `metric` is `requests`, `tokens` or `cost`. `limit` and `used` use the portal's units for that metric. `remaining_percent` is a floating-point number from 0 to 100, clamped to zero when usage exceeds the limit. Round it for display.
- Standard windows are `5h`, `day`, `week`, `month` and `lifetime`. Cost buckets may use other portal period names. `resets_at` is optional.

### GET /account

```json
{"username":"alice","portal":"https://relay.example","key_id":"key-42"}
```

`portal` is the configured portal base URL. The optional `key_id` identifies the selected key. The API does not return API key values, portal passwords or session tokens.

### GET /events

```json
[
  {
    "at": "2026-12-28T10:05:00Z",
    "kind": "quota_low",
    "bucket": {
      "scope": "account",
      "metric": "requests",
      "window": "day",
      "limit": 100,
      "used": 90,
      "remaining_percent": 10
    }
  },
  {"at":"2026-12-28T10:10:00Z","kind":"reauth_required"}
]
```

Returns up to 200 persisted events in recording order, oldest first, or `[]` when empty. Reading events does not clear them.

| Kind | Meaning |
| --- | --- |
| `quota_low` | A bucket was first observed strictly below `threshold_percent`. The daemon suppresses repeats while it stays below the threshold. |
| `notification_unavailable` | The daemon could not deliver the desktop alert for the included bucket. |
| `reauth_required` | The portal session needs a new sign-in. No bucket is attached. |

## Control endpoints

Send an authenticated POST with an empty body. HTTP 202 acknowledges the request before the operation completes.

| Path | Response | Effect |
| --- | --- | --- |
| `/control/pause` | `{"status":"pausing"}` | Used by the CLI during configuration. The daemon finishes any in-flight poll, releases its vault lock, waits for the editor, then reloads settings. Without an editor it can resume immediately. |
| `/control/stop` | `{"status":"stopping"}` | Begins graceful shutdown. The service remains installed. |

For configuration changes, use the CLI so the editor holds the required lock. There is no manual resume endpoint.

## Errors

| HTTP status | JSON `error` value | Action |
| --- | --- | --- |
| 401 | `unauthorized` | Send a single valid Bearer header. Re-export the local token if needed. |
| 403 | `loopback_request_required` | Check the exact host and port and the browser headers described above. |
| 409 | `already_pausing` | A pause request is already queued. Wait for the current update. |
| 503 | `quota_unavailable` | No quota snapshot is available. Check `/status`. |

Unknown routes and unsupported methods can return plain-text 404 or 405 responses. Check the HTTP status before decoding a response. If the connection fails, verify the port and run `cliagent service status` or start the foreground daemon.
