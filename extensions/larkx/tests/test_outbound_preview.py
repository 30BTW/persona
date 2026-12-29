"""Structured canonical preview emitted by larkx actions.describe (U1-V3/U1-V5)."""
import hashlib
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "src"))

from larkx_persona.connector import Connector  # noqa: E402
from larkx_persona.store import Store  # noqa: E402
from test_connector import Backend, Hub, ME, message  # noqa: E402


class PreviewTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.backend = Backend()
        self.hub = Hub()
        self.c = Connector(self.backend, Store(os.path.join(self.dir.name, "x.db")), self.hub)
        self.addCleanup(self.c.close)
        self.backend.linked_done.clear()
        self.c._ready.set()
        self.backend.poll = "done"
        self.assertTrue(self.c.login_step({"step": "scan"})["done"])
        self.assertTrue(self.backend.linked_done.wait(5))
        self.c._catch_queue.join()

    def describe(self, name, args):
        return self.c.actions_describe({"name": name, "args": args})

    def test_send_preview_at_8000_boundary_is_full(self):
        self.backend.chats["g1"] = {"name": "Release chat", "last_position": 0}
        self.c.on_message(message("m0", "g1", 1, kind="group", text="seed"))
        body = "a" * 8000
        out = self.describe("larkx_send", {"chat": "g1", "text": body, "mentions": [{"id": "u1", "name": "Bob"}]})
        p = out["preview"]
        self.assertEqual(p["channel"], "larkx_send")
        self.assertEqual(p["operation"], "send")
        self.assertEqual(p["body"], body)
        self.assertFalse(p["truncated"])
        self.assertEqual(p["original_runes"], 8000)
        self.assertEqual(p["target_name"], "Release chat")
        self.assertEqual(p["target_id"], "g1")
        self.assertEqual(p["target_kind"], "group")
        self.assertEqual(p["mentions"], ["Bob"])
        self.assertEqual(p["sender_identity"], "user")
        self.assertEqual(p["body_sha256"], hashlib.sha256(body.encode("utf-8")).hexdigest())
        self.assertIn(body, out["summary"])

    def test_send_preview_over_8000_is_truncated_with_metadata(self):
        self.backend.chats["g1"] = {"name": "Release chat", "last_position": 0}
        body = "b" * 8001
        out = self.describe("larkx_send", {"chat": "g1", "text": body})
        p = out["preview"]
        self.assertTrue(p["truncated"])
        self.assertEqual(p["truncation_reason"], "preview_cap")
        self.assertEqual(p["original_runes"], 8001)
        self.assertEqual(len(p["body"]), 8000)

    def test_edit_preview_marks_120_rune_original_cut(self):
        original = "o" * 180
        self.c.on_message(message("m1", "c1", 1, sender=ME, text=original))
        out = self.describe("larkx_edit", {"chat": "c1", "message_id": "m1", "text": "Updated status note"})
        p = out["preview"]
        self.assertEqual(p["channel"], "larkx_edit")
        self.assertEqual(p["operation"], "edit")
        self.assertEqual(p["body"], "Updated status note")
        self.assertTrue(p["truncated"])
        self.assertEqual(p["truncation_reason"], "card_cap")
        self.assertEqual(p["original_runes"], 180)
        self.assertIn(original[:120], out["summary"])
        self.assertNotIn(original[:121], out["summary"])

    def test_send_preview_marks_200_rune_quote_cut(self):
        self.backend.chats["g1"] = {"name": "Release chat", "last_position": 0}
        quote = "q" * 260
        self.c.on_message(message("m1", "g1", 1, kind="group", text=quote))
        out = self.describe("larkx_send", {"chat": "g1", "text": "reply", "reply_to": "m1"})
        p = out["preview"]
        self.assertEqual(p["reply_to"], "m1")
        self.assertEqual(p["reply_preview"], quote[:200] + "\u2026")
        self.assertTrue(p["truncated"])
        self.assertEqual(p["truncation_reason"], "card_cap")
        self.assertEqual(p["original_runes"], 260)
        self.assertIn(quote[:200], out["summary"])

    def test_edit_preview_cuts_200_rune_quote_and_marks_truncation(self):
        self.backend.chats["g1"] = {"name": "Release chat", "last_position": 0}
        quote = "q" * 260
        self.c.on_message(message("m1", "g1", 1, kind="group", text=quote))
        self.c.on_message(message("m2", "g1", 2, sender=ME, text="seed"))
        out = self.describe("larkx_edit", {"chat": "g1", "message_id": "m2", "text": "Updated reply", "reply_to": "m1"})
        p = out["preview"]
        self.assertEqual(p["channel"], "larkx_edit")
        self.assertEqual(p["reply_preview"], quote[:200] + "\u2026")
        self.assertTrue(p["truncated"])
        self.assertEqual(p["truncation_reason"], "card_cap")
        self.assertEqual(p["original_runes"], 260)
        self.assertEqual(p["body"], "Updated reply")

    def test_send_preview_digest_normalizes_crlf_and_bare_cr(self):
        self.backend.chats["g1"] = {"name": "Release chat", "last_position": 0}
        body = "line one\r\nline two\rline three"
        out = self.describe("larkx_send", {"chat": "g1", "text": body})
        p = out["preview"]
        self.assertEqual(p["body"], body)
        self.assertEqual(p["body_sha256"], hashlib.sha256("line one\nline two\nline three".encode("utf-8")).hexdigest())

    def test_send_dm_preview_has_target_and_sender(self):
        out = self.describe("larkx_send_dm", {"user": "u_b", "text": "hello"})
        p = out["preview"]
        self.assertEqual(p["channel"], "larkx_send_dm")
        self.assertEqual(p["target_id"], "u_b")
        self.assertEqual(p["target_kind"], "dm")
        self.assertEqual(p["sender_identity"], "user")
        self.assertTrue(p["sender_label"])
        self.assertEqual(p["body"], "hello")
        self.assertFalse(p["truncated"])


if __name__ == "__main__":
    unittest.main()
