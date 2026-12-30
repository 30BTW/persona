"""When visitors' requests are answered for the owner: the delay before a first answer, the owner showing up, hosted
follow-ups, and what survives a restart.

All ids and messages here are synthetic. Time is a clock the tests move; `pass_time` steps it the way the pacing thread
sleeps. Run from extensions/larkx: python3 -I -B -m unittest discover -s tests
"""
import os
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_agent
from test_connector import ME, Backend, message

from larkx_persona import main
from larkx_persona.connector import AGENT_SUFFIX, Connector
from larkx_persona.fixture import FixtureBackend
from larkx_persona.guest_pace import (
    BUSY_SECONDS, HOLD_NOTICE_REF, OVERDUE_SECONDS, POLL_SECONDS, STRETCH, GuestPace, bounded, merge,
)
from larkx_persona.guest_rules import GuestRules
from larkx_persona.real import RealBackend, RateLimitedError, normalize
from larkx_persona.store import Store
from larkx_persona.wire import RpcError

GUEST, OTHER = "u_guest", "u_other"
CHAT, OTHER_CHAT, GROUP = "c_guest_dm", "c_other_dm", "c_group"
DELAY, COOLDOWN, DEBOUNCE = 900, 1800, 20
OWNER_LABEL = "@OwnerExample"


class PaceBackend(Backend):
    """Adds what Feishu reports about the owner: read cursors, edits, recalls, and messages that were never pushed."""

    def __init__(self):
        super().__init__()
        self.read = {}
        self.last = {}
        self.pages = {}
        self.threads = {}
        self.states = {}  # message id -> fields its fetched copy carries
        self.broken = set()  # calls that fail
        self.calls = []
        self.on_send = None

    def _call(self, name):
        self.calls.append(name)
        if name in self.broken:
            raise RateLimitedError()

    def chat_cursors(self, chats):
        self._call("chat_cursors")
        return {c: (self.read.get(c, 0), self.last.get(c, 0)) for c in chats if self.read.get(c, 0) is not None}

    def history(self, chat, positions):
        self._call("history")
        return [m for m in super().history(chat, positions) if m["chat"] == chat]

    def thread_messages(self, chat, thread_id, *, before=0, limit=30):
        self._call("thread_messages")
        return {"messages": self.pages.get(thread_id, [])[-limit:]}

    def thread_cursors(self, threads):
        self._call("thread_cursors")
        return {t: self.threads[t] for t in threads if t in self.threads}

    def owner_reactions(self, ids):
        self._call("owner_reactions")
        return super().owner_reactions(ids)

    def messages_by_ids(self, chat, ids):
        self._call("messages_by_ids")
        return [dict({"id": i, "chat": chat}, **self.states.get(i, {})) for i in ids]

    def send(self, *args, **kwargs):
        if self.on_send:
            self.on_send()
        return super().send(*args, **kwargs)


class PaceCase(unittest.TestCase):
    debounce = DEBOUNCE

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.now = time.time()
        self.position = 100
        self.sent = 0
        self.backend = PaceBackend()
        self.hub = test_agent.ChannelHub()
        self.c = self.connector()

    def connector(self, account=ME, **pace):
        """A signed-in, connected program over the same data directory; its pacing thread is the test itself."""
        c = Connector(self.backend, Store(os.path.join(self.dir.name, "x.db")), self.hub)
        self.addCleanup(c.close)
        c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(c.login_step({"step": "scan"})["done"])
        self.assertTrue(self.backend.linked_done.wait(5))
        c._catch_queue.join()
        c.guest_rules = GuestRules({"guest_dm_mode": "auto"})
        c.guest_dm_enabled = c.guest_dm_plain = True
        c.guest_dm_allowed_senders = frozenset((GUEST, OTHER))
        c.guest_groups = frozenset((GROUP,))
        c.configure_guest_pace(DELAY, COOLDOWN, self.debounce, 24, 2000)
        c.guest_pace._clock = lambda: self.now
        c.guest_pace.resume(account)
        return c

    def restart(self, **kwargs):
        self.c.close()
        self.backend.linked_done.clear()
        self.c = self.connector(**kwargs)

    # What happens in Feishu

    def visit(self, mid, text="a question", chat=CHAT, sender=GUEST, topic="", **kwargs):
        self.position += 1
        fields = {"position": -1, "root": topic, "in_topic": True} if topic else {"position": self.position}
        m = message(mid, chat, sender=sender, text=text, at=self.now, **dict(fields, **kwargs))
        if chat == GROUP:
            m.update(text=OWNER_LABEL + " " + text, chat_kind="group",
                     mentions=[{"id": ME, "start": 0, "end": len(OWNER_LABEL), "label": OWNER_LABEL}])
        if not topic:
            self.backend.last[chat] = m["position"]
        self.c._on_live(m)
        return m

    def owner_writes(self, mid="own1", text="I am here", chat=CHAT, topic="", pushed=True, **kwargs):
        """The account's own message; with pushed=False the long connection never delivers it."""
        self.position += 1
        fields = {"position": -1, "root": topic, "in_topic": True} if topic else {"position": self.position}
        m = message(mid, chat, sender=ME, text=text, **dict(dict(fields, at=self.now), **kwargs))
        if chat == GROUP:
            m["chat_kind"] = "group"
        if topic:
            self.backend.pages.setdefault(topic, []).append(m)
        else:
            self.backend.last[chat], self.backend.older[m["position"]] = m["position"], m
        if pushed:
            self.c._on_live(m)
        return m

    def ai_answers(self, request, text="an answer", ref=None, echo=True, **changes):
        """The hub's answer to a request, and its copy coming back on the long connection."""
        self.sent += 1
        self.backend.send_result = "ai%d" % self.sent
        out = self.c.channel_send(dict({"ref": ref or "larkxdm:" + request, "text": text, "kind": "answer",
                                        "reply_to": request}, **changes))
        if echo and out.get("message_id"):
            row, call = self.c.store.message(request), self.backend.sent_calls[-1]
            self.owner_writes(out["message_id"], call["text"], chat=row["chat"],
                              topic=row["root"] if row["in_topic"] else "")
        return out

    # Time

    def tick(self):
        wait = self.c.guest_pace.tick()
        for t in threading.enumerate():
            if t.name == "larkx-guest":
                t.join(5)
        return wait

    def pass_time(self, seconds):
        until, steps = self.now + seconds, 0
        while True:
            wait = self.tick()
            if wait is None or self.now + wait > until:
                break
            self.now += wait
            steps += 1
            self.assertLess(steps, 5000, "the pacing thread would spin")
        self.now = until
        self.tick()

    # What came of it

    def handed(self):
        return [p["message"]["id"] for p in self.hub.received]

    def texts(self):
        return [p["message"]["text"] for p in self.hub.received]

    def paused(self):
        """Whether the owner has the conversation: a new request now is not even kept waiting."""
        convs = self.c.guest_pace._convs
        return any(c.cooldown_until > self.now for c in convs.values())

    def hosted(self, mid="g1", **kwargs):
        """Brings a conversation to its first AI answer."""
        self.visit(mid, **kwargs)
        self.pass_time(DELAY)
        self.assertEqual(self.handed()[-1], mid)
        self.ai_answers(mid)
        self.tick()

    def assert_pause_then_a_new_wait(self, before, **kwargs):
        """After the owner showed up: silent for the cooldown, then the full delay again."""
        self.assertTrue(self.paused())
        self.visit("quiet", **kwargs)
        self.pass_time(COOLDOWN)
        self.assertEqual(self.handed(), before)
        self.assertFalse(self.paused())
        self.visit("again", **kwargs)
        self.pass_time(DELAY - 1)
        self.assertEqual(self.handed(), before)
        self.pass_time(1)
        self.assertEqual(self.handed(), before + ["again"])


