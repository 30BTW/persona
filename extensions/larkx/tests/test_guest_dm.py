"""Allowlisted non-owner DM triggers and their destination-bound text answers.

All ids and messages here are synthetic. Run from extensions/larkx:
python3 -I -B -m unittest discover -s tests
"""
import os
import sqlite3
import sys
import tempfile
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_agent
from test_connector import ME, Backend, message

from larkx_persona.guest_rules import GuestRules
from larkx_persona.connector import AGENT_EMPTY, AGENT_PREFIX, AGENT_SUFFIX, AGENT_SUFFIX_MOST, Connector, HOOK_KEY
from larkx_persona.store import Store
from larkx_persona.wire import RpcError

GUEST = "u_guest"
OTHER = "u_other"
CHAT = "c_guest_dm"
OTHER_CHAT = "c_other_dm"
OWNER_LABEL = "@OwnerExample"


def guest_message(mid="g1", text="/agent help", **kwargs):
    kwargs.setdefault("sender", GUEST)
    kwargs.setdefault("kind", "dm")
    return message(mid, kwargs.pop("chat", CHAT), kwargs.pop("position", 1), text=text, **kwargs)


def owner_mention(mid="g2", text=OWNER_LABEL + " please help"):
    m = guest_message(mid, text)
    start = text.index(OWNER_LABEL)
    m["mentions"] = [{"id": ME, "start": start, "end": start + len(OWNER_LABEL), "label": OWNER_LABEL}]
    return m


class GuestDMTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.db_path = os.path.join(self.dir.name, "x.db")
        self.backend = Backend()
        self.hub = test_agent.ChannelHub()
        self.store = Store(self.db_path)
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.c.guest_rules = GuestRules({"guest_dm_mode": "all_confirm"})
        self.c.guest_dm_enabled = True
        self.c.guest_dm_allowed_senders = frozenset((GUEST,))
        self.addCleanup(self.c.close)

    def allow_chats(self, *chats):
        self.c.guest_dm_allowed_chats = frozenset(chats)

    def handed(self):
        self.assertTrue(self.hub.got.wait(2), "nothing was handed to the hub")
        message = self.hub.received[-1]["message"]
        if message.get("owner") is False:
            deadline = time.time() + 2
            while self.store.guest_request(message["id"]) is None and time.time() < deadline:
                time.sleep(0.01)
            self.assertIsNotNone(self.store.guest_request(message["id"]))
        return message

    def nothing_handed(self):
        time.sleep(0.1)
        self.assertEqual(self.hub.received, [])

    def answer(self, ref="r1", **changes):
        p = {"ref": ref, "text": "answer", "kind": "answer", "reply_to": "g1"}
        p.update(changes)
        return self.c.channel_send(p)

    def progress_request(self, m=None):
        self.c.guest_dm_progress = True
        self.c._on_live(m or guest_message())
        result = self.handed()
        # The handover worker registers the message and starts its reaction under the same session lock.
        with self.c._session_lock:
            return result

    def test_progress_off_by_default(self):
        self.c._on_live(guest_message())
        self.assertEqual(self.handed()["guest"]["version"], 1)
        self.answer(ref="larkxdm:g1")
        self.assertEqual(self.backend.reactions, [])

    def test_progress_waits_for_admission_and_requires_final_delivery(self):
        self.c.auto_react_enabled = True
        receive = self.hub.call
        before = []

        def check(method, params):
            before.append(list(self.backend.reactions))
            return receive(method, params)

        self.hub.call = check
        request = self.progress_request()
        self.assertEqual(before, [[]])
        self.assertEqual(request["guest"]["version"], 2)
        self.assertEqual(self.backend.reactions, [("+", "g1", "OnIt")])
        self.c._on_live(guest_message())
        self.answer(ref="larkxdm:g1")
        self.answer(ref="larkxdm:g1")
        self.assertEqual(self.backend.reactions, [("+", "g1", "OnIt"), ("-", "g1", "OnIt"), ("+", "g1", "DONE")])
        self.assertEqual(len(self.backend.sent_calls), 1)

    def test_progress_hold_then_approval(self):
        self.progress_request()
        self.answer(ref="larkxdm-hold:g1")
        self.answer(ref="larkxdm-hold:g1")
        self.assertEqual(self.backend.reactions, [("+", "g1", "OnIt"), ("-", "g1", "OnIt")])
        self.answer(ref="larkxdm:g1")
        self.assertEqual(self.backend.reactions[-1], ("+", "g1", "DONE"))
        self.assertEqual(len(self.backend.reactions), 3)

    def test_progress_no_receipt_after_refusal(self):
        self.c.guest_dm_progress = self.c.auto_react_enabled = True
        with mock.patch.object(self.hub, "call", side_effect=RpcError("not_admitted", "guest_topic_ignored")):
            self.c.on_message(guest_message())
            self.assertFalse(self.c._hand_over_guest(guest_message(), {"guest": {"version": 2, "trigger": "agent"}}))
        self.assertIsNone(self.store.guest_request("g1"))
        self.assertEqual(self.backend.reactions, [])

    def test_progress_skips_shadow_and_non_commands(self):
        self.c.guest_rules = GuestRules({"guest_dm_mode": "shadow"})
        self.progress_request()
        self.c.guest_rules = GuestRules({"guest_dm_mode": "auto"})
        self.c.guest_dm_plain = True
        self.c._on_live(guest_message("g3", text="an ordinary message"))
        self.c._on_live(owner_mention("g4"))
        self.c.on_message(guest_message("history"))
        self.assertEqual(self.backend.reactions, [])

    def test_progress_ignores_failed_delivery_and_does_not_mask_error(self):
        self.progress_request()
        with mock.patch.object(self.c, "_channel_out", side_effect=RpcError("failed")):
            with self.assertRaisesRegex(RpcError, "failed"):
                self.answer(ref="larkxdm:g1")
        self.assertEqual(self.backend.reactions, [("+", "g1", "OnIt"), ("-", "g1", "OnIt")])

    def test_progress_suppressed_answer_not_done(self):
        self.seed_quote_chain()
        self.progress_request(self.quoted_guest("g1"))
        self.c.on_message(message("human", CHAT, 1421, sender=ME, text="Answered", root="q_root", parent="g1"))
        self.assertTrue(self.answer(ref="larkxdm:g1")["suppressed"])
        self.assertEqual(self.backend.reactions, [("+", "g1", "OnIt"), ("-", "g1", "OnIt")])

    def test_progress_expiry_does_not_finish_or_cross_logins(self):
        self.progress_request()
        self.c._end_guest_progress("g1")
        self.assertEqual(self.backend.reactions, [("+", "g1", "OnIt"), ("-", "g1", "OnIt")])
        self.c._account_gen += 1
        self.c._end_guest_progress("g1", True)
        self.assertEqual(len(self.backend.reactions), 2)

    def test_progress_does_not_take_over_paced_guest(self):
        from larkx_persona.guest_pace import GuestPace

        pace = GuestPace(self.c, 30)
        self.progress_request()
        self.assertEqual(pace._by_owner("g1", ["OnIt", "OK"]), ["OK"])
        self.answer(ref="larkxdm:g1")
        self.assertEqual(pace._by_owner("g1", ["DONE"]), [])
        self.assertEqual(pace._by_owner("other", ["DONE"]), ["DONE"])

    def test_progress_logout_cancels_timers_and_fences_old_expiry(self):
        self.c.guest_rules = GuestRules({
            "guest_dm_mode": "all_confirm", "guest_sender_rules": [{"sender_id": GUEST, "mode": "auto"}],
        })
        self.assertEqual(self.progress_request()["guest"]["version"], 3)
        timer = self.c._guest_pending["g1"][2]
        self.c.logout({})
        self.assertTrue(timer.finished.is_set())
        self.assertFalse(self.c._guest_pending)
        self.assertFalse(self.c._guest_markers)
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        with self.c._session_lock:
            self.c._start_guest_progress("g1", ME, self.c._account_gen)
        timer.function(*timer.args, **timer.kwargs)
        self.assertIn("g1", self.c._guest_pending)
        self.assertEqual(self.backend.reactions, [("+", "g1", "OnIt")] * 2)

    @mock.patch("larkx_persona.connector.GUEST_PROGRESS_LIMIT", 1)
    def test_progress_limit_preserves_live_cleanup_and_does_not_gate_replies(self):
        self.progress_request()
        with self.c._session_lock:
            self.c._start_guest_progress("busy", ME, self.c._account_gen)
        self.assertEqual(list(self.c._guest_pending), ["g1"])
        self.answer(ref="larkxdm-hold:g1")
        with self.c._session_lock:
            self.c._start_guest_progress("new", ME, self.c._account_gen)
        self.assertEqual(list(self.c._guest_pending), ["new"])
        self.assertTrue(self.answer(ref="larkxdm:g1")["message_id"])
        self.assertEqual(self.backend.reactions, [("+", "g1", "OnIt"), ("-", "g1", "OnIt"), ("+", "new", "OnIt")])

    def test_progress_respects_excluded_chats(self):
        self.c.inbox_exclude_chats = frozenset([CHAT])
        self.progress_request()
        self.answer(ref="larkxdm:g1")
        self.assertEqual(self.backend.reactions, [])

    def test_progress_targets_original_message_not_topic_root(self):
        self.progress_request(guest_message(in_topic=True, root="topic", position=-1))
        self.answer(ref="larkxdm:g1")
        self.assertEqual(self.backend.sent_calls[-1]["root"], "topic")
        self.assertEqual(self.backend.reactions, [("+", "g1", "OnIt"), ("-", "g1", "OnIt"), ("+", "g1", "DONE")])

    def test_progress_backend_error_keeps_the_reply(self):
        self.backend.react_error = OSError("no reactions")
        self.progress_request()
        self.assertTrue(self.answer(ref="larkxdm:g1")["message_id"])
        self.assertEqual(len(self.backend.sent_calls), 1)
        self.assertEqual(self.backend.reactions, [])
        self.assertNotIn("g1", self.c._guest_markers)

    def test_personal_scope_and_group_intersection(self):
        self.c.guest_dm_allowed_senders = {GUEST, OTHER, "third"}
        self.c.guest_rules = GuestRules({
            "guest_dm_mode": "all_confirm",
            "guest_sender_rules": [
                {"sender_id": GUEST, "dm_plain": "true", "mode": "auto",
                 "group_scope": "all_except", "excluded_groups": "private, restricted"},
                {"sender_id": OTHER, "group_scope": "off", "dm_plain": False}],
            "guest_group_rules": [
                {"chat_id": CHAT, "allowed_senders": [GUEST, OTHER], "mode": "shadow"},
                {"chat_id": "other", "allowed_senders": OTHER},
                {"chat_id": "closed", "mode": "off"}]})
        group = dict(owner_mention(), chat_kind="group")
        plain = guest_message(text="Question?")
        for sender in (OTHER, "third", "outsider"):
            self.assertIsNone(self.c._guest_request(dict(group, sender=sender), ME))
            self.assertIsNone(self.c._guest_request(dict(plain, sender=sender), ME))
        self.assertEqual(self.c._guest_request(plain, ME)[0], "plain")
        self.assertEqual(self.c._guest_request(dict(group, chat="new"), ME)[0], "mention")
        self.assertEqual(self.c.guest_rules.mode_for(GUEST, CHAT, True), "shadow")
        self.assertEqual(self.c.guest_rules.mode_for(GUEST, CHAT, False), "auto")
        for chat in ("private", "restricted", "other", "closed"):
            self.assertIsNone(self.c._guest_request(dict(group, chat=chat), ME))
        self.c.guest_excluded_groups = {"new"}
        self.assertIsNone(self.c._guest_request(dict(group, chat="new"), ME))
        self.c.guest_dm_plain = True
        self.assertIsNone(self.c._guest_request(dict(plain, sender=OTHER), ME))
        self.c._on_live(group)
        self.assertEqual(self.handed()["guest"]["version"], 3)

    def test_personal_restrictions_fail_closed(self):
        self.c.guest_group_scope = "all_except"
        group = dict(owner_mention(), chat_kind="group")
        for fields in ({"group_scope": "off"}, {"mode": "off"}, {"mode": "bad"},
                       {"group_scope": "allowlist", "groups": "another"},
                       {"excluded_groups": "one,,two"}, {"dm_plain": None}, {"typo": "off"}):
            self.c.guest_rules = GuestRules({"guest_dm_mode": "auto",
                                             "guest_sender_rules": [dict(fields, sender_id=GUEST)]})
            self.assertTrue(self.c._guarded_guest(group))
            self.assertIsNone(self.c._guest_request(group, ME))
        rule = {"sender_id": GUEST, "mode": "auto"}
        for mode, rows in (("off", [rule]), ("auto", [rule, rule])):
            self.c.guest_rules = GuestRules({"guest_dm_mode": mode, "guest_sender_rules": rows})
            self.assertIsNone(self.c._guest_request(group, ME))

    def test_plain_is_opt_in_and_never_reacts_before_admission(self):
        m = guest_message(text="When is the next class?")
        self.assertIsNone(self.c._guest_request(m, ME))
        self.c.guest_dm_plain = True
        with mock.patch.object(self.c, "_maybe_auto_react") as react:
            self.c._on_live(m)
            react.assert_not_called()
        got = self.handed()
        self.assertEqual(got["guest"]["trigger"], "plain")
        self.assertEqual(got["guest"]["version"], 2)
        self.assertEqual(got["text"], m["text"])

    def test_group_topic_mention_beats_trusted_and_replies_at_positive_position(self):
        from larkx_persona.agent_trusted import normalize_agent_trusted_rules
        self.c.trusted_rules = normalize_agent_trusted_rules(
            [{"sender_id": GUEST, "scope": "group", "allow_mention": True}], suffix=self.c.suffix)
        self.c.guest_groups = {CHAT}
        m = dict(owner_mention("g1"), chat_kind="group", in_topic=True, root="topic", position=2)
        self.c._on_live(m)
        got = self.handed()
        self.assertEqual((got["topic_root"], got["chat_kind"], got["guest"]["trigger"]),
                         ("topic", "group", "mention"))
        self.assertFalse(got["owner"])
        self.assertIsNone(self.store.trusted_request("g1"))
        self.answer()
        sent = self.backend.sent_calls[-1]
        self.assertEqual((sent["chat"], sent["root"], sent["reply_in_thread"]), (CHAT, "topic", True))

    def test_group_scope_and_structured_mentions(self):
        m = dict(owner_mention("g1"), chat_kind="group")
        self.assertIsNone(self.c._guest_request(m, ME))
        self.c.guest_group_scope = "all_except"
        self.c.guest_excluded_groups = {CHAT}
        self.assertIsNone(self.c._guest_request(m, ME))
        self.c.guest_excluded_groups = {OTHER_CHAT}
        for changes in ({"sender": OTHER}, {"mentions": []}, {"at_all": True}, {"sender_type": "bot"},
                        {"chat_kind_unknown": True}, {"in_topic": True}, {"recalled": True},
                        {"mentions": [{"id": "all"}]}, {"text": "/agent help", "mentions": []}):
            self.assertIsNone(self.c._guest_request(dict(m, **changes), ME), changes)
        self.c._on_live(m)
        self.assertEqual(self.handed()["topic_root"], "g1")
        self.answer()
        self.assertEqual(self.backend.sent_calls[-1]["root"], "g1")
        self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])

    def test_gate_ignore_does_not_retry_register_or_send(self):
        with mock.patch.object(self.hub, "call", side_effect=RpcError("topic_miss", "guest_topic_ignored")) as call:
            self.c._hand_over_guest(guest_message(), {})
            call.assert_called_once()
        self.assertIsNone(self.store.guest_request("g1"))
        self.assertEqual(self.backend.sent_calls, [])

    def test_default_off_and_empty_sender_list_do_not_report(self):
        self.c.guest_dm_enabled = False
        self.c._on_live(guest_message())
        self.nothing_handed()
        self.c.guest_dm_enabled = True
        self.c.guest_dm_allowed_senders = frozenset()
        self.c._on_live(guest_message("g2"))
        self.nothing_handed()

    def test_non_allowlisted_sender_and_chat_do_not_report(self):
        self.c._on_live(guest_message(sender=OTHER))
        self.allow_chats(OTHER_CHAT)
        self.c._on_live(guest_message("g2"))
        self.nothing_handed()

    def test_agent_dm_has_exact_guest_identity_and_no_owner_context(self):
        self.c.on_message(message("owner_1", CHAT, 0, sender=ME, text="private owner context"))
        self.c._on_live(guest_message(text="/agent please summarize"))
        got = self.handed()
        self.assertEqual(set(got), {"id", "text", "chat_id", "chat_kind", "owner", "guest"})
        self.assertEqual(got["id"], "g1")
        self.assertEqual(got["text"], "please summarize")
        self.assertEqual(got["chat_id"], CHAT)
        self.assertEqual(got["chat_kind"], "direct")
        self.assertIs(got["owner"], False)
        self.assertEqual(got["guest"], {"version": 1, "sender_id": GUEST, "chat_id": CHAT,
                                        "trigger": "agent", "request_id": "g1"})
        for key in ("thread", "topic", "topic_id", "root", "parent", "forward", "quote", "context",
                    "images", "files", "_agent_context"):
            self.assertNotIn(key, got)
        self.assertEqual(self.store.guest_request("g1")["chat"], CHAT)

    def test_image_bearing_post_is_reported_without_downloading_or_attaching_images(self):
        downloads = []
        self.backend.download = lambda *args: downloads.append(args) or ("image/png", b"png")
        m = guest_message(text="[富文本] \n/agent look\n[图片]", msg_type="POST",
                          media=[{"kind": "image", "key": "synthetic-image"}])
        self.c._on_live(m)
        got = self.handed()
        self.assertNotIn("images", got)
        self.assertEqual(downloads, [])

    def test_real_owner_mention_reports_mention_trigger_and_removes_span(self):
        self.c._on_live(owner_mention())
        got = self.handed()
        self.assertEqual(got["text"], "please help")
        self.assertEqual(got["guest"]["trigger"], "mention")
        self.assertEqual(got["guest"]["request_id"], "g2")

    def test_empty_agent_and_mention_use_the_owner_empty_request_text(self):
        self.c._on_live(guest_message(text="/agent"))
        self.assertEqual(self.handed()["text"], AGENT_EMPTY % AGENT_PREFIX)
        self.hub.received.clear()
        self.hub.got.clear()
        self.c._on_live(owner_mention("g2", OWNER_LABEL))
        self.assertEqual(self.handed()["text"], AGENT_EMPTY % AGENT_PREFIX)

    def seed_quote_chain(self, root="q_root", parent="q_parent", chat=CHAT):
        """A quoted main-stream message and its root in the same DM, as kept by on_message."""
        self.c.on_message(message(root, chat, 1413, sender=ME, text="old root message"))
        self.c.on_message(message(parent, chat, 1414, sender=ME, root=root, parent=root, text="old answer"))

    def _fake_mention(self, mid):
        m = self.quoted_guest(mid, "@" + OWNER_LABEL + " hi")
        label = "@" + OWNER_LABEL
        m["mentions"] = [{"id": "u_someone", "start": 0, "end": len(label), "label": label}]
        return m

    def quoted_guest(self, mid="g1", text="/agent follow up", **kwargs):
        kwargs.setdefault("position", 1420)
        kwargs.setdefault("root", "q_root")
        kwargs.setdefault("parent", "q_parent")
        kwargs.setdefault("in_topic", False)
        return guest_message(mid, text, **kwargs)

    def test_plain_mode_keeps_verified_quotes_explicit_and_group_quotes_closed(self):
        self.c.guest_dm_plain = True
        self.c.guest_groups = {CHAT}
        self.seed_quote_chain()
        self.assertIsNone(self.c._guest_request(self.quoted_guest(text="ordinary quote"), ME))
        self.assertIsNone(self.c._guest_request(self.quoted_guest(root="missing"), ME))
        mention = dict(owner_mention("quoted"), root="q_root", parent="q_parent", position=1420)
        self.assertIsNone(self.c._guest_request(dict(mention, chat_kind="group"), ME))
        self.c._on_live(mention)
        got = self.handed()
        self.assertEqual(got["guest"]["trigger"], "mention")
        self.assertEqual(got["guest"]["version"], 2)
        self.assertNotIn("topic_root", got)

    def test_guest_dm_main_stream_quote_mention(self):
        self.seed_quote_chain()
        m = owner_mention("g1", OWNER_LABEL + " what does it say?")
        m.update(position=1420, root="q_root", parent="q_parent", in_topic=False)
        self.c._on_live(m)
        got = self.handed()
        self.assertEqual(got["guest"]["trigger"], "mention")
        self.assertEqual(got["guest"]["request_id"], "g1")
        self.answer(reply_to="g1")
        sent = self.backend.sent_calls[-1]
        self.assertEqual(sent["chat"], CHAT)
        self.assertEqual(sent["root"], "g1")
        self.assertFalse(sent["reply_in_thread"])

    def test_guest_dm_main_stream_quote_agent_prefix(self):
        self.seed_quote_chain()
        self.c._on_live(self.quoted_guest("g1", "/agent follow up"))
        got = self.handed()
        self.assertEqual(got["text"], "follow up")
        self.assertEqual(got["guest"]["trigger"], "agent")
        self.answer(reply_to="g1")
        sent = self.backend.sent_calls[-1]
        self.assertEqual(sent["root"], "g1")
        self.assertFalse(sent["reply_in_thread"])

    def test_guest_dm_quote_requires_verified_scope(self):
        self.seed_quote_chain()
        self.c.on_message(message("q_other", OTHER_CHAT, 9, sender=ME, text="other chat"))
        cases = [
            ("plain_quote", self.quoted_guest("g_plain", "just quoting")),
            ("fake_mention", self._fake_mention("g_fake")),
            ("cross_chat", self.quoted_guest("g_cross", root="q_other", parent="q_other")),
            ("missing_chain", self.quoted_guest("g_missing", root="q_gone", parent="q_gone")),
            ("other_sender", self.quoted_guest("g_other", sender=OTHER)),
            ("group_quote", self.quoted_guest("g_group", kind="group")),
            ("stale_quote", self.quoted_guest("g_old", at=time.time() - 3600)),
            ("topic_flag", self.quoted_guest("g_topic", in_topic=True)),
            ("self_root", self.quoted_guest("g_self", root="g_self", parent="g_self")),
        ]
        for name, m in cases:
            with self.subTest(name=name):
                self.c._on_live(m)
        self.nothing_handed()
        for _, m in cases:
            self.assertIsNone(self.store.guest_request(m["id"]))

    def test_guest_dm_quote_not_handed_over_when_newer_human_reply_already_stored(self):
        # Out-of-order delivery: the owner's reply in the same chain is already in the store when the request arrives.
        self.seed_quote_chain()
        self.c.on_message(message("h1", CHAT, 1421, sender=ME, text="I already answered",
                                  root="q_root", parent="q_parent"))
        self.c._on_live(self.quoted_guest("g1", position=1420))
        self.nothing_handed()
        self.assertIsNone(self.store.guest_request("g1"))

    def test_guest_reply_yields_to_newer_human_reply_in_same_chain(self):
        self.seed_quote_chain()
        self.c._on_live(self.quoted_guest("g1"))
        self.handed()
        # The owner answers manually in the same quote chain while the guest turn is running.
        self.c.on_message(message("h1", CHAT, 1421, sender=ME, text="I already answered this",
                                  root="q_root", parent="g1"))
        out = self.answer(reply_to="g1")
        self.assertEqual(out, {"suppressed": True})
        self.assertEqual(self.backend.sent_calls, [])

    def test_guest_reply_still_sends_for_other_chain_old_reply_and_own_echo(self):
        self.seed_quote_chain()
        # A manual reply on a different Feishu root does not suppress this request.
        self.c._on_live(self.quoted_guest("g1"))
        self.handed()
        self.c.on_message(message("h_other", CHAT, 1421, sender=ME, text="other thread",
                                 root="other_root", parent="other_root"))
        self.assertEqual(self.answer(reply_to="g1"), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent_calls), 1)

        # A manual reply older than the request (previous round on the old root) is not a newer answer.
        self.hub.received.clear()
        self.hub.got.clear()
        self.c._on_live(self.quoted_guest("g2", position=1430))
        self.handed()
        self.c.on_message(message("h_old", CHAT, 1412, sender=ME, text="previous round",
                                  root="q_root", parent="q_parent"))
        self.assertEqual(self.answer(ref="r2", reply_to="g2"), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent_calls), 2)

        # Persona's own send echo in the same chain is not a manual reply.
        self.hub.received.clear()
        self.hub.got.clear()
        self.c._on_live(self.quoted_guest("g3", position=1440))
        self.handed()
        self.c.on_message(message("echo1", CHAT, 1441, sender=ME,
                                 text="answer\n\n" + self.c.guest_suffix, root="g3", parent="g3"))
        self.assertEqual(self.answer(ref="r3", reply_to="g3"), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent_calls), 3)

    def test_group_history_old_topic_quote_and_plain_messages_do_not_report(self):
        topic = {"position": -3, "root": "topic_root", "parent": "topic_root", "in_topic": True}
        cases = [
            guest_message("g_group", kind="group"),
            guest_message("g_group_topic", kind="group", **topic),
            guest_message("g_old", at=time.time() - 3600),
            guest_message("g_old_topic", at=time.time() - 3600, **topic),
            guest_message("g_root", root="g_root"),
            guest_message("g_parent", parent="g_parent"),
            guest_message("g_quote", position=952, root="quoted_root", parent="quoted_root"),
            guest_message("g_topic", in_topic=True),
            guest_message("g_negative", position=-2),
            guest_message("g_topic_missing_root", position=-3, in_topic=True),
            guest_message("g_topic_self_root", position=-3, root="g_topic_self_root", in_topic=True),
            dict(guest_message("g_topic_id"), topic_id="g_topic_root"),
            guest_message("g_plain", text="hello"),
            guest_message("g_ai", text="/agent done\n\n" + AGENT_SUFFIX),
            guest_message("g_image", msg_type="IMAGE"),
        ]
        for m in cases:
            with self.subTest(mid=m["id"]):
                self.c._on_live(m)
        historical = guest_message("g_history", text="/agent fetched")
        self.c.on_message(historical)
        self.nothing_handed()
        self.assertIsNone(self.store.guest_request("g_history"))
        with self.assertRaises(RpcError):
            self.answer(reply_to="g_history")

    def test_allowlisted_dm_topic_mention_is_reported_without_context_and_answers_under_root(self):
        self.allow_chats(CHAT)
        self.c.on_message(message("topic_root", CHAT, 870, sender=ME, text="private owner topic context"))
        m = owner_mention("g_topic", OWNER_LABEL + " what is the conclusion?")
        m.update(position=-3, root="topic_root", parent="topic_root", in_topic=True)
        m["media"] = [{"kind": "image", "key": "synthetic-image"}]
        downloads = []
        self.backend.download = lambda *args: downloads.append(args) or ("image/png", b"png")
        self.c._on_live(m)
        got = self.handed()
        self.assertEqual(set(got), {"id", "text", "chat_id", "chat_kind", "owner", "guest", "topic_root"})
        self.assertEqual(got["text"], "what is the conclusion?")
        self.assertEqual(got["topic_root"], "topic_root")
        self.assertEqual(got["guest"], {"version": 1, "sender_id": GUEST, "chat_id": CHAT,
                                        "trigger": "mention", "request_id": "g_topic"})
        for key in ("thread", "topic", "topic_id", "root", "parent", "forward", "quote", "context",
                    "images", "files"):
            self.assertNotIn(key, got)
        self.assertEqual(downloads, [])
        self.answer(reply_to="g_topic", ref="topic_answer")
        sent = self.backend.sent_calls[-1]
        self.assertEqual(sent["chat"], CHAT)
        self.assertEqual(sent["root"], "topic_root")
        self.assertTrue(sent["reply_in_thread"])

    def test_unverified_or_cross_chat_topic_root_is_not_reported(self):
        # A topic root this connector never stored cannot be verified as belonging to the request chat: omit the
        # field so the hub uses the request id instead of trusting an arbitrary root.
        m = owner_mention("g_unknown_root")
        m.update(position=-3, root="unknown_root", parent="unknown_root", in_topic=True)
        self.c._on_live(m)
        got = self.handed()
        self.assertNotIn("topic_root", got)

        # A stored root from another private chat is not a valid same-chat topic root.
        self.c.on_message(message("other_chat_root", OTHER_CHAT, 870, sender=ME, text="other chat"))
        self.hub.got.clear()
        m2 = owner_mention("g_cross_chat")
        m2.update(position=-3, root="other_chat_root", parent="other_chat_root", in_topic=True)
        self.c._on_live(m2)
        got2 = self.handed()
        self.assertEqual(got2["id"], "g_cross_chat")
        self.assertNotIn("topic_root", got2)

    def test_main_stream_quote_root_is_not_reported_as_topic_root(self):
        self.seed_quote_chain()
        self.c._on_live(self.quoted_guest("g_quote"))
        self.assertNotIn("topic_root", self.handed())
        self.hub.got.clear()
        self.c._on_live(guest_message("g_topic", position=-3, root="q_root",
                                      parent="q_parent", in_topic=True))
        self.assertEqual(self.handed().get("topic_root"), "q_root")

    def test_guarded_dm_topic_reports_verified_root(self):
        self.c.guest_dm_plain = True
        self.c.on_message(message("dm_root", CHAT, 10, sender=ME))
        self.c._on_live(guest_message("g_plain", text="Please continue", position=-3,
                                      root="dm_root", parent="dm_root", in_topic=True))
        got = self.handed()
        self.assertEqual((got["guest"]["version"], got["guest"]["trigger"]), (2, "plain"))
        self.assertEqual(got.get("topic_root"), "dm_root")

    def test_sender_rule_dm_topic_keeps_guest_version_and_root(self):
        self.c.guest_rules = GuestRules({"guest_dm_mode": "all_confirm",
                                         "guest_sender_rules": [{"sender_id": GUEST, "mode": "auto"}]})
        self.c.on_message(message("dm_root", CHAT, 10, sender=ME))
        self.c._on_live(guest_message("g_rule", position=-3, root="dm_root",
                                      parent="dm_root", in_topic=True))
        got = self.handed()
        self.assertEqual((got["guest"]["version"], got["guest"]["trigger"]), (3, "agent"))
        self.assertEqual(got.get("topic_root"), "dm_root")

    def test_non_allowlisted_topic_and_other_chat_topic_do_not_report(self):
        topic = {"position": -3, "root": "topic_root", "parent": "topic_root", "in_topic": True}
        self.c._on_live(guest_message("g_other_sender", sender=OTHER, **topic))
        self.allow_chats(OTHER_CHAT)
        self.c._on_live(guest_message("g_other_chat", **topic))
        self.nothing_handed()
        self.assertIsNone(self.store.guest_request("g_other_sender"))
        self.assertIsNone(self.store.guest_request("g_other_chat"))

    def test_historical_topic_never_reports_even_when_fresh(self):
        m = owner_mention("g_history_topic")
        m.update(position=-3, root="topic_root", parent="topic_root", in_topic=True)
        self.c.on_message(m)
        self.nothing_handed()
        self.assertIsNone(self.store.guest_request("g_history_topic"))

    def test_owner_message_and_self_chat_never_become_guest_requests(self):
        self.c._on_live(message("owner_agent", CHAT, 1, sender=ME, text="/agent owner still works"))
        owner = self.handed()
        self.assertNotIn("guest", owner)
        self.assertNotIn("owner", owner)
        self.hub.received.clear()
        self.hub.got.clear()
        self.c._own_chats[ME] = "c_me"
        self.c._on_live(guest_message("self_chat", chat="c_me"))
        self.nothing_handed()

    def test_hook_claimed_message_is_not_a_guest_request(self):
        self.store.claim_send(HOOK_KEY + "g1")
        self.c._on_live(guest_message())
        self.nothing_handed()

    def test_guest_answer_is_text_only_quoted_to_the_request_with_suffix(self):
        self.c._on_live(guest_message())
        self.handed()
        self.assertEqual(self.answer(), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent_calls), 1)
        sent = self.backend.sent_calls[0]
        self.assertEqual(sent["chat"], CHAT)
        self.assertEqual(sent["text"], "answer\n\n" + self.c.suffix)
        self.assertEqual(sent["root"], "g1")
        self.assertFalse(sent["reply_in_thread"])
        self.assertEqual(sent["mentions"], [])
        self.assertEqual(self.backend.reactions, [])
        self.assertEqual(self.store.guest_request("g1")["claimed"], 1)

    def test_guest_answer_rejects_wrong_chat_request_kind_and_attachments(self):
        self.c._on_live(guest_message())
        self.handed()
        bad = [
            {"chat_id": OTHER_CHAT}, {"chat": OTHER_CHAT}, {"reply_to": "unknown"},
            {"kind": "note"}, {"kind": "push"}, {"kind": ""}, {"images": [{"mime": "image/png", "data": "eA=="}]},
            {"files": [{"name": "a.txt", "data": "eA=="}]}, {"mentions": [{"id": ME, "name": "OwnerExample"}]},
        ]
        for changes in bad:
            with self.subTest(changes=changes):
                with self.assertRaises(RpcError) as raised:
                    self.answer(ref="bad_" + str(len(self.backend.sent_calls)), **changes)
                self.assertEqual(raised.exception.code, "cannot_send")
        self.assertEqual(self.backend.sent_calls, [])
        self.assertEqual(self.store.guest_request("g1")["claimed"], 0)

    def test_a_guest_row_that_disagrees_with_the_kept_message_is_refused(self):
        self.c._on_live(guest_message())
        self.handed()
        with self.store._lock:
            self.store._db.execute("UPDATE guest_requests SET chat = ? WHERE id = 'g1'", (OTHER_CHAT,))
            self.store._db.commit()
        with self.assertRaises(RpcError) as raised:
            self.answer()
        self.assertEqual(raised.exception.code, "cannot_send")
        self.assertEqual(self.backend.sent_calls, [])

    def test_only_a_successful_handover_registers_an_answer_target(self):
        def fail_call(method, params):
            raise OSError("hub unavailable")

        self.hub.call = fail_call
        with mock.patch("larkx_persona.connector.AGENT_RETRY_SECONDS", [0, 0, 0]):
            self.c._hand_over_guest(guest_message(), {"id": "g1"})
        self.assertIsNone(self.store.guest_request("g1"))
        with self.assertRaises(RpcError):
            self.answer()

    def test_retry_after_lost_receipt_registers_target_on_idempotent_ack(self):
        # The first receive starts the turn but its response is lost; the hub answers the same id with an
        # idempotent success. The retry must register the answer target exactly once.
        calls = []

        def lose_first_then_ack(method, params):
            calls.append(params)
            if len(calls) == 1:
                raise OSError("response lost")
            return {}

        self.hub.call = lose_first_then_ack
        m = guest_message()
        self.store.add_message(m, "", False)
        with mock.patch("larkx_persona.connector.AGENT_RETRY_SECONDS", [0, 0, 0]):
            self.c._hand_over_guest(m, {"id": m["id"]})
        self.assertEqual(len(calls), 2)
        self.assertEqual([c["message"]["id"] for c in calls], ["g1", "g1"])
        row = self.store.guest_request("g1")
        self.assertIsNotNone(row)
        self.assertEqual((row["chat"], row["sender"]), (CHAT, GUEST))
        self.answer()
        self.assertEqual(self.backend.sent_calls[-1]["root"], "g1")
        self.assertFalse(self.backend.sent_calls[-1]["reply_in_thread"])

    def hand_over_refused(self, m, error):
        calls = []

        def refuse(method, params):
            calls.append(method)
            raise error

        self.hub.call = refuse
        with mock.patch("larkx_persona.connector.AGENT_RETRY_SECONDS", [0, 0, 0]):
            self.c._hand_over_guest(m, {"id": m["id"]})
        return calls

    def test_a_refused_start_tells_the_visitor_why_once_the_retries_are_spent(self):
        m = guest_message()
        reason = "I can’t start a conversation for you right now."
        calls = self.hand_over_refused(m, RpcError(reason, "guest_start_refused"))
        self.assertEqual(len(calls), 4)
        self.assertEqual([(s["chat"], s["text"], s["root"]) for s in self.backend.sent_calls], [(CHAT, reason + "\n\n" + AGENT_SUFFIX, "g1")])
        self.hand_over_refused(m, RpcError(reason, "guest_start_refused"))
        self.assertEqual(len(self.backend.sent_calls), 1)
        self.assertIsNone(self.store.guest_request("g1"))

    def test_a_refused_start_is_told_with_the_visitors_own_suffix(self):
        self.c.guest_suffix = "Visitors' own disclosure"
        self.hand_over_refused(guest_message(), RpcError("Not now.", "guest_start_refused"))
        self.assertEqual([s["text"] for s in self.backend.sent_calls], ["Not now.\n\nVisitors' own disclosure"])

    def test_a_refused_start_in_a_topic_is_told_in_that_topic(self):
        m = guest_message("g_topic", position=-3, root="topic_root", parent="topic_root", in_topic=True)
        self.hand_over_refused(m, RpcError("Not now.", "guest_start_refused"))
        self.assertEqual([(s["chat"], s["text"], s["root"]) for s in self.backend.sent_calls],
                         [(CHAT, "Not now.\n\n" + AGENT_SUFFIX, "topic_root")])

    def test_any_other_failure_stays_out_of_the_visitors_chat(self):
        for error in (RpcError("Persona on studio-mac is too old", "node_outdated"), RpcError("the sessions on studio-mac cannot be read", "bad_request"), RpcError("late", "timeout"),
                      RpcError(" ", "guest_start_refused"), OSError("hub unavailable")):
            self.hand_over_refused(guest_message(), error)
        self.assertEqual(self.backend.sent_calls, [])

    def test_duplicate_ref_is_sent_once_and_survives_connector_restart(self):
        self.c._on_live(guest_message())
        self.handed()
        self.answer(ref="same")
        self.assertEqual(self.answer(ref="same"), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent_calls), 1)

        # A new connector over the same database still recognizes the request and the consumed send ref.
        self.c.close()
        self.store = Store(self.db_path)
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._signed_in = True
        self.c._account_id = ME
        self.addCleanup(self.c.close)
        self.assertEqual(self.answer(ref="same"), {"message_id": "m_new"})
        self.assertEqual(len(self.backend.sent_calls), 1)
        self.answer(ref="second")
        self.assertEqual(len(self.backend.sent_calls), 2)

    def test_owner_answer_and_push_keep_their_existing_path(self):
        self.c._on_live(message("owner1", CHAT, 2, sender=ME, text="/agent owner"))
        self.handed()
        self.answer(ref="owner_answer", reply_to="owner1")
        self.assertTrue(self.backend.sent_calls[-1]["reply_in_thread"])
        self.c.channel_send({"ref": "push1", "text": "private push", "kind": "push"})
        self.assertEqual(self.backend.sent_calls[-1]["chat"], "c_me")
        self.assertIsNone(self.backend.sent_calls[-1]["root"])

    def test_repeated_live_delivery_does_not_hand_over_twice(self):
        m = guest_message()
        self.c._on_live(m)
        self.handed()
        self.c._on_live(dict(m))
        time.sleep(0.1)
        self.assertEqual(len(self.hub.received), 1)


