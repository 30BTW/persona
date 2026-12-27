#!/usr/bin/env python3
"""Maintainer-local adoption statistics for historical semantic review findings.

This script is not part of hosted CI. It summarizes how often findings from
``ma-review`` and ``pr_watch`` were resolved or followed by a later commit that
touched the same file, grouped by severity ``P0`` / ``P1`` / ``P2``.

Inputs:

* ``--input <json>`` reads a deterministic offline JSON document. The document
  is either a list of PR records or ``{"repository": "...", "prs": [...],
  "pr_numbers": [...]}``. Each PR record has ``number``, ``source``
  (``ma-review`` or ``pr_watch``), ``findings`` and optional ``commits``:

  .. code-block:: json

     {
       "repository": "example/repository",
       "pr_numbers": [12, 13],
       "prs": [
         {
           "number": 12,
           "source": "pr_watch",
           "findings": [
             {"severity": "P1", "path": "server/a.go", "line": 10,
              "reported_commit": "abc123", "reported_at": "2026-01-01T00:00:00Z",
              "resolved": false}
           ],
           "commits": [
             {"sha": "def456", "files": ["server/a.go"],
              "committed_at": "2026-01-02T00:00:00Z"}
           ]
         }
       ]
     }

  ``pr_numbers`` optionally names every collected PR, including clean PRs with
  zero findings, so overall ``pr_count`` and ``avg_p2_per_pr`` use all collected
  merged PRs as their denominator; ``finding_bearing_pr_count`` reports the
  subset with at least one finding. A finding may state an explicit resolution
  through ``resolved``, ``thread_resolved`` or ``status`` (``resolved`` /
  ``fixed`` / ``closed`` for resolved, or ``unresolved`` / ``open`` / ``pending``
  for unresolved). When no ordering metadata is given, every listed PR commit is
  a candidate; when ``reported_commit`` names a commit present in the PR commit
  list only later commits count, and ``reported_at`` / ``created_at`` compares
  commit timestamps strictly after the finding timestamp. A finding is
  considered adopted when it is explicitly resolved or a subsequent commit
  touched the same path.
* ``--repo <owner/repo> --limit <N>`` collects merged pull requests on demand
  through the local ``gh api`` CLI (paginated REST pull listing plus GraphQL
  ``reviewThreads`` for real ``isResolved`` state). It is intended for
  maintainer workstations, never CI.

Output: a text summary, or ``--json`` for the full structured report.
"""
import argparse
import json
import math
import re
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

SOURCES = ("ma-review", "pr_watch")
SEVERITIES = ("P0", "P1", "P2")
REPOSITORY = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")
RESOLVED_STATUSES = frozenset({"resolved", "fixed", "closed"})
UNRESOLVED_STATUSES = frozenset({"unresolved", "open", "pending"})
REVIEW_THREADS_QUERY = """query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 100, after: $after) {
        nodes {
          isResolved
          path
          line
          originalLine
          comments(first: 100) {
            nodes {
              body
              path
              line
              originalLine
              createdAt
              pullRequestReview { body }
            }
          }
        }
        pageInfo { hasNextPage endCursor }
      }
    }
  }
}"""


def valid_repository(value):
    if not isinstance(value, str) or not REPOSITORY.fullmatch(value):
        return False
    owner, name = value.split("/", 1)
    return owner not in (".", "..") and name not in (".", "..")


class AdoptionError(Exception):
    """Invalid input, unavailable gh or a malformed response."""


def _require(condition, message):
    if not condition:
        raise AdoptionError(message)


def _nonempty_string(value):
    return isinstance(value, str) and bool(value.strip())


def parse_time(value, label="timestamp"):
    if isinstance(value, bool):
        raise AdoptionError("%s must not be a boolean" % label)
    if isinstance(value, (int, float)):
        number = float(value)
        if not math.isfinite(number):
            raise AdoptionError("%s must be finite" % label)
        return number
    if not isinstance(value, str) or not value.strip():
        raise AdoptionError("%s must be an ISO timestamp or epoch number" % label)
    text = value.strip()
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    try:
        parsed = datetime.fromisoformat(text)
    except ValueError as error:
        raise AdoptionError("%s is not a valid timestamp: %s" % (label, error))
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=timezone.utc)
    return parsed.timestamp()


