from datetime import datetime, timedelta, timezone
import hashlib
import json
from pathlib import Path
import random
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from rsi_collect import main as extension_main
from rsi_collect.redact import run_canary_self_test, scrub, verify
from rsi_collect.wire import RpcError

MANIFEST = json.loads((ROOT / "persona-extension.json").read_text(encoding="utf-8"))
DEFAULTS = {key: spec["default"] for key, spec in MANIFEST["configuration"]["properties"].items()}
VALID_SYNC_STAGES = frozenset({
    "inbox_accounts", "inbox_account", "inbox_folders", "inbox_summaries", "inbox_body",
    "archive_accounts", "archive_account", "archive_folders", "archive_summaries",
    "archive_gap", "archive_body", "full", "incremental", "subscription",
})


def call(extension, method, params):
    try:
        return ("ok", extension.handle(method, params))
    except RpcError as exc:
        return ("err", exc.code)


class RedactionPropertiesTest(unittest.TestCase):
    def test_redaction_bounded_properties(self):
        counters = {name: 0 for name in (
            "cases", "secrets", "changed", "verified", "benign",
            "urls", "paths", "json_strings", "nested",
        )}
        for seed in range(16):
            rng = random.Random(seed)
            for step in range(40):
                secret = "synthetic-secret-%d-%d" % (seed, step)
                benign = "benign-keep-%d-%d" % (seed, step)
                kind = (seed + step) % 8
                if kind == 0:
                    payload = "api_key=" + secret + "\n" + benign
                elif kind == 1:
                    payload = "Authorization: Bearer " + secret + "\n" + benign
                elif kind == 2:
                    payload = "redis://:" + secret + "@example.com/0 " + benign
                    counters["urls"] += 1
                elif kind == 3:
                    payload = 'password="' + secret + "\n" + benign
                elif kind == 4:
                    if step % 3 == 0:
                        payload = '\u200b{"token":"' + secret + '","note":"' + benign + '"}'
                    elif step % 3 == 1:
                        payload = '{"token":"' + secret + '","note":"' + benign + '"}\ufeff'
                    else:
                        payload = '["x",{"api_key":"' + secret + '"},"' + benign + '"]\u200b'
                    counters["json_strings"] += 1
                elif kind == 5:
                    payload = "secret_key = " + secret + "\n" + benign
                elif kind == 6:
                    payload = "/Users/" + secret + "/project/file.txt " + benign
                    counters["paths"] += 1
                else:
                    payload = ("-----BEGIN PGP PRIVATE KEY BLOCK-----\n" + secret
                               + "\n-----END PGP PRIVATE KEY BLOCK-----\n" + benign)
                if rng.random() < 0.5:
                    value = {"outer": [{"text": payload, "count": step}]}
                    counters["nested"] += 1
                else:
                    value = payload
                clean = scrub(value)
                self.assertTrue(verify(clean), payload)
                serialized = json.dumps(clean, ensure_ascii=False, allow_nan=False)
                self.assertNotIn(secret, serialized)
                self.assertIn(benign, serialized)
                self.assertEqual(scrub(clean), clean)
                self.assertNotEqual(clean, value)
                counters["cases"] += 1
                counters["secrets"] += 1
                counters["changed"] += 1
                counters["verified"] += 1
                counters["benign"] += 1
        self.assertTrue(run_canary_self_test())
        self.assertEqual(counters["cases"], 16 * 40)
        self.assertGreaterEqual(counters["secrets"], 16 * 40)
        self.assertGreaterEqual(counters["verified"], 16 * 40)
        self.assertGreaterEqual(counters["changed"], 16 * 40)
        self.assertGreaterEqual(counters["benign"], 16 * 40)
        self.assertGreaterEqual(counters["urls"], 16 * 4)
        self.assertGreaterEqual(counters["paths"], 16 * 4)
        self.assertGreaterEqual(counters["json_strings"], 16 * 4)
        self.assertGreaterEqual(counters["nested"], 16 * 10)


