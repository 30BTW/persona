#!/usr/bin/env python3
"""Bind the required release verification check to an exact proposed merge commit."""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys

SHA = re.compile(r"[0-9a-f]{40}\Z")
REPOSITORY = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+\Z")
CHECK_NAME = "All available release-PR checks passed"


class CheckError(ValueError):
    """A safe-to-report release-check failure."""


def _load_json_pages(raw):
    """Parse one or more JSON objects emitted by `gh api --paginate`."""
    if not isinstance(raw, str):
        raise CheckError("GitHub check-run API returned non-text JSON output")
    decoder = json.JSONDecoder()
    index = 0
    length = len(raw)
    pages = []
    while index < length:
        while index < length and raw[index].isspace():
            index += 1
        if index >= length:
            break
        try:
            page, index = decoder.raw_decode(raw, index)
        except json.JSONDecodeError as error:
            raise CheckError(f"GitHub check-run API returned malformed JSON: {error}") from error
        if not isinstance(page, dict):
            raise CheckError("GitHub check-run API returned a non-object JSON payload")
        pages.append(page)
    return pages


def _positive_int(value, label):
    if type(value) is int:
        parsed = value
    elif isinstance(value, str) and re.fullmatch(r"[0-9]+", value):
        parsed = int(value)
    else:
        raise CheckError(f"{label} must be a positive integer")
    if parsed < 1:
        raise CheckError(f"{label} must be a positive integer")
    return parsed


def _run_gh_api(arguments, token, payload=None, runner=subprocess.run):
    if not token:
        raise CheckError("GitHub token is required for the release verification check")
    environment = dict(os.environ)
    environment["GH_TOKEN"] = token
    environment.pop("GITHUB_TOKEN", None)
    command = ["gh", "api", *arguments]
    if payload is not None:
        command += ["--input", "-"]
    result = runner(command, input=None if payload is None else json.dumps(payload),
                    env=environment, capture_output=True, text=True, timeout=60)
    if result.returncode:
        raise CheckError("GitHub check-run API failed: " + (result.stderr or result.stdout).strip())
    return result.stdout or ""


def gh_api(arguments, token, payload=None, runner=subprocess.run):
    raw = _run_gh_api(arguments, token, payload=payload, runner=runner)
    if not raw.strip():
        return {}
    try:
        parsed = json.loads(raw)
    except json.JSONDecodeError as error:
        raise CheckError(f"GitHub check-run API returned malformed JSON: {error}") from error
    if not isinstance(parsed, dict):
        raise CheckError("GitHub check-run API returned a non-object JSON payload")
    return parsed


def gh_api_pages(arguments, token, runner=subprocess.run):
    raw = _run_gh_api([*arguments, "--paginate"], token, runner=runner)
    pages = _load_json_pages(raw)
    if not pages:
        raise CheckError("GitHub check-run API returned an empty JSON response")
    return pages


def identity(repository, commit, pr):
    if not isinstance(repository, str) or not REPOSITORY.fullmatch(repository):
        raise CheckError("release repository must be owner/name")
    if not isinstance(commit, str) or not SHA.fullmatch(commit):
        raise CheckError("release check requires a full merge-result commit")
    if type(pr) is not int or pr < 1:
        raise CheckError("release PR number must be positive")


def external_id(pr, commit):
    return f"release-pr/{pr}/{commit}"


def pending(repository, commit, pr, token, runner=subprocess.run):
    identity(repository, commit, pr)
    external = external_id(pr, commit)
    endpoint = f"repos/{repository}/commits/{commit}/check-runs?check_name={CHECK_NAME.replace(' ', '%20')}&per_page=100"
    pages = gh_api_pages([endpoint], token, runner=runner)
    existing = []
    for page in pages:
        checks = page.get("check_runs")
        if not isinstance(checks, list) or not all(isinstance(check, dict) for check in checks):
            raise CheckError("GitHub check-run API returned an invalid check_runs list")
        for check in checks:
            if check.get("external_id") == external and check.get("head_sha") == commit:
                existing.append(check)
    if len(existing) > 1:
        raise CheckError("multiple release verification checks own this exact merge result")
    payload = {
        "name": CHECK_NAME,
        "head_sha": commit,
        "external_id": external,
        "status": "in_progress",
        "output": {"title": "Release verification is running",
                   "summary": "Every required platform must pass at this exact proposed merge result."},
    }
    if existing:
        check_id = existing[0].get("id")
        if type(check_id) is not int or check_id < 1:
            raise CheckError("GitHub returned an invalid release check-run ID")
        gh_api(["-X", "PATCH", f"repos/{repository}/check-runs/{check_id}"], token, payload, runner)
        return check_id
    created = gh_api(["-X", "POST", f"repos/{repository}/check-runs"], token, payload, runner)
    check_id = created.get("id")
    if type(check_id) is not int or check_id < 1:
        raise CheckError("GitHub did not return a release check-run ID")
    return check_id


def receipt(plan_path, run_id, artifact_id, digest):
    """Keep the large per-file digest list in the plan. Seal its exact bytes in the check."""
    try:
        raw = plan_path.read_bytes()
    except OSError as error:
        raise CheckError(f"could not read release plan: {error}") from error
    try:
        plan = json.loads(raw)
    except (UnicodeDecodeError, json.JSONDecodeError) as error:
        raise CheckError(f"release plan is not valid JSON: {error}") from error
    if not isinstance(plan, dict):
        raise CheckError("release plan must be a JSON object")
    artifacts = plan.get("artifacts")
    if not isinstance(artifacts, list) or not artifacts or not isinstance(digest, str):
        raise CheckError("a successful check requires an uploaded verified artifact")
    # Normalize the upload digest once to match the GitHub artifacts API.
    digest = digest.removeprefix("sha256:")
    if not re.fullmatch(r"[0-9a-f]{64}", digest):
        raise CheckError("a successful check requires an uploaded verified artifact")
    required_keys = ("repository", "pr", "source_commit", "merge_commit", "commit",
                     "version", "channel", "bridge", "build", "policy_sha256")
    missing = [key for key in required_keys if key not in plan]
    if missing:
        raise CheckError("release plan is missing required fields: " + ", ".join(missing))
    parsed_run_id = _positive_int(run_id, "GitHub run ID")
    parsed_artifact_id = _positive_int(artifact_id, "release artifact ID")
    result = {key: plan[key] for key in required_keys}
    result.update(run_id=parsed_run_id, artifact_id=parsed_artifact_id, digest="sha256:" + digest,
                  plan_sha256=hashlib.sha256(raw).hexdigest())
    return result


def conclude(repository, check_run_id, conclusion, token, runner=subprocess.run, evidence=None):
    if not isinstance(repository, str) or not REPOSITORY.fullmatch(repository):
        raise CheckError("release repository must be owner/name")
    if type(check_run_id) is not int or check_run_id < 1:
        raise CheckError("release check-run ID must be positive")
    if conclusion not in ("success", "failure"):
        raise CheckError("release check conclusion must be success or failure")
    if conclusion == "success" and not evidence:
        raise CheckError("cannot report success before artifact upload")
    title = "All required platforms passed" if conclusion == "success" else "Release verification failed"
    gh_api(["-X", "PATCH", f"repos/{repository}/check-runs/{check_run_id}"], token, {
        "status": "completed", "conclusion": conclusion,
        "output": {"title": title, "summary": json.dumps(evidence) if evidence else "Release verification failed."},
    }, runner)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repository", required=True)
    sub = parser.add_subparsers(dest="command", required=True)
    start = sub.add_parser("pending")
    start.add_argument("--commit", required=True)
    start.add_argument("--pr", type=int, required=True)
    finish = sub.add_parser("conclude")
    finish.add_argument("--check-run-id", type=int, required=True)
    finish.add_argument("--conclusion", choices=("success", "failure"), required=True)
    finish.add_argument("--plan", type=Path)
    finish.add_argument("--artifact-id", type=int)
    finish.add_argument("--digest")
    args = parser.parse_args(argv)
    token = os.environ.get("GH_TOKEN", "")
    if args.command == "pending":
        print(pending(args.repository, args.commit, args.pr, token))
    else:
        evidence = None
        if args.conclusion == "success":
            if not (args.plan and args.artifact_id and args.digest):
                raise CheckError("missing uploaded artifact receipt")
            evidence = receipt(args.plan, os.environ.get("GITHUB_RUN_ID", ""), args.artifact_id, args.digest)
        conclude(args.repository, args.check_run_id, args.conclusion, token, evidence=evidence)


if __name__ == "__main__":
    try:
        main()
    except (CheckError, OSError, ValueError, subprocess.SubprocessError) as error:
        print("Release check failed: " + str(error), file=sys.stderr)
        sys.exit(1)
