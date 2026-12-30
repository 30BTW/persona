"""Reaction triggers: only the user's own fresh reaction hands a message over, once, and nothing goes back to its chat.
Run them: python3 -m unittest discover -s tests, in extensions/larkx."""
import json
import os
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from test_agent import ChannelHub  # noqa: E402
from test_connector import ME, Backend, HTTPReactionError, message  # noqa: E402

from larkx_persona import connector as connector_mod  # noqa: E402
from larkx_persona import reaction_triggers as rt  # noqa: E402
from larkx_persona.connector import AGENT_SUFFIX, Connector  # noqa: E402
from larkx_persona.main import Plugin  # noqa: E402
from larkx_persona.real import (  # noqa: E402
    RealBackend, normalize, own_reaction_events, own_reaction_status_events, reaction_seconds,
)
from larkx_persona.store import Store  # noqa: E402
from larkx_persona.wire import RpcError  # noqa: E402

KEY = "VRHeadset"


class ReactionBackend(Backend):
    """Backend whose connection reports reactions, and that can be asked for them and for single messages."""

    def __init__(self):
        super().__init__()
        self.chats = {"c1": {"name": "", "kind": "dm", "last_position": 0},
                      "g1": {"name": "项目群", "kind": "group", "last_position": 0}}
        self.on_reaction = None
        self.on_link = None
        self.pulled = []
        self.pull_calls = []
        self.pull_error = None
        self.pull_gate = None
        self.by_id = {}
        self.by_id_calls = []
        self.quoted = {}

    def messages_by_ids(self, chat, ids):
        return [self.quoted[i] for i in ids if i in self.quoted]

    def listen(self, on_message, on_link, stop, on_reaction=None):
        self.on_reaction, self.on_link = on_reaction, on_link
        super().listen(on_message, on_link, stop)

    def chat_info(self, chat):
        info = super().chat_info(chat)
        return dict({"id": chat}, **info) if info.get("kind") else info

    def own_reaction_times(self, ids):
        self.pull_calls.append(list(ids))
        if self.pull_gate:
            self.pull_gate.wait(5)
        if self.pull_error:
            raise self.pull_error
        return [e for e in self.pulled if e["message"] in ids]

    def message_by_id(self, msg_id):
        self.by_id_calls.append(msg_id)
        return self.by_id.get(msg_id)


class OwnReactionEventsTest(unittest.TestCase):
    def reactions(self, **fields):
        return [{"messageId": "m1", "reactions": [dict({"type": KEY, "count": 2}, **fields)]}]

    def test_only_my_reaction_is_reported_with_the_time_i_put_it_on(self):
        at = 1_800_000_000
        got = own_reaction_events(self.reactions(
            userIds=["u_a", ME], nanoUpdateTimes={"u_a": (at + 50) * 10 ** 9, ME: at * 10 ** 9}), ME)
        self.assertEqual(got, [{"message": "m1", "key": KEY, "at": float(at), "user": ME}])

    def test_somebody_else_s_reaction_is_never_reported(self):
        self.assertEqual(own_reaction_events(self.reactions(userIds=["u_a"], nanoUpdateTimes={"u_a": 1}), ME), [])
        self.assertEqual(own_reaction_events(self.reactions(userIds=["u_a", ""]), ""), [])
        self.assertEqual(own_reaction_status_events({"userReactionStatus": [
            {"userId": "u_a", "messageId": "m1", "reactionType": KEY, "nanoUpdateTime": 1}]}, ME), [])

    def test_typing_and_taken_off_reactions_are_not_reported(self):
        self.assertEqual(own_reaction_events(self.reactions(type="Typing", userIds=[ME]), ME), [])
        status = {"userId": ME, "messageId": "m1", "reactionType": KEY, "nanoUpdateTime": 1_800_000_000 * 10 ** 9}
        self.assertEqual(own_reaction_status_events({"userReactionStatus": [dict(status, isCancelled=True)]}, ME), [])
        self.assertEqual(own_reaction_status_events({"userReactionStatus": [dict(status, reactionType="Typing")]}, ME), [])
        got = own_reaction_status_events({"userReactionStatus": [status],
                                          "reactionStatusWithUsers": {"reactionStatus": status}}, ME)
        self.assertEqual(got, [{"message": "m1", "key": KEY, "at": 1_800_000_000.0, "user": ME}])

    def test_a_reaction_put_on_and_taken_off_in_one_push_is_not_reported(self):
        on = {"userId": ME, "messageId": "m1", "reactionType": KEY, "nanoUpdateTime": 1_800_000_000 * 10 ** 9}
        off = dict(on, isCancelled=True)
        self.assertEqual(own_reaction_status_events({"userReactionStatus": [on, off]}, ME), [])
        self.assertEqual(len(own_reaction_status_events({"userReactionStatus": [off, on]}, ME)), 1)
        self.assertEqual(own_reaction_status_events({"userReactionStatus": [dict(on, isCancelled=0)]}, ME), [])

    def test_something_that_only_reads_like_my_id_is_not_me(self):
        good = {"userIds": ["7001"], "nanoUpdateTimes": {"7001": 1_800_000_000}}
        self.assertEqual(len(own_reaction_events(self.reactions(**good), "7001")), 1)
        for users in ({"7001": False}, {"7001": True}, [7001], 7001, "7001", b"7001", [["7001"]], [None, "7001"], ["7001", 7001],
                      ["7001", ""], None, True):
            with self.subTest(users=users):
                self.assertEqual(own_reaction_events(self.reactions(userIds=users), "7001"), [])
        for me in ("", "0", " ", None, 7001, True, ["7001"], "7001 "):
            with self.subTest(me=me):
                self.assertEqual(own_reaction_events(self.reactions(userIds=["0", "7001", "True"]), me), [])
                self.assertEqual(own_reaction_status_events({"userReactionStatus": [
                    {"userId": me, "messageId": "m1", "reactionType": KEY}]}, me), [])
        for user in (7001, True, ["7001"], None):
            with self.subTest(user=user):
                self.assertEqual(own_reaction_status_events({"userReactionStatus": [
                    {"userId": user, "messageId": "m1", "reactionType": KEY}]}, "7001"), [])

    def test_one_malformed_entry_does_not_hide_the_others(self):
        good, = self.reactions(userIds=[ME])
        for bad in (None, 5, "x", {"messageId": 5, "reactions": good["reactions"]}, {"messageId": "m2", "reactions": 7},
                    {"messageId": "m2", "reactions": [None, 3, {"type": 1, "userIds": [ME]}, {"userIds": [ME]}]}):
            with self.subTest(bad=bad):
                self.assertEqual([e["message"] for e in own_reaction_events([bad, good], ME)], ["m1"])
        for value in (5, "x", {"a": 1}, None):
            self.assertEqual(own_reaction_events(value, ME), [])

    def test_a_time_is_read_in_any_unit_and_a_missing_one_is_zero(self):
        for scale in (1, 10 ** 3, 10 ** 6, 10 ** 9):
            self.assertEqual(reaction_seconds(1_800_000_000 * scale), 1_800_000_000.0)
            self.assertEqual(reaction_seconds(str(1_800_000_000 * scale)), 1_800_000_000.0)
        for value in (0, None, "", "x", -5, True, 1.5, float("inf"), float("nan"), [1]):
            self.assertEqual(reaction_seconds(value), 0.0)
        self.assertEqual(own_reaction_events(self.reactions(userIds=[ME]), ME)[0]["at"], 0.0)
        self.assertEqual(own_reaction_events(self.reactions(userIds=[ME], udpateTimes={ME: 1_800_000_000}), ME)[0]["at"],
                         1_800_000_000.0)


