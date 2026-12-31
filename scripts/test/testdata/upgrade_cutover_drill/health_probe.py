#!/usr/bin/env python3
"""End-to-end health plugin probe for upgrade_cutover_drill.py.

The script uses only the local drill Hub and its disposable PostgreSQL-backed
Manager. It never reads a real Persona home or prints the drill token.
"""

import json
import os
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

BASE = os.environ["PERSONA_DRILL_URL"].rstrip("/")
TOKEN = os.environ["PERSONA_DRILL_TOKEN"]
STATE_DIR = Path(os.environ["PERSONA_DRILL_STATE_DIR"])
MARKET_DIR = Path(os.environ.get("PERSONA_DRILL_MARKET_DIR", ""))
STATE_FILE = STATE_DIR / "health-baseline.json"
SHORTCUT_KEY = "shortcuts/water_drink"
EXPECTED_OLD_VERSION = os.environ.get("PERSONA_DRILL_OLD_VERSION", "")
EXPECTED_NEW_VERSION = os.environ.get("PERSONA_DRILL_NEW_VERSION", "")

OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))
HEADERS = {
    "Authorization": "Bearer " + TOKEN,
    "Content-Type": "application/json",
    "Accept": "application/json",
    "Accept-Language": "en",
    "X-Persona-Client-Protocol": "2",
    "X-Persona-Min-Hub-Protocol": "1",
    "X-Persona-Client": "web/1",
    "X-Persona-Manager": "assistant",
}

SEED_ID = "11111111-1111-4111-8111-111111111111"
UPGRADE_ID = "22222222-2222-4222-8222-222222222222"
RESTART_ID = "33333333-3333-4333-8333-333333333333"
UPDATE_ID = "44444444-4444-4444-8444-444444444444"
REINSTALL_ID = "55555555-5555-4555-8555-555555555555"
ROLLBACK_ID = "66666666-6666-4666-8666-666666666666"
FINAL_ID = "77777777-7777-4777-8777-777777777777"
ALL_IDS = [SEED_ID, UPGRADE_ID, RESTART_ID, UPDATE_ID, REINSTALL_ID, ROLLBACK_ID, FINAL_ID]


def log(message):
    print(f"[health-probe] {message}", flush=True)


def request(method, path, body=None, timeout=180, allow_error=False):
    data = None if body is None else json.dumps(body).encode("utf-8")
    req = urllib.request.Request(BASE + path, data=data, headers=HEADERS, method=method)
    try:
        with OPENER.open(req, timeout=timeout) as response:
            raw = response.read()
            return json.loads(raw) if raw else {}
    except urllib.error.HTTPError as error:
        raw = error.read().decode("utf-8", "replace")
        if allow_error:
            try:
                payload = json.loads(raw)
            except json.JSONDecodeError:
                payload = {"raw": raw}
            payload["_status"] = error.code
            return payload
        raise RuntimeError(f"{method} {path} failed: {error.code} {raw[:1000]}") from error


def manager_sql(sql):
    dsn = os.environ["PERSONA_DRILL_MANAGER_DSN"]
    result = subprocess.run(["psql", dsn, "-XAtw", "--set=ON_ERROR_STOP=1", "-c", sql],
                            text=True, capture_output=True, timeout=120)
    if result.returncode:
        raise RuntimeError("Manager SQL failed: " + result.stderr[:1000])
    return result.stdout.strip()


def wait_until(label, probe, timeout=300, interval=1.0):
    deadline = time.monotonic() + timeout
    last = None
    while time.monotonic() < deadline:
        try:
            last = probe()
            if last:
                return last
        except Exception as error:  # The service restarts and may briefly refuse connections.
            last = error
        time.sleep(interval)
    raise RuntimeError(f"timed out waiting for {label}: {last!r}")


def official_market_id():
    markets = request("GET", "/api/v1/extensions/-/markets", timeout=60).get("markets", [])
    for market in markets:
        spec = str(market.get("spec", ""))
        if "nwverse/persona-extensions" in spec or "raw.githubusercontent.com/nwverse/persona-extensions" in spec:
            return str(market["id"])
    view = request("POST", "/api/v1/extensions/-/markets",
                   {"spec": "github:nwverse/persona-extensions"}, timeout=120)
    return str(view["id"])


def refresh_market(market_id):
    request("POST", f"/api/v1/extensions/-/markets/{market_id}/refresh", timeout=180)


