"""External outbound-sender echo registry and text normalization."""
import os
import random
import sys
import tempfile
import time
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import test_connector as tc
from larkx_persona.connector import Connector, echo_fingerprints
from larkx_persona.real import normalize
from larkx_persona.store import Store

ME = tc.ME
VISITOR = "u_visitor"


def echo_message(msg_id, chat, text, *, sender=ME, **extra):
    m = tc.message(msg_id, chat, 2, sender=sender, text=text)
    m.update(extra)
    return m


def delivery(ref="channel:r1", *, account=ME, chat="c1", text="answer", now=1_000_000.0, ttl=3600):
    return {"ref": ref, "account": account, "chat": chat, "fingerprint": echo_fingerprints(text).pop(),
            "extension": "example-sender", "created_at": now, "deadline": now + ttl}


class EchoTextTest(unittest.TestCase):
    def test_markdown_and_rich_text_readback_have_one_fingerprint(self):
        source = (
            "# Report\n"
            "- **done** `foo_bar` and [docs](https://example.com/a)\n"
            "1. first\n"
            "> quoted"
        )
        readback = "Report\ndone foo_bar and docs\n1. first\nquoted"
        self.assertEqual(echo_fingerprints(source), echo_fingerprints(readback))

    def test_whitespace_is_ignored(self):
        self.assertEqual(echo_fingerprints("hello   world\n\n\there"), echo_fingerprints("hello world here"))
        self.assertEqual(echo_fingerprints("第一段\n\n第二段"), echo_fingerprints("第一段第二段"))

    def test_different_words_never_match(self):
        self.assertNotEqual(echo_fingerprints("请确认订单号"),
                            echo_fingerprints("请确认订单号吗"))
        self.assertNotEqual(echo_fingerprints("meeting at 3"),
                            echo_fingerprints("meeting at 4"))
        self.assertNotEqual(echo_fingerprints("/agent deploy"),
                            echo_fingerprints("/agent deploy now"))

    def test_markdown_field_is_a_second_variant(self):
        forms = echo_fingerprints("Report", "## Report\n- **done**")
        self.assertIn("Report", forms)
        self.assertIn("Reportdone", forms)

    def test_empty_text_has_no_fingerprint(self):
        self.assertEqual(echo_fingerprints("   "), set())


# Rich-text element tags as larkx's decoder reads them.
T, P, AT, A, BOLD, ITALIC = 1, 3, 5, 6, 7, 8
H1, H2, H3, UL, OL, LI, QUOTE, CODE, CODE_BLOCK, HR, NATIVE = 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 49


def post_echo(msg_id, chat, *elements, title="", position=2):
    """A rich-text message of the user's as real.normalize decodes it. An element is (tag, text or fields, *children)."""
    fixture, nodes = tc.NormalizeTest(), {}

    def add(element):
        tag, value, *children = element
        key = str(len(nodes) + 1)
        nodes[key] = {}
        fields = ((1, value),) if isinstance(value, str) else value or ()
        nodes[key].update(fixture.node(tag, fields=fields, children=[add(child) for child in children]))
        return key

    data = dict(fixture.tree([add(element) for element in elements], nodes), title=title)
    raw = {"msg_id": msg_id, "chat_id": chat, "msg_type": 2, "msg_type_name": "POST", "content": "",
           "content_data": data, "position": position, "create_time": time.time()}
    return dict(normalize(raw, fixture.key), sender=ME)


def link(label, url):
    return (A, ((1, url), (2, label)))


