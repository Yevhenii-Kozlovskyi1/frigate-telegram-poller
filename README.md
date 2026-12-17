# Frigate Telegram Poller

A small polling service that retrieves completed Frigate events through the REST API,
persists a checkpoint and pending Telegram notifications in a JSON state file, and
sends event snapshots to a Telegram bot.

## Setup

1. Copy `.env.example` to `.env` and fill in the Telegram bot token and chat ID.
2. Ensure Frigate's Compose network name is `frigate_default` and Frigate's service
   name is `frigate`. If yours differs, update `docker-compose.yml`.
3. Create the data directory and start:

   ```sh
   mkdir -p data
   docker compose up -d --build
   docker compose logs -f frigate-telegram-poller
   ```

## Network note

This Compose file joins an existing external network named `frigate_default`.
Check the actual name using `docker network ls`; Compose often prefixes it with
the project name (for example, `homeassistant_frigate_default`). Change the
external network name accordingly. The Frigate service should be resolvable as
`frigate` on that network; otherwise use its Compose service name in `FRIGATE_URL`.

## Behavior and limitations

- Polls `/api/events` at the configured interval; only completed events with snapshots
  and matching labels/cameras are queued.
- State file is `./data/state.json` on the host.
- Overlap is intentional; pending event IDs are deduplicated.
- Initial startup looks back 5 minutes by default.
- Telegram send is at-least-once in practice: a crash after Telegram accepts a
  message but before the state file is updated can result in a duplicate.
- Frigate must retain events long enough for the service to poll and retrieve snapshots.
- Run a single instance; the JSON file is not designed for concurrent writers.
- If the state file is corrupted, the app exits rather than resetting it and risking
  accidental replay. Restore from backup or inspect/fix the file.