def install_health(market_id, *, upgrade=False):
    preview = request("POST", "/api/v1/extensions/-/catalog/preview",
                      {"market": market_id, "extension": "health"}, timeout=300)
    body = {"preview_id": preview["preview_id"],
            "permissions_digest": preview["permissions_digest"]}
    if upgrade:
        request("POST", "/api/v1/extensions/health/-/upgrade", body, timeout=300)
    else:
        request("POST", "/api/v1/extensions/-/install", body, timeout=300)


def extension_detail():
    return request("GET", "/api/v1/extensions/health/-/", timeout=60, allow_error=True)


def wait_health_running(version=None, timeout=300):
    def ready():
        detail = extension_detail()
        if detail.get("_status") == 404:
            return None
        status = str(detail.get("status", "")).lower()
        running = status in ("running", "ready", "active")
        if not running:
            return None
        if version and str(detail.get("version", "")) != version:
            return None
        return detail
    return wait_until("health extension running" + (f" {version}" if version else ""), ready, timeout)


def disabled_contributions(detail):
    found = []

    def visit(value):
        if isinstance(value, dict):
            for key, item in value.items():
                if key == "disabled_contributions" and isinstance(item, list):
                    found.extend(str(x) for x in item)
                visit(item)
        elif isinstance(value, list):
            for item in value:
                visit(item)

    visit(detail)
    return set(found)


def claim_health():
    base = "/api/v1/extensions/health/-/health-claim"

    def state():
        view = request("GET", base, timeout=120, allow_error=True)
        return view.get("state") if view.get("_status") != 404 else None

    if str(state() or "").lower() == "claimed":
        log("health module already claimed")
        return
    preflight = request("GET", base + "/preflight", timeout=300)
    if not preflight.get("claim_available"):
        raise RuntimeError("health claim is not available: " + json.dumps(preflight, ensure_ascii=False)[:4000])
    digest = (preflight.get("preflight") or {}).get("digest")
    if not digest:
        raise RuntimeError("health preflight did not return a digest")
    token = "drill-owner-confirmation-" + "0123456789abcdef" * 2
    request("POST", base, {
        "preflight_digest": digest,
        "confirmation_token": token[:64],
        "owner_assurance": "The owner confirms the health module handoff in this disposable drill.",
        "available_bytes": 0,
    }, timeout=600)
    wait_until("health module claimed", lambda: str(state() or "").lower() == "claimed", timeout=300)
    wait_until("health compat routes", lambda: _health_route_ready(), timeout=300)
    log("health module claimed by the signed plugin")


def _health_route_ready():
    response = request("GET", "/api/v1/assistant/health/intake?days=7", timeout=60, allow_error=True)
    return response.get("_status") not in (404, 503)


def reconnect_health():
    base = "/api/v1/extensions/health/-/health-claim"
    view = request("GET", base, timeout=120, allow_error=True)
    offer = view.get("reconnect") or {}
    if offer.get("source") and offer.get("request_id"):
        request("POST", base + "/reconnect",
                {"source": offer["source"], "request_id": offer["request_id"]}, timeout=300)
        wait_health_running(timeout=300)
        log(f"reconnected claimed space {offer['source']}")
    else:
        items = offer.get("items") or []
        for item in items:
            if not isinstance(item, dict):
                continue
            source = item.get("source")
            request_id = item.get("request_id") or item.get("choice")
            if source and request_id:
                request("POST", base + "/reconnect",
                        {"source": source, "request_id": request_id}, timeout=300)
                wait_health_running(timeout=300)
        log(f"reconnect offer items={len(items)}")


def health_entries():
    payload = request("GET", "/api/v1/assistant/health/intake?days=365", timeout=120)
    entries = {}
    water = payload.get("water") or {}
    for row in water.get("entries") or []:
        entries[row["id"]] = normalize_entry(row)
    return entries


def normalize_entry(row):
    return {
        "id": row.get("id"),
        "kind": row.get("kind"),
        "amount": row.get("amount"),
        "at": row.get("at"),
        "note": row.get("note"),
    }


def write_water(entry_id, amount, note):
    at = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    payload = {"id": entry_id, "kind": "water", "amount": amount, "at": at, "note": note}
    request("POST", "/api/v1/assistant/health/intake", payload, timeout=120)
    wait_until(f"health entry {entry_id}", lambda: entry_id in health_entries(), timeout=120)
    return health_entries()[entry_id]