def _explicit_resolution(finding, label):
    for key in ("resolved", "thread_resolved"):
        if key in finding:
            _require(isinstance(finding[key], bool), "%s %s must be a boolean" % (label, key))
            return finding[key]
    if "status" in finding:
        status = finding["status"]
        _require(isinstance(status, str) and status.strip(), "%s status must be a non-empty string" % label)
        lowered = status.strip().lower()
        if lowered in RESOLVED_STATUSES:
            return True
        if lowered in UNRESOLVED_STATUSES:
            return False
        raise AdoptionError("%s has an unknown status: %r" % (label, status))
    return None


def _normalize_files(value, label):
    _require(isinstance(value, list), "%s files must be a list" % label)
    files = []
    for item in value:
        if isinstance(item, str) and item.strip():
            files.append(item)
        elif isinstance(item, dict):
            name = item.get("filename") or item.get("path")
            _require(_nonempty_string(name), "%s file object needs filename or path" % label)
            files.append(name)
        else:
            raise AdoptionError("%s files entries must be strings or objects" % label)
    return files


def _normalize_commit(raw, label):
    _require(isinstance(raw, dict), "%s must be an object" % label)
    sha = raw.get("sha")
    if sha is not None:
        _require(_nonempty_string(sha), "%s sha must be a non-empty string" % label)
    raw_files = raw.get("files")
    files = _normalize_files([] if raw_files is None else raw_files, label)
    when = None
    for key in ("committed_at", "committedDate", "date", "timestamp"):
        if key in raw and raw[key] is not None:
            when = parse_time(raw[key], "%s %s" % (label, key))
            break
    return {"sha": sha, "files": files, "when": when}


def _normalize_finding(raw, label):
    _require(isinstance(raw, dict), "%s must be an object" % label)
    severity = raw.get("severity")
    _require(severity in SEVERITIES, "%s severity must be P0, P1 or P2" % label)
    path = raw.get("path")
    _require(_nonempty_string(path), "%s path must be a non-empty string" % label)
    line = raw.get("line")
    if line is not None:
        _require(isinstance(line, int) and not isinstance(line, bool) and line >= 1,
                 "%s line must be a positive integer" % label)
    explicit = _explicit_resolution(raw, label)
    reported_commit = raw.get("reported_commit")
    if reported_commit is None:
        reported_commit = raw.get("head")
    if reported_commit is not None:
        _require(_nonempty_string(reported_commit), "%s reported_commit must be a non-empty string" % label)
    reported_at = raw.get("reported_at")
    if reported_at is None:
        reported_at = raw.get("created_at")
    if reported_at is not None:
        reported_at = parse_time(reported_at, "%s reported_at" % label)
    return {
        "severity": severity,
        "path": path,
        "line": line,
        "explicit": explicit,
        "reported_commit": reported_commit,
        "reported_at": reported_at,
    }