class WaitingTest(PaceCase):
    def test_a_first_request_waits_out_the_delay_and_goes_out_unchanged(self):
        m = self.visit("g1", "/agent when is the review?")
        self.pass_time(DELAY - 1)
        self.assertEqual(self.handed(), [])
        self.pass_time(1)
        self.assertEqual(self.handed(), ["g1"])
        paced = self.hub.received.pop()["message"]
        self.pass_time(5 * DELAY)
        self.assertEqual(self.handed(), [])
        # The same message without pacing gives the hub exactly the same request.
        self.hub.got.clear()
        self.c.guest_pace, pace = None, self.c.guest_pace
        self.c._maybe_guest_dm(m)
        self.assertTrue(self.hub.got.wait(2))
        self.c.guest_pace = pace
        self.assertEqual(paced, self.hub.received[-1]["message"])

    def test_messages_sent_while_waiting_become_one_request(self):
        self.visit("g1", "hello")
        self.pass_time(300)
        self.visit("g2", "/agent when is the review?")
        self.pass_time(300)
        self.visit("g3", "the one on Friday")
        self.pass_time(DELAY)
        # It goes out as the message that called the assistant, with everything said in order.
        self.assertEqual(self.handed(), ["g2"])
        self.assertEqual(self.texts(), ["hello\nwhen is the review?\nthe one on Friday"])
        self.assertEqual(self.hub.received[0]["message"]["guest"]["trigger"], "agent")

    def test_typing_at_the_deadline_is_let_finish_but_not_forever(self):
        self.visit("g1")
        self.pass_time(DELAY - 1)
        for i in range(20):
            self.visit("more%d" % i)
            self.pass_time(DEBOUNCE - 1)
        self.assertEqual(len(self.handed()), 1)
        first = self.hub.received[0]["message"]["text"].count("\n") + 1
        self.assertLessEqual((first - 1) * (DEBOUNCE - 1), STRETCH * DEBOUNCE + DEBOUNCE)
        self.assertGreater(first, 2)

    def test_a_redelivered_message_is_one_message(self):
        m = self.visit("g1")
        for _ in range(3):
            self.c._on_live(m)
            self.c.guest_pace.offer(m, "plain", "a question", {"id": "g1", "text": "a question"})
        self.pass_time(2 * DELAY)
        self.assertEqual(self.handed(), ["g1"])
        self.assertEqual(self.texts(), ["a question"])

    def test_a_message_the_visitor_takes_back_is_not_answered(self):
        self.visit("g1", "first")
        self.visit("g2", "second")
        self.backend.states["g1"] = {"recalled": True}
        self.pass_time(DELAY)
        self.assertEqual(self.texts(), ["second"])
        m = self.visit("o1", chat=OTHER_CHAT)
        self.c._on_live(dict(m, recalled=True))
        self.pass_time(2 * DELAY)
        self.assertEqual(self.handed(), ["g2"])
        self.assertFalse(self.paused())

    def test_a_refused_request_leaves_nothing_behind(self):
        with mock.patch.object(self.hub, "call", side_effect=RpcError("topic_miss", "guest_topic_ignored")):
            self.visit("g1")
            self.pass_time(DELAY)
        self.assertEqual(self.c.guest_pace._convs, {})
        self.assertEqual(self.c.store.guest_pace(ME), [])

    def test_merge_keeps_the_newest_that_fit(self):
        def entry(ident, request, trigger="plain"):
            return {"id": ident, "request": request, "trigger": trigger, "message": {"id": ident, "text": request or "-"}}
        rows = [entry("a", "a" * 50), entry("b", "b" * 30), entry("c", "c" * 10, "agent"), entry("d", "d" * 40)]
        ident, sent = merge(rows, 90)
        self.assertEqual((ident, sent["id"]), ("c", "c"))
        self.assertEqual(sent["text"], "b" * 30 + "\n" + "c" * 10 + "\n" + "d" * 40)
        self.assertEqual(merge([entry("a", "")], 90), ("a", {"id": "a", "text": "-"}))
        self.assertEqual(merge([entry("a", "x" * 200)], 90)[1]["text"], "x" * 200)


