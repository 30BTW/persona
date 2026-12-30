import hashlib
import io
import json
import os
from pathlib import Path
import plistlib
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
import zipfile

import yaml

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
SCRIPT = HERE / "asc_cli.py"
sys.path.insert(0, str(HERE))
import asc_cli  # noqa: E402
import ios_upload_evidence  # noqa: E402
sys.path.insert(0, str(HERE.parent))
import host_bash  # noqa: E402
sys.path.insert(0, str(HERE.parent / "test"))
import fake_exe  # noqa: E402

# Prints what asc would have received, so no test runs the real CLI or reaches App Store Connect.
FAKE_ASC = """#!/usr/bin/env python3
import json, os, sys
with open(os.environ["FAKE_ASC_OUT"], "w") as f:
    json.dump({"args": sys.argv[1:], "env": {k: v for k, v in os.environ.items() if k.startswith(("ASC_", "DO_NOT"))}}, f)
"""


class AscCliTests(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory(prefix="asc cli ")
        self.addCleanup(holder.cleanup)
        self.tmp = Path(holder.name)
        self.key = self.tmp / "AuthKey_TEST.p8"
        self.key.write_text("placeholder, not a key\n")
        self.key.chmod(0o600)
        self.config = self.tmp / "config.json"
        self.fake = fake_exe.write(self.tmp / "asc", FAKE_ASC)
        self.out = self.tmp / "out.json"

    def env(self, **extra):
        base = {"PATH": os.environ["PATH"], "HOME": str(self.tmp), "XDG_CACHE_HOME": str(self.tmp / "cache"),
                "PERSONA_CONFIG": str(self.config), "FAKE_ASC_OUT": str(self.out)}
        base.update(extra)
        return base

    def write_config(self, **store):
        self.config.write_text(json.dumps({"app_store": store}))

    def run_cli(self, *args, **env):
        return subprocess.run([sys.executable, "-B", str(SCRIPT), *args], env=self.env(**env),
                              capture_output=True, text=True, timeout=30)

    def received(self):
        return json.loads(self.out.read_text())

    def test_without_a_key_it_says_what_to_set_and_runs_nothing(self):
        result = self.run_cli("builds", "list", ASC_BIN=str(self.fake))
        self.assertEqual(result.returncode, 1)
        for name in ("ASC_KEY_ID", "ASC_ISSUER_ID", "ASC_PRIVATE_KEY_PATH", "app_store.key_path", "docs/operations/release.md"):
            self.assertIn(name, result.stderr)
        self.assertFalse(self.out.exists())

    def test_a_missing_key_file_is_named(self):
        self.write_config(key_id="KEY1234", issuer_id="issuer-secret", key_path=str(self.tmp / "gone.p8"))
        result = self.run_cli("check")
        self.assertEqual(result.returncode, 1)
        self.assertIn("gone.p8 does not exist", result.stderr)

    def test_check_reads_the_config_offline_and_prints_no_secret(self):
        self.write_config(key_id="KEY1234", issuer_id="issuer-secret", key_path=str(self.key), app_id="123456")
        result = self.run_cli("check")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(result.stdout.strip().splitlines()[-1].startswith("ok:"))
        self.assertIn("…1234", result.stdout)
        self.assertIn("123456", result.stdout)
        self.assertIn("not installed yet", result.stdout)
        self.assertNotIn("KEY1234", result.stdout)
        self.assertNotIn("issuer-secret", result.stdout)
        self.assertNotIn("placeholder", result.stdout)
        self.assertFalse((self.tmp / "cache").exists(), "check must not download anything")

    def test_check_flags_a_key_file_others_can_read(self):
        self.write_config(key_id="KEY1234", issuer_id="i", key_path=str(self.key))
        self.key.chmod(0o644)
        self.assertIn("chmod 600", self.run_cli("check").stdout)

    def test_check_rejects_directory_as_asc_bin(self):
        self.write_config(key_id="KEY1234", issuer_id="i", key_path=str(self.key))
        result = self.run_cli("check", ASC_BIN=str(self.tmp))
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("not an executable file", result.stderr)

    def test_runs_asc_with_the_config_key_and_telemetry_off(self):
        self.write_config(key_id="KEY1234", issuer_id="issuer", key_path=str(self.key), app_id="123456")
        result = self.run_cli("builds", "list", "--output", "table", ASC_BIN=str(self.fake),
                              ASC_PROFILE="other", ASC_PRIVATE_KEY_B64="inline", ASC_CONFIG_PATH="/elsewhere")
        self.assertEqual(result.returncode, 0, result.stderr)
        got = self.received()
        self.assertEqual(got["args"], ["builds", "list", "--output", "table"])
        self.assertEqual(got["env"]["ASC_KEY_ID"], "KEY1234")
        self.assertEqual(got["env"]["ASC_ISSUER_ID"], "issuer")
        self.assertEqual(got["env"]["ASC_PRIVATE_KEY_PATH"], str(self.key))
        self.assertEqual(got["env"]["ASC_APP_ID"], "123456")
        self.assertEqual(got["env"]["ASC_TELEMETRY_DISABLED"], "1")
        self.assertEqual(got["env"]["DO_NOT_TRACK"], "1")
        for name in asc_cli.FOREIGN:
            self.assertNotIn(name, got["env"])

    def test_the_environment_wins_over_the_config(self):
        self.write_config(key_id="CONFIG1", issuer_id="config", key_path=str(self.tmp / "gone.p8"))
        result = self.run_cli("apps", "list", ASC_BIN=str(self.fake),
                              ASC_KEY_ID="ENV1", ASC_ISSUER_ID="env", ASC_KEY_PATH=str(self.key))
        self.assertEqual(result.returncode, 0, result.stderr)
        env = self.received()["env"]
        self.assertEqual((env["ASC_KEY_ID"], env["ASC_ISSUER_ID"], env["ASC_PRIVATE_KEY_PATH"]),
                         ("ENV1", "env", str(self.key)))
        self.assertNotIn("ASC_APP_ID", env)

    def test_help_and_version_need_no_key(self):
        for args in (["--help"], ["builds", "upload", "--help"], ["version"]):
            with self.subTest(args=args):
                result = self.run_cli(*args, ASC_BIN=str(self.fake))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.received()["args"], args)


