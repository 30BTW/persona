"""MOCK_WEB_PUBLISHING=1 (scripts/mock/web_publishing_mock.py): published pages with page data and owner sign-in for the
apps' screens (#26631). The claim link signs a browser in only on a top-level navigation, once; page data reads, deletes,
clears and exports; the read-only lock needs the page's revision; sign-out of all pages ends every session."""
import json
import socket
import unittest
from http.client import HTTPConnection
from urllib.parse import urlparse

from test_mock_hub_mesh import Mock


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


class WebPublishingMockTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.port = free_port()
        cls.hub = Mock(cls.port, MOCK_WEB_PUBLISHING="1")
        cls.addClassCleanup(cls.hub.stop)

    def setUp(self):
        self.call("GET", "/mock/web_publishing?reset=1")

    def call(self, method, path, body=None, headers=None):
        conn = HTTPConnection("127.0.0.1", self.port, timeout=5)
        data = json.dumps(body).encode() if body is not None else None
        conn.request(method, path, body=data, headers=dict({"Authorization": "Bearer mock"}, **(headers or {})))
        res = conn.getresponse()
        raw = res.read()
        conn.close()
        try:
            payload = json.loads(raw) if raw else None
        except ValueError:
            payload = raw.decode()
        return res.status, dict(res.getheaders()), payload

    def test_lists_pages_with_their_data_totals_on_a_separate_publishing_origin(self):
        _, _, config = self.call("GET", "/api/v1/artifacts/config")
        self.assertEqual(config["public_origin"], "http://localhost:%d" % self.port)
        _, _, listed = self.call("GET", "/api/v1/artifacts")
        pages = {a["artifact_id"]: a for a in listed["artifacts"]}
        self.assertEqual(pages["art_trip"]["state_key_count"], 6)
        self.assertGreater(pages["art_trip"]["state_bytes"], 0)
        self.assertEqual(pages["art_reading"]["state_key_count"], 0)
        self.assertTrue(pages["art_old"]["owner_state_locked"])
        self.assertIsNone(pages["art_old"]["url"])

    def test_claim_signs_in_once_and_only_on_a_document_navigation(self):
        _, _, session = self.call("POST", "/api/v1/artifacts/owner-session", {"artifact_id": "art_trip"})
        self.assertEqual(session["public_url"], "http://localhost:%d/s/trip_token/" % self.port)
        claim = urlparse(session["claim_url"])
        self.assertEqual(claim.path, "/s/trip_token/__persona/claim")
        target = claim.path + "?" + claim.query
        status, headers, _ = self.call("GET", target)  # a link preview: no Sec-Fetch-Dest
        self.assertEqual((status, headers.get("Set-Cookie")), (303, None))
        status, headers, _ = self.call("GET", target, headers={"Sec-Fetch-Dest": "document"})
        self.assertEqual(status, 303)
        self.assertEqual(headers["Location"], "/s/trip_token/")
        cookie = headers["Set-Cookie"].split(";")[0]
        self.assertIn("HttpOnly", headers["Set-Cookie"])
        _, _, me = self.call("GET", "/s/trip_token/__state/_session", headers={"Cookie": cookie})
        self.assertEqual(me["mode"], "owner")
        status, headers, _ = self.call("GET", target, headers={"Sec-Fetch-Dest": "document"})  # replayed
        self.assertEqual((status, headers.get("Set-Cookie")), (303, None))
        _, _, seen = self.call("GET", "/mock/web_publishing")
        self.assertEqual([c["sec_fetch_dest"] for c in seen["claim_requests"]], ["", "document", "document"])

        _, _, revoked = self.call("POST", "/api/v1/artifacts/owner-sessions/revoke-all")
        self.assertEqual(revoked, {"revoked": 1})
        _, _, me = self.call("GET", "/s/trip_token/__state/_session", headers={"Cookie": cookie})
        self.assertEqual(me["mode"], "visitor")

    def test_switches_refuse_claims_and_make_visitor_pages_sign_in(self):
        _, _, session = self.call("POST", "/api/v1/artifacts/owner-session", {"artifact_id": "art_trip"})
        claim = urlparse(session["claim_url"])
        self.call("GET", "/mock/web_publishing?refuse_claims=1&auto_sign_in=on")
        status, headers, _ = self.call("GET", claim.path + "?" + claim.query, headers={"Sec-Fetch-Dest": "document"})
        self.assertEqual((status, headers.get("Set-Cookie")), (303, None))
        _, _, session = self.call("POST", "/api/v1/artifacts/owner-session", {"artifact_id": "art_trip"})
        claim = urlparse(session["claim_url"])
        _, headers, _ = self.call("GET", claim.path + "?" + claim.query, headers={"Sec-Fetch-Dest": "document"})
        self.assertIn("Set-Cookie", headers)  # only the next one was refused
        _, _, page = self.call("GET", "/s/trip_token/")
        self.assertIn("if(true)location.href", page)
        self.call("GET", "/mock/web_publishing?auto_sign_in=off")
        _, _, page = self.call("GET", "/s/trip_token/")
        self.assertIn("if(false)location.href", page)

    def test_page_sign_in_redirects_to_the_app_origin_and_return_to_mints_a_claim(self):
        status, headers, _ = self.call("GET", "/s/trip_token/__persona/login?return_to=%2Fs%2Ftrip_token%2Fday-2")
        self.assertEqual(status, 302)
        self.assertTrue(headers["Location"].startswith("http://127.0.0.1:%d/artifacts/sign-in?return_to=" % self.port))
        _, _, session = self.call("POST", "/api/v1/artifacts/owner-session", {"return_to": "/s/trip_token/day-2"})
        self.assertIn("/s/trip_token/__persona/claim?c=", session["claim_url"])
        status, _, _ = self.call("POST", "/api/v1/artifacts/owner-session", {"artifact_id": "art_old"})
        self.assertEqual(status, 409)

    def test_page_data_list_item_delete_clear_and_export(self):
        _, _, page = self.call("GET", "/api/v1/artifacts/art_trip/state?scope=mine&limit=2")
        self.assertEqual([i["key"] for i in page["items"]], ["progress:day-1", "progress:day-2"])
        self.assertEqual(page["items"][0]["updated_by"], "assistant")
        self.assertEqual(page["usage"]["mine_keys"], 4)
        _, _, more = self.call("GET", "/api/v1/artifacts/art_trip/state?scope=mine&limit=2&cursor=" + page["next_cursor"])
        self.assertEqual([i["key"] for i in more["items"]], ["settings/theme", "todos"])
        self.assertIsNone(more["next_cursor"])
        _, _, found = self.call("GET", "/api/v1/artifacts/art_trip/state?scope=mine&prefix=progress")
        self.assertEqual(len(found["items"]), 2)

        _, _, item = self.call("GET", "/api/v1/artifacts/art_trip/state/item?scope=mine&key=todos")
        self.assertEqual(item["item"]["value"][0]["text"], "Book the ferry")
        status, _, _ = self.call("DELETE", "/api/v1/artifacts/art_trip/state/item?scope=mine&key=todos", headers={"If-Match": '"1"'})
        self.assertEqual(status, 409)
        _, _, gone = self.call("DELETE", "/api/v1/artifacts/art_trip/state/item?scope=mine&key=todos", headers={"If-Match": '"7"'})
        self.assertEqual(gone, {"deleted": True})

        _, headers, export = self.call("GET", "/api/v1/artifacts/art_trip/state/export?scope=all")
        self.assertEqual(export["format"], "persona.artifact.state.v1")
        self.assertIn("attachment", headers["Content-Disposition"])
        self.assertNotIn("todos", export["scopes"]["mine"])
        _, _, cleared = self.call("DELETE", "/api/v1/artifacts/art_trip/state?scope=public-read")
        self.assertEqual(cleared, {"deleted": 2})

    def test_read_only_lock_needs_the_current_revision(self):
        status, _, _ = self.call("PATCH", "/api/v1/artifacts/art_trip", {"expected_revision": 1, "owner_state_locked": True})
        self.assertEqual(status, 409)
        _, _, changed = self.call("PATCH", "/api/v1/artifacts/art_trip", {"expected_revision": 4, "owner_state_locked": True})
        self.assertTrue(changed["artifact"]["owner_state_locked"])
        self.assertEqual(changed["artifact"]["revision"], 5)


if __name__ == "__main__":
    unittest.main()