class OwnerWhileWaitingTest(PaceCase):
    def assert_cancelled(self, **kwargs):
        self.pass_time(POLL_SECONDS)
        self.assertEqual(self.handed(), [])
        self.assert_pause_then_a_new_wait([], **kwargs)

    def test_the_owner_writes(self):
        self.visit("g1")
        self.pass_time(600)
        self.owner_writes()
        self.assertTrue(self.paused(), "noticed at once, not at the next poll")
        self.assert_cancelled()

    def test_the_owner_answers_in_a_topic_opened_under_the_message(self):
        self.visit("g1")
        self.owner_writes(topic="g1")
        self.assertTrue(self.paused())

    def test_the_owner_sends_a_picture(self):
        self.visit("g1")
        self.owner_writes(text="[image]", msg_type="IMAGE", media=[{"kind": "image", "key": "k"}])
        self.assertTrue(self.paused())

    def test_the_owner_reacts(self):
        self.visit("g1")
        self.pass_time(600)
        self.backend.owner_reacted["g1"] = ["THUMBSUP"]
        self.assert_cancelled()

    def test_automatic_reaction_is_not_the_owner_while_owner_typing_reaction_is(self):
        self.c.auto_react_enabled = True
        self.c.auto_react_emoji = "OK"
        self.visit("g1")
        self.assertTrue(self.c.store.claim_send("auto-react:g1")[0])
        self.backend.owner_reacted["g1"] = ["OK"]
        self.pass_time(60)
        self.c.store.finish_send("auto-react:g1", "OK")
        self.pass_time(60)
        self.assertFalse(self.paused())
        self.backend.owner_reacted["g1"] = ["OK", "Typing"]
        self.pass_time(POLL_SECONDS)
        self.assertTrue(self.paused())

    def test_auto_react_and_guest_marker_exclusion_is_case_insensitive_and_preserves_original_keys(self):
        from larkx_persona.connector import normalize_auto_react_emoji
        self.assertEqual(normalize_auto_react_emoji(True), "OK")
        self.assertEqual(normalize_auto_react_emoji("typing"), "typing")

        self.c.auto_react_enabled = True
        self.c.auto_react_emoji = "typing"
        self.visit("g1")
        self.assertTrue(self.c.store.claim_send("auto-react:g1")[0])
        self.c.store.finish_send("auto-react:g1", "typing")
        self.c._guest_markers["g1"] = "onit"
        self.backend.owner_reacted["g1"] = ["Typing", "OnIt"]
        self.pass_time(60)
        self.assertFalse(self.paused())
        self.assertEqual(self.c.guest_pace._by_owner("g1", ["Typing", "OnIt", "ThumbsUp"]), ["ThumbsUp"])
        self.backend.owner_reacted["g1"] = ["Typing", "OnIt", "ThumbsUp"]
        self.pass_time(POLL_SECONDS)
        self.assertTrue(self.paused())

    def test_looking_back_does_not_use_up_an_awaited_forward(self):
        self.c.on_message(message("old", CHAT, 1, sender=ME, text="forwarded text", at=self.now - 9000))
        self.c._remember_forward_echo({"account": ME, "chat": CHAT, "id": "", "texts": {"forwarded text"},
                                       "expires": None, "matched": False})
        self.visit("g1")
        self.pass_time(60)
        self.assertEqual(len(self.c._pending_forward_echoes), 1)

    def test_the_owner_reads_the_message(self):
        for when in ("at once", "later", "right before the deadline"):
            with self.subTest(when=when):
                self.hub.received.clear()
                chat = "c_" + when.replace(" ", "_")
                m = self.visit("m_" + chat, chat=chat)
                self.backend.read[chat] = m["position"] - 1
                self.pass_time({"at once": 0, "later": 300, "right before the deadline": DELAY - 1}[when])
                self.assertFalse(self.paused())
                self.backend.read[chat] = m["position"]
                self.pass_time(POLL_SECONDS)
                self.assertTrue(self.paused())
                self.assertEqual(self.handed(), [])
                self.pass_time(2 * COOLDOWN)
                self.assertEqual(self.handed(), [])

    def test_reading_is_followed_by_the_cooldown_and_a_new_wait(self):
        m = self.visit("g1")
        self.backend.read[CHAT] = m["position"]
        self.assert_cancelled()

    def test_the_owner_edits_recalls_or_reacts_to_an_earlier_answer(self):
        for sign in ("edit", "recall", "react"):
            with self.subTest(sign=sign):
                chat, mid = "c_" + sign, "m_" + sign
                self.hosted(mid, chat=chat)
                answer, before = "ai%d" % self.sent, self.handed()
                self.pass_time(25 * 3600)
                # What the old answer carries by now is history and says nothing.
                self.backend.owner_reacted[answer] = ["DONE"]
                self.backend.states[answer] = {"edit_mark": "1:1600000000000"}
                self.visit("next_" + sign, chat=chat)
                self.pass_time(300)
                self.assertFalse(self.paused())
                if sign == "edit":
                    self.backend.states[answer] = {"edit_mark": "2:1700000000000"}
                elif sign == "recall":
                    self.backend.states[answer] = {"edit_mark": "1:1600000000000", "recalled": True}
                else:
                    self.backend.owner_reacted[answer] = ["DONE", "THUMBSUP"]
                self.pass_time(POLL_SECONDS)
                self.assertTrue(self.paused())
                self.pass_time(COOLDOWN + DELAY)
                self.assertEqual(self.handed(), before)

    def test_a_message_from_before_the_request_does_not_count(self):
        self.now += 100
        self.visit("g1")
        self.owner_writes("old", at=self.now - 50)
        self.assertFalse(self.paused())
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), ["g1"])

    def test_no_cooldown_still_cancels(self):
        self.c.guest_pace.cooldown = 0
        self.visit("g1")
        self.owner_writes()
        self.assertFalse(self.paused())
        self.pass_time(2 * DELAY)
        self.assertEqual(self.handed(), [])
        self.visit("g2")
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), ["g2"])

    def test_the_owner_going_on_extends_the_cooldown(self):
        self.visit("g1")
        self.owner_writes()
        self.pass_time(COOLDOWN - 60)
        self.owner_writes("own2")
        self.pass_time(COOLDOWN - 60)
        self.assertTrue(self.paused())
        self.pass_time(60)
        self.assertFalse(self.paused())