class ReadBackTest(unittest.TestCase):
    """What the real decoder makes of a sent answer has the fingerprint registered for its Markdown."""

    URL = "https://example.com/a"
    CASES = {
        "one paragraph": ("可以，明天上线", [(P, None, (T, "可以，明天上线"))]),
        "two paragraphs": ("第一段\n\n第二段", [(P, None, (T, "第一段")), (P, None, (T, "第二段"))]),
        "bold": ("**结论**：可以", [(P, None, (T, "结论"), (T, "：可以"))]),
        "bold and italic elements": ("**结论**：*可以*", [(P, None, (BOLD, "结论"), (T, "："), (ITALIC, "可以"))]),
        "special characters": ("v1.2 (beta) a_b #3 - ok, 2 * 3 * 4", [(P, None, (T, "v1.2 (beta) a_b #3 - ok, 2 * 3 * 4"))]),
        "link": ("见 [文档](%s) 说明" % URL, [(P, None, (T, "见 "), link("文档", URL), (T, " 说明"))]),
        "labelled and bare links": ("见 [文档](%s) 和 %s/b" % (URL, URL),
                                    [(P, None, (T, "见 "), link("文档", URL), (T, " 和 "), link("", URL + "/b"))]),
        "native markdown": ("**结论**\n- 一\n- 二", [(P, None, (NATIVE, "**结论**\n- 一\n- 二"))]),
        "headings": ("# 一级\n## 二级\n### 三级\n正文", [(H1, "一级"), (H2, "二级"), (H3, "三级"), (P, None, (T, "正文"))]),
        "bullets": ("要点：\n- 一\n* 二", [(P, None, (T, "要点：")), (UL, None, (LI, None, (T, "一")), (LI, None, (T, "二")))]),
        "numbered list": ("1. 甲\n2. 乙 v1.2", [(OL, None, (LI, None, (T, "甲")), (LI, None, (T, "乙 v1.2")))]),
        "nested list": ("- 一\n    - 二\n        - 三\n- 四", [(UL, None, (LI, None, (T, "一"), (UL, None, (
            LI, None, (T, "二"), (UL, None, (LI, None, (T, "三")))))), (LI, None, (T, "四")))]),
        "numbered list with bullets": ("1. 甲\n   - 细节\n2. 乙", [(OL, None, (LI, None, (T, "甲"), (UL, None, (
            LI, None, (T, "细节")))), (LI, None, (T, "乙")))]),
        "inline code": ("运行 `a_b --x=1` 即可", [(P, None, (T, "运行 "), (CODE, "a_b --x=1"), (T, " 即可"))]),
        "code block": ("如下：\n```python\n# note\nprint(1)\n```\n完", [
            (P, None, (T, "如下：")), (CODE_BLOCK, "# note\nprint(1)\n"), (P, None, (T, "完"))]),
        "quote": ("> 引用 (a)\n\n回答", [(QUOTE, None, (P, None, (T, "引用 (a)"))), (P, None, (T, "回答"))]),
        "rule": ("上\n\n---\n\n下", [(P, None, (T, "上")), (HR, None), (P, None, (T, "下"))]),
        "native table": ("| 项 | 值 |\n|---|---|\n| a_b | 1.2 |", [(NATIVE, "| 项 | 值 |\n|---|---|\n| a_b | 1.2 |")]),
        "mention": ("@小王 请看 v1.2", [(P, None, (AT, ((1, "7001"), (2, "@小王"))), (T, " 请看 v1.2"))]),
    }

    def matches(self, body, echo):
        return bool(echo_fingerprints(body) & echo_fingerprints(echo["text"], echo["markdown"], echo["type"]))

    def test_every_supported_format_matches_with_and_without_a_title(self):
        for name, (body, elements) in self.CASES.items():
            for title in ("", "回复 (1)"):
                with self.subTest(name, title=title):
                    self.assertTrue(self.matches(body, post_echo("e", "c", *elements, title=title)))

    def test_no_format_matches_another_answer(self):
        for name, (_, elements) in self.CASES.items():
            echo = post_echo("e", "c", *elements)
            for other, (body, _) in self.CASES.items():
                if other != name and not {name, other} <= {"bold", "bold and italic elements"}:
                    with self.subTest(name, other=other):
                        self.assertFalse(self.matches(body, echo))

    def test_any_changed_word_number_mark_or_paragraph_is_another_message(self):
        body = "可以，3 点上线 (v1.2)。\n\n1. 不要回滚"
        for same, words in ((True, ("可以，3 点上线 (v1.2)。", "1. 不要回滚")),
                            (False, ("可以，4 点上线 (v1.2)。", "1. 不要回滚")),
                            (False, ("可以，3 点上线 (v12)。", "1. 不要回滚")),
                            (False, ("可以，3 点上线 (v1.2)！", "1. 不要回滚")),
                            (False, ("可以，3 点上线 v1.2。", "1. 不要回滚")),
                            (False, ("可以，3 点上线 (v1.2)。", "1. 要回滚")),
                            (False, ("可以，3 点上线 (v1.2)。", "2. 不要回滚")),
                            (False, ("可以，3 点上线 (v1.2)。",)),
                            (False, ("可以，3 点上线 (v1.2)。", "1. 不要回滚", "好"))):
            with self.subTest(words):
                self.assertEqual(self.matches(body, post_echo("e", "c", *((P, None, (T, w)) for w in words))), same)

    def test_marks_that_only_look_like_markdown_are_kept(self):
        for body, other in (("#3 已修", "3 已修"), ("-5 度", "5 度"), ("1. 通过", "2. 通过"), ("a_b", "ab"), ("2 * 3", "2 3")):
            with self.subTest(body):
                self.assertTrue(self.matches(body, post_echo("e", "c", (P, None, (T, body)))))
                self.assertFalse(self.matches(body, post_echo("e", "c", (P, None, (T, other)))))

    def test_the_title_line_belongs_to_decoded_rich_text_only(self):
        typed = tc.message("m", "c", 1, sender=ME, text="[富文本] 回复\n正文")
        self.assertFalse(self.matches("正文", dict(typed, markdown="")))
        self.assertTrue(self.matches("[富文本] 回复\n正文", dict(typed, markdown="")))

    def test_formats_that_cannot_be_read_back(self):
        # Documented limits: the decoded message no longer has what the answer said.
        for name, body, elements in (
            ("list numbers the sender changed", "3. 甲", [(OL, None, (LI, None, (T, "甲")))]),
            ("a table drawn as text", "| a | b |\n|---|---|\n| 1 | 2 |", [(P, None, (T, "a b")), (P, None, (T, "1 2"))]),
        ):
            with self.subTest(name):
                self.assertFalse(self.matches(body, post_echo("e", "c", *elements)))
        card = normalize({"msg_id": "e", "chat_id": "c", "msg_type_name": "CARD", "content": "[卡片] 正文",
                          "content_data": {}}, lambda *_: "")
        self.assertFalse(self.matches("正文", card))


class DeliveryStoreTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.path = os.path.join(self.directory.name, "larkx.db")
        self.store = Store(self.path)
        self.now = 1_000_000.0

    def tearDown(self):
        self.store.close()

    def consume(self, account, chat, text, message_id, *, now, at=None, store=None):
        return (store or self.store).consume_external_echo(
            account, chat, echo_fingerprints(text), message_id, at=now if at is None else at, now=now)

    def create(self, **kwargs):
        row = delivery(**kwargs)
        self.store.create_outbound_delivery(row)
        return row

    def test_consume_records_the_message_id_and_marks_matched(self):
        self.create()
        ref = self.consume(ME, "c1", "answer", "m1", now=self.now)
        self.assertEqual(ref, "channel:r1")
        self.assertTrue(self.store.sent_message("m1", ME))
        row = self.store.outbound_delivery("channel:r1")
        self.assertEqual(row["message_id"], "m1")
        self.assertTrue(row["matched_at"])

    def test_account_and_chat_are_isolated(self):
        self.create()
        self.assertEqual("", self.consume("other", "c1", "answer", "m1", now=self.now))
        self.assertEqual("", self.consume(ME, "other-chat", "answer", "m1", now=self.now))
        self.assertEqual("channel:r1", self.consume(ME, "c1", "answer", "m1", now=self.now))

    def test_only_a_confirmed_delivery_matches_after_its_deadline(self):
        for state, before, after in (("offered", True, False), ("succeeded", True, True), ("closed", False, False)):
            for now, matches in ((self.now + 9, before), (self.now + 11, after)):
                with self.subTest(state=state, now=now):
                    ref = "channel:%s:%s" % (state, now)
                    self.create(ref=ref, chat=ref, ttl=10)
                    if state != "offered":
                        self.store.settle_outbound_delivery(ref, state)
                    self.assertEqual(ref if matches else "", self.consume(ME, ref, "answer", "m:" + ref, now=now))
                    self.assertEqual(self.store.outbound_delivery(ref)["state"], "succeeded" if matches else state)

    def test_an_ended_delivery_keeps_its_state_and_reported_id(self):
        self.create()
        self.store.settle_outbound_delivery("channel:r1", "succeeded", message_id="om_1")
        self.store.settle_outbound_delivery("channel:r1", "closed")
        self.consume(ME, "c1", "answer", "m1", now=self.now)
        row = self.store.outbound_delivery("channel:r1")
        self.assertEqual((row["state"], row["message_id"]), ("succeeded", "om_1"))
        self.assertTrue(self.store.sent_message("m1", ME))

    def test_a_message_older_than_the_request_never_matches(self):
        for state in ("offered", "succeeded"):
            with self.subTest(state):
                ref = "channel:" + state
                self.create(ref=ref, chat=ref)
                if state == "succeeded":
                    self.store.settle_outbound_delivery(ref, state, message_id="om_1")
                before = self.store.outbound_delivery(ref)
                for at in (0, self.now - 86400, self.now - 0.001):
                    self.assertEqual("", self.consume(ME, ref, "answer", "old", now=self.now + 1, at=at))
                self.assertEqual(self.store.outbound_delivery(ref), before)
                self.assertFalse(self.store.sent_message("old", ME))
                # Feishu may stamp the request and its answer with the same time.
                self.assertEqual(ref, self.consume(ME, ref, "answer", "new:" + ref, now=self.now + 1, at=self.now))

    def test_one_message_confirms_one_delivery(self):
        self.create(ref="channel:r1")
        self.assertEqual("channel:r1", self.consume(ME, "c1", "answer", "m1", now=self.now))
        self.create(ref="channel:r2")
        self.assertEqual("", self.consume(ME, "c1", "answer", "m1", now=self.now))
        self.assertEqual("channel:r2", self.consume(ME, "c1", "answer", "m2", now=self.now))

    def test_identical_text_second_message_uses_the_next_delivery(self):
        self.create(ref="channel:r1")
        self.create(ref="channel:r2")
        self.assertEqual("channel:r1", self.consume(ME, "c1", "answer", "m1", now=self.now))
        self.assertEqual("channel:r2", self.consume(ME, "c1", "answer", "m2", now=self.now))
        self.assertEqual("", self.consume(ME, "c1", "answer", "m3", now=self.now))
        self.assertTrue(self.store.sent_message("m1", ME))
        self.assertTrue(self.store.sent_message("m2", ME))

    def test_actual_sent_text_updates_the_fingerprint(self):
        self.create(text="planned text")
        self.store.settle_outbound_delivery(
            "channel:r1", "succeeded", fingerprint=echo_fingerprints("actual").pop())
        self.assertEqual("", self.consume(ME, "c1", "planned text", "m1", now=self.now))
        self.assertEqual("channel:r1", self.consume(ME, "c1", "actual", "m2", now=self.now))

    def test_delivery_survives_restart(self):
        self.create()
        self.store.close()
        reopened = Store(self.path)
        try:
            self.assertEqual("channel:r1", self.consume(ME, "c1", "answer", "m1", now=self.now + 1, store=reopened))
            self.assertTrue(reopened.sent_message("m1", ME))
        finally:
            reopened.close()

    def test_every_state_is_kept_for_a_day_after_the_deadline(self):
        real_now = time.time()
        for state in ("offered", "succeeded", "closed", "matched"):
            for age, kept in ((100, True), (2 * 86400, False)):
                with self.subTest(state=state, age=age):
                    ref = "channel:%s:%d" % (state, age)
                    self.create(ref=ref, chat=ref, now=real_now - age, ttl=1)
                    if state == "matched":
                        self.assertEqual(ref, self.consume(ME, ref, "answer", "m:" + ref, now=real_now - age))
                    elif state != "offered":
                        self.store.settle_outbound_delivery(ref, state)
                    self.store.prune(0)
                    self.assertEqual(self.store.outbound_delivery(ref) is not None, kept)

    def test_reclaim_takes_over_only_an_unfinished_claim(self):
        key = "channel:r1"
        self.store.claim_send(key, account=ME, owner="old")
        self.store.reclaim_send(key, ME, "new")
        self.store.finish_send(key, "om_old", owner="old")
        self.assertEqual(self.store.send_result(key), "")
        self.store.finish_send(key, "om_new", owner="new")
        self.store.reclaim_send(key, ME, "later")
        self.assertEqual(self.store.send_result(key), "om_new")


