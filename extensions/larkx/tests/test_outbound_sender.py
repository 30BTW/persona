"""End-to-end outbound_sender extension point: claim, report, echo and fallback over the HTTP socket."""
import contextlib
import http.client
import io
import json
import os
import socket
import sys
import tempfile
import threading
import time
import unittest
from concurrent.futures import ThreadPoolExecutor
from types import SimpleNamespace
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_agent
import test_connector as tc
from test_external_echo import BOLD, LI, P, T, UL, post_echo
from larkx_persona import connector as connector_mod
from larkx_persona.fixture import FixtureBackend
from larkx_persona.main import Plugin
from larkx_persona.messaging import SENDER_PREFIX, start
from larkx_persona.routes import load_route_config
from larkx_persona.wire import Peer, RpcError

ME = tc.ME
SENDER = "example-sender"
DEVICE = "extension:" + SENDER


class OutboundSenderTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.sock_path = os.path.join(self.directory.name, "api")
        test_agent.CommandThreadTest.initialize(self, data_dir=self.directory.name)
        self.c = self.c_connector = self.plugin.connector
        self.c.set_outbound_contributions(
            {"outbound_sender": [{"extension": SENDER, "item": {"id": "default"}}]})
        self.server = start(SimpleNamespace(connector=self.c), self.sock_path)
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        self.executor = ThreadPoolExecutor(max_workers=4)
        self.addCleanup(self.executor.shutdown, wait=True)
        self.receive("/agent hello")

    def receive(self, text):
        test_agent.CommandThreadTest.receive(
            self, tc.message("request", "direct", 1, sender=ME, text=text))

    def request(self, method, path, body=None, headers=None, timeout=30):
        conn = http.client.HTTPConnection("local", timeout=timeout)
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.settimeout(timeout)
        conn.sock.connect(self.sock_path)
        with conn.sock:
            data = json.dumps(body).encode() if body is not None else None
            base = {"X-Persona-Role": "extension", "X-Persona-Device": DEVICE}
            if headers:
                base.update(headers)
            conn.request(method, SENDER_PREFIX + path, data, base)
            res = conn.getresponse()
            raw = res.read()
            return res.status, json.loads(raw) if raw else {}

    def wait_for_waiter(self, timeout=5):
        deadline = time.time() + timeout
        while time.time() < deadline:
            with self.c._outbound_lock:
                if self.c._outbound_waiters:
                    return
            time.sleep(0.01)
        self.fail("no claim waiter")

    def claim_async(self, wait=25):
        future = self.executor.submit(self.request, "GET", "claim?wait=%d" % wait)
        self.wait_for_waiter()
        return future

    def send(self, ref, text="body"):
        return self.executor.submit(
            self.c.channel_send, {"ref": ref, "reply_to": "request", "text": text, "kind": "answer"})

    def report(self, ref, ok=True, **extra):
        return self.request("POST", "report", {"ref": "channel:" + ref, "ok": ok, **extra})[0]

    def done_reactions(self):
        return len([r for r in self.backend.reactions if r == ("+", "request", "DONE")])

    def wait_until(self, condition, what, timeout=10):
        end = time.monotonic() + timeout
        while not condition():
            if time.monotonic() > end:
                self.fail("timed out waiting for " + what)
            time.sleep(0.005)

    def connector_events(self, event):
        """Events the connector creates meanwhile are of this class; every other thread keeps the real one."""
        return mock.patch.object(
            connector_mod, "threading", SimpleNamespace(**{**vars(threading), "Event": event}))

    def assert_unknown(self, call):
        """The outcome another holder of the claim always got: nothing is sent and nothing is confirmed."""
        with self.assertRaises(RpcError) as caught:
            call()
        self.assertEqual(caught.exception.message, connector_mod._UNKNOWN_SEND)

    def deliver_row(self, ref, *, ttl, text="body"):
        """What an earlier process left behind: a held claim and an offer that was handed out."""
        now = time.time()
        self.c.store.claim_send("channel:" + ref, account=ME, owner="earlier-process")
        self.c.store.create_outbound_delivery({
            "ref": "channel:" + ref, "account": ME, "chat": "direct", "fingerprint": text,
            "extension": SENDER, "created_at": self.c.store.message("request")["at"], "deadline": now + ttl})

    def concurrent_same_ref(self, finish, self_sent, result):
        """Two calls hold one ref: the first owns the only wait, the second never waits, claims or sends."""
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 25 if finish else 1):
            claim = self.claim_async()
            first = self.send("c1")
            self.assertEqual(claim.result(5)[1]["offer"]["ref"], "channel:c1")
            self.assert_unknown(self.send("c1").result)
            if finish:
                finish()
            got = first.result(10)
        self.assertEqual(got, result or {"message_id": self.c.store.send_result("channel:c1")})
        self.assertEqual(len(self.backend.sent), self_sent)
        self.assertEqual(self.done_reactions(), 1)
        # A later retry replays the one result.
        self.assertEqual(self.send("c1").result(5), got)
        self.assertEqual(len(self.backend.sent), self_sent)
        self.assertEqual(self.done_reactions(), 1)

    def test_concurrent_same_ref_success_sends_nothing_itself(self):
        self.concurrent_same_ref(
            lambda: self.assertEqual(self.report("c1", message_id="om_1"), 200), 0, {"message_id": "om_1"})

    def test_concurrent_same_ref_failure_self_sends_exactly_once(self):
        self.concurrent_same_ref(lambda: self.assertEqual(self.report("c1", ok=False), 200), 1, None)

    def test_concurrent_same_ref_deadline_self_sends_exactly_once(self):
        self.concurrent_same_ref(None, 1, None)

    def test_one_claim_receives_only_the_first_of_two_replies(self):
        released = threading.Event()

        class HeldEvent(threading.Event):
            """Keeps the claimer from running again until both replies were offered."""
            def wait(self, timeout=None):
                got = super().wait(timeout)
                released.wait(10)
                return got

        with self.connector_events(HeldEvent):
            claim = self.claim_async()
        first = self.send("d1", "first")
        self.wait_until(lambda: self.c.store.outbound_delivery("channel:d1"), "the first offer")
        self.assertTrue(self.send("d2", "second").result(10)["message_id"])
        self.assertIsNone(self.c.store.outbound_delivery("channel:d2"))
        released.set()
        self.assertEqual(claim.result(5)[1]["offer"]["body"], "first")
        self.assertEqual(self.report("d1", message_id="om_1"), 200)
        self.assertEqual(first.result(5), {"message_id": "om_1"})
        self.assertEqual([m[1].splitlines()[0] for m in self.backend.sent], ["second"])

    def test_offer_placed_as_the_claim_times_out_is_not_lost(self):
        timed_out, offered = threading.Event(), threading.Event()

        class LateEvent(threading.Event):
            """Reports a timeout, but only returns once an offer was placed after it."""
            def wait(self, timeout=None):
                timed_out.set()
                offered.wait(10)
                return False

        with self.connector_events(LateEvent):
            claim = self.claim_async()
            self.assertTrue(timed_out.wait(5))
        send = self.send("t1")
        self.wait_until(lambda: self.c.store.outbound_delivery("channel:t1"), "the offer")
        offered.set()
        self.assertEqual(claim.result(5)[1]["offer"]["ref"], "channel:t1")
        self.assertEqual(self.report("t1", message_id="om_1"), 200)
        self.assertEqual(send.result(5), {"message_id": "om_1"})
        self.assertEqual(self.backend.sent, [])

    def test_report_arriving_as_the_wait_times_out_still_counts(self):
        waiting, reported = threading.Event(), threading.Event()

        class LateEvent(threading.Event):
            def wait(self, timeout=None):
                waiting.set()
                reported.wait(10)
                return False

        claim = self.claim_async()
        with self.connector_events(LateEvent):
            send = self.send("t2")
            self.assertTrue(waiting.wait(5))
        claim.result(5)
        self.assertEqual(self.report("t2", message_id="om_2"), 200)
        reported.set()
        self.assertEqual(send.result(5), {"message_id": "om_2"})
        self.assertEqual(self.backend.sent, [])

    def test_restart_after_the_deadline_self_sends_without_a_second_offer(self):
        self.deliver_row("e1", ttl=-10)
        self.claim_async(wait=25)
        self.assertTrue(self.send("e1").result(10)["message_id"])
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("AI 代答", self.backend.sent[0][1])
        # The live claim was left alone: it is still there for another reply.
        self.assertEqual(len(self.c._outbound_waiters), 1)
        self.assertEqual(self.c.store.outbound_delivery("channel:e1")["state"], "closed")
        other = self.send("e2", "other")
        self.wait_until(lambda: self.c.store.outbound_delivery("channel:e2"), "the other offer")
        self.assertEqual(self.report("e2", message_id="om_2"), 200)
        other.result(5)

    def test_restart_before_the_deadline_waits_for_the_original_report(self):
        self.deliver_row("e3", ttl=25)
        claim = self.claim_async()
        first = self.send("e3")
        self.wait_until(lambda: "channel:e3" in self.c._outbound_waits, "the resumed wait")
        # Resuming is exclusive as well: a second call neither waits nor takes the claim.
        self.assert_unknown(self.send("e3").result)
        self.assertEqual(self.report("e3", message_id="om_3"), 200)
        self.assertEqual(first.result(5), {"message_id": "om_3"})
        self.assertEqual(self.c.store.send_result("channel:e3"), "om_3")
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(self.done_reactions(), 1)
        self.assertFalse(claim.done())
        other = self.send("e4", "other")
        self.assertEqual(claim.result(5)[1]["offer"]["body"], "other")
        self.assertEqual(self.report("e4", message_id="om_4"), 200)
        other.result(5)

    def test_restart_after_a_recorded_success_returns_it(self):
        self.deliver_row("e5", ttl=-10)
        self.c.store.settle_outbound_delivery("channel:e5", "succeeded", message_id="om_5")
        self.assertEqual(self.send("e5").result(5), {"message_id": "om_5"})
        self.assertEqual(self.c.store.send_result("channel:e5"), "om_5")
        self.assertEqual(self.backend.sent, [])

    def test_restart_with_a_closed_delivery_and_a_held_claim_is_unknown(self):
        # The earlier process had started its own send, which may have gone out.
        self.deliver_row("e6", ttl=-10)
        self.c.store.settle_outbound_delivery("channel:e6", "closed")
        self.assert_unknown(self.send("e6").result)
        self.assertEqual(self.backend.sent, [])

    def test_retry_after_a_failed_self_send_is_not_offered_again(self):
        claim = self.claim_async()
        send = self.send("f1")
        claim.result(5)
        with mock.patch.object(self.c, "_context_mentions", side_effect=RuntimeError("x")):
            self.assertEqual(self.report("f1", ok=False), 200)
            with self.assertRaises(RpcError) as caught:
                send.result(10)
        self.assertEqual(caught.exception.code, connector_mod.CANNOT_SEND)
        self.assertEqual(self.backend.sent, [])
        self.claim_async()
        self.assertTrue(self.send("f1").result(10)["message_id"])
        self.assertEqual(len(self.c._outbound_waiters), 1)
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("AI 代答", self.backend.sent[0][1])
        other = self.send("f2", "other")
        self.wait_until(lambda: self.c.store.outbound_delivery("channel:f2"), "the other offer")
        self.assertEqual(self.report("f2"), 200)
        other.result(5)

    def test_echo_after_the_deadline_of_a_confirmed_delivery_is_recognized(self):
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 1):
            claim = self.claim_async()
            send = self.send("g1")
            claim.result(5)
            self.assertEqual(self.report("g1", message_id="om_g"), 200)
            send.result(5)
        deadline = self.c.store.outbound_delivery("channel:g1")["deadline"]
        self.wait_until(lambda: time.time() > deadline, "the deadline")
        late = tc.message("late", "direct", 3, sender=ME, text="body")
        self.assertTrue(self.c._is_outgoing(late, pushed=False))
        self.assertTrue(self.c.store.sent_message("late", ME))
        # One delivery stands for one message: the same words written again are the user's own.
        self.assertFalse(self.c._is_outgoing(tc.message("own", "direct", 4, sender=ME, text="body"), pushed=False))

    def test_success_without_an_id_is_replayed_after_the_delivery_is_pruned(self):
        claim = self.claim_async()
        send = self.send("h1")
        claim.result(5)
        self.assertEqual(self.report("h1"), 200)
        self.assertEqual(send.result(5), {"external": True})
        self.deliver_row("h2", ttl=25)
        resumed = self.send("h2")
        self.wait_until(lambda: "channel:h2" in self.c._outbound_waits, "the resumed wait")
        self.assertEqual(self.report("h2"), 200)
        self.assertEqual(resumed.result(5), {"external": True})
        with mock.patch("larkx_persona.store.time.time", return_value=time.time() + 3 * 86400):
            self.c.store.prune(0)
        for ref in ("h1", "h2"):
            self.assertIsNone(self.c.store.outbound_delivery("channel:" + ref))
            self.assertEqual(self.send(ref).result(5), {"external": True})
        self.assertEqual(self.backend.sent, [])

    def test_success_is_kept_when_the_account_signs_out_during_the_wait(self):
        claim = self.claim_async()
        send = self.send("i1")
        claim.result(5)
        self.c.logout({})
        self.assertEqual(self.report("i1", message_id="om_i"), 200)
        self.assertEqual(send.result(5), {"message_id": "om_i"})
        self.assertEqual(self.c.store.send_result("channel:i1"), "om_i")
        self.assertEqual(self.backend.sent, [])

    def test_external_success_still_resets_a_ttl_route(self):
        routes = os.path.join(self.directory.name, "routes.json")
        with open(routes, "w", encoding="utf-8") as f:
            json.dump({"routes": [{"prefix": "/quick", "direct": True, "session_mode": "per_chat_ttl",
                                   "ttl_seconds": 3600, "reset_on_reply": ["expired"]}]}, f)
        os.chmod(routes, 0o600)
        self.c.configure_routes(load_route_config(self.directory.name, "/agent")[0])

        def ask(ident):
            return test_agent.CommandThreadTest.receive(
                self, tc.message(ident, "direct", 1, sender=ME, text="/quick check"))["thread"]

        def answer(ident, text):
            claim = self.claim_async()
            send = self.executor.submit(
                self.c.channel_send, {"ref": ident, "reply_to": ident, "text": text, "kind": "answer"})
            claim.result(5)
            self.assertEqual(self.report(ident, message_id="om_" + ident), 200)
            self.assertEqual(send.result(5), {"message_id": "om_" + ident})

        thread = ask("q1")
        answer("q1", "fine")
        self.assertEqual(ask("q2"), thread)
        answer("q2", "expired")
        self.assertNotEqual(ask("q3"), thread)
        self.assertEqual(self.backend.sent, [])

    def test_claim_report_and_done_reaction(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r1", "reply_to": "request", "text": "answer body",
                                  "kind": "answer"})
        status, offer = claim.result(5)
        self.assertEqual(status, 200)
        self.assertEqual(offer["offer"]["ref"], "channel:r1")
        self.assertEqual(offer["offer"]["body"], "answer body")
        self.assertEqual(offer["offer"]["chat_id"], "direct")
        self.assertEqual(offer["offer"]["message_id"], "request")
        self.assertTrue(offer["offer"]["in_thread"])
        self.assertIn("deadline", offer["offer"])
        self.assertEqual(offer["offer"]["summary"], "/agent hello")
        # No cached open_chat_id means the field is omitted, not fetched.
        self.assertNotIn("open_chat_id", offer["offer"])

        status, data = self.request("POST", "report", {
            "ref": "channel:r1", "ok": True, "message_id": "om_ext", "text": "answer body"})
        self.assertEqual(status, 200, data)
        self.assertEqual(send.result(5), {"message_id": "om_ext"})
        self.assertEqual(self.backend.sent, [])
        self.assertIn(("+", "request", "DONE"), self.backend.reactions)
        # The no-suffix echo is recognized and remembered by id.
        self.assertTrue(self.c._is_outgoing(tc.message("num1", "direct", 2, sender=ME, text="answer body")))
        self.assertTrue(self.c.store.sent_message("num1", ME))

    def test_claim_missing_open_chat_id_can_be_reported_failed(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r2", "reply_to": "request", "text": "body", "kind": "answer"})
        offer = claim.result(5)[1]["offer"]
        self.assertNotIn("open_chat_id", offer)
        status, _ = self.request("POST", "report", {"ref": "channel:r2", "ok": False})
        self.assertEqual(status, 200)
        # Failure falls back to the regular suffix send.
        result = send.result(5)
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("AI 代答", self.backend.sent[0][1])

    def test_no_live_claim_self_sends_with_suffix(self):
        result = self.c.channel_send(
            {"ref": "r3", "reply_to": "request", "text": "body", "kind": "answer"})
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("AI 代答", self.backend.sent[0][1])
        self.assertIsNone(self.c.store.outbound_delivery("channel:r3"))

    def test_timeout_without_report_falls_back(self):
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 0.3):
            claim = self.claim_async(wait=2)
            send = self.executor.submit(
                self.c.channel_send, {"ref": "r4", "reply_to": "request", "text": "body", "kind": "answer"})
            claim.result(5)
            result = send.result(10)
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        # Late report is rejected after fallback.
        status, _ = self.request("POST", "report", {"ref": "channel:r4", "ok": True})
        self.assertIn(status, (404, 409))

    def test_waiting_for_report_does_not_hold_session_lock(self):
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 2):
            claim = self.claim_async()
            send = self.executor.submit(
                self.c.channel_send, {"ref": "r10", "reply_to": "request", "text": "body",
                                      "kind": "answer"})
            claim.result(5)
            # The send thread is blocked on the report; the session lock must still be free.
            self.assertTrue(self.c._session_lock.acquire(timeout=2))
            try:
                incoming = tc.message("incoming", "direct", 2, sender="u_other", text="hello")
                self.c._on_live(incoming)
                self.assertTrue(self.c.store.message("incoming"))
            finally:
                self.c._session_lock.release()
            self.request("POST", "report",
                         {"ref": "channel:r10", "ok": True, "message_id": "om_10"})
            send.result(5)

    def test_trigger_body_is_not_offered(self):
        claim = self.claim_async(wait=1)
        send = self.executor.submit(
            self.c.channel_send,
            {"ref": "r5", "reply_to": "request", "text": "/agent loop", "kind": "answer"})
        result = send.result(5)
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)
        self.assertIn("/agent loop", self.backend.sent[0][1])
        status, offer = claim.result(5)
        self.assertEqual(status, 200)
        self.assertIsNone(offer["offer"])

    def test_top_level_group_answer_is_not_offered(self):
        # An offer cannot say "no quote, no topic", so the owner's explicit placement stays with larkx.
        self.backend.is_thread_chat = lambda chat: False
        self.claim_async()
        for ident, text in (("top", "/agent --direct hello"), ("usual", "/agent hello")):
            test_agent.CommandThreadTest.receive(
                self, tc.message(ident, "team", 1, sender=ME, kind="group", text=text))
        answer = {"text": "body", "kind": "answer"}
        self.assertTrue(self.c.channel_send({"ref": "top", "reply_to": "top", **answer})["message_id"])
        self.assertEqual([m[:3] for m in self.backend.sent], [("team", "body\n\n" + self.c.suffix, None)])
        self.assertIsNone(self.c.store.outbound_delivery("channel:top"))
        # The same claim takes the next ordinary answer in that group.
        usual = self.executor.submit(self.c.channel_send, {"ref": "usual", "reply_to": "usual", **answer})
        self.wait_until(lambda: self.c.store.outbound_delivery("channel:usual"), "the offer")
        self.assertEqual(self.report("usual", message_id="om_u"), 200)
        self.assertEqual(usual.result(5), {"message_id": "om_u"})
        self.assertEqual(len(self.backend.sent), 1)

    def test_multiple_registrants_self_send_and_claim_forbidden(self):
        self.c.set_outbound_contributions({"outbound_sender": [
            {"extension": "a", "item": {"id": "1"}},
            {"extension": "b", "item": {"id": "2"}},
        ]})
        result = self.c.channel_send(
            {"ref": "r6", "reply_to": "request", "text": "body", "kind": "answer"})
        self.assertTrue(result.get("message_id"))
        self.assertEqual(len(self.backend.sent), 1)

    def test_unregistered_and_non_extension_callers_are_rejected(self):
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Device": "extension:other"})[0], 403)
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Role": "full"})[0], 403)
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Role": "answer"})[0], 403)
        self.assertEqual(self.request("GET", "claim?wait=1",
                                       headers={"X-Persona-Device": "device-1"})[0], 403)

    def scan_old_message(self, ident="old", text="body"):
        """An own message with the answer's words from a day before the request, read live and from history."""
        old = tc.message(ident, "direct", 0, sender=ME, text=text, at=time.time() - 86400)
        self.c._on_live(old)
        self.assertFalse(self.c._is_outgoing(old))
        self.assertFalse(self.c._is_outgoing(self.c.store.message(ident), pushed=False))

    def test_an_older_message_with_the_same_words_is_no_delivery(self):
        self.scan_old_message()
        with mock.patch.object(connector_mod, "OUTBOUND_REPORT_WAIT_SECONDS", 1):
            claim = self.claim_async()
            send = self.send("m1")
            claim.result(5)
            self.scan_old_message()
            result = send.result(10)
        self.assertNotEqual(result, {"message_id": "old"})
        self.assertEqual(self.c.store.outbound_delivery("channel:m1")["state"], "closed")
        self.assertEqual([m[1] for m in self.backend.sent], ["body\n\n" + self.c.suffix])
        self.assertEqual(self.done_reactions(), 1)

    def test_the_real_echo_or_report_still_counts_after_an_older_message(self):
        at = self.c.store.message("request")["at"]
        for ref, finish, result in (
                ("m2", lambda: self.c._on_live(tc.message("same-second", "direct", 2, sender=ME, text="body", at=at)),
                 "same-second"),
                ("m3", lambda: self.assertEqual(self.report("m3", message_id="om_3"), 200), "om_3")):
            with self.subTest(ref):
                claim = self.claim_async()
                send = self.send(ref)
                claim.result(5)
                self.scan_old_message()
                finish()
                self.assertEqual(send.result(5), {"message_id": result})
        # The reported delivery still waits for its own echo.
        self.scan_old_message()
        self.assertFalse(self.c.store.outbound_delivery("channel:m3")["matched_at"])
        self.assertTrue(self.c._is_outgoing(tc.message("echo-m3", "direct", 3, sender=ME, text="body"), pushed=False))
        self.assertEqual(self.backend.sent, [])

    def test_an_older_message_does_not_end_a_wait_resumed_after_a_restart(self):
        self.deliver_row("m4", ttl=25)
        send = self.send("m4")
        self.wait_until(lambda: "channel:m4" in self.c._outbound_waits, "the resumed wait")
        self.scan_old_message()
        self.assertEqual(self.report("m4", message_id="om_4"), 200)
        self.assertEqual(send.result(5), {"message_id": "om_4"})
        self.assertEqual(self.backend.sent, [])

    def test_the_echo_of_an_earlier_reply_does_not_confirm_the_next_one(self):
        # Both answers are the same words, and the first one was read after the second request was sent.
        echo = tc.message("echo-1", "direct", 5, sender=ME, text="body")
        for ref in ("m5", "m6"):
            claim = self.claim_async()
            send = self.send(ref)
            claim.result(5)
            self.assertTrue(self.c._is_outgoing(echo, pushed=False))
            if ref == "m6":
                self.assertEqual(self.report(ref, message_id="om_6"), 200)
            self.assertEqual(send.result(5), {"message_id": {"m5": "echo-1", "m6": "om_6"}[ref]})
        self.assertEqual(self.backend.sent, [])

    def test_a_request_without_a_time_counts_from_the_offer(self):
        started = time.time()
        self.c.store._do("UPDATE messages SET at = 0 WHERE id = 'request'")
        claim = self.claim_async()
        send = self.send("m7")
        claim.result(5)
        self.assertGreaterEqual(self.c.store.outbound_delivery("channel:m7")["created_at"], started)
        self.scan_old_message()
        self.assertEqual(self.report("m7", message_id="om_7"), 200)
        self.assertEqual(send.result(5), {"message_id": "om_7"})

    def test_a_malformed_report_gets_a_400_answer(self):
        self.deliver_row("n1", ttl=25)
        for raw in (b"not json", b'{"ref": ', b"\xff\xfe", b"[]", b""):
            with self.subTest(raw):
                conn = http.client.HTTPConnection("local", timeout=10)
                conn.sock = socket.socket(socket.AF_UNIX)
                self.addCleanup(conn.sock.close)
                conn.sock.connect(self.sock_path)
                conn.request("POST", SENDER_PREFIX + "report", raw,
                             {"X-Persona-Role": "extension", "X-Persona-Device": DEVICE})
                res = conn.getresponse()
                self.assertEqual((res.status, json.loads(res.read())), (400, {"code": "invalid_params"}))
        self.assertEqual(self.c.store.outbound_delivery("channel:n1")["state"], "offered")

    def test_only_an_open_offer_accepts_a_report(self):
        for ref, ok in (("k1", True), ("k2", False)):
            claim = self.claim_async()
            send = self.send(ref)
            claim.result(5)
            self.assertEqual(self.report(ref, ok=ok, message_id="om_first"), 200)
            send.result(5)
            self.assertEqual(self.report(ref, message_id="om_second"), 404)
        self.assertEqual(self.c.store.send_result("channel:k1"), "om_first")
        # Past its deadline an offer is over even before the hub's retry closes it.
        self.deliver_row("k3", ttl=-10)
        self.assertEqual(self.report("k3", message_id="om_late"), 409)
        self.assertEqual(self.c.store.outbound_delivery("channel:k3")["state"], "offered")

    def test_report_unknown_ref_is_404(self):
        status, _ = self.request("POST", "report", {"ref": "channel:nope", "ok": True})
        self.assertEqual(status, 404)

    def test_change_event_replaces_registrations(self):
        self.plugin.handle_event("extension.contributions_changed", {
            "contributions_to_me": {"outbound_sender": [{"extension": "later", "item": {"id": "x"}}]}})
        self.assertEqual(self.c.outbound_sender_ids(), ["later"])
        status, _ = self.request("GET", "claim?wait=1",
                                headers={"X-Persona-Device": DEVICE})
        self.assertEqual(status, 403)
        status, _ = self.request("GET", "claim?wait=1",
                                headers={"X-Persona-Device": "extension:later"})
        self.assertEqual(status, 200)

    def test_rich_text_echo_before_a_report_counts_as_success(self):
        claim = self.claim_async()
        send = self.send("r12", "**Result**: v1.2 (beta)\n\n- done")
        claim.result(5)
        handed = len(self.hub.received)
        echo = post_echo("echo1", "direct", (P, None, (BOLD, "Result"), (T, ": v1.2 (beta)")),
                         (UL, None, (LI, None, (T, "done"))), title="Reply")
        self.c._on_live(echo)
        # The sender never reports: the read-back alone completes the wait.
        self.assertEqual(send.result(5), {"message_id": "echo1"})
        self.assertEqual(self.report("r12", message_id="om_late"), 404)
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(self.done_reactions(), 1)
        # The same message read again, as catch-up does, still starts nothing.
        self.assertTrue(self.c._is_outgoing(echo, pushed=False))
        self.assertIsNone(self.c._agent_request(echo, ME))
        self.assertEqual(len(self.hub.received), handed)

    def test_retry_after_external_success_does_not_send_or_react_again(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r9", "reply_to": "request", "text": "body", "kind": "answer"})
        claim.result(5)
        self.request("POST", "report",
                     {"ref": "channel:r9", "ok": True, "message_id": "om_9"})
        self.assertEqual(send.result(5), {"message_id": "om_9"})
        self.assertEqual(len([r for r in self.backend.reactions
                               if r[1] == "request" and r[2] == "DONE"]), 1)
        # Same ref again replays the stored id without a second send or reaction.
        self.assertEqual(self.c.channel_send(
            {"ref": "r9", "reply_to": "request", "text": "body", "kind": "answer"}),
            {"message_id": "om_9"})
        self.assertEqual(self.backend.sent, [])
        self.assertEqual(len([r for r in self.backend.reactions
                              if r[1] == "request" and r[2] == "DONE"]), 1)

    def test_retry_without_reported_id_returns_success_without_message_id(self):
        claim = self.claim_async()
        send = self.executor.submit(
            self.c.channel_send, {"ref": "r11", "reply_to": "request", "text": "body",
                                  "kind": "answer"})
        claim.result(5)
        self.request("POST", "report",
                     {"ref": "channel:r11", "ok": True})
        self.assertEqual(send.result(5), {"external": True})
        self.assertEqual(self.c.channel_send(
            {"ref": "r11", "reply_to": "request", "text": "body", "kind": "answer"}),
            {"external": True})
        self.assertEqual(self.backend.sent, [])


class PeerFlowTest(unittest.TestCase):
    """The real stdio Peer delivers initialize and the contributions event, not direct handle calls."""

    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.sock_path = os.path.join(self.directory.name, "api")
        self.backend = FixtureBackend()
        self.plugin = Plugin(
            {"id": "larkx", "version": "0", "contributes": {}}, lambda *_: self.backend)
        host, plugin_sock = socket.socketpair()
        self.host = host
        host.settimeout(10)
        self.peer = Peer(plugin_sock.makefile("r"), plugin_sock.makefile("w"),
                         self.plugin.handle, self.plugin.handle_event)
        self.peer_thread = threading.Thread(target=self.peer.serve, daemon=True)
        self.peer_thread.start()
        self.server = None

    def tearDown(self):
        try:
            if self.server:
                self.server.shutdown()
                self.server.server_close()
        finally:
            self.host.close()

    def write(self, payload):
        self.host.sendall((json.dumps(payload) + "\n").encode())

    def read(self):
        line = b""
        while not line.endswith(b"\n"):
            chunk = self.host.recv(4096)
            if not chunk:
                raise AssertionError("peer closed")
            line += chunk
        return json.loads(line.decode())

    def initialize(self, contributions):
        self.write({"id": 1, "method": "initialize", "params": {
            "protocol": 1, "extension": {"data_dir": self.directory.name}, "config": {},
            "contributions_to_me": contributions}})
        response = self.read()
        self.assertEqual(response["id"], 1)
        self.assertIn("result", response)
        return self.plugin.connector

    def test_event_and_full_claim_report_echo_flow(self):
        c = self.initialize({"outbound_sender": [{"extension": "first-sender", "item": {"id": "1"}}]})
        self.assertEqual(c.outbound_sender_ids(), ["first-sender"])
        # The hub Notify frame has event/params and no method or id: the Peer must dispatch it.
        self.write({"event": "extension.contributions_changed", "params": {
            "contributions_to_me": {"outbound_sender": [
                {"extension": SENDER, "item": {"id": "default"}}]}}})
        deadline = time.time() + 5
        while time.time() < deadline and c.outbound_sender_ids() != [SENDER]:
            time.sleep(0.01)
        self.assertEqual(c.outbound_sender_ids(), [SENDER])

        c._begin({"id": ME, "name": "Test"})
        request = tc.message("request", "direct", 1, sender=ME, text="/agent hello")
        c.store.add_message(request, "我", True)

        self.server = start(SimpleNamespace(connector=c), self.sock_path)
        claim_holder = {}

        def claim():
            conn = http.client.HTTPConnection("local", timeout=30)
            conn.sock = socket.socket(socket.AF_UNIX)
            conn.sock.connect(self.sock_path)
            conn.request("GET", SENDER_PREFIX + "claim?wait=25",
                         headers={"X-Persona-Role": "extension", "X-Persona-Device": DEVICE})
            res = conn.getresponse()
            claim_holder["offer"] = json.loads(res.read())["offer"]

        claim_thread = threading.Thread(target=claim, daemon=True)
        claim_thread.start()
        deadline = time.time() + 5
        while time.time() < deadline and not c._outbound_waiters:
            time.sleep(0.01)

        self.write({"id": 2, "method": "channel.send", "params": {
            "ref": "r1", "reply_to": "request", "text": "answer body", "kind": "answer"}})
        deadline = time.time() + 5
        while time.time() < deadline and "offer" not in claim_holder:
            time.sleep(0.01)
        self.assertIsNotNone(claim_holder.get("offer"))
        self.assertEqual(claim_holder["offer"]["body"], "answer body")

        conn = http.client.HTTPConnection("local", timeout=10)
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.connect(self.sock_path)
        conn.request("POST", SENDER_PREFIX + "report",
                     json.dumps({"ref": "channel:r1", "ok": True, "message_id": "om_1"}).encode(),
                     {"X-Persona-Role": "extension", "X-Persona-Device": DEVICE,
                      "Content-Type": "application/json"})
        res = conn.getresponse()
        self.assertEqual(res.status, 200, res.read())
        response = self.read()
        self.assertEqual(response["id"], 2)
        self.assertEqual(response["result"], {"message_id": "om_1"})

        # The unsuffixed echo must not start another agent turn and the done reaction is sent once.
        echo = post_echo("echo1", "direct", (P, None, (T, "answer body")))
        c._on_live(echo)
        self.assertTrue(c.store.sent_message("echo1", ME))
        self.assertIsNone(c._agent_request(echo, ME))
        done = [r for r in self.backend.reactions if r[1] == "request" and r[2] == "DONE"]
        self.assertEqual(len(done), 1)

    def test_the_last_of_two_registration_changes_wins(self):
        c = self.initialize({})
        real, applied = c.set_outbound_contributions, threading.Event()

        def slow_first(contributions):
            if contributions["outbound_sender"][0]["extension"] == "first":
                applied.wait(0.5)  # The second change overtakes this one unless events run in order.
            real(contributions)
            applied.set()

        with mock.patch.object(c, "set_outbound_contributions", side_effect=slow_first) as changes:
            for name in ("first", "second"):
                self.write({"event": "extension.contributions_changed", "params": {
                    "contributions_to_me": {"outbound_sender": [{"extension": name, "item": {"id": "1"}}]}}})
            # Events run on the reader, so the answer to a later request follows both.
            self.write({"id": 3, "method": "ping", "params": {}})
            self.assertEqual(self.read(), {"id": 3, "result": {}})
            self.assertEqual(changes.call_count, 2)
        self.assertEqual(c.outbound_sender_ids(), ["second"])

    def test_a_failing_event_is_logged_by_type_and_the_reader_goes_on(self):
        self.initialize({})
        log = io.StringIO()
        with contextlib.redirect_stderr(log), mock.patch.object(
                self.plugin.connector, "set_outbound_contributions", side_effect=ValueError("private detail")):
            self.write({"event": "extension.contributions_changed", "params": {}})
            self.write({"id": 4, "method": "ping", "params": {}})
            self.assertEqual(self.read()["id"], 4)
        self.assertIn("ValueError", log.getvalue())
        self.assertNotIn("private detail", log.getvalue())


if __name__ == "__main__":
    unittest.main()