class ReadPositionLimitsTest(PaceCase):
    """What a read position can and cannot tell, in the main stream and in topics."""

    def test_our_own_answer_moving_the_cursor_is_not_the_owner_reading(self):
        self.hosted("g1", chat=GROUP)
        waiting = self.visit("o1", chat=GROUP, sender=OTHER)
        self.pass_time(60)
        follow = self.visit("g2", chat=GROUP)
        self.pass_time(DEBOUNCE)
        self.assertEqual(self.handed(), ["g1", "g2"])
        self.ai_answers("g2")
        answer = self.c.store.message("ai2")
        self.assertGreater(answer["position"], waiting["position"])
        self.backend.read[GROUP] = answer["position"]
        self.pass_time(120)
        self.assertFalse(self.paused())
        self.assertGreater(answer["position"], follow["position"])
        # Past our own answer it was somebody else, and the account is the owner's.
        self.backend.read[GROUP] = answer["position"] + 1
        self.pass_time(120)
        self.assertTrue(self.paused())

    def test_an_answer_whose_copy_is_not_here_yet_may_be_what_moved_the_cursor(self):
        self.visit("g1", chat=GROUP)
        self.pass_time(DELAY - 60)
        self.visit("o1", chat=GROUP, sender=OTHER)
        self.pass_time(60)
        self.ai_answers("g1", echo=False)
        self.backend.read[GROUP] = self.position + 1
        self.pass_time(POLL_SECONDS)
        self.assertFalse(self.paused())
        self.owner_writes("ai1", self.backend.sent_calls[-1]["text"], chat=GROUP)
        self.pass_time(POLL_SECONDS)
        self.assertFalse(self.paused())
        self.backend.read[GROUP] = self.position + 1
        self.pass_time(POLL_SECONDS)
        self.assertTrue(self.paused())

    def test_an_answer_from_before_the_message_does_not_hide_a_read(self):
        self.visit("g1", chat=GROUP)
        self.pass_time(DELAY)
        self.ai_answers("g1", echo=False)  # its position is never learned
        self.pass_time(60)
        waiting = self.visit("o1", chat=GROUP, sender=OTHER)
        self.pass_time(60)
        self.assertFalse(self.paused())
        self.backend.read[GROUP] = waiting["position"]
        self.pass_time(POLL_SECONDS)
        self.assertTrue(self.paused())

    def test_a_look_during_our_own_send_is_no_evidence(self):
        self.visit("g1")
        self.pass_time(DELAY)
        self.visit("g2")

        def sending():
            # Feishu has our answer and moved the position; neither its id nor its copy is here yet.
            self.backend.read[CHAT] = self.position + 10
            self.now += POLL_SECONDS
            self.tick()
        self.backend.on_send = sending
        self.ai_answers("g1", echo=False)
        self.backend.on_send = None
        self.assertFalse(self.paused())
        self.pass_time(DEBOUNCE + POLL_SECONDS)
        self.assertEqual(self.handed(), ["g1", "g2"])

    def test_a_look_that_outlasts_our_own_send_is_no_evidence_either(self):
        self.hosted("g1", chat=GROUP)
        self.visit("g2", chat=GROUP)
        self.pass_time(DEBOUNCE)
        self.visit("o1", chat=GROUP, sender=OTHER)
        self.pass_time(1)
        looking, sent, cursors = threading.Event(), threading.Event(), self.backend.chat_cursors

        def slow(chats):
            self.backend.read[GROUP] = self.position + 1  # moved by the answer now on its way
            found = cursors(chats)
            looking.set()
            sent.wait(5)
            return found
        look = threading.Thread(target=lambda: (setattr(self, "now", self.now + POLL_SECONDS), self.tick()))

        def sending():
            look.start()
            looking.wait(5)
        self.backend.on_send = sending
        with mock.patch.object(self.backend, "chat_cursors", side_effect=slow):
            self.ai_answers("g2")
            sent.set()
            look.join(5)
        self.backend.on_send = None
        self.assertFalse(self.paused())

    def test_a_hold_notice_or_refusal_moving_the_cursor_is_not_the_owner(self):
        for where in ("main", "topic"):
            for kind in ("notice", "refusal"):
                with self.subTest(where=where, kind=kind):
                    name = "%s_%s" % (where, kind)
                    topic = "root_" + name if where == "topic" else ""
                    self.visit("a_" + name, chat=GROUP, topic=topic)
                    self.pass_time(DELAY - 60)
                    self.backend.threads[topic] = (4, 5)
                    self.visit("b_" + name, chat=GROUP, sender=OTHER, topic=topic)
                    self.pass_time(60)
                    self.assertIn("a_" + name, self.handed())
                    if kind == "notice":
                        self.ai_answers("a_" + name, "one moment", ref=HOLD_NOTICE_REF + "a_" + name, echo=False)
                    else:
                        self.backend.send_result = "refusal_" + name
                        self.c._send_guest_refusal(self.c.store.message("a_" + name), "not now")
                    self.backend.read[GROUP], self.backend.threads[topic] = self.position + 1, (6, 6)
                    self.pass_time(2 * POLL_SECONDS)
                    self.assertFalse(self.paused())
                    self.backend.read[GROUP] = 0
                    self.pass_time(2 * DELAY)
                    self.assertIn("b_" + name, self.handed())
                    self.pass_time(25 * 3600)

    def test_the_chat_cursor_says_nothing_about_a_topic(self):
        self.backend.read[CHAT] = 10 ** 6
        self.visit("t1", topic="root1")
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), ["t1"])
        self.assertNotIn("chat_cursors", self.backend.calls)

    def test_a_topic_cursor_counts_only_when_seen_moving_past_the_message(self):
        self.backend.threads["root1"] = (4, 5)
        self.visit("t1", topic="root1")
        self.pass_time(300)
        self.assertFalse(self.paused())
        self.backend.threads["root1"] = (5, 5)
        self.pass_time(POLL_SECONDS)
        self.assertTrue(self.paused())
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), [])

    def test_a_topic_read_when_first_looked_at_or_without_a_cursor_stays_undecided(self):
        self.backend.threads["root1"] = (5, 5)
        self.visit("t1", topic="root1")
        self.visit("t2", topic="root2")
        self.pass_time(DELAY)
        self.assertEqual(sorted(self.handed()), ["t1", "t2"])

    def test_the_other_signs_still_work_in_a_topic(self):
        self.visit("t1", topic="root1")
        self.visit("t2", topic="root2")
        self.visit("t3", topic="root3")
        self.owner_writes(topic="root1")
        self.backend.owner_reacted["t2"] = ["OK"]
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), ["t3"])

    def test_a_topic_cursor_that_cannot_be_read_does_not_hold_a_request(self):
        self.backend.broken.add("thread_cursors")
        self.visit("t1", topic="root1")
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), ["t1"])

    def test_an_unreadable_chat_cursor_holds_the_request_until_it_is_dropped(self):
        for name, breaking in (("failing", lambda: self.backend.broken.add("chat_cursors")),
                               ("missing", lambda: self.backend.read.update({CHAT: None}))):
            with self.subTest(name=name):
                breaking()
                self.visit("g_" + name)
                self.pass_time(DELAY + OVERDUE_SECONDS + 2 * POLL_SECONDS)
                self.assertEqual(self.handed(), [])
                self.assertEqual(self.c.guest_pace._convs, {})
                self.backend.broken.clear()
                self.backend.read.clear()
                self.pass_time(DELAY)
                self.assertEqual(self.handed(), [])

    def test_a_short_outage_only_delays(self):
        self.visit("g1")
        self.pass_time(DELAY - 1)
        self.backend.broken.add("chat_cursors")
        self.pass_time(2 * POLL_SECONDS)
        self.assertEqual(self.handed(), [])
        self.backend.broken.clear()
        self.pass_time(POLL_SECONDS)
        self.assertEqual(self.handed(), ["g1"])

    def test_unreadable_reactions_do_not_stop_an_answer_for_good(self):
        self.backend.broken.update(("owner_reactions", "messages_by_ids"))
        self.visit("g1")
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), [])
        self.pass_time(3 * POLL_SECONDS)
        self.assertEqual(self.handed(), ["g1"])
        self.assertEqual(sum("looking for the owner" in line for line in self.hub.logs), 1)


