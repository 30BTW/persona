"""Attachment failures map to AttachmentError codes for backcheck requests and body reads."""
import http.client
import json
import os
import shutil
import sqlite3
import tempfile
import unittest
from unittest import mock

import helpers  # noqa: F401
from traelite_persona import attachments as att
from traelite_persona.store import Store
from traelite_persona.trae_http import UpstreamError


class _BackcheckClient:
    origin = "https://lite.trae.cn"

    def __init__(self, kind, raw=None):
        self.kind = kind
        self.raw = raw
        self.calls = 0

    def find_message_by_time(self, *args, **kwargs):
        self.calls += 1
        if self.raw is not None:
            return self.raw
        raise UpstreamError(self.kind, 401 if self.kind == "auth" else 0,
                            path="/api/coze_claw/message/list")


class _BodyResponse:
    status = 200

    def __init__(self, body=b"", exc=None):
        self.body = body
        self.exc = exc
        self.pos = 0
        self.headers = {"Content-Type": "text/plain", "Content-Length": str(len(body) if body else 100)}

    def read(self, n=-1):
        if self.exc is not None:
            raise self.exc
        if n is None or n < 0:
            n = len(self.body) - self.pos
        chunk = self.body[self.pos:self.pos + n]
        self.pos += len(chunk)
        return chunk

    def close(self):
        pass


class _Opener:
    def __init__(self, response=None, exc=None):
        self.response = response
        self.exc = exc

    def open(self, req, timeout=None):
        if self.exc is not None:
            raise self.exc
        return self.response


class AttachmentFailureMappingTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="traelite-att-")
        self.addCleanup(shutil.rmtree, self.dir, True)
        self.store = Store(os.path.join(self.dir, "traelite.db"))
        self.addCleanup(self.store.close)
        with self.store.tx() as db:
            db.execute(
                "INSERT INTO attachments(account_id,group_id,thread_id,message_id,owner_message_id,ordinal,key,kind,"
                "name,mime,size,downloadable,is_reference,source,inline_index,sent_at_ms) "
                "VALUES('acct','g1','','m1','m1',0,'k1','file','a.txt','text/plain',10,1,0,'file',-1,1)")

    def manager(self, client):
        return att.Manager(self.store, lambda: client, lambda: "acct", clock=lambda: 1000)

    def test_backcheck_upstream_errors_become_attachment_error_codes(self):
        expected = {"auth": "auth", "challenge": "challenge", "rate_limited": "rate_limited",
                    "forbidden": "forbidden", "offline": "offline", "api": "message_not_found",
                    "changed": "message_not_found"}
        for kind, code in expected.items():
            with self.subTest(kind=kind):
                with self.store.tx() as db:
                    db.execute("DELETE FROM meta WHERE key LIKE 'attachment_backcheck:%'")
                with self.assertRaises(att.AttachmentError) as cm:
                    self.manager(_BackcheckClient(kind)).ensure("m:m1:k1", att.MAX_FILE_BYTES)
                self.assertEqual(cm.exception.code, code)

    def test_backcheck_mark_is_set_only_after_a_definitive_lookup(self):
        attachment = self.store.attachment("acct", "m1", "k1")
        manager = self.manager(None)
        failing = _BackcheckClient("auth")
        with self.assertRaises(att.AttachmentError) as cm:
            manager._backcheck(attachment, failing)
        self.assertEqual(cm.exception.code, "auth")
        self.assertEqual(self.store.one("SELECT COUNT(*) FROM meta WHERE key LIKE 'attachment_backcheck:%'")[0], 0)
        raw = {"id": "m1", "source": 2, "message_type": "reply", "create_time": "1000",
               "sender": {"user_type": 2, "claw_id": "61", "nickname": "示例助手"},
               "content": json.dumps({"message_data": {"reply": {"content": "附件"}}}),
               "files": [{"file_name": "a.txt", "file_uri": "u/1"}]}
        working = _BackcheckClient("offline", raw=raw)
        self.assertEqual(manager._backcheck(attachment, working), ("u/1", ""))
        self.assertEqual(working.calls, 1)
        self.assertEqual(self.store.locator("acct", "g1", "m1", "k1"), "u/1")
        self.assertEqual(self.store.one("SELECT COUNT(*) FROM meta WHERE key LIKE 'attachment_backcheck:%'")[0], 1)

    def _download(self, opener, name="a.txt"):
        client = _BackcheckClient("offline")
        attachment = {"name": name, "mime": "text/plain", "source": "file", "kind": "file"}
        with mock.patch.object(att.urllib.request, "build_opener", lambda *a, **k: opener):
            return self.manager(client)._download("https://lite.trae.cn/file", 1024, attachment, client, "f" * 64)

    def test_body_read_failures_become_offline_attachment_errors(self):
        for exc in (http.client.IncompleteRead(b"x", 99), TimeoutError("timed out")):
            with self.subTest(exc=type(exc).__name__):
                with self.assertRaises(att.AttachmentError) as cm:
                    self._download(_Opener(response=_BodyResponse(exc=exc)))
                self.assertEqual(cm.exception.code, "offline")
        with self.assertRaises(att.AttachmentError) as cm:
            self._download(_Opener(exc=http.client.BadStatusLine("garbage")))
        self.assertEqual(cm.exception.code, "offline")
        leftover = [n for n in os.listdir(att.cache_dir_for(self.store.path)) if n.startswith(".part-")]
        self.assertEqual(leftover, [])

    def test_successful_body_download_still_works(self):
        out = self._download(_Opener(response=_BodyResponse(body=b"hello")))
        self.assertEqual((out["size"], out["mime"], out["cached"]), (5, "text/plain", False))
        with open(out["path"], "rb") as f:
            self.assertEqual(f.read(), b"hello")

    def test_cache_write_and_read_failures_become_cache_error(self):
        with mock.patch.object(self.store, "upsert_cache", side_effect=sqlite3.OperationalError("disk")):
            with self.assertRaises(att.AttachmentError) as cm:
                self._download(_Opener(response=_BodyResponse(body=b"hello")))
            self.assertEqual(cm.exception.code, "cache_error")
        directory = att.cache_dir_for(self.store.path)
        self.assertEqual([n for n in os.listdir(directory) if n.startswith(".part-")], [])
        with self.assertRaises(att.AttachmentError) as cm:
            att._read_cached(os.path.join(self.dir, "missing.bin"), 10)
        self.assertEqual(cm.exception.code, "cache_error")


if __name__ == "__main__":
    unittest.main()
