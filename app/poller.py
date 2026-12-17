import json
import logging
import os
import signal
import sys
import time
from pathlib import Path
from typing import Any

import requests
from requests.adapters import HTTPAdapter
from urllib3.util.retry import Retry

logger = logging.getLogger("frigate-telegram-poller")

_STOP_REQUESTED = False


def _handle_signal(signum: int, _frame: Any) -> None:
    global _STOP_REQUESTED
    logger.info("Received signal %s; finishing current cycle and stopping.", signum)
    _STOP_REQUESTED = True


def configure_logging() -> None:
    level_name = os.getenv("LOG_LEVEL", "INFO").strip().upper()
    level = getattr(logging, level_name, logging.INFO)
    logging.basicConfig(
        level=level,
        format="%(asctime)s %(levelname)-8s [%(name)s] %(message)s",
        force=True,
    )
    logger.setLevel(level)
    logger.debug("Logging initialized at level %s", logging.getLevelName(level))


def env_str(name: str, default: str = "") -> str:
    val = os.getenv(name)
    return default if val is None else val.strip()


def env_float(name: str, default: float) -> float:
    raw = env_str(name, "")
    if not raw:
        return default
    try:
        return float(raw)
    except ValueError:
        logger.warning("Invalid float for %s=%r; using default %s", name, raw, default)
        return default


def env_csv_set(name: str, default: str = "") -> set[str]:
    raw = env_str(name, default)
    if not raw:
        return set()
    return {item.strip() for item in raw.split(",") if item.strip()}


def build_http_session() -> requests.Session:
    session = requests.Session()
    retry = Retry(
        total=3,
        backoff_factor=0.5,
        status_forcelist=(502, 503, 504),
        allowed_methods=frozenset(["GET", "POST"]),
        raise_on_status=False,
    )
    adapter = HTTPAdapter(max_retries=retry)
    session.mount("http://", adapter)
    session.mount("https://", adapter)
    return session


def load_state(state_path: Path, initial_lookback_seconds: float, now: float) -> dict[str, Any]:
    default_checkpoint = max(0.0, now - initial_lookback_seconds)
    default_state: dict[str, Any] = {
        "checkpoint": default_checkpoint,
        "sent_ids": [],
    }

    if not state_path.exists():
        logger.debug(
            "State file %s does not exist; initializing checkpoint=%.3f (lookback=%.1fs)",
            state_path,
            default_checkpoint,
            initial_lookback_seconds,
        )
        return default_state

    try:
        raw_text = state_path.read_text(encoding="utf-8")
        data = json.loads(raw_text)
        checkpoint = float(data.get("checkpoint", default_checkpoint))
        sent_ids = data.get("sent_ids", [])
        if not isinstance(sent_ids, list):
            sent_ids = []
        logger.debug(
            "Loaded state from %s: checkpoint=%.3f sent_ids_count=%d",
            state_path,
            checkpoint,
            len(sent_ids),
        )
        return {"checkpoint": checkpoint, "sent_ids": sent_ids[-500:]}
    except Exception:
        logger.exception("Failed to load state file %s; using fresh lookback checkpoint", state_path)
        return default_state


def save_state(state_path: Path, state: dict[str, Any]) -> None:
    state_path.parent.mkdir(parents=True, exist_ok=True)
    payload = {
        "checkpoint": state["checkpoint"],
        "sent_ids": state["sent_ids"][-500:],
    }
    tmp_path = state_path.with_suffix(".tmp")
    tmp_path.write_text(json.dumps(payload, indent=2), encoding="utf-8")
    tmp_path.replace(state_path)
    logger.debug(
        "Saved state to %s: checkpoint=%.3f sent_ids_count=%d",
        state_path,
        payload["checkpoint"],
        len(payload["sent_ids"]),
    )


def fetch_events(
    http: requests.Session,
    frigate_url: str,
    after_ts: float,
    before_ts: float,
    verify_tls: bool,
    timeout: float = 15.0,
) -> list[dict[str, Any]]:
    base = frigate_url.rstrip("/")
    url = f"{base}/api/events"
    params = {
        "after": after_ts,
        "before": before_ts,
        "limit": 100,
        "offset": 0,
        "in_progress": 0,
        "sort": "date_asc",
    }
    logger.debug("Requesting Frigate events: url=%s params=%s verify_tls=%s", url, params, verify_tls)
    response = http.get(url, params=params, timeout=timeout, verify=verify_tls)
    logger.debug(
        "Frigate response status=%s elapsed=%.3fs content_length=%s",
        response.status_code,
        response.elapsed.total_seconds(),
        response.headers.get("Content-Length"),
    )
    response.raise_for_status()

    payload = response.json()
    if not isinstance(payload, list):
        raise ValueError(f"Expected list from /api/events, got {type(payload).__name__}: {payload!r}")

    logger.debug("Received %d event(s) from Frigate", len(payload))
    if logger.isEnabledFor(logging.DEBUG) and payload:
        for ev in payload:
            logger.debug(
                "Event summary id=%s camera=%s label=%s sub_label=%s start_time=%s end_time=%s has_snapshot=%s has_clip=%s thumbnail=%s",
                ev.get("id"),
                ev.get("camera"),
                ev.get("label"),
                ev.get("sub_label"),
                ev.get("start_time"),
                ev.get("end_time"),
                ev.get("has_snapshot"),
                ev.get("has_clip"),
                ev.get("thumbnail"),
            )
        logger.debug("Full polled events JSON: %s", json.dumps(payload))

    return payload