class NotPushedTest(PaceCase):
    """The owner's messages the long connection did not deliver: it was down, or skipped one."""

    def test_in_the_main_stream(self):
        for hosted in (False, True):
            for restart in (False, True):
                with self.subTest(hosted=hosted, restart=restart):
                    chat = "c_%d%d" % (hosted, restart)
                    if hosted:
                        self.hosted("m_" + chat, chat=chat)
                    else:
                        self.visit("m_" + chat, chat=chat)
                    before = self.handed()
                    self.owner_writes("own_" + chat, chat=chat, pushed=False)
                    if restart:
                        self.restart()
                    # Somebody else's message is pushed again, so the newest position alone shows no gap.
                    self.visit("next_" + chat, chat=chat)
                    self.pass_time(DEBOUNCE if hosted else DELAY)
                    self.assertEqual(self.handed(), before)
                    self.assertTrue(self.paused())
                    self.pass_time(COOLDOWN)

    def test_in_a_topic(self):
        for hosted in (False, True):
            for restart in (False, True):
                with self.subTest(hosted=hosted, restart=restart):
                    topic = "root_%d%d" % (hosted, restart)
                    if hosted:
                        self.hosted("m_" + topic, topic=topic)
                    else:
                        self.visit("m_" + topic, topic=topic)
                    before = self.handed()
                    self.owner_writes("own_" + topic, topic=topic, pushed=False)
                    if restart:
                        self.restart()
                    self.visit("next_" + topic, topic=topic)
                    self.pass_time(DEBOUNCE if hosted else DELAY)
                    self.assertEqual(self.handed(), before)
                    self.assertTrue(self.paused())
                    self.pass_time(COOLDOWN)

    def test_a_request_that_comes_due_during_a_look_gets_one_of_its_own(self):
        self.visit("t1", topic="root1")
        self.pass_time(DELAY - POLL_SECONDS - 1)
        self.owner_writes(topic="root1", pushed=False)
        reactions = self.backend.owner_reactions

        def slow(ids):
            self.now += 2 * POLL_SECONDS
            return reactions(ids)
        with mock.patch.object(self.backend, "owner_reactions", side_effect=slow):
            self.now += 1  # the last regular look, before the delay is over
            self.tick()
        self.assertGreater(self.now, self.c.guest_pace._convs[(CHAT, "root1")].visitors[GUEST].opened + DELAY)
        self.assertEqual(self.handed(), [])
        self.pass_time(1)
        self.assertEqual(self.handed(), [])
        self.assertTrue(self.paused())

    def test_the_cooldown_runs_from_when_the_owner_wrote(self):
        self.visit("g1")
        self.owner_writes(pushed=False)
        self.now += 600
        self.tick()
        self.assertTrue(self.paused())
        self.pass_time(COOLDOWN - 600)
        self.assertFalse(self.paused())

    def test_what_cannot_be_looked_up_holds_every_request(self):
        self.hosted()
        self.hosted("t1", topic="root1")
        before = self.handed()
        self.backend.broken.update(("history", "thread_messages"))
        self.owner_writes(pushed=False)
        self.visit("g2")
        self.visit("t2", topic="root1")
        self.pass_time(DEBOUNCE + 5 * POLL_SECONDS)
        self.assertEqual(self.handed(), before)
        self.backend.broken.clear()
        self.pass_time(POLL_SECONDS)
        self.assertEqual(self.handed(), before + ["t2"])

    def test_a_closed_gap_is_not_looked_up_again(self):
        self.visit("g1")
        self.position += 3  # recalled or invisible: Feishu counts them and returns nothing
        self.visit("g2")
        self.pass_time(DELAY)
        self.assertEqual(self.backend.calls.count("history"), 1)
        self.assertEqual(self.handed(), ["g2"])

    def test_our_own_answer_that_was_not_pushed_is_still_ours(self):
        self.visit("g1")
        self.pass_time(DELAY)
        out = self.ai_answers("g1", echo=False)
        self.owner_writes(out["message_id"], self.backend.sent_calls[-1]["text"], pushed=False)
        self.visit("g2")
        self.pass_time(DEBOUNCE)
        self.assertEqual(self.handed(), ["g1", "g2"])


class HostedTest(PaceCase):
    def test_follow_ups_skip_the_delay_and_wait_out_the_debounce(self):
        self.hosted()
        self.visit("g2", "and on Monday?")
        self.pass_time(DEBOUNCE - 5)
        self.visit("g3", "or Tuesday?")
        self.pass_time(DEBOUNCE - 1)
        self.assertEqual(self.handed(), ["g1"])
        self.pass_time(1)
        self.assertEqual(self.handed(), ["g1", "g3"])
        self.assertEqual(self.texts()[-1], "and on Monday?\nor Tuesday?")
        self.ai_answers("g3")
        self.visit("g4")
        self.pass_time(DEBOUNCE)
        self.assertEqual(self.handed(), ["g1", "g3", "g4"])

    def test_our_answer_is_not_the_owner(self):
        # Told apart by the kept message id alone: this copy came back without the disclosure.
        self.visit("g1")
        self.pass_time(DELAY)
        out = self.ai_answers("g1", echo=False)
        self.owner_writes(out["message_id"], "an answer")
        self.assertFalse(self.paused())
        # And by the disclosure alone, when the copy is faster than the id.
        self.visit("g2")
        self.pass_time(DEBOUNCE)
        self.backend.on_send = lambda: self.owner_writes("ai2", "an answer\n" + AGENT_SUFFIX)
        self.ai_answers("g2", echo=False)
        self.backend.on_send = None
        self.pass_time(600)
        self.assertFalse(self.paused())
        self.visit("g3")
        self.pass_time(DEBOUNCE)
        self.assertEqual(self.handed(), ["g1", "g2", "g3"])

    def test_handing_a_request_over_is_not_yet_hosting(self):
        self.visit("g1")
        self.pass_time(DELAY)
        self.visit("g2")
        self.pass_time(DELAY - 1)
        self.assertEqual(self.handed(), ["g1"])
        self.pass_time(1)
        self.assertEqual(self.handed(), ["g1", "g2"])

    def test_a_follow_up_during_the_first_turn_goes_out_after_its_answer(self):
        self.visit("g1")
        self.pass_time(DELAY)
        self.visit("g2")
        self.pass_time(40)
        self.assertEqual(self.handed(), ["g1"])
        self.ai_answers("g1")
        self.tick()
        self.assertEqual(self.handed(), ["g1", "g2"])

    def test_a_busy_hub_gets_the_request_again(self):
        self.hosted()
        self.visit("g2")
        self.pass_time(DEBOUNCE)
        self.visit("g3")
        real, busy = self.hub.call, []

        def call(method, params):
            if method == "channel.receive" and len(busy) < 3:
                busy.append(params["message"]["id"])
                raise RpcError("still answering", "guest_busy")
            return real(method, params)
        with mock.patch.object(self.hub, "call", side_effect=call):
            self.pass_time(BUSY_SECONDS + 4 * POLL_SECONDS)
        self.assertEqual(busy, ["g3"] * 3)
        self.assertEqual(self.handed(), ["g1", "g2", "g3"])

    def test_an_answer_or_notice_during_the_next_handover_does_not_lose_it(self):
        for kind in ("answer", "notice"):
            with self.subTest(kind=kind):
                chat = "c_" + kind
                self.hosted("a_" + kind, chat=chat)
                self.visit("b_" + kind, chat=chat)
                self.pass_time(DEBOUNCE)
                self.visit("c_" + kind, "do not lose me", chat=chat)
                real, busy, kept = self.hub.call, [], []

                def call(method, params):
                    if method == "channel.receive" and not busy:
                        busy.append(params["message"]["id"])
                        self.ai_answers("b_" + kind, **({} if kind == "answer" else
                                                       {"ref": HOLD_NOTICE_REF + "b_" + kind}))
                        kept.append(str(self.c.store.guest_pace(ME)))
                        raise RpcError("still answering", "guest_busy")
                    return real(method, params)
                with mock.patch.object(self.hub, "call", side_effect=call):
                    self.pass_time(BUSY_SECONDS + 2 * POLL_SECONDS)
                self.assertEqual(busy, ["c_" + kind])
                self.assertIn("do not lose me", kept[0], "a stop right now must not lose it either")
                self.assertEqual((self.handed()[-1], self.texts()[-1]), ("c_" + kind, "do not lose me"))

    def test_a_slow_handover_is_waited_for(self):
        self.hosted()
        self.visit("g2")
        entered, go, real = threading.Event(), threading.Event(), self.hub.call

        def call(method, params):
            if method == "channel.receive" and params["message"]["id"] == "g2":
                entered.set()
                go.wait(5)
            return real(method, params)
        with mock.patch.object(self.hub, "call", side_effect=call):
            self.now += DEBOUNCE
            self.c.guest_pace.tick()
            self.assertTrue(entered.wait(5))
            self.visit("g3")
            self.now += 5 * BUSY_SECONDS
            for _ in range(3):
                self.assertGreater(self.c.guest_pace.tick(), 0)
            time.sleep(0.1)
            self.assertEqual(self.handed(), ["g1"])
            go.set()
            self.pass_time(1)
        self.assertEqual(self.handed(), ["g1", "g2", "g3"])

    def test_reading_along_does_not_end_hosting(self):
        self.hosted()
        self.backend.read[CHAT] = 10 ** 6
        self.visit("g2")
        self.pass_time(DEBOUNCE)
        self.assertEqual(self.handed(), ["g1", "g2"])

    def test_the_owner_writes(self):
        self.hosted()
        self.owner_writes()
        self.assert_pause_then_a_new_wait(["g1"])

    def test_the_owner_reacts_to_the_visitor_or_to_an_answer(self):
        for target in ("visitor", "answer"):
            with self.subTest(target=target):
                chat, mid = "c_" + target, "m_" + target
                self.hosted(mid, chat=chat)
                self.backend.owner_reacted[mid if target == "visitor" else "ai%d" % self.sent] = ["THUMBSUP"]
                self.pass_time(60)
                self.assertTrue(self.paused())
                self.pass_time(COOLDOWN)

    def test_the_owner_recalls_an_answer(self):
        self.hosted()
        self.backend.states["ai1"] = {"recalled": True}
        self.pass_time(60)
        self.assert_pause_then_a_new_wait(["g1"])

    def test_the_owner_edits_an_answer(self):
        self.backend.states["ai1"] = {"edit_mark": "1:1"}  # whatever an untouched message carries
        self.hosted()
        self.pass_time(300)
        self.assertFalse(self.paused())
        self.backend.states["ai1"] = {"edit_mark": "2:1700000000000"}
        self.pass_time(60)
        self.assert_pause_then_a_new_wait(["g1"])

    def test_a_pushed_recall_or_edit_counts_at_once(self):
        for change in ({"recalled": True}, {"edit_mark": "1:1700000000000"}):
            with self.subTest(change=change):
                mid = "m%d" % self.sent
                self.hosted(mid, chat="c_" + mid)
                row = self.c.store.message("ai%d" % self.sent)
                self.c._on_live(dict(row, chat_kind="dm", **change) if "recalled" not in change
                                else dict(row, chat_kind="dm", recalled=True))
                self.assertTrue(self.paused())
                self.pass_time(COOLDOWN)

    def test_the_owner_is_noticed_right_before_a_follow_up_goes_out(self):
        self.hosted()
        self.pass_time(3600)
        self.visit("g2")
        self.pass_time(1)
        self.backend.owner_reacted["g2"] = ["OK"]
        self.pass_time(DEBOUNCE)
        self.assertEqual(self.handed(), ["g1"])

    def test_hosting_ends_after_the_idle_hours(self):
        self.hosted()
        self.pass_time(24 * 3600 - 60)
        self.visit("g2")
        self.pass_time(DEBOUNCE)
        self.assertEqual(self.handed(), ["g1", "g2"])
        self.ai_answers("g2")
        self.pass_time(24 * 3600)
        self.assertEqual(self.c.guest_pace._convs, {})
        self.visit("g3")
        self.pass_time(DELAY - 1)
        self.assertEqual(self.handed(), ["g1", "g2"])
        self.pass_time(1)
        self.assertEqual(self.handed(), ["g1", "g2", "g3"])