class RulesTest(unittest.TestCase):
    def test_no_rules_is_off_and_blank_fields_take_the_defaults(self):
        self.assertEqual(rt.normalize_reaction_triggers(None), ())
        self.assertEqual(rt.normalize_reaction_triggers([]), ())
        rule, = rt.normalize_reaction_triggers([{"emoji": " vrheadset ", "prompt": "  ", "scope": "", "reply_target": ""}])
        self.assertTrue(rule.matches("VRHeadset"))
        self.assertFalse(rule.matches("HEADSET"))
        self.assertEqual((rule.prompt, rule.scope, rule.reply_target, rule.context_messages),
                         (rt.DEFAULT_PROMPT, "all", "private", 6))

    def test_invalid_rules_are_refused(self):
        for bad in ("x", {"emoji": KEY}, [KEY], [{}], [{"emoji": ""}], [{"emoji": "a b"}], [{"emoji": 1}],
                    [{"emoji": "typing"}], [{"emoji": KEY, "scope": "chat"}], [{"emoji": KEY, "reply_target": "source"}],
                    [{"emoji": KEY, "context_messages": 21}], [{"emoji": KEY, "context_messages": -1}],
                    [{"emoji": KEY, "context_messages": True}], [{"emoji": KEY, "context_messages": "6"}],
                    [{"emoji": KEY, "prompt": 1}], [{"emoji": KEY, "prompt": "x" * 2001}], [{"emoji": KEY, "other": 1}],
                    [{"emoji": KEY}] * 21):
            with self.subTest(bad=str(bad)[:60]), self.assertRaises(ValueError):
                rt.normalize_reaction_triggers(bad)


class TriggerCase(unittest.TestCase):
    rules = [{"emoji": KEY, "prompt": "整理成待办并跟进"}]

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.path = os.path.join(self.dir.name, "x.db")
        self.start()

    def start(self, rules=None):
        """A program run: a new connector on the same store, signed in."""
        self.backend, self.hub = ReactionBackend(), ChannelHub()
        self.c = Connector(self.backend, Store(self.path), self.hub)
        self.c.configure_reaction_triggers(rt.normalize_reaction_triggers(rules or self.rules))
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.assertTrue(self.backend.linked_done.wait(5))
        self.c._catch_queue.join()
        self.addCleanup(self.c.close)

    def event(self, msg_id, key=KEY, at=None, user=ME):
        return {"message": msg_id, "key": key, "at": time.time() if at is None else at, "user": user}

    def settle(self):
        until = time.time() + 5
        while self.c.reaction_triggers._working or self.c.reaction_triggers._polling:
            self.assertLess(time.time(), until, "a hand-over never ended")
            time.sleep(0.005)

    def react(self, msg_id, **kwargs):
        self.backend.on_reaction(self.event(msg_id, **kwargs))
        self.settle()
        return [p["message"] for p in self.hub.received]

    def poll(self, later=0):
        self.c.reaction_triggers.poll(time.time() + later, self.c._account_gen)
        self.settle()

    def assert_silent(self):
        """Nothing at all was done in Feishu."""
        self.assertEqual(self.backend.sent_calls, [])
        self.assertEqual(self.backend.reactions, [])