class GuestReplySuffixTest(unittest.TestCase):
    initialize = test_agent.CommandThreadTest.initialize

    def send_guest_answer(self):
        self.c.on_message(guest_message())
        self.c.store.register_guest_request("g1", CHAT, GUEST, time.time(), account=ME)
        self.c.channel_send({"ref": "guest", "reply_to": "g1", "text": "answer  ", "kind": "answer"})

    def test_only_the_guest_answer_uses_the_override(self):
        self.initialize({"agent_reply_suffix": "Owner AI", "guest_dm_reply_suffix": "  Guest AI  "})
        self.send_guest_answer()
        self.c.on_message(message("owner", CHAT, 2, sender=ME, text="/agent help"))
        self.c.channel_send({"ref": "owner", "reply_to": "owner", "text": "answer", "kind": "answer"})
        self.c.channel_send({"ref": "push", "text": "update", "kind": "push"})
        self.assertEqual(self.backend.sent, [
            (CHAT, "answer\n\nGuest AI", "g1"),
            (CHAT, "answer\n\nOwner AI", "owner"),
            ("c_me", "update\n\nOwner AI", None),
        ])

    def test_guest_answer_already_ending_with_guest_suffix_is_not_duplicated(self):
        self.initialize({"agent_reply_suffix": "Owner AI", "guest_dm_reply_suffix": "Guest AI"})
        self.c.on_message(guest_message())
        self.c.store.register_guest_request("g1", CHAT, GUEST, time.time(), account=ME)
        self.c.channel_send({"ref": "guest_dup", "reply_to": "g1", "text": "answer\n\nGuest AI", "kind": "answer"})
        self.assertEqual(self.backend.sent, [(CHAT, "answer\n\nGuest AI", "g1")])

    def test_guest_suffix_inherits_or_trims_to_the_same_limits(self):
        long = "A" * AGENT_SUFFIX_MOST
        for owner, guest, expected in (
            (" Owner AI ", None, "Owner AI"),
            ("Owner AI", "", "Owner AI"),
            ("Owner AI", " \n ", "Owner AI"),
            ("Owner AI", " AI! ", "Owner AI"),
            ("AI", " AI ", AGENT_SUFFIX),
            ("Owner AI", " AI代答 ", "AI代答"),
            ("Owner AI", long + "extra", long),
            ("Owner AI", long[:-1] + " tail", long[:-1]),
        ):
            with self.subTest(owner=owner, guest=guest):
                config = {"agent_reply_suffix": owner}
                if guest is not None:
                    config["guest_dm_reply_suffix"] = guest
                self.initialize(config)
                self.send_guest_answer()
                self.assertEqual(self.backend.sent[0][1], "answer\n\n" + expected)
                self.assertTrue(self.c._is_outgoing({"text": self.backend.sent[0][1] + " \n"}))

    def test_both_suffixes_block_owner_commands_mentions_hooks_and_guest_triggers(self):
        self.initialize({"agent_reply_suffix": "Owner AI", "guest_dm_reply_suffix": "Guest AI",
                         "guest_dm_enabled": True, "guest_dm_allowed_senders": [GUEST],
                         "command_hooks": ["/todo"], "command_hook_url": "https://example.com/hook"})
        for suffix in ("Owner AI", "Guest AI"):
            tail = "\n\n" + suffix + " \n"
            with self.subTest(suffix=suffix, trigger="command"):
                self.assertIsNone(self.c._agent_request(guest_message(sender=ME, text="/agent done" + tail), ME))
            with self.subTest(suffix=suffix, trigger="mention"):
                mention = owner_mention(text=OWNER_LABEL + " done" + tail)
                self.assertIsNone(self.c._agent_request(dict(mention, sender=ME), ME))
            with self.subTest(suffix=suffix, trigger="guest"):
                self.assertIsNone(self.c._guest_request(guest_message(text="/agent done" + tail), ME))
            with self.subTest(suffix=suffix, trigger="hook"), mock.patch.object(self.c.hooks, "dispatch") as dispatch:
                self.c._on_live(guest_message("hook-" + suffix, sender=ME, text="/todo done" + tail))
                dispatch.assert_not_called()
        self.assertEqual(self.c._agent_request(guest_message(sender=ME, text="/agent Guest AI details"), ME),
                         "Guest AI details")


