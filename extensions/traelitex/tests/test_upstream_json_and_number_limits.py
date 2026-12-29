"""Upstream JSON and number robustness: deep nesting, non-finite numbers and Retry-After overflow."""
import http.client
import io
import json
import os
import shutil
import tempfile
import unittest

from helpers import fast_client, mock_server
from traelite_persona import frontier, json_depth, normalizer as norm, trae_http, wire, write_client
from traelite_persona.store import Store
from traelite_persona.trae_http import Client, PassportReply, UpstreamError
from traelite_persona.write_store import CARD_SCRUB_META, WriteStore

DEEP_JSON = "[" * 2000 + "]" * 2000
DEEP_200 = "[" * 200 + "]" * 200


class _FakeResponse:
    def __init__(self, body=b"", status=200, exc=None, headers=None):
        self.body = body
        self.status = status
        self.exc = exc
        self.headers = headers or {}

    def getcode(self):
        return self.status

    def read(self, n=-1):
        if self.exc is not None:
            raise self.exc
        return self.body

    def close(self):
        pass

    def __enter__(self):
        return self

    def __exit__(self, *args):
        return False


class _FakeOpener:
    def __init__(self, response):
        self.response = response

    def open(self, req, timeout=None):
        return self.response


class JsonDepthTest(unittest.TestCase):
    def test_deep_json_response_is_classified_changed(self):
        client = Client("http://127.0.0.1:9", "a=1", pace=(0, 0),
                        opener=_FakeOpener(_FakeResponse(DEEP_JSON.encode())))
        with self.assertRaises(UpstreamError) as cm:
            client.post("/api/example", {})
        self.assertEqual(cm.exception.kind, "changed")

    def test_passport_reply_deep_json_is_empty_object(self):
        self.assertEqual(PassportReply(200, {}, DEEP_JSON.encode()).json(), {})

    def test_body_read_timeout_and_incomplete_read_are_offline(self):
        for exc in (TimeoutError("timed out"), http.client.IncompleteRead(b"x", 9)):
            with self.subTest(exc=type(exc).__name__):
                client = Client("http://127.0.0.1:9", "a=1", pace=(0, 0),
                                opener=_FakeOpener(_FakeResponse(exc=exc)))
                with self.assertRaises(UpstreamError) as cm:
                    client.post("/api/example", {})
                self.assertEqual(cm.exception.kind, "offline")

    def test_challenge_header_wins_when_body_read_fails(self):
        headers = {"x-vc-bdturing-parameters": "{}"}
        client = Client("http://127.0.0.1:9", "a=1", pace=(0, 0),
                        opener=_FakeOpener(_FakeResponse(exc=OSError("reset"), headers=headers)))
        with self.assertRaises(UpstreamError) as cm:
            client.post("/api/example", {})
        self.assertEqual(cm.exception.kind, "challenge")
        plain = Client("http://127.0.0.1:9", "a=1", pace=(0, 0),
                       opener=_FakeOpener(_FakeResponse(exc=OSError("reset"))))
        with self.assertRaises(UpstreamError) as cm:
            plain.post("/api/example", {})
        self.assertEqual(cm.exception.kind, "offline")

    def test_deep_json_in_message_content_and_cards_is_tolerated(self):
        for deep in (DEEP_200, DEEP_JSON):
            raw = {"id": "msg-deep", "source": 2, "message_type": "reply", "create_time": "1797000000000",
                   "sender": {"user_type": 2, "claw_id": "61", "nickname": "示例助手"},
                   "content": deep}
            row = norm.parse_message(raw)
            self.assertIsNotNone(row)
            self.assertEqual(row["message_id"], "msg-deep")
            self.assertTrue(row["text"].startswith("[[["))
            self.assertIsNone(norm._json(deep))
            self.assertIsNone(write_client._json(deep))

    def test_frontier_decode_event_treats_deep_json_as_text(self):
        for deep in (DEEP_200, DEEP_JSON):
            frame = frontier.Frame(payload_type="message", payload=deep.encode())
            event = frontier.decode_event(frame)
            self.assertEqual(event["event"], "message")
            self.assertEqual(event["data"], deep)

    def test_peer_ignores_deep_json_line_and_answers_next_request(self):
        for deep in (DEEP_200, DEEP_JSON):
            reader = io.StringIO(deep + "\n" + json.dumps({"id": 1, "method": "manifest"}) + "\n")
            writer = io.StringIO()
            peer = wire.Peer(reader, writer, lambda method, params: {"method": method})
            peer.serve()
            peer._pool.shutdown(wait=True)
            lines = writer.getvalue().splitlines()
            self.assertEqual(len(lines), 1)
            self.assertEqual(json.loads(lines[0]), {"id": 1, "result": {"method": "manifest"}})