def should_send_event(
    event: dict[str, Any],
    allowed_labels: set[str],
    allowed_cameras: set[str],
    sent_ids_set: set[str],
) -> tuple[bool, str]:
    event_id = str(event.get("id") or "")
    if not event_id:
        return False, "missing event id"

    if event_id in sent_ids_set:
        return False, "already in sent_ids state"

    label = str(event.get("label") or "")
    if allowed_labels and label not in allowed_labels:
        return False, f"label={label!r} not in ALLOWED_LABELS={sorted(allowed_labels)}"

    camera = str(event.get("camera") or "")
    if allowed_cameras and camera not in allowed_cameras:
        return False, f"camera={camera!r} not in ALLOWED_CAMERAS={sorted(allowed_cameras)}"

    return True, "matched filters and not previously sent"


def format_telegram_message(event: dict[str, Any]) -> str:
    event_id = event.get("id", "unknown")
    camera = event.get("camera", "unknown")
    label = event.get("label", "unknown")
    sub_label = event.get("sub_label")
    data = event.get("data") if isinstance(event.get("data"), dict) else {}
    score = data.get("score")
    sub_label_score = data.get("sub_label_score")
    has_clip = event.get("has_clip")
    has_snapshot = event.get("has_snapshot")
    start_time = event.get("start_time")
    end_time = event.get("end_time")

    lines = [
        f"Frigate Event: {label}" + (f" ({sub_label})" if sub_label else ""),
        f"Camera: {camera}",
        f"Event ID: {event_id}",
    ]
    if score is not None:
        lines.append(f"Score: {score:.2f}" if isinstance(score, (int, float)) else f"Score: {score}")
    if sub_label and sub_label_score is not None:
        lines.append(
            f"Sub-label score: {sub_label_score:.2f}"
            if isinstance(sub_label_score, (int, float))
            else f"Sub-label score: {sub_label_score}"
        )
    lines.append(f"Clip: {has_clip} | Snapshot: {has_snapshot}")
    if start_time is not None or end_time is not None:
        lines.append(f"Window: {start_time} -> {end_time}")

    return "\n".join(lines)


def send_telegram_message(
    http: requests.Session,
    token: str,
    chat_id: str,
    text: str,
    event_id: str,
    timeout: float = 15.0,
) -> bool:
    if not token or not chat_id:
        logger.error(
            "Cannot send event id=%s to Telegram: TELEGRAM_TOKEN or TELEGRAM_CHAT_ID is empty",
            event_id,
        )
        return False

    url = f"https://api.telegram.org/bot{token}/sendMessage"
    payload = {
        "chat_id": chat_id,
        "text": text,
    }
    logger.debug(
        "Sending Telegram message for event id=%s to chat_id=%s text_len=%d",
        event_id,
        chat_id,
        len(text),
    )

    try:
        resp = http.post(url, json=payload, timeout=timeout)
        logger.debug(
            "Telegram API HTTP status=%s body=%s",
            resp.status_code,
            resp.text[:1000],
        )
        resp.raise_for_status()
        body = resp.json()
        if not body.get("ok"):
            logger.error(
                "Telegram API returned ok=false for event id=%s: %s",
                event_id,
                body,
            )
            return False
        logger.info("Sent Telegram notification for event id=%s", event_id)
        return True
    except Exception:
        logger.exception("Failed to send Telegram message for event id=%s", event_id)
        return False


