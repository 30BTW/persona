"""Credential redaction covers Authorization schemes and keeps cookie, URL and long-token masking."""
import unittest

import helpers  # noqa: F401
from traelite_persona import redact


class RedactionSchemesTest(unittest.TestCase):
    def test_authorization_scheme_credentials_are_redacted(self):
        cases = (
            ("Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.sig", "eyJhbGciOiJIUzI1NiJ9"),
            ("Proxy-Authorization: Basic dXNlcjpwYXNz", "dXNlcjpwYXNz"),
            ('{"authorization": "Bearer short-token-123"}', "short-token-123"),
            ("authorization=token abcdef123456", "abcdef123456"),
            ('Authorization: Digest username="u", nonce="NONCESECRET", response="RESPSECRET"',
             "NONCESECRET"),
            ('Proxy-Authorization: Digest realm="r", response="PROXYRESP"', "PROXYRESP"),
        )
        for raw, secret in cases:
            out = redact.text(raw)
            self.assertNotIn(secret, out, raw)
            self.assertIn("<redacted>", out)
        digest_out = redact.text('Authorization: Digest username="u", nonce="NONCESECRET", response="RESPSECRET"')
        self.assertNotIn("RESPSECRET", digest_out)
        self.assertNotIn("NONCESECRET", digest_out)
        json_out = redact.text(
            '{"authorization": "Digest username=\\"u\\", nonce=\\"NONCESECRET\\"", "ok": 1}')
        self.assertNotIn("NONCESECRET", json_out)
        self.assertIn('"ok": 1', json_out)
        self.assertIn("<redacted>", json_out)

    def test_existing_cookie_url_and_long_token_redaction_still_applies(self):
        long_token = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
        out = redact.text("Cookie: sessionid=abc; uid_tt=def https://x.example/a?token=tok " + long_token)
        for secret in ("abc", "def", "tok", long_token):
            self.assertNotIn(secret, out)
        self.assertIn("https://x.example/a", out)


if __name__ == "__main__":
    unittest.main()
