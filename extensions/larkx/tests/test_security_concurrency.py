"""Security, isolation, and concurrency regression tests for larkx."""
import io
import json
import os
import sqlite3
import sys
import tempfile
import threading
import time
import unittest
from types import SimpleNamespace
from unittest import mock

TESTS = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, TESTS)
sys.path.insert(0, os.path.join(TESTS, "..", "src"))

from test_agent import ChannelHub  # noqa: E402
from test_connector import ME, Backend, Hub, message  # noqa: E402
from test_guest_pace import GROUP, GUEST, OTHER, OWNER_LABEL, PaceCase  # noqa: E402

from larkx_persona import messaging  # noqa: E402
from larkx_persona.agent_trusted import TrustedRule, normalize_agent_trusted_rules  # noqa: E402
from larkx_persona import connector as connector_mod  # noqa: E402
from larkx_persona.connector import (  # noqa: E402
    Connector,
    _card_key,
)
from larkx_persona.guest_rules import GuestRules  # noqa: E402
from larkx_persona.hooks import Hooks  # noqa: E402
from larkx_persona.real import RealBackend, SendPreparationError, normalize  # noqa: E402
from larkx_persona.store import Store  # noqa: E402
from larkx_persona.wire import Peer, RpcError  # noqa: E402

ACCOUNT_A = "u_owner_a"
ACCOUNT_B = "u_owner_b"
TRUSTED = "u_trusted_1"


class _SwitchableBackend(Backend):
    """Backend supporting deterministic listener handles across multiple sign-ins."""

    def __init__(self):
        super().__init__()
        self.next_account = {"id": ACCOUNT_A, "name": "Account A"}
        self.listeners = []
        self.feed_started = threading.Event()
        self.feed_release = threading.Event()
        self.feed_calls = []

    def upload(self, item):
        return {"kind": item["kind"], "key": "k_uploaded"}

    def send_media(self, chat, uploaded, root, reply_in_thread=True):
        self.sent.append((chat, uploaded["key"], root))
        return "m_media_sent"

    def login_finish(self):
        return dict(self.next_account), {"session": self.next_account["id"]}

    def listen(self, on_message, on_link, stop):
        handle = {
            "on_message": on_message,
            "on_link": on_link,
            "stop": stop,
            "done": threading.Event(),
        }
        self.listeners.append(handle)
        on_link("up")
        stop.wait(5)
        handle["done"].wait(5)


class StaleSessionFencingTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = _SwitchableBackend()
        self.hub = ChannelHub()
        self.store = Store(os.path.join(self.dir.name, "x.db"))
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._ready.set()
        self.backend.poll = "done"
        self.addCleanup(self._cleanup)

    def _cleanup(self):
        for h in self.backend.listeners:
            h["done"].set()
        self.backend.feed_release.set()
        self.c.close()

    def _sign_in(self, account_id, name):
        self.backend.next_account = {"id": account_id, "name": name}
        res = self.c.login_step({"step": "scan"})
        self.assertTrue(res["done"])
        return self.backend.listeners[-1]

    def test_stale_listener_down_and_expired_do_not_corrupt_new_session(self):
        first = self._sign_in(ACCOUNT_A, "Account A")
        self.assertTrue(self.c._signed_in)
        self.assertTrue(self.c._link_up)

        self.c.logout({})
        second = self._sign_in(ACCOUNT_B, "Account B")
        self.assertTrue(self.c._signed_in)
        self.assertEqual(self.c._account_id, ACCOUNT_B)
        self.assertTrue(self.c._link_up)

        # Late callbacks from the superseded listener must be ignored completely.
        first["on_link"]("down")
        self.assertTrue(self.c._link_up)
        self.assertTrue(self.c._signed_in)
        self.assertFalse(self.c._expired)

        first["on_link"]("expired")
        self.assertTrue(self.c._signed_in)
        self.assertFalse(self.c._expired)
        self.assertTrue(self.c._link_up)
        self.assertEqual(self.c.status({})["state"], "ok")

        # Active listener's callbacks still take effect normally.
        second["on_link"]("down")
        self.assertFalse(self.c._link_up)

    def test_stale_listener_live_message_dropped_after_logout_and_switch(self):
        first = self._sign_in(ACCOUNT_A, "Account A")
        self.c.logout({})
        # Message delivered after logout must not be persisted.
        first["on_message"](message("m_stale_out", "c_1", 1, sender=ACCOUNT_A, text="after logout"))
        self.assertIsNone(self.store.message("m_stale_out"))

        # Message delivered after switching to Account B must not be persisted or trigger Account B.
        self._sign_in(ACCOUNT_B, "Account B")
        first["on_message"](message("m_stale_switch", "c_1", 2, sender=ACCOUNT_B, text="/agent stale"))
        self.assertIsNone(self.store.message("m_stale_switch"))
        self.assertEqual(self.hub.received, [])

    def test_stale_catch_up_aborts_and_does_not_drop_new_session_catch_up(self):
        def feed_cards(**kwargs):
            account = self.c._account_id
            self.backend.feed_calls.append(account)
            if len(self.backend.feed_calls) == 1:
                self.backend.feed_started.set()
                self.backend.feed_release.wait(5)
                return {
                    "chats": [{"id": "c_stale", "name": "Stale", "kind": "dm", "last_position": 1, "unread": 0}],
                    "messages": [message("m_stale_feed", "c_stale", 1, sender=ACCOUNT_A, text="stale feed")],
                }
            return {
                "chats": [{"id": "c_fresh", "name": "Fresh", "kind": "dm", "last_position": 1, "unread": 0}],
                "messages": [message("m_fresh_feed", "c_fresh", 1, sender=ACCOUNT_B, text="fresh feed")],
            }

        self.backend.feed_cards = feed_cards
        self._sign_in(ACCOUNT_A, "Account A")
        self.assertTrue(self.backend.feed_started.wait(2))

        # Switch accounts while Account A's catch_up is still blocked inside feed_cards.
        self.c.logout({})
        self._sign_in(ACCOUNT_B, "Account B")
        self.backend.feed_release.set()
        self.c._catch_queue.join()

        self.assertEqual(self.backend.feed_calls, [ACCOUNT_A, ACCOUNT_B])
        self.assertIsNone(self.store.message("m_stale_feed"))
        self.assertIsNotNone(self.store.message("m_fresh_feed"))


class AccountIsolationAndActionLockTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = _SwitchableBackend()
        self.hub = ChannelHub()
        self.store = Store(os.path.join(self.dir.name, "x.db"))
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._ready.set()
        self.backend.poll = "done"
        self.addCleanup(self._cleanup)

    def _cleanup(self):
        for h in self.backend.listeners:
            h["done"].set()
        self.c.close()

    def _sign_in(self, account_id, name):
        self.backend.next_account = {"id": account_id, "name": name}
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])

    def test_trusted_and_guest_requests_cannot_be_answered_after_account_switch(self):
        self._sign_in(ACCOUNT_A, "Account A")
        self.c.trusted_rules = normalize_agent_trusted_rules([
            {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent"},
        ])
        self.c.guest_rules = GuestRules({"guest_dm_mode": "auto"})
        self.c.guest_dm_enabled = True
        self.c.guest_dm_allowed_senders = frozenset((GUEST,))

        # Account A receives a trusted-sender request and a guest DM request.
        self.hub.got.clear()
        self.c._on_live(message("m_tr_a", "g_shared", 1, sender=TRUSTED, kind="group", text="/agent private report"))
        self.assertTrue(self.hub.got.wait(2))
        self.hub.got.clear()
        self.c._on_live(message("m_gu_a", "dm_guest", 1, sender=GUEST, kind="dm", text="/agent guest question"))
        self.assertTrue(self.hub.got.wait(2))

        # Switch to Account B on the same data directory.
        self.c.logout({})
        self._sign_in(ACCOUNT_B, "Account B")

        # Delayed hub answers for Account A's requests must be refused under Account B.
        with self.assertRaises(RpcError) as exc_tr:
            self.c.channel_send({"ref": "ref_tr_b", "reply_to": "m_tr_a", "text": "Account A secret", "kind": "answer"})
        self.assertEqual(exc_tr.exception.code, "cannot_send")

        with self.assertRaises(RpcError) as exc_gu:
            self.c.channel_send({"ref": "ref_gu_b", "reply_to": "m_gu_a", "text": "Account A secret", "kind": "answer"})
        self.assertEqual(exc_gu.exception.code, "cannot_send")

        self.assertEqual(self.backend.sent, [])

    def test_trusted_handover_aborts_on_account_switch_during_chat_info_lookup(self):
        self._sign_in(ACCOUNT_A, "Account A")
        self.c.trusted_rules = normalize_agent_trusted_rules([
            {"sender_id": TRUSTED, "scope": "group", "prefixes": "/agent"},
        ])
        lookup_started = threading.Event()
        lookup_release = threading.Event()

        def blocking_chat_info(cid):
            lookup_started.set()
            lookup_release.wait(5)
            return {"name": "Group", "kind": "group", "last_position": 1, "mute": "unknown"}

        self.backend.chat_info = blocking_chat_info
        raw = normalize({
            "msg_id": "m_tr_race", "chat_id": "g_race", "chat_type": 0, "position": 1,
            "from_id": TRUSTED, "msg_type": 4, "msg_type_name": "TEXT",
            "content": "/agent secret during switch", "create_time": time.time(),
        }, lambda *_: "")

        gen_a = self.c._account_gen
        t = threading.Thread(target=self.c._on_live, args=(raw, gen_a))
        t.start()
        self.assertTrue(lookup_started.wait(2))

        # Logout Account A and sign in Account B while trusted chat_kind lookup is blocked.
        self.c.logout({})
        self._sign_in(ACCOUNT_B, "Account B")
        lookup_release.set()
        t.join(5)
        time.sleep(0.05)

        self.assertEqual(self.hub.received, [])
        self.assertIsNone(self.store.trusted_request("m_tr_race"))

    def test_guest_handover_aborts_on_account_switch_during_retry(self):
        self._sign_in(ACCOUNT_A, "Account A")
        self.c.guest_rules = GuestRules({"guest_dm_mode": "auto"})
        self.c.guest_dm_enabled = True
        self.c.guest_dm_allowed_senders = frozenset((GUEST,))

        retry_entered = threading.Event()
        retry_release = threading.Event()
        receive_calls = []

        def flaky_call(method, params):
            if method == "channel.receive":
                receive_calls.append(params)
                if len(receive_calls) == 1:
                    raise RuntimeError("transient hub timeout")
                return {}
            return {}

        def blocking_sleep(_seconds):
            retry_entered.set()
            retry_release.wait(5)

        self.hub.call = flaky_call
        m = message("m_gu_retry", "dm_retry", 1, sender=GUEST, kind="dm", text="/agent retry race")
        self.c.on_message(m)
        payload = {"id": m["id"], "text": "retry race", "chat_id": m["chat"], "chat_kind": "direct", "owner": False}
        gen_a = self.c._account_gen
        result = []

        def run_handover():
            with mock.patch.object(connector_mod.time, "sleep", side_effect=blocking_sleep):
                result.append(self.c._hand_over_guest(m, payload, generation=gen_a, account=ACCOUNT_A))

        t = threading.Thread(target=run_handover)
        t.start()
        self.assertTrue(retry_entered.wait(2))

        self.c.logout({})
        self._sign_in(ACCOUNT_B, "Account B")
        retry_release.set()
        t.join(5)

        self.assertEqual(result, [False])
        self.assertEqual(len(receive_calls), 1)
        self.assertIsNone(self.store.guest_request("m_gu_retry"))

    def test_guest_handover_does_not_register_when_account_switches_mid_hub_call(self):
        self._sign_in(ACCOUNT_A, "Account A")
        m = message("m_gu_mid", "dm_mid", 1, sender=GUEST, kind="dm", text="/agent mid call")
        self.c.on_message(m)
        payload = {"id": m["id"], "text": "mid call", "chat_id": m["chat"], "chat_kind": "direct", "owner": False}
        gen_a = self.c._account_gen

        orig_call = self.hub.call

        def switch_during_call(method, params):
            if method == "channel.receive":
                self.c.logout({})
                self._sign_in(ACCOUNT_B, "Account B")
                return {}
            return orig_call(method, params)

        self.hub.call = switch_during_call
        taken = self.c._hand_over_guest(m, payload, generation=gen_a, account=ACCOUNT_A)
        self.assertFalse(taken)
        self.assertIsNone(self.store.guest_request("m_gu_mid"))
        with self.assertRaises(RpcError) as exc:
            self.c.channel_send({"ref": "ref_mid", "reply_to": "m_gu_mid", "text": "leak", "kind": "answer"})
        self.assertEqual(exc.exception.code, "cannot_send")

    def test_migrated_unowned_guest_and_trusted_rows_fail_closed_for_all_accounts(self):
        db_path = os.path.join(self.dir.name, "legacy_unowned.db")
        db = sqlite3.connect(db_path)
        db.executescript("""
            CREATE TABLE guest_requests (
                id TEXT PRIMARY KEY, chat TEXT NOT NULL, sender TEXT NOT NULL,
                claimed INTEGER NOT NULL DEFAULT 0, created_at REAL NOT NULL DEFAULT 0
            );
            CREATE TABLE trusted_requests (
                id TEXT PRIMARY KEY, chat TEXT NOT NULL, sender TEXT NOT NULL,
                scope TEXT NOT NULL DEFAULT '', trigger TEXT NOT NULL DEFAULT '',
                created_at REAL NOT NULL DEFAULT 0
            );
        """)
        db.execute("INSERT INTO guest_requests VALUES ('g_old', 'dm_old', ?, 0, 100.0)", (GUEST,))
        db.execute("INSERT INTO trusted_requests VALUES ('t_old', 'g_old', ?, 'group', '/agent', 100.0)", (TRUSTED,))
        db.commit()
        db.close()

        legacy_store = Store(db_path)
        self.addCleanup(legacy_store.close)
        self.assertEqual(legacy_store.guest_request("g_old")["account"], "")
        self.assertEqual(legacy_store.trusted_request("t_old")["account"], "")

        legacy_backend = _SwitchableBackend()
        legacy_c = Connector(legacy_backend, legacy_store, ChannelHub())
        legacy_c._ready.set()
        legacy_backend.poll = "done"
        self.addCleanup(lambda: (
            [h["done"].set() for h in legacy_backend.listeners],
            legacy_c.close(),
        ))
        legacy_c.on_message(message("g_old", "dm_old", 1, sender=GUEST, kind="dm", text="/agent old guest"))
        legacy_c.on_message(message("t_old", "g_old", 1, sender=TRUSTED, kind="group", text="/agent old trusted"))

        for acct, name in ((ACCOUNT_A, "Account A"), (ACCOUNT_B, "Account B")):
            legacy_backend.next_account = {"id": acct, "name": name}
            self.assertTrue(legacy_c.login_step({"step": "scan"})["done"])
            with self.assertRaises(RpcError) as exc_g:
                legacy_c.channel_send({"ref": "r_g_" + acct, "reply_to": "g_old", "text": "ans", "kind": "answer"})
            self.assertEqual(exc_g.exception.code, "cannot_send")
            with self.assertRaises(RpcError) as exc_t:
                legacy_c.channel_send({"ref": "r_t_" + acct, "reply_to": "t_old", "text": "ans", "kind": "answer"})
            self.assertEqual(exc_t.exception.code, "cannot_send")
            legacy_c.logout({})
        self.assertEqual(legacy_backend.sent, [])

    def test_migrated_rows_backfill_only_verified_per_row_owner(self):
        db_path = os.path.join(self.dir.name, "legacy_verified.db")
        db = sqlite3.connect(db_path)
        db.executescript("""
            CREATE TABLE sends (key TEXT PRIMARY KEY, result TEXT, account TEXT, owner TEXT);
            CREATE TABLE pending_reactions (
                account TEXT NOT NULL, request TEXT NOT NULL, receipt TEXT NOT NULL UNIQUE,
                PRIMARY KEY (account, request)
            );
            CREATE TABLE guest_pace (
                account TEXT NOT NULL, chat TEXT NOT NULL, topic TEXT NOT NULL DEFAULT '',
                state TEXT NOT NULL, updated_at REAL NOT NULL DEFAULT 0,
                PRIMARY KEY (account, chat, topic)
            );
            CREATE TABLE guest_requests (
                id TEXT PRIMARY KEY, chat TEXT NOT NULL, sender TEXT NOT NULL,
                claimed INTEGER NOT NULL DEFAULT 0, created_at REAL NOT NULL DEFAULT 0
            );
            CREATE TABLE trusted_requests (
                id TEXT PRIMARY KEY, chat TEXT NOT NULL, sender TEXT NOT NULL,
                scope TEXT NOT NULL DEFAULT '', trigger TEXT NOT NULL DEFAULT '',
                created_at REAL NOT NULL DEFAULT 0
            );
        """)
        pace_state = json.dumps({
            "cooldown_until": 0.0, "sent": {}, "floor": 1, "thread_mark": None,
            "visitors": {GUEST: {"asked": {"g_paced": 100.0}, "drafts": {}, "seen": ["g_paced"]}},
        })
        db.execute("INSERT INTO guest_pace VALUES (?, 'dm_p', '', ?, 100.0)", (ACCOUNT_A, pace_state))
        db.execute("INSERT INTO guest_requests VALUES ('g_paced', 'dm_p', ?, 0, 100.0)", (GUEST,))
        db.execute("INSERT INTO guest_requests VALUES ('g_unverified', 'dm_u', ?, 0, 100.0)", (GUEST,))

        db.execute("INSERT INTO sends VALUES ('command-ack:t_ack', 'm_ack', ?, 'w1')", (ACCOUNT_A,))
        db.execute("INSERT INTO pending_reactions VALUES (?, 't_react', 'rcpt_1')", (ACCOUNT_A,))
        db.execute("INSERT INTO pending_reactions VALUES (?, 't_conflict', 'rcpt_a')", (ACCOUNT_A,))
        db.execute("INSERT INTO sends VALUES ('command-ack:t_conflict', 'm_ack2', ?, 'w2')", (ACCOUNT_B,))
        db.execute("INSERT INTO trusted_requests VALUES ('t_ack', 'g_1', ?, 'group', '/agent', 100.0)", (TRUSTED,))
        db.execute("INSERT INTO trusted_requests VALUES ('t_react', 'g_1', ?, 'group', '/agent', 100.0)", (TRUSTED,))
        db.execute("INSERT INTO trusted_requests VALUES ('t_conflict', 'g_1', ?, 'group', '/agent', 100.0)", (TRUSTED,))
        db.commit()
        db.close()

        migrated = Store(db_path)
        self.addCleanup(migrated.close)
        self.assertEqual(migrated.guest_request("g_paced")["account"], ACCOUNT_A)
        self.assertEqual(migrated.guest_request("g_unverified")["account"], "")
        self.assertEqual(migrated.trusted_request("t_ack")["account"], ACCOUNT_A)
        self.assertEqual(migrated.trusted_request("t_react")["account"], ACCOUNT_A)
        self.assertEqual(migrated.trusted_request("t_conflict")["account"], "")

    def test_register_request_never_reassigns_existing_account_owner(self):
        self.store.register_guest_request("g_own", "dm_1", GUEST, 10.0, account=ACCOUNT_A)
        self.store.register_guest_request("g_own", "dm_1", GUEST, 11.0, account=ACCOUNT_B)
        self.assertEqual(self.store.guest_request("g_own")["account"], ACCOUNT_A)

        self.store.register_trusted_request("t_own", "g_1", TRUSTED, "group", "/agent", 10.0, account=ACCOUNT_A)
        self.store.register_trusted_request("t_own", "g_1", TRUSTED, "group", "/agent", 11.0, account=ACCOUNT_B)
        self.assertEqual(self.store.trusted_request("t_own")["account"], ACCOUNT_A)

    def test_send_dm_create_chat_failure_releases_claim_and_card_for_retry(self):
        self._sign_in(ACCOUNT_A, "Account A")
        img = os.path.join(self.dir.name, "pic.png")
        with open(img, "wb") as f:
            f.write(b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde")
        args = {"user": "u_target", "text": "hello", "image": img}
        self.c.actions_describe({"name": "larkx_send_dm", "args": args})

        original_create_chat = self.backend.create_chat
        self.backend.create_chat = mock.Mock(side_effect=RuntimeError("network down"))
        with self.assertRaises(RuntimeError):
            self.c.actions_do({"name": "larkx_send_dm", "args": args, "request_id": "dm-retry-1"})
        self.assertFalse(self.store.claimed("action:dm-retry-1"))
        self.assertIn(_card_key("larkx_send_dm", args), self.c._cards)

        # Retry with the same request_id and confirmation card succeeds cleanly.
        self.backend.create_chat = original_create_chat
        out = self.c.actions_do({"name": "larkx_send_dm", "args": args, "request_id": "dm-retry-1"})
        self.assertIn("已发出", out["text"])
        self.assertEqual(len(self.backend.sent), 2)

    def test_send_and_logout_serialize_under_session_lock(self):
        self._sign_in(ACCOUNT_A, "Account A")
        in_send = threading.Event()
        release_send = threading.Event()
        events = []

        def slow_send(chat, text, root, *args, **kwargs):
            events.append("send_start")
            in_send.set()
            release_send.wait(5)
            events.append("send_end")
            return "m_sent_locked"

        def tracked_logout():
            events.append("logout")

        self.backend.send = slow_send
        self.backend.logout = tracked_logout

        t_send = threading.Thread(
            target=self.c.actions_do,
            args=({"name": "larkx_send", "args": {"chat": "c_1", "text": "hi"}, "request_id": "lock-1"},),
        )
        t_send.start()
        self.assertTrue(in_send.wait(2))

        t_logout = threading.Thread(target=self.c.logout, args=({},))
        t_logout.start()
        time.sleep(0.05)
        self.assertEqual(events, ["send_start"])
        release_send.set()
        t_send.join(5)
        t_logout.join(5)
        self.assertEqual(events, ["send_start", "send_end", "logout"])


class CrossChatIsolationTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = Backend()
        self.store = Store(os.path.join(self.dir.name, "x.db"))
        self.c = Connector(self.backend, self.store, Hub())
        self.c._ready.set()
        self.c._signed_in = True
        self.c._account_id = ME
        self.addCleanup(self.c.close)

        self.backend.chats = {
            "dm_private": {"name": "Private DM", "kind": "dm", "last_position": 2},
            "g_public": {"name": "Public Group", "kind": "group", "last_position": 2},
        }
        self.c.on_message(message("m_priv_root", "dm_private", 1, sender="u_boss", kind="dm", text="Confidential plan"))
        self.c.on_message(message(
            "m_priv_reply", "dm_private", -1, sender="u_boss", kind="dm",
            text="Private topic body", root="m_priv_root", in_topic=True,
        ))
        self.c.on_message(message("m_pub_own", "g_public", 1, sender=ME, kind="group", text="Public status"))

    def test_send_and_edit_describe_never_leak_foreign_chat_reply_to(self):
        send_card = self.c.actions_describe({
            "name": "larkx_send",
            "args": {"chat": "g_public", "text": "Ack", "reply_to": "m_priv_reply"},
        })
        self.assertNotIn("Private topic body", send_card["summary"])
        self.assertNotIn("Private topic body", send_card["preview"].get("reply_preview", ""))

        edit_card = self.c.actions_describe({
            "name": "larkx_edit",
            "args": {"chat": "g_public", "message_id": "m_pub_own", "text": "Edited", "reply_to": "m_priv_reply"},
        })
        self.assertNotIn("Private topic body", edit_card["preview"].get("reply_preview", ""))

    def test_send_does_not_resolve_foreign_chat_topic_root(self):
        self.c.actions_do({
            "name": "larkx_send",
            "args": {"chat": "g_public", "text": "Hello", "reply_to": "m_priv_reply"},
            "request_id": "cross-chat-root",
        })
        self.assertEqual(self.backend.sent_calls[-1]["root"], "m_priv_reply")
        self.assertNotEqual(self.backend.sent_calls[-1]["root"], "m_priv_root")

    def test_hook_payload_and_thread_page_never_leak_foreign_chat_parent(self):
        self.c.on_message(message(
            "m_pub_quote", "g_public", 2, sender=ME, kind="group",
            text="/todo check", parent="m_priv_reply",
        ))
        hooks = Hooks(commands=["/todo"], url="http://127.0.0.1:9/hook", quote=True)
        payload = self.c._hook_payload(self.store.message("m_pub_quote"), hooks, "/todo", "check", "/todo check")
        self.assertNotIn("quote", payload)

        page = self.c.thread_page({"thread": "g_public", "limit": 10})
        pub_msg = next(m for m in page["messages"] if m["id"] == "m_pub_quote")
        self.assertNotIn("reply_to", pub_msg)

    def test_pin_remove_refuses_pin_belonging_to_different_chat(self):
        calls = []

        class FakeClient:
            def api(self, name, payload):
                calls.append((name, payload))
                if name == "pin.PullPinsByMessageIDsRequest":
                    return {"pins": {"100": {"id": "77", "chatId": "99", "messageId": "100", "deletedTime": 0}}}
                return {}

        backend = RealBackend("", "", "feishu")
        backend._client = FakeClient()
        with self.assertRaises(SendPreparationError):
            backend.pin_remove("22", "100")
        self.assertEqual(calls, [("pin.PullPinsByMessageIDsRequest", {"messageIds": [100]})])

    def test_pin_remove_selects_matching_chat_and_message_pin(self):
        calls = []

        class FakeClient:
            def api(self, name, payload):
                calls.append((name, payload))
                if name == "pin.PullPinsByMessageIDsRequest":
                    return {"pins": [
                        {"id": "70", "chatId": "99", "messageId": "100", "deletedTime": 0},
                        {"id": "77", "chatId": "22", "messageId": "100", "deletedTime": 0},
                    ]}
                return {}

        backend = RealBackend("", "", "feishu")
        backend._client = FakeClient()
        self.assertTrue(backend.pin_remove("22", "100"))
        self.assertEqual(calls, [
            ("pin.PullPinsByMessageIDsRequest", {"messageIds": [100]}),
            ("pin.DeletePinRequest", {"id": 77, "chatId": 22}),
        ])


class TrustedScopeFailClosedTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = Backend()
        self.hub = ChannelHub()
        self.store = Store(os.path.join(self.dir.name, "x.db"))
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._ready.set()
        self.c._signed_in = True
        self.c._account_id = ME
        self.addCleanup(self.c.close)

    def test_scope_all_matches_only_verified_dm_or_group(self):
        rule = TrustedRule(sender_id=TRUSTED, scope="all")
        self.assertTrue(rule.matches_chat("c1", "dm"))
        self.assertTrue(rule.matches_chat("c1", "group"))
        self.assertFalse(rule.matches_chat("c1", ""))
        self.assertFalse(rule.matches_chat("c1", "unknown"))

    def test_scope_all_and_wildcard_fail_closed_on_unknown_or_conflicting_chat_kind(self):
        self.c.trusted_rules = normalize_agent_trusted_rules([
            {"sender_id": TRUSTED, "scope": "all", "prefixes": "/agent"},
            {"sender_id": "*", "scope": "all", "prefixes": "/agent", "require_mention": True},
        ])
        # Unknown chat_type=0 with backend returning no kind -> fail closed.
        raw_unknown = normalize({
            "msg_id": "m_all_unk", "chat_id": "c_unk", "chat_type": 0, "position": 1,
            "from_id": TRUSTED, "msg_type": 4, "msg_type_name": "TEXT",
            "content": "/agent fail closed", "create_time": time.time(),
        }, lambda *_: "")
        self.c._on_live(raw_unknown)

        # Conflicting chat kind (store says dm, message claims group) -> fail closed.
        self.store.upsert_feed_chat({"id": "c_conf", "kind": "dm", "name": "Peer"}, time.time())
        self.c._on_live(message("m_all_conf", "c_conf", 1, sender=TRUSTED, kind="group", text="/agent conflict"))

        # Wildcard scope=all with unknown chat kind and @me + /agent -> fail closed.
        m_wc_unk = normalize({
            "msg_id": "m_wc_all_unk", "chat_id": "c_unk2", "chat_type": 0, "position": 1,
            "from_id": OTHER, "msg_type": 4, "msg_type_name": "TEXT",
            "content": OWNER_LABEL + " /agent fail closed", "create_time": time.time(),
        }, lambda *_: "")
        m_wc_unk["mentions"] = [{"id": ME, "start": 0, "end": len(OWNER_LABEL), "label": OWNER_LABEL}]
        self.c._on_live(m_wc_unk)

        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])

        # Once backend chat_info positively verifies the unknown chat as a group, scope=all succeeds.
        self.backend.chat_info = lambda cid: {"name": "Verified", "last_position": 1, "mute": "unknown", "kind": "group"}
        raw_ok = normalize({
            "msg_id": "m_all_ok", "chat_id": "c_verified", "chat_type": 0, "position": 1,
            "from_id": TRUSTED, "msg_type": 4, "msg_type_name": "TEXT",
            "content": "/agent verified ok", "create_time": time.time(),
        }, lambda *_: "")
        self.hub.got.clear()
        self.c._on_live(raw_ok)
        self.assertTrue(self.hub.got.wait(2))
        self.assertEqual(self.hub.received[-1]["message"]["id"], "m_all_ok")