class InstallTests(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory(prefix="asc cache ")
        self.addCleanup(holder.cleanup)
        self.cache = holder.name
        patcher = mock.patch.dict(os.environ, {"XDG_CACHE_HOME": self.cache})
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_a_download_with_another_checksum_is_not_installed(self):
        with mock.patch.object(asc_cli, "fetch", return_value=b"tampered"), \
                mock.patch.object(asc_cli, "target", return_value="macOS_arm64"):
            with self.assertRaises(SystemExit) as raised:
                asc_cli.install()
        self.assertIn("not installed", str(raised.exception))
        self.assertFalse(os.path.exists(asc_cli.cached()))

    def test_the_pinned_checksum_installs_an_executable_once(self):
        data = b"asc build"
        pins = {"macOS_arm64": hashlib.sha256(data).hexdigest()}
        with mock.patch.object(asc_cli, "fetch", return_value=data) as fetch, \
                mock.patch.object(asc_cli, "target", return_value="macOS_arm64"), \
                mock.patch.object(asc_cli, "SHA256", pins):
            path = asc_cli.install()
            self.assertEqual(asc_cli.install(), path)
        self.assertEqual(fetch.call_count, 1)
        self.assertEqual(fetch.call_args[0][0],
                         f"{asc_cli.RELEASES}/{asc_cli.VERSION}/asc_{asc_cli.VERSION}_macOS_arm64")
        self.assertTrue(os.access(path, os.X_OK))
        self.assertIn(os.path.join("persona", "asc", asc_cli.VERSION), path)

    def test_failed_install_cleans_up_temp_file(self):
        data = b"asc build"
        pins = {"macOS_arm64": hashlib.sha256(data).hexdigest()}
        with mock.patch.object(asc_cli, "fetch", return_value=data), \
                mock.patch.object(asc_cli, "target", return_value="macOS_arm64"), \
                mock.patch.object(asc_cli, "SHA256", pins), \
                mock.patch.object(asc_cli.os, "replace", side_effect=OSError("disk full")):
            with self.assertRaises(OSError):
                asc_cli.install()
        target_dir = os.path.dirname(asc_cli.cached())
        self.assertEqual(os.listdir(target_dir), [])


# Fake asc that reads a scripted per-attempt behavior list from FAKE_ASC_PLAN (JSON list of {code, stdout, stderr})
# and appends each invocation's args + ASC_TIMEOUT to FAKE_ASC_CALLS.
SCRIPTED_ASC = """#!/usr/bin/env python3
import json, os, sys
from pathlib import Path

calls_path = Path(os.environ["FAKE_ASC_CALLS"])
calls = json.loads(calls_path.read_text()) if calls_path.exists() else []
index = len(calls)
calls.append({
    "args": sys.argv[1:],
    "ASC_TIMEOUT": os.environ.get("ASC_TIMEOUT"),
    "ASC_KEY_ID": os.environ.get("ASC_KEY_ID"),
})
calls_path.write_text(json.dumps(calls))
plan = json.loads(Path(os.environ["FAKE_ASC_PLAN"]).read_text())
step = plan[min(index, len(plan) - 1)]
if step.get("stdout"):
    sys.stdout.write(step["stdout"])
    sys.stdout.flush()
if step.get("stderr"):
    sys.stderr.write(step["stderr"])
    sys.stderr.flush()
sys.exit(step.get("code", 0))
"""

RESERVATION_TIMEOUT_ERR = (
    'Error: builds upload: failed to create file reservation:\n'
    'Post "https://api.appstoreconnect.apple.com/v1/buildUploadFiles":\n'
    'context deadline exceeded\n'
)

UPLOAD_ID = "bd64389a-351a-4b2d-a51b-5d38fafa916d"
FILE_ID = "05f97d38-5786-4eb5-a770-189c8114e62f"
SUCCESS_TABLE_OUT = (
    "Uploading Persona.ipa (221651789 bytes) to App Store Connect...\n"
    "Upload committed in App Store Connect.\n"
    f"│ {UPLOAD_ID} │ {FILE_ID} │ Persona.ipa │ 221651789 │ true │\n"
)


def make_test_ipa(
    path: Path,
    *,
    build: str = "202612042241",
    marketing: str = "0.21.0",
    bundle_id: str = "com.example.persona",
    include_binary: bool = True,
    include_watch: bool = False,
) -> Path:
    plist = {
        "CFBundleVersion": build,
        "CFBundleShortVersionString": marketing,
        "CFBundleIdentifier": bundle_id,
    }
    with zipfile.ZipFile(path, "w") as zf:
        zf.writestr("Payload/Persona.app/Info.plist", plistlib.dumps(plist, fmt=plistlib.FMT_BINARY))
        if include_binary:
            info = zipfile.ZipInfo("Payload/Persona.app/Persona")
            info.external_attr = 0o100755 << 16
            zf.writestr(info, b"macho-fixture")
        if include_watch:
            watch_plist = {
                "CFBundleVersion": build,
                "CFBundleShortVersionString": marketing,
                "CFBundleIdentifier": f"{bundle_id}.watchkitapp",
            }
            zf.writestr(
                "Payload/Persona.app/Watch/Persona.app/Info.plist",
                plistlib.dumps(watch_plist, fmt=plistlib.FMT_BINARY),
            )
    return path


class UploadTimeoutAndRetryTests(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory(prefix="asc upload ")
        self.addCleanup(holder.cleanup)
        self.tmp = Path(holder.name)
        self.key = self.tmp / "AuthKey_TEST.p8"
        self.key.write_text("placeholder\n")
        self.key.chmod(0o600)
        self.config = self.tmp / "config.json"
        self.config.write_text(json.dumps({
            "app": {"bundle_id": "com.example.persona", "team_id": "TEAM123456"},
            "app_store": {"key_id": "KEY1234", "issuer_id": "issuer", "key_path": str(self.key), "app_id": "123456"},
        }))
        self.fake = fake_exe.write(self.tmp / "asc", SCRIPTED_ASC)
        self.plan = self.tmp / "plan.json"
        self.calls = self.tmp / "calls.json"

    def _base_env(self, **extra):
        env = {
            "PATH": os.environ["PATH"],
            "HOME": str(self.tmp),
            "XDG_CACHE_HOME": str(self.tmp / "cache"),
            "PERSONA_CONFIG": str(self.config),
            "ASC_BIN": str(self.fake),
            "FAKE_ASC_PLAN": str(self.plan),
            "FAKE_ASC_CALLS": str(self.calls),
        }
        env.update(extra)
        return env

    def _run_cli(self, *args, **env):
        return subprocess.run(
            [sys.executable, "-B", str(SCRIPT), *args],
            env=self._base_env(**env),
            capture_output=True,
            text=True,
            timeout=30,
        )

    def test_transient_error_classification(self):
        transient_cases = (
            RESERVATION_TIMEOUT_ERR,
            'Post "https://api.appstoreconnect.apple.com/v1/buildUploadFiles": i/o timeout',
            "Error: builds upload: failed to create file reservation: temporary timeout",
            "Error: builds upload: read tcp: connection reset by peer",
            "Error: builds upload: HTTP 503 Service Unavailable",
            "Error: builds upload: status 429 Too Many Requests",
            "Error: builds upload: TLS handshake timeout",
        )
        for sample in transient_cases:
            with self.subTest(transient=sample):
                self.assertTrue(asc_cli.is_transient_upload_error(sample))

        non_transient_cases = (
            "Error: builds upload: HTTP 401 Unauthorized",
            "Error: builds upload: status 403 Forbidden: invalid API key",
            "Error: builds upload: API error (403): permission denied",
            "Error: builds upload: failed to create file reservation: HTTP 403 Forbidden",
            "Error: builds upload: status 409 Conflict: redundant binary upload (duplicate build)",
            "Error: builds upload: HTTP 422 ENTITY_ERROR: bundle version 202612042241 already exists",
            "Error: builds upload: invalid IPA: missing Payload directory",
            "Error: builds upload: bundle identifier com.wrong.app does not match app",
            "Error: builds upload: code signature verification failed",
            "Error: builds upload: missing entitlements in Persona.app",
            "Error: builds upload: unexpected local argument error",
            "",
        )
        for sample in non_transient_cases:
            with self.subTest(non_transient=sample):
                self.assertFalse(asc_cli.is_transient_upload_error(sample))

    def test_builds_upload_sets_default_timeout_and_allows_env_override(self):
        self.plan.write_text(json.dumps([{"code": 0, "stdout": SUCCESS_TABLE_OUT}]))
        res = self._run_cli("builds", "upload", "--ipa", "Persona.ipa", "--build-number", "42", "--output", "table")
        self.assertEqual(res.returncode, 0, res.stderr)
        calls = json.loads(self.calls.read_text())
        self.assertEqual(len(calls), 1)
        self.assertEqual(calls[0]["ASC_TIMEOUT"], asc_cli.DEFAULT_UPLOAD_TIMEOUT)
        self.assertEqual(calls[0]["ASC_TIMEOUT"], "180s")

        self.calls.unlink()
        res2 = self._run_cli(
            "builds", "upload", "--ipa", "Persona.ipa", "--build-number", "42",
            ASC_TIMEOUT="300s",
        )
        self.assertEqual(res2.returncode, 0, res2.stderr)
        calls2 = json.loads(self.calls.read_text())
        self.assertEqual(calls2[0]["ASC_TIMEOUT"], "300s")

    def test_transient_reservation_timeout_retries_with_injected_sleep_and_preserves_evidence_table(self):
        self.plan.write_text(json.dumps([
            {"code": 1, "stderr": RESERVATION_TIMEOUT_ERR},
            {"code": 1, "stderr": RESERVATION_TIMEOUT_ERR},
            {"code": 0, "stdout": SUCCESS_TABLE_OUT},
        ]))
        sleeps = []
        stdout = io.StringIO()
        stderr = io.StringIO()
        env = self._base_env(ASC_KEY_ID="KEY1234", ASC_TIMEOUT="180s")
        code = asc_cli.run_upload_with_retry(
            str(self.fake),
            ["builds", "upload", "--ipa", "Persona.ipa", "--build-number", "42", "--output", "table"],
            env,
            max_attempts=3,
            backoff_seconds=15.0,
            sleep_fn=sleeps.append,
            stdout=stdout,
            stderr=stderr,
        )
        self.assertEqual(code, 0, stderr.getvalue())
        self.assertEqual(sleeps, [15.0, 30.0])
        self.assertEqual(len(json.loads(self.calls.read_text())), 3)
        self.assertIn("retrying in 15s", stderr.getvalue())
        self.assertIn("retrying in 30s", stderr.getvalue())
        parsed = ios_upload_evidence.extract_evidence(stdout.getvalue() + "\n" + stderr.getvalue())
        self.assertEqual(parsed["asc_upload_id"], UPLOAD_ID)
        self.assertEqual(parsed["asc_file_id"], FILE_ID)
        self.assertEqual(parsed["ipa_bytes"], 221651789)

    def test_transient_errors_stop_after_max_attempts(self):
        self.plan.write_text(json.dumps([{"code": 1, "stderr": RESERVATION_TIMEOUT_ERR}]))
        sleeps = []
        stderr = io.StringIO()
        code = asc_cli.run_upload_with_retry(
            str(self.fake),
            ["builds", "upload", "--ipa", "Persona.ipa"],
            self._base_env(ASC_TIMEOUT="180s"),
            max_attempts=3,
            backoff_seconds=10.0,
            sleep_fn=sleeps.append,
            stdout=io.StringIO(),
            stderr=stderr,
        )
        self.assertEqual(code, 1)
        self.assertEqual(len(json.loads(self.calls.read_text())), 3)
        self.assertEqual(sleeps, [10.0, 20.0])
        self.assertIn("failed after 3 attempts", stderr.getvalue())

    def test_non_transient_errors_fail_immediately_without_retry(self):
        for label, err_text in (
            ("auth-401", "Error: builds upload: HTTP 401 Unauthorized\n"),
            ("auth-403", "Error: builds upload: HTTP 403 Forbidden\n"),
            ("duplicate-build", "Error: builds upload: status 409 Conflict: redundant binary upload\n"),
            ("invalid-ipa", "Error: builds upload: invalid IPA: malformed archive\n"),
            ("bundle-signing", "Error: builds upload: bundle identifier mismatch in code signature\n"),
        ):
            with self.subTest(case=label):
                if self.calls.exists():
                    self.calls.unlink()
                self.plan.write_text(json.dumps([{"code": 1, "stderr": err_text}]))
                sleeps = []
                stderr = io.StringIO()
                code = asc_cli.run_upload_with_retry(
                    str(self.fake),
                    ["builds", "upload", "--ipa", "Persona.ipa"],
                    self._base_env(ASC_TIMEOUT="180s"),
                    max_attempts=3,
                    backoff_seconds=15.0,
                    sleep_fn=sleeps.append,
                    stdout=io.StringIO(),
                    stderr=stderr,
                )
                self.assertEqual(code, 1)
                self.assertEqual(len(json.loads(self.calls.read_text())), 1)
                self.assertEqual(sleeps, [])
                self.assertNotIn("retrying", stderr.getvalue())

    def test_cli_builds_upload_honors_zero_backoff_and_max_attempts_env(self):
        self.plan.write_text(json.dumps([
            {"code": 1, "stderr": RESERVATION_TIMEOUT_ERR},
            {"code": 0, "stdout": SUCCESS_TABLE_OUT},
        ]))
        res = self._run_cli(
            "builds", "upload", "--ipa", "Persona.ipa", "--build-number", "42",
            ASC_UPLOAD_MAX_ATTEMPTS="2",
            ASC_UPLOAD_BACKOFF_SECONDS="0",
        )
        self.assertEqual(res.returncode, 0, res.stderr)
        self.assertEqual(len(json.loads(self.calls.read_text())), 2)
        self.assertIn(UPLOAD_ID, res.stdout)


class IpaMetadataAndRecoveryTests(unittest.TestCase):
    def setUp(self):
        holder = tempfile.TemporaryDirectory(prefix="asc ipa ")
        self.addCleanup(holder.cleanup)
        self.tmp = Path(holder.name)
        self.ipa = make_test_ipa(self.tmp / "Persona.ipa", include_watch=True)
        self.meta = self.tmp / "ipa-export.json"
        self.key = self.tmp / "AuthKey_TEST.p8"
        self.key.write_text("placeholder\n")
        self.key.chmod(0o600)
        self.config = self.tmp / "config.json"
        self.config.write_text(json.dumps({
            "app": {"bundle_id": "com.example.persona", "team_id": "TEAM123456"},
            "app_store": {"key_id": "KEY1234", "issuer_id": "issuer", "key_path": str(self.key), "app_id": "123456"},
        }))

    def test_export_and_verify_metadata_round_trip_and_tamper_detection(self):
        sha = "a" * 40
        written = asc_cli.write_ipa_metadata(
            self.ipa,
            self.meta,
            build="202612042241",
            source_ref="main",
            checkout_sha=sha,
            source_sha=sha,
            run_id="49597554328",
            run_attempt="4",
        )
        self.assertEqual(written["build"], "202612042241")
        self.assertEqual(written["bundle_id"], "com.example.persona")
        self.assertEqual(written["ipa_bytes"], self.ipa.stat().st_size)

        verified = asc_cli.verify_ipa_metadata(
            self.ipa,
            self.meta,
            expected_build="202612042241",
            expected_marketing_version="0.21.0",
        )
        self.assertEqual(verified["info"]["sha256"], written["sha256"])

        with self.assertRaisesRegex(ValueError, "requested build number"):
            asc_cli.verify_ipa_metadata(self.ipa, self.meta, expected_build="202612042299")

        # Tampering the IPA bytes must be caught by sha256/byte-size verification.
        tampered = self.tmp / "Tampered.ipa"
        make_test_ipa(tampered, build="202612042241", marketing="0.21.1")
        with self.assertRaisesRegex(ValueError, "sha256 mismatch"):
            asc_cli.verify_ipa_metadata(tampered, self.meta)

    def test_inspect_ipa_rejects_unsafe_zip_paths_and_symlinks(self):
        traversal = self.tmp / "traversal.ipa"
        with zipfile.ZipFile(traversal, "w") as zf:
            zf.writestr("../escape.txt", "boom")
        with self.assertRaisesRegex(ValueError, "unsafe archive path"):
            asc_cli.inspect_ipa(traversal)

        symlink_ipa = self.tmp / "symlink.ipa"
        with zipfile.ZipFile(symlink_ipa, "w") as zf:
            info = zipfile.ZipInfo("Payload/Persona.app/link")
            info.external_attr = (0o120777 << 16)
            zf.writestr(info, "/etc/passwd")
        with self.assertRaisesRegex(ValueError, "unsafe symlink"):
            asc_cli.inspect_ipa(symlink_ipa)

    def test_verify_ipa_gates_runs_all_signing_privacy_and_entitlement_checks(self):
        asc_cli.write_ipa_metadata(self.ipa, self.meta, build="202612042241", checkout_sha="b" * 40)
        repo = self.tmp / "repo"
        (repo / "apple").mkdir(parents=True)
        (repo / "scripts/release").mkdir(parents=True)
        recorded = []
        prod_plist = plistlib.dumps({"aps-environment": "production"}, fmt=plistlib.FMT_XML)

        def fake_runner(cmd, **kwargs):
            recorded.append((cmd, kwargs.get("cwd")))
            if cmd[0] == "codesign":
                return subprocess.CompletedProcess(cmd, 0, prod_plist, b"")
            return subprocess.CompletedProcess(cmd, 0, b"", b"")

        with mock.patch.dict(os.environ, {"PERSONA_CONFIG": str(self.config)}):
            info = asc_cli.verify_ipa_gates(
                self.ipa,
                build_number="202612042241",
                metadata_path=self.meta,
                repo_root=repo,
                ensure_xcodeproj=True,
                runner=fake_runner,
            )
        self.assertEqual(info["build"], "202612042241")
        joined = [" ".join(cmd) for cmd, _ in recorded]
        for expected in (
            "check_push_relay.py config",
            "persona_config.py xcconfig",
            " ".join(["xcodegen", "generate", "-q"]),
            "codesign -d --entitlements - --xml",
            "check_bundle_strings.py",
            "Watch/Persona.app",
            "check_bundle_privacy.py",
            "check_push_relay.py bundle",
            "debug_switches.py check",
            "entitlements.py check",
        ):
            self.assertTrue(any(expected in line for line in joined), f"missing gate {expected!r} in {joined}")

    def test_verify_ipa_gates_propagates_all_config_feature_flags_to_xcodegen(self):
        cfg_path = self.tmp / "feature-config.json"
        cfg_path.write_text(
            json.dumps({
                "app": {
                    "bundle_id": "com.example.persona",
                    "team_id": "TEAM123456",
                    "push_relay": "https://relay.example.invalid",
                    "carplay_voice": True,
                    "health_background_delivery": True,
                    "homekit": True,
                    "siri_calls": True,
                    "meta_wearables": {"enabled": True, "callback_url": "https://meta.example.invalid/callback"},
                },
                "app_store": {"key_id": "KEYID", "issuer_id": "ISSUERID", "key_path": ""},
            }),
            encoding="utf-8",
        )
        repo = self.tmp / "repo-features"
        (repo / "apple").mkdir(parents=True)
        (repo / "scripts/release").mkdir(parents=True)
        prod_plist = plistlib.dumps({"aps-environment": "production"}, fmt=plistlib.FMT_XML)
        xcodegen_envs = []

        def fake_runner(cmd, **kwargs):
            if cmd[0] == "xcodegen":
                xcodegen_envs.append(kwargs.get("env") or {})
            if cmd[0] == "codesign":
                return subprocess.CompletedProcess(cmd, 0, prod_plist, b"")
            return subprocess.CompletedProcess(cmd, 0, b"", b"")

        clean_env = {k: v for k, v in os.environ.items() if not k.startswith("PERSONA_")}
        clean_env["PERSONA_CONFIG"] = str(cfg_path)
        with mock.patch.dict(os.environ, clean_env, clear=True):
            asc_cli.verify_ipa_gates(
                self.ipa,
                repo_root=repo,
                ensure_xcodeproj=True,
                runner=fake_runner,
            )
        self.assertEqual(len(xcodegen_envs), 1)
        got = xcodegen_envs[0]
        for flag in (
            "PERSONA_CARPLAY_VOICE",
            "PERSONA_HEALTH_BACKGROUND_DELIVERY",
            "PERSONA_HOMEKIT",
            "PERSONA_META_WEARABLES",
            "PERSONA_META_UNIVERSAL_LINK",
            "PERSONA_SIRI_CALLS",
        ):
            self.assertEqual(got.get(flag), "YES", f"expected {flag}=YES in xcodegen env")

    def test_verify_ipa_gates_regenerates_existing_xcodeproj_and_enforces_checkout_sha(self):
        asc_cli.write_ipa_metadata(self.ipa, self.meta, build="202612042241", checkout_sha="c" * 40)
        repo = self.tmp / "repo-sha"
        (repo / "apple/Persona.xcodeproj").mkdir(parents=True)
        (repo / "scripts/release").mkdir(parents=True)
        (repo / ".git").mkdir()
        prod_plist = plistlib.dumps({"aps-environment": "production"}, fmt=plistlib.FMT_XML)

        def mismatch_runner(cmd, **kwargs):
            if cmd[:3] == ["git", "rev-parse", "HEAD"]:
                return subprocess.CompletedProcess(cmd, 0, ("d" * 40 + "\n").encode(), b"")
            return subprocess.CompletedProcess(cmd, 0, prod_plist, b"")

        with mock.patch.dict(os.environ, {"PERSONA_CONFIG": str(self.config)}):
            with self.assertRaisesRegex(ValueError, "does not match IPA metadata checkout_sha"):
                asc_cli.verify_ipa_gates(
                    self.ipa,
                    metadata_path=self.meta,
                    repo_root=repo,
                    ensure_xcodeproj=True,
                    runner=mismatch_runner,
                )

        ran_cmds = []

        def matching_runner(cmd, **kwargs):
            ran_cmds.append(cmd)
            if cmd[:3] == ["git", "rev-parse", "HEAD"]:
                return subprocess.CompletedProcess(cmd, 0, ("c" * 40 + "\n").encode(), b"")
            if cmd[0] == "codesign":
                return subprocess.CompletedProcess(cmd, 0, prod_plist, b"")
            return subprocess.CompletedProcess(cmd, 0, b"", b"")

        with mock.patch.dict(os.environ, {"PERSONA_CONFIG": str(self.config)}):
            asc_cli.verify_ipa_gates(
                self.ipa,
                metadata_path=self.meta,
                repo_root=repo,
                ensure_xcodeproj=True,
                runner=matching_runner,
            )
        self.assertTrue(
            any(cmd[:2] == ["xcodegen", "generate"] for cmd in ran_cmds),
            f"expected xcodegen to regenerate even when Persona.xcodeproj exists, saw {ran_cmds}",
        )

    def test_verify_ipa_gates_blocks_non_production_aps_or_wrong_bundle_id(self):
        repo = self.tmp / "repo"
        (repo / "apple/Persona.xcodeproj").mkdir(parents=True)
        dev_plist = plistlib.dumps({"aps-environment": "development"}, fmt=plistlib.FMT_XML)

        def dev_runner(cmd, **kwargs):
            if cmd[0] == "codesign":
                return subprocess.CompletedProcess(cmd, 0, dev_plist, b"")
            return subprocess.CompletedProcess(cmd, 0, b"", b"")

        with mock.patch.dict(os.environ, {"PERSONA_CONFIG": str(self.config)}):
            with self.assertRaisesRegex(ValueError, "aps-environment is not production"):
                asc_cli.verify_ipa_gates(self.ipa, repo_root=repo, runner=dev_runner)

        wrong_bundle = make_test_ipa(self.tmp / "Wrong.ipa", bundle_id="com.evil.other")
        with mock.patch.dict(os.environ, {"PERSONA_CONFIG": str(self.config)}):
            with self.assertRaisesRegex(ValueError, "CFBundleIdentifier"):
                asc_cli.verify_ipa_gates(wrong_bundle, repo_root=repo, runner=dev_runner)

    def test_resolve_recovery_artifact_enforces_repo_workflow_actor_and_uniqueness(self):
        repo = "nwverse/persona"
        good_run = {
            "id": 49597554328,
            "path": ".github/workflows/ios-release.yml",
            "repository": {"full_name": repo},
            "actor": {"login": "chyroc"},
            "triggering_actor": {"login": "chyroc"},
        }
        artifacts = [
            {"id": 1, "name": "ios-testflight-failure-log-49597554328", "expired": False,
             "workflow_run": {"id": 49597554328}},
            {"id": 2, "name": "ios-exported-ipa-202612042241-49597554328", "expired": False,
             "workflow_run": {"id": 49597554328}},
        ]
        chosen = asc_cli.resolve_recovery_artifact(good_run, artifacts, repository=repo)
        self.assertEqual(chosen["name"], "ios-exported-ipa-202612042241-49597554328")

        # Reject cross-repo, unauthorized actor, unauthorized workflow, expired artifact, non-IPA prefix, ambiguity.
        bad_runs = [
            ("wrong-repo", dict(good_run, repository={"full_name": "other/persona"})),
            ("wrong-workflow", dict(good_run, path=".github/workflows/ci.yml")),
            ("wrong-actor", dict(good_run, actor={"login": "someone"})),
            ("wrong-trigger", dict(good_run, triggering_actor={"login": "someone"})),
        ]
        for label, bad_run in bad_runs:
            with self.subTest(case=label):
                with self.assertRaises(ValueError):
                    asc_cli.resolve_recovery_artifact(bad_run, artifacts, repository=repo)

        with self.assertRaisesRegex(ValueError, "authorized IPA artifact prefix"):
            asc_cli.resolve_recovery_artifact(
                good_run, artifacts, repository=repo, requested_name="ios-testflight-evidence-49597554328"
            )
        with self.assertRaisesRegex(ValueError, "no unexpired persisted IPA artifact"):
            asc_cli.resolve_recovery_artifact(
                good_run, [dict(artifacts[1], expired=True)], repository=repo
            )
        two_ipas = [
            artifacts[1],
            {"id": 3, "name": "ios-exported-ipa-202612042242-49597554328", "expired": False,
             "workflow_run": {"id": 49597554328}},
        ]
        with self.assertRaisesRegex(ValueError, "multiple IPA artifacts"):
            asc_cli.resolve_recovery_artifact(good_run, two_ipas, repository=repo)
        explicit = asc_cli.resolve_recovery_artifact(
            good_run, two_ipas, repository=repo, requested_name="ios-exported-ipa-202612042242-49597554328"
        )
        self.assertEqual(explicit["id"], 3)

    def test_upload_ipa_subcommand_runs_gates_then_check_then_retried_upload(self):
        asc_cli.write_ipa_metadata(self.ipa, self.meta, build="202612042241", checkout_sha="c" * 40)
        fake = fake_exe.write(self.tmp / "asc", SCRIPTED_ASC)
        plan = self.tmp / "plan.json"
        calls = self.tmp / "calls.json"
        plan.write_text(json.dumps([
            {"code": 1, "stderr": RESERVATION_TIMEOUT_ERR},
            {"code": 0, "stdout": SUCCESS_TABLE_OUT},
        ]))
        sleeps = []
        order = []

        def fake_gates(ipa_path, **kwargs):
            order.append(("gates", str(ipa_path), kwargs.get("build_number"), kwargs.get("metadata_path")))
            return {"build": "202612042241", "ipa_bytes": 123, "sha256": "0" * 64}

        real_check = asc_cli.check

        def spy_check():
            order.append(("check",))
            return real_check()

        env = {
            "PERSONA_CONFIG": str(self.config),
            "ASC_BIN": str(fake),
            "FAKE_ASC_PLAN": str(plan),
            "FAKE_ASC_CALLS": str(calls),
            "ASC_UPLOAD_BACKOFF_SECONDS": "7",
        }
        with mock.patch.dict(os.environ, env, clear=False), \
                mock.patch.object(asc_cli, "verify_ipa_gates", side_effect=fake_gates), \
                mock.patch.object(asc_cli, "check", side_effect=spy_check):
            code = asc_cli._cmd_upload_ipa(
                ["--ipa", str(self.ipa), "--metadata", str(self.meta), "--build-number", "202612042241"],
                sleep_fn=sleeps.append,
            )
        self.assertEqual(code, 0)
        self.assertEqual([item[0] for item in order], ["gates", "check"])
        self.assertEqual(sleeps, [7.0])
        recorded = json.loads(calls.read_text())
        self.assertEqual(len(recorded), 2)
        self.assertEqual(recorded[0]["ASC_TIMEOUT"], "180s")
        self.assertEqual(recorded[0]["args"][:2], ["builds", "upload"])
        self.assertIn("202612042241", recorded[0]["args"])

        # Gate failure must abort before calling asc at all.
        calls.unlink()
        with mock.patch.dict(os.environ, env, clear=False), \
                mock.patch.object(asc_cli, "verify_ipa_gates", side_effect=ValueError("entitlements failed")):
            with self.assertRaises(SystemExit) as raised:
                asc_cli._cmd_upload_ipa(["--ipa", str(self.ipa)], sleep_fn=sleeps.append)
        self.assertIn("entitlements failed", str(raised.exception))
        self.assertFalse(calls.exists())


class AppleReleaseWorkflowStructureTests(unittest.TestCase):
    def setUp(self):
        self.ios_release = yaml.load(
            (ROOT / ".github/workflows/ios-release.yml").read_text(encoding="utf-8"),
            Loader=yaml.BaseLoader,
        )
        self.release_pr = yaml.load(
            (ROOT / ".github/workflows/release-pr.yml").read_text(encoding="utf-8"),
            Loader=yaml.BaseLoader,
        )

    def test_ios_release_persists_ipa_before_upload_and_supports_authorized_recovery(self):
        self.assertEqual(self.ios_release["permissions"], {"actions": "read", "contents": "read"})
        inputs = self.ios_release["on"]["workflow_dispatch"]["inputs"]
        self.assertEqual(inputs["ipa_artifact_run_id"]["required"], "false")
        self.assertEqual(inputs["ipa_artifact_run_id"]["default"], "")
        self.assertEqual(inputs["ipa_artifact_name"]["required"], "false")
        self.assertEqual(inputs["ipa_artifact_name"]["default"], "")

        steps = self.ios_release["jobs"]["ios-testflight-release"]["steps"]
        self.assertEqual(steps[0]["name"], "Authorize the iOS release publisher")
        self.assertNotIn("if", steps[0])

        archive = next(s for s in steps if s.get("name") == "Archive and export the formal iPhone/Watch IPA")
        persist = next(s for s in steps if s.get("name") == "Persist the exported signed IPA before ASC upload")
        resolve = next(s for s in steps if s.get("name") == "Resolve and authorize the persisted IPA artifact for recovery")
        download = next(s for s in steps if s.get("name") == "Download the persisted signed IPA artifact for recovery")
        verify = next(s for s in steps if s.get("name") == "Verify the recovered IPA metadata and bind build identity")
        upload = next(s for s in steps if s.get("name") == "Upload the signed iPhone/Watch IPA to TestFlight")
        fail_log = next(s for s in steps if s.get("name") == "Preserve ASC upload log on failure")
        evidence = next(
            s for s in steps
            if s.get("uses") == "actions/upload-artifact@v4"
            and "ios-testflight-evidence-" in str(s.get("with", {}).get("name", ""))
        )

        self.assertLess(steps.index(archive), steps.index(persist))
        self.assertLess(steps.index(persist), steps.index(upload))
        self.assertLess(steps.index(resolve), steps.index(download))
        self.assertLess(steps.index(download), steps.index(verify))
        self.assertLess(steps.index(verify), steps.index(upload))

        self.assertEqual(archive["env"]["NO_ASC_UPLOAD"], "1")
        self.assertNotIn("NO_UPLOAD", archive["env"])
        self.assertIn("asc_cli.py\" export-metadata", archive["run"])
        self.assertEqual(persist["uses"], "actions/upload-artifact@v4")
        self.assertIn("always()", persist["if"])
        self.assertIn("env.PERSONA_IPA_READY == '1'", persist["if"])
        self.assertEqual(persist["with"]["if-no-files-found"], "error")
        self.assertIn(persist["with"]["overwrite"], (True, "true"))
        self.assertIn("Persona.ipa", persist["with"]["path"])
        self.assertIn("ipa-export.json", persist["with"]["path"])

        self.assertEqual(download["uses"], "actions/download-artifact@v4")
        self.assertEqual(download["with"]["run-id"], "${{ inputs.ipa_artifact_run_id }}")
        self.assertEqual(download["with"]["github-token"], "${{ github.token }}")

        self.assertIn("$PERSONA_WORKFLOW_TOOLS/scripts/release/release.sh", archive["run"])
        self.assertIn("$PERSONA_WORKFLOW_TOOLS/scripts/release/asc_cli.py", upload["run"])
        self.assertIn("--repo-root", upload["run"])
        self.assertEqual(upload["env"]["ASC_TIMEOUT"], "180s")
        self.assertIn("asc_cli.py\" upload-ipa", upload["run"])
        self.assertIn("tee release-evidence/asc-upload.log", upload["run"])

        self.assertIn("$PERSONA_WORKFLOW_TOOLS/scripts/release/release.sh", archive["run"])
        self.assertIn("$PERSONA_WORKFLOW_TOOLS/scripts/release/asc_cli.py", upload["run"])
        self.assertIn("--repo-root", upload["run"])
        self.assertIn("checkout", verify["run"])
        self.assertIn("--detach", verify["run"])
        self.assertEqual(fail_log["if"], "failure()")
        self.assertIn(fail_log["with"]["overwrite"], (True, "true"))
        self.assertNotIn("if", evidence)
        self.assertEqual(evidence["with"]["if-no-files-found"], "error")
        self.assertIn(evidence["with"]["overwrite"], (True, "true"))
        self.assertIn("release-evidence/ios-testflight.json", evidence["with"]["path"])
        self.assertIn("release-evidence/asc-upload.log", evidence["with"]["path"])

    def test_release_pr_apple_job_persists_ipa_before_asc_upload_without_changing_store_evidence(self):
        steps = self.release_pr["jobs"]["apple"]["steps"]
        archive = next(s for s in steps if s.get("name") == "Archive and export the formal iPhone/Watch IPA")
        persist = next(s for s in steps if s.get("name") == "Persist the exported signed IPA before ASC upload")
        upload = next(s for s in steps if s.get("name") == "Upload the formal iPhone/Watch IPA to TestFlight")
        store_artifact = next(
            s for s in steps
            if s.get("uses") == "actions/upload-artifact@v4"
            and s.get("with", {}).get("path") == "release/store-verified.json"
        )
        self.assertLess(steps.index(archive), steps.index(persist))
        self.assertLess(steps.index(persist), steps.index(upload))
        self.assertLess(steps.index(upload), steps.index(store_artifact))
        self.assertEqual(archive["env"]["NO_ASC_UPLOAD"], "1")
        self.assertNotIn("NO_UPLOAD", archive["env"])
        self.assertEqual(persist["uses"], "actions/upload-artifact@v4")
        self.assertEqual(persist["with"]["if-no-files-found"], "error")
        self.assertIn(persist["with"]["overwrite"], (True, "true"))
        self.assertTrue(persist["with"]["name"].startswith("release-pr-apple-ipa-"))
        self.assertEqual(upload["env"]["ASC_TIMEOUT"], "180s")
        self.assertIn("asc_cli.py\" upload-ipa", upload["run"])

    def test_ios_release_authorize_step_rejects_unauthorized_actor_and_bad_recovery_inputs(self):
        steps = self.ios_release["jobs"]["ios-testflight-release"]["steps"]
        auth_script = steps[0]["run"]
        cases = (
            ("valid-full", {"ACTOR": "chyroc", "TRIGGERING_ACTOR": "chyroc", "IPA_ARTIFACT_RUN_ID": "", "IPA_ARTIFACT_NAME": ""}, True),
            ("valid-recovery", {"ACTOR": "chyroc", "TRIGGERING_ACTOR": "chyroc", "IPA_ARTIFACT_RUN_ID": "49597554328", "IPA_ARTIFACT_NAME": ""}, True),
            ("wrong-actor", {"ACTOR": "other", "TRIGGERING_ACTOR": "chyroc", "IPA_ARTIFACT_RUN_ID": "49597554328", "IPA_ARTIFACT_NAME": ""}, False),
            ("name-without-run-id", {"ACTOR": "chyroc", "TRIGGERING_ACTOR": "chyroc", "IPA_ARTIFACT_RUN_ID": "", "IPA_ARTIFACT_NAME": "ios-exported-ipa-1-2"}, False),
            ("non-numeric-run-id", {"ACTOR": "chyroc", "TRIGGERING_ACTOR": "chyroc", "IPA_ARTIFACT_RUN_ID": "123/../456", "IPA_ARTIFACT_NAME": ""}, False),
        )
        for label, extra_env, should_pass in cases:
            with self.subTest(case=label):
                env = dict(os.environ, **extra_env)
                res = subprocess.run([host_bash.bash(), "-c", auth_script], env=env, capture_output=True, text=True, timeout=10)
                if should_pass:
                    self.assertEqual(res.returncode, 0, res.stderr)
                else:
                    self.assertNotEqual(res.returncode, 0)


if __name__ == "__main__":
    unittest.main()