class NoDebounceTest(PaceCase):
    debounce = 0

    def test_follow_ups_go_out_at_once(self):
        self.hosted()
        self.visit("g2")
        self.tick()
        self.assertEqual(self.handed(), ["g1", "g2"])


class TakeoverDuringATurnTest(PaceCase):
    def test_an_answer_still_being_written_is_not_sent(self):
        for sign in ("writes", "reacts"):
            with self.subTest(sign=sign):
                chat, mid = "c_" + sign, "m_" + sign
                self.visit(mid, chat=chat)
                self.pass_time(DELAY)
                if sign == "writes":
                    self.owner_writes("own_" + sign, chat=chat)
                else:
                    self.backend.owner_reacted[mid] = ["OK"]
                    self.pass_time(POLL_SECONDS)
                self.assertEqual(self.ai_answers(mid), {"suppressed": True})
                self.pass_time(COOLDOWN)
                self.assertEqual(self.ai_answers(mid), {"suppressed": True})
        self.assertEqual(self.backend.sent_calls, [])

    def test_the_owner_writing_while_the_answer_waits_for_its_turn_to_be_sent(self):
        self.visit("g1")
        self.pass_time(DELAY)
        with self.c._session_lock:
            got = []
            answer = threading.Thread(target=lambda: got.append(self.ai_answers("g1")))
            answer.start()
            deadline = time.time() + 5
            while not self.c.store.claimed("channel:larkxdm:g1") and time.time() < deadline:
                time.sleep(0.01)
            self.owner_writes()
        answer.join(5)
        self.assertEqual(got, [{"suppressed": True}])
        self.assertEqual(self.backend.sent_calls, [])

    def test_an_answer_does_not_outlive_signing_out(self):
        self.visit("g1")
        self.pass_time(DELAY)
        self.c.logout({})
        self.backend.linked_done.clear()
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.assertEqual(self.ai_answers("g1"), {"suppressed": True})

    def test_it_stays_unsent_after_a_restart(self):
        self.visit("g1")
        self.pass_time(DELAY)
        self.owner_writes()
        self.restart()
        self.assertEqual(self.ai_answers("g1"), {"suppressed": True})

    def test_a_takeover_during_the_handover_stops_it(self):
        self.visit("g1")
        real = self.hub.call

        def call(method, params):
            if method == "channel.receive":
                self.owner_writes()
            return real(method, params)
        with mock.patch.object(self.hub, "call", side_effect=call):
            self.pass_time(DELAY)
        self.c.guest_pace._yielded.clear()
        self.assertTrue(self.c.guest_pace.yielded("g1"), "kept with the request")
        self.assertEqual(self.ai_answers("g1"), {"suppressed": True})

    def test_a_retried_handover_and_its_refusal_stop_too(self):
        self.visit("g1")
        tries = []

        def call(method, params):
            tries.append(method)
            self.owner_writes("own%d" % len(tries))
            raise RpcError("no computer", "guest_start_refused")
        with mock.patch.object(self.hub, "call", side_effect=call), \
                mock.patch("larkx_persona.connector.AGENT_RETRY_SECONDS", [0, 0]):
            self.pass_time(DELAY)
        self.assertEqual(tries, ["channel.receive"])
        self.assertEqual(self.backend.sent_calls, [])

    def test_a_draft_the_owner_approved_goes_out_and_the_conversation_stays_theirs(self):
        self.visit("g1")
        self.pass_time(DELAY)
        self.assertIn("message_id", self.ai_answers("g1", "one moment", ref=HOLD_NOTICE_REF + "g1"))
        self.pass_time(600)
        self.owner_writes()
        self.assertIn("message_id", self.ai_answers("g1", "approved"))
        self.assertTrue(self.paused())

    def test_no_hold_notice_after_the_owner_took_over_but_the_approved_draft_still_goes_out(self):
        self.visit("g1")
        self.pass_time(DELAY)
        self.owner_writes()
        self.assertEqual(self.ai_answers("g1", "one moment", ref=HOLD_NOTICE_REF + "g1"), {"suppressed": True})
        self.assertIn("message_id", self.ai_answers("g1", "approved"))

    def test_a_hold_notice_is_not_an_answer(self):
        self.visit("g1")
        self.pass_time(DELAY)
        self.ai_answers("g1", "one moment", ref=HOLD_NOTICE_REF + "g1")
        self.visit("g2")
        self.pass_time(DELAY - 1)
        self.assertEqual(self.handed(), ["g1"])
        # The approved draft is.
        self.ai_answers("g1", "approved")
        self.tick()
        self.assertEqual(self.handed(), ["g1", "g2"])

    def test_a_repeated_send_of_an_answer_changes_nothing(self):
        self.hosted()
        self.owner_writes()
        self.pass_time(COOLDOWN)
        sent = len(self.backend.sent_calls)
        self.assertEqual(self.c.channel_send({"ref": "larkxdm:g1", "text": "an answer", "kind": "answer",
                                              "reply_to": "g1"}), {"message_id": "ai1"})
        self.assertEqual(len(self.backend.sent_calls), sent)
        self.assertEqual(self.c.guest_pace._convs, {})