def load_input(data, source="input"):
    if isinstance(data, list):
        repository, raw_prs, raw_numbers = None, data, None
    else:
        _require(isinstance(data, dict), "%s must be a JSON object or list" % source)
        repository = data.get("repository")
        if repository is not None:
            _require(isinstance(repository, str) and bool(repository.strip()),
                     "%s repository must be a non-empty string" % source)
        raw_prs = data.get("prs")
        _require(isinstance(raw_prs, list), "%s prs must be a list" % source)
        raw_numbers = data.get("pr_numbers")
    pr_numbers = set()
    if raw_numbers is not None:
        _require(isinstance(raw_numbers, list), "%s pr_numbers must be a list" % source)
        for index, value in enumerate(raw_numbers):
            _require(isinstance(value, int) and not isinstance(value, bool) and value >= 1,
                     "%s pr_numbers[%d] must be a positive integer" % (source, index))
            _require(value not in pr_numbers,
                     "%s pr_numbers has duplicate PR %s" % (source, value))
            pr_numbers.add(value)
    prs = []
    seen = set()
    for index, raw in enumerate(raw_prs):
        label = "%s prs[%d]" % (source, index)
        _require(isinstance(raw, dict), "%s must be an object" % label)
        number = raw.get("number")
        _require(isinstance(number, int) and not isinstance(number, bool) and number >= 1,
                 "%s number must be a positive integer" % label)
        source_name = raw.get("source")
        _require(source_name in SOURCES, "%s source must be ma-review or pr_watch" % label)
        key = (number, source_name)
        _require(key not in seen, "%s duplicates PR %s source %s" % (label, number, source_name))
        seen.add(key)
        pr_numbers.add(number)
        findings = raw.get("findings")
        _require(isinstance(findings, list), "%s findings must be a list" % label)
        commits = raw.get("commits", [])
        _require(isinstance(commits, list), "%s commits must be a list" % label)
        prs.append({
            "number": number,
            "source": source_name,
            "findings": [_normalize_finding(item, "%s findings[%d]" % (label, i))
                         for i, item in enumerate(findings)],
            "commits": [_normalize_commit(item, "%s commits[%d]" % (label, i))
                        for i, item in enumerate(commits)],
        })
    return {"repository": repository, "prs": prs, "pr_numbers": sorted(pr_numbers)}


def _subsequent_commits(finding, commits):
    reported_commit = finding["reported_commit"]
    reported_at = finding["reported_at"]
    if reported_commit is not None:
        for index, commit in enumerate(commits):
            if commit["sha"] == reported_commit:
                return commits[index + 1:]
        if reported_at is not None:
            return [commit for commit in commits
                    if commit["when"] is not None and commit["when"] > reported_at]
        return []
    if reported_at is not None:
        return [commit for commit in commits
                if commit["when"] is not None and commit["when"] > reported_at]
    return list(commits)


def _empty_bucket():
    return {severity: {"total": 0, "resolved": 0, "same_file_commit": 0, "adopted": 0}
            for severity in SEVERITIES}


def _rate(count, total):
    return round(count / float(total), 6) if total else 0.0


def _stats(entry):
    total = entry["total"]
    unresolved = total - entry["adopted"]
    return {
        "total": total,
        "resolved": entry["resolved"],
        "resolved_rate": _rate(entry["resolved"], total),
        "same_file_commit": entry["same_file_commit"],
        "same_file_commit_rate": _rate(entry["same_file_commit"], total),
        "adopted": entry["adopted"],
        "adoption_rate": _rate(entry["adopted"], total),
        "unresolved": unresolved,
        "unresolved_rate": _rate(unresolved, total),
    }


def _finalize_group(bucket, pr_count, finding_bearing_pr_count):
    by_severity = {severity: _stats(bucket[severity]) for severity in SEVERITIES}
    totals = {key: sum(bucket[severity][key] for severity in SEVERITIES)
              for key in ("total", "resolved", "same_file_commit", "adopted")}
    return {
        "pr_count": pr_count,
        "finding_bearing_pr_count": finding_bearing_pr_count,
        "by_severity": by_severity,
        "total": _stats(totals),
        "avg_p2_per_pr": _rate(bucket["P2"]["total"], pr_count),
    }


def evaluate(records):
    """Compute adoption statistics for normalized PR records."""
    source_buckets = {source: _empty_bucket() for source in SOURCES}
    overall_bucket = _empty_bucket()
    source_prs = {source: set() for source in SOURCES}
    source_finding_prs = {source: set() for source in SOURCES}
    overall_prs = set(records.get("pr_numbers") or [])
    overall_finding_prs = set()
    for pr in records["prs"]:
        source = pr["source"]
        overall_prs.add(pr["number"])
        source_prs[source].add(pr["number"])
        if pr["findings"]:
            overall_finding_prs.add(pr["number"])
            source_finding_prs[source].add(pr["number"])
        for finding in pr["findings"]:
            subsequent = _subsequent_commits(finding, pr["commits"])
            same_file_commit = any(finding["path"] in commit["files"] for commit in subsequent)
            resolved = finding["explicit"] is True
            adopted = resolved or same_file_commit
            for bucket in (overall_bucket, source_buckets[source]):
                entry = bucket[finding["severity"]]
                entry["total"] += 1
                if resolved:
                    entry["resolved"] += 1
                if same_file_commit:
                    entry["same_file_commit"] += 1
                if adopted:
                    entry["adopted"] += 1
    report = {
        "repository": records.get("repository"),
        "pr_count": len(overall_prs),
        "finding_bearing_pr_count": len(overall_finding_prs),
        "by_source": {
            source: _finalize_group(
                source_buckets[source], len(source_prs[source]), len(source_finding_prs[source]))
            for source in SOURCES
        },
        "overall": _finalize_group(
            overall_bucket, len(overall_prs), len(overall_finding_prs)),
    }
    return report


