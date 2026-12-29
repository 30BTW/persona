"""Exercise the Persona Messages interface over a private socket without accessing Feishu."""
import http.client
import json
import os
import socket
import sys
import tempfile
import time
import unittest
from types import SimpleNamespace
from unittest.mock import Mock

sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(__file__)), "src"))

from larkx_persona.connector import Connector
from larkx_persona.fixture import FixtureBackend, ME, _message
from larkx_persona.messaging import EMOJI, PREFIX, message, start
from larkx_persona.store import Store


@unittest.skipUnless(hasattr(socket, "AF_UNIX"), "Unix socket")
class MessagingTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = os.path.join(self.tmp.name, "api")
        backend = self.backend = FixtureBackend()
        backend.outbound_chat = lambda chat: {"scope": "owner_dm" if chat == "c_dm" else "group"}
        c = self.c = Connector(backend, Store(os.path.join(self.tmp.name, "db")), Mock())
        self.addCleanup(c.close)
        c.messaging = True
        c._begin({"id": ME, "name": "Test"})
        server = start(SimpleNamespace(connector=c), self.path)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)

    def api(self, path, body=None, status=200, role="full"):
        res = self.request(path, body, role)
        self.assertEqual(res.status, status, path)
        return json.loads(res.body)

    def request(self, path, body=None, role="full"):
        conn = http.client.HTTPConnection("local")
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.connect(self.path)
        with conn.sock:
            data = json.dumps(body).encode() if isinstance(body, dict) else body
            conn.request("POST" if data else "GET", PREFIX + path, data,
                         {"X-Persona-Role": role, "X-Persona-Device": "test"})
            res = conn.getresponse()
            res.body = res.read()
            return res

    def raw(self, path, status=200):
        conn = http.client.HTTPConnection("local")
        conn.sock = socket.socket(socket.AF_UNIX)
        conn.sock.connect(self.path)
        with conn.sock:
            conn.request("GET", PREFIX + path, headers={"X-Persona-Role": "full", "X-Persona-Device": "test"})
            res = conn.getresponse()
            self.assertEqual(res.status, status, path)
            return res.read()

    def test_messages(self):
        self.assertTrue(self.api("status")["signed_in"])
        self.assertEqual(self.api("me")["user_id"], ME)
        self.assertTrue(self.api("conversations?limit=1")["next_cursor"])
        self.assertIn("OK", self.api("emojis")["emojis"])
        self.assertIn("OK", self.api("reactions/quick")["keys"])
        page = self.api("conversations/c_dm/messages?limit=2")
        self.assertEqual([m["id"] for m in page["messages"]], ["m3", "m4"])
        self.assertEqual(page["messages"][0]["parts"][-1]["media"], "messages/m3/media/0")
        older = self.api("conversations/c_dm/messages?before=" + page["older_cursor"])
        self.assertFalse(older["has_older"])
        self.assertEqual([m["id"] for m in older["messages"]], ["m1", "m2"])
        self.assertTrue(self.api("messages/m2")["message"]["mine"])
        self.api("messages/m2/media/0", status=404)
        self.api("conversations/c_dm/messages?account=other", status=409)
        self.c._signed_in = False
        self.api("conversations", status=401)

    def test_inbound_file_voice_and_video_parts_and_media(self):
        payloads = {
            "file_key": ("application/octet-stream", b"%PDF-1.7 synthetic"),
            "voice_key": ("application/octet-stream", b"OggS synthetic"),
            "video_key": ("application/octet-stream", b"\x00\x00\x00\x18ftypmp42 synthetic"),
            "cover_key": ("image/png", b"\x89PNG\r\n\x1a\n\x00\x00"),
        }
        self.backend.download = lambda msg_id, chat, key, most: payloads[key]
        self.c.on_message(_message("m_file", "c_dm", "dm", 5, "u_a", "[文件]", msg_type="FILE", media=[
            {"kind": "file", "key": "file_key", "name": "report.pdf", "size": 2048, "mime": "application/pdf"}]))
        self.c.on_message(_message("m_voice", "c_dm", "dm", 6, "u_a", "[语音]", msg_type="AUDIO", media=[
            {"kind": "voice", "key": "voice_key", "size": 512, "duration_ms": 3200}]))
        self.c.on_message(_message("m_video", "c_dm", "dm", 7, "u_a", "[视频]", msg_type="MEDIA", media=[
            {"kind": "video", "key": "video_key", "name": "clip.mp4", "size": 4096, "mime": "video/mp4",
             "duration_ms": 12000, "cover": "cover_key", "cover_width": 640, "cover_height": 360}]))
        file_message = self.api("messages/m_file")["message"]
        self.assertEqual(file_message["parts"][-1], {
            "kind": "file", "name": "report.pdf", "media": "messages/m_file/media/0", "size": 2048, "ext": "pdf"})
        voice_message = self.api("messages/m_voice")["message"]
        self.assertEqual(voice_message["parts"][-1], {
            "kind": "audio", "media": "messages/m_voice/media/0", "duration_ms": 3200})
        video_message = self.api("messages/m_video")["message"]
        self.assertEqual(video_message["parts"][-1], {
            "kind": "video", "media": "messages/m_video/media/0", "duration_ms": 12000,
            "poster": {"media": "messages/m_video/media/0?cover=1", "width": 640, "height": 360}})
        res = self.request("messages/m_file/media/0")
        self.assertEqual((res.status, res.getheader("Content-Type"), res.body),
                         (200, "application/pdf", b"%PDF-1.7 synthetic"))
        res = self.request("messages/m_voice/media/0")
        self.assertEqual((res.status, res.getheader("Content-Type"), res.body),
                         (200, "audio/ogg", b"OggS synthetic"))
        res = self.request("messages/m_video/media/0")
        self.assertEqual((res.status, res.getheader("Content-Type"), res.body),
                         (200, "video/mp4", b"\x00\x00\x00\x18ftypmp42 synthetic"))
        res = self.request("messages/m_video/media/0?cover=1")
        self.assertEqual((res.status, res.getheader("Content-Type")),
                         (200, "image/png"))
        for query in ("cover=0", "cover=yes"):
            res = self.request("messages/m_video/media/0?" + query)
            self.assertEqual((res.status, res.getheader("Content-Type"), res.body),
                             (200, "video/mp4", b"\x00\x00\x00\x18ftypmp42 synthetic"))
        self.api("messages/m_file/media/0?cover=1", status=404)
        self.api("messages/m_file/media/1", status=404)

    def test_media_content_types_prefer_specific_hints_and_sanitize_headers(self):
        docx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
        payloads = {
            "docx_key": ("application/octet-stream", b"PK\x03\x04 synthetic docx"),
            "m4a_key": ("application/octet-stream", b"\x00\x00\x00\x18ftypM4A  synthetic"),
            "unsafe_key": ("text/html\r\nX-Evil: 1", b"unknown bytes"),
        }
        self.backend.download = lambda msg_id, chat, key, most: payloads[key]
        self.c.on_message(_message("m_docx", "c_dm", "dm", 5, "u_a", "[文件]", msg_type="FILE", media=[
            {"kind": "file", "key": "docx_key", "name": "a.docx", "mime": docx}]))
        self.c.on_message(_message("m_m4a", "c_dm", "dm", 6, "u_a", "[语音]", msg_type="AUDIO", media=[
            {"kind": "voice", "key": "m4a_key", "name": "a.m4a", "mime": "audio/mp4"}]))
        self.c.on_message(_message("m_unsafe", "c_dm", "dm", 7, "u_a", "[文件]", msg_type="FILE", media=[
            {"kind": "file", "key": "unsafe_key", "name": "a.bin"}]))
        res = self.request("messages/m_docx/media/0")
        self.assertEqual((res.status, res.getheader("Content-Type"), res.body),
                         (200, docx, b"PK\x03\x04 synthetic docx"))
        res = self.request("messages/m_m4a/media/0")
        self.assertEqual((res.status, res.getheader("Content-Type"), res.body),
                         (200, "audio/mp4", b"\x00\x00\x00\x18ftypM4A  synthetic"))
        res = self.request("messages/m_unsafe/media/0")
        self.assertEqual((res.status, res.getheader("Content-Type"), res.body),
                         (200, "application/octet-stream", b"unknown bytes"))

    def _add_recalled(self):
        self.c.store.mark_recalled("m4")
        self.c.on_message({
            "id": "m_rec", "chat": "c_group", "chat_kind": "group", "position": 10, "sender": "u_a",
            "sender_type": "user", "type": "TEXT", "text": "retained parent text", "at": time.time(),
            "root": "", "parent": "", "at_me": False, "recalled": True, "media": [],
        })
        self.c.on_message({
            "id": "m_reply", "chat": "c_group", "chat_kind": "group", "position": 11, "sender": "u_a",
            "sender_type": "user", "type": "TEXT", "text": "reply after recall", "at": time.time() + 1,
            "root": "", "parent": "m_rec", "at_me": False, "recalled": False, "media": [],
        })

    def test_recalled_messages_hide_retained_content_by_default(self):
        self.assertFalse(self.c.keep_recalled_messages)
        self._add_recalled()

        recalled = self.api("messages/m4")["message"]
        self.assertIs(recalled["recalled"], True)
        self.assertEqual(recalled["parts"], [])
        self.assertEqual(recalled["text"], "")
        self.assertNotIn("在吗", json.dumps(recalled, ensure_ascii=False))
        page = self.api("conversations/c_dm/messages?limit=1")
        self.assertIs(page["messages"][0]["recalled"], True)
        self.assertEqual(page["messages"][0]["parts"], [])
        self.assertEqual(page["messages"][0]["text"], "")

        previews = {c["id"]: c for c in self.api("conversations")["conversations"]}
        self.assertEqual(previews["c_dm"]["preview"], "消息已撤回")
        reply = self.api("messages/m_reply")["message"]
        self.assertEqual(reply["reply_to"], {"id": "m_rec", "sender_name": "示例联系人", "summary": "消息已撤回"})
        self.assertNotIn("recalled", reply["reply_to"])
        body = json.dumps(self.api("conversations/c_group/messages"), ensure_ascii=False)
        self.assertNotIn("retained parent text", body)
        self.assertEqual(self.api("messages/m_rec")["message"]["parts"], [])

    def test_recalled_notice_follows_hub_locale(self):
        self._add_recalled()
        notices = {"zh-Hans": "消息已撤回", "en": "Message recalled", "ja": "メッセージは取り消されました"}
        for locale, notice in notices.items():
            self.c.locale = locale
            previews = {c["id"]: c for c in self.api("conversations")["conversations"]}
            self.assertEqual(previews["c_dm"]["preview"], notice, locale)
            reply = self.api("messages/m_reply")["message"]
            self.assertEqual(reply["reply_to"], {"id": "m_rec", "sender_name": "示例联系人", "summary": notice})
            self.assertNotIn("recalled", reply["reply_to"])
            body = json.dumps(reply, ensure_ascii=False)
            self.assertNotIn("retained parent text", body)
        for invalid in (None, "", "zh-Hans-CN", "fr", 1):
            self.c.locale = invalid
            previews = {c["id"]: c for c in self.api("conversations")["conversations"]}
            self.assertEqual(previews["c_dm"]["preview"], "消息已撤回", repr(invalid))
            reply = self.api("messages/m_reply")["message"]
            self.assertEqual(reply["reply_to"]["summary"], "消息已撤回", repr(invalid))
            self.assertNotIn("recalled", reply["reply_to"])

    def test_keep_recalled_messages_exposes_retained_content_with_recalled_mark(self):
        self._add_recalled()
        self.c.keep_recalled_messages = True

        recalled = self.api("messages/m4")["message"]
        self.assertIs(recalled["recalled"], True)
        self.assertEqual(recalled["text"], "在吗")
        self.assertEqual(recalled["parts"], [{"kind": "text", "text": "在吗"}])

        previews = {c["id"]: c for c in self.api("conversations")["conversations"]}
        self.assertEqual(previews["c_dm"]["preview"], "在吗")
        reply = self.api("messages/m_reply")["message"]["reply_to"]
        self.assertEqual(reply, {"id": "m_rec", "sender_name": "示例联系人",
                                 "summary": "retained parent text", "recalled": True})
        parent = self.api("messages/m_rec")["message"]
        self.assertIs(parent["recalled"], True)
        self.assertEqual(parent["text"], "retained parent text")
        self.assertEqual(parent["parts"], [{"kind": "text", "text": "retained parent text"}])

    def test_recalled_media_download_is_blocked_unless_keep_recalled_messages(self):
        self.c.store.mark_recalled("m3")
        self.api("messages/m3/media/0", status=404)
        self.c.keep_recalled_messages = True
        self.assertTrue(self.raw("messages/m3/media/0").startswith(b"\x89PNG\r\n\x1a\n"))

    def test_emoji_catalogue_and_quick_reactions_use_the_account(self):
        def catalogue():
            return {
                "emojis": {"CUSTOM": {"label": "Custom Face", "imageUrl": "https://example.invalid/x.png"},
                           "OK": {"label": "Okay"}},
                "groups": [{"title": "Mine", "keys": ["CUSTOM", "MISSING", "OK", "CUSTOM"], "imageUrl": "https://example.invalid/y.png"}],
            }

        self.backend.emoji_catalogue = catalogue
        self.backend.quick_reactions = lambda: ["CUSTOM", "OK", "CUSTOM"]
        got = self.api("emojis")
        self.assertEqual(got, {
            "emojis": {"CUSTOM": {"label": "Custom Face"}, "OK": {"label": "Okay"}},
            "groups": [{"title": "Mine", "keys": ["CUSTOM", "OK"]}],
        })
        self.assertEqual(self.api("reactions/quick"), {"keys": ["CUSTOM", "OK"]})
        # Localized labels stay in the picker; message text keeps the static glyph or bracketed key.
        row = {"id": "m_emoji", "chat": "c_dm", "position": 9, "at": 0, "sender_name": "A", "sender": "u_a",
               "type": "TEXT", "mine": False, "text": "[表情:OK] [表情:CUSTOM]",
               "parent": "", "root": "", "media": []}
        got = message(self.c, row, {})
        self.assertEqual(got["text"], "👌 [CUSTOM]")
        self.assertEqual([p["text"] for p in got["parts"] if p["kind"] == "emoji"], ["👌", "[CUSTOM]"])

    def test_emoji_routes_fall_back_to_the_static_list(self):
        def fail():
            raise RuntimeError("offline")

        for catalogue in (None, fail, lambda: None, lambda: {}, lambda: {"emojis": {}, "groups": []},
                          lambda: {"emojis": {"X": {"label": "x"}}, "groups": []}):
            with self.subTest(catalogue=catalogue):
                if catalogue is None:
                    self.backend.__dict__.pop("emoji_catalogue", None)
                else:
                    self.backend.emoji_catalogue = catalogue
                got = self.api("emojis")
                self.assertEqual(got, {"emojis": {k: {"label": v} for k, v in EMOJI.items()},
                                       "groups": [{"title": "常用表情", "keys": list(EMOJI)}]})
        for mru in (None, fail, lambda: None, lambda: [], lambda: ["bad key"]):
            with self.subTest(mru=mru):
                if mru is None:
                    self.backend.__dict__.pop("quick_reactions", None)
                else:
                    self.backend.quick_reactions = mru
                self.assertEqual(self.api("reactions/quick"), {"keys": list(EMOJI)[:6]})

    def test_message_markers_keep_the_static_glyph_even_with_an_account_catalogue(self):
        def fail(_):
            raise AssertionError("message text must not use localized catalogue labels")

        c = SimpleNamespace(backend=SimpleNamespace(
                                cached_emoji_label=fail,
                                emoji_catalogue=lambda: {"emojis": {"THUMBSUP": {"label": "Thumbs Up"}},
                                                         "groups": [{"title": "Mine", "keys": ["THUMBSUP"]}]}),
                            _same_chat_message=lambda chat, parent: None)
        row = {"id": "m1", "chat": "c1", "position": 1, "at": 0, "sender_name": "A", "sender": "u_a",
               "type": "TEXT", "mine": False, "text": "[表情:THUMBSUP] [表情:OK] [表情:UNKNOWN]",
               "parent": "", "root": "", "media": []}
        got = message(c, row, {})
        self.assertEqual(got["text"], "👍 👌 [UNKNOWN]")
        self.assertEqual([p["text"] for p in got["parts"] if p["kind"] == "emoji"],
                         ["👍", "👌", "[UNKNOWN]"])

    def test_writes(self):
        route = "conversations/c_dm/messages"
        args = {"client_id": "test-id", "text": "reply", "reply_to": "m1"}
        self.api(route, args, 403, "read_only")
        self.api(route, dict(args, expect_user="other"), 409)
        self.api(route, dict(args, reply_to="missing"), 400)
        self.assertFalse(self.backend.sent)
        self.assertEqual(self.api(route, args), self.api(route, args))
        self.api(route, dict(args, text="changed"), 409)
        self.assertEqual(self.backend.sent, [("c_dm", "reply", "m1")])
        upload = "conversations/c_dm/attachments?kind=file&client_id=attach&name="
        self.api(upload + "../no", b"bytes", 400)
        self.api(upload + "test.txt", b"bytes")
        self.api(upload + "test.txt", b"bytes")
        self.assertEqual(len(self.backend.sent), 2)
        self.backend.owner_reacted["m1"] = ["OK"]
        self.api("messages/m1/reactions", {"key": "OK"})
        self.backend.owner_reacted["m1"] = []
        self.api("messages/m1/reactions", {"key": "OK", "remove": True})
        self.assertEqual(self.backend.reactions, [("+", "m1", "OK"), ("-", "m1", "OK")])
        self.backend.send = Mock(return_value=None)
        for _ in range(2):
            self.api(route, dict(args, client_id="unknown"), 502 if not self.backend.send.called else 409)
        self.backend.send.assert_called_once()

    def test_attachment_reply_validation(self):
        self.c.on_message(_message("m_sys", "c_dm", "dm", 5, "u_a", "system", msg_type="SYSTEM"))
        upload = "conversations/c_dm/attachments?kind=file&name="
        self.backend.upload = Mock(side_effect=AssertionError("nothing is uploaded for a rejected request"))
        self.api(upload + "a.txt&client_id=bad-unknown&reply_to=missing", b"x", 400)
        self.api(upload + "a.txt&client_id=bad-chat&reply_to=m5", b"x", 400)
        self.api(upload + "a.txt&client_id=bad-system&reply_to=m_sys", b"x", 400)
        self.api(upload + "a.txt&client_id=bad-thread&thread=true", b"x", 400)
        self.api(upload + "a.txt&client_id=bad-thread-value&reply_to=m1&thread=maybe", b"x", 400)
        self.backend.upload.assert_not_called()
        self.assertEqual(self.backend.media_calls, [])

    def test_attachment_replies_quote_or_use_a_thread(self):
        upload = "conversations/c_dm/attachments?kind=file&name="
        calls = []
        original = self.backend.send_media

        def send_media(chat, uploaded, root, *args, **kwargs):
            calls.append((chat, uploaded, root, args, kwargs))
            return original(chat, uploaded, root, *args, **kwargs)

        self.backend.send_media = send_media
        plain = self.api(upload + "plain.txt&client_id=attach-plain", b"plain")
        self.assertEqual(plain["message_id"], "m_sent_1")
        self.assertEqual((calls[-1][0], calls[-1][2], calls[-1][3], calls[-1][4]), ("c_dm", None, (), {}))

        quoted = self.api(upload + "quote.txt&client_id=attach-quote&reply_to=m1", b"quote")
        self.assertEqual((calls[-1][2], calls[-1][3], calls[-1][4]), ("m1", (), {"reply_in_thread": False}))
        self.assertEqual(self.api(upload + "quote.txt&client_id=attach-quote&reply_to=m1", b"quote"), quoted)
        self.assertEqual(len(calls), 2)

        threaded = self.api(upload + "thread.txt&client_id=attach-thread&reply_to=m1&thread=true", b"thread")
        self.assertEqual((calls[-1][2], calls[-1][3], calls[-1][4]), ("m1", (), {"reply_in_thread": True}))
        self.assertNotEqual(threaded["message_id"], quoted["message_id"])
        self.assertEqual(self.api(upload + "thread.txt&client_id=attach-thread&reply_to=m1&thread=true", b"thread"),
                         threaded)
        self.api(upload + "thread.txt&client_id=attach-thread-1&reply_to=m1&thread=1", b"thread")
        self.assertEqual((calls[-1][2], calls[-1][3], calls[-1][4]), ("m1", (), {"reply_in_thread": True}))
        self.assertEqual(len(calls), 4)