class GuestPaceMultiVisitorTest(PaceCase):
    debounce = 0

    def test_visitor_arriving_during_another_visitors_probe_waits_for_own_probe(self):
        # Visitor B (OTHER) is already hosted; Visitor A (GUEST) waits out the initial delay.
        self.hosted("b_first", chat=GROUP, sender=OTHER)
        self.hub.received.clear()

        self.visit("a_wait", "from A", chat=GROUP, sender=GUEST)
        self.pass_time(900 - 1)
        self.assertEqual(self.handed(), [])

        # During Visitor A's due probe, Visitor B sends a follow-up (hosted + debounce=0 -> immediately ready)
        # AND the owner reacts to Visitor B's new message before Visitor B has been probed.
        injected = False
        orig_owner_reactions = self.backend.owner_reactions

        def probe_hook(ids):
            nonlocal injected
            res = orig_owner_reactions(ids)
            if not injected and "a_wait" in ids:
                injected = True
                self.visit("b_followup", "from B during probe", chat=GROUP, sender=OTHER)
                self.backend.owner_reacted["b_followup"] = ["THUMBSUP"]
            return res

        self.backend.owner_reactions = probe_hook
        self.now += 1
        # Single tick: only Visitor A (which was probed) may launch; Visitor B must NOT launch unprobed.
        wait = self.tick()
        self.assertEqual(self.handed(), ["a_wait"])
        self.assertIsNotNone(wait)
        self.assertLessEqual(wait, 0.0)

        # Next tick probes Visitor B, sees the owner's reaction on b_followup, and pauses instead of launching B.
        self.tick()
        self.assertEqual(self.handed(), ["a_wait"])
        self.assertTrue(self.paused())