def poll_once(
    http: requests.Session,
    state: dict[str, Any],
    state_path: Path,
    frigate_url: str,
    verify_tls: bool,
    overlap_seconds: float,
    allowed_labels: set[str],
    allowed_cameras: set[str],
    telegram_token: str,
    telegram_chat_id: str,
) -> None:
    now = time.time()
    checkpoint = float(state.get("checkpoint", now))
    after_ts = max(0.0, checkpoint - overlap_seconds)
    before_ts = now

    logger.debug(
        "Starting poll cycle: checkpoint=%.3f overlap=%.1f after=%.3f before=%.3f",
        checkpoint,
        overlap_seconds,
        after_ts,
        before_ts,
    )

    events = fetch_events(
        http=http,
        frigate_url=frigate_url,
        after_ts=after_ts,
        before_ts=before_ts,
        verify_tls=verify_tls,
    )

    sent_ids: list[str] = list(state.get("sent_ids", []))
    sent_ids_set: set[str] = set(sent_ids)
    max_seen_ts = checkpoint
    state_changed = False

    for event in events:
        event_id = str(event.get("id") or "")
        end_time = event.get("end_time")
        start_time = event.get("start_time")
        for ts_candidate in (end_time, start_time):
            if isinstance(ts_candidate, (int, float)) and ts_candidate > max_seen_ts:
                max_seen_ts = float(ts_candidate)

        eligible, reason = should_send_event(
            event=event,
            allowed_labels=allowed_labels,
            allowed_cameras=allowed_cameras,
            sent_ids_set=sent_ids_set,
        )
        logger.debug("Event id=%s eligible=%s reason=%s", event_id, eligible, reason)

        if not eligible:
            continue

        message = format_telegram_message(event)
        sent_ok = send_telegram_message(
            http=http,
            token=telegram_token,
            chat_id=telegram_chat_id,
            text=message,
            event_id=event_id,
        )
        if sent_ok:
            sent_ids.append(event_id)
            sent_ids_set.add(event_id)
            state_changed = True
        else:
            logger.warning(
                "Event id=%s was not marked as sent because Telegram delivery failed",
                event_id,
            )

    if max_seen_ts > checkpoint:
        logger.debug("Advancing checkpoint from %.3f to %.3f", checkpoint, max_seen_ts)
        state["checkpoint"] = max_seen_ts
        state_changed = True

    if state_changed:
        state["sent_ids"] = sent_ids[-500:]
        save_state(state_path, state)
    else:
        logger.debug("No state changes in this poll cycle; checkpoint remains %.3f", checkpoint)


def main() -> int:
    configure_logging()
    signal.signal(signal.SIGTERM, _handle_signal)
    signal.signal(signal.SIGINT, _handle_signal)

    frigate_url = env_str("FRIGATE_URL", "http://tailscale:8971")
    verify_tls = env_str("FRIGATE_VERIFY_TLS", "true").lower() in ("1", "true", "yes", "on")
    telegram_token = env_str("TELEGRAM_TOKEN", "")
    telegram_chat_id = env_str("TELEGRAM_CHAT_ID", "")
    poll_interval = env_float("POLL_INTERVAL", 10.0)
    overlap_seconds = env_float("OVERLAP_SECONDS", 30.0)
    initial_lookback_seconds = env_float("INITIAL_LOOKBACK_SECONDS", 300.0)
    allowed_labels = env_csv_set("ALLOWED_LABELS", "person,car")
    allowed_cameras = env_csv_set("ALLOWED_CAMERAS", "")
    state_path = Path(env_str("STATE_FILE", "/data/poller_state.json"))

    logger.info(
        "Starting frigate-telegram-poller: frigate_url=%s poll_interval=%.1fs overlap=%.1fs allowed_labels=%s allowed_cameras=%s state_file=%s",
        frigate_url,
        poll_interval,
        overlap_seconds,
        sorted(allowed_labels),
        sorted(allowed_cameras),
        state_path,
    )
    logger.debug(
        "Config flags: verify_tls=%s telegram_token_set=%s telegram_chat_id_set=%s",
        verify_tls,
        bool(telegram_token),
        bool(telegram_chat_id),
    )

    http = build_http_session()
    state = load_state(state_path, initial_lookback_seconds, time.time())

    while not _STOP_REQUESTED:
        try:
            poll_once(
                http=http,
                state=state,
                state_path=state_path,
                frigate_url=frigate_url,
                verify_tls=verify_tls,
                overlap_seconds=overlap_seconds,
                allowed_labels=allowed_labels,
                allowed_cameras=allowed_cameras,
                telegram_token=telegram_token,
                telegram_chat_id=telegram_chat_id,
            )
        except Exception:
            logger.exception("Polling cycle failed; state checkpoint is unchanged if fetch failed")

        sleep_remaining = max(0.5, poll_interval)
        while sleep_remaining > 0 and not _STOP_REQUESTED:
            chunk = min(1.0, sleep_remaining)
            time.sleep(chunk)
            sleep_remaining -= chunk

    logger.info("frigate-telegram-poller stopped cleanly.")
    return 0


if __name__ == "__main__":
    sys.exit(main())