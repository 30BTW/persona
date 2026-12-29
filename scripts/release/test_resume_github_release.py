import hashlib
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import resume_github_release as resume


class ResumeGitHubReleaseTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="release-resume-tests-")
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.commit = "a" * 40
        self.repository = "example/project"
        self.tag = "v1.2.3"

    def asset(self, name, body):
        return {"name": name, "digest": "sha256:" + hashlib.sha256(body).hexdigest(), "body": body}

    def run_with(self, assets):
        def output(command, **kwargs):
            if command[-1] == "createdAt":
                return json.dumps({"createdAt": "2026-11-11T07:49:00Z"})
            return json.dumps({"assets": [{key: value for key, value in item.items() if key != "body"}
                                         for item in assets]})

        def run(command, **kwargs):
            name = command[command.index("--pattern") + 1]
            body = next(item["body"] for item in assets if item["name"] == name)
            directory = Path(command[command.index("--dir") + 1])
            directory.joinpath(name).write_bytes(body)
            return subprocess.CompletedProcess(command, 0)

        return output, run

    def test_existing_manifest_build_and_bytes_are_reused(self):
        manifest = json.dumps({"commit": self.commit, "build": 202611110800}).encode()
        archive = b"previous signed archive"
        assets = [self.asset("ci-latest.json", manifest), self.asset("personad-darwin-arm64.gz", archive)]
        output, run = self.run_with(assets)
        resume_path = self.root / "resume.json"
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run):
            build, has_manifest, coordinated = resume.prepare(self.repository, self.tag, self.commit, resume_path, "gh")
            resume.restore(self.repository, self.tag, self.root, "gh")
        self.assertEqual(build, 202611110800)
        self.assertTrue(has_manifest)
        self.assertFalse(coordinated)
        self.assertEqual((self.root / "bin/personad-darwin-arm64.gz").read_bytes(), archive)
        self.assertEqual((self.root / "bin/ci-latest.json").read_bytes(), manifest)

    def test_missing_manifest_uses_commit_time_and_bad_digest_is_rejected(self):
        assets = [self.asset("personad-darwin-arm64.gz", b"archive")]
        output, run = self.run_with(assets)
        resume_path = self.root / "resume.json"
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run):
            build, has_manifest, coordinated = resume.prepare(self.repository, self.tag, self.commit, resume_path, "gh")
        self.assertEqual(build, 202611110749)
        self.assertFalse(has_manifest)
        self.assertFalse(coordinated)
        assets[0]["digest"] = "sha256:" + "0" * 64
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run), \
                self.assertRaisesRegex(resume.ResumeError, "digest"):
            resume.restore(self.repository, self.tag, self.root, "gh")

    def test_final_manifest_marks_release_as_already_coordinated(self):
        manifest = json.dumps({"commit": self.commit, "build": 202611110800}).encode()
        assets = [self.asset("latest.json", manifest)]
        output, run = self.run_with(assets)
        resume_path = self.root / "resume.json"
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run) as download:
            build, has_manifest, coordinated = resume.prepare(self.repository, self.tag, self.commit, resume_path, "gh")
            resume.restore(self.repository, self.tag, self.root, "gh", resume_path)
        self.assertEqual(build, 0)
        self.assertTrue(has_manifest)
        self.assertTrue(coordinated)
        download.assert_not_called()
        self.assertFalse((self.root / "bin/latest.json").exists())

    def test_windows_archives_are_not_downloaded_into_ci(self):
        archive = b"verified elsewhere"
        assets = [self.asset("persona-link-windows-amd64.exe.gz", archive)]
        output, run = self.run_with(assets)
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run) as download:
            resume.restore(self.repository, self.tag, self.root, "gh")
        download.assert_not_called()
        self.assertFalse((self.root / "bin/persona-link-windows-amd64.exe.gz").exists())

    def test_restore_enforces_commit_and_skips_when_release_became_coordinated(self):
        wrong_manifest = json.dumps({"commit": "b" * 40, "build": 202611110800}).encode()
        assets = [self.asset("ci-latest.json", wrong_manifest), self.asset("personad-darwin-arm64.gz", b"archive")]
        output, run = self.run_with(assets)
        resume_path = self.root / "resume.json"
        resume_path.write_text(json.dumps({"build": 202611110800, "has_manifest": True, "coordinated": False}))
        argv = ["resume_github_release.py", "restore", "--repository", self.repository, "--tag", self.tag,
                "--commit", self.commit, "--directory", str(self.root), "--resume", str(resume_path)]
        with patch.object(sys, "argv", argv), \
                patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run):
            with self.assertRaisesRegex(resume.ResumeError, "source commit"):
                resume.main()
        self.assertFalse((self.root / "bin/personad-darwin-arm64.gz").exists())

        coordinated_assets = [self.asset("latest.json", json.dumps({"commit": self.commit, "build": 202611110800}).encode()),
                              self.asset("personad-darwin-arm64.gz", b"archive")]
        output, run = self.run_with(coordinated_assets)
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run) as download:
            resume.restore(self.repository, self.tag, self.root, "gh", resume_path, commit=self.commit)
        download.assert_not_called()
        self.assertFalse((self.root / "bin/personad-darwin-arm64.gz").exists())

    def test_release_assets_reject_unsafe_or_glob_filenames(self):
        for bad_name in ("", ".", "..", "../escaped.gz", "sub/file.gz", "sub\\file.gz",
                         "-flag.gz", "*.gz", "file?.gz", "[a]file.gz"):
            assets = [self.asset(bad_name, b"payload")]
            output, _ = self.run_with(assets)
            with self.subTest(name=bad_name), \
                    patch.object(resume.subprocess, "check_output", side_effect=output), \
                    self.assertRaises(resume.ResumeError):
                resume.release_assets(self.repository, self.tag, "gh")

    def test_non_dict_manifest_and_resume_json_raise_resume_error(self):
        assets = [self.asset("ci-latest.json", b"[]")]
        output, run = self.run_with(assets)
        resume_path = self.root / "resume.json"
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run), \
                self.assertRaises(resume.ResumeError):
            resume.prepare(self.repository, self.tag, self.commit, resume_path, "gh")

        resume_path.write_text("[]")
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run), \
                self.assertRaises(resume.ResumeError):
            resume.restore(self.repository, self.tag, self.root, "gh", resume_path)

    def test_duplicate_release_assets_and_malformed_json_raise_resume_error(self):
        dup_assets = [
            self.asset("ci-latest.json", b'{"commit":"' + self.commit.encode() + b'","build":202611110800}'),
            self.asset("ci-latest.json", b'{"commit":"' + self.commit.encode() + b'","build":202611110801}'),
        ]
        output, _ = self.run_with(dup_assets)
        with patch.object(resume.subprocess, "check_output", side_effect=output):
            with self.assertRaisesRegex(resume.ResumeError, "duplicate"):
                resume.release_assets(self.repository, self.tag, "gh")

        # Malformed JSON from GitHub or resume file or ci-latest.json must raise ResumeError (not raw JSONDecodeError).
        with patch.object(resume.subprocess, "check_output", return_value="{broken"):
            with self.assertRaises(resume.ResumeError):
                resume.release_assets(self.repository, self.tag, "gh")

        bad_manifest = [self.asset("ci-latest.json", b"{broken")]
        output, run = self.run_with(bad_manifest)
        resume_path = self.root / "resume.json"
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run):
            with self.assertRaises(resume.ResumeError):
                resume.prepare(self.repository, self.tag, self.commit, resume_path, "gh")

        resume_path.write_text("{broken")
        with self.assertRaises(resume.ResumeError):
            resume.restore(self.repository, self.tag, self.root, "gh", resume_path)

        # Missing required plan_sha256 / build in resume.json raises ResumeError instead of KeyError.
        resume_path.write_text(json.dumps({"coordinated": False}))
        plan_path = self.root / "plan.json"
        plan_path.write_text("{}")
        with self.assertRaises(resume.ResumeError):
            resume.restore(self.repository, self.tag, self.root, "gh", resume_path, commit=self.commit, plan=plan_path)

    def test_impossible_calendar_timestamps_rejected(self):
        for bad_ts in ("2026-99-99T99:99:99Z", "2026-02-30T12:00:00Z", "2026-04-31T00:00:00Z", "2026-01-01T24:00:00Z"):
            with self.subTest(ts=bad_ts):
                with self.assertRaises(resume.ResumeError):
                    resume.release_build_timestamp(bad_ts)
        self.assertEqual(resume.release_build_timestamp("2026-11-11T08:05:59Z"), 202611110805)

    def test_prepare_and_restore_write_atomically_and_clean_up_temp_on_replace_failure(self):
        manifest = json.dumps({"commit": self.commit, "build": 202611110800}).encode()
        assets = [self.asset("ci-latest.json", manifest), self.asset("personad-darwin-arm64.gz", b"new-archive")]
        output, run = self.run_with(assets)
        resume_path = self.root / "state" / "resume.json"
        resume_path.parent.mkdir(parents=True, exist_ok=True)
        original_state = '{"build": 1}\n'
        resume_path.write_text(original_state)

        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run), \
                patch.object(resume.os, "replace", side_effect=OSError("disk full")):
            with self.assertRaisesRegex(OSError, "disk full"):
                resume.prepare(self.repository, self.tag, self.commit, resume_path, "gh")
        self.assertEqual(resume_path.read_text(), original_state)
        self.assertEqual([p.name for p in resume_path.parent.iterdir()], ["resume.json"])

        # Successful prepare creates resume with 0600 mode and no leftover temp files.
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run):
            resume.prepare(self.repository, self.tag, self.commit, resume_path, "gh")
        self.assertEqual(resume_path.stat().st_mode & 0o777, 0o600)
        self.assertEqual([p.name for p in resume_path.parent.iterdir()], ["resume.json"])

        # Failed replace during restore preserves any existing binary and leaves no temp file.
        existing = self.root / "bin" / "personad-darwin-arm64.gz"
        existing.parent.mkdir(parents=True, exist_ok=True)
        existing.write_bytes(b"old-archive")
        with patch.object(resume.subprocess, "check_output", side_effect=output), \
                patch.object(resume.subprocess, "run", side_effect=run), \
                patch.object(resume.os, "replace", side_effect=OSError("disk full")):
            with self.assertRaisesRegex(OSError, "disk full"):
                resume.restore(self.repository, self.tag, self.root, "gh", resume_path, commit=self.commit)
        self.assertEqual(existing.read_bytes(), b"old-archive")
        self.assertEqual([p.name for p in existing.parent.iterdir()], ["personad-darwin-arm64.gz"])

    def test_restore_with_plan_fails_closed_when_signed_manifest_is_removed_or_state_incomplete(self):
        manifest = json.dumps({"commit": self.commit, "build": 202611110800}).encode()
        archive = self.asset("personad-darwin-arm64.gz", b"signed-archive")
        plan_path = self.root / "plan.json"
        plan_path.write_text(json.dumps({"tag": self.tag, "build": 202611110800}))
        plan_sha = hashlib.sha256(plan_path.read_bytes()).hexdigest()
        resume_path = self.root / "resume.json"
        resume_path.write_text(json.dumps({
            "build": 202611110800,
            "has_manifest": True,
            "coordinated": False,
            "plan_sha256": plan_sha,
            "manifest_sha256": hashlib.sha256(manifest).hexdigest(),
        }))

        # ci-latest.json existed during prepare, then disappeared before restore.
        output_without_manifest, run_without_manifest = self.run_with([archive])
        with patch.object(resume.subprocess, "check_output", side_effect=output_without_manifest), \
                patch.object(resume.subprocess, "run", side_effect=run_without_manifest), \
                patch.object(resume.release_pr, "verify_plan_digest"), \
                patch.object(resume.release_pr, "load_plan", return_value={"tag": self.tag, "build": 202611110800}), \
                patch.object(resume.release_pr, "check_baseline"):
            with self.assertRaisesRegex(resume.ResumeError, "removed"):
                resume.restore(self.repository, self.tag, self.root, "gh", resume_path,
                               commit=self.commit, plan=plan_path)
        self.assertFalse((self.root / "bin/personad-darwin-arm64.gz").exists())

        # Tampered resume state missing manifest_sha256 when has_manifest is True, or non-bool has_manifest.
        for bad_state in (
            {"build": 202611110800, "has_manifest": True, "coordinated": False, "plan_sha256": plan_sha},
            {"build": 202611110800, "has_manifest": False, "coordinated": False, "plan_sha256": plan_sha,
             "manifest_sha256": "0" * 64},
            {"build": 202611110800, "coordinated": False, "plan_sha256": plan_sha},
        ):
            resume_path.write_text(json.dumps(bad_state))
            with self.subTest(bad_state=bad_state), \
                    patch.object(resume.release_pr, "verify_plan_digest"), \
                    patch.object(resume.release_pr, "load_plan", return_value={"tag": self.tag, "build": 202611110800}), \
                    patch.object(resume.release_pr, "check_baseline"):
                with self.assertRaisesRegex(resume.ResumeError, "missing required plan verification fields"):
                    resume.restore(self.repository, self.tag, self.root, "gh", resume_path,
                                   commit=self.commit, plan=plan_path)

        # When prepare recorded has_manifest=False, restoring without ci-latest.json remains valid.
        resume_path.write_text(json.dumps({
            "build": 202611110800,
            "has_manifest": False,
            "coordinated": False,
            "plan_sha256": plan_sha,
        }))
        with patch.object(resume.subprocess, "check_output", side_effect=output_without_manifest), \
                patch.object(resume.subprocess, "run", side_effect=run_without_manifest), \
                patch.object(resume.release_pr, "verify_plan_digest"), \
                patch.object(resume.release_pr, "load_plan", return_value={"tag": self.tag, "build": 202611110800}), \
                patch.object(resume.release_pr, "check_baseline"):
            resume.restore(self.repository, self.tag, self.root, "gh", resume_path,
                           commit=self.commit, plan=plan_path)
        self.assertEqual((self.root / "bin/personad-darwin-arm64.gz").read_bytes(), b"signed-archive")


if __name__ == "__main__":
    unittest.main()
