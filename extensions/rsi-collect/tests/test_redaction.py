import json
from pathlib import Path
import sys
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from rsi_collect import redact
from rsi_collect.redact import clean_text, run_canary_self_test, scrub, verify
from rsi_collect.service import stage


class RedactionRulesTest(unittest.TestCase):
    def test_url_credentials_without_username_are_redacted(self):
        clean = scrub("redis://:synthetic-redis-secret@cache.example.com:6379/0")
        self.assertNotIn("synthetic-redis-secret", clean)
        self.assertTrue(verify(clean))
        self.assertIn("cache.example.com", clean)

    def test_unterminated_quoted_assignments_are_redacted(self):
        for text in ('password="synthetic-truncated', "token='synthetic-truncated"):
            clean = scrub(text)
            self.assertNotIn("synthetic-truncated", clean)
            self.assertTrue(verify(clean))

    def test_private_key_blocks_include_pgp_variants(self):
        block = ("-----BEGIN PGP PRIVATE KEY BLOCK-----\n"
                 "synthetic-private-key\n"
                 "-----END PGP PRIVATE KEY BLOCK-----")
        clean = scrub("before " + block + " after")
        self.assertNotIn("synthetic-private-key", clean)
        self.assertTrue(verify(clean))

    def test_secret_key_and_camel_case_names_are_redacted(self):
        values = {
            "secret_key": "synthetic-secret-a",
            "secretKey": "synthetic-secret-b",
            "accessToken": "synthetic-secret-c",
            "clientSecret": "synthetic-secret-d",
            "passphrase": "synthetic-secret-e",
            "x-authorization": "synthetic-secret-f",
            "x-cookie": "synthetic-secret-g",
            "encryptedContent": "synthetic-secret-h",
            "encrypted_content": "synthetic-secret-i",
        }
        self.assertEqual(scrub(values), {})
        embedded = scrub('payload {"encrypted_content":"synthetic-secret-j","ok":true} tail')
        self.assertNotIn("synthetic-secret-j", embedded)
        self.assertIn('"encrypted_content":"[REDACTED]"', embedded)
        self.assertTrue(verify(embedded))
        for text in ("secret_key = synthetic-secret-f", "secretKey: synthetic-secret-g",
                     "accessToken: synthetic-secret-h", "clientSecret: synthetic-secret-i",
                     "passphrase: synthetic-secret-j", "API key: synthetic-secret-k",
                     "secret key: synthetic-secret-l"):
            cleaned = scrub(text)
            self.assertNotIn("synthetic-secret", cleaned)
            self.assertTrue(verify(cleaned))

    def test_common_token_prefixes_are_redacted(self):
        tokens = ("xapp-1-A1234567890", "sk_test_1234567890", "rk_live_1234567890",
                  "AIzaSy1234567890", "npm_1234567890abcdefgh", "hf_1234567890abcdefgh",
                  "pypi-1234567890abcdefgh", "AGE-SECRET-KEY-1ABCDEFGH")
        for token in tokens:
            clean = scrub("value " + token + " end")
            self.assertNotIn(token, clean)
            self.assertTrue(verify(clean))

    def test_url_userinfo_with_slashes_or_at_signs_is_redacted(self):
        clean = scrub("postgres://user:pa/ss@db.example.com/db")
        self.assertNotIn("user", clean)
        self.assertNotIn("pa/ss", clean)
        self.assertTrue(verify(clean))
        clean = scrub("https://user:p@ss@example.com/x")
        self.assertNotIn("user", clean)
        self.assertNotIn("p@ss", clean)
        self.assertTrue(verify(clean))
        for keep in ("https://example.com:443/path@x",
                     "https://example.com/path?email=a@b.com",
                     "https://user@example.com/path"):
            self.assertEqual(scrub(keep), keep)

    def test_multiline_and_spaced_assignment_values_are_redacted(self):
        for text in ("password:\n  synthetic-secret",
                     "password:\r\n  synthetic-secret",
                     'log: {"password":\n  "synthetic-secret"}',
                     "password: my synthetic-secret phrase",
                     "Authorization: \n  Bearer synthetic-secret"):
            clean = scrub(text)
            self.assertNotIn("synthetic-secret", clean)
            self.assertTrue(verify(clean), text)

    def test_extra_credential_forms_are_redacted(self):
        for text in ("Bearer: synthetic-secret",
                     "credentials: synthetic-secret",
                     "signature: synthetic-secret",
                     "X-Amz-Signature=deadbeef1234",
                     "user:synthetic-secret@host.example.com"):
            clean = scrub(text)
            self.assertNotIn("synthetic-secret", clean)
            self.assertNotIn("deadbeef1234", clean)
            self.assertTrue(verify(clean), text)
        self.assertEqual(scrub({"credentials": "user:pass"}), {})
        self.assertEqual(scrub('{"credentials": "user:pass"}'), "{}")

    def test_host_home_paths_are_redacted_without_matching_urls_or_relative_paths(self):
        for path, secret in (
            ("/Users/synthetic-user/project/app.py", "synthetic-user"),
            ("/home/synthetic-user/project/app.py", "synthetic-user"),
            ("/root/.ssh/id_rsa", "root"),
            ("file:///Users/synthetic-user/app.log", "synthetic-user"),
            ("file:/home/synthetic-user/app.log", "synthetic-user"),
            ("host:/home/synthetic-user/app.py", "synthetic-user"),
            ("ssh user@host:/Users/synthetic-user/project", "synthetic-user"),
            ("/mnt/c/Users/synthetic-user/AppData/app.log", "synthetic-user"),
            ("/private/Users/synthetic-user/app.log", "synthetic-user"),
            ("/System/Volumes/Data/Users/synthetic-user/app.log", "synthetic-user"),
            ("C:\\Users\\synthetic-user\\AppData\\Local\\app.log", "synthetic-user"),
            ("C:/Users/synthetic-user/AppData/app.log", "synthetic-user"),
        ):
            clean = scrub("open " + path + " failed")
            self.assertNotIn(secret, clean)
            self.assertNotIn("/Users/", clean)
            self.assertNotIn("/home/", clean)
            self.assertTrue(verify(clean), path)
        for keep in ("https://example.com/home/alice/docs",
                     "https://example.com/Users/alice/docs",
                     "src/home/alice/app.py", "./home/alice/app.py", "../home/alice/app.py",
                     "/usr/bin/python3 /opt/app/main.py", "/rootfs/data"):
            self.assertEqual(scrub(keep), keep)

    def test_dict_keys_that_look_like_json_verify_clean(self):
        clean = scrub({'{"token":"x"}': 1})
        self.assertTrue(verify(clean))
        clean = scrub('{"{\\"token\\":\\"x\\"}": 1}')
        self.assertTrue(verify(clean))
        self.assertNotIn("x", json.dumps(clean).replace("[REDACTED]", ""))

    def test_invisible_control_characters_are_removed(self):
        clean = scrub("a\u061cb\u2028c\u2029d\U000e0041e")
        self.assertEqual(clean, "abcde")
        self.assertTrue(verify(clean))

    def test_assignment_redaction_preserves_quoted_json_shape(self):
        text = 'payload {"password":"synthetic-secret","ok":true} tail'
        clean = scrub(text)
        self.assertNotIn("synthetic-secret", clean)
        self.assertIn('"password":"[REDACTED]"', clean)
        self.assertTrue(verify(clean))
        payload = clean[len("payload "):-len(" tail")]
        self.assertEqual(json.loads(payload), {"password": "[REDACTED]", "ok": True})

    def test_json_string_messages_keep_utf8_text_and_clean_values(self):
        clean = scrub('{"text":"中文日志保持","note":"ok"}')
        self.assertIsInstance(clean, str)
        self.assertIn("中文日志保持", clean)
        self.assertEqual(json.loads(clean), {"text": "中文日志保持", "note": "ok"})
        self.assertTrue(verify(clean))

    def test_control_wrapped_json_strings_are_scrubbed_structurally(self):
        cases = (
            '\u200b{"token":"synthetic-secret"}',
            '\ufeff{"token":"synthetic-secret"}',
            '{"token":"synthetic-secret"}\ufeff',
            '{"ok":1,"password":"synthetic-secret"}\u200b',
            '{"token":"synthetic\x00-secret"}',
            '["x",{"api_key":"synthetic-secret"}]\u200b',
        )
        expected = ({}, {}, {}, {"ok": 1}, {}, ["x", {}])
        for raw, parsed in zip(cases, expected):
            clean = scrub(raw)
            self.assertIsInstance(clean, str)
            self.assertEqual(json.loads(clean), parsed, raw)
            self.assertNotIn("synthetic", clean)
            self.assertNotIn("token", clean)
            self.assertNotIn("password", clean)
            self.assertNotIn("api_key", clean)
            self.assertTrue(verify(clean), raw)
            self.assertEqual(scrub(clean), clean)
        raw = {"source": "drops", "chat_id": "chat_demo_1", "event_id": "event_1",
               "messages": [{"text": case} for case in cases], "actions": []}
        key, files = stage(raw, "default")
        self.assertRegex(key, r"^[0-9a-f]{64}$")
        lines = files["messages.jsonl"].splitlines()
        self.assertEqual(len(lines), len(cases))
        for line in lines:
            self.assertNotIn("synthetic", line)
            json.loads(line)
        for name in ("token", "password", "api_key"):
            self.assertNotIn(name, files["messages.jsonl"])

    def test_json_string_messages_ending_in_secret_labels_pass_verification(self):
        for raw in ('{"a":"token=","b":"x"}', '{"a":"password:","b":"x"}', '{"a":"secret=","b":"@x"}'):
            clean = scrub(raw)
            self.assertTrue(verify(clean), raw)
            self.assertEqual(json.loads(clean), json.loads(raw))

    def test_redaction_reaches_a_fixed_point_that_passes_verification(self):
        samples = (
            "://token://'@",
            '://secret://"@',
            "password=://token://'@",
            "token=password=x",
            'prefix {"password":"synthetic-secret","ok":true}',
            "redis://:synthetic-secret@example.com",
        )
        for sample in samples:
            clean = clean_text(sample)
            self.assertEqual(clean_text(clean), clean)
            self.assertTrue(verify(clean), sample)

    def test_non_finite_numbers_and_deep_json_strings_do_not_abort_redaction(self):
        self.assertEqual(scrub({"score": float("nan"), "limit": float("inf")}),
                         {"score": "nan", "limit": "inf"})
        self.assertTrue(verify(scrub({"score": float("nan")})))
        self.assertEqual(scrub('{"score": NaN}'), '{"score": "nan"}')
        deep = "[" * 600 + "]" * 600
        self.assertTrue(verify(scrub(deep)))
        deeper = "[" * 1600 + "]" * 1600
        self.assertEqual(scrub(deeper), deeper)
        nested = json.loads("[" * 600 + "]" * 600)
        self.assertEqual(scrub(nested), nested)
        self.assertTrue(verify(nested))
        secret_nested = json.loads('{"a":' * 300 + '"x"' + "}" * 300)
        secret_nested["password"] = "synthetic-secret"
        cleaned = scrub(secret_nested)
        self.assertNotIn("synthetic-secret", json.dumps(cleaned))
        self.assertTrue(verify(cleaned))

    def test_benign_configuration_keys_and_utf8_content_are_preserved(self):
        value = {
            "max_tokens": 4096,
            "token_count": 12,
            "password_policy": "strict",
            "secret_name": "demo",
            "keyboard": "us",
            "text": "中文日志保持",
            "nested": [{"note": "keep-me"}, None, True, 7, 1.5],
        }
        self.assertEqual(scrub(value), value)
        self.assertTrue(verify(value))
        mixed = {1: "keep", None: "value", "flag": False, "count": 0}
        self.assertEqual(scrub(mixed), mixed)
        self.assertTrue(verify(mixed))
        for keep in ("tiktoken: loaded encoding cl100k_base",
                     "maxToken = 5",
                     "reauthorization: granted",
                     "npm_install finished",
                     "hf_revision downloaded",
                     "pypi-simple served",
                     "signature_policy: strict",
                     "credentials_count: 3",
                     "tokenizer: bpe",
                     "tokens: 5"):
            self.assertEqual(scrub(keep), keep)

    def test_canary_self_test_covers_extended_patterns(self):
        self.assertTrue(run_canary_self_test())
        original = redact.scrub
        for needle in ("redis://:", "PGP PRIVATE KEY", 'password="', "secretKey", "/Users/"):
            def broken(value, needle=needle):
                if isinstance(value, str) and needle in value:
                    return value
                return original(value)
            with mock.patch.object(redact, "scrub", side_effect=broken):
                self.assertFalse(redact.run_canary_self_test(), needle)


if __name__ == "__main__":
    unittest.main()