class DeliveryRandomTest(unittest.TestCase):
    """Seeded model of offer/report/close/echo/expiry across restarts."""

    def test_random_lifecycle(self):
        rng = random.Random(31337)
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        path = os.path.join(directory.name, "larkx.db")
        store = Store(path)
        now, ttl = 2_000_000.0, 100.0
        accounts, chats = ("u_me", "u_other"), ("c1", "c2")
        texts = ("hello", "report", "same text", "/agent x")
        rows = []  # Oldest first, which is the order echoes are matched in.
        hits, read, too_old, again = 0, [], 0, 0
        for step in range(4000):
            action = rng.randrange(6)
            account, chat, text = rng.choice(accounts), rng.choice(chats), rng.choice(texts)
            if action == 0:
                ref = "channel:r%d" % step
                store.create_outbound_delivery(delivery(ref, account=account, chat=chat, text=text, now=now, ttl=ttl))
                rows.append({"ref": ref, "key": (account, chat, text), "state": "offered",
                             "at": now, "deadline": now + ttl, "matched": False})
            elif action == 1:
                if read and rng.random() < 0.5:
                    message, at, (account, chat, text), used = rng.choice(read)
                else:
                    message, at, used = "m%d" % step, now - rng.choice((0, 0, 60)), False
                same = [r for r in rows if r["key"] == (account, chat, text) and not r["matched"] and (
                    r["state"] == "succeeded" or r["state"] == "offered" and r["deadline"] > now)]
                want = next((r for r in same if r["at"] <= at and not used), None)
                too_old += bool(same and not used and not want)
                again += bool(used and any(r["at"] <= at for r in same))
                got = store.consume_external_echo(account, chat, echo_fingerprints(text), message, at=at, now=now)
                self.assertEqual(got, want["ref"] if want else "")
                self.assertEqual(store.sent_message(message, account), bool(want) or used)
                read = [r for r in read if r[0] != message] + [(message, at, (account, chat, text), bool(want) or used)]
                if want:
                    want.update(state="succeeded", matched=True)
                    hits += 1
            elif action == 2:
                now += rng.choice((1, 50, 150))
            elif action == 3:
                store.close()
                store = Store(path)
            elif rows:
                row, state = rng.choice(rows), "succeeded" if action == 4 else "closed"
                store.settle_outbound_delivery(row["ref"], state, fingerprint=echo_fingerprints(text).pop() if action == 4 else "")
                if row["state"] == "offered":
                    row["state"] = state
                    if action == 4:
                        row["key"] = row["key"][:2] + (text,)
        for row in rows:
            self.assertEqual(store.outbound_delivery(row["ref"])["state"], row["state"])
        for reached in (hits, too_old, again):
            self.assertGreater(reached, 10)
        store.close()


class ExternalEchoEntryTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.store = Store(os.path.join(self.directory.name, "x.db"))
        self.backend = tc.Backend()
        self.hub = tc.Hub()
        self.c = Connector(self.backend, self.store, self.hub)
        self.c._account_id = ME
        self.c._signed_in = True
        self.now = time.time() - 60  # When the request was sent; the echoes come after it.

    def tearDown(self):
        self.c.close()

    def register(self, text="answer body"):
        self.store.create_outbound_delivery(delivery(
            ref="channel:ref", text=text, now=self.now, ttl=3600))

    def test_agent_match_and_command_hook_entries_ignore_the_echo(self):
        report_body = "## Report\n- **done**"
        self.register(text=report_body)
        echo = echo_message("e1", "c1", report_body)
        self.assertTrue(self.c._is_outgoing(echo))
        self.assertIsNone(self.c._agent_request(echo, ME))
        command_body = "/todo not a new command"
        self.store.create_outbound_delivery(delivery(
            ref="channel:ref2", text=command_body, now=self.now, ttl=3600))
        self.assertTrue(self.c._is_outgoing(
            echo_message("e2", "c1", command_body)))

    def test_rich_text_read_back_is_outgoing_and_remembered(self):
        self.register(text="**All** good.")
        echo = post_echo("e1", "c1", (P, None, (T, "All"), (T, " good.")), title="Reply")
        self.assertTrue(self.c._is_outgoing(echo))
        self.assertTrue(self.store.sent_message("e1", ME))
        self.assertIsNone(self.c._agent_request(echo, ME))

    def test_guest_chain_yield_does_not_count_the_external_echo_as_human_reply(self):
        self.store.touch_chat("c1", "dm", self.now)
        guest = tc.message("g1", "c1", 1, sender=VISITOR, text="/agent question")
        self.store.add_message(guest, "访客", False)
        self.store.register_guest_request("g1", "c1", VISITOR, self.now, account=ME)
        self.register()
        echo = echo_message("e1", "c1", "answer body")
        echo["parent"] = "g1"
        self.store.add_message(echo, "我", True)
        self.assertFalse(self.c._guest_human_reply_exists(guest, "", ME))

    def test_inbox_treats_the_echo_as_the_owner_reply(self):
        self.store.touch_chat("c1", "dm", self.now)
        self.store.add_message(tc.message("g1", "c1", 1, sender=VISITOR, text="question"),
                              "访客", False)
        self.register()
        self.store.add_message(echo_message("e1", "c1", "answer body"), "我", True)
        with unittest.mock.patch.object(self.c, "_refresh_mutes"):
            things = self.c.inbox_collect({})["things"]
        thread = next(t for t in things if t["thread"] == "c1")
        self.assertEqual(thread["done"], "replied")

    def test_restarted_connector_recognizes_echo_from_database(self):
        self.register()
        self.c.store.close()
        reopened_store = Store(os.path.join(self.directory.name, "x.db"))
        c2 = Connector(tc.Backend(), reopened_store, tc.Hub())
        try:
            self.assertFalse(c2._is_outgoing(echo_message("old", "c1", "answer body", at=self.now - 86400)))
            self.assertTrue(c2._is_outgoing(echo_message("e1", "c1", "answer body")))
        finally:
            c2.close()


if __name__ == "__main__":
    unittest.main()