def _run_gh(args, timeout=60):
    try:
        result = subprocess.run(["gh"] + list(args), capture_output=True, text=True, timeout=timeout)
    except FileNotFoundError:
        raise AdoptionError("gh CLI is not available on PATH")
    except subprocess.TimeoutExpired:
        raise AdoptionError("gh api timed out after %ss" % timeout)
    except OSError as error:
        raise AdoptionError("cannot run gh: %s" % error)
    if result.returncode:
        detail = (result.stderr or result.stdout).strip()[-600:]
        raise AdoptionError("gh %s failed (%s): %s" % (" ".join(args), result.returncode, detail))
    return result.stdout


def _parse_json_values(text):
    decoder = json.JSONDecoder()
    values = []
    index = 0
    length = len(text)
    while index < length:
        while index < length and text[index].isspace():
            index += 1
        if index >= length:
            break
        try:
            value, index = decoder.raw_decode(text, index)
        except ValueError as error:
            raise AdoptionError("gh api returned invalid JSON: %s" % error)
        values.append(value)
    return values


def _gh_api_list(endpoint, paginate=False):
    args = ["api"]
    if paginate:
        args.append("--paginate")
    args.append(endpoint)
    values = _parse_json_values(_run_gh(args))
    items = []
    for value in values:
        if isinstance(value, list):
            items.extend(value)
        elif isinstance(value, dict):
            items.append(value)
        else:
            raise AdoptionError("gh api returned a non-object response for %s" % endpoint)
    return items


def _gh_api_dict(endpoint):
    values = _parse_json_values(_run_gh(["api", endpoint]))
    _require(len(values) == 1 and isinstance(values[0], dict),
             "gh api returned an unexpected response for %s" % endpoint)
    return values[0]


def detect_source(body, context=""):
    text = "%s\n%s" % (body or "", context or "")
    if ("**Suggestion:**" in text or "Automated semantic review" in text
            or "Automated independent semantic review" in text):
        return "pr_watch"
    if re.search(r"\[(?:P[012])\]", body or "") or re.search(r"\[(?:P[012])\]", context or ""):
        return "ma-review"
    return None


def _line_hint(value):
    if isinstance(value, int) and not isinstance(value, bool) and value >= 1:
        return value
    if isinstance(value, str) and value.isdigit() and int(value) >= 1:
        return int(value)
    return None


def parse_finding_text(body, context="", path_hint=None, line_hint=None, created_at=None,
                       thread_resolved=None):
    """Extract (source, finding) pairs from a review or comment body.

    Resolution metadata (``thread_resolved``) is attached to every extracted
    finding instead of being dropped, so GraphQL review-thread state reaches
    the adoption metrics.
    """
    if not isinstance(body, str):
        return []
    source = detect_source(body, context)
    if source is None:
        return []
    parsed = []
    seen = set()

    def add(severity, path, line, summary, suggestion):
        if severity not in SEVERITIES or not _nonempty_string(path):
            return
        key = (severity, path, line, summary.strip())
        if key in seen:
            return
        seen.add(key)
        item = {
            "severity": severity,
            "path": path,
            "summary": summary.strip(),
            "suggestion": (suggestion or "").strip(),
        }
        if line is not None:
            item["line"] = line
        if created_at is not None:
            item["reported_at"] = created_at
        if thread_resolved is not None:
            item["thread_resolved"] = bool(thread_resolved)
        parsed.append((source, item))

    if source == "pr_watch":
        inline_matches = list(re.finditer(r"\*\*(P[012])\*\*\s*[—-]\s*([^\n]+)", body))
        grouped_matches = list(re.finditer(r"\*\*(P[012])\s+`([^`]+):(\d+)`\*\*\s*[—-]\s*([^\n]+)", body))
        heading_starts = sorted(match.start() for match in inline_matches + grouped_matches)

        def next_heading_start(match):
            for start in heading_starts:
                if start > match.start():
                    return start
            return len(body)

        for match in inline_matches:
            severity, summary = match.group(1), match.group(2).strip()
            tail = body[match.end():next_heading_start(match)]
            suggestion_match = re.search(r"\*\*Suggestion:\*\*\s*([^\n]+)", tail)
            suggestion = suggestion_match.group(1).strip() if suggestion_match else ""
            if path_hint:
                add(severity, path_hint, line_hint, summary, suggestion)
        for match in grouped_matches:
            severity, path, line, summary = match.group(1), match.group(2), int(match.group(3)), match.group(4)
            tail = body[match.end():next_heading_start(match)]
            suggestion_match = re.search(r"\*\*Suggestion:\*\*\s*([^\n]+)", tail)
            suggestion = suggestion_match.group(1).strip() if suggestion_match else ""
            add(severity, path, line, summary, suggestion)
    else:
        matches = list(re.finditer(r"(?:^|\n)\s*(?:[-*]\s*)?\[(P[012])\]\s*([^\n]+)", body))
        for index, match in enumerate(matches):
            severity, summary = match.group(1), match.group(2).strip()
            path, line = path_hint, line_hint
            if not path:
                end = matches[index + 1].start() if index + 1 < len(matches) else len(body)
                segment = body[match.start():end]
                location = re.search(r"`([^`\s]+):(\d+)`", segment) or re.search(
                    r"([A-Za-z0-9_./-]+\.[A-Za-z0-9]+):(\d+)", segment)
                if location:
                    path, line = location.group(1), int(location.group(2))
            add(severity, path, line, summary, "")
    return parsed


def _comment_date(raw):
    value = (raw.get("created_at") or raw.get("submitted_at")
             or raw.get("createdAt") or raw.get("submittedAt"))
    if value is None:
        return None
    return value


def _gh_graphql(query, variables):
    args = ["api", "graphql", "-f", "query=" + query]
    for key, value in variables.items():
        if value is None:
            continue
        if key == "number":
            args += ["-F", "%s=%s" % (key, value)]
        else:
            args += ["-f", "%s=%s" % (key, value)]
    values = _parse_json_values(_run_gh(args))
    _require(len(values) == 1 and isinstance(values[0], dict),
             "gh api graphql returned an unexpected response")
    payload = values[0]
    if payload.get("errors"):
        raise AdoptionError("gh api graphql returned errors: %s" % str(payload["errors"])[:300])
    return payload


def _fetch_review_threads(repo, number):
    owner, name = repo.split("/", 1)
    threads = []
    after = None
    while True:
        variables = {"owner": owner, "name": name, "number": number}
        if after is not None:
            variables["after"] = after
        payload = _gh_graphql(REVIEW_THREADS_QUERY, variables)
        try:
            connection = payload["data"]["repository"]["pullRequest"]["reviewThreads"]
        except (KeyError, TypeError):
            raise AdoptionError("gh api graphql response is missing reviewThreads")
        nodes = connection.get("nodes")
        _require(isinstance(nodes, list), "gh api graphql reviewThreads nodes must be a list")
        threads.extend(node for node in nodes if isinstance(node, dict))
        page_info = connection.get("pageInfo") if isinstance(connection.get("pageInfo"), dict) else {}
        if not page_info.get("hasNextPage"):
            break
        after = page_info.get("endCursor")
        _require(_nonempty_string(after), "gh api graphql reviewThreads pagination is missing endCursor")
    return threads


def collect_repository(repo, limit):
    _require(valid_repository(repo), "repository must be owner/name without . or .. segments")
    _require(isinstance(limit, int) and not isinstance(limit, bool) and 1 <= limit <= 100,
             "limit must be an integer between 1 and 100")
    merged = []
    seen_merged = set()
    page = 1
    while len(merged) < limit:
        endpoint = ("repos/%s/pulls?state=closed&sort=updated&direction=desc&per_page=%d&page=%d"
                    % (repo, limit, page))
        pulls = _gh_api_list(endpoint)
        if not pulls:
            break
        for pull in pulls:
            if isinstance(pull, dict) and pull.get("merged_at") and len(merged) < limit:
                number = pull.get("number")
                if not isinstance(number, int) or isinstance(number, bool) or number < 1:
                    raise AdoptionError("gh api returned a pull request without a valid number")
                if number in seen_merged:
                    continue
                seen_merged.add(number)
                merged.append(pull)
        if len(pulls) < limit:
            break
        page += 1
        _require(page <= 1000, "pulls pagination exceeded 1000 pages")
    records = []
    for pull in merged:
        number = pull["number"]
        threads = _fetch_review_threads(repo, number)
        reviews = _gh_api_list(
            "repos/%s/pulls/%d/reviews?per_page=100" % (repo, number), paginate=True)
        issue_comments = _gh_api_list(
            "repos/%s/issues/%d/comments?per_page=100" % (repo, number), paginate=True)
        pull_commits = _gh_api_list(
            "repos/%s/pulls/%d/commits?per_page=100" % (repo, number), paginate=True)
        commits = []
        for raw_commit in pull_commits:
            if not isinstance(raw_commit, dict):
                continue
            sha = raw_commit.get("sha")
            if not _nonempty_string(sha):
                continue
            detail = _gh_api_dict("repos/%s/commits/%s" % (repo, sha))
            files = []
            for entry in detail.get("files") or []:
                if isinstance(entry, dict) and _nonempty_string(entry.get("filename")):
                    files.append(entry["filename"])
            commit_info = raw_commit.get("commit") if isinstance(raw_commit.get("commit"), dict) else {}
            committer = commit_info.get("committer") if isinstance(commit_info.get("committer"), dict) else {}
            author = commit_info.get("author") if isinstance(commit_info.get("author"), dict) else {}
            commit_date = committer.get("date") or author.get("date")
            commits.append({"sha": sha, "files": files, "committed_at": commit_date})
        findings_by_source = {source: [] for source in SOURCES}
        sources_seen = set()
        seen = {}

        def add_items(pairs):
            for source, finding in pairs:
                key = (source, finding["severity"], finding["path"], finding.get("line"),
                       finding["summary"])
                existing = seen.get(key)
                if existing is not None:
                    if finding.get("thread_resolved") is True:
                        existing["thread_resolved"] = True
                    elif finding.get("thread_resolved") is False and "thread_resolved" not in existing:
                        existing["thread_resolved"] = False
                    if finding.get("suggestion") and not existing.get("suggestion"):
                        existing["suggestion"] = finding["suggestion"]
                    continue
                seen[key] = finding
                findings_by_source[source].append(finding)

        for thread in threads:
            resolved = thread.get("isResolved")
            thread_resolved = resolved if isinstance(resolved, bool) else None
            thread_path = thread.get("path") if _nonempty_string(thread.get("path")) else None
            thread_line = _line_hint(thread.get("line") or thread.get("originalLine"))
            comments = thread.get("comments") if isinstance(thread.get("comments"), dict) else {}
            nodes = comments.get("nodes") if isinstance(comments.get("nodes"), list) else []
            for comment in nodes:
                if not isinstance(comment, dict):
                    continue
                review = comment.get("pullRequestReview")
                context = review.get("body") if isinstance(review, dict) and isinstance(
                    review.get("body"), str) else ""
                body = comment.get("body") if isinstance(comment.get("body"), str) else ""
                detected = detect_source(body, context)
                if detected:
                    sources_seen.add(detected)
                path_hint = comment.get("path") if _nonempty_string(comment.get("path")) else thread_path
                line_hint = _line_hint(comment.get("line") or comment.get("originalLine")) or thread_line
                add_items(parse_finding_text(
                    body, context=context, path_hint=path_hint, line_hint=line_hint,
                    created_at=_comment_date(comment), thread_resolved=thread_resolved))
        for review in reviews:
            if not isinstance(review, dict):
                continue
            body = review.get("body") if isinstance(review.get("body"), str) else ""
            detected = detect_source(body, body)
            if detected:
                sources_seen.add(detected)
            add_items(parse_finding_text(
                body, context=body, created_at=_comment_date(review)))
        for comment in issue_comments:
            if not isinstance(comment, dict):
                continue
            body = comment.get("body") if isinstance(comment.get("body"), str) else ""
            detected = detect_source(body, body)
            if detected:
                sources_seen.add(detected)
            add_items(parse_finding_text(
                body, context=body, created_at=_comment_date(comment)))
        for source in SOURCES:
            if findings_by_source[source] or source in sources_seen:
                records.append({
                    "number": number,
                    "source": source,
                    "findings": findings_by_source[source],
                    "commits": commits,
                })
    return {"repository": repo, "prs": records, "pr_numbers": [pull.get("number") for pull in merged]}


