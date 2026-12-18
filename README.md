# frigate-telegram-poller (Go)

Polls [Frigate](https://frigate.video) for finished events and runs automations on them
(currently: send a Telegram message). Go port of the original Python poller, with the same
environment variables, the same state-file format, and no third-party dependencies.

## Run

```bash
cp .env.example .env      # set TELEGRAM_TOKEN and TELEGRAM_CHAT_ID
docker compose up -d --build
docker compose logs -f
```

Uncomment the `networks` blocks in `docker-compose.yml` to join Frigate's Compose network
(or point `FRIGATE_URL` at any reachable Frigate URL).

Local development: `make test`, `make run`, `make build`.

## Architecture

```
cmd/poller            composition root: reads config, wires concrete types, handles signals
internal/config       env -> validated Config (reports every problem at once)
internal/domain       entities (Event, State) + ports (EventSource, Notifier, StateStore, Filter)
internal/service      use case: Poller (fetch -> dedup -> filter -> notify -> persist)
internal/infra/
  frigate             EventSource adapter (HTTP, pagination, tolerant JSON decoding)
  telegram            Notifier adapter (Bot API, message formatting, token scrubbing)
  storage             StateStore adapter (atomic JSON file, Python-compatible format)
  httpx               shared *http.Client factory with retry transport
```

Dependency rule: `cmd -> service/infra/config -> domain`. `domain` and `service` never import
`infra`; everything crosses a layer boundary through an interface, so each piece is
unit-testable with fakes.

## Extending

* **New automation / channel** (webhook, MQTT, Home Assistant, Discord): implement
  `domain.Notifier` in `internal/infra/<name>`, construct it in `main.go`. To run several,
  add a small fan-out `Notifier` that calls each one. Note that an event is marked "sent"
  only when the notifier returns nil, so a fan-out should either succeed as a whole or
  track delivery per target.
* **New filtering rules** (score threshold, zones, time of day): implement `domain.Filter`
  (or compose several behind one).
* **Different persistence** (SQLite, Redis): implement `domain.StateStore`.
* **Attach snapshots/clips**: extend `telegram.Notifier` to call `sendPhoto` using
  Frigate's `/api/events/<id>/snapshot.jpg`; the `Event` already carries `HasSnapshot`/`HasClip`.

## Configuration

| Variable | Default | Notes |
|---|---|---|
| `TELEGRAM_TOKEN` | – | required |
| `TELEGRAM_CHAT_ID` | – | required |
| `FRIGATE_URL` | `http://frigate:5000` | |
| `FRIGATE_VERIFY_TLS` | `true` | `false` for self-signed certs |
| `POLL_INTERVAL` | `10` | seconds |
| `OVERLAP_SECONDS` | `30` | re-read window before checkpoint |
| `INITIAL_LOOKBACK_SECONDS` | `300` | used when no state file exists |
| `MAX_RETRY_SECONDS` | `600` | give up on failed deliveries older than this |
| `ALLOWED_LABELS` | `person,car` | empty = all |
| `ALLOWED_CAMERAS` | empty | empty = all |
| `STATE_FILE` | `/data/poller_state.json` | |
| `HTTP_TIMEOUT_SECONDS` | `15` | |
| `TELEGRAM_API_URL` | `https://api.telegram.org` | for a local Bot API server |
| `LOG_LEVEL` / `LOG_FORMAT` | `INFO` / `text` | `text` or `json` |

## Behaviour changes vs. the Python version

* Invalid config (bad number, missing Telegram credentials) fails fast at startup instead of
  silently falling back to defaults.
* A failed Telegram delivery now holds the checkpoint back (until `MAX_RETRY_SECONDS`), so the
  event is retried instead of being lost once it leaves the overlap window.
* State is saved right after each successful send, so a crash/shutdown can't cause duplicates.
* Frigate pagination is followed (the original read only the first 100 events).
* Retries: 502/503/504 for all requests; network errors only for GET (never re-POST a message
  after an ambiguous failure).
* Timestamps in messages are human-readable UTC instead of raw epoch floats.
* The container runs as non-root, with a read-only root filesystem and a named volume for state.