def load_baseline():
    if STATE_FILE.exists():
        return json.loads(STATE_FILE.read_text())
    return {"entries": {}, "disabled": []}


def save_baseline(entries, detail, disabled=None):
    if disabled is None:
        disabled = disabled_contributions(detail)
        if not disabled:
            disabled = load_baseline().get("disabled", [])
    baseline = {
        "entries": entries,
        "disabled": sorted(disabled),
        "version": detail.get("version"),
    }
    STATE_FILE.write_text(json.dumps(baseline, indent=2, sort_keys=True), encoding="utf-8")
    return baseline


def snapshot_market(name):
    source = MARKET_DIR / "snapshots" / f"{name}.json"
    target = MARKET_DIR / "persona-extensions.json"
    temporary = target.with_suffix(".json.tmp")
    shutil.copyfile(source, temporary)
    temporary.replace(target)


def wait_version(version, timeout=300):
    return wait_health_running(version=version, timeout=timeout)


def assert_entries(expected_ids):
    def ready():
        try:
            entries = health_entries()
        except Exception:
            return None
        if all(entry_id in entries for entry_id in expected_ids):
            return entries
        return None
    entries = wait_until("health entries " + ",".join(expected_ids), ready, timeout=300)
    return entries


def current_disabled_shortcuts():
    value = manager_sql("SELECT disabled_contributions::text FROM plugins WHERE id='health'")
    try:
        parsed = json.loads(value)
        return parsed if isinstance(parsed, list) else []
    except json.JSONDecodeError:
        return []


def assert_disabled_shortcut():
    def stored():
        return SHORTCUT_KEY in current_disabled_shortcuts()
    wait_until("disabled shortcut preference", stored, timeout=120)
    return current_disabled_shortcuts()


def phase_seed(market_id):
    install_health(market_id)
    detail = wait_health_running()
    log(f"installed health {detail.get('version')} on {EXPECTED_OLD_VERSION}")
    claim_health()
    write_water(SEED_ID, 250, "old-version seed")
    entries = assert_entries([SEED_ID])
    save_baseline(entries, {"version": detail.get("version")})

    request("PUT", f"/api/v1/extensions/health/-/contributions/shortcuts/water_drink",
            {"enabled": False}, timeout=120)
    disabled = assert_disabled_shortcut()
    save_baseline(entries, {"version": detail.get("version")}, disabled=disabled)
    log("seeded health entry and disabled one shortcut; v0.30 may stop serving the old compat route until upgraded")


def phase_after_upgrade(market_id):
    claim_health()
    detail = wait_health_running()
    log(f"health running after Hub/Manager upgrade: {detail.get('version')}")
    entries = assert_entries([SEED_ID])
    write_water(UPGRADE_ID, 300, "after upgrade")
    entries = assert_entries([SEED_ID, UPGRADE_ID])
    disabled = assert_disabled_shortcut()
    save_baseline(entries, detail, disabled=disabled)


def phase_after_restart(market_id):
    detail = wait_health_running()
    entries = assert_entries([SEED_ID, UPGRADE_ID])
    write_water(RESTART_ID, 175, "after full restart")
    assert_disabled_shortcut()

    snapshot_market("new")
    refresh_market(market_id)
    wait_until("new catalog refresh", lambda: _catalog_has_version(market_id, "0.1.24"), timeout=300)
    install_health(market_id, upgrade=True)
    detail = wait_version("0.1.24")
    log(f"market in-place update completed: {detail.get('version')}")
    assert_disabled_shortcut()
    entries = assert_entries([SEED_ID, UPGRADE_ID, RESTART_ID])
    write_water(UPDATE_ID, 350, "after plugin update")

    request("PUT", "/api/v1/extensions/health/-/enabled", {"enabled": False}, timeout=120)
    wait_until("health disabled", lambda: extension_detail().get("status", "").lower() not in ("running", "ready", "active"),
               timeout=180)
    request("PUT", "/api/v1/extensions/health/-/enabled", {"enabled": True}, timeout=120)
    detail = wait_health_running()
    assert_disabled_shortcut()
    entries = assert_entries([SEED_ID, UPGRADE_ID, RESTART_ID, UPDATE_ID])
    write_water(REINSTALL_ID, 125, "after enable")

    request("DELETE", "/api/v1/extensions/health/-/?keep_data=true", timeout=300)
    wait_until("health uninstalled", lambda: extension_detail().get("_status") == 404, timeout=300)
    install_health(market_id)
    detail = wait_version("0.1.24")
    reconnect_health()
    entries = assert_entries([SEED_ID, UPGRADE_ID, RESTART_ID, UPDATE_ID, REINSTALL_ID])
    if SHORTCUT_KEY not in current_disabled_shortcuts():
        request("PUT", f"/api/v1/extensions/health/-/contributions/shortcuts/water_drink",
                {"enabled": False}, timeout=120)
        wait_health_running()
        assert_disabled_shortcut()
        log("reinstall reset the contribution switch; reapplied it before rollback comparison")
    write_water(FINAL_ID, 225, "after uninstall and reinstall")
    entries = assert_entries([SEED_ID, UPGRADE_ID, RESTART_ID, UPDATE_ID, REINSTALL_ID, FINAL_ID])
    save_baseline(entries, detail, disabled=assert_disabled_shortcut())
    log("completed update, off/on and uninstall/reinstall with data retained")