class ExplicitJsonDepthTest(unittest.TestCase):
    def test_depth_limit_boundary_and_lexical_skips(self):
        limit = json_depth.MAX_JSON_DEPTH
        self.assertIsInstance(json_depth.loads("[" * limit + "]" * limit), list)
        for depth in (limit + 1, 200, 2000):
            with self.assertRaises(ValueError, msg=str(depth)):
                json_depth.loads("[" * depth + "]" * depth)
            with self.assertRaises(ValueError, msg=str(depth)):
                json_depth.loads('{"a":' * depth + "1" + "}" * depth)
        inner = "[[[[{{{{\\\"[[["
        nested = json.dumps({"s": inner, "n": [1, {"k": 2}]})
        self.assertEqual(json_depth.loads(nested), {"s": inner, "n": [1, {"k": 2}]})
        self.assertEqual(json_depth.loads('{"a": [1, 2]}'), {"a": [1, 2]})
        for malformed in ("[", '{"a": "unterminated', "[]]"):
            with self.assertRaises(ValueError, msg=malformed):
                json_depth.check_depth(malformed)

    def test_deep_json_rejected_by_every_json_entry_point(self):
        client = Client("http://127.0.0.1:9", "a=1", pace=(0, 0))
        for deep in (DEEP_200, DEEP_JSON):
            self.assertIsNone(norm._json(deep))
            self.assertIsNone(write_client._json(deep))
            self.assertEqual(PassportReply(200, {}, deep.encode()).json(), {})
            with self.assertRaises(UpstreamError) as cm:
                client._answer("/api/example", {}, deep.encode())
            self.assertEqual(cm.exception.kind, "changed")
            self.assertEqual(WriteStore.result({"result_json": deep}), {})

    def test_deep_json_in_stored_rows_is_tolerated(self):
        directory = tempfile.mkdtemp(prefix="traelite-json-depth-")
        self.addCleanup(shutil.rmtree, directory, True)
        store = Store(os.path.join(directory, "traelite.db"))
        self.addCleanup(store.close)
        WriteStore(store)  # creates the write tables
        with store.tx() as db:
            db.execute("INSERT INTO messages(account_id,scope,group_id,message_id,text,sent_at_ms,created_at_ms,"
                       "extra_json) VALUES('acct','group','g1','m1','旧消息',1,1,?)", (DEEP_JSON,))
            db.execute("DELETE FROM meta WHERE key=?", (CARD_SCRUB_META,))
            db.execute("INSERT INTO interrupt_cards(account_id,message_id,card_key,questions_json,observed_at_ms,"
                       "updated_at_ms) VALUES('acct','m1','card:1',?,1,1)", (DEEP_JSON,))
        store._scrub_legacy_text()
        self.assertEqual(store.one("SELECT extra_json FROM messages WHERE message_id='m1'")[0], "{}")
        writes = WriteStore(store)
        self.assertEqual(writes.card("acct", "m1", "card:1")["questions"], [])
        with store.tx() as db:
            db.execute("INSERT INTO write_ops(account_id,op_key,args_hash,result_json,created_at_ms,updated_at_ms) "
                       "VALUES('acct','k1','h',?,1,1)", (DEEP_JSON,))
            db.execute("INSERT INTO interrupt_cards(account_id,message_id,card_key,questions_json,observed_at_ms,"
                       "updated_at_ms) VALUES('acct','m2','card:2',?,1,1)", (DEEP_JSON,))
        writes2 = WriteStore(store)
        self.assertEqual(writes2.result(writes2.op("acct", "k1")), {})
        self.assertEqual(writes2.card("acct", "m2", "card:2")["questions"], [])