class IsolationTest(PaceCase):
    def test_chats_and_topics_do_not_touch_each_other(self):
        self.visit("g1")
        self.visit("t1", topic="root1")
        self.visit("t2", topic="root2")
        self.visit("o1", chat=OTHER_CHAT, sender=OTHER)
        self.owner_writes(topic="root1")
        self.pass_time(DELAY)
        self.assertEqual(sorted(self.handed()), ["g1", "o1", "t2"])
        self.ai_answers("t2")
        self.visit("t3", topic="root2")
        self.visit("t4", topic="root3")
        self.visit("o2", chat=OTHER_CHAT, sender=OTHER)
        self.pass_time(DEBOUNCE)
        self.assertEqual(sorted(self.handed()), ["g1", "o1", "t2", "t3"])

    def test_visitors_of_a_group_wait_apart_and_yield_together(self):
        self.hosted("g1", chat=GROUP)
        self.visit("o1", "from another", chat=GROUP, sender=OTHER)
        self.visit("g2", "a follow-up", chat=GROUP)
        self.pass_time(DEBOUNCE)
        self.assertEqual(self.handed(), ["g1", "g2"])
        self.assertEqual(self.texts()[-1], "a follow-up")
        self.owner_writes(chat=GROUP)
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), ["g1", "g2"])
        self.assertEqual(self.ai_answers("g2"), {"suppressed": True})


class RestartTest(PaceCase):
    def test_a_wait_goes_on(self):
        self.visit("g1")
        self.pass_time(600)
        self.restart()
        self.pass_time(299)
        self.assertEqual(self.handed(), [])
        self.pass_time(1)
        self.assertEqual(self.handed(), ["g1"])
        self.assertEqual(self.texts(), ["a question"])

    def test_due_while_away_goes_out_once_unless_long_overdue(self):
        self.visit("g1")
        self.now += DELAY + 60
        self.restart()
        self.pass_time(0)
        self.restart()
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), ["g1"])
        self.visit("o1", chat=OTHER_CHAT)
        self.now += DELAY + OVERDUE_SECONDS
        self.restart()
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), ["g1"])

    def test_a_topic_read_while_away_counts(self):
        self.backend.threads["root1"] = (4, 5)
        self.visit("t1", topic="root1")
        self.pass_time(60)
        self.backend.threads["root1"] = (5, 5)
        self.restart()
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), [])
        self.assertTrue(self.paused())

    def test_hosting_and_the_cooldown_survive(self):
        self.hosted()
        self.hosted("o1", chat=OTHER_CHAT)
        self.owner_writes(chat=OTHER_CHAT)
        self.restart()
        self.visit("g2")
        self.visit("o2", chat=OTHER_CHAT)
        self.pass_time(DEBOUNCE)
        self.assertEqual(self.handed(), ["g1", "o1", "g2"])

    def test_a_stop_before_the_hub_took_it_hands_the_same_request_over_again(self):
        self.visit("g1", "first")
        self.visit("g2", "second")
        with mock.patch.object(Connector, "_hand_over_guest", side_effect=SystemExit):
            with mock.patch("threading.excepthook"):
                self.pass_time(DELAY)
        self.assertEqual(self.handed(), [])
        self.restart()
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), ["g2"])
        self.assertEqual(self.texts(), ["first\nsecond"])

    def test_a_stop_after_the_hub_took_it_does_not(self):
        self.visit("g1")
        self.pass_time(DELAY)
        self.restart()
        self.pass_time(DELAY)
        self.assertEqual(self.handed(), ["g1"])
        self.assertIn("message_id", self.ai_answers("g1"))
        self.visit("g2")
        self.pass_time(DEBOUNCE)
        self.assertEqual(self.handed(), ["g1", "g2"])

    def test_another_account_and_unreadable_state_are_forgotten(self):
        self.visit("g1")
        self.c.store.save_guest_pace(ME, "c_bad", "", {"visitors": {"x": {"unknown": 1}}}, self.now)
        self.restart()
        self.assertEqual([r["chat"] for r in self.c.store.guest_pace(ME)], [CHAT])
        self.restart(account="u_somebody")
        self.assertEqual(self.c.store.guest_pace(ME), [])
        self.pass_time(2 * DELAY)
        self.assertEqual(self.handed(), [])

    def test_signing_out_forgets_what_waits(self):
        self.visit("g1")
        self.c.logout({})
        self.assertEqual(self.c.store.guest_pace(ME), [])
        self.pass_time(2 * DELAY)
        self.assertEqual(self.handed(), [])

    def test_the_text_does_not_outlive_the_handover(self):
        self.visit("g1", "synthetic body")
        self.assertIn("synthetic body", self.c.store.guest_pace(ME)[0]["state"])
        self.pass_time(DELAY)
        self.assertNotIn("synthetic body", self.c.store.guest_pace(ME)[0]["state"])


