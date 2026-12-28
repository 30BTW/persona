"""Deterministic bounded property tests for the write receipt, cursor, circuit and channel state machines.

Twenty seeds drive the real store/service methods through every transition class, compare against a small model,
restore state from disk after each circuit change, and gate on per-transition coverage counters so the properties
cannot pass vacuously.
"""
import os
import random
import shutil
import sqlite3
import tempfile
import unittest
from unittest import mock

import helpers  # noqa: F401
from traelite_persona import scheduler
from traelite_persona.actions import ActionService
from traelite_persona.channel import CANNOT_SEND, ChannelService
from traelite_persona.store import Store
from traelite_persona.trae_http import UpstreamError
from traelite_persona.wire import RpcError
from traelite_persona.write_store import OpConflict, WriteStore, args_hash

SEEDS = tuple(range(20))
ACCOUNT = "acct-prop"
OP_STATUSES = ("done", "failed", "blocked", "unknown")
CURSOR_STATES = ("idle", "syncing", "backoff", "done", "blocked", "error")
CURSOR_KINDS = ("live", "history", "agents", "control")
CURSOR_COLUMNS = ("cursor", "watermark_at_ms", "last_seq", "state", "attempt", "retry_at_ms", "last_error_code")
CURSOR_DEFAULTS = {"cursor": "", "watermark_at_ms": 0, "last_seq": 0, "state": "idle", "attempt": 0,
                   "retry_at_ms": 0, "last_error_code": ""}


class StateMachinePropertiesTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="traelite-prop-")
        self.addCleanup(shutil.rmtree, self.dir, True)
        self.now = 1000
        self.store = Store(os.path.join(self.dir, "traelite.db"))
        self.addCleanup(self.store.close)
        self.writes = WriteStore(self.store, lambda: self.now)
        self.actions = ActionService(self.store, self.writes, lambda: ACCOUNT, lambda: "hash", lambda: None)
        self.channel = ChannelService(self.store, self.writes, None, lambda: ACCOUNT, lambda: None,
                                      lambda: self.now, lambda line: None)
        self.counters = {}

    def hit(self, name, amount=1):
        self.counters[name] = self.counters.get(name, 0) + amount

    def rpc(self, fn):
        with self.assertRaises(RpcError) as cm:
            fn()
        return cm.exception

    def assert_coverage(self, minimum):
        missing = {name: self.counters.get(name, 0) for name, low in minimum.items()
                   if self.counters.get(name, 0) < low}
        self.assertEqual(missing, {}, "coverage counters below minimum: %s" % missing)

    # ---------------------------------------------------------------- write receipts and replay

    @staticmethod
    def finish_model(model, key, status, result, message_ref, error_code, error_text):
        row = model.get(key)
        if row is None:
            return None
        if row["status"] == "claimed":
            row["status"] = status
            row["result"] = result or {}
            row["message_ref"] = str(message_ref or "")[:320]
            row["error_code"] = error_code[:80]
            row["error_text"] = error_text[:500]
        return row

    def assert_op_row(self, row, expected, digest):
        self.assertIsNotNone(row)
        self.assertEqual(row["args_hash"], digest)
        for field in ("status", "message_ref", "error_code", "error_text"):
            self.assertEqual(row[field], expected[field], field)
        self.assertEqual(self.writes.result(row), expected["result"])

    def assert_replays(self, key, digest, other_digest, row, expected, result):
        if expected["status"] == "done":
            out = self.actions._replay(row, digest)
            self.assertEqual(out, result or {"text": "本次操作已完成。"})
            out = self.channel._finish_replay(row, digest)
            self.assertEqual(out, {"message_id": expected["result"].get("message_id", expected["message_ref"])})
            self.hit("replay_done", 2)
        elif expected["status"] in ("failed", "blocked"):
            err = self.rpc(lambda: self.actions._replay(row, digest))
            self.assertEqual(err.code, expected["error_code"] or "write_failed")
            err = self.rpc(lambda: self.channel._finish_replay(row, digest))
            self.assertEqual(err.code, expected["error_code"] or "write_failed")
            self.hit("replay_" + expected["status"], 2)
        else:
            err = self.rpc(lambda: self.actions._replay(row, digest))
            self.assertEqual(err.code, expected["error_code"] or "unknown_result")
            err = self.rpc(lambda: self.channel._finish_replay(row, digest))
            self.assertEqual(err.code, expected["error_code"] or "unknown_result")
            self.hit("replay_unknown", 2)
        err = self.rpc(lambda: self.actions._replay(row, other_digest))
        self.assertEqual(err.code, "request_id_conflict")
        err = self.rpc(lambda: self.channel._finish_replay(row, other_digest))
        self.assertEqual(err.code, CANNOT_SEND)
        self.hit("replay_conflict", 2)

    def test_write_receipts_and_replay_across_seeds(self):
        digests = [args_hash("action", {"text": "alpha"}), args_hash("action", {"text": "beta"})]
        self.assertEqual(args_hash("probe", {"a": 1, "b": 2}), args_hash("probe", {"b": 2, "a": 1}))
        for seed in SEEDS:
            rng = random.Random(seed)
            with self.store.tx() as db:
                db.execute("DELETE FROM write_ops")
            model = {}
            keys = ["seed-%d-key-%d" % (seed, i) for i in range(4)]
            for key in keys:
                digest = digests[rng.randrange(len(digests))]
                other = digests[1 - digests.index(digest)]
                row, first = self.writes.begin_op(ACCOUNT, key, digest)
                self.assertTrue(first)
                self.assertEqual(row["status"], "claimed")
                model[key] = {"digest": digest, "status": "claimed", "result": {}, "message_ref": "",
                              "error_code": "", "error_text": ""}
                self.hit("begin_first")
                again, first = self.writes.begin_op(ACCOUNT, key, digest)
                self.assertFalse(first)
                self.assertEqual(again["status"], "claimed")
                self.hit("begin_replay")
                with self.assertRaises(OpConflict):
                    self.writes.begin_op(ACCOUNT, key, other)
                self.hit("conflict")
                status = OP_STATUSES[(seed + keys.index(key)) % len(OP_STATUSES)]
                result = {"message_id": "mid-%d-%d" % (seed, keys.index(key))} if status == "done" and rng.random() < 0.5 \
                    else {"text": "done text"}
                message_ref = "ref-%d" % seed
                error_code = {"failed": "upstream_rejected", "blocked": "auth", "unknown": "offline"}.get(status, "")
                error_text = ("e" * 700) if status != "done" else ""
                out = self.writes.finish_op(ACCOUNT, key, status, result=result, message_ref=message_ref,
                                            error_code=error_code, error_text=error_text)
                expected = self.finish_model(model, key, status, result, message_ref, error_code, error_text)
                self.assert_op_row(out, expected, digest)
                self.hit("finish_" + status)
                # A second finish never changes a terminal receipt.
                out2 = self.writes.finish_op(ACCOUNT, key, "done" if status != "done" else "failed",
                                             result={"message_id": "late"}, message_ref="late",
                                             error_code="late", error_text="late")
                self.assert_op_row(out2, expected, digest)
                self.hit("finish_ignored")
                self.assert_replays(key, digest, other, out2, expected, result)
            self.assertIsNone(self.writes.finish_op(ACCOUNT, "seed-%d-missing" % seed, "done"))
            self.hit("finish_missing")
            # A bounded random walk on top of the deterministic prelude.
            for _ in range(12):
                key = rng.choice(keys + ["seed-%d-extra-%d" % (seed, rng.randrange(2))])
                digest = digests[rng.randrange(len(digests))]
                if rng.random() < 0.5:
                    row = model.get(key)
                    if row is not None and row["digest"] != digest:
                        with self.assertRaises(OpConflict):
                            self.writes.begin_op(ACCOUNT, key, digest)
                        self.hit("conflict")
                    else:
                        out, first = self.writes.begin_op(ACCOUNT, key, digest)
                        if row is None:
                            model[key] = {"digest": digest, "status": "claimed", "result": {},
                                          "message_ref": "", "error_code": "", "error_text": ""}
                            self.assertTrue(first)
                            self.hit("begin_first")
                        else:
                            self.assertFalse(first)
                            self.hit("begin_replay")
                        self.assert_op_row(out, model[key], digest)
                else:
                    status = rng.choice(OP_STATUSES)
                    result = {"message_id": "walk-%d" % seed} if status == "done" else {}
                    out = self.writes.finish_op(ACCOUNT, key, status, result=result, message_ref="walk",
                                                error_code="walk_code", error_text="walk error")
                    expected = self.finish_model(model, key, status, result, "walk", "walk_code", "walk error")
                    if expected is None:
                        self.assertIsNone(out)
                    else:
                        self.assert_op_row(out, expected, expected["digest"])
            for key, expected in model.items():
                row = self.writes.op(ACCOUNT, key)
                self.assert_op_row(row, expected, expected["digest"])
        # Default replay messages and codes when stored results or error fields are empty.
        key = "default-done"
        digest = args_hash("action", {"text": key})
        row, first = self.writes.begin_op(ACCOUNT, key, digest)
        self.assertTrue(first)
        done_row = self.writes.finish_op(ACCOUNT, key, "done", result={}, message_ref="")
        self.assertEqual(self.actions._replay(done_row, digest), {"text": "本次操作已完成。"})
        self.assertEqual(self.channel._finish_replay(done_row, digest), {"message_id": ""})
        self.hit("replay_done_default", 2)
        for status, code in (("failed", "write_failed"), ("blocked", "write_failed"),
                             ("unknown", "unknown_result")):
            key = "default-" + status
            digest = args_hash("action", {"text": key})
            self.writes.begin_op(ACCOUNT, key, digest)
            row = self.writes.finish_op(ACCOUNT, key, status)
            self.assertEqual(self.rpc(lambda: self.actions._replay(row, digest)).code, code)
            self.assertEqual(self.rpc(lambda: self.channel._finish_replay(row, digest)).code, code)
            self.hit("replay_default_" + status, 2)
        self.assert_coverage({
            "begin_first": len(SEEDS), "begin_replay": len(SEEDS), "conflict": len(SEEDS),
            "finish_done": len(SEEDS), "finish_failed": len(SEEDS), "finish_blocked": len(SEEDS),
            "finish_unknown": len(SEEDS), "finish_ignored": len(SEEDS), "finish_missing": len(SEEDS),
            "replay_done": len(SEEDS), "replay_failed": len(SEEDS), "replay_blocked": len(SEEDS),
            "replay_unknown": len(SEEDS), "replay_conflict": len(SEEDS),
            "replay_done_default": 2, "replay_default_failed": 2, "replay_default_blocked": 2,
            "replay_default_unknown": 2,
        })

    # ---------------------------------------------------------------- cursors

    def cursor_model(self, model, scope, kind, fields):
        row = model.setdefault(scope, dict(CURSOR_DEFAULTS))
        for column in CURSOR_COLUMNS:
            if column in fields:
                value = fields[column]
                if value is not None and column in ("cursor", "last_error_code") and not isinstance(value, str):
                    value = str(value)  # SQLite TEXT affinity
                row[column] = CURSOR_DEFAULTS[column] if value is None else value
        row["kind"] = kind
        return row

    def assert_cursor(self, scope, model):
        stored = self.store.cursor(ACCOUNT, scope)
        expected = model.get(scope)
        if expected is None:
            self.assertIsNone(stored)
            return
        self.assertIsNotNone(stored)
        self.assertEqual(stored["kind"], expected["kind"])
        for column in CURSOR_COLUMNS:
            self.assertEqual(stored[column], expected[column], column)

    def test_cursor_state_machine_across_seeds(self):
        for seed in SEEDS:
            rng = random.Random(seed)
            with self.store.tx() as db:
                db.execute("DELETE FROM sync_cursors")
            model = {}
            scopes = ["seed-%d-scope-%d" % (seed, i) for i in range(2)]
            for index, state in enumerate(CURSOR_STATES):
                scope = scopes[index % len(scopes)]
                kind = CURSOR_KINDS[(seed + index) % len(CURSOR_KINDS)]
                fields = {"state": state, "cursor": "c-%d-%d" % (seed, index),
                          "watermark_at_ms": 1000 + index, "last_seq": index, "attempt": index % 3,
                          "retry_at_ms": 5000 + index, "last_error_code": state}
                self.now += 1
                with self.store.tx() as db:
                    self.store.set_cursor(db, ACCOUNT, scope, kind, self.now, **fields)
                self.cursor_model(model, scope, kind, fields)
                self.assert_cursor(scope, model)
                self.hit("cursor_" + state)
            for _ in range(10):
                scope = rng.choice(scopes + ["seed-%d-fresh-%d" % (seed, rng.randrange(2))])
                kind = rng.choice(CURSOR_KINDS)
                fields = {}
                for column in rng.sample(CURSOR_COLUMNS, rng.randrange(len(CURSOR_COLUMNS) + 1)):
                    if column == "state":
                        fields[column] = rng.choice(CURSOR_STATES)
                    elif column == "cursor":
                        fields[column] = rng.choice(["", "c-%d" % rng.randrange(9), None])
                    else:
                        fields[column] = rng.choice([0, 1, 17, 5000, None])
                self.now += 1
                with self.store.tx() as db:
                    self.store.set_cursor(db, ACCOUNT, scope, kind, self.now, **fields)
                self.cursor_model(model, scope, kind, fields)
                self.assert_cursor(scope, model)
            scope = scopes[0]
            self.now += 1
            with self.assertRaises(sqlite3.IntegrityError):
                with self.store.tx() as db:
                    self.store.set_cursor(db, ACCOUNT, scope, "live", self.now, state="bogus")
            self.hit("cursor_invalid_state")
            self.assert_cursor(scope, model)
            with self.store.tx() as db:
                self.store.delete_cursor(db, ACCOUNT, scope)
            model.pop(scope)
            self.assert_cursor(scope, model)
            self.hit("cursor_delete")
        self.assert_coverage({"cursor_" + state: len(SEEDS) for state in CURSOR_STATES} |
                             {"cursor_invalid_state": len(SEEDS), "cursor_delete": len(SEEDS)})

    # ---------------------------------------------------------------- circuit

    @staticmethod
    def trip_model(model, kind, retry_after, now):
        if kind in ("auth", "challenge", "forbidden"):
            model["reason"], model["retry_at"] = kind, 0
        elif kind == "rate_limited":
            model["attempt"] += 1
            if model["attempt"] > len(scheduler.RATE_STEPS) and not retry_after:
                model["reason"], model["retry_at"] = "paused", 0
            else:
                wait = retry_after or scheduler.RATE_STEPS[model["attempt"] - 1]
                model["reason"], model["retry_at"] = "rate_limited", now + wait * 1000
        else:
            model["attempt"] += 1
            wait = min(scheduler.BACKOFF_FIRST * 2 ** (model["attempt"] - 1), scheduler.BACKOFF_MOST) * 1.0
            model["reason"], model["retry_at"] = ("changed" if kind in ("changed", "api") else "offline"), \
                now + int(wait * 1000)

    def assert_circuit(self, circuit, model, now):
        self.assertEqual((circuit.reason, circuit.retry_at, circuit.attempt),
                         (model["reason"], model["retry_at"], model["attempt"]))
        self.assertEqual(circuit.blocked, model["reason"] in scheduler.BLOCKING)
        self.assertEqual(circuit.allowed(), not circuit.blocked and now >= circuit.retry_at)

    def test_circuit_state_machine_across_seeds(self):
        self.assertEqual(scheduler.RATE_STEPS, (5, 15, 60))
        self.assertEqual((scheduler.BACKOFF_FIRST, scheduler.BACKOFF_MOST), (5, 900))
        self.assertEqual(scheduler.BLOCKING, ("auth", "challenge", "forbidden", "paused"))
        with mock.patch.object(scheduler.random, "uniform", return_value=1.0):
            for seed in SEEDS:
                rng = random.Random(seed)
                with self.store.tx() as db:
                    db.execute("DELETE FROM sync_cursors WHERE account_id='' AND scope=?", (scheduler.Circuit.SCOPE,))
                now = [10 ** 6 + seed * 10 ** 5]

                def clock():
                    return now[0]

                model = {"reason": "", "retry_at": 0, "attempt": 0}
                circuit = scheduler.Circuit(self.store, clock)
                self.assert_circuit(circuit, model, now[0])

                def trip(kind, retry_after=0):
                    now[0] += 1000
                    circuit.trip(UpstreamError(kind, retry_after=retry_after))
                    self.trip_model(model, kind, retry_after, now[0])
                    self.assert_circuit(circuit, model, now[0])
                    self.hit("circuit_trip_" + kind)
                    if model["reason"] == "paused":
                        self.hit("circuit_paused")
                    restored = scheduler.Circuit(self.store, clock)
                    self.assert_circuit(restored, model, now[0])
                    self.hit("circuit_restore")

                def reset():
                    nonlocal model
                    now[0] += 500
                    circuit.ok()
                    model = {"reason": "", "retry_at": 0, "attempt": 0}
                    self.assert_circuit(circuit, model, now[0])
                    restored = scheduler.Circuit(self.store, clock)
                    self.assert_circuit(restored, model, now[0])
                    self.hit("circuit_ok")
                    self.hit("circuit_restore")

                for kind in ("auth", "challenge", "forbidden"):
                    trip(kind)
                    reset()
                # Four consecutive 429s without a Retry-After pause the circuit.
                for _ in range(len(scheduler.RATE_STEPS) + 1):
                    trip("rate_limited")
                reset()
                for kind in ("offline", "changed", "api"):
                    trip(kind)
                    reset()
                trip("rate_limited", 7)
                reset()
                for _ in range(6):
                    if rng.random() < 0.5:
                        trip(rng.choice(("auth", "challenge", "forbidden", "rate_limited", "offline",
                                         "changed", "api")), rng.choice((0, 0, 9)))
                    else:
                        reset()
        minimum = {"circuit_trip_" + kind: len(SEEDS)
                   for kind in ("auth", "challenge", "forbidden", "rate_limited", "offline", "changed", "api")}
        minimum.update({"circuit_paused": len(SEEDS), "circuit_ok": len(SEEDS), "circuit_restore": len(SEEDS)})
        self.assert_coverage(minimum)

    # ---------------------------------------------------------------- channel claims and messages

    def test_channel_claims_and_message_inserts_across_seeds(self):
        for seed in SEEDS:
            rng = random.Random(seed)
            with self.store.tx() as db:
                db.execute("DELETE FROM channel_requests")
            seen = set()
            mids = ["seed-%d-mid-%d" % (seed, i) for i in range(5)]
            for attempt in range(8):
                mid = mids[attempt % len(mids)]
                first = self.writes.claim_channel_request(ACCOUNT, mid, attempt, "g-%d" % seed, "", "sender")
                if mid in seen:
                    self.assertFalse(first)
                    self.hit("claim_dup")
                else:
                    self.assertTrue(first)
                    seen.add(mid)
                    self.hit("claim_new")
                row = self.writes.channel_request(ACCOUNT, mid)
                self.assertEqual(row["status"], "new")
            for index, mid in enumerate(mids[:4]):
                status = "received" if (seed + index) % 2 == 0 else "failed"
                self.writes.set_channel_status(ACCOUNT, mid, status)
                self.assertEqual(self.writes.channel_request(ACCOUNT, mid)["status"], status)
                self.hit("channel_status_" + status)

            group = "g-%d" % seed
            model = {}
            stored = {}
            message_ids = ["seed-%d-msg-%d" % (seed, i) for i in range(4)]
            for attempt in range(6):
                mid = message_ids[attempt % len(message_ids)]
                row = {"message_id": mid, "sent_at_ms": 2000 + attempt, "text": "text-%d-%d" % (seed, attempt),
                       "sender_id": "s1", "sender_name": "成员", "type": "TEXT", "mine": 0, "mentioned": 0,
                       "mentioned_all": 0}
                with self.store.tx() as db:
                    seqs = self.store.insert_messages(db, ACCOUNT, group, [row], "live", self.now)
                if mid in model:
                    self.assertEqual(seqs, [])
                    self.hit("msg_replay")
                    stored_row = self.store.one(
                        "SELECT seq, text FROM messages WHERE account_id=? AND group_id=? AND message_id=?",
                        (ACCOUNT, group, mid))
                    self.assertEqual(stored_row["seq"], model[mid])
                    self.assertEqual(stored_row["text"], stored[mid])
                else:
                    self.assertEqual(len(seqs), 1)
                    self.assertGreater(seqs[0], max(model.values(), default=0))
                    model[mid] = seqs[0]
                    stored[mid] = row["text"]
                    self.hit("msg_new")
        self.assert_coverage({"claim_new": len(SEEDS), "claim_dup": len(SEEDS),
                              "channel_status_received": len(SEEDS), "channel_status_failed": len(SEEDS),
                              "msg_new": len(SEEDS), "msg_replay": len(SEEDS)})


if __name__ == "__main__":
    unittest.main()