class NonFiniteNumberTest(unittest.TestCase):
    def test_time_and_status_helpers_ignore_non_finite_numbers(self):
        for bad in ("1e400", float("inf"), float("-inf"), "nan", "NaN", float("nan")):
            self.assertEqual(norm.to_ms(bad), 0, repr(bad))
            self.assertEqual(norm.agent_status(bad), ("unknown", ""), repr(bad))
        self.assertEqual(norm.to_ms("1797000000000"), 1797000000000)
        self.assertEqual(norm.agent_status(1), ("online", "status_1"))

    def test_parse_conversation_workspace_agent_and_message_tolerate_non_finite_numbers(self):
        conv = norm.parse_conversation({
            "session_id": "7200000000000000011", "kind": float("inf"), "name": "示例群",
            "unread_cnt": float("inf"), "last_msg_time": "1e400"})
        self.assertIsNotNone(conv)
        self.assertEqual((conv["kind"], conv["unread"], conv["last_message_at_ms"]), (0, 0, 0))
        ws = norm.parse_workspace({"workspace_id": "7100000000000000001", "name": "示例空间",
                                   "conversation_count": float("inf"), "updated_at": "1e400"})
        self.assertIsNotNone(ws)
        self.assertEqual((ws["conversation_count"], ws["updated_at_ms"]), (0, 0))
        agent = norm.parse_agent({"agent_id": "6100000000000000001", "agent_name": "示例助手A",
                                  "deploy_type": float("inf")})
        self.assertIsNotNone(agent)
        self.assertEqual(agent["deploy_type"], 0)
        raw = {"id": "msg-inf", "source": 1, "message_type": None, "create_time": "1797000000000",
               "sender": {"user_type": 1, "user_id": "8100000000000000001", "nickname": "示例用户"},
               "content": "<p>正常消息</p>", "files": [{"file_name": "a.txt", "file_uri": "u/1",
                                                         "size": float("inf")}]}
        row = norm.parse_message(raw)
        self.assertIsNotNone(row)
        self.assertIn("正常消息", row["text"])
        self.assertIsNone(row["attachments"][0]["size"])
        # A non-finite source or user_type drops the event instead of aborting the round.
        self.assertIsNone(norm.parse_message(dict(raw, source=float("inf"), id="msg-inf-source")))
        bad_user = dict(raw, id="msg-inf-user", sender=dict(raw["sender"], user_type=float("inf")))
        self.assertIsNotNone(norm.parse_message(bad_user))
        self.assertIsNone(norm.parse_message(dict(raw, create_time="1e400", id="msg-inf-time")))

    def test_retry_after_non_finite_is_ignored(self):
        self.assertEqual(trae_http._retry_after({"Retry-After": "1e400"}), 0)
        self.assertEqual(trae_http._retry_after({"Retry-After": "inf"}), 0)
        self.assertEqual(trae_http._retry_after({"Retry-After": "42"}), 42)
        mock = mock_server.Mock().start()
        self.addCleanup(mock.stop)
        client = fast_client(mock.base_url, mock_server.GOOD_COOKIE, organization_id=mock_server.ORG)
        mock.faults.append((None, {"status": 429, "headers": {"Retry-After": "1e400"}}))
        with self.assertRaises(UpstreamError) as cm:
            client.list_agents()
        self.assertEqual((cm.exception.kind, cm.exception.retry_after), ("rate_limited", 0))


if __name__ == "__main__":
    unittest.main()
