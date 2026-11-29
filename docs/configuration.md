# Configuration

This document explains the configuration options for the application.

Configuration values are resolved with the following precedence:

1. **Command line flags** (highest)
2. **System environment variables** (`os.Getenv`)
3. **Configuration file** (`.env`) (lowest)

If the `.env` file does not exist, the application will run directly using system environment variables or CLI flags without error.

## Configuration File

The application can read configuration from an environment file.
The default file path is `.env` in the current working directory.
You can specify a different path with the `--config` flag.

The file parser supports these features:

- Standard `KEY=VALUE` pairs.
- Lines with an `export ` prefix.
- Single quotes and double quotes around values.
- Comments that start with a `#` character.
- Blank lines and whitespace trimming.

## Environment Variables

The table below lists all supported environment variables:

| Variable              | Required | Default | Description                                                                                     |
| --------------------- | -------- | ------- | ----------------------------------------------------------------------------------------------- |
| `ETHOL_EMAIL`         | Yes      | None    | The PENS CAS username or NRP.                                                                   |
| `ETHOL_PASSWORD`             | Yes      | None    | The PENS CAS account password.                                                                  |
| `TELEGRAM_TOKEN`             | No       | None    | The API token from BotFather for Telegram updates.                                              |
| `TELEGRAM_CHAT_ID`           | No       | None    | The Telegram chat ID that receives messages and issues commands.                                |
| `TELEGRAM_COMMAND_THREAD_ID` | No       | `0`     | Forum topic thread ID where bot commands are accepted and replied to.                           |
| `TELEGRAM_NOTIF_THREAD_ID`   | No       | `0`     | Forum topic thread ID where notifications and alerts are posted.                                |
| `ETHOL_AUTO_PRESENCE`        | No       | `false` | Enables automated attendance scanning and submission (`true`, `1`, `yes`). Disabled by default. |
| `ETHOL_STATE_RETENTION_DAYS` | No       | `90`    | Retention window in days for state records (0 disables auto-pruning).                           |
| `ETHOL_NOTIF_POLL_INTERVAL`  | No       | `60s`   | Interval for academic notification polling (Go duration, e.g. `60s`, `2m`).                     |
| `ETHOL_INSECURE_ALLOW_EXPIRED_CERT` | No | `false` | Allows expired HTTPS certificates for `*.pens.ac.id` while still verifying CA chain and hostname (`true`, `1`, `yes`). |
| `ETHOL_HA_PEER`             | No       | None    | Remote peer address (`host:port`) for HA heartbeat exchange. When empty, HA mode is disabled.   |
| `ETHOL_HA_BIND`             | No       | `:7400` | Local UDP bind address for HA heartbeat listener.                                               |
| `ETHOL_HA_SECRET`           | No       | None    | Shared secret for authenticating UDP heartbeat frames via HMAC-SHA256.                          |
| `ETHOL_HA_PRIORITY`         | No       | `0`     | Election priority for HA failover (lower value wins). Tiebreaker: lexicographical bind address. |
| `ETHOL_HA_HEARTBEAT_INTERVAL` | No     | `2s`    | Interval between outgoing UDP heartbeats (Go duration, e.g. `2s`).                              |
| `ETHOL_HA_FAILOVER_TIMEOUT` | No       | `6s`    | Heartbeat silence duration on standby before promoting to leader (Go duration, e.g. `6s`).     |
| `LOG_LEVEL`                 | No       | `info` (release) / `debug` (dev) | Log verbosity level: `debug`, `info`, `warn`, or `error`.                                      |

> **Note:** Both `ETHOL_EMAIL` and `ETHOL_PASSWORD` are required (via flag, system env, or file).
> If Telegram variables are empty, the application disables the Telegram integration.
> If `ETHOL_AUTO_PRESENCE` is disabled or unset, the daemon runs in academic-only mode without scanning or submitting attendance.
> `ETHOL_AUTO_PRESENCE` has **no corresponding CLI flag**; it can only be set via the `.env` file or a system environment variable.

## Example File

Here is an example `.env` file:

