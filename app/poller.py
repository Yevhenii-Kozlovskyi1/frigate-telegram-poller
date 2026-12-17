import json
import logging
import os
import tempfile
import time
from datetime import datetime

import requests

FRIGATE_URL = os.getenv("FRIGATE_URL", "http://frigate:5000").rstrip("/")
TELEGRAM_TOKEN = os.environ["TELEGRAM_TOKEN"]
TELEGRAM_CHAT_ID = os.environ["TELEGRAM_CHAT_ID"]
STATE_FILE = os.getenv("STATE_FILE", "/data/state.json")
POLL_INTERVAL = int(os.getenv("POLL_INTERVAL", "10"))
OVERLAP_SECONDS = int(os.getenv("OVERLAP_SECONDS", "30"))
INITIAL_LOOKBACK_SECONDS = int(os.getenv("INITIAL_LOOKBACK_SECONDS", "300"))
PAGE_SIZE = int(os.getenv("PAGE_SIZE", "100"))

ALLOWED_LABELS = {
    item.strip().lower()
    for item in os.getenv("ALLOWED_LABELS", "person,car").split(",")
    if item.strip()
}
ALLOWED_CAMERAS = {
    item.strip()
    for item in os.getenv("ALLOWED_CAMERAS", "").split(",")
    if item.strip()
}
# Empty ALLOWED_CAMERAS means all cameras.

logging.basicConfig(
    level=os.getenv("LOG_LEVEL", "INFO"),
    format="%(asctime)s %(levelname)s %(message)s",
)
log = logging.getLogger("frigate-telegram")

http = requests.Session()


def load_state():
    if not os.path.exists(STATE_FILE):
        return {
            "checkpoint": time.time() - INITIAL_LOOKBACK_SECONDS,
            "pending": [],
        }

    try:
        with open(STATE_FILE, "r", encoding="utf-8") as f:
            state = json.load(f)
        if not isinstance(state.get("pending"), list):
            raise ValueError("state.pending must be a list")
        if not isinstance(state.get("checkpoint"), (int, float)):
            raise ValueError("state.checkpoint must be a number")
        return state
    except Exception:
        # Do not silently reset a corrupt checkpoint: that could cause
        # unexpected replay. Fail loudly and preserve the file for inspection.
        log.exception("Could not read state file %s", STATE_FILE)
        raise


def save_state(state):
    directory = os.path.dirname(os.path.abspath(STATE_FILE))
    os.makedirs(directory, exist_ok=True)
    fd, temp_path = tempfile.mkstemp(prefix=".state-", suffix=".tmp", dir=directory)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(state, f, indent=2)
            f.flush()
            os.fsync(f.fileno())
        os.replace(temp_path, STATE_FILE)
    finally:
        if os.path.exists(temp_path):
            os.unlink(temp_path)


def fetch_events(after, before):
    """Fetch event pages. Sort order and API filtering are supplemented locally."""
    collected = []
    offset = 0

    while True:
        response = http.get(
            f"{FRIGATE_URL}/api/events",
            params={
                "after": after,
                "before": before,
                "limit": PAGE_SIZE,
                "offset": offset,
                "in_progress": 0,
                "sort": "date_asc",
            },
            timeout=20,
        )
        response.raise_for_status()
        page = response.json()
        if not isinstance(page, list):
            raise RuntimeError(f"Unexpected Frigate events response: {type(page)}")
        collected.extend(page)
        if len(page) < PAGE_SIZE:
            break
        offset += len(page)

    return collected


def is_wanted(event):
    label = str(event.get("label", "")).lower()
    camera = str(event.get("camera", ""))

    if label not in ALLOWED_LABELS:
        return False
    if ALLOWED_CAMERAS and camera not in ALLOWED_CAMERAS:
        return False
    if not event.get("has_snapshot", False):
        return False
    if event.get("end_time") is None:
        return False
    return True


def enqueue_events(events, state):
    # Dedup against the pending queue. Frigate event IDs are unique.
    pending_ids = {item["event_id"] for item in state["pending"]}
    count = 0

    for event in sorted(events, key=lambda e: float(e.get("start_time", 0))):
        event_id = event.get("id")
        if not event_id or event_id in pending_ids or not is_wanted(event):
            continue

        state["pending"].append({
            "event_id": event_id,
            "camera": event["camera"],
            "label": event["label"],
            "start_time": float(event["start_time"]),
            "status": "pending",
        })
        pending_ids.add(event_id)
        count += 1

    state["pending"].sort(key=lambda item: item["start_time"])
    return count


def telegram_send(event):
    event_id = event["event_id"]
    snapshot_url = f"{FRIGATE_URL}/api/events/{event_id}/snapshot.jpg"

    snapshot_response = http.get(snapshot_url, timeout=20)
    snapshot_response.raise_for_status()

    timestamp = datetime.fromtimestamp(event["start_time"]).strftime("%Y-%m-%d %H:%M:%S")
    caption = (
        "🚨 Frigate event\n"
        f"📷 Camera: {event['camera']}\n"
        f"🏷 Object: {event['label']}\n"
        f"🕒 Time: {timestamp}"
    )

    response = http.post(
        f"https://api.telegram.org/bot{TELEGRAM_TOKEN}/sendPhoto",
        data={"chat_id": TELEGRAM_CHAT_ID, "caption": caption},
        files={"photo": ("snapshot.jpg", snapshot_response.content, "image/jpeg")},
        timeout=30,
    )
    response.raise_for_status()
    result = response.json()
    if not result.get("ok"):
        raise RuntimeError(f"Telegram API returned ok=false: {result}")


def poll_once(state):
    now = time.time()
    checkpoint = float(state["checkpoint"])
    # Overlap is intentional; queue deduplication avoids duplicate pending IDs.
    events = fetch_events(max(0, checkpoint - OVERLAP_SECONDS), now)
    logging.debug("Raw polled events: %s", json.dumps(events))
    queued = enqueue_events(events, state)

    # Advance checkpoint only after fetched events are represented in durable
    # state. Atomic save persists queue + checkpoint together.
    state["checkpoint"] = max(checkpoint, now - OVERLAP_SECONDS)
    save_state(state)
    log.info("Fetched %d events; queued %d; pending %d",
             len(events), queued, len(state["pending"]))


def send_pending(state):
    # Send in chronological order. On error, leave this and later items queued.
    while state["pending"]:
        event = state["pending"][0]
        try:
            telegram_send(event)
        except Exception:
            log.exception("Telegram delivery failed for event %s; will retry",
                          event["event_id"])
            return

        state["pending"].pop(0)
        save_state(state)
        log.info("Delivered event %s", event["event_id"])


def main():
    state = load_state()
    # Ensure an initial state exists on disk.
    save_state(state)
    log.info("Starting. Frigate=%s poll_interval=%ss labels=%s cameras=%s",
             FRIGATE_URL, POLL_INTERVAL, sorted(ALLOWED_LABELS),
             sorted(ALLOWED_CAMERAS) if ALLOWED_CAMERAS else "all")

    while True:
        try:
            poll_once(state)
            send_pending(state)
        except Exception:
            log.exception("Polling cycle failed; state checkpoint is unchanged if fetch failed")
        time.sleep(POLL_INTERVAL)


if __name__ == "__main__":
    main()