def summarize_text(report):
    lines = ["repository=%s prs=%d finding_bearing_prs=%d" % (
        report.get("repository") or "<none>", report["pr_count"],
        report.get("finding_bearing_pr_count", 0))]
    groups = [("overall", report["overall"])] + [
        (source, report["by_source"][source]) for source in SOURCES]
    for name, group in groups:
        lines.append("[%s] prs=%d finding_bearing_prs=%d avg_p2_per_pr=%.6f" % (
            name, group["pr_count"], group["finding_bearing_pr_count"],
            group["avg_p2_per_pr"]))
        for severity in SEVERITIES:
            stats = group["by_severity"][severity]
            lines.append(
                "  %s total=%d resolved=%d (%.6f) same_file_commit=%d (%.6f) "
                "adopted=%d (%.6f) unresolved=%d (%.6f)" % (
                    severity, stats["total"], stats["resolved"], stats["resolved_rate"],
                    stats["same_file_commit"], stats["same_file_commit_rate"],
                    stats["adopted"], stats["adoption_rate"],
                    stats["unresolved"], stats["unresolved_rate"]))
        total = group["total"]
        lines.append(
            "  ALL total=%d resolved=%d (%.6f) same_file_commit=%d (%.6f) "
            "adopted=%d (%.6f) unresolved=%d (%.6f)" % (
                total["total"], total["resolved"], total["resolved_rate"],
                total["same_file_commit"], total["same_file_commit_rate"],
                total["adopted"], total["adoption_rate"],
                total["unresolved"], total["unresolved_rate"]))
    return "\n".join(lines)


def build_parser():
    parser = argparse.ArgumentParser(
        description="Summarize historical semantic review finding adoption by severity and source.")
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument("--input", help="offline JSON input file, or - for stdin")
    group.add_argument("--repo", help="owner/repo for on-demand local gh api collection")
    parser.add_argument("--limit", type=int, default=20,
                        help="maximum merged pull requests to collect with --repo (1..100)")
    parser.add_argument("--json", action="store_true", dest="json_output",
                        help="print the structured JSON report")
    return parser


def main(argv=None):
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        if args.input is not None:
            if args.input == "-":
                text = sys.stdin.read()
            else:
                path = Path(args.input)
                _require(path.is_file(), "input file not found: %s" % args.input)
                text = path.read_text(encoding="utf-8")
            try:
                data = json.loads(text)
            except ValueError as error:
                raise AdoptionError("input is not valid JSON: %s" % error)
            records = load_input(data, args.input)
        else:
            records = load_input(collect_repository(args.repo, args.limit), "gh api")
        report = evaluate(records)
    except AdoptionError as error:
        print("review_fix_adoption: %s" % error, file=sys.stderr)
        return 2
    if args.json_output:
        print(json.dumps(report, indent=2, sort_keys=True))
    else:
        print(summarize_text(report))
    return 0


if __name__ == "__main__":
    sys.exit(main())