class ThreadedTest(unittest.TestCase):
    """The real thread and the real clock, with delays of a fraction of a second."""

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend, self.hub = PaceBackend(), test_agent.ChannelHub()
        self.c = Connector(self.backend, Store(os.path.join(self.dir.name, "x.db")), self.hub)
        self.addCleanup(self.c.close)
        self.c.guest_rules = GuestRules({"guest_dm_mode": "auto"})
        self.c.guest_dm_enabled = self.c.guest_dm_plain = True
        self.c.guest_dm_allowed_senders = frozenset((GUEST,))
        self.c.configure_guest_pace(0.4, 60, 0.1, 24, 2000)
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.assertTrue(self.backend.linked_done.wait(5))
        self.c._catch_queue.join()

    def test_messages_arriving_together_are_handed_over_once(self):
        threads = [threading.Thread(target=self.c._on_live, args=(message("g%d" % i, CHAT, i + 1, sender=GUEST),))
                   for i in range(12)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        self.assertEqual(self.hub.received, [])
        self.assertTrue(self.hub.got.wait(5))
        time.sleep(0.8)
        self.assertEqual(len(self.hub.received), 1)
        self.assertEqual(self.hub.received[0]["message"]["text"].count("\n"), 11)

    def test_the_owner_writing_cancels_and_close_leaves_no_thread(self):
        self.c._on_live(message("g1", CHAT, 1, sender=GUEST))
        self.c._on_live(message("own", CHAT, 2, sender=ME, at=time.time()))
        time.sleep(0.8)
        self.assertEqual(self.hub.received, [])
        self.c._on_live(message("g2", "c_wait", 1, sender=GUEST))
        began = time.time()
        self.c.close()
        self.assertLess(time.time() - began, 5)
        self.assertFalse([t for t in threading.enumerate() if t.name == "larkx-guest-pace"])

    def test_a_change_while_the_thread_works_is_not_slept_over(self):
        pace, again = GuestPace(self.c, 1), threading.Event()
        rounds = []

        def tick():
            rounds.append(1)
            if len(rounds) == 1:
                pace._stirred = False
                pace.wake()  # a request comes in after this round looked, before it sleeps
                return None
            pace._stirred = False
            again.set()
            return None
        with mock.patch.object(pace, "tick", side_effect=tick):
            thread = threading.Thread(target=pace.run, daemon=True)
            thread.start()
            self.assertTrue(again.wait(2))
            pace.close()
            thread.join(2)
        self.assertFalse(thread.is_alive())


class SettingsTest(unittest.TestCase):
    def initialize(self, config, prepare=None):
        with tempfile.TemporaryDirectory() as data:
            if prepare:
                store = Store(os.path.join(data, "larkx.db"))
                prepare(store)
                store.close()
            plugin = main.Plugin({"id": "larkx", "version": "0", "contributes": {}}, lambda *_: FixtureBackend())
            plugin.peer = mock.Mock()
            plugin.peer.call.return_value = {}
            plugin.initialize({"protocol": 1, "extension": {"data_dir": data}, "config": config})
            self.addCleanup(plugin.connector.close)
            pace, rows = plugin.connector.guest_pace, plugin.connector.store.guest_pace(ME)
            plugin.connector.close()
            return pace, rows

    def test_off_unless_a_delay_is_set(self):
        for config in ({}, {"guest_reply_delay_seconds": 0}, {"guest_reply_delay_seconds": None},
                       {"guest_reply_delay_seconds": True}, {"guest_reply_delay_seconds": "900"},
                       {"guest_owner_takeover_cooldown_seconds": 60, "guest_followup_debounce_seconds": 20}):
            with self.subTest(config=config):
                self.assertIsNone(self.initialize(config)[0])

    def test_turning_it_off_forgets_what_waited(self):
        def left(store):
            store.save_guest_pace(ME, CHAT, "", {"cooldown_until": 0, "visitors": {}}, time.time())
        self.assertEqual(self.initialize({}, left), (None, []))

    def test_the_settings_and_their_limits(self):
        pace, _ = self.initialize({"guest_reply_delay_seconds": 900})
        self.assertIsInstance(pace, GuestPace)
        self.assertEqual((pace.delay, pace.cooldown, pace.debounce, pace.idle_seconds, pace.question_chars),
                         (900, 1800, 0, 24 * 3600, 2000))
        pace, _ = self.initialize({
            "guest_reply_delay_seconds": 10 ** 9, "guest_owner_takeover_cooldown_seconds": 0,
            "guest_followup_debounce_seconds": 30, "guest_dm_conversation_idle_hours": 2,
            "guest_dm_question_max_chars": 500})
        self.assertEqual((pace.delay, pace.cooldown, pace.debounce, pace.idle_seconds, pace.question_chars),
                         (7200, 0, 30, 7200, 500))
        self.assertEqual([bounded(v, 7, 10) for v in (None, "3", True, float("nan"), -1, 3, 99)], [7, 7, 7, 7, 0, 3, 10])


class ReadStateBackendTest(unittest.TestCase):
    """What the pacing reads from Feishu, over canned responses."""

    def backend(self, responses):
        backend = RealBackend.__new__(RealBackend)
        backend._lark = None
        backend._client = mock.Mock()
        backend._client.api.side_effect = lambda name, params: responses(name, params)
        return backend

    def test_chat_cursors(self):
        backend = self.backend(lambda name, params: {
            "chats": {"1": {"id": "1", "readPosition": 7, "lastMessagePosition": 9}, "2": {"id": "2"},
                      "3": {"id": "3", "readPosition": 9}},
            "unauthorizedChatIds": ["3"]})
        self.assertEqual(backend.chat_cursors(["1", "2", "3", "4", "1"]), {"1": (7, 9), "2": (0, 0)})
        backend._client.api.assert_called_once_with("chats.PullChatsByIdsRequest", {"chatIds": ["1", "2", "3", "4"]})
        self.assertEqual(self.backend(lambda *_: None).chat_cursors(["1"]), {})
        self.assertEqual(backend.chat_cursors([]), {})

    def test_thread_cursors(self):
        backend = self.backend(lambda name, params: {"threads": {
            "1": {"id": "1", "readPosition": 3, "lastMessagePosition": 5},
            "9": {"id": "9", "rootMessageId": "2", "lastMessagePosition": 4},
            "3": {"id": "3", "readPosition": 3}}})
        self.assertEqual(backend.thread_cursors(["1", "2", "3"]), {"1": (3, 5), "2": (0, 4)})
        backend._client.api.assert_called_once_with(
            "thread.PullThreadsByIDsRequest", {"threadIds": ["1", "2", "3"], "lastMessageCount": 0})

    def test_only_an_edited_message_carries_a_mark(self):
        raw = {"msg_id": "1", "msg_type": 4, "msg_type_name": "TEXT", "chat_type": 1, "content": "x"}
        self.assertNotIn("edit_mark", normalize(raw, lambda *_: ""))
        self.assertNotIn("edit_mark", normalize(dict(raw, edit_version=0, edit_time=None), lambda *_: ""))
        self.assertEqual(normalize(dict(raw, edit_version=2, edit_time=17), lambda *_: "")["edit_mark"], "2:17")


if __name__ == "__main__":
    unittest.main()
