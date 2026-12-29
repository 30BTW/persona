import io
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))
import comments


def reply(author="guest", rid="1", text="hello", mention=True):
    elements = []
    if text is not None:
        elements.append({"text_run": {"text": text}})
    if mention:
        elements.append({"person": {"user_id": "owner"}})
    return {"user_id": author, "reply_id": rid, "create_time": rid, "content": {"elements": elements}}


class FakeProcess:
    def __init__(self, args, stdin=None, stdout=None, stderr=None, output=b"", code=0, timeout=False):
        self.args = args
        self.stdout = io.BytesIO(output)
        self.returncode = code
        self.timeout = timeout
        self.killed = False
        self.stdin_data = stdin.read() if hasattr(stdin, "read") else None
        self.kwargs = {"stdin": stdin, "stdout": stdout, "stderr": stderr}
        self.wait_timeout = None

    def wait(self, timeout=None):
        self.wait_timeout = timeout
        if self.timeout and not self.killed:
            raise subprocess.TimeoutExpired(self.args, timeout)
        return self.returncode

    def kill(self):
        self.killed = True
        self.returncode = -9

    def poll(self):
        return self.returncode if self.killed else None


class NullFields(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.folder = Path(folder.name)

    def test_message_ignores_null_selectors(self):
        config = {"launcher": None, "model": None, "effort": None, "tier": None}
        rows = [reply(text="中文评论")]
        msg = comments.message(config, "key", "scope", "quote", rows, "")
        self.assertNotIn("model_override", msg)
        self.assertNotIn("tier", msg)
        self.assertIn("中文评论", msg["text"])
        config = {"launcher": " example ", "model": None, "effort": "low", "tier": None}
        msg = comments.message(config, "key", "scope", "quote", rows, "")
        self.assertEqual(msg["model_override"], {"launcher": "example", "effort": "low"})
        self.assertNotIn("tier", msg)

    def test_null_comment_content_and_text(self):
        config = {"authors": ["guest"], "trigger": "mention"}
        self.assertFalse(comments.allowed(config, "owner", {"user_id": "guest", "content": None}))
        row = {"user_id": "guest", "content": {"elements": [None, {"text_run": None}, {"text_run": {"text": None}}]}}
        self.assertFalse(comments.allowed(config, "owner", row))
        msg = comments.message({}, "key", "scope", "", [row], "")
        self.assertIn('"comments": [""]', msg["text"])
        row = {"user_id": "guest", "content": {"elements": [
            {"person": {"user_id": "owner"}}, {"text_run": {"text": None}}, {"text_run": {"text": "你好"}}]}}
        self.assertTrue(comments.allowed(config, "owner", row))
        self.assertIn("你好", comments.message({}, "key", "scope", "", [row], "")["text"])

    def test_threads_tolerates_null_fields(self):
        lark = comments.Lark("")
        lark.api = Mock(side_effect=[
            {"items": [
                {"comment_id": None, "is_solved": False, "quote": "x", "is_whole": False},
                {"comment_id": "../escape", "is_solved": False, "quote": "x", "is_whole": False},
                {"comment_id": "7", "is_solved": False, "quote": None, "is_whole": False},
            ], "has_more": False},
            {"items": [reply(rid="3")], "has_more": False},
        ])
        self.assertEqual(list(lark.threads("doc")), [("7", "", [reply(rid="3")], True)])

    def test_threads_accepts_non_decimal_ids(self):
        lark = comments.Lark("")
        lark.api = Mock(side_effect=[
            {"items": [{"comment_id": "comment-1234abcd", "is_solved": False, "is_whole": False, "quote": "q"}],
             "has_more": False},
            {"items": [
                {"user_id": "guest", "reply_id": "reply-2", "create_time": "2026-01-01T00:00:02Z",
                 "content": {"elements": [{"text_run": {"text": "b"}}]}},
                {"user_id": "guest", "reply_id": "reply-1", "create_time": "2026-01-01T00:00:01Z",
                 "content": {"elements": [{"text_run": {"text": "a"}}]}},
            ], "has_more": False},
        ])
        threads = list(lark.threads("doc"))
        self.assertEqual(len(threads), 1)
        cid, quote, rows, replyable = threads[0]
        self.assertEqual((cid, quote, replyable), ("comment-1234abcd", "q", True))
        self.assertEqual([row["reply_id"] for row in rows], ["reply-1", "reply-2"])

    def test_replyability_requires_explicit_false_is_whole(self):
        cases = [(None, False), ("missing", False), ("true", False), (True, False),
                 (0, False), ("false", False), (False, True)]
        for value, expected in cases:
            comment = {"comment_id": "7", "is_solved": False, "quote": "q"}
            if value != "missing":
                comment["is_whole"] = value
            lark = comments.Lark("")
            lark.api = Mock(side_effect=[
                {"items": [comment], "has_more": False},
                {"items": [reply(rid="3")], "has_more": False},
            ])
            with self.subTest(is_whole=value):
                self.assertEqual(list(lark.threads("doc")), [("7", "q", [reply(rid="3")], expected)])

    def test_threads_rejects_malformed_replies(self):
        lark = comments.Lark("")
        bad = reply(rid="3")
        bad["create_time"] = None
        lark.api = Mock(side_effect=[
            {"items": [{"comment_id": "7", "is_solved": False, "quote": "q", "is_whole": False}], "has_more": False},
            {"items": [bad], "has_more": False},
        ])
        with self.assertRaises(ValueError):
            list(lark.threads("doc"))

    def test_resolve_rejects_null_node_token(self):
        lark = comments.Lark("")
        lark.api = Mock(return_value={"node": {"obj_type": "docx", "obj_token": None}})
        with self.assertRaises(ValueError):
            lark.resolve("https://open.feishu.cn/wiki/Sample")

    def test_identity_rejects_null_status(self):
        lark = comments.Lark("")
        lark.run = Mock(return_value={"identities": {"user": None}})
        with self.assertRaises(ValueError):
            lark.identity()

    def test_malformed_document_does_not_block_other_documents(self):
        bad = reply(rid="3")
        bad["create_time"] = None

        def api(path, params, data=None):
            if path == "drive/v1/files/doc1/comments":
                return {"items": [{"comment_id": "7", "is_solved": False, "quote": "q", "is_whole": False}],
                        "has_more": False}
            if path == "drive/v1/files/doc1/comments/7/replies":
                return {"items": [bad], "has_more": False}
            if path == "drive/v1/files/doc2/comments":
                return {"items": [{"comment_id": "8", "is_solved": False, "quote": "q", "is_whole": False}],
                        "has_more": False}
            if path == "drive/v1/files/doc2/comments/8/replies":
                return {"items": [reply(rid="9")], "has_more": False}
            raise AssertionError(path)

        lark = comments.Lark("")
        lark.api = api
        lark.identity = lambda: "owner"
        config = {"documents": ["https://open.feishu.cn/docx/doc1", "https://open.feishu.cn/docx/doc2"],
                  "authors": ["guest"], "trigger": "all", "mode": "observe", "skip_history": False}
        monitor = comments.Monitor(self.folder, config, lambda message: None)
        self.addCleanup(monitor.db.close)
        monitor.api = lark
        with self.assertRaises(ValueError):
            monitor.tick()
        rows = monitor.db.execute("SELECT state FROM job").fetchall()
        self.assertEqual(rows, [("observed",)])


class AnswerParsing(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.folder = Path(folder.name)

    def answer_state(self, text):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        messages = []
        api = Mock()
        api.resolve.return_value = "doc"
        api.identity.return_value = "owner"
        api.threads.return_value = [("1", "quote", [reply()], True)]
        api.api.return_value = {"reply_id": "2"}
        monitor = comments.Monitor(Path(folder.name), dict(documents=["doc"], authors=["guest"],
                                                           skip_history=False, mode="auto"), messages.append)
        self.addCleanup(monitor.db.close)
        monitor.api = api
        monitor.tick()
        monitor.answer(messages[-1]["id"], text)
        return monitor.db.execute("SELECT state FROM job").fetchone()[0]

    def test_deep_nested_answer_marks_failed(self):
        self.assertEqual(self.answer_state("[" * 2000 + "]" * 2000), "failed")

    def test_non_string_answer_marks_failed(self):
        self.assertEqual(self.answer_state(None), "failed")

    def test_oversized_answer_marks_failed(self):
        self.assertEqual(self.answer_state('{"reply":"' + "a" * (1024 * 1024) + '"}'), "failed")

    def test_answer_states(self):
        self.assertEqual(self.answer_state(json.dumps({"reply": "好的"})), "draft")
        self.assertEqual(self.answer_state('{"reply":"   "}'), "skipped")
        self.assertEqual(self.answer_state('{"reply":"ok","extra":1}'), "failed")
        self.assertEqual(self.answer_state('{"reply":7}'), "failed")
        self.assertEqual(self.answer_state("not json"), "failed")

    def test_post_invalid_response_marks_scan_failure(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        messages = []
        api = Mock()
        api.resolve.return_value = "doc"
        api.identity.return_value = "owner"
        api.threads.return_value = [("1", "quote", [reply()], True)]
        api.api.return_value = {"reply_id": "2"}
        monitor = comments.Monitor(Path(folder.name), dict(documents=["doc"], authors=["guest"],
                                                           skip_history=False, mode="auto"), messages.append)
        self.addCleanup(monitor.db.close)
        monitor.api = api
        monitor.tick()
        monitor.answer(messages[-1]["id"], '{"reply":"ok"}')
        api.api.return_value = None
        with self.assertRaisesRegex(ValueError, "Document scan failed"):
            monitor.tick()
        self.assertEqual(monitor.db.execute("SELECT state FROM job").fetchone()[0], "reserved")


class StateFiles(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.folder = Path(folder.name)

    def symlink(self, target, link):
        try:
            os.symlink(target, link)
        except (OSError, NotImplementedError):
            self.skipTest("symlinks are not available")

    def fifo(self, path):
        if not hasattr(os, "mkfifo"):
            self.skipTest("FIFOs are not available")
        try:
            os.mkfifo(path)
        except (OSError, NotImplementedError):
            self.skipTest("FIFOs are not available")

    def monitor(self, config):
        monitor = comments.Monitor(self.folder, dict(config), lambda message: None)
        self.addCleanup(monitor.db.close)
        api = Mock()
        api.resolve.return_value = "doc"
        api.identity.return_value = "owner"
        api.threads.return_value = []
        monitor.api = api
        return monitor

    def test_database_symlink_is_rejected(self):
        target = self.folder / "target.db"
        sqlite3.connect(target).close()
        before = target.read_bytes()
        self.symlink(target, self.folder / "comments.db")
        with self.assertRaises(ValueError):
            comments.Monitor(self.folder, {}, lambda message: None)
        self.assertEqual(target.read_bytes(), before)

    def test_database_fifo_is_rejected(self):
        self.fifo(self.folder / "comments.db")
        with self.assertRaises(ValueError):
            comments.Monitor(self.folder, {}, lambda message: None)

    def test_database_sidecar_symlink_is_rejected(self):
        target = self.folder / "victim.txt"
        target.write_text("KEEP")
        self.symlink(target, self.folder / "comments.db-journal")
        with self.assertRaises(ValueError):
            comments.Monitor(self.folder, {}, lambda message: None)
        self.assertEqual(target.read_text(), "KEEP")

    def test_database_sidecar_checked_on_tick(self):
        monitor = self.monitor(dict(documents=["doc"], authors=["guest"], skip_history=False))
        self.assertEqual(monitor.tick(), "connected")
        target = self.folder / "victim.txt"
        target.write_text("KEEP")
        self.symlink(target, self.folder / "comments.db-journal")
        with self.assertRaises(ValueError):
            monitor.tick()
        self.assertEqual(target.read_text(), "KEEP")

    def test_drafts_symlink_is_rejected(self):
        monitor = self.monitor(dict(documents=["doc"], authors=["guest"], skip_history=False))
        target = self.folder / "victim.txt"
        target.write_text("KEEP")
        self.symlink(target, self.folder / "drafts.json")
        with self.assertRaises(ValueError):
            monitor.tick()
        self.assertEqual(target.read_text(), "KEEP")

    def test_drafts_fifo_is_rejected(self):
        monitor = self.monitor(dict(documents=["doc"], authors=["guest"], skip_history=False))
        self.fifo(self.folder / "drafts.json")
        with self.assertRaises(ValueError):
            monitor.tick()

    def test_temp_symlink_does_not_overwrite_target(self):
        monitor = self.monitor(dict(documents=["doc"], authors=["guest"], skip_history=False))
        target = self.folder / "victim.txt"
        target.write_text("KEEP")
        self.symlink(target, self.folder / "drafts.tmp")
        self.assertEqual(monitor.tick(), "connected")
        self.assertEqual(target.read_text(), "KEEP")
        self.assertEqual(json.loads((self.folder / "drafts.json").read_text()), [])

    def test_replace_failure_preserves_existing_drafts_and_cleans_temp(self):
        monitor = self.monitor(dict(documents=["doc"], authors=["guest"], skip_history=False))
        drafts = self.folder / "drafts.json"
        drafts.write_text("old")
        with patch("os.replace", side_effect=OSError("disk full")):
            with self.assertRaises(OSError):
                monitor.tick()
        self.assertEqual(drafts.read_text(), "old")
        self.assertFalse((self.folder / "drafts.tmp").exists())
        self.assertEqual(list(self.folder.glob(".drafts.json.*")), [])


class ReferencesAndContract(unittest.TestCase):
    def test_reference_accepts_lark_document_hosts(self):
        cases = [
            ("https://open.feishu.cn/docx/AbC123", ("docx", "AbC123")),
            ("https://www.larksuite.com/wiki/XyZ789/?from=copy#frag", ("wiki", "XyZ789")),
            ("https://open.larksuite.com/docx/Tok", ("docx", "Tok")),
            ("https://www.feishu.cn/wiki/Tok", ("wiki", "Tok")),
            ("https://open.feishu.cn/docx/Tok/", ("docx", "Tok")),
            ("HTTPS://OPEN.FEISHU.CN/docx/Tok", ("docx", "Tok")),
            ("  Token123  ", ("token", "Token123")),
        ]
        for value, expected in cases:
            with self.subTest(value=value):
                self.assertEqual(comments.reference(value), expected)
        for value in [
            "http://open.feishu.cn/docx/Tok",
            "https://open.feishu.cn/docs/Tok",
            "https://open.feishu.cn/sheets/Tok",
            "https://open.feishu.example.org/wiki/Tok",
            "https://open.feishu.cn/wiki/Tok/extra",
            "https://open.feishu.cn/wiki/",
            "",
        ]:
            with self.subTest(invalid=value):
                with self.assertRaises(ValueError):
                    comments.reference(value)

    def test_chinese_comment_round_trip(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        path = Path(folder.name)
        messages = []
        api = Mock()
        api.resolve.return_value = "doc"
        api.identity.return_value = "owner"
        api.threads.return_value = [("1", "quote", [reply(text="请帮我看一下")], True)]
        api.api.return_value = {"reply_id": "2"}
        monitor = comments.Monitor(path, dict(documents=["doc"], authors=["guest"],
                                              skip_history=False, mode="auto"), messages.append)
        self.addCleanup(monitor.db.close)
        monitor.api = api
        monitor.tick()
        self.assertIn("请帮我看一下", messages[-1]["text"])
        monitor.answer(messages[-1]["id"], json.dumps({"reply": "好的，已处理。"}, ensure_ascii=False))
        monitor.tick()
        self.assertEqual(monitor.db.execute("SELECT state FROM job").fetchone()[0], "sent")
        self.assertEqual(api.api.call_args.args[-1]["content"]["elements"][0]["text_run"]["text"],
                         "好的，已处理。")

    def test_pagination_contract(self):
        lark = comments.Lark("")
        lark.api = Mock(side_effect=[
            {"items": [1], "has_more": True, "page_token": "next"},
            {"items": [2], "has_more": False},
        ])
        self.assertEqual(list(lark.pages("path")), [1, 2])
        self.assertEqual(lark.api.call_args_list[1].args[1]["page_token"], "next")
        lark = comments.Lark("")
        lark.api = Mock(return_value={"items": [3]})
        self.assertEqual(list(lark.pages("path")), [3])
        for responses in [
            [{"items": [], "has_more": True, "page_token": "same"},
             {"items": [], "has_more": True, "page_token": "same"}],
            [{"items": [], "has_more": True, "page_token": None}],
            [{"items": {"not": "a list"}, "has_more": False}],
        ]:
            lark = comments.Lark("")
            lark.api = Mock(side_effect=responses)
            with self.subTest(responses=responses):
                with self.assertRaises(ValueError):
                    list(lark.pages("path"))

    def test_background_setting_must_be_string(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        path = Path(folder.name)
        messages = []
        api = Mock()
        api.resolve.return_value = "doc"
        api.identity.return_value = "owner"
        api.threads.return_value = []
        monitor = comments.Monitor(path, dict(documents=["doc"], authors=["guest"], skip_history=False,
                                              mode="confirm", background=123), messages.append)
        self.addCleanup(monitor.db.close)
        monitor.api = api
        with self.assertRaisesRegex(ValueError, "Invalid background file"):
            monitor.tick()
        monitor.config["background"] = ["not", "a", "path"]
        with self.assertRaisesRegex(ValueError, "Invalid background file"):
            monitor.tick()

    def test_background_file_read_is_bounded(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        path = Path(folder.name)
        background = path / "guide.txt"
        messages = []
        api = Mock()
        api.resolve.return_value = "doc"
        api.identity.return_value = "owner"
        api.threads.return_value = []
        monitor = comments.Monitor(path, dict(documents=["doc"], authors=["guest"], skip_history=False,
                                              mode="confirm", background=str(background)), messages.append)
        self.addCleanup(monitor.db.close)
        monitor.api = api
        background.write_bytes(b"a" * 32768)
        self.assertEqual(monitor.tick(), "connected")
        background.write_bytes(b"a" * 32769)
        with self.assertRaises(ValueError):
            monitor.tick()
        background.write_bytes(b"a" * 10)
        original_open = Path.open

        def open_file(path, *args, **kwargs):
            if path == background:
                return io.BytesIO(b"a" * 32769)
            return original_open(path, *args, **kwargs)

        with patch.object(Path, "open", open_file):
            with self.assertRaisesRegex(ValueError, "Invalid background file"):
                monitor.tick()
        background.write_bytes(b"\xff" * 10)
        with self.assertRaises(ValueError):
            monitor.tick()

    def test_cli_output_is_bounded(self):
        lark = comments.Lark("")
        created = []

        def popen(args, **kwargs):
            process = FakeProcess(args, output=b'{"ok": true, "data": {}}', **kwargs)
            created.append(process)
            return process

        with patch("comments.subprocess.run", side_effect=AssertionError("unexpected run")):
            with patch("comments.tempfile.TemporaryFile") as tempfile_mock:
                with patch("comments.subprocess.Popen", side_effect=popen):
                    self.assertEqual(lark.run("auth", "status"), {"ok": True, "data": {}})
        tempfile_mock.assert_not_called()
        self.assertEqual(created[0].wait_timeout, 40)
        self.assertIs(created[0].kwargs["stdin"], comments.subprocess.DEVNULL)
        self.assertEqual(created[0].kwargs["stdout"], comments.subprocess.PIPE)
        self.assertEqual(created[0].kwargs["stderr"], comments.subprocess.DEVNULL)

        def oversized(args, **kwargs):
            process = FakeProcess(args, output=b"x" * 33, **kwargs)
            created.append(process)
            return process

        with patch.object(comments, "MAX_CLI_OUTPUT_BYTES", 32):
            with patch("comments.subprocess.Popen", side_effect=oversized):
                with self.assertRaisesRegex(ValueError, "Response too large"):
                    lark.run("auth", "status")
        self.assertTrue(created[1].killed)

        def failing(args, **kwargs):
            process = FakeProcess(args, output=b"", code=1, **kwargs)
            created.append(process)
            return process

        with patch("comments.subprocess.Popen", side_effect=failing):
            with self.assertRaises(subprocess.CalledProcessError):
                lark.run("auth", "status")

        def timing_out(args, **kwargs):
            process = FakeProcess(args, output=b"", timeout=True, **kwargs)
            created.append(process)
            return process

        with patch("comments.subprocess.Popen", side_effect=timing_out):
            with self.assertRaises(subprocess.TimeoutExpired):
                lark.run("auth", "status")
        self.assertTrue(created[-1].killed)

    def test_cli_oversized_output_survives_kill_race(self):
        lark = comments.Lark("")
        errors = []
        original_hook = threading.excepthook
        threading.excepthook = lambda args: errors.append(args)
        self.addCleanup(setattr, threading, "excepthook", original_hook)

        def popen(args, **kwargs):
            process = FakeProcess(args, output=b"x" * 33, **kwargs)
            process.kill = Mock(side_effect=OSError("already exited"))
            return process

        with patch.object(comments, "MAX_CLI_OUTPUT_BYTES", 32):
            with patch("comments.subprocess.Popen", side_effect=popen):
                with self.assertRaisesRegex(ValueError, "Response too large"):
                    lark.run("auth", "status")
        self.assertEqual(errors, [])

    def test_cli_deep_nested_response_is_invalid(self):
        lark = comments.Lark("")

        def popen(args, **kwargs):
            return FakeProcess(args, output=b"[" * 2000 + b"]" * 2000, **kwargs)

        with patch("comments.subprocess.run", side_effect=AssertionError("unexpected run")):
            with patch("comments.subprocess.Popen", side_effect=popen):
                with self.assertRaisesRegex(ValueError, "Invalid response"):
                    lark.run("api", "GET", "/open-apis/drive/v1/files/doc/comments")

    def test_deep_nested_document_response_does_not_block_other_documents(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        outputs = [
            json.dumps({"identities": {"user": {"available": True, "openId": "owner"}}}).encode(),
            b"[" * 2000 + b"]" * 2000,
            json.dumps({"ok": True, "identity": "user", "data": {
                "items": [{"comment_id": "8", "is_solved": False, "quote": "q", "is_whole": False}],
                "has_more": False}}).encode(),
            json.dumps({"ok": True, "identity": "user", "data": {
                "items": [reply(rid="9")], "has_more": False}}).encode(),
        ]

        def popen(args, **kwargs):
            return FakeProcess(args, output=outputs.pop(0), **kwargs)

        config = {"documents": ["https://open.feishu.cn/docx/doc1", "https://open.feishu.cn/docx/doc2"],
                  "authors": ["guest"], "trigger": "all", "mode": "observe", "skip_history": False}
        monitor = comments.Monitor(Path(folder.name), config, lambda message: None)
        self.addCleanup(monitor.db.close)
        with patch("comments.subprocess.run", side_effect=AssertionError("unexpected run")):
            with patch("comments.subprocess.Popen", side_effect=popen):
                with self.assertRaisesRegex(ValueError, "Document scan failed"):
                    monitor.tick()
        self.assertEqual(monitor.db.execute("SELECT state FROM job").fetchall(), [("observed",)])

    def test_cli_post_data_uses_stdin(self):
        lark = comments.Lark("")
        created = []

        def popen(args, **kwargs):
            process = FakeProcess(args, output=b'{"ok": true, "identity": "user", "data": {"reply_id": "r1"}}',
                                  **kwargs)
            created.append(process)
            return process

        payload = {"content": {"elements": [{"type": "text_run", "text_run": {"text": "x" * 200000}}]}}
        with patch("comments.subprocess.run", side_effect=AssertionError("unexpected run")):
            with patch("comments.subprocess.Popen", side_effect=popen):
                self.assertEqual(lark.api("drive/v1/files/doc/comments/1/replies",
                                          {"file_type": "docx"}, payload), {"reply_id": "r1"})
        args = created[0].args
        self.assertEqual(args[args.index("--data") + 1], "-")
        self.assertFalse(any("x" * 100 in arg for arg in args))
        self.assertEqual(json.loads(created[0].stdin_data.decode("utf-8")), payload)

    def test_channel_send_rejects_invalid_requests(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        path = Path(folder.name)
        messages = []
        api = Mock()
        api.resolve.return_value = "doc"
        api.identity.return_value = "owner"
        api.threads.return_value = [("1", "quote", [reply()], True)]
        api.api.return_value = {"reply_id": "2"}
        monitor = comments.Monitor(path, dict(documents=["doc"], authors=["guest"],
                                              skip_history=False, mode="auto"), messages.append)
        self.addCleanup(monitor.db.close)
        monitor.api = api
        monitor.tick()
        runtime = comments.Runtime()
        runtime.monitor = monitor
        runtime.write = Mock()
        with self.assertRaises(ValueError):
            runtime.handle("channel.send", {"contribution": "other", "ref": "r", "reply_to": messages[-1]["id"],
                                            "kind": "answer", "text": '{"reply":"ok"}'})
        with self.assertRaises(ValueError):
            runtime.handle("channel.send", {"contribution": comments.CHANNEL, "ref": "r", "reply_to": "unknown",
                                            "kind": "answer", "text": '{"reply":"ok"}'})
        self.assertEqual(runtime.handle("channel.send", {"contribution": comments.CHANNEL, "ref": "r",
                                                         "reply_to": messages[-1]["id"], "kind": "note",
                                                         "text": "note"}), {"message_id": "r"})

    def test_ttl_expires_with_epoch_clock(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        path = Path(folder.name)
        messages = []
        api = Mock()
        api.resolve.return_value = "doc"
        api.identity.return_value = "owner"
        api.threads.return_value = [("1", "quote", [reply()], True)]
        monitor = comments.Monitor(path, dict(documents=["doc"], authors=["guest"],
                                              skip_history=False, mode="auto"), messages.append)
        self.addCleanup(monitor.db.close)
        monitor.api = api
        now = [1_700_000_000.0]
        original = comments.time
        comments.time = type("Clock", (), {"time": staticmethod(lambda: now[0])})
        self.addCleanup(setattr, comments, "time", original)
        monitor.tick()
        self.assertEqual(monitor.db.execute("SELECT state FROM job").fetchone()[0], "queued")
        now[0] += comments.TTL + 1
        monitor.tick()
        self.assertEqual(monitor.db.execute("SELECT state FROM job").fetchone()[0], "expired")


if __name__ == "__main__":
    unittest.main()