def _catalog_has_version(market_id, version):
    catalog = request("GET", f"/api/v1/extensions/-/catalog?market={market_id}&q=health", timeout=120)
    items = catalog.get("extensions") or catalog.get("plugins") or []
    for item in items:
        if item.get("id") == "health" and str(item.get("version", "")).startswith(version):
            return True
    return False


def phase_after_rollback(market_id):
    # The predecessor Hub is serving again. A package published for the newer
    # build may be held by the old Manager; the Hub itself must still answer.
    health = request("GET", "/api/v1/health", timeout=60)
    if str(health.get("version", "")) not in (EXPECTED_OLD_VERSION, EXPECTED_OLD_VERSION.removeprefix("v")):
        raise RuntimeError(f"old Hub did not serve: {health.get('version')}")
    detail = extension_detail()
    log(f"rollback Hub={health.get('version')} health_status={detail.get('status', detail.get('_status'))}")


def phase_after_reupgrade(market_id):
    detail = wait_version("0.1.24", timeout=600)
    entries = assert_entries([entry_id for entry_id in ALL_IDS if entry_id != ROLLBACK_ID])
    # The rollback probe may have written only if the old plugin accepted the new package.
    try:
        rollback_entries = health_entries()
        entries.update(rollback_entries)
    except Exception as error:
        log(f"rollback-era entries unavailable after reupgrade: {error}")
    baseline = load_baseline()
    expected_keys = set(baseline.get("entries", {}))
    actual_keys = set(entries)
    if actual_keys != expected_keys:
        raise RuntimeError(
            f"entry key mismatch before rollback write: missing={sorted(expected_keys - actual_keys)} "
            f"extra={sorted(actual_keys - expected_keys)}")
    for entry_id, expected in baseline.get("entries", {}).items():
        actual = entries.get(entry_id)
        if actual != expected:
            raise RuntimeError(f"entry {entry_id} changed or missing: expected {expected}, got {actual}")
    disabled = assert_disabled_shortcut()
    write_water(ROLLBACK_ID, 275, "after rollback reupgrade")
    final_entries = assert_entries(ALL_IDS)
    if set(final_entries) != set(ALL_IDS):
        raise RuntimeError("final entry key set mismatch")
    save_baseline(final_entries, {"version": detail.get("version"), "disabled_contributions": disabled})
    log(f"verified {len(final_entries)} unique health entries and retained shortcut switch")


def main():
    if len(sys.argv) != 2:
        raise SystemExit("usage: health_probe.py PHASE")
    phase = sys.argv[1]
    STATE_DIR.mkdir(parents=True, exist_ok=True)
    market_id = official_market_id() if MARKET_DIR else ""
    if phase == "seed":
        phase_seed(market_id)
    elif phase == "after-upgrade":
        phase_after_upgrade(market_id)
    elif phase == "after-restart":
        phase_after_restart(market_id)
    elif phase == "after-rollback":
        phase_after_rollback(market_id)
    elif phase == "after-rollback-reupgrade":
        phase_after_reupgrade(market_id)
    else:
        raise SystemExit(f"unknown phase {phase}")


if __name__ == "__main__":
    main()
