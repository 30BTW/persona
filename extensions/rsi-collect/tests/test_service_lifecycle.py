from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import re
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from rsi_collect.service import Service, next_run, stage, validate
from rsi_collect.wire import RpcError

MANIFEST = json.loads((ROOT / "persona-extension.json").read_text(encoding="utf-8"))
DEFAULTS = {key: spec["default"] for key, spec in MANIFEST["configuration"]["properties"].items()}
VALID_SYNC_STAGES = frozenset({
    "inbox_accounts", "inbox_account", "inbox_folders", "inbox_summaries", "inbox_body",
    "archive_accounts", "archive_account", "archive_folders", "archive_summaries",
    "archive_gap", "archive_body", "full", "incremental", "subscription",
})


class ServiceLifecycleTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="rsi service ")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.store = self.root / "store"
        folder = self.store / "drops" / "chat_demo_1"
        folder.mkdir(parents=True)
        (folder / "meta.json").write_text(json.dumps({
            "chat_id": "chat_demo_1", "chat_type": "group",
            "updated_at": datetime.now(timezone.utc).isoformat()}), encoding="utf-8")
        (folder / "messages.jsonl").write_text(json.dumps({"text": "sample"}) + "\n", encoding="utf-8")
        self.config = {**DEFAULTS, "chat_ids": ["chat_demo_1"], "case_store_dir": str(self.store),
                       "schedule": "manual"}

    def test_failed_status_reports_known_sync_stage(self):
        blocked = self.root / "blocked"
        blocked.write_text("occupied", encoding="utf-8")
        config = {**self.config, "target": "dir://" + str(blocked)}
        service = Service(config, self.fail)
        with self.assertRaises(RpcError) as caught:
            service.run(publish=True)
        self.assertEqual(caught.exception.code, "collection_failed")
        status = service.status({})
        self.assertEqual(status["state"], "ok")
        self.assertNotIn("last_sync", status)
        self.assertEqual(len(status["sync_health"]), 1)
        health = status["sync_health"][0]
        self.assertIn(health["stage"], VALID_SYNC_STAGES)
        self.assertEqual(health["state"], "degraded")
        self.assertEqual(health["code"], "failed")

        blocked.unlink()
        self.assertEqual(service.run(publish=True), {"bundles": 1})
        status = service.status({})
        self.assertNotIn("sync_health", status)
        self.assertIn("last_sync", status)
        self.assertTrue(blocked.is_dir())

    def test_concurrent_collection_reports_busy(self):
        config = {**self.config, "target": "dir://" + str(self.root / "archive")}
        service = Service(config, self.fail)
        self.assertTrue(service.lock.acquire(blocking=False))
        try:
            for publish in (False, True):
                with self.assertRaises(RpcError) as caught:
                    service.run(publish=publish)
                self.assertEqual(caught.exception.code, "busy")
        finally:
            service.lock.release()
        self.assertEqual(service.run(publish=False), {"bundles": 1})

    def test_scheduler_worker_stops_on_close(self):
        config = {**self.config, "target": "dir://" + str(self.root / "archive"), "schedule": "hourly"}
        with mock.patch("rsi_collect.service.next_run",
                        side_effect=lambda schedule, now: now + timedelta(days=1)):
            service = Service(config, self.fail)
            service.start()
            self.assertIsNotNone(service.worker)
            service.close()
            service.worker.join(5)
        self.assertFalse(service.worker.is_alive())
        self.assertTrue(service.stop.is_set())

    def test_scheduler_skips_run_when_stopped_after_wait(self):
        config = {**self.config, "target": "dir://" + str(self.root / "archive"), "schedule": "hourly"}
        service = Service(config, self.fail)
        runs = []

        class StopAfterWait:
            def __init__(self):
                self.wait_calls = 0
                self.flag = False

            def wait(self, timeout):
                self.wait_calls += 1
                if self.wait_calls == 1:
                    self.flag = True
                    return False
                return True

            def is_set(self):
                return self.flag

        service.stop = StopAfterWait()
        service.run = lambda publish: runs.append(publish) or {"bundles": 0}
        service.schedule()
        self.assertEqual(runs, [])

    def test_stage_accepts_valid_domains_that_look_like_tokens(self):
        raw = {"source": "cases", "chat_id": "chat_demo_1", "event_id": "event_1",
               "messages": [{"text": "hi"}], "actions": []}
        for domain in ("Asia-Pacific", "sk-123456", "eyJhbGciOi.eyJzdWIi.sig"):
            key, files = stage(raw, domain)
            self.assertRegex(key, r"^[0-9a-f]{64}$")
            meta = json.loads(files["meta.json"])
            self.assertEqual(meta["domain"], domain)
            self.assertEqual(meta["redaction"], "rsi-redact/v2")

    def test_manifest_declares_same_domain_and_chat_constraints(self):
        props = MANIFEST["configuration"]["properties"]
        domain = re.compile(props["domain"]["pattern"])
        self.assertIsNotNone(domain.fullmatch("default"))
        self.assertIsNone(domain.fullmatch("my domain"))
        chat = re.compile(props["chat_ids"]["items"]["pattern"])
        self.assertIsNotNone(chat.fullmatch("chat_demo_1"))
        self.assertIsNone(chat.fullmatch(""))
        self.assertIsNone(chat.fullmatch(" chat_demo_1"))

    def test_next_run_utc_boundaries(self):
        midnight = datetime(2026, 1, 5, 0, 0, tzinfo=timezone.utc)
        self.assertEqual(next_run("weekly", midnight), datetime(2026, 1, 12, tzinfo=timezone.utc))
        self.assertEqual(next_run("daily", midnight), datetime(2026, 1, 6, tzinfo=timezone.utc))
        self.assertEqual(next_run("hourly", midnight), datetime(2026, 1, 5, 1, tzinfo=timezone.utc))
        sunday = datetime(2026, 1, 4, 23, 59, tzinfo=timezone.utc)
        self.assertEqual(next_run("weekly", sunday), datetime(2026, 1, 5, tzinfo=timezone.utc))

    def test_validate_rejects_invalid_settings(self):
        validate(DEFAULTS)
        for update in (
            {"domain": ""}, {"domain": "-bad"}, {"domain": "a" * 65},
            {"target": "bad\u0000value"}, {"schedule": "monthly"},
            {"lookback_days": 0}, {"lookback_days": 366}, {"lookback_days": True},
            {"lookback_days": "14"}, {"enable_larkx": 1}, {"enable_larkx": "true"},
            {"chat_ids": "chat_demo_1"}, {"chat_ids": [1]}, {"chat_ids": [""]},
            {"chat_ids": [" chat_demo_1"]}, {"case_store_dir": 1}, {"larkx_db_path": None},
        ):
            with self.assertRaises(ValueError, msg=repr(update)):
                validate({**DEFAULTS, **update})


if __name__ == "__main__":
    unittest.main()