class HandOverTest(TriggerCase):
    def test_my_reaction_hands_the_message_over_privately_with_its_context(self):
        for i in range(1, 10):
            self.c.on_message(message("m%d" % i, "g1", i, kind="group", text="第%d句" % i))
        self.c.on_message(message("m10", "g1", 10, kind="group", text="见 https://example.com/spec", parent="m2", root="m2"))
        self.c.on_message(message("m11", "g1", 11, kind="group", sender=ME, text="收到"))
        got, = self.react("m10")
        self.assertEqual(self.hub.received[0]["contribution"], "larkx_reaction")
        self.assertEqual(got["text"], "【飞书表情 VRHeadset】整理成待办并跟进")
        # Private to the user, and never the chat the message is in.
        self.assertEqual((got["chat_kind"], got["chat_id"]), ("direct", "larkx-reaction:private"))
        for field in ("chat", "topic", "topic_id", "thread", "reply_to"):
            self.assertNotIn(field, got)
        self.assertNotIn("m10", got["id"])
        context = got["forward"]
        for part in ("贴了表情 VRHeadset", "不会发回原会话", "飞书群「项目群」", "chat_id=g1（仅供读取更多消息）chat_kind=group",
                     "目标消息 id=m10 发送人：小明 时间：", "https://example.com/spec", "它引用的消息：小明（",
                     "目标消息之前的 6 条：", "目标消息之后的 1 条：", "我（"):
            self.assertIn(part, context)
        self.assertNotIn("u_a", context)
        self.assertIn("第4句", context)
        self.assertNotIn("第3句", context)
        self.assertRegex(context, r"时间：\d{4}-\d\d-\d\dT")
        self.assertRegex(context, r"目标消息：小明（[^）]+）：见 ")
        self.assert_silent()

    def test_my_own_message_in_a_direct_chat_works_too(self):
        self.c.on_message(message("m1", "c1", 1, text="在吗"))
        self.c.on_message(message("m2", "c1", 2, sender=ME, text="我周五给你"))
        got, = self.react("m2")
        self.assertIn("飞书私聊「小明」", got["forward"])
        self.assertIn("chat_kind=direct", got["forward"])
        self.assertIn("发送人：用户本人", got["forward"])
        self.assert_silent()

    def test_the_context_size_is_the_rule_s(self):
        for i in range(1, 60):
            self.c.on_message(message("m%d" % i, "g1", i, kind="group", text="第%d句" % i))
        self.c.reaction_triggers.rules = rt.normalize_reaction_triggers([{"emoji": KEY, "context_messages": 0}])
        self.assertNotIn("目标消息之前", self.react("m30")[-1]["forward"])
        self.c.reaction_triggers.rules = rt.normalize_reaction_triggers([{"emoji": KEY, "context_messages": 20}])
        context = self.react("m31")[-1]["forward"]
        self.assertIn("目标消息之前的 20 条：", context)
        self.assertIn("目标消息之后的 20 条：", context)

    def test_a_topic_reply_brings_its_topic_not_the_main_stream(self):
        self.c.on_message(message("m1", "g1", 1, kind="group", text="话题开头"))
        self.c.on_message(message("m2", "g1", 2, kind="group", text="主群闲聊"))
        for i, mid in enumerate(("t1", "t2", "t3")):
            self.c.on_message(message(mid, "g1", -3 + i, kind="group", text="话题内%d" % i, root="m1", in_topic=True))
        context = self.react("t2")[-1]["forward"]
        self.assertIn("所在话题的根消息：小明", context)
        for text in ("话题开头", "话题内0", "话题内2"):
            self.assertIn(text, context)
        self.assertNotIn("主群闲聊", context)

    def test_a_message_not_stored_yet_is_fetched_by_id(self):
        self.backend.by_id["m7"] = message("m7", "g1", 7, kind="group", text="旧消息", at=time.time() - 90 * 86400)
        got, = self.react("m7")
        self.assertIn("旧消息", got["forward"])
        self.assertEqual(self.backend.by_id_calls, ["m7"])
        self.assertEqual(self.c.store.message("m7")["history_only"], 1)

    def test_pictures_of_the_message_come_along(self):
        self.c.on_message(message("m1", "c1", 1, text="[图片]", msg_type="IMAGE", media=[{"kind": "image", "key": "k1"}]))
        self.assertEqual(len(self.react("m1")[0]["images"]), 1)

    def test_scope_picks_the_first_rule_that_covers_the_chat(self):
        self.c.reaction_triggers.rules = rt.normalize_reaction_triggers([
            {"emoji": KEY, "scope": "dm", "prompt": "私聊规则"}, {"emoji": KEY, "scope": "group", "prompt": "群规则"},
            {"emoji": "Pin", "scope": "dm"}])
        self.c.on_message(message("m1", "c1", 1))
        self.c.on_message(message("m2", "g1", 1, kind="group"))
        self.assertIn("私聊规则", self.react("m1")[-1]["text"])
        self.assertIn("群规则", self.react("m2")[-1]["text"])
        self.assertEqual(len(self.react("m2", key="Pin")), 2)