class WireAndResourceBoundsTest(unittest.TestCase):
    def test_peer_ignores_non_object_json_lines(self):
        seen = []
        reader = io.StringIO('[]\n123\nnull\n"hello"\n{"id":"1","method":"ping","params":{}}\n')
        writer = io.StringIO()
        peer = Peer(reader, writer, lambda method, params: (seen.append(method), {"ok": True})[1])
        peer.serve()
        peer._pool.shutdown(wait=True)
        self.assertEqual(seen, ["ping"])
        lines = [json.loads(line) for line in writer.getvalue().splitlines() if line.strip()]
        self.assertEqual(lines, [{"id": "1", "result": {"ok": True}}])

    def test_peer_eof_wakes_pending_calls_immediately(self):
        r_fd, w_fd = os.pipe()
        reader = os.fdopen(r_fd, "r", encoding="utf-8")
        writer = io.StringIO()
        peer = Peer(reader, writer, lambda method, params: {})
        serve_thread = threading.Thread(target=peer.serve, daemon=True)
        serve_thread.start()

        error_holder = []

        def caller():
            try:
                peer.call("hub.context", {}, timeout=30)
            except RpcError as err:
                error_holder.append(err)

        call_thread = threading.Thread(target=caller, daemon=True)
        call_thread.start()
        # Wait until the call is registered.
        deadline = time.monotonic() + 2
        while time.monotonic() < deadline:
            with peer._calls_lock:
                if peer._calls:
                    break
            time.sleep(0.01)

        started = time.monotonic()
        os.close(w_fd)
        call_thread.join(2)
        serve_thread.join(2)
        elapsed = time.monotonic() - started
        self.assertFalse(call_thread.is_alive())
        self.assertLess(elapsed, 2.0)
        self.assertEqual(len(error_holder), 1)
        self.assertEqual(error_holder[0].code, "closed")

    def test_messaging_invalid_reaction_key_returns_400_problem(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        backend = Backend()
        backend.outbound_chat = mock.Mock(return_value={"scope": "group", "name": "Group"})
        store = Store(os.path.join(tmp.name, "m.db"))
        c = Connector(backend, store, Hub())
        self.addCleanup(c.close)
        c._signed_in = True
        c._account_id = ME
        store.set_meta("messaging_owner", ME)
        c.on_message(message("m1", "g1", 1, kind="group", text="hi"))
        c.on_message(message("m_sys", "g1", 2, kind="group", msg_type="SYSTEM", text="joined"))

        with self.assertRaises(messaging.Problem) as bad_key:
            messaging.dispatch(c, "POST", "messages/m1/reactions", {}, json.dumps({"key": "bad key!"}).encode())
        self.assertEqual((bad_key.exception.status, bad_key.exception.code), (400, "invalid_params"))

        with self.assertRaises(messaging.Problem) as sys_msg:
            messaging.dispatch(c, "POST", "messages/m_sys/reactions", {}, json.dumps({"key": "OK"}).encode())
        self.assertEqual((sys_msg.exception.status, sys_msg.exception.code), (400, "invalid_params"))

    def test_member_and_chat_caches_are_bounded(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        backend = Backend()
        backend.chat_members = lambda cid, limit=100: [{"id": "1001", "name": "Member", "real_name": "Member", "kind": "user"}]
        backend.chat_info = lambda cid: {"name": cid, "kind": "group", "members": 5, "open_chat_id": "oc_" + cid}
        store = Store(os.path.join(tmp.name, "c.db"))
        c = Connector(backend, store, Hub())
        self.addCleanup(c.close)
        c._signed_in = True
        c._account_id = ME

        limit = getattr(connector_mod, "MEMBERS_CACHE_MOST", 256)
        total = limit + 30
        for idx in range(total):
            cid = "g_%d" % idx
            c._chat_members_cached(cid, limit=10)
            c._chat_member_count({"chat": cid, "chat_kind": "group"})
            c._chat_open_id(cid)
        self.assertLessEqual(len(c._members_cache), limit)
        self.assertLessEqual(len(c._member_counts), limit)
        self.assertLessEqual(len(c._open_chat_ids), limit)


if __name__ == "__main__":
    unittest.main()