```bash
# ETHOL PENS Credentials
ETHOL_EMAIL=1234567890
ETHOL_PASSWORD=secret_password_here

# Telegram Notification (Optional)
TELEGRAM_TOKEN=123456789:ABCdefGhIJKlmNoPQRsTUVwxyZ
TELEGRAM_CHAT_ID=987654321

# Auto-Presence (Optional, disabled by default)
ETHOL_AUTO_PRESENCE=true
```

## Command Line Flags

You can control the application using command line flags:

| Flag                            | Default              | Description                                                           |
| ------------------------------- | -------------------- | --------------------------------------------------------------------- |
| `--config`                      | `.env`               | Path to the configuration file (optional if env vars/flags provided). |
| `--username`                    | None                 | ETHOL CAS username or NRP.                                            |
| `--password`                    | None                 | ETHOL CAS password.                                                   |
| `--telegram-token`              | None                 | Telegram bot token.                                                   |
| `--telegram-chat-id`            | None                 | Telegram chat ID.                                                     |
| `--telegram-command-thread-id`  | `0`                  | Forum topic thread ID where bot commands are accepted.                |
| `--telegram-notif-thread-id`    | `0`                  | Forum topic thread ID where notifications are sent.                   |
| `--state`                       | `attended_keys.json` | Path to the JSON state file.                                          |
| `--state-retention-days`        | `90`                 | Days to retain presence state records (0 disables auto-pruning).      |
| `--once`             | `false`              | Run a single scan pass and exit immediately.                          |
| `--concurrency`      | `4`                  | Number of worker goroutines for course checks.                        |
| `--notif-poll-interval`         | `60s`                | Notification poll interval (0 uses config/default).                   |
| `--insecure-allow-expired-cert` | `false`              | Allow expired HTTPS certificates for `*.pens.ac.id`.                  |
| `--ha-peer`                     | None                 | Peer address `host:port` for heartbeat exchange.                      |
| `--ha-bind`                     | `:7400`              | Local bind address for heartbeat listener.                            |
| `--ha-secret`                   | None                 | Shared secret for heartbeat HMAC authentication.                      |
| `--ha-priority`                 | `0`                  | Election priority (lower wins).                                       |
| `--ha-heartbeat-interval`       | `2s`                 | Heartbeat send interval.                                              |
| `--ha-failover-timeout`         | `6s`                 | Duration of missed heartbeats before standby promotes to leader.      |
| `--version`          | `false`              | Print program version and exit.                                       |

### Example Flag Commands

Run directly with CLI credentials:

```bash
./ethold --username 1234567890 --password secret_password_here --once
```

Run one scan with debug logging:

```bash
LOG_LEVEL=debug ./ethold --config /etc/ethol/.env --once
```

Run with 8 worker threads and a custom state file:

```bash
./ethold --concurrency 8 --state /var/lib/ethol/state.json
```

---

## Log Formatting & Verbosity

`ethold` formats console logs with compact timestamps, level badges (`[DEBUG]`, `[INFO ]`, `[WARN ]`, `[ERROR]`), and key-value attributes.

### Log Levels

Configured via the `LOG_LEVEL` environment variable (defaults to `info` in release builds, `debug` in dev builds):

- `debug`: Detailed diagnostic output (HTTP requests, scan windows, course probes)
- `info`: Standard operational messages (startup, auth, attendance submission, daemon state)
- `warn`: Recoverable failures (retryable API errors, degraded notification attempts)
- `error`: Unrecoverable errors requiring action (invalid credentials, fatal scan failures)

> **Note:** Dev builds (`-tags dev`) default to `debug` level instead of `info`, but can still be overridden with `LOG_LEVEL`.

- **Color Support**: ANSI colors are enabled on interactive terminals (TTY).
- **Auto-Suppression**: Colors are automatically stripped when stdout is redirected, piped to another process, or when `NO_COLOR` / `TERM=dumb` is set.
- **Docker**: Containers run non-TTY stdout by default. To preserve colors in Docker Compose logs, enable `tty: true` on the service.

