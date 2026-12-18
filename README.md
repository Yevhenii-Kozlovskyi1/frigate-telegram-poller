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

Local development: run `go mod tidy` once (generates `go.sum`; commit it), then
`make test`, `make run`, `make build`.

## Pipeline

```
Frigate -> [dedup] -> [Filter: label/camera] -> [Gate: throttle] -> Telegram -> history
                                                     |
                                                     +-- denied: recorded as "skipped"
```

## Throttling

An event is sent only if the time since the last **sent** notification with the same key is
at least the gap. Skipped events are recorded, so they are never sent late once the gap passes.

| Setting | Example | Meaning |
|---|---|---|
| `THROTTLE_SECONDS` | `60` | default gap, `0` = off |
| `THROTTLE_BY` | `label,sub_label` | key = any of `label`, `sub_label`, `camera` |
| `THROTTLE_PER_LABEL` | `person:30,car:300` | per-label gap override (`0` = never throttle that label) |

With `label,sub_label`, "person" (no sub_label) and "person / bob" are separate keys.

## Database

SQLite file at `DB_PATH` (default `/data/poller.db`, WAL mode), schema versioned via
`PRAGMA user_version` (see `migrations` in `internal/infra/storage/sqlite.go`).
Tables: `checkpoint` (polling position) and `processed_events` (id, camera, label, sub_label,
status `sent|skipped`, reason, timestamp). That one table serves both de-duplication and
throttling. Rows older than `DB_RETENTION_HOURS` are pruned hourly. Inspect it with:
`docker compose exec` is unavailable (distroless), so copy it out:
`docker cp frigate-telegram-poller:/data/poller.db . && sqlite3 poller.db 'select * from processed_events order by processed_at desc limit 20'`.

To move to PostgreSQL/MySQL later, implement `CheckpointStore` and `ProcessedLog` in a new
adapter and change one line in `main.go`.

## Architecture

```
cmd/poller            composition root: reads config, wires concrete types, handles signals
internal/config       env -> validated Config (reports every problem at once)
internal/domain       entities (Event) + ports (EventSource, Notifier, Filter, Gate, CheckpointStore, ProcessedLog)
internal/service      use case: Poller, AttributeFilter (stateless), Throttle (stateful gate)
internal/infra/
  frigate             EventSource adapter (HTTP, pagination, tolerant JSON decoding)
  telegram            Notifier adapter (Bot API, message formatting, token scrubbing)
  storage             SQLite adapter: checkpoint + processed-event history (pure Go, no CGO)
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
* **New stateless rules** (score threshold, zones, time of day): implement `domain.Filter`.
* **New stateful rules** (quiet hours, daily caps): implement `domain.Gate`.
* **Different persistence**: implement `domain.CheckpointStore` and `domain.ProcessedLog`.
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
| `THROTTLE_SECONDS` / `THROTTLE_BY` / `THROTTLE_PER_LABEL` | `0` / `label,sub_label` / empty | see Throttling |
| `DB_PATH` | `/data/poller.db` | SQLite file |
| `DB_RETENTION_HOURS` | `720` | must exceed the largest throttle gap |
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
* Timestamps in messages are ISO-8601 UTC with milliseconds, e.g. `2026-12-18T05:46:17.220Z`.
* State moved from `poller_state.json` to SQLite (`STATE_FILE` is gone). The old file is not
  imported: on first start the poller looks back `INITIAL_LOOKBACK_SECONDS` and may re-notify
  events from that window once. Set it to `0` to start from "now".
* The container runs as non-root, with a read-only root filesystem and a named volume for state.
