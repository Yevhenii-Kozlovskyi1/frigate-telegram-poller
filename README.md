# frigate-telegram-poller (Go)

Polls [Frigate](https://frigate.video) for finished events, stores them in SQLite, and lets
**subscriptions** react to them (e.g. send a Telegram message). A separate **digest job**
publishes a periodic summary table. Everything that sends something is **disabled by default**.

## Run

```bash
cp .env.example .env      # enable what you want, see below
docker compose up -d --build
docker compose logs -f
```

Run `go mod tidy` once locally (generates `go.sum`; commit it), then `make test`, `make run`.

## Architecture

```
cmd/poller            composition root: config -> concrete types -> run
internal/config       env -> validated Config
internal/domain       Event + ports (EventSource, Subscription, Notifier, EventStore, DeliveryLog, ...)
internal/service      Poller (store + dispatch), NotifySubscription, Throttle, DigestJob
internal/infra/
  frigate             EventSource adapter
  telegram            Notifier + DigestPublisher adapter
  storage             SQLite: checkpoint, events, deliveries, job state
  httpx               *http.Client factory with retries
```

```
                      +--> Subscription "telegram" (throttle -> Telegram)      [SUBSCRIPTIONS=telegram]
Frigate -> Filter -> store events
                      +--> (your own subscription)

store events ----------> DigestJob (every DIGEST_INTERVAL_SECONDS) -> Telegram [DIGEST_ENABLED=true]
```

The poller never sends anything itself. For every stored event it asks each enabled
subscription to `Handle` it; the subscription returns *delivered* or *skipped* (with a reason),
and the outcome is recorded per event and subscription, so nothing is handled twice.

## Subscriptions

`SUBSCRIPTIONS` is a comma-separated list; empty (the default) enables none, and events are
still stored. Currently supported: `telegram`.

Throttling belongs to the telegram subscription:

| Setting | Example | Meaning |
|---|---|---|
| `THROTTLE_SECONDS` | `60` | default gap, `0` = off |
| `THROTTLE_BY` | `label,sub_label` | key = any of `label`, `sub_label`, `camera` |
| `THROTTLE_PER_LABEL` | `person:30,car:300` | per-label gap override (`0` = never throttle that label) |

Skipped events are recorded, so they are never sent late once the gap passes.

**Add a subscription** (webhook, MQTT, Home Assistant...): implement `domain.Subscription`
(`Name()` and `Handle(ctx, ev) (Outcome, error)`), add its name to `config.go`, and construct it
in the `switch` in `main.go`.

## Digest job

Every `DIGEST_INTERVAL_SECONDS` (default 3600) it publishes one compact message with the events
stored during that period, **aggregated by time range** (`DIGEST_BUCKET_SECONDS`, default 900)
and then by label / sub label:

```
Frigate digest · 14 events
2026-12-18 06:00 → 07:00 (CET)

06:00–06:15 · 5
person (bob) ×3 · top 0.92 · clip
person · 0.71 · clip
car · 0.88 · clip

06:30–06:45 · 9
person ×9 · top 0.97 · clip
```

* `clip` is a tappable link to the best-scored event's clip of that group, built as
  `<DIGEST_CLIP_BASE_URL>/vod/event/<id>/master.m3u8` (HLS playback; plays natively in Safari).
  Set `DIGEST_CLIP_BASE_URL` to the scheme + host[:port] people can reach, e.g.
  `https://192.168.1.129:8971`; it defaults to `FRIGATE_URL`. Link previews are disabled.
* Time ranges are aligned to the local clock; ranges without events are omitted.
* The date is written once: in the header, and again only when a range falls on another day.
* Long digests are split into several messages ("part 1/3").
* Periods are tracked in the database: a restart neither loses nor repeats a period. The first
  ever start begins the first period at that moment. A failed publish is retried.
* `DIGEST_SKIP_EMPTY=true` (default) sends nothing for an empty period.
* It only reads the event store, so it can later be moved to its own process.

## Time zone

Every date/time the app shows (Telegram messages and log lines) uses `TIMEZONE`, an IANA name such
as `Europe/Berlin` (falls back to `TZ`, then UTC). The zone database is embedded in the binary,
so it works in the distroless image. Stored data is unaffected. In single-event messages the
window shows the date once when it stays within one day:
`Window: 2026-12-18 07:46:17.220 → 07:46:25.000 (CET)`.

## Database

SQLite at `DB_PATH` (WAL), schema versioned with `PRAGMA user_version` (`migrations` in
`internal/infra/storage/sqlite.go`). Tables: `checkpoint`, `events`, `deliveries`
(per event + subscription: sent/skipped + reason), `job_runs`. Rows older than
`DB_RETENTION_HOURS` are pruned hourly. Inspect:
`docker cp frigate-telegram-poller:/data/poller.db . && sqlite3 poller.db 'select * from deliveries order by at_ms desc limit 20'`

## Configuration

| Variable | Default | Notes |
|---|---|---|
| `SUBSCRIPTIONS` | empty | enabled subscriptions; empty = none |
| `TELEGRAM_TOKEN` / `TELEGRAM_CHAT_ID` | empty | required if telegram subscription or digest is enabled |
| `TELEGRAM_API_URL` | `https://api.telegram.org` | for a local Bot API server |
| `TIMEZONE` | empty (UTC) | IANA zone for all displayed times, e.g. `Europe/Berlin` |
| `FRIGATE_URL` | `http://frigate:5000` | |
| `FRIGATE_VERIFY_TLS` | `true` | `false` for self-signed certs |
| `POLL_INTERVAL` | `10` | seconds |
| `OVERLAP_SECONDS` | `30` | re-read window before checkpoint |
| `INITIAL_LOOKBACK_SECONDS` | `300` | used when there is no saved checkpoint |
| `MAX_RETRY_SECONDS` | `600` | give up on failed handling older than this |
| `MAX_EVENT_SECONDS` | `600` | longest expected event; checkpoint trails "now" by at most this |
| `ALLOWED_LABELS` / `ALLOWED_CAMERAS` | `person,car` / empty | which events are stored; empty = all |
| `THROTTLE_SECONDS` / `THROTTLE_BY` / `THROTTLE_PER_LABEL` | `0` / `label,sub_label` / empty | telegram subscription |
| `DIGEST_ENABLED` | `false` | |
| `DIGEST_INTERVAL_SECONDS` | `3600` | length of each reporting period |
| `DIGEST_BUCKET_SECONDS` | `900` | time-range size inside a digest; multiple of 60 |
| `DIGEST_CLIP_BASE_URL` | `FRIGATE_URL` | scheme + host[:port] for clip links (`/vod/event/<id>/master.m3u8`) |
| `DIGEST_SKIP_EMPTY` | `true` | |
| `DB_PATH` / `DB_RETENTION_HOURS` | `/data/poller.db` / `720` | retention must exceed throttle gaps and digest interval |
| `HTTP_TIMEOUT_SECONDS` | `15` | |
| `LOG_LEVEL` / `LOG_FORMAT` | `INFO` / `text` | `text` or `json` |

## Upgrading from the previous version

* Times in messages and logs are now in `TIMEZONE` (previously UTC with a `Z` suffix), and the
  digest is an aggregated, tappable list instead of a table. Set `TIMEZONE` to see local time.

* Notifications are now off unless `SUBSCRIPTIONS=telegram`; the Telegram credentials are no
  longer mandatory.
* `ALLOWED_LABELS` / `ALLOWED_CAMERAS` now decide which events are *stored* (and therefore
  appear in the digest), not only which are notified.
* The old `processed_events` table is dropped by the migration. Events from the last
  `INITIAL_LOOKBACK_SECONDS` may be notified once more if you enable the subscription right away.