class RedLineTest(TriggerCase):
    def test_nobody_else_can_trigger(self):
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.assertEqual(self.react("m1", user="u_a"), [])
        self.assertEqual(self.react("m1", user=""), [])
        self.assertEqual(len(self.react("m1")), 1)

    def test_other_emoji_and_typing_do_nothing(self):
        self.c.on_message(message("m1", "c1", 1))
        self.assertEqual(self.react("m1", key="THUMBSUP"), [])
        self.c.reaction_triggers.rules = (rt.ReactionRule("typing"),)
        self.assertEqual(self.react("m1", key="Typing"), [])

    def test_reactions_from_before_the_sign_in_stale_ones_and_future_ones_are_ignored(self):
        self.c.on_message(message("m1", "c1", 1))
        now = time.time()
        for at in (now - 60, now + 3600):
            self.assertEqual(self.react("m1", at=at), [])
        self.c.reaction_triggers._since = now - 86400
        self.assertEqual(self.react("m1", at=now - rt.FRESH_SECONDS - 5), [])
        self.assertEqual(len(self.react("m1", at=now - rt.FRESH_SECONDS + 30)), 1)

    def test_without_a_time_the_message_itself_has_to_be_new(self):
        now = time.time()
        self.c.on_message(message("before", "c1", 1, at=now - 30))
        self.c.on_message(message("after", "c1", 2, at=now + 1))
        self.assertEqual(self.react("before", at=0), [])
        self.c.reaction_triggers._since = now - 3600
        for mid, at in (("old", now - 1800), ("edge", now - rt.FRESH_SECONDS - 1), ("future", now + 3600)):
            self.c.on_message(message(mid, "c1", 3, at=at))
            self.backend.chat_info_calls.clear()
            self.assertEqual(self.react(mid, at=0), [])
            self.assertEqual(self.backend.chat_info_calls, [])
        self.assertEqual(len(self.react("after", at=0)), 1)
        self.assertEqual(len(self.react("before", at=0)), 2)

    def test_another_user_s_time_never_stands_in_for_mine(self):
        now = time.time()
        self.c.reaction_triggers._since = now - 3600
        self.c.on_message(message("m1", "c1", 1, at=now - 1800))
        event, = own_reaction_events([{"messageId": "m1", "reactions": [
            {"type": KEY, "userIds": [ME, "u_a"], "nanoUpdateTimes": {"u_a": int(now * 1e9)}}]}], ME)
        self.assertEqual(event["at"], 0.0)
        self.backend.on_reaction(event)
        self.settle()
        self.assertEqual(self.hub.received, [])

    def test_when_neither_the_reaction_nor_the_message_has_a_time_nothing_happens(self):
        # normalize() fills a missing time with this computer's, which is always new.
        def arrived(msg_id, **time_field):
            return normalize(dict({"msg_id": msg_id, "chat_id": "g1", "chat_type": 2, "from_id": "u_a", "position": 1,
                                   "msg_type": 4, "msg_type_name": "TEXT", "content": "你好"}, **time_field), lambda *_: "")

        self.c.reaction_triggers._since = time.time() - 3600
        for i, field in enumerate(({}, {"create_time": 0}, {"create_time": None}, {"create_time": "0"})):
            with self.subTest(field=field):
                fetched, stored = "f%d" % i, "s%d" % i
                self.backend.by_id[fetched] = arrived(fetched, **field)
                self.refused(fetched, at=0)
                self.c.on_message(arrived(stored, **field))
                self.refused(stored, at=0)
        self.c.close()
        self.start()
        self.c.reaction_triggers._since = time.time() - 3600
        self.assertEqual(self.react("s0", at=0), [])  # also remembered across a restart
        self.assertEqual(len(self.react("s0")), 1)  # the reaction's own time is enough
        self.c.on_message(arrived("timed", create_time=int(time.time())))
        self.assertEqual(len(self.react("timed", at=0)), 2)

    def test_a_reaction_works_once_also_when_taken_off_put_back_and_after_a_restart(self):
        self.c.on_message(message("m1", "c1", 1))
        self.assertEqual(len(self.react("m1")), 1)
        self.assertEqual(len(self.react("m1")), 1)
        self.assertEqual(len(self.react("m1", key=KEY.upper())), 1)
        self.c.close()
        self.start()
        self.assertEqual(self.react("m1"), [])
        self.backend.pulled = [self.event("m1")]
        self.poll()
        self.assertEqual(self.backend.pull_calls, [["m1"]])
        self.assertEqual(self.hub.received, [])

    def test_the_store_grants_a_claim_once_unless_the_hand_over_failed(self):
        claim = lambda account="a": self.c.store.claim_reaction_trigger(account, "m1", "pin", "r-" + account, "private", 1)
        self.assertTrue(claim())
        self.assertFalse(claim())
        self.c.store.finish_reaction_trigger("r-a", True)
        self.assertFalse(claim())
        self.c.store.finish_reaction_trigger("r-a", False)
        self.assertTrue(claim())
        self.assertTrue(claim("b"))

    def test_the_store_never_grants_a_claim_again_with_another_answer_target(self):
        for first, second in (("private", "self_chat"), ("self_chat", "private")):
            with self.subTest(first=first):
                claim = lambda target: self.c.store.claim_reaction_trigger("a", first, "pin", "r-" + first, target, 1)
                self.assertTrue(claim(first))
                self.c.store.finish_reaction_trigger("r-" + first, False)
                self.assertFalse(claim(second))
                self.assertEqual(self.c.store.reaction_request("r-" + first)["reply_target"], first)
                self.assertTrue(claim(first))

    def test_two_pushes_at_the_same_time_hand_over_once(self):
        self.c.on_message(message("m1", "c1", 1))
        threads = [threading.Thread(target=self.backend.on_reaction, args=(self.event("m1"),)) for _ in range(12)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        self.settle()
        self.assertEqual(len(self.hub.received), 1)

    def test_the_claim_outlives_the_message(self):
        self.c.on_message(message("m1", "c1", 1))
        self.react("m1")
        self.c.store.prune(time.time() + 10)
        self.assertIsNone(self.c.store.message("m1"))
        self.backend.by_id["m1"] = message("m1", "c1", 1)
        self.assertEqual(len(self.react("m1")), 1)

    def test_excluded_chats_never_trigger_and_are_not_stored(self):
        self.c.inbox_exclude_chats = frozenset(("g1",))
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.backend.by_id["m9"] = message("m9", "g1", 9, kind="group")
        self.backend.chat_info_calls.clear()
        self.assertEqual(self.react("m1"), [])
        self.assertEqual(self.react("m9"), [])
        self.assertEqual(self.backend.chat_info_calls, [])
        self.assertIsNone(self.c.store.message("m9"))
        self.c.inbox_exclude_chats, self.c.inbox_exclude_direct_chats = frozenset(), True
        self.c.on_message(message("d1", "c1", 1))
        self.backend.by_id["d9"] = message("d9", "c1", 9)
        self.assertEqual(self.react("d1"), [])
        self.assertEqual(self.react("d9"), [])
        self.assertIsNone(self.c.store.message("d9"))
        self.assertEqual(len(self.react("m1")), 1)

    def refused(self, msg_id, **kwargs):
        """The reaction hands nothing over, and a message fetched for it is not kept."""
        stored = self.c.store.message(msg_id) is not None
        self.assertEqual(self.react(msg_id, **kwargs), [])
        self.assertEqual(self.c.store.message(msg_id) is not None, stored)

    def test_direct_chats_stay_excluded_whatever_is_stored_about_them(self):
        self.c.inbox_exclude_direct_chats = True
        self.c.on_message(message("m1", "c1", 1, kind="group"))
        self.refused("m1")
        for kind in ("official", "bot", "system"):
            with self.subTest(stored=kind):
                self.c.store._do("UPDATE chats SET kind = ? WHERE id = 'c1'", kind)
                self.backend.chat_info_calls.clear()
                self.refused("m1")
                self.assertEqual(self.backend.chat_info_calls, ["c1"])

    def test_a_fetched_message_that_says_direct_chat_is_excluded_whatever_the_lookup_says(self):
        self.c.inbox_exclude_direct_chats = True
        self.backend.by_id["m9"] = message("m9", "g1", 9, kind="dm")
        self.refused("m9")
        self.assertIsNone(self.c.store.chat("g1"))

    def test_contradictory_or_unconfirmed_chats_never_trigger(self):
        cases = {
            "the message says direct, Feishu a group": (dict(message("m9", "g1", 9, kind="dm")), {}),
            "the message says group, Feishu direct": (dict(message("m9", "c1", 9, kind="group")), {}),
            "the message's kind is a guess": (dict(message("m9", "g1", 9, kind="group"), chat_kind_unknown=True), {}),
            "the lookup answers for another chat": (dict(message("m9", "g1", 9, kind="group")), {"id": "g2"}),
            "the lookup names no chat": (dict(message("m9", "g1", 9, kind="group")), {"id": None}),
            "the lookup names no kind": (dict(message("m9", "g1", 9, kind="group")), {"kind": None}),
            "the lookup names an unknown kind": (dict(message("m9", "g1", 9, kind="group")), {"kind": "meeting"}),
        }
        for name, (found, info) in cases.items():
            with self.subTest(name):
                self.backend.by_id["m9"] = found
                with mock.patch.dict(self.backend.chats[found["chat"]], info):
                    self.refused("m9")
        with mock.patch.object(self.c, "_log") as log, mock.patch.dict(self.backend.chats["g1"], {"id": "g2"}):
            self.backend.by_id["m8"] = message("m8", "g1", 8, kind="group")
            self.refused("m8")
            self.refused("m8")
        log.assert_called_once_with("reaction trigger skipped: Feishu did not confirm the chat")
        with self.subTest("the lookup fails"), mock.patch.object(self.backend, "chat_info", side_effect=OSError):
            self.refused("m9")
        self.c.on_message(message("m1", "c1", 1, kind="group"))
        self.c.on_message(message("m2", "g1", 1, kind="dm"))
        for mid in ("m1", "m2"):
            with self.subTest("stored kind contradicts the lookup", message=mid):
                self.refused(mid)
        self.c.store._do("UPDATE chats SET kind = 'bot' WHERE id = 'g1'")
        with self.subTest("a bot's chat that is a group"):
            self.refused("m2")

    def conflicting(self, name, kind="dm", **more):
        return dict(message(name, "g1", 1, kind=kind, text="私聊标记"), **more)

    def test_a_quoted_message_that_says_direct_chat_stops_the_hand_over_and_is_not_kept(self):
        self.c.inbox_exclude_direct_chats = True
        for name, more in (("q1", {}), ("q2", {"kind": "group", "chat_kind_unknown": True})):
            with self.subTest(name):
                self.backend.quoted[name] = self.conflicting(name, **more)
                self.c.on_message(message("t" + name, "g1", 5, kind="group", parent=name, root=name))
                self.assertEqual(self.react("t" + name), [])
                self.assertIsNone(self.c.store.message(name))
                self.assertEqual(self.c.store.chat("g1")["kind"], "group")
        self.backend.quoted["q3"] = message("q3", "g1", 1, kind="group", text="群里的引用")
        self.c.on_message(message("ok", "g1", 5, kind="group", parent="q3", root="q3"))
        self.assertIn("群里的引用", self.react("ok")[-1]["forward"])

    def test_a_neighbour_that_says_direct_chat_stops_the_hand_over_and_none_is_kept(self):
        self.c.inbox_exclude_direct_chats = True
        self.c.on_message(message("m5", "g1", 5, kind="group"))
        self.backend.older = {4: message("m4", "g1", 4, kind="group"), 6: dict(self.conflicting("m6"), position=6)}
        self.assertEqual(self.react("m5"), [])
        self.assertIsNone(self.c.store.message("m4"))
        self.assertIsNone(self.c.store.message("m6"))
        self.backend.older[6] = message("m6", "g1", 6, kind="group", text="后一句")
        self.assertIn("后一句", self.react("m5")[-1]["forward"])

    def test_what_a_stored_message_said_is_not_lost_when_the_chat_is_written_again(self):
        self.c.inbox_exclude_direct_chats = True
        self.c.on_message(self.conflicting("m1"))
        self.c.on_message(message("m2", "g1", 2, kind="group"))
        self.assertEqual(self.c.store.chat("g1")["kind"], "group")
        self.refused("m1")  # the message itself said direct chat
        self.c.on_message(message("m3", "g1", 90, kind="group"))
        self.refused("m3")  # another one of the same chat did, also far from this one
        self.c.close()
        self.start()
        self.c.inbox_exclude_direct_chats = True
        self.refused("m1")

    def test_a_second_copy_that_says_direct_chat_counts_and_is_not_taken_back(self):
        self.c.inbox_exclude_direct_chats = True
        for kind in ("group", "dm", "group"):
            self.c.on_message(message("m1", "g1", 1, kind=kind))
        self.assertEqual(self.c.store.message("m1")["said_kind"], "dm")
        self.refused("m1")

    def test_a_conflicting_message_that_comes_in_during_the_hand_over_still_stops_it(self):
        self.c.inbox_exclude_direct_chats = True
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        images = self.c._agent_images

        def late(*args):
            self.c.on_message(dict(self.conflicting("late"), position=50))
            return images(*args)

        with mock.patch.object(self.c, "_agent_images", late):
            self.assertEqual(self.react("m1"), [])

    def test_a_message_stored_by_an_older_version_still_works(self):
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        self.c.store._do("UPDATE messages SET said_kind = ''")
        self.assertEqual(len(self.react("m1")), 1)

    def test_a_bot_s_chat_is_a_direct_chat_to_feishu_and_needs_the_all_scope(self):
        self.c.on_message(message("m1", "c1", 1))
        self.c.store._do("UPDATE chats SET kind = 'bot' WHERE id = 'c1'")
        self.c.reaction_triggers.rules = rt.normalize_reaction_triggers(
            [{"emoji": KEY, "scope": "dm"}, {"emoji": "Pin"}])
        self.assertEqual(self.react("m1"), [])
        self.assertEqual(len(self.react("m1", key="Pin")), 1)

    def test_a_recalled_or_missing_message_does_nothing(self):
        self.c.on_message(dict(message("m1", "c1", 1), recalled=True))
        self.assertEqual(self.react("m1"), [])
        self.assertEqual(self.react("nowhere"), [])

    def test_a_signed_out_or_replaced_session_hands_nothing_over(self):
        self.c.on_message(message("m1", "c1", 1))
        old = self.backend.on_reaction
        self.c.logout({})
        old(self.event("m1"))
        self.settle()
        self.c.login_step({"step": "scan"})
        old(self.event("m1"))
        self.settle()
        self.assertEqual(self.hub.received, [])
        self.assertEqual(len(self.react("m1")), 1)

    def test_a_sign_out_while_the_message_is_fetched_stops_the_hand_over(self):
        def fetch(msg_id):
            self.c.logout({})
            return message(msg_id, "c1", 1)

        self.backend.message_by_id = fetch
        self.assertEqual(self.react("m1"), [])
        self.assertIsNone(self.c.store.message("m1"))

    def test_reactions_persona_puts_on_itself_do_not_trigger(self):
        self.c.reaction_triggers.rules = rt.normalize_reaction_triggers(
            [{"emoji": "OnIt"}, {"emoji": "DONE"}, {"emoji": "OK"}])
        self.c._on_live(message("m1", "c1", 1, sender=ME, text="/agent 看看", at=time.time()))
        self.assertTrue(self.hub.got.wait(2))
        self.c.channel_send({"ref": "r1", "reply_to": "m1", "text": "好了", "kind": "answer"})
        self.assertEqual([r[2] for r in self.backend.reactions], ["OnIt", "OnIt", "DONE"])
        self.c.auto_react_enabled = True
        self.c._on_live(message("m2", "c1", 2, at=time.time()))
        self.assertIn(("+", "m2", "OK"), self.backend.reactions)
        for mid, key in (("m1", "OnIt"), ("m1", "DONE"), ("m2", "OK")):
            self.react(mid, key=key)
        self.assertEqual([p["contribution"] for p in self.hub.received], ["larkx"])

    def test_persona_s_own_reactions_are_remembered_while_any_reaction_still_counts(self):
        triggers = self.c.reaction_triggers
        self.assertGreater(rt.OWN_SECONDS, rt.FRESH_SECONDS + rt.CLOCK_SKEW_SECONDS)
        self.c.on_message(message("m1", "c1", 1))
        triggers.note_own("m1", KEY)
        for i in range(2000):
            triggers.note_own("other%d" % i, KEY)
        self.assertEqual(self.react("m1"), [])
        self.c.logout({})
        self.c.login_step({"step": "scan"})
        self.assertEqual(self.react("m1"), [])
        with mock.patch.object(rt.time, "time", return_value=time.time() + rt.OWN_SECONDS + 1):
            triggers.note_own("late", KEY)
        self.assertEqual(list(triggers._own), [("late", KEY.casefold())])

    def test_when_too_many_are_remembered_the_reaction_stops_counting_instead(self):
        with mock.patch.object(rt, "OWN_MOST", 2):
            for mid in ("a", "b", "m1"):
                self.c.reaction_triggers.note_own(mid, KEY)
        self.c.on_message(message("m1", "c1", 1))
        self.c.on_message(message("m2", "c1", 2))
        self.assertEqual(self.react("m1"), [])
        self.assertEqual(self.react("m2"), [])


class AnswerTest(TriggerCase):
    rules = [{"emoji": KEY}, {"emoji": "Pin", "reply_target": "self_chat"}]

    def ask(self, key):
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        return self.react("m1", key=key)[-1]["id"]

    def answer(self, request, **more):
        return self.c.reaction_channel_send(dict({"ref": "r1", "reply_to": request, "text": "结果", "kind": "answer"}, **more))

    def test_a_private_answer_is_sent_nowhere(self):
        request = self.ask(KEY)
        for kind in ("answer", "note", "ask", "push"):
            self.assertEqual(self.answer(request, kind=kind, work_pending=True), {"suppressed": True})
        self.assert_silent()

    def test_a_self_chat_answer_goes_only_to_the_chat_with_myself_once(self):
        request = self.ask("Pin")
        self.assertEqual(self.answer(request), {"message_id": "m_new"})
        self.assertEqual(self.answer(request), {"message_id": "m_new"})
        self.assertEqual([(s["chat"], s["text"], s["root"]) for s in self.backend.sent_calls],
                         [("c_me", "结果\n\n" + AGENT_SUFFIX, None)])
        self.assertEqual(self.backend.reactions, [])

    def test_requests_answered_in_different_places_name_different_chats_in_either_order(self):
        # The hub answers requests of one chat together, and keeps those of two apart (channel.Run.SameDestination).
        for order in ((KEY, "Pin"), ("Pin", KEY)):
            with self.subTest(order=order):
                self.hub.received.clear()
                self.backend.sent_calls.clear()
                name = "-".join(order)
                for i, key in enumerate(order):
                    self.c.on_message(message(name + str(i), "g1", 10 + i, kind="group"))
                    self.react(name + str(i), key=key)
                got = [p["message"] for p in self.hub.received]
                chats = {KEY: "larkx-reaction:private", "Pin": "larkx-reaction:self_chat"}
                self.assertEqual([m["chat_id"] for m in got], [chats[key] for key in order])
                self.assertEqual([m["chat_kind"] for m in got], ["direct", "direct"])
                for m, key in zip(got, order):
                    out = self.answer(m["id"], ref=name + key)
                    self.assertEqual("suppressed" in out, key == KEY)
                self.assertEqual([s["chat"] for s in self.backend.sent_calls], ["c_me"])

    def test_a_self_chat_answer_never_falls_back_to_another_chat(self):
        request = self.ask("Pin")
        self.backend.own_chat = lambda: None
        with self.assertRaises(RpcError) as raised:
            self.answer(request)
        self.assertEqual(raised.exception.code, "cannot_send")
        self.assert_silent()

    def test_a_late_answer_stays_where_the_first_request_said_when_the_rule_changes(self):
        self.c.on_message(message("m1", "g1", 1, kind="group"))
        took = []

        def lost(method, params):  # the hub has the request, but its receipt never arrives
            took.append(params["message"])
            raise RuntimeError("connection lost")

        with mock.patch.object(connector_mod, "AGENT_RETRY_SECONDS", []), mock.patch.object(self.hub, "call", lost):
            self.react("m1")
        self.assertEqual([m["chat_id"] for m in took], ["larkx-reaction:private"])
        self.c.close()
        self.start([{"emoji": KEY, "reply_target": "self_chat"}])
        self.assertEqual(self.react("m1"), [])
        self.assertEqual(self.answer(took[0]["id"]), {"suppressed": True})
        self.assert_silent()
        # With the target it had, the same request can be tried again.
        self.c.reaction_triggers.rules = rt.normalize_reaction_triggers([{"emoji": KEY}])
        self.assertEqual([m["id"] for m in self.react("m1")], [took[0]["id"]])

    def test_a_self_chat_answer_needs_proof_about_the_very_chat_it_goes_to(self):
        real = RealBackend("", "", "test")
        real._auth, real._client = mock.Mock(user_id=ME), mock.Mock()
        self.backend.own_chat = real.own_chat
        proof = {"type": 1, "memberCount": 1, "ownerId": ME}
        for i, (created, info) in enumerate((("g1", {"id": "c_me"}), ("g1", {}), ("g1", {"id": ""}), ("g1", {"id": None}),
                                             ("71", {"id": 71}), ("0", {"id": "0"}))):
            with self.subTest(created=created, info=info):
                self.c.on_message(message("p%d" % i, "g1", 10 + i, kind="group"))
                request = self.react("p%d" % i, key="Pin")[-1]["id"]
                real._client.create_chat.return_value = created
                real._client.get_chat_info.return_value = dict(proof, **info)
                with self.assertRaises(RpcError) as raised:
                    self.answer(request, ref="p%d" % i)
                self.assertEqual(raised.exception.code, "cannot_send")
                self.assertEqual(self.c._own_chats, {})
                self.assert_silent()
        real._client.create_chat.return_value = "c_me"
        real._client.get_chat_info.return_value = dict(proof, id="c_me")
        self.answer(request, ref="ok")
        self.assertEqual([s["chat"] for s in self.backend.sent_calls], ["c_me"])

    def test_no_other_way_leads_an_answer_into_a_chat(self):
        request = self.ask(KEY)
        # The /agent channel does not know the request, and the reaction channel does not take a Feishu message id.
        with self.assertRaises(RpcError):
            self.c.channel_send({"ref": "r2", "reply_to": request, "text": "结果", "kind": "answer"})
        for reply_to in ("m1", "", None, "reaction-unknown"):
            with self.subTest(reply_to=reply_to), self.assertRaises(RpcError):
                self.answer(reply_to)
        self.assert_silent()

    def test_an_answer_for_another_account_is_not_sent(self):
        request = self.ask("Pin")
        self.c._account_id = "u_other"
        with self.assertRaises(RpcError):
            self.answer(request)
        self.assert_silent()


class FallbackTest(TriggerCase):
    def test_a_reaction_that_was_not_pushed_is_found(self):
        self.c.on_message(message("m1", "c1", 1))
        self.backend.pulled = [self.event("m1")]
        self.c.inbox_collect({})
        self.settle()
        self.assertEqual(len(self.hub.received), 1)
        self.assertEqual(len(self.react("m1")), 1)

    def test_lookups_are_bounded_take_turns_and_skip_excluded_chats(self):
        self.c.inbox_exclude_chats = frozenset(("g1",))
        self.c.on_message(message("x1", "g1", 1, kind="group"))
        self.c.on_message(message("old", "c1", 1, at=time.time() - 7 * 3600))
        for i in range(2, 32):
            self.c.on_message(message("m%d" % i, "c1", i))
        self.poll()
        self.poll(later=30)
        self.assertEqual(len(self.backend.pull_calls), 1)
        self.poll(later=60.1)
        first, second = self.backend.pull_calls
        self.assertEqual((len(first), len(second)), (20, 20))
        self.assertEqual(set(first) | set(second), {"m%d" % i for i in range(2, 32)})

    def test_it_never_holds_up_the_inbox_and_runs_one_at_a_time(self):
        self.c.on_message(message("m1", "c1", 1))
        self.backend.pull_gate = threading.Event()
        started = time.monotonic()
        self.c.inbox_collect({})
        self.assertLess(time.monotonic() - started, 2)
        now = time.time() + 1000
        self.assertFalse(self.c.reaction_triggers.poll(now, self.c._account_gen))
        self.backend.pull_gate.set()
        self.settle()
        self.assertEqual(len(self.backend.pull_calls), 1)
        self.assertTrue(self.c.reaction_triggers.poll(now, self.c._account_gen))

    def test_two_callers_at_once_do_not_ask_twice(self):
        self.c.on_message(message("m1", "c1", 1))
        barrier, blocked, started = threading.Barrier(2), self.c._reaction_blocked, []

        def together(*args):
            barrier.wait(5)
            return blocked(*args)

        now = time.time()
        with mock.patch.object(self.c, "_reaction_blocked", together):
            threads = [threading.Thread(target=lambda: started.append(
                self.c.reaction_triggers.poll(now, self.c._account_gen))) for _ in range(2)]
            for t in threads:
                t.start()
            for t in threads:
                t.join()
        self.settle()
        self.assertEqual(sorted(started), [False, True])
        self.assertEqual(self.backend.pull_calls, [["m1"]])

    def test_a_lookup_that_could_not_start_is_not_counted(self):
        self.c.on_message(message("m1", "c1", 1))
        with mock.patch.object(connector_mod.threading.Thread, "start", side_effect=RuntimeError):
            self.assertFalse(self.c.reaction_triggers.poll(time.time(), self.c._account_gen))
        self.poll()
        self.assertEqual(len(self.backend.pull_calls), 1)

    def test_it_asks_less_often_once_a_push_came_and_a_reconnect_does_not_ask_at_once(self):
        self.c.on_message(message("m1", "c1", 1))
        self.poll()
        self.react("m1", key="THUMBSUP")
        self.poll(later=120)
        self.assertEqual(len(self.backend.pull_calls), 1)
        self.poll(later=300)
        self.assertEqual(len(self.backend.pull_calls), 2)
        for later in (301, 310, 359):
            self.backend.on_link("down")
            self.backend.on_link("up")
            self.poll(later=later)
        self.assertEqual(len(self.backend.pull_calls), 2)
        self.poll(later=361)
        self.assertEqual(len(self.backend.pull_calls), 3)

    def test_failures_share_the_reaction_backoff(self):
        self.c.on_message(message("m1", "c1", 1))
        self.backend.pull_error = HTTPReactionError(status_code=429)
        self.poll()
        self.assertEqual(self.c._reaction_failure["category"], "recoverable")
        self.c._reaction_failure["next_at"] = time.time() + 1000
        self.poll(later=120)
        self.assertEqual(len(self.backend.pull_calls), 1)
        self.c._read_owner_reactions([self.c.store.message("m1")], time.time())
        self.assertEqual(self.backend.reaction_lookups, [])
        self.backend.pull_error = None
        self.poll(later=1100)
        self.assertIsNone(self.c._reaction_failure)

    def test_a_failed_hand_over_is_tried_again_and_a_done_one_is_not(self):
        self.c.on_message(message("m1", "c1", 1))
        self.backend.pulled = [self.event("m1")]
        call = self.hub.call
        with mock.patch.object(connector_mod, "AGENT_RETRY_SECONDS", []):
            self.hub.call = mock.Mock(side_effect=RuntimeError("hub away"))
            self.react("m1")
        failed = self.hub.call.call_args.args[1]["message"]["id"]
        self.hub.call = call
        self.poll()
        self.assertEqual([p["message"]["id"] for p in self.hub.received], [failed])
        self.poll(later=61)
        self.assertEqual(len(self.hub.received), 1)


class WorkerTest(TriggerCase):
    def hold(self):
        """Makes every hand-over wait; the returned event lets them go."""
        gate, self.running, self.most, lock = threading.Event(), 0, 0, threading.Lock()
        info = self.backend.chat_info

        def slow(chat):
            with lock:
                self.running += 1
                self.most = max(self.most, self.running)
            gate.wait(5)
            with lock:
                self.running -= 1
            return info(chat)

        self.backend.chat_info = slow
        self.addCleanup(gate.set)
        return gate

    def test_only_a_few_run_at_once_and_the_waiting_ones_are_bounded(self):
        for i in range(30):
            self.c.on_message(message("m%d" % i, "c1", i + 1))
        gate = self.hold()
        with mock.patch.object(rt, "PENDING_MOST", 20):
            taken = [self.backend.on_reaction(self.event("m%d" % i)) for i in range(30)]
        self.assertEqual((taken.count(True), len(self.c.reaction_triggers._working)), (20, 20))
        gate.set()
        self.settle()
        self.assertEqual(self.most, rt.WORKERS_MOST)
        self.assertEqual(len(self.hub.received), 20)
        self.assertEqual(len(self.react("m29")), 21)  # one that found no room is not lost for good

    def test_a_thread_that_does_not_start_leaves_nothing_behind(self):
        self.c.on_message(message("m1", "c1", 1))
        with mock.patch.object(connector_mod.threading.Thread, "start", side_effect=RuntimeError):
            self.assertFalse(self.backend.on_reaction(self.event("m1")))
        triggers = self.c.reaction_triggers
        self.assertEqual((triggers._working, len(triggers._queue), triggers._workers), (set(), 0, 0))
        self.assertEqual(len(self.react("m1")), 1)

    def test_closing_waits_for_what_runs_and_gives_up_what_waits(self):
        for i in range(10):
            self.c.on_message(message("m%d" % i, "c1", i + 1))
        gate = self.hold()
        for i in range(10):
            self.backend.on_reaction(self.event("m%d" % i))
        closing = threading.Thread(target=self.c.close)
        closing.start()
        self.assertTrue(self.c._close_event.wait(5))
        self.assertTrue(closing.is_alive())
        gate.set()
        closing.join(10)
        self.assertFalse(closing.is_alive())
        triggers = self.c.reaction_triggers
        self.assertEqual((triggers._working, len(triggers._queue), triggers._workers), (set(), 0, 0))
        self.assertLessEqual(self.most, rt.WORKERS_MOST)
        self.assertEqual(self.hub.received, [])
        self.assertFalse(self.backend.on_reaction(self.event("m9")))

    def test_closing_does_not_wait_out_the_retries(self):
        self.c.on_message(message("m1", "c1", 1))
        failed = threading.Event()

        def away(*_):
            failed.set()
            raise RuntimeError("hub away")

        self.hub.call = away
        with mock.patch.object(connector_mod, "AGENT_RETRY_SECONDS", [60]):
            self.backend.on_reaction(self.event("m1"))
            self.assertTrue(failed.wait(5))
            started = time.monotonic()
            self.c.close()
        self.assertLess(time.monotonic() - started, 10)


class PluginTest(unittest.TestCase):
    def plugin(self, config):
        with open(os.path.join(os.path.dirname(__file__), "..", "persona-extension.json"), encoding="utf-8") as f:
            manifest = json.load(f)
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.backend = Backend()  # its listen takes no on_reaction
        plugin = Plugin(manifest, lambda *_: self.backend)
        plugin.peer = mock.Mock()
        plugin.peer.call.return_value = {}
        plugin.initialize({"protocol": 1, "extension": {"data_dir": folder.name}, "config": config})
        self.addCleanup(plugin.connector.close)
        return plugin

    def test_it_is_off_by_default_and_then_the_connection_is_used_as_before(self):
        c = self.plugin({}).connector
        self.assertIsNone(c.reaction_triggers)
        self.assertTrue(c._ready.wait(5))
        self.backend.poll = "done"
        self.assertTrue(c.login_step({"step": "scan"})["done"])
        self.assertTrue(self.backend.linked_done.wait(5))

    def test_a_bad_rule_is_refused_at_the_handshake(self):
        with self.assertRaises(RpcError) as raised:
            self.plugin({"reaction_triggers": [{"emoji": "no spaces"}]})
        self.assertEqual(raised.exception.code, "invalid_params")

    def test_each_channel_only_answers_its_own_requests(self):
        plugin = self.plugin({"reaction_triggers": [{"emoji": KEY}]})
        c = plugin.connector
        c.store.claim_reaction_trigger(ME, "m1", KEY.casefold(), "reaction-1", "private", time.time())
        send = {"ref": "r1", "reply_to": "reaction-1", "text": "结果", "kind": "answer"}
        self.assertEqual(plugin.handle("channel.send", dict(send, contribution="larkx_reaction")), {"suppressed": True})
        self.assertEqual(plugin.handle("channel.typing", {"contribution": "larkx_reaction", "on": True}), {})
        for method, contribution, code in (("channel.send", "larkx", "cannot_send"),
                                           ("channel.send", "other", "no_contribution"),
                                           ("channel.edit", "larkx_reaction", "unknown_method"),
                                           ("connector.status", "larkx_reaction", "no_contribution")):
            with self.subTest(method=method, contribution=contribution), self.assertRaises(RpcError) as raised:
                plugin.handle(method, dict(send, contribution=contribution))
            self.assertEqual(raised.exception.code, code)
        self.assertEqual(self.backend.sent_calls, [])


if __name__ == "__main__":
    unittest.main()
