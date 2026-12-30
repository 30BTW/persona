"""Release orchestration invariants independent of machine-specific credentials."""
import gzip
import hashlib
import importlib.util
import io
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("worker", Path(__file__).with_name("android_release_worker.py"))
worker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(worker)


class ReleaseWorkerTest(unittest.TestCase):
    def test_digest_empty_and_multichunk_binary_files(self):
        for data in (b"", bytes(range(256)) * 513 + b"\x00\xff\x80"):
            with self.subTest(size=len(data)), tempfile.TemporaryDirectory() as tmp:
                path = Path(tmp) / "artifact.bin"
                path.write_bytes(data)
                self.assertEqual(worker.digest(path), hashlib.sha256(data).hexdigest())

    def test_versions_follow_main_history_and_retries_are_stable(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            def git(*args):
                return subprocess.check_output(["git", *args], cwd=root, text=True).strip()
            git("init", "-q")
            git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-qm", "first")
            first = git("rev-parse", "HEAD")
            code = worker.version_code(root, first, channel=worker.CHANNEL_BETA)
            git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--allow-empty", "-qm", "second")
            second = git("rev-parse", "HEAD")
            self.assertEqual(code, worker.version_code(root, first, channel=worker.CHANNEL_BETA))
            # Each first-parent commit advances the high-order count by one stride.
            self.assertEqual(code + worker.VERSION_CHANNEL_STRIDE,
                             worker.version_code(root, second, channel=worker.CHANNEL_BETA))
            self.assertEqual(200020, worker.version_code(root, second, 200000, worker.CHANNEL_BETA))
            for invalid in (-1, True, "200000", 2100000000):
                with self.assertRaises(ValueError):
                    worker.version_code(root, second, invalid)
            worker.check_history(root, first, second)
            with self.assertRaises(subprocess.CalledProcessError):
                worker.check_history(root, second, first)

    def test_same_source_beta_precedes_stable_and_next_commit_stays_ordered(self):
        # The regression: beta and stable at one source shared versionCode, so a
        # beta install never saw the same-source stable as an update.
        for count in (1, 2, 12345):
            beta = worker.encode_version_code(count, worker.CHANNEL_BETA)
            stable = worker.encode_version_code(count, worker.CHANNEL_STABLE)
            self.assertLess(beta, stable)
            self.assertEqual(stable - beta, 1)
            # The next commit's beta must still exceed this commit's stable.
            next_beta = worker.encode_version_code(count + 1, worker.CHANNEL_BETA)
            self.assertGreater(next_beta, stable)
            # Codes stay inside Android's 32-bit versionCode ceiling.
            self.assertLessEqual(stable, worker.VERSION_CODE_LIMIT)

    def test_channel_for_version_classifies_beta_tags(self):
        self.assertEqual(worker.CHANNEL_BETA, worker.channel_for_version("0.4.0-beta.1"))
        self.assertEqual(worker.CHANNEL_BETA, worker.channel_for_version("1.2.3-beta.12"))
        self.assertEqual(worker.CHANNEL_STABLE, worker.channel_for_version("0.3.0"))
        self.assertEqual(worker.CHANNEL_STABLE, worker.channel_for_version("v0.3.0"))
        self.assertEqual(worker.CHANNEL_STABLE, worker.channel_for_version(""))

    def test_encode_version_code_rejects_bad_inputs(self):
        # Empty channel defaults to stable; unknown non-empty channels fail closed.
        self.assertEqual(worker.CHANNEL_RANK[worker.CHANNEL_STABLE], worker.channel_rank(""))
        self.assertEqual(worker.CHANNEL_RANK[worker.CHANNEL_BETA], worker.channel_rank(" Beta "))
        for channel in ("nightly", "gamma"):
            with self.assertRaises(ValueError):
                worker.encode_version_code(1, channel)
        for count in (-1, 1.0, "2"):
            with self.assertRaises(ValueError):
                worker.encode_version_code(count)
        with self.assertRaises(ValueError):
            worker.encode_version_code(1_000_000_000, worker.CHANNEL_STABLE, base=2_000_000_000)

    def test_failure_retains_successful_state_and_reports_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            previous = {"repository": "example/app", "source_sha": "a" * 40, "version_code": 100001}
            worker.atomic_json(root / "published.json", previous)
            config = {"state_directory": tmp, "repository": "example/app"}
            with patch.object(worker, "prepare", return_value=(root, "b" * 40)), \
                    patch.object(worker, "version_code", return_value=100002), \
                    patch.object(worker, "check_history"), patch.object(worker, "status") as status, \
                    patch.object(worker, "build", side_effect=RuntimeError("test build failure")), \
                    patch.object(worker, "signing") as signing:
                with self.assertRaisesRegex(RuntimeError, "test build failure"):
                    worker.cycle(config)
                self.assertEqual([call.args[2] for call in status.call_args_list], ["pending", "failure"])
                signing.assert_not_called()
            self.assertEqual(json.loads((root / "published.json").read_text()), previous)

    def test_signing_receipt_rejects_wrong_identity_and_hash(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            request = dict(source_sha="a" * 40, unsigned_sha256="b" * 64, package="com.example.app", version_code=2)
            worker.atomic_json(root / "request.json", request)
            (root / "signed.apk").write_bytes(b"signed")
            config = dict(signing_queue=tmp, certificate_sha256="c" * 64, signing_timeout_seconds=1)
            for changes in ({"package": "com.example.other"}, {"signed_sha256": "d" * 64},
                            {"certificate_sha256": "e" * 64}):
                receipt = dict(request, signed_sha256=worker.digest(root / "signed.apk"), certificate_sha256="c" * 64)
                receipt.update(changes)
                worker.atomic_json(root / "receipt.json", receipt)
                with self.assertRaises(ValueError):
                    worker.signing(config, request, root)

    def test_signing_clears_stale_signed_apk_and_recovers_corrupt_or_incomplete_queue(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            queue = root / "queue"
            run_dir = root / "run"
            queue.mkdir()
            run_dir.mkdir()
            unsigned_bytes = b"fresh-unsigned-apk"
            (run_dir / "unsigned.apk").write_bytes(unsigned_bytes)
            request = dict(
                source_sha="a" * 40,
                unsigned_sha256=worker.digest(run_dir / "unsigned.apk"),
                package="com.example.app",
                version_code=3,
            )
            config = dict(signing_queue=str(queue), certificate_sha256="c" * 64, signing_timeout_seconds=1)

            # 1) Corrupt request.json + stale signed.apk from an earlier release must be cleaned and re-staged.
            (queue / "request.json").write_text("{truncated", encoding="utf-8")
            (queue / "signed.apk").write_bytes(b"stale-signed-apk")
            (queue / "receipt.json").write_text("{}", encoding="utf-8")
            seen_before_signer = {}

            def fake_sleep(_):
                seen_before_signer["signed_exists"] = (queue / "signed.apk").exists()
                seen_before_signer["unsigned_bytes"] = (queue / "unsigned.apk").read_bytes()
                (queue / "signed.apk").write_bytes(b"new-signed-apk")
                worker.atomic_json(queue / "receipt.json", dict(
                    request,
                    signed_sha256=worker.digest(queue / "signed.apk"),
                    certificate_sha256="c" * 64,
                ))

            with patch.object(worker.time, "sleep", side_effect=fake_sleep):
                worker.signing(config, request, run_dir)
            self.assertFalse(seen_before_signer["signed_exists"])
            self.assertEqual(seen_before_signer["unsigned_bytes"], unsigned_bytes)
            self.assertEqual((run_dir / "signed.apk").read_bytes(), b"new-signed-apk")

            # 2) Matching request.json with missing or corrupted queue/unsigned.apk must re-stage unsigned.apk.
            (queue / "signed.apk").unlink()
            (queue / "receipt.json").unlink()
            (queue / "unsigned.apk").write_bytes(b"corrupted-partial-upload")
            with patch.object(worker.time, "sleep", side_effect=fake_sleep):
                worker.signing(config, request, run_dir)
            self.assertEqual((queue / "unsigned.apk").read_bytes(), unsigned_bytes)
            self.assertEqual((run_dir / "signed.apk").read_bytes(), b"new-signed-apk")

    def test_already_published_does_not_build_or_publish_again(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            worker.atomic_json(root / "published.json", {"repository": "example/app", "source_sha": "a" * 40})
            with patch.object(worker, "prepare", return_value=(root, "a" * 40)), \
                    patch.object(worker, "build") as build:
                worker.cycle({"state_directory": tmp, "repository": "example/app"})
                build.assert_not_called()

    def test_foreign_or_unscoped_checkpoint_never_writes_status(self):
        for repository in (None, "example/previous"):
            with self.subTest(repository=repository), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                worker.atomic_json(root / "published.json", dict(repository=repository, source_sha="a" * 40))
                with patch.object(worker, "prepare", return_value=(root, "a" * 40)), \
                        patch.object(worker, "status") as status:
                    with self.assertRaisesRegex(ValueError, "checkpoint repository mismatch"):
                        worker.cycle(dict(state_directory=tmp, repository="example/app"))
                    status.assert_not_called()

    def test_status_retry_preserves_verified_artifact_without_republishing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            sha = "b" * 40
            directory = root / "runs" / sha
            directory.mkdir(parents=True)
            config = dict(state_directory=tmp, repository="example/app",
                          application_id="com.example.app", certificate_sha256="c" * 64, report_commit_status=True)
            previous = dict(repository=config["repository"], source_sha="a" * 40, version_code=100001)
            worker.atomic_json(root / "published.json", previous)
            request = dict(repository=config["repository"], source_sha=sha,
                           package=config["application_id"], version_code=100002)
            (directory / "signed.apk").write_bytes(b"verified fixture")
            worker.atomic_json(directory / "signature.json", dict(
                signed_sha256=worker.digest(directory / "signed.apk"), certificate_sha256="c" * 64))
            with patch.object(worker, "prepare", return_value=(root, sha)), \
                    patch.object(worker, "check_history"), \
                    patch.object(worker, "version_code", return_value=100002), \
                    patch.object(worker, "build", return_value=request) as build, \
                    patch.object(worker, "signing") as signing, \
                    patch.object(worker, "publish") as publish, \
                    patch.object(worker, "status", side_effect=[None, RuntimeError("status denied")]) as status:
                with self.assertRaisesRegex(RuntimeError, "status denied"):
                    worker.cycle(config)
                self.assertEqual(json.loads((root / "published.json").read_text()), previous)
                self.assertTrue((directory / "verified.json").exists())
                self.assertEqual([c.args[2] for c in status.call_args_list], ["pending", "success"])
                status.side_effect = None
                status.reset_mock()
                worker.cycle(config)
                self.assertEqual(json.loads((root / "published.json").read_text()), request)
                self.assertEqual([c.args[2] for c in status.call_args_list], ["success"])
                build.assert_called_once()
                signing.assert_called_once()
                publish.assert_called_once()
            (directory / "signed.apk").write_bytes(b"tampered")
            with patch.object(worker, "status") as status:
                with self.assertRaisesRegex(ValueError, "identity changed"):
                    worker.finish_verified(config, directory, sha, 100002, root / "published.json")
                status.assert_not_called()

    def test_verification_only_never_rebuilds_or_republishes(self):
        for fails in (True, False):
            with self.subTest(fails=fails), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                sha = "b" * 40
                directory = root / "runs" / sha
                directory.mkdir(parents=True)
                request = dict(repository="example/app", source_sha=sha,
                               package="com.example.app", version_code=100002)
                (directory / "signed.apk").write_bytes(b"signed")
                worker.atomic_json(directory / "signature.json", dict(
                    signed_sha256=worker.digest(directory / "signed.apk"), certificate_sha256="c" * 64))
                (directory / "android-live-test-attempt.xml").write_text("original failure")
                worker.atomic_json(directory / "failure.json", dict(source_sha=sha, error="probe failed"))
                config = dict(state_directory=tmp, checkout=tmp, repository="example/app",
                              application_id="com.example.app", certificate_sha256="c" * 64,
                              verify_command=["verifier"])
                with patch.object(worker, "prepare") as prepare, \
                        patch.object(worker, "version_code", return_value=100002), \
                        patch.object(worker, "recovery_request", return_value=request), \
                        patch.object(worker, "build") as build, patch.object(worker, "signing") as signing, \
                        patch.object(worker, "publish") as publish, patch.object(worker, "status"), \
                        patch.object(worker, "run", side_effect=RuntimeError("probe failed") if fails else None):
                    if fails:
                        with self.assertRaisesRegex(RuntimeError, "probe failed"):
                            worker.cycle(config, sha)
                    else:
                        worker.cycle(config, sha)
                    for operation in (prepare, build, signing, publish):
                        operation.assert_not_called()
                self.assertEqual((directory / "verified.json").exists(), not fails)
                self.assertEqual((root / "published.json").exists(), not fails)
                preserved = list(directory.glob("verification-retry-*/android-live-test-attempt.xml"))
                self.assertEqual(preserved[0].read_text(), "original failure")

    def test_timer_skips_failed_source_without_overwriting_evidence(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            sha = "b" * 40
            directory = root / "runs" / sha
            directory.mkdir(parents=True)
            failure = dict(source_sha=sha, error="verification failed")
            worker.atomic_json(directory / "failure.json", failure)
            with patch.object(worker, "prepare", return_value=(root, sha)), \
                    patch.object(worker, "version_code", return_value=100002), \
                    patch.object(worker, "status") as status, \
                    patch.object(worker, "build") as build, \
                    patch.object(worker, "signing") as signing, \
                    patch.object(worker, "publish") as publish:
                worker.cycle(dict(state_directory=tmp, repository="example/app"))
                for operation in (status, build, signing, publish):
                    operation.assert_not_called()
            self.assertEqual(json.loads((directory / "failure.json").read_text()), failure)
            self.assertFalse((root / "published.json").exists())
            self.assertFalse((directory / "verified.json").exists())

    def test_failure_of_an_older_source_does_not_block_new_source(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            failed = root / "runs" / ("a" * 40)
            failed.mkdir(parents=True)
            worker.atomic_json(failed / "failure.json", dict(source_sha="a" * 40, error="old failure"))
            with patch.object(worker, "prepare", return_value=(root, "b" * 40)), \
                    patch.object(worker, "version_code", return_value=100002), \
                    patch.object(worker, "status"), \
                    patch.object(worker, "build", side_effect=RuntimeError("new source reached build")) as build:
                with self.assertRaisesRegex(RuntimeError, "new source reached build"):
                    worker.cycle(dict(state_directory=tmp, repository="example/app"))
                build.assert_called_once()

    def test_recovery_rejects_wrong_source_repository_certificate_and_digest(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config = dict(repository="example/app", git_url="fixture", application_id="com.example.app",
                          certificate_sha256="c" * 64)
            request = dict(repository="example/app", source_sha="a" * 40, package="com.example.app",
                           version_code=100001, unsigned_sha256="d" * 64)
            (root / "signed.apk").write_bytes(b"signed")
            worker.atomic_json(root / "build.json", request)
            signature = dict(request, certificate_sha256="c" * 64,
                             signed_sha256=worker.digest(root / "signed.apk"))
            for changes in ({"repository": "wrong"}, {"source_sha": "b" * 40},
                            {"certificate_sha256": "e" * 64}, {"signed_sha256": "f" * 64}):
                worker.atomic_json(root / "signature.json", dict(signature, **changes))
                with patch.object(worker, "run", side_effect=["fixture", "a" * 40]):
                    with self.assertRaises(ValueError):
                        worker.recovery_request(config, root, "a" * 40, root, 100001)
            worker.atomic_json(root / "signature.json", signature)
            with patch.object(worker, "run", side_effect=["fixture", "a" * 40]):
                self.assertEqual(worker.recovery_request(config, root, "a" * 40, root, 100001), request)

    def test_build_reads_only_its_own_outputs_and_keeps_the_mapping_by_apk_digest(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            directory = root / "runs" / ("a" * 40)
            directory.mkdir(parents=True)
            outputs = root / "android/app/build/outputs"
            apk = outputs / "apk/release/app-release-unsigned.apk"
            mapping = outputs / "mapping/release/mapping.txt"
            usage = outputs / "mapping/release/usage.txt"
            for path in (apk, mapping, usage):
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("an earlier build")
            built = {apk: b"this build's APK", mapping: b"persona.A -> persona.A:\n"}

            def run(args, cwd=None, capture=False, env=None):
                if args[0] == "./gradlew":
                    # A build that fails or writes no R8 output leaves nothing older behind for the check to read.
                    self.assertFalse(apk.parent.exists() or mapping.parent.exists())
                    for path, data in built.items():
                        path.parent.mkdir(parents=True, exist_ok=True)
                        path.write_bytes(data)

            config = dict(repository="example/app", application_id="com.example.app")
            with patch.object(worker, "run", side_effect=run) as calls, \
                    patch.object(worker, "version_code", return_value=100002):
                result = worker.build(config, root, "a" * 40, directory)
            commands = [call.args[0] for call in calls.call_args_list]
            self.assertIn("scripts/release/check_android_shrink.py", commands[-2])
            self.assertIn("scripts/release/check_android_build_commit.py", commands[-1])
            self.assertEqual(result["build_commit"], "a" * 40)
            self.assertEqual(result["unsigned_sha256"], hashlib.sha256(built[apk]).hexdigest())
            self.assertEqual((directory / "unsigned.apk").read_bytes(), built[apk])
            archived = directory / f"mapping-{result['unsigned_sha256']}.txt.gz"
            self.assertEqual(gzip.decompress(archived.read_bytes()), built[mapping])
            self.assertEqual(sorted(p.name for p in directory.iterdir()), sorted(["build.json", "unsigned.apk", archived.name]))

    def build_with_receipt(self, root, sha, receipt, rebuilt=b"rebuilt APK", release_only=False):
        """Run build() over an existing run directory holding unsigned.apk and [receipt]; return (result, commands)."""
        directory = root / "runs" / sha
        directory.mkdir(parents=True)
        (directory / "unsigned.apk").write_bytes(b"earlier APK")
        config = dict(repository="example/app", application_id="com.example.app")
        worker.atomic_json(directory / "build.json", dict(
            repository="example/app", source_sha=sha, version_code=100002, version_name="0.1.100002-" + sha[:12],
            package="com.example.app", unsigned_sha256=hashlib.sha256(b"earlier APK").hexdigest(), **receipt))
        apk = root / "android/app/build/outputs/apk/release/app-release-unsigned.apk"
        commands = []

        def run(args, cwd=None, capture=False, env=None):
            commands.append(list(args))
            if args[0] == "./gradlew":
                apk.parent.mkdir(parents=True, exist_ok=True)
                apk.write_bytes(rebuilt)

        with patch.object(worker, "run", side_effect=run), patch.object(worker, "version_code", return_value=100002):
            return worker.build(config, root, sha, directory, release_only=release_only), commands, directory

    def test_release_only_skips_duplicate_suite_but_keeps_release_guards(self):
        sha = "a" * 40
        with tempfile.TemporaryDirectory() as tmp:
            result, commands, _ = self.build_with_receipt(Path(tmp), sha, {}, release_only=True)
            gradle = next(command for command in commands if command[0] == "./gradlew")
            self.assertEqual(gradle[-1], ":app:assembleRelease")
            self.assertNotIn(":feature:settings:testDebugUnitTest", gradle)
            names = [command[1] if command[0] == "python3" else command[0] for command in commands]
            self.assertIn("scripts/release/check_android_shrink.py", names)
            self.assertIn("scripts/release/check_android_build_commit.py", names)

    def test_a_receipt_with_this_build_commit_is_reused(self):
        sha = "a" * 40
        with tempfile.TemporaryDirectory() as tmp:
            result, commands, _ = self.build_with_receipt(Path(tmp), sha, dict(build_commit=sha))
            self.assertEqual(result["build_commit"], sha)
            self.assertFalse(any(command[0] == "./gradlew" for command in commands))

    def test_a_receipt_from_before_the_build_commit_existed_is_not_reused(self):
        sha = "a" * 40
        with tempfile.TemporaryDirectory() as tmp:
            result, commands, directory = self.build_with_receipt(Path(tmp), sha, {})
            self.assertTrue(any(command[0] == "./gradlew" for command in commands))
            # The APK was built again, checked, and the receipt now names the commit it carries.
            self.assertEqual(result["build_commit"], sha)
            self.assertEqual((directory / "unsigned.apk").read_bytes(), b"rebuilt APK")
            self.assertEqual(json.loads((directory / "build.json").read_text())["build_commit"], sha)

    def test_a_receipt_with_another_or_empty_build_commit_is_not_reused(self):
        sha = "a" * 40
        for value in ("b" * 40, "unknown", "", None):
            with self.subTest(value=value), tempfile.TemporaryDirectory() as tmp:
                _, commands, _ = self.build_with_receipt(Path(tmp), sha, dict(build_commit=value))
                self.assertTrue(any(command[0] == "./gradlew" for command in commands))

    def test_the_apk_is_checked_for_its_commit_after_the_build_and_before_it_is_kept(self):
        sha = "a" * 40
        with tempfile.TemporaryDirectory() as tmp:
            _, commands, _ = self.build_with_receipt(Path(tmp), sha, {})
            names = [command[1] if command[0] == "python3" else command[0] for command in commands]
            self.assertEqual(commands[names.index("scripts/release/check_android_build_commit.py")][2:],
                             [str(Path(tmp) / "android/app/build/outputs/apk/release/app-release-unsigned.apk"), sha])
            self.assertLess(names.index("./gradlew"), names.index("scripts/release/check_android_build_commit.py"))
            self.assertLess(names.index("scripts/release/check_android_shrink.py"),
                            names.index("scripts/release/check_android_build_commit.py"))

    def test_an_apk_without_the_build_commit_is_not_kept_or_receipted(self):
        sha = "a" * 40
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            directory = root / "runs" / sha
            directory.mkdir(parents=True)
            apk = root / "android/app/build/outputs/apk/release/app-release-unsigned.apk"

            def run(args, cwd=None, capture=False, env=None):
                if args[0] == "./gradlew":
                    apk.parent.mkdir(parents=True, exist_ok=True)
                    apk.write_bytes(b"built without the commit")
                if "check_android_build_commit.py" in args[1]:
                    raise subprocess.CalledProcessError(1, args)

            config = dict(repository="example/app", application_id="com.example.app")
            with patch.object(worker, "run", side_effect=run), patch.object(worker, "version_code", return_value=100002):
                with self.assertRaises(subprocess.CalledProcessError):
                    worker.build(config, root, sha, directory)
            self.assertEqual(list(directory.iterdir()), [])

    def test_gradle_release_command_carries_the_source_sha_as_the_build_commit(self):
        sha = "b" * 40
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            directory = root / "runs" / sha
            directory.mkdir(parents=True)
            apk = root / "android/app/build/outputs/apk/release/app-release-unsigned.apk"
            mapping = root / "android/app/build/outputs/mapping/release/mapping.txt"
            gradle = []

            def run(args, cwd=None, capture=False, env=None):
                if args[0] == "./gradlew":
                    gradle.append(list(args))
                    for path in (apk, mapping):
                        path.parent.mkdir(parents=True, exist_ok=True)
                        path.write_bytes(b"built")

            config = dict(repository="example/app", application_id="com.example.app")
            with patch.object(worker, "run", side_effect=run), patch.object(worker, "version_code", return_value=100003):
                worker.build(config, root, sha, directory)
            self.assertEqual(len(gradle), 1)
            commits = [arg for arg in gradle[0] if arg.startswith("-PpersonaBuildCommit")]
            # Exactly the checked-out source, in full: the receipt's source_sha and the APK's commit are one value.
            self.assertEqual(commits, ["-PpersonaBuildCommit=" + sha])
            self.assertIn(":app:assembleRelease", gradle[0])
            # The version name keeps its own short form; the build commit does not change it.
            self.assertIn("-PpersonaVersionName=0.1.100003-" + sha[:12], gradle[0])

    def test_tag_release_builds_with_the_tagged_commit(self):
        sha = "c" * 40
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            directory = root / "tags" / "1.2.3"
            directory.mkdir(parents=True)
            apk = root / "android/app/build/outputs/apk/release/app-release-unsigned.apk"
            mapping = root / "android/app/build/outputs/mapping/release/mapping.txt"
            gradle = []

            def run(args, cwd=None, capture=False, env=None):
                if args[0] == "./gradlew":
                    gradle.append(list(args))
                    for path in (apk, mapping):
                        path.parent.mkdir(parents=True, exist_ok=True)
                        path.write_bytes(b"built")

            config = dict(repository="example/app", application_id="com.example.app")
            with patch.object(worker, "run", side_effect=run), patch.object(worker, "version_code", return_value=100004):
                worker.build(config, root, sha, directory, "1.2.3")
            self.assertIn("-PpersonaBuildCommit=" + sha, gradle[0])
            self.assertIn("-PpersonaVersionName=1.2.3", gradle[0])

    def test_new_source_cannot_decrease_version(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            worker.atomic_json(root / "published.json", dict(
                repository="example/app", source_sha="a" * 40, version_code=200001))
            with patch.object(worker, "prepare", return_value=(root, "b" * 40)), \
                    patch.object(worker, "check_history"), \
                    patch.object(worker, "version_code", return_value=100001), \
                    patch.object(worker, "status") as status:
                with self.assertRaisesRegex(ValueError, "must exceed"):
                    worker.cycle(dict(state_directory=tmp, repository="example/app"))
                status.assert_not_called()

    def test_classify_transient_gradle_resolution_failures(self):
        issue_33471_plugin_marker = (
            "FAILURE: Build failed with an exception.\n\n"
            "* What went wrong:\n"
            "Plugin [id: 'org.gradle.kotlin.kotlin-dsl', version: '6.7.6'] "
            "was not found in any of the following sources:\n"
            "- Plugin Repositories (could not resolve plugin artifact\n"
            "  'org.gradle.kotlin.kotlin-dsl:org.gradle.kotlin.kotlin-dsl.gradle.plugin:6.7.6')\n"
        )
        retryable_samples = {
            "issue_33471_plugin_marker": issue_33471_plugin_marker,
            "plugin_marker_with_503": (
                issue_33471_plugin_marker
                + "Could not GET 'https://plugins.gradle.org/m2/org/gradle/kotlin/kotlin-dsl/6.7.6/kotlin-dsl-6.7.6.pom'. "
                "Received status code 503 from server: Service Unavailable\n"
            ),
            "dependency_resolution_during_compile_task_502": (
                "Execution failed for task ':app:compileReleaseKotlin'.\n"
                "> Could not resolve all files for configuration ':app:releaseCompileClasspath'.\n"
                "   > Could not resolve androidx.compose.ui:ui:1.8.0.\n"
                "      > Could not GET 'https://dl.google.com/dl/android/maven2/androidx/compose/ui/ui/1.8.0/ui-1.8.0.pom'. "
                "Received status code 502 from server: Bad Gateway\n"
            ),
            "head_read_timed_out": (
                "> Could not resolve org.jetbrains.kotlin:kotlin-stdlib:2.1.0.\n"
                "   > Could not HEAD 'https://repo.maven.apache.org/maven2/org/jetbrains/kotlin/kotlin-stdlib/2.1.0/kotlin-stdlib-2.1.0.pom'.\n"
                "      > Read timed out\n"
            ),
            "connect_timed_out": (
                "Could not get resource 'https://plugins.gradle.org/m2/example.pom'.\n"
                "> Connect timed out\n"
            ),
            "connection_reset": (
                "Could not GET 'https://repo.maven.apache.org/maven2/example.jar'.\n"
                "> Connection reset\n"
            ),
            "http_429_rate_limit": (
                "Could not GET 'https://plugins.gradle.org/m2/example.pom'. "
                "Received status code 429 from server: Too Many Requests\n"
            ),
            "wrapper_download_timeout": (
                "Downloading https://services.gradle.org/distributions/gradle-9.8.2-bin.zip\n"
                "Exception in thread \"main\" java.net.SocketTimeoutException: Read timed out\n"
            ),
        }
        for name, sample in retryable_samples.items():
            with self.subTest(retryable=name):
                self.assertTrue(worker.is_transient_gradle_resolution_failure(sample))

        non_retryable_samples = {
            "empty": "",
            "whitespace": "   \n\t ",
            "kotlin_compile_error": (
                "> Task :feature:chat:compileReleaseKotlin FAILED\n"
                "e: file:///repo/android/feature/chat/Foo.kt:42:13 Unresolved reference: missingSymbol\n"
                "FAILURE: Build failed with an exception.\n"
                "> Compilation error. See log for more details\n"
            ),
            "build_script_compile_error": (
                "Script compilation error:\n"
                "  Line 12: val x = unknownHelper()\n"
                "                   ^ Unresolved reference: unknownHelper\n"
            ),
            "r8_missing_classes": (
                "Execution failed for task ':app:minifyReleaseWithR8'.\n"
                "> Missing classes detected while running R8. Please add the missing classes or apply additional keep rules.\n"
            ),
            "r8_compilation_failed": (
                "ERROR: R8: Type com.example.Foo is defined multiple times\n"
                "Execution failed for task ':app:minifyReleaseWithR8'.\n"
                "> Compilation failed to complete\n"
            ),
            "signing_keystore_error": (
                "Execution failed for task ':app:validateSigningRelease'.\n"
                "> Keystore file '/keys/release.jks' not found for signing config 'release'.\n"
            ),
            "apksigner_error": "apksigner failed with exit code 2: Failed to read key release from store\n",
            "unit_test_network_timeout": (
                "> Task :core:hub:test FAILED\n"
                "HubClientTest > retriesOnTimeout FAILED\n"
                "    java.net.SocketTimeoutException: Read timed out\n"
                "Execution failed for task ':core:hub:test'.\n"
                "> There were failing tests.\n"
            ),
            "jvm_oom": (
                "Expiring Daemon because JVM heap space is exhausted\n"
                "java.lang.OutOfMemoryError: Java heap space\n"
            ),
            "pkix_cert_config_error": (
                "Could not GET 'https://repo.maven.apache.org/maven2/example.pom'.\n"
                "> javax.net.ssl.SSLHandshakeException: PKIX path building failed: "
                "sun.security.provider.certpath.SunCertPathBuilderException: unable to find valid certification path\n"
            ),
            "missing_plugin_no_version": (
                "Plugin [id: 'com.example.missing'] was not found in any of the following sources:\n"
                "- Gradle Core Plugins (plugin is not in 'org.gradle' namespace)\n"
                "- Included Builds (No included builds contain this plugin)\n"
                "- Plugin Repositories (plugin dependency must include a version number for this source)\n"
            ),
            "missing_plugin_explicit_404": (
                "Plugin [id: 'com.example.renamed', version: '1.0.0'] was not found in any of the following sources:\n"
                "- Plugin Repositories (could not resolve plugin artifact "
                "'com.example.renamed:com.example.renamed.gradle.plugin:1.0.0')\n"
                "Received status code 404 from server: Not Found\n"
            ),
            "missing_plugin_module_not_found": (
                "Plugin [id: 'com.example.renamed', version: '1.0.0'] was not found in any of the following sources:\n"
                "- Plugin Repositories (could not resolve plugin artifact "
                "'com.example.renamed:com.example.renamed.gradle.plugin:1.0.0')\n"
                "Caused by: org.gradle.internal.resolve.ModuleVersionNotFoundException: "
                "Could not find com.example.renamed:com.example.renamed.gradle.plugin:1.0.0.\n"
            ),
            "missing_applied_plugin": "Plugin with id 'com.example.renamed' not found.\n",
            "dependency_403_forbidden": (
                "Could not GET 'https://repo.example.com/private/lib-1.0.pom'. "
                "Received status code 403 from server: Forbidden\n"
            ),
            "dependency_404_not_found": (
                "Could not resolve all files for configuration ':app:releaseCompileClasspath'.\n"
                "> Could not find com.example:does-not-exist:9.9.9.\n"
            ),
            "mixed_transient_and_kotlin_compile_error": (
                "Could not GET 'https://plugins.gradle.org/m2/example.pom'. "
                "Received status code 503 from server: Service Unavailable\n"
                "e: file:///repo/android/app/Main.kt:10:1 Unresolved reference: broken\n"
            ),
        }
        for name, sample in non_retryable_samples.items():
            with self.subTest(non_retryable=name):
                self.assertFalse(worker.is_transient_gradle_resolution_failure(sample))

    def test_build_retries_transient_plugin_resolution_failure_and_succeeds(self):
        sha = "d" * 40
        issue_error = (
            "Plugin [id: 'org.gradle.kotlin.kotlin-dsl', version: '6.7.6'] "
            "was not found in any of the following sources:\n"
            "- Plugin Repositories (could not resolve plugin artifact\n"
            "  'org.gradle.kotlin.kotlin-dsl:org.gradle.kotlin.kotlin-dsl.gradle.plugin:6.7.6')\n"
        )
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            directory = root / "runs" / sha
            directory.mkdir(parents=True)
            apk = root / "android/app/build/outputs/apk/release/app-release-unsigned.apk"
            mapping = root / "android/app/build/outputs/mapping/release/mapping.txt"
            gradle_calls = []
            all_commands = []
            sleeps = []

            def fake_run(args, cwd=None, capture=False, env=None):
                all_commands.append(list(args))
                if args[0] == "./gradlew":
                    self.assertEqual(capture, "tee")
                    gradle_calls.append(list(args))
                    if len(gradle_calls) == 1:
                        raise subprocess.CalledProcessError(1, args, output=issue_error)
                    apk.parent.mkdir(parents=True, exist_ok=True)
                    apk.write_bytes(b"verified release apk")
                    mapping.parent.mkdir(parents=True, exist_ok=True)
                    mapping.write_bytes(b"persona.A -> persona.A:\n")
                return ""

            config = dict(repository="example/app", application_id="com.example.app")
            stderr = io.StringIO()
            with patch.object(worker, "run", side_effect=fake_run), \
                    patch.object(worker, "version_code", return_value=119596), \
                    patch.object(worker.time, "sleep", side_effect=sleeps.append), \
                    patch.object(sys, "stderr", stderr):
                result = worker.build(config, root, sha, directory, name="0.20.0", release_only=True)

            self.assertEqual(len(gradle_calls), 2)
            self.assertEqual(sleeps, [worker.GRADLE_RETRY_BACKOFF_SECONDS[0]])
            for arg in worker.GRADLE_NETWORK_ARGS:
                self.assertIn(arg, gradle_calls[0])
            self.assertNotIn("--refresh-dependencies", gradle_calls[0])
            self.assertIn("attempt 1/3", stderr.getvalue())
            self.assertEqual(result["source_sha"], sha)
            self.assertEqual(result["version_code"], 119596)
            self.assertEqual(result["version_name"], "0.20.0")
            self.assertEqual(result["build_commit"], sha)
            self.assertEqual(result["unsigned_sha256"], hashlib.sha256(b"verified release apk").hexdigest())
            self.assertEqual((directory / "unsigned.apk").read_bytes(), b"verified release apk")
            names = [cmd[1] if cmd[0] == "python3" else cmd[0] for cmd in all_commands]
            self.assertIn("scripts/release/check_android_shrink.py", names)
            self.assertIn("scripts/release/check_android_build_commit.py", names)

    def test_build_stops_after_max_gradle_retries_and_preserves_last_failure(self):
        sha = "e" * 40
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            directory = root / "runs" / sha
            directory.mkdir(parents=True)
            attempts = []
            sleeps = []

            def fake_run(args, cwd=None, capture=False, env=None):
                if args[0] == "./gradlew":
                    attempts.append(len(attempts) + 1)
                    raise subprocess.CalledProcessError(
                        10 + len(attempts),
                        args,
                        output=(
                            f"attempt {len(attempts)} failed\n"
                            "Could not GET 'https://plugins.gradle.org/m2/example.pom'. "
                            "Received status code 503 from server: Service Unavailable\n"
                        ),
                    )
                return ""

            config = dict(repository="example/app", application_id="com.example.app")
            stderr = io.StringIO()
            with patch.object(worker, "run", side_effect=fake_run), \
                    patch.object(worker, "version_code", return_value=100010), \
                    patch.object(worker.time, "sleep", side_effect=sleeps.append), \
                    patch.object(sys, "stderr", stderr):
                with self.assertRaises(subprocess.CalledProcessError) as ctx:
                    worker.build(config, root, sha, directory, name="0.20.0", release_only=True)

            self.assertEqual(attempts, [1, 2, 3])
            self.assertEqual(sleeps, list(worker.GRADLE_RETRY_BACKOFF_SECONDS))
            self.assertEqual(ctx.exception.returncode, 13)
            self.assertIn("attempt 3 failed", ctx.exception.output)
            self.assertEqual(list(directory.iterdir()), [])

    def test_build_fails_immediately_without_retry_for_non_transient_errors(self):
        cases = {
            "kotlin_compile": (
                "e: file:///repo/android/app/Main.kt:12:5 Unresolved reference: nope\n"
                "> Compilation error. See log for more details\n"
            ),
            "r8_failure": (
                "Execution failed for task ':app:minifyReleaseWithR8'.\n"
                "> Missing classes detected while running R8.\n"
            ),
            "signing_failure": (
                "Execution failed for task ':app:validateSigningRelease'.\n"
                "> Keystore file '/keys/release.jks' not found for signing config 'release'.\n"
            ),
            "missing_plugin_no_version": (
                "Plugin [id: 'com.example.missing'] was not found in any of the following sources:\n"
                "- Plugin Repositories (plugin dependency must include a version number for this source)\n"
            ),
            "missing_plugin_404": (
                "Plugin [id: 'com.example.missing', version: '1.0.0'] was not found in any of the following sources:\n"
                "- Plugin Repositories (could not resolve plugin artifact "
                "'com.example.missing:com.example.missing.gradle.plugin:1.0.0')\n"
                "Received status code 404 from server: Not Found\n"
            ),
        }
        sha = "f" * 40
        for label, error_output in cases.items():
            with self.subTest(case=label), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                directory = root / "runs" / sha
                directory.mkdir(parents=True)
                gradle_attempts = 0
                sleeps = []

                def fake_run(args, cwd=None, capture=False, env=None):
                    nonlocal gradle_attempts
                    if args[0] == "./gradlew":
                        gradle_attempts += 1
                        raise subprocess.CalledProcessError(1, args, output=error_output)
                    return ""

                config = dict(repository="example/app", application_id="com.example.app")
                with patch.object(worker, "run", side_effect=fake_run), \
                        patch.object(worker, "version_code", return_value=100011), \
                        patch.object(worker.time, "sleep", side_effect=sleeps.append):
                    with self.assertRaises(subprocess.CalledProcessError) as ctx:
                        worker.build(config, root, sha, directory, name="0.20.0", release_only=True)

                self.assertEqual(gradle_attempts, 1)
                self.assertEqual(sleeps, [])
                self.assertEqual(ctx.exception.output, error_output)
                self.assertEqual(list(directory.iterdir()), [])

    def test_run_tee_streams_combined_output_and_retries_real_subprocess(self):
        with tempfile.TemporaryDirectory() as tmp:
            counter = Path(tmp) / "count.txt"
            script = (
                "import pathlib, sys\n"
                "p = pathlib.Path(sys.argv[1])\n"
                "n = int(p.read_text()) + 1 if p.exists() else 1\n"
                "p.write_text(str(n))\n"
                "print(f'stdout-attempt-{n}', flush=True)\n"
                "if n == 1:\n"
                "    print(\"Plugin [id: 'org.gradle.kotlin.kotlin-dsl', version: '6.7.6'] \"\n"
                "          \"was not found in any of the following sources:\", file=sys.stderr, flush=True)\n"
                "    print(\"- Plugin Repositories (could not resolve plugin artifact \"\n"
                "          \"'org.gradle.kotlin.kotlin-dsl:org.gradle.kotlin.kotlin-dsl.gradle.plugin:6.7.6')\",\n"
                "          file=sys.stderr, flush=True)\n"
                "    sys.exit(2)\n"
                "print('BUILD SUCCESSFUL', flush=True)\n"
            )
            stdout = io.StringIO()
            stderr = io.StringIO()
            sleeps = []
            with patch.object(sys, "stdout", stdout), patch.object(sys, "stderr", stderr):
                output = worker.run_gradle(
                    [sys.executable, "-I", "-c", script, str(counter)],
                    backoff_seconds=(5,),
                    sleep=sleeps.append,
                )
            self.assertEqual(int(counter.read_text()), 2)
            self.assertEqual(sleeps, [5])
            self.assertIn("stdout-attempt-1", stdout.getvalue())
            self.assertIn("could not resolve plugin artifact", stdout.getvalue())
            self.assertIn("stdout-attempt-2", stdout.getvalue())
            self.assertIn("BUILD SUCCESSFUL", output)
            self.assertIn("attempt 1/3", stderr.getvalue())

    def test_android_release_workflows_enable_gradle_cache(self):
        repo_root = Path(__file__).resolve().parents[2]
        compile_text = (repo_root / ".github/workflows/android-release-compile.yml").read_text()
        setup_gradle = re.search(r"gradle/actions/setup-gradle@\S+", compile_text)
        self.assertIsNotNone(setup_gradle)
        expected_setup_gradle = setup_gradle.group(0)

        targets = (
            (".github/workflows/android-release.yml", "android-signed-release"),
            (".github/workflows/release-pr.yml", "android"),
        )
        for rel_path, job_name in targets:
            with self.subTest(workflow=rel_path, job=job_name):
                text = (repo_root / rel_path).read_text()
                self.assertNotIn("--refresh-dependencies", text)
                job = re.search(rf"(?ms)^  {job_name}:\n(.*?)(?=^  \S|\Z)", text)
                self.assertIsNotNone(job)
                steps = job.group(1).split("\n      - ")[1:]
                java_index = next(i for i, step in enumerate(steps)
                                  if "uses: actions/setup-java@" in step)
                gradle_index = next(i for i, step in enumerate(steps)
                                    if f"uses: {expected_setup_gradle}" in step)
                build_index = next(i for i, step in enumerate(steps)
                                   if "android_tag_release.py" in step)
                self.assertLess(java_index, gradle_index)
                self.assertLess(gradle_index, build_index)
                # setup-gradle manages Gradle caches; setup-java must not enable a conflicting cache.
                self.assertNotIn("\n          cache:", steps[java_index])
                self.assertIn("cache-read-only:", steps[gradle_index])


if __name__ == "__main__":
    unittest.main()