class WireServiceStateMachineTest(unittest.TestCase):
    def check_archive(self, destination, seed):
        entries = sorted(path.name for path in destination.iterdir())
        self.assertEqual(len(entries), 1)
        key = entries[0]
        self.assertRegex(key, r"^[0-9a-f]{64}$")
        folder = destination / key
        meta = json.loads((folder / "meta.json").read_text(encoding="utf-8"))
        self.assertEqual(meta["redaction"], "rsi-redact/v2")
        expected = hashlib.sha256(b"chat_demo_1").hexdigest()
        self.assertEqual(meta["chat_id"], expected)
        self.assertEqual(meta["event_id"], expected)
        self.assertNotIn("chat_demo_1", (folder / "meta.json").read_text(encoding="utf-8"))
        messages = [json.loads(line) for line in
                    (folder / "messages.jsonl").read_text(encoding="utf-8").splitlines()]
        self.assertEqual(len(messages), 1)
        self.assertNotIn("synthetic-state-%d" % seed, messages[0]["text"])
        self.assertIn("[REDACTED]", messages[0]["text"])
        self.assertEqual((folder / "actions.jsonl").read_text(encoding="utf-8"), "")

    def test_wire_service_state_machine_properties(self):
        patcher = mock.patch("rsi_collect.service.next_run",
                             side_effect=lambda schedule, now: now + timedelta(days=1))
        patcher.start()
        self.addCleanup(patcher.stop)
        counters = {name: 0 for name in (
            "manifest", "not_initialized", "wrong_protocol", "invalid_config", "invalid_settings",
            "initialize", "worker_started", "worker_closed", "steps", "ping", "status_ok",
            "status_degraded", "status_not_configured", "tools_list", "actions_list",
            "describe", "unknown_tool", "preview", "archive_ok", "archive_failed",
            "archive_not_configured", "busy", "unknown_method", "unknown_contribution",
            "reinitialize", "unblocked",
        )}
        for seed in range(16):
            with tempfile.TemporaryDirectory(prefix="rsi state %d " % seed) as tmp:
                root = Path(tmp).resolve()
                store = root / "store"
                folder = store / "drops" / "chat_demo_1"
                folder.mkdir(parents=True)
                (folder / "meta.json").write_text(json.dumps({
                    "chat_id": "chat_demo_1", "chat_type": "group",
                    "updated_at": datetime.now(timezone.utc).isoformat()}), encoding="utf-8")
                (folder / "messages.jsonl").write_text(
                    json.dumps({"text": "token=synthetic-state-%d" % seed}) + "\n", encoding="utf-8")
                mode = seed % 4
                out = root / "archive"
                blocker = None
                blocked = False
                if mode == 0:
                    config = {**DEFAULTS, "chat_ids": ["chat_demo_1"], "target": "dir://" + str(out),
                              "case_store_dir": str(store), "schedule": "hourly"}
                    ready, bundles, destination = True, 1, out
                elif mode == 1:
                    blocker = root / "blocked-destination"
                    blocker.write_text("occupied", encoding="utf-8")
                    config = {**DEFAULTS, "chat_ids": ["chat_demo_1"], "target": "dir://" + str(blocker),
                              "case_store_dir": str(store), "schedule": "hourly"}
                    ready, bundles, destination, blocked = True, 1, blocker, True
                elif mode == 2:
                    config = {**DEFAULTS, "chat_ids": ["chat_demo_1"], "target": "",
                              "case_store_dir": str(store), "schedule": "manual"}
                    ready, bundles, destination = False, 1, out
                else:
                    config = {**DEFAULTS, "chat_ids": [], "target": "dir://" + str(out),
                              "case_store_dir": str(store), "schedule": "manual"}
                    ready, bundles, destination = False, 0, out
                extension = extension_main.Extension(MANIFEST)
                service = None
                failed = False
                last_sync = False
                published = False
                rng = random.Random(seed * 7919 + 17)
                try:
                    self.assertEqual(call(extension, "manifest", {})[0], "ok")
                    counters["manifest"] += 1
                    self.assertEqual(call(extension, "ping", {}), ("err", "not_initialized"))
                    counters["not_initialized"] += 1
                    for protocol in (2, True):
                        self.assertEqual(
                            call(extension, "initialize", {"protocol": protocol, "config": config}),
                            ("err", "wrong_protocol"))
                        counters["wrong_protocol"] += 1
                    self.assertEqual(
                        call(extension, "initialize", {"protocol": 1, "config": []}),
                        ("err", "invalid_params"))
                    counters["invalid_config"] += 1
                    self.assertEqual(
                        call(extension, "initialize",
                             {"protocol": 1, "config": {**config, "target": "file:///tmp"}}),
                        ("err", "invalid_params"))
                    counters["invalid_settings"] += 1
                    self.assertIsNone(extension.service)

                    result = call(extension, "initialize", {"protocol": 1, "config": config})
                    self.assertEqual(result[0], "ok")
                    service = extension.service
                    self.assertIsNotNone(service)
                    self.assertEqual(service.ready, ready)
                    if ready and config["schedule"] != "manual":
                        self.assertIsNotNone(service.worker)
                        counters["worker_started"] += 1
                    else:
                        self.assertIsNone(service.worker)
                    counters["initialize"] += 1

                    forced = ["archive", "status", "preview", "busy", "ping", "tools.list",
                              "actions.list", "actions.describe", "unknown_method",
                              "unknown_contribution", "invalid_config_reinit",
                              "unblock_archive" if mode == 1 else "archive", "archive"]
                    tail_pool = ["ping", "status", "tools.list", "actions.list", "actions.describe",
                                 "preview", "archive", "unknown_method", "unknown_contribution",
                                 "busy", "invalid_config_reinit"]
                    steps = forced + [rng.choice(tail_pool) for _ in range(7)]
                    for op in steps:
                        counters["steps"] += 1
                        if op == "ping":
                            self.assertEqual(call(extension, "ping", {}), ("ok", {}))
                            counters["ping"] += 1
                        elif op == "status":
                            status = call(extension, "connector.status", {})[1]
                            self.assertEqual(destination.is_dir(), published)
                            if not ready:
                                self.assertEqual(status["state"], "not_configured")
                                self.assertTrue(status.get("error"))
                                counters["status_not_configured"] += 1
                            else:
                                self.assertEqual(status["state"], "ok")
                                self.assertEqual("last_sync" in status, last_sync)
                                if failed:
                                    self.assertIn("sync_health", status)
                                    self.assertEqual(len(status["sync_health"]), 1)
                                    health = status["sync_health"][0]
                                    self.assertIn(health["stage"], VALID_SYNC_STAGES)
                                    self.assertEqual(health["state"], "degraded")
                                    self.assertEqual(health["code"], "failed")
                                    counters["status_degraded"] += 1
                                else:
                                    self.assertNotIn("sync_health", status)
                                counters["status_ok"] += 1
                        elif op == "tools.list":
                            result = call(extension, "connector.tools.list", {})[1]
                            self.assertEqual([tool["name"] for tool in result["tools"]],
                                             ["rsicollect_preview"])
                            counters["tools_list"] += 1
                        elif op == "actions.list":
                            result = call(extension, "connector.actions.list", {})[1]
                            self.assertEqual([tool["name"] for tool in result["tools"]],
                                             ["rsicollect_archive"])
                            counters["actions_list"] += 1
                        elif op == "actions.describe":
                            result = call(extension, "connector.actions.describe", {"name": "rsicollect_archive"})
                            self.assertEqual(result[0], "ok")
                            self.assertEqual(result[1]["action"]["name"], "rsicollect_archive")
                            self.assertTrue(result[1]["summary"])
                            self.assertEqual(call(extension, "connector.actions.describe", {"name": "other"}),
                                             ("err", "unknown_tool"))
                            counters["describe"] += 1
                            counters["unknown_tool"] += 1
                        elif op == "preview":
                            result = call(extension, "connector.tools.call", {"name": "rsicollect_preview"})
                            self.assertEqual(result[0], "ok")
                            self.assertEqual(json.loads(result[1]["text"]), {"bundles": bundles})
                            self.assertEqual(destination.is_dir(), published)
                            counters["preview"] += 1
                        elif op == "archive":
                            result = call(extension, "connector.actions.do", {"name": "rsicollect_archive"})
                            if not ready:
                                self.assertEqual(result, ("err", "not_configured"))
                                counters["archive_not_configured"] += 1
                            elif blocked:
                                self.assertEqual(result, ("err", "collection_failed"))
                                failed = True
                                counters["archive_failed"] += 1
                            else:
                                self.assertEqual(result[0], "ok")
                                self.assertEqual(json.loads(result[1]["text"]), {"bundles": bundles})
                                failed = False
                                last_sync = True
                                published = True
                                self.assertTrue(destination.is_dir())
                                self.check_archive(destination, seed)
                                counters["archive_ok"] += 1
                        elif op == "unblock_archive":
                            if blocked:
                                blocker.unlink()
                                blocked = False
                                counters["unblocked"] += 1
                        elif op == "unknown_method":
                            self.assertEqual(call(extension, "connector.nonexistent", {}),
                                             ("err", "unknown_method"))
                            counters["unknown_method"] += 1
                        elif op == "unknown_contribution":
                            self.assertEqual(call(extension, "connector.status",
                                                  {"contribution": "other"}),
                                             ("err", "no_contribution"))
                            counters["unknown_contribution"] += 1
                        elif op == "busy":
                            self.assertTrue(service.lock.acquire(blocking=False))
                            try:
                                self.assertEqual(call(extension, "connector.tools.call",
                                                      {"name": "rsicollect_preview"}),
                                                 ("err", "busy"))
                            finally:
                                service.lock.release()
                            counters["busy"] += 1
                        elif op == "invalid_config_reinit":
                            result = call(extension, "initialize",
                                          {"protocol": 1, "config": {**config, "schedule": "bogus"}})
                            self.assertEqual(result[0], "ok")
                            counters["reinitialize"] += 1
                finally:
                    if extension.service is not None:
                        extension.service.close()
                        worker = extension.service.worker
                        if worker is not None:
                            worker.join(5)
                            if not worker.is_alive():
                                counters["worker_closed"] += 1
        self.assertEqual(counters["manifest"], 16)
        self.assertEqual(counters["not_initialized"], 16)
        self.assertGreaterEqual(counters["wrong_protocol"], 16 * 2)
        self.assertGreaterEqual(counters["invalid_config"], 16)
        self.assertGreaterEqual(counters["invalid_settings"], 16)
        self.assertEqual(counters["initialize"], 16)
        self.assertEqual(counters["steps"], 16 * 20)
        self.assertGreaterEqual(counters["ping"], 16)
        self.assertGreaterEqual(counters["status_ok"], 4)
        self.assertGreaterEqual(counters["status_degraded"], 4)
        self.assertGreaterEqual(counters["status_not_configured"], 8)
        self.assertGreaterEqual(counters["tools_list"], 16)
        self.assertGreaterEqual(counters["actions_list"], 16)
        self.assertGreaterEqual(counters["describe"], 16)
        self.assertGreaterEqual(counters["unknown_tool"], 16)
        self.assertGreaterEqual(counters["preview"], 16)
        self.assertGreaterEqual(counters["archive_ok"], 16)
        self.assertGreaterEqual(counters["archive_failed"], 4)
        self.assertGreaterEqual(counters["archive_not_configured"], 8 * 3)
        self.assertGreaterEqual(counters["busy"], 16)
        self.assertGreaterEqual(counters["unknown_method"], 16)
        self.assertGreaterEqual(counters["unknown_contribution"], 16)
        self.assertGreaterEqual(counters["reinitialize"], 16)
        self.assertEqual(counters["worker_started"], 8)
        self.assertEqual(counters["worker_closed"], 8)
        self.assertEqual(counters["unblocked"], 4)


if __name__ == "__main__":
    unittest.main()