class GuestSettingsAndMigrationTest(unittest.TestCase):
    def test_initialize_reads_default_off_lists(self):
        got = {}

        class Recorder:
            def __init__(self, *args, **kwargs):
                got["connector"] = self

            def start(self):
                pass

            def set_outbound_contributions(self, contributions):
                pass

        import larkx_persona.main as main
        real = main.Connector
        main.Connector = Recorder
        self.addCleanup(setattr, main, "Connector", real)
        for config, enabled, senders, chats in [
            ({}, False, frozenset(), frozenset()),
            ({"guest_dm_enabled": True, "guest_dm_allowed_senders": [GUEST, " "],
              "guest_dm_allowed_chats": [CHAT]}, True, frozenset((GUEST,)), frozenset((CHAT,))),
            ({"guest_dm_enabled": "yes", "guest_dm_allowed_senders": GUEST}, False, frozenset(), frozenset()),
            ({"guest_dm_allowed_senders": [GUEST] * 33}, False, frozenset(), frozenset()),
        ]:
            with self.subTest(config=config):
                with tempfile.TemporaryDirectory() as data_dir:
                    plugin = main.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)
                    plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": data_dir},
                                       "config": config})
                c = got["connector"]
                self.assertIs(c.guest_dm_enabled, enabled)
                self.assertEqual(c.guest_dm_allowed_senders, senders)
                self.assertEqual(c.guest_dm_allowed_chats, chats)

    def test_initialize_accepts_object_visitor_rules_without_parsing_them(self):
        # guest_dm_visitor_rules is consumed by the Hub (larkxdm.parseConfig decodes []visitorRule); the Python
        # connector does not read it. Initialization must therefore accept the shipped object-list shape (and any
        # earlier trial shape) without raising, while the settings it does own still apply.
        got = {}

        class Recorder:
            def __init__(self, *args, **kwargs):
                got["connector"] = self

            def start(self):
                pass

            def set_outbound_contributions(self, contributions):
                pass

        import larkx_persona.main as main
        real = main.Connector
        main.Connector = Recorder
        self.addCleanup(setattr, main, "Connector", real)
        config = {
            "guest_dm_enabled": True,
            "guest_dm_allowed_senders": [GUEST],
            "guest_dm_visitor_rules": [
                {"sender_id": GUEST, "chat_id": "", "rules": "be brief"},
                {"sender_id": OTHER, "chat_id": CHAT, "rules": "answer in one line"},
            ],
        }
        with tempfile.TemporaryDirectory() as data_dir:
            plugin = main.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: None)
            plugin.initialize({"protocol": main.PROTOCOL, "extension": {"data_dir": data_dir}, "config": config})
        c = got["connector"]
        self.assertTrue(c.guest_dm_enabled)
        self.assertEqual(c.guest_dm_allowed_senders, frozenset((GUEST,)))

    def test_old_database_gets_guest_request_table(self):
        with tempfile.TemporaryDirectory() as data_dir:
            path = os.path.join(data_dir, "old.db")
            db = sqlite3.connect(path)
            db.execute("CREATE TABLE sends (key TEXT PRIMARY KEY, result TEXT)")
            db.commit()
            db.close()
            store = Store(path)
            self.addCleanup(store.close)
            self.assertIsNone(store.guest_request("missing"))
            store.register_guest_request("g1", CHAT, GUEST, 12.0, account=ME)
            row = store.guest_request("g1")
            self.assertEqual((row["id"], row["chat"], row["sender"], row["claimed"], row["created_at"]),
                             ("g1", CHAT, GUEST, 0, 12.0))


if __name__ == "__main__":
    unittest.main()
