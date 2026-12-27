"""Exact merge-result release check lifecycle."""
from __future__ import annotations

import json
from pathlib import Path
import subprocess
import sys
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import release_merge_check as subject


class ReleaseMergeCheckTests(unittest.TestCase):
    def test_pending_creates_the_exact_merge_check_with_repo_scoped_arguments(self):
        calls = []
        def run(command, **kwargs):
            calls.append((command, kwargs))
            if len(calls) == 1:
                return subprocess.CompletedProcess(command, 0, '{"check_runs":[]}', "")
            return subprocess.CompletedProcess(command, 0, '{"id":42}', "")
        with patch.dict(subject.os.environ, {}, clear=True):
            result = subject.pending("nwverse/persona", "a" * 40, 123, "token", runner=run)
        self.assertEqual(result, 42)
        command, kwargs = calls[1]
        self.assertEqual(command, ["gh", "api", "-X", "POST", "repos/nwverse/persona/check-runs", "--input", "-"])
        payload = json.loads(kwargs["input"])
        self.assertEqual(payload["head_sha"], "a" * 40)
        self.assertEqual(payload["external_id"], "release-pr/123/" + "a" * 40)
        self.assertEqual(payload["status"], "in_progress")
        self.assertNotIn("--repo", command)
        self.assertNotIn("token", command)

    def test_pending_updates_the_same_external_id_instead_of_duplicating_it(self):
        existing = {"check_runs": [{"id": 42, "head_sha": "a" * 40, "external_id": "release-pr/123/" + "a" * 40}]}
        calls = []
        def run(command, **kwargs):
            calls.append(command)
            if len(calls) == 1:
                return subprocess.CompletedProcess(command, 0, json.dumps(existing), "")
            return subprocess.CompletedProcess(command, 0, '{}', "")
        result = subject.pending("nwverse/persona", "a" * 40, 123, "token", runner=run)
        self.assertEqual(result, 42)
        self.assertEqual(calls[1], ["gh", "api", "-X", "PATCH", "repos/nwverse/persona/check-runs/42", "--input", "-"])

    def test_conclusion_is_explicit_and_never_inferred_from_skipped_jobs(self):
        calls = []
        def run(command, **kwargs):
            calls.append((command, kwargs))
            return subprocess.CompletedProcess(command, 0, '{}', "")
        subject.conclude("nwverse/persona", 42, "failure", "token", runner=run)
        payload = json.loads(calls[0][1]["input"])
        self.assertEqual(payload["conclusion"], "failure")
        self.assertEqual(payload["status"], "completed")
        with self.assertRaisesRegex(subject.CheckError, "upload"):
            subject.conclude("nwverse/persona", 42, "success", "token", runner=run)
        self.assertEqual(len(calls), 1)
        with self.assertRaises(subject.CheckError):
            subject.conclude("nwverse/persona", 42, "skipped", "token", runner=run)

    def test_invalid_identity_or_api_failure_cannot_write_a_check(self):
        for repository, commit, pr in (("bad", "a" * 40, 1), ("nwverse/persona", "short", 1),
                                       ("nwverse/persona", "a" * 40, 0)):
            with self.subTest(repository=repository, commit=commit, pr=pr):
                with self.assertRaises(subject.CheckError):
                    subject.pending(repository, commit, pr, "token", runner=lambda *args, **kwargs: self.fail("API called"))
        failed = subprocess.CompletedProcess([], 1, "", "denied")
        with self.assertRaisesRegex(subject.CheckError, "denied"):
            subject.pending("nwverse/persona", "a" * 40, 1, "token",
                            runner=lambda *args, **kwargs: failed)
        with self.assertRaises(subject.CheckError):
            subject.pending("nwverse/persona", "a" * 40, 1, "", runner=lambda *args, **kwargs: self.fail("API called"))

    def test_pending_paginates_check_runs_and_validates_existing_id_and_json(self):
        ext_id = "release-pr/123/" + "a" * 40
        page1 = json.dumps({"check_runs": [{"id": 10, "head_sha": "a" * 40, "external_id": "other"}]})
        page2 = json.dumps({"check_runs": [{"id": 77, "head_sha": "a" * 40, "external_id": ext_id}]})
        calls = []

        def run(command, **kwargs):
            calls.append(command)
            if len(calls) == 1:
                return subprocess.CompletedProcess(command, 0, page1 + "\n" + page2, "")
            return subprocess.CompletedProcess(command, 0, "{}", "")

        result = subject.pending("nwverse/persona", "a" * 40, 123, "token", runner=run)
        self.assertEqual(result, 77)
        self.assertIn("--paginate", calls[0])
        self.assertEqual(calls[1], ["gh", "api", "-X", "PATCH", "repos/nwverse/persona/check-runs/77", "--input", "-"])

        # Duplicate check-runs across separate pages must fail closed.
        dup_pages = page2 + "\n" + json.dumps({"check_runs": [{"id": 88, "head_sha": "a" * 40, "external_id": ext_id}]})
        with self.assertRaisesRegex(subject.CheckError, "multiple"):
            subject.pending("nwverse/persona", "a" * 40, 123, "token",
                            runner=lambda cmd, **kw: subprocess.CompletedProcess(cmd, 0, dup_pages, ""))

        # Invalid existing check-run id (bool, 0, missing) must fail with CheckError instead of patching bad id.
        for bad_id in (True, 0, -1, "42", None):
            bad_page = json.dumps({"check_runs": [{"id": bad_id, "head_sha": "a" * 40, "external_id": ext_id}]})
            with self.subTest(bad_id=bad_id), self.assertRaises(subject.CheckError):
                subject.pending("nwverse/persona", "a" * 40, 123, "token",
                                runner=lambda cmd, **kw: subprocess.CompletedProcess(cmd, 0, bad_page, ""))

        # Malformed or non-object JSON from gh api must raise CheckError.
        for bad_stdout in ("", "not-json", "[]", "{}", '{"check_runs": "oops"}'):
            with self.subTest(bad_stdout=bad_stdout), self.assertRaises(subject.CheckError):
                subject.pending("nwverse/persona", "a" * 40, 123, "token",
                                runner=lambda cmd, **kw: subprocess.CompletedProcess(cmd, 0, bad_stdout, ""))

    def test_receipt_rejects_invalid_ids_digests_and_malformed_plans(self):
        import tempfile
        valid_plan = {
            "repository": "nwverse/persona", "pr": 7, "source_commit": "a" * 40, "merge_commit": "b" * 40,
            "commit": "c" * 40, "version": "0.9.2", "channel": "release", "bridge": "none",
            "build": 202612151000, "policy_sha256": "e" * 64, "artifacts": [{"name": "latest.json"}],
        }
        with tempfile.TemporaryDirectory() as tmp:
            plan_path = Path(tmp) / "plan.json"
            plan_path.write_text(json.dumps(valid_plan), encoding="utf-8")

            # Valid numeric string run_id (as from GITHUB_RUN_ID) and sha256:-prefixed digest succeed.
            good = subject.receipt(plan_path, "121", 901, "sha256:" + "d" * 64)
            self.assertEqual(good["run_id"], 121)
            self.assertEqual(good["artifact_id"], 901)
            self.assertEqual(good["digest"], "sha256:" + "d" * 64)

            for bad_run_id in (True, False, 0, -1, "0", "", "abc"):
                with self.subTest(bad_run_id=bad_run_id), self.assertRaises(subject.CheckError):
                    subject.receipt(plan_path, bad_run_id, 901, "d" * 64)

            for bad_artifact_id in (True, False, 0, -5, "0", "", "xyz"):
                with self.subTest(bad_artifact_id=bad_artifact_id), self.assertRaises(subject.CheckError):
                    subject.receipt(plan_path, 121, bad_artifact_id, "d" * 64)

            for bad_digest in (None, 123, "sha256:nothex", ""):
                with self.subTest(bad_digest=bad_digest), self.assertRaises(subject.CheckError):
                    subject.receipt(plan_path, 121, 901, bad_digest)

            # Malformed plan JSON or missing required fields must raise CheckError.
            plan_path.write_text("{bad json", encoding="utf-8")
            with self.assertRaises(subject.CheckError):
                subject.receipt(plan_path, 121, 901, "d" * 64)

            plan_path.write_text(json.dumps({"artifacts": "not-a-list"}), encoding="utf-8")
            with self.assertRaises(subject.CheckError):
                subject.receipt(plan_path, 121, 901, "d" * 64)

            incomplete = dict(valid_plan)
            del incomplete["policy_sha256"]
            plan_path.write_text(json.dumps(incomplete), encoding="utf-8")
            with self.assertRaises(subject.CheckError):
                subject.receipt(plan_path, 121, 901, "d" * 64)


if __name__ == "__main__":
    unittest.main()
