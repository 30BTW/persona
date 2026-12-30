#!/usr/bin/env python3
"""Resident, multi-repository semantic PR review and exact-head merging.

This is maintainer infrastructure, not a Persona hub service. A fresh config is
review-only. GitHub writes and merging require explicit local opt-in.
"""
import argparse
import fcntl
import hashlib
import json
import math
import os
import queue
from concurrent.futures import ThreadPoolExecutor
import sys
import tempfile
import threading
import time
import traceback
from contextlib import contextmanager
from pathlib import Path

# python -I removes the script's directory from sys.path. These modules are the
# trusted sibling implementation, not imports from an untrusted PR checkout.
sys.path.insert(0, str(Path(__file__).resolve().parent))
from pr_watch_common import WatchError, atomic_json, bounded, checked, fingerprint, gh_json, pr_snapshot, repository, run, SHA, temporary_verification_env
from pr_watch_merge import linked_issue, merge as generic_merge
import pr_watch_merge
import pr_watch_common
import pr_watch_repair
import pr_watch_recovery
from pr_watch_review import FINDING_CATEGORIES, MANUAL_REPAIR_CATEGORIES, MAX_P2_FINDINGS, REVIEW_GUIDE_POLICY_VERSION, review as semantic_review
import pr_watch_human
from pr_watch_local_gate import require_local_gate, LocalGateError
from pr_watch_verify import verify

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402

FORMAT_VERSION = 1
VERIFICATION_POLICY_VERSION = 3
REVIEW_POLICY_VERSION = 3
# Blocking-policy version 2: P0 and P1 semantic findings block; P2 remains a
# published note. Records and credentials from the earlier P0-only policy have
# no version marker or an older one and must be reviewed again.
BLOCKING_POLICY_VERSION = 2
BLOCKING_SEVERITIES = ("P0", "P1")
REPAIR_LIMIT = 3
INFRASTRUCTURE_ATTEMPT_LIMIT = 3
# `gh pr list` returns the newest PRs first and pages through `--limit` itself,
# so the bound must exceed the open PRs or the oldest are never polled (#14864).
DISCOVERY_LIMIT = 2000
MERGE_VERIFY_INFRA_EXIT = 2
MERGE_VERIFY_REFUSAL_EXIT = 3
MERGE_VERIFY_INFRA_WINDOW_SECONDS = 3600
MERGE_VERIFY_INFRA_MAX_NOTICES = 2
REVIEW_GUIDE_TERMINAL_OUTCOMES = (
    "merged", "continuation", "repair_exhausted", "repair_published",
    "repair_comment_pending", "stale_closed", "stale_close_pending",
    "human_changes_requested", "human_commented",
)
HUMAN_DISABLED_PRESERVED_OUTCOMES = (
    "merged", "continuation", "repair_exhausted", "repair_published",
    "repair_comment_pending", "stale_closed", "stale_close_pending",
)
PENDING_PUBLICATION_FIELDS = (
    "pending_findings", "pending_publication_head", "pending_publication_base",
    "pending_publication_attempts", "pending_publication_retry_after",
)
PENDING_NOTICE_FIELDS = (
    "pending_notice_kind", "pending_notice_body", "pending_notice_base",
    "pending_notice_attempts", "pending_notice_retry_after", "pending_notice_failure",
)


def semantic_review_fingerprint(repo, number, head, findings):
    """Versioned fingerprint binding a semantic verdict to the guide loader and blocking policy."""
    return fingerprint(repo, number, head,
                       "semantic-guide-v%d-blocking-v%d" % (
                           REVIEW_GUIDE_POLICY_VERSION, BLOCKING_POLICY_VERSION), findings)


def semantic_credential(head, base, semantic, findings, review_fingerprint=None):
    """Structured credential stored next to semantic evidence for strict verification."""
    payload = json.dumps([BLOCKING_POLICY_VERSION, REVIEW_GUIDE_POLICY_VERSION, semantic,
                          head, base, findings, review_fingerprint],
                         ensure_ascii=False, sort_keys=True, separators=(",", ":"))
    digest = hashlib.sha256(payload.encode("utf-8")).hexdigest()
    return {"blocking_policy": BLOCKING_POLICY_VERSION,
            "guide_policy": REVIEW_GUIDE_POLICY_VERSION, "semantic": semantic,
            "head": head, "base": base, "digest": digest}


def guide_evidence_current(item):
    """True only when the semantic result itself carries matching guide and blocking-policy credentials."""
    if not isinstance(item, dict):
        return False
    credential = item.get("semantic_credential")
    if not isinstance(credential, dict):
        return False
    if credential.get("blocking_policy") != BLOCKING_POLICY_VERSION:
        return False
    if credential.get("guide_policy") != REVIEW_GUIDE_POLICY_VERSION:
        return False
    if item.get("blocking_policy") != BLOCKING_POLICY_VERSION:
        return False
    if item.get("review_guide_policy") != REVIEW_GUIDE_POLICY_VERSION:
        return False
    expected = semantic_credential(item.get("head"), item.get("base"), item.get("semantic"),
                                   item.get("findings") or [], item.get("review_fingerprint"))
    return credential == expected


def human_approval_current(item):
    """True only for a semantic pass backed by a real exact-head APPROVED human review."""
    if not isinstance(item, dict) or item.get("semantic") != "passed":
        return False
    if item.get("semantic_source") != "human":
        return False
    review = item.get("human_review")
    if not isinstance(review, dict) or review.get("state") != pr_watch_human.APPROVED:
        return False
    head = item.get("head")
    if not isinstance(head, str) or not SHA.fullmatch(head):
        return False
    if review.get("commit_id") != head:
        return False
    review_id = review.get("id")
    if not isinstance(review_id, int) or isinstance(review_id, bool) or review_id < 1:
        return False
    if not isinstance(review.get("login"), str) or not review["login"].strip():
        return False
    # An old watcher's automatic review fingerprint cannot masquerade as a human approval.
    if item.get("review_fingerprint") is not None:
        return False
    return True


def has_inherited_human_source(item):
    """True for an automatic review result carrying stale human-source markers."""
    if not isinstance(item, dict):
        return False
    if item.get("semantic_source") != "human" and item.get("human_review") is None:
        return False
    if human_approval_current(item):
        return False
    return item.get("semantic") == "findings" or item.get("review_fingerprint") is not None


def clear_inherited_human_source(item):
    """Remove inherited human markers while keeping automatic findings and repairs."""
    if not has_inherited_human_source(item):
        return False
    item.pop("semantic_source", None)
    item.pop("human_review", None)
    return True


def exact_evidence_key(repo, number, base, head):
    return repo + "#" + str(number) + "@" + str(base) + ".." + str(head)


DEADLINE_FIELDS = ("retry_after", "merge_retry_after", "pending_publication_retry_after",
                   "pending_notice_retry_after")
UNRESOLVED_BY_HEAD_FIELD = "unresolved_blocking_by_head"
STATE_CORRUPTION_FIELD = "state_corruption"
FINDING_SEVERITIES = ("P0", "P1", "P2")


def valid_finding(finding, severities=FINDING_SEVERITIES):
    """A finding must carry safe, hashable anchor fields and review text."""
    if not isinstance(finding, dict):
        return False
    path = finding.get("path")
    if not isinstance(path, str) or not path.strip():
        return False
    line = finding.get("line")
    if isinstance(line, bool) or not isinstance(line, int) or line < 1:
        return False
    if finding.get("severity") not in severities:
        return False
    if "category" in finding and finding.get("category") not in FINDING_CATEGORIES:
        return False
    if not isinstance(finding.get("summary"), str):
        return False
    if not isinstance(finding.get("suggestion"), str):
        return False
    return True


def _finite_number(value):
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    try:
        number = float(value)
    except (OverflowError, ValueError):
        return None
    return number if math.isfinite(number) else None


def valid_retry_deadline(value):
    number = _finite_number(value)
    return number is not None and number > 0


def stored_deadline(value):
    number = _finite_number(value)
    if number is None or number < 0:
        return None
    return value


def latest_deadline(*values):
    valid = [value for value in values if valid_retry_deadline(value)]
    return max(valid, key=float) if valid else None


def merge_retry_deadline(item):
    """Largest valid positive retry/merge deadline for a non-blocked merge failure.

    Records written by older versions may carry unequal retry_after and
    merge_retry_after values; both the read-state sync and the State.put write
    normalization converge on the later valid finite deadline (never a bool).
    """
    if not isinstance(item, dict):
        return None
    if item.get("outcome") != "merge_failed":
        return None
    if item.get("blocking") or item.get("merge_verify_blocked"):
        return None
    return latest_deadline(item.get("retry_after"), item.get("merge_retry_after"))


def normalize_deadline_fields(item, coalesce=False):
    """Coerce every persisted deadline to a finite non-negative number (never bool)."""
    if not isinstance(item, dict):
        return False
    changed = False
    for field in DEADLINE_FIELDS:
        if field not in item or item[field] is None:
            continue
        if stored_deadline(item[field]) is None:
            fallback = stored_deadline(item.get("retry_after")) if field != "retry_after" else None
            item[field] = fallback if valid_retry_deadline(fallback) else 0
            changed = True
    if coalesce:
        deadline = merge_retry_deadline(item)
        if deadline is not None:
            if item.get("retry_after") != deadline:
                item["retry_after"] = deadline
                changed = True
            if item.get("merge_retry_after") != deadline:
                item["merge_retry_after"] = deadline
                changed = True
    return changed


def needs_deadline_normalization(item):
    if not isinstance(item, dict):
        return False
    probe = dict(item)
    return normalize_deadline_fields(probe)


def merge_evidence_ready(item, repo, number, pr, respect_human_reviews=True):
    """True only for exact-head/base valid semantic evidence with completed verification."""
    if not isinstance(item, dict):
        return False
    head, base = pr.get("headRefOid"), pr.get("baseRefOid")
    if not isinstance(head, str) or not isinstance(base, str):
        return False
    if item.get("head") != head or item.get("base") != base:
        return False
    if item.get("evidence_key") != exact_evidence_key(repo, number, base, head):
        return False
    if item.get("format") != FORMAT_VERSION:
        return False
    if item.get("semantic") != "passed":
        return False
    if item.get("outcome") in REVIEW_GUIDE_TERMINAL_OUTCOMES:
        return False
    human_exempt = False
    if item.get("semantic_source") == "human":
        if not respect_human_reviews or not human_approval_current(item):
            return False
        human_exempt = True
    elif not guide_evidence_current(item):
        return False
    if not human_exempt:
        if blocking_findings(item.get("findings", [])):
            return False
        pending = pending_publication(item)
        if pending and pending.get("head") == head and blocking_findings(pending["findings"]):
            return False
        if unresolved_blocking_findings_for_head(item, head):
            return False
    if item.get("verification") not in ("passed", "base_failure"):
        return False
    if item.get("verification_policy") != VERIFICATION_POLICY_VERSION:
        return False
    return True


def pending_publication(item):
    """Return the findings publication task separately from any semantic verdict."""
    if not isinstance(item, dict):
        return None
    explicit = item.get("pending_findings")
    if isinstance(explicit, list) and explicit and all(isinstance(finding, dict) for finding in explicit):
        attempts = item.get("pending_publication_attempts", 0)
        retry_after = stored_deadline(item.get("pending_publication_retry_after"))
        if retry_after is None:
            retry_after = stored_deadline(item.get("retry_after"))
        if retry_after is None:
            retry_after = 0
        return {"findings": list(explicit),
                "head": item.get("pending_publication_head") or item.get("head"),
                "base": item.get("pending_publication_base") or item.get("base"),
                "attempts": attempts if isinstance(attempts, int) and not isinstance(attempts, bool) and attempts >= 0 else 0,
                "retry_after": retry_after}
    findings = item.get("findings")
    if (isinstance(findings, list) and findings and not item.get("review_posted")
            and item.get("semantic") in ("passed", "findings")
            and all(isinstance(finding, dict) for finding in findings)):
        attempts = item.get("publication_attempts", 0)
        retry_after = stored_deadline(item.get("retry_after"))
        return {"findings": list(findings),
                "head": item.get("head"), "base": item.get("base"),
                "attempts": attempts if isinstance(attempts, int) and not isinstance(attempts, bool) and attempts >= 0 else 0,
                "retry_after": retry_after if retry_after is not None else 0}
    return None


def detach_pending_publication(item):
    """Move an unpublished finding task out of the verdict fields before invalidation."""
    pending = pending_publication(item)
    if not pending:
        return None
    item["pending_findings"] = list(pending["findings"])
    item["pending_publication_head"] = pending["head"]
    item["pending_publication_base"] = pending["base"]
    item["pending_publication_attempts"] = pending["attempts"]
    item["pending_publication_retry_after"] = pending["retry_after"]
    return pending


def pending_finding_publication_due(item):
    """True when an unpublished real finding has reached its retry time."""
    pending = pending_publication(item)
    if not pending:
        return False
    retry_after = pending["retry_after"]
    if not valid_retry_deadline(retry_after):
        return True
    return retry_after <= time.time()


def pending_notice_publication_due(item):
    """True when a failed merge refusal notice has reached its independent retry time."""
    if not isinstance(item, dict):
        return False
    body = item.get("pending_notice_body")
    if not isinstance(body, str) or not body:
        return False
    retry_after = stored_deadline(item.get("pending_notice_retry_after"))
    if not valid_retry_deadline(retry_after):
        return True
    return retry_after <= time.time()


def has_cached_human_evidence(item):
    """True when the record carries a cached human review decision."""
    if not isinstance(item, dict):
        return False
    if item.get("semantic_source") == "human" or item.get("human_review") is not None:
        return True
    return item.get("outcome") in ("human_changes_requested", "human_commented")


def stale_review_guide_evidence(item, respect_human_reviews=True):
    """True when a semantic pass is not bound to the trusted guide and blocking policy or a human credential."""
    if not isinstance(item, dict):
        return False
    if not respect_human_reviews and has_cached_human_evidence(item):
        return item.get("outcome") not in HUMAN_DISABLED_PRESERVED_OUTCOMES
    if item.get("semantic") != "passed":
        return False
    if item.get("semantic_source") == "human":
        return not human_approval_current(item)
    if item.get("outcome") in REVIEW_GUIDE_TERMINAL_OUTCOMES:
        return False
    return not guide_evidence_current(item)


def invalidate_stale_review_evidence(item, respect_human_reviews=True):
    """Clear old watcher semantic pass evidence while keeping gates, pending publication and refusal state."""
    if not stale_review_guide_evidence(item, respect_human_reviews=respect_human_reviews):
        return False
    sync_unresolved_bindings(item)
    pending = detach_pending_publication(item)
    sync_unresolved_bindings(item)
    merge_retry_after = latest_deadline(
        item.get("merge_retry_after"),
        item.get("retry_after") if item.get("outcome") == "merge_failed" else None)
    merge_failure = item.get("merge_failure")
    if not merge_failure and item.get("outcome") == "merge_failed":
        merge_failure = item.get("failure")
    for field in ("semantic", "findings", "review_fingerprint", "review_posted",
                  "published_findings", "published_fingerprint", "success_posted",
                  "review_attempts", "publication_attempts", "review_guide_policy",
                  "blocking_policy", "semantic_credential", "semantic_source", "human_review"):
        item.pop(field, None)
    if merge_failure:
        item["merge_failure"] = merge_failure
    item["outcome"] = "retry"
    item["retry_after"] = 0
    item["retry_reason"] = "semantic_review"
    item["review_attempts"] = 0
    item["publication_attempts"] = 0
    if pending:
        # The pending publication task, its retry budget and its backoff window
        # are independent of the invalidated semantic verdict.
        item["findings"] = list(pending["findings"])
        item["review_posted"] = False
        item["publication_attempts"] = pending["attempts"]
        if valid_retry_deadline(pending["retry_after"]):
            item["retry_after"] = pending["retry_after"]
    item.pop("merge_retry_after", None)
    if merge_retry_after is not None:
        item["merge_retry_after"] = merge_retry_after
    normalize_deadline_fields(item)
    sync_unresolved_bindings(item)
    return True


class MergeVerifyRefusalError(WatchError):
    """Pre-merge build/test/typecheck verification refused the PR on this exact head+base."""


class MergeVerifyInfraError(WatchError):
    """Pre-merge verification or merge-pr.sh hit a timeout or infrastructure error (exit 2)."""


def blocking_findings(findings):
    """P0 and P1 are semantic merge gates; P2 remains a published note."""
    if not isinstance(findings, (list, tuple)):
        return []
    return [finding for finding in findings
            if valid_finding(finding, BLOCKING_SEVERITIES)]


def finding_category(finding):
    """The explicit trusted action category, or None for legacy findings.

    Persisted findings written before categories existed carry no category;
    callers that route work must treat that absence fail-closed instead of
    inferring a local ``code`` repair category.
    """
    if isinstance(finding, dict):
        category = finding.get("category")
        if isinstance(category, str) and category in FINDING_CATEGORIES:
            return category
    return None


def manual_repair_blocking_findings(findings):
    """P1 findings that stop for author or maintainer resolution, never auto-repair.

    Only an explicit local ``code`` or ``test`` category may enter bounded
    automatic repair. Legacy P1 findings without a category fail closed to
    manual resolution so an architecture, admission or product defect is never
    repaired by default.
    """
    manual = []
    for finding in blocking_findings(findings):
        if finding.get("severity") != "P1":
            continue
        category = finding_category(finding)
        if category is None or category in MANUAL_REPAIR_CATEGORIES:
            manual.append(finding)
    return manual


def published_manual_blocking(item, head=None, evidence_key=None):
    """True for a published blocking verdict that is parked on manual P1s."""
    if not isinstance(item, dict):
        return False
    if head is not None and item.get("head") != head:
        return False
    if evidence_key is not None and item.get("evidence_key") != evidence_key:
        return False
    return (item.get("outcome") == "findings"
            and item.get("semantic") == "findings"
            and bool(item.get("review_posted"))
            and bool(manual_repair_blocking_findings(item.get("findings", []))))


def finding_anchor(finding):
    """Where a finding points, independent of a reviewer's wording."""
    return (finding.get("path"), finding.get("line"), finding.get("severity"))


def _manual_parking_category(finding):
    """Explicit manual-parking category, or None for repairable/legacy findings."""
    category = finding_category(finding)
    return category if category in MANUAL_REPAIR_CATEGORIES else None


def _legacy_manual_p1(finding):
    """A legacy P1 without a category must stop for manual resolution (#40472)."""
    return finding_category(finding) is None and finding.get("severity") == "P1"


def _merge_finding_collision(first, second):
    """Conservatively merge two findings sharing an anchor without mutating either.

    Explicit manual-parking categories win in the deterministic order
    ``architecture`` > ``admission`` > ``product``. A legacy uncategorized P1
    also stays manual: a ``code`` or ``test`` duplicate can never rewrite it
    into an auto-repairable finding. The first finding's order and text are
    preserved, matching the #11738 re-review dedupe contract.
    """
    merged = dict(first)
    first_manual = _manual_parking_category(first)
    second_manual = _manual_parking_category(second)
    for category in MANUAL_REPAIR_CATEGORIES:
        if category in (first_manual, second_manual):
            merged["category"] = category
            return merged
    if _legacy_manual_p1(first) or _legacy_manual_p1(second):
        merged.pop("category", None)
        return merged
    return merged


def merge_finding_lists(first, second):
    """Preserve order and deduplicate findings by anchor, never losing manual parking."""
    result = []
    by_anchor = {}
    items = []
    for collection in (first, second):
        if isinstance(collection, (list, tuple)):
            items.extend(collection)
    for finding in items:
        if not valid_finding(finding):
            continue
        anchor = finding_anchor(finding)
        if anchor in by_anchor:
            index = by_anchor[anchor]
            result[index] = _merge_finding_collision(result[index], finding)
            continue
        by_anchor[anchor] = len(result)
        result.append(finding)
    return result


def _clean_unresolved_by_head(item):
    """Type-check the head ledger entry by entry; keep only valid blocking findings."""
    raw = item.get(UNRESOLVED_BY_HEAD_FIELD)
    if not isinstance(raw, dict):
        return {}
    clean = {}
    for head, entries in raw.items():
        if not isinstance(head, str) or not head:
            continue
        if not isinstance(entries, (list, tuple)):
            continue
        kept = [finding for finding in entries
                if valid_finding(finding, BLOCKING_SEVERITIES)]
        if kept:
            clean[head] = merge_finding_lists(kept, [])
    return clean


def _unresolved_by_head(item):
    return _clean_unresolved_by_head(item)


def unresolved_ledger_corrupt(item):
    """True when the persisted unresolved ledger has entries that cannot be parsed safely."""
    if not isinstance(item, dict):
        return False
    raw = item.get(UNRESOLVED_BY_HEAD_FIELD)
    if raw is not None:
        if not isinstance(raw, dict):
            return True
        for head, entries in raw.items():
            if not isinstance(head, str) or not head:
                return True
            if not isinstance(entries, (list, tuple)):
                return True
            if any(not valid_finding(finding, BLOCKING_SEVERITIES) for finding in entries):
                return True
    active = item.get("unresolved_blocking_findings")
    if active is not None:
        if not isinstance(active, (list, tuple)):
            return True
        if any(not valid_finding(finding, BLOCKING_SEVERITIES) for finding in active):
            return True
    return False


def sanitize_unresolved_ledger(item):
    """Drop malformed ledger entries while preserving valid findings and flagging corruption."""
    if not isinstance(item, dict):
        return False
    corrupted = unresolved_ledger_corrupt(item)
    raw = item.get(UNRESOLVED_BY_HEAD_FIELD)
    clean = _clean_unresolved_by_head(item)
    if raw is not None:
        if clean:
            item[UNRESOLVED_BY_HEAD_FIELD] = clean
        else:
            item[UNRESOLVED_BY_HEAD_FIELD] = {}
    active = item.get("unresolved_blocking_findings")
    if "unresolved_blocking_findings" in item and active is not None:
        if not isinstance(active, (list, tuple)):
            item.pop("unresolved_blocking_findings", None)
        else:
            kept = [finding for finding in active
                    if valid_finding(finding, BLOCKING_SEVERITIES)]
            if kept:
                item["unresolved_blocking_findings"] = merge_finding_lists(kept, [])
            else:
                item.pop("unresolved_blocking_findings", None)
    if corrupted:
        item[STATE_CORRUPTION_FIELD] = True
    return corrupted


def unresolved_blocking_findings_for_head(item, head=None):
    """Blocking findings recorded for one exact head, never another head's."""
    if not isinstance(item, dict):
        return []
    target = head if isinstance(head, str) and head else item.get("head")
    by_head = _unresolved_by_head(item)
    if isinstance(target, str) and target in by_head:
        return blocking_findings(by_head[target] or [])
    if isinstance(target, str) and item.get("head") == target:
        return blocking_findings(item.get("unresolved_blocking_findings") or [])
    return []


def active_unresolved_blocking(item, head, respect_human_reviews):
    """Same-head unresolved blocking findings, exempted only by a valid human approval."""
    if (respect_human_reviews and isinstance(item, dict)
            and item.get("semantic_source") == "human"
            and human_approval_current(item)):
        return []
    return unresolved_blocking_findings_for_head(item, head)


def record_unresolved_blocking(item, head, findings):
    """Merge blocking findings into the head-bound unresolved record (never deleting)."""
    if not isinstance(item, dict) or not isinstance(head, str) or not head:
        return
    blocking = blocking_findings(findings)
    if not blocking:
        return
    by_head = _unresolved_by_head(item)
    current_head = item.get("head")
    active = item.get("unresolved_blocking_findings")
    if isinstance(active, list) and isinstance(current_head, str) and current_head:
        by_head[current_head] = merge_finding_lists(by_head.get(current_head) or [], active)
    by_head[head] = merge_finding_lists(by_head.get(head) or [], blocking)
    item[UNRESOLVED_BY_HEAD_FIELD] = by_head
    if current_head == head:
        item["unresolved_blocking_findings"] = by_head[head]


def sync_unresolved_bindings(item):
    """Record persisted findings/pending P0/P1 per head and align the active view."""
    if not isinstance(item, dict):
        return False
    before_by_head = item.get(UNRESOLVED_BY_HEAD_FIELD)
    before_active = item.get("unresolved_blocking_findings")
    before_corruption = item.get(STATE_CORRUPTION_FIELD)
    sanitize_unresolved_ledger(item)
    current_head = item.get("head")
    by_head = _unresolved_by_head(item)
    active = item.get("unresolved_blocking_findings")
    if isinstance(active, list) and isinstance(current_head, str) and current_head:
        by_head[current_head] = merge_finding_lists(by_head.get(current_head) or [], active)
        item[UNRESOLVED_BY_HEAD_FIELD] = by_head
    findings = item.get("findings")
    if (isinstance(findings, list) and isinstance(current_head, str)
            and item.get("semantic") in ("passed", "findings")):
        record_unresolved_blocking(item, current_head, findings)
    pending = pending_publication(item)
    if pending:
        record_unresolved_blocking(item, pending.get("head"), pending["findings"])
    by_head = _unresolved_by_head(item)
    active = blocking_findings(by_head.get(current_head) or []) if isinstance(current_head, str) else []
    if active:
        item["unresolved_blocking_findings"] = active
    else:
        item.pop("unresolved_blocking_findings", None)
    return (before_by_head != item.get(UNRESOLVED_BY_HEAD_FIELD)
            or before_active != item.get("unresolved_blocking_findings")
            or before_corruption != item.get(STATE_CORRUPTION_FIELD))


def load_config(path):
    try:
        raw = json.loads(Path(path).read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise WatchError("cannot read config: %s" % exc)
    if not isinstance(raw, dict) or not isinstance(raw.get("repositories"), list):
        raise WatchError("config needs a repositories array")
    seen = set()
    repos = []
    for item in raw["repositories"]:
        if not isinstance(item, dict):
            raise WatchError("repository config must be an object")
        repo = repository(item.get("name"))
        if repo in seen:
            raise WatchError("duplicate repository: " + repo)
        seen.add(repo)
        root = item.get("checkout")
        if not isinstance(root, str) or not Path(root).is_absolute():
            raise WatchError("checkout must be an absolute local path")
        base = item.get("base", "main")
        if not isinstance(base, str) or not base or base.startswith("-") or any(c in base for c in " ~^:?*[\\"):
            raise WatchError("invalid base branch")
        if not isinstance(item.get("verify"), dict):
            raise WatchError("verify config must be an object")
        if item.get("merge", False) is not True and item.get("merge", False) is not False:
            raise WatchError("merge must be a boolean")
        if item.get("close_stale", False) is not True and item.get("close_stale", False) is not False:
            raise WatchError("close_stale must be a boolean")
        if item.get("respect_human_reviews", False) is not True and item.get("respect_human_reviews", False) is not False:
            raise WatchError("respect_human_reviews must be a boolean")
        # Every repository here states its own contribution rules. One that has no issue-link workflow opts this gate
        # out instead of the watcher failing every PR it can never merge.
        if item.get("require_issue_link", True) is not True and item.get("require_issue_link", True) is not False:
            raise WatchError("require_issue_link must be a boolean")
        repos.append({"name": repo, "checkout": str(Path(root).expanduser()), "base": base,
                      "verify": item["verify"], "merge": item.get("merge", False),
                      "close_stale": item.get("close_stale", False),
                      "respect_human_reviews": item.get("respect_human_reviews", False),
                      "require_issue_link": item.get("require_issue_link", True),
                      "privacy": item.get("privacy"), "notify_command": item.get("notify_command")})
    reviewer = raw.get("reviewer", {})
    if not isinstance(reviewer, dict):
        raise WatchError("reviewer config must be an object")
    reviewer = dict(reviewer)
    reviewer.setdefault("timeout_seconds", 3600)
    reviewer.setdefault("repair_timeout_seconds", 3600)
    concurrency = reviewer.pop("concurrency", 16)
    webhook = raw.get("webhook", {})
    if not isinstance(webhook, dict):
        raise WatchError("webhook config must be an object")
    # The human-review opt-in only adds an alternative semantic-evidence source
    # behind an off-by-default switch; it never weakens a verification or merge
    # gate, so toggling it must not invalidate existing exact-head evidence.
    # require_issue_link likewise decides a merge-time gate only: the review and
    # verification evidence of an unchanged head stays valid when it is set.
    repository_policy = [{key: value for key, value in item.items()
                          if key not in ("reviewer", "respect_human_reviews", "require_issue_link")}
                         for item in raw["repositories"]]
    return {"repositories": repos, "reviewer": reviewer, "reviewer_concurrency": concurrency, "webhook": webhook,
            "repository_policy": repository_policy,
            "poll_seconds": int(raw.get("poll_seconds", 60)), "workers": int(raw.get("workers", 2)),
            "state": raw.get("state", str(Path(path).parent / "state.json"))}


def _base_from_evidence_key(evidence_key, repo, number):
    if not isinstance(evidence_key, str):
        return None
    prefix = repo + "#" + str(number) + "@"
    if not evidence_key.startswith(prefix):
        return None
    rest = evidence_key[len(prefix):]
    if ".." not in rest:
        return None
    base, _, _ = rest.partition("..")
    return base or None


class State:
    def __init__(self, path):
        self.path = Path(path)
        self.lock = threading.RLock()
        if self.path.exists():
            try:
                self.data = json.loads(self.path.read_text(encoding="utf-8"))
            except (OSError, json.JSONDecodeError) as exc:
                raise WatchError("cannot read watcher state: %s" % exc)
        else:
            self.data = {}
        if not isinstance(self.data, dict):
            raise WatchError("watcher state must be an object")
        if self.data.get("version") not in (None, FORMAT_VERSION):
            raise WatchError("unsupported watcher state version")
        self.data["version"] = FORMAT_VERSION
        self.data.setdefault("prs", {})

    def get(self, repo, number):
        with self.lock:
            item = self.data["prs"].get(repo + "#" + str(number), {})
            if isinstance(item, dict):
                changed = normalize_deadline_fields(item)
                changed = sync_unresolved_bindings(item) or changed
                if changed:
                    atomic_json(self.path, self.data)
            return json.loads(json.dumps(item))

    def annotate(self, repo, number, **fields):
        """Persist lifecycle metadata without invalidating exact-head evidence."""
        key = repo + "#" + str(number)
        with self.lock:
            item = self.data["prs"].setdefault(key, {})
            if "head" in fields and fields["head"] is not None and fields["head"] != item.get("head"):
                new_head = fields.pop("head")
                return self.put(repo, number, new_head, **fields)
            sync_unresolved_bindings(item)
            if (("semantic" in fields and fields["semantic"] is None)
                    or "findings" in fields):
                detach_pending_publication(item)
            fields = dict(fields)
            for field in DEADLINE_FIELDS:
                if field in fields and fields[field] is not None and stored_deadline(fields[field]) is None:
                    fallback = stored_deadline(item.get("retry_after")) if field != "retry_after" else None
                    fields[field] = fallback if valid_retry_deadline(fallback) else 0
            if "semantic" in fields and fields["semantic"] is None:
                item.pop("semantic_credential", None)
                item.pop("review_guide_policy", None)
                item.pop("blocking_policy", None)
            item.update(fields)
            if "retry_after" in fields and "merge_retry_after" not in fields:
                retry_value = fields["retry_after"]
                if not valid_retry_deadline(retry_value):
                    item.pop("merge_retry_after", None)
            normalize_deadline_fields(item)
            sync_unresolved_bindings(item)
            item["updated_at"] = int(time.time())
            atomic_json(self.path, self.data)
            return dict(item)

    def put(self, repo, number, head, **fields):
        key = repo + "#" + str(number)
        with self.lock:
            item = self.data["prs"].setdefault(key, {})
            fields = dict(fields)
            for field in DEADLINE_FIELDS:
                if field in fields and fields[field] is not None and stored_deadline(fields[field]) is None:
                    fallback = stored_deadline(item.get("retry_after")) if field != "retry_after" else None
                    fields[field] = fallback if valid_retry_deadline(fallback) else 0
            normalize_deadline_fields(item)
            sync_unresolved_bindings(item)
            old_head = item.get("head")
            old_key = item.get("evidence_key")
            prospective_key = fields.get("evidence_key")
            prospective_key_changed = bool(prospective_key) and old_key != prospective_key
            if (head != old_head or prospective_key_changed
                    or ("semantic" in fields and fields["semantic"] is None)
                    or "findings" in fields):
                detach_pending_publication(item)
            evidence_key = fields.get("evidence_key")
            old_key = item.get("evidence_key")
            new_base = fields.get("base") or _base_from_evidence_key(evidence_key, repo, number)
            old_base = item.get("base") or _base_from_evidence_key(old_key, repo, number)
            same_head = item.get("head") == head
            first_key_bind = (
                same_head and not old_key
                and isinstance(old_base, str) and bool(old_base)
                and isinstance(new_base, str) and bool(new_base)
                and old_base == new_base
            )
            key_changed = bool(evidence_key) and old_key != evidence_key
            if not same_head or (key_changed and not first_key_bind):
                preserved = {}
                for field in PENDING_PUBLICATION_FIELDS + (UNRESOLVED_BY_HEAD_FIELD,):
                    if field in item:
                        preserved[field] = item[field]
                # Repair rounds are a PR-level budget across successive heads;
                # rebinding the record to a new head or human verdict must not
                # silently reset it.
                if "repair_rounds" in item:
                    preserved["repair_rounds"] = item["repair_rounds"]
                if same_head:
                    # Head-level refusal/backoff follows the PR across a base-only
                    # advance; verifier pauses are bound to the old head/base and
                    # are dropped below. Merge counters are per head.
                    for field in ("merge_attempts", "merge_infra_attempts"):
                        if field in item:
                            preserved[field] = item[field]
                    generic_lock = bool(item.get("blocking")) and not item.get("merge_verify_blocked")
                    if generic_lock:
                        for field in ("blocking", "failure", "failure_posted"):
                            if field in item:
                                preserved[field] = item[field]
                    merge_retry_after = merge_retry_deadline(item)
                    if merge_retry_after is None:
                        merge_retry_after = item.get("merge_retry_after")
                    if merge_retry_after is not None:
                        preserved["merge_retry_after"] = merge_retry_after
                        preserved["retry_after"] = merge_retry_after
                        if not generic_lock:
                            for field in ("failure", "failure_posted"):
                                if field in item:
                                    preserved[field] = item[field]
                    verifier_pause_released = bool(item.get("merge_verify_blocked")) and old_base != new_base
                    if item.get("merge_failure") is not None and not verifier_pause_released:
                        preserved["merge_failure"] = item["merge_failure"]
                item.clear()
                item["head"] = head
                item.update(preserved)
            # Omitted fields retain prior evidence; these fields use None as removal.
            for field in ("failure", "repair_exhausted", "published_failure",
                          "semantic_source", "human_review", "semantic", "findings",
                          "review_fingerprint", "published_findings", "published_fingerprint",
                          "review_guide_policy", "blocking_policy", "merge_retry_after",
                          "semantic_credential", "merge_failure",
                          "unresolved_blocking_findings") + PENDING_PUBLICATION_FIELDS + PENDING_NOTICE_FIELDS:
                if field in fields and fields[field] is None:
                    fields.pop(field, None)
                    item.pop(field, None)
            item.update(fields)
            normalize_deadline_fields(item, coalesce=True)
            # Strong invariant: no valid semantic result may retain a guide-policy
            # or blocking-policy marker or credential unless the credential itself
            # matches the result.
            if not item.get("semantic") or not guide_evidence_current(item):
                item.pop("review_guide_policy", None)
                item.pop("blocking_policy", None)
                item.pop("semantic_credential", None)
            sync_unresolved_bindings(item)
            item["updated_at"] = int(time.time())
            atomic_json(self.path, self.data)
            return dict(item)


def public_base_evidence(evidence):
    """Keep failure identity and reason, never local paths or raw command output."""
    if not isinstance(evidence, dict):
        return str(evidence)
    def clean(item):
        if isinstance(item, dict):
            return {key: clean(value) for key, value in item.items()
                    if key in ("reproduced", "reason", "packages", "tests", "lanes")}
        if isinstance(item, list):
            return [clean(value) for value in item]
        return str(item)
    return json.dumps(clean(evidence), ensure_ascii=False)


class Watcher:
    def __init__(self, config, dry_run=False, verbose=True, allow_config_migration=False):
        self.config = config
        self.allow_config_migration = allow_config_migration
        self.repositories = {item["name"]: item for item in config["repositories"]}
        self.dry_run = dry_run
        self.verbose = verbose
        self.state = State(config["state"])
        self.tasks = queue.PriorityQueue()
        self.queue_sequence = 0
        self.pending = {}
        self.active = {}
        self.wake = threading.Event()
        self.fatal = None
        self.queue_lock = threading.Lock()
        self.git_lock = threading.Lock()
        self.finish_lock = threading.Lock()
        self.merge_locks = {}
        self.merge_locks_guard = threading.Lock()
        self.log_lock = threading.Lock()
        self.stopping = threading.Event()
        self.wake = threading.Event()
        self.instance = None
        self.events = None
        self.workers = []
        self.review_executor = None
        self.review_executor_lock = threading.Lock()
        self.gh_login = None
        self.gh_login_lock = threading.Lock()

    def log(self, message):
        if not self.verbose:
            return
        with self.log_lock:
            print(time.strftime("%Y-%m-%d %H:%M:%S ") + message, flush=True)

    def single_instance(self):
        # Record this configuration's SHA. An old numeric-only state is not
        # silently reused after a repository mapping or gate changes.
        digest = fingerprint("configuration", 0, "0" * 40, "config", self.config)
        marker = Path(self.config["state"]).with_suffix(".config")
        marker.parent.mkdir(parents=True, exist_ok=True)
        previous = self.state.data.get("config_fingerprint")
        if previous is None and not self.state.data.get("prs"):
            previous = digest
        elif previous is None and marker.exists():
            previous = marker.read_text(encoding="utf-8").strip()
        elif previous is None and not self.allow_config_migration:
            raise WatchError("existing watcher state has no configuration fingerprint; use --migrate-config while the service is stopped")
        if previous != digest and not self.allow_config_migration:
            raise WatchError("watcher configuration changed; use a fresh state file or --migrate-config while the service is stopped")
        path = Path(self.config["state"]).with_suffix(".lock")
        path.parent.mkdir(parents=True, exist_ok=True)
        self.instance = path.open("a+")
        try:
            fcntl.flock(self.instance.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise WatchError("another watcher instance already holds the service lock")
        marker.write_text(digest + "\n", encoding="utf-8")
        self.migrate_policy(digest, allow_config_migration=self.allow_config_migration)
        with self.state.lock:
            for lease in self.state.data.get("worktree_leases", {}).values():
                # A newly acquired single-instance lock proves the previous
                # process no longer owns active leases; heartbeat governs age.
                lease["active"] = False
            atomic_json(self.state.path, self.state.data)

    def human_reviews_allowed(self, repo):
        """Whether the configured repository accepts cached exact-head human review evidence."""
        if repo not in self.repositories:
            return True
        return bool(self.repositories[repo].get("respect_human_reviews", False))

    def migrate_policy(self, digest, allow_config_migration=False):
        """Apply reviewed policy changes without silently changing repository mappings."""
        if allow_config_migration and not self.allow_config_migration:
            raise WatchError("configuration migration requires the explicit offline command")
        migration = "review-policy-v2:" + digest
        guide_migration = "review-guide-policy-v%d:%s" % (REVIEW_GUIDE_POLICY_VERSION, digest)
        blocking_migration = "review-blocking-policy-v%d:%s" % (BLOCKING_POLICY_VERSION, digest)
        policy_fingerprint = fingerprint("repository-policy", 0, "0" * 40, "config", self.config.get("repository_policy", self.config["repositories"]))
        with self.state.lock:
            stale_guide = any(
                stale_review_guide_evidence(item, respect_human_reviews=self.human_reviews_allowed(pr_key.rpartition("#")[0]))
                for pr_key, item in self.state.data["prs"].items())
            inherited_human = any(has_inherited_human_source(item)
                                  for item in self.state.data["prs"].values())
            invalid_deadlines = any(needs_deadline_normalization(item)
                                    for item in self.state.data["prs"].values())
            corrupt_ledgers = any(unresolved_ledger_corrupt(item)
                                  for item in self.state.data["prs"].values())
            if (not stale_guide and not inherited_human and not invalid_deadlines
                    and not corrupt_ledgers
                    and self.state.data.get("policy_migration") == migration
                    and self.state.data.get("review_guide_policy_migration") == guide_migration
                    and self.state.data.get("blocking_policy_migration") == blocking_migration
                    and self.state.data.get("repository_policy") == policy_fingerprint):
                return
            policy_changed = self.state.data.get("repository_policy") not in (None, policy_fingerprint)
            for pr_key, item in self.state.data["prs"].items():
                sanitize_unresolved_ledger(item)
                normalize_deadline_fields(item, coalesce=True)
                clear_inherited_human_source(item)
                sync_unresolved_bindings(item)
                # A repository mapping change never reopens terminal work.
                # In particular, a fork's continuation belongs to its original
                # PR and must not be created a second time by a migration.
                if policy_changed and item.get("outcome") not in ("merged", "continuation"):
                    pending_before_policy = pending_publication(item)
                    if pending_before_policy:
                        detach_pending_publication(item)
                    for field in ("semantic", "verification", "verification_policy", "checks", "review_posted", "success_posted",
                                  "review_fingerprint", "published_fingerprint", "published_findings",
                                  "review_guide_policy", "blocking_policy", "semantic_credential",
                                  "findings"):
                        item.pop(field, None)
                    item["outcome"] = "retry"
                    item["retry_after"] = 0
                    if pending_before_policy:
                        item["findings"] = list(pending_before_policy["findings"])
                        item["review_posted"] = False
                        item["publication_attempts"] = pending_before_policy["attempts"]
                        if valid_retry_deadline(pending_before_policy["retry_after"]):
                            item["retry_after"] = pending_before_policy["retry_after"]
                if item.get("head") and not item.get("base"):
                    evidence_key = item.get("evidence_key", "")
                    if "@" in evidence_key and ".." in evidence_key.split("@", 1)[1]:
                        item["base"] = evidence_key.split("@", 1)[1].split("..", 1)[0]
                    elif item.get("outcome") not in ("merged", "continuation"):
                        item["outcome"] = "retry"
                        item["retry_after"] = 0
                        item.pop("semantic", None)
                        item.pop("verification", None)
                        item.pop("review_posted", None)
                        item.pop("review_guide_policy", None)
                        item.pop("blocking_policy", None)
                        item.pop("semantic_credential", None)
                if item.get("outcome") in ("merged", "continuation"):
                    continue
                if (not item.get("evidence_key") and item.get("head") and item.get("base")
                        and "#" in pr_key):
                    repo_name, _, number_text = pr_key.rpartition("#")
                    if repo_name and number_text.isdigit():
                        item["evidence_key"] = "%s#%s@%s..%s" % (
                            repo_name, number_text, item["base"], item["head"])
                if (item.get("outcome") == "merge_failed" and item.get("failure")
                        and not item.get("merge_failure")):
                    item["merge_failure"] = item["failure"]
                allow_human = self.human_reviews_allowed(pr_key.rpartition("#")[0])
                needs_old_policy = item.get("review_policy", 1) < REVIEW_POLICY_VERSION
                needs_guide_policy = (item.get("review_guide_policy", 0) < REVIEW_GUIDE_POLICY_VERSION
                                      or stale_review_guide_evidence(item, respect_human_reviews=allow_human))
                needs_blocking_policy = (item.get("semantic") == "passed"
                                         and item.get("blocking_policy", 0) < BLOCKING_POLICY_VERSION
                                         and not human_approval_current(item))
                if not needs_old_policy and not needs_guide_policy and not needs_blocking_policy:
                    continue
                if needs_old_policy:
                    item["review_policy"] = REVIEW_POLICY_VERSION
                    item["policy_migration"] = migration
                    item.setdefault("success_posted", bool(item.get("review_posted") and item.get("semantic") == "passed"
                                                           and item.get("format") == FORMAT_VERSION
                                                           and item.get("outcome") in ("passed", "passed_with_base_failures", "merged")))
                    if item.get("repair_exhausted") and not item.get("failure"):
                        item["failure"] = "The previous repair budget was exhausted without a recorded diagnostic; the new three-round budget permits one more attempt."
                    if item.get("outcome") == "repair_exhausted" and not item.get("failure_posted"):
                        item["failure_posted"] = False
                    if item.get("outcome") == "findings":
                        item["published_findings"] = list(item.get("findings", []))
                        item["review_posted"] = bool(item.get("review_posted"))
                    if item.get("outcome") == "failed" and item.get("semantic") == "passed":
                        item["outcome"] = "retry"
                        item["retry_after"] = 0
                        item["retry_reason"] = "failed_verification"
                        item["review_attempts"] = 0
                        item["repair_attempts"] = 0
                    if item.get("outcome") in ("reviewing", "repairing", "base_updated", "repair_published"):
                        item["outcome"] = "retry"
                        item["retry_after"] = 0
                    elif item.get("outcome") == "findings" and blocking_findings(item.get("findings", [])):
                        item["outcome"] = "retry"
                        item["retry_after"] = 0
                    elif item.get("outcome") == "findings":
                        item["semantic"] = "passed"
                        item.pop("review_guide_policy", None)
                        item.pop("blocking_policy", None)
                        item.pop("semantic_credential", None)
                        item.pop("human_review", None)
                        item.pop("semantic_source", None)
                        item["outcome"] = "retry"
                        item["retry_after"] = 0
                    if item.get("repair_rounds", 0) < REPAIR_LIMIT:
                        item.pop("repair_exhausted", None)
                        if item.get("outcome") == "repair_exhausted":
                            item["outcome"] = "repair_comment_pending"
                            item["retry_after"] = 0
                if needs_guide_policy or needs_blocking_policy:
                    invalidate_stale_review_evidence(item, respect_human_reviews=allow_human)
                sync_unresolved_bindings(item)
            self.state.data["policy_migration"] = migration
            self.state.data["review_guide_policy_migration"] = guide_migration
            self.state.data["blocking_policy_migration"] = blocking_migration
            self.state.data["repository_policy"] = policy_fingerprint
            self.state.data["config_fingerprint"] = digest
            atomic_json(self.state.path, self.state.data)

    def discover(self):
        try:
            for repo, config in self.repositories.items():
                raw = gh_json(["pr", "list", "--repo", repo, "--state", "open", "--json",
                               "number,headRefOid,isDraft,baseRefName,mergeable", "--limit", str(DISCOVERY_LIMIT)])
                if not isinstance(raw, list):
                    raise WatchError("PR discovery did not return an array")
                if len(raw) >= DISCOVERY_LIMIT:
                    self.log("%s: discovery reached its bound of %d open PRs; older PRs are not polled"
                             % (repo, DISCOVERY_LIMIT))
                live_base = None
                live_base_checked = False
                for item in raw:
                    if not isinstance(item, dict) or not isinstance(item.get("number"), int):
                        raise WatchError("invalid PR discovery entry")
                    if item.get("isDraft") or item.get("baseRefName") != config["base"]:
                        continue
                    if not isinstance(item.get("headRefOid"), str) or not SHA.fullmatch(item["headRefOid"]):
                        raise WatchError("PR discovery entry has no valid head SHA")
                    old = self.state.get(repo, item["number"])
                    if (not live_base_checked and old.get("head") == item["headRefOid"]
                            and old.get("outcome") == "merge_failed" and old.get("merge_verify_blocked")):
                        live_base_checked = True
                        live_base = self.live_base_sha(config)
                    if self.unchanged_head_complete_or_waiting(repo, item["number"], item["headRefOid"],
                                                               current_base=live_base):
                        continue
                    self.enqueue(repo, item["number"], item["headRefOid"], "poll")
        except WatchError as error:
            # A transient discovery outage must not tear down active reviewers.
            # Keep their exact-head work alive and retry at the normal poll.
            self.log("discovery failed; retaining workers for the next poll: " + str(error))

    def queue_priority(self, repo, number, sha):
        """Prioritize only a migration that process() will actually attempt."""
        old = self.state.get(repo, number)
        evidence_key = repo + "#" + str(number) + "@" + str(old.get("base", "")) + ".." + sha
        if (old.get("head") == sha and old.get("evidence_key") == evidence_key
                and old.get("retry_after", 0) <= time.time()
                and old.get("format") == FORMAT_VERSION
                and stale_review_guide_evidence(old, respect_human_reviews=self.human_reviews_allowed(repo))):
            return 0
        if (old.get("head") == sha and old.get("evidence_key") == evidence_key
                and old.get("retry_after", 0) <= time.time()
                and old.get("outcome") != "merge_failed"
                and old.get("format") == FORMAT_VERSION
                and old.get("verification_policy") != VERIFICATION_POLICY_VERSION
                and old.get("verification") not in ("passed", "base_failure")
                and not old.get("repair_exhausted")
                and old.get("outcome") not in ("merged", "continuation", "findings")):
            return 0
        return 1

    def live_base_sha(self, config):
        """Resolve the current remote base tip SHA for base-move checks, or None if unavailable."""
        try:
            res = run(["git", "ls-remote", "origin", "refs/heads/" + config["base"]],
                      cwd=config["checkout"], timeout=30)
        except WatchError:
            return None
        if res.returncode != 0:
            return None
        for line in res.stdout.splitlines():
            parts = line.split()
            if parts and SHA.fullmatch(parts[0]):
                return parts[0]
        return None

    def unchanged_head_complete_or_waiting(self, repo, number, sha, current_base=None):
        """A settled head needs no snapshot until its retry or a new head."""
        old = self.state.get(repo, number)
        if old.get("head") != sha or old.get("format") != FORMAT_VERSION:
            return False
        if stale_review_guide_evidence(old, respect_human_reviews=self.human_reviews_allowed(repo)):
            return False
        if self.repositories[repo].get("close_stale", False):
            # A settled head is precisely what stale cleanup must keep checking.
            # Preserve only terminal states that already skip that cleanup.
            return old.get("outcome") in ("merged", "continuation")
        if (old.get("outcome") not in ("merged", "continuation")
                and pending_finding_publication_due(old)):
            return False
        if (old.get("outcome") not in ("merged", "continuation")
                and pending_notice_publication_due(old)):
            return False
        merge_blocked = (
            old.get("outcome") == "merge_failed" and old.get("blocking")
            and (not old.get("merge_verify_blocked")
                 or (current_base is not None and old.get("base") == current_base))
        )
        return (old.get("retry_after", 0) > time.time()
                or old.get("outcome") in ("merged", "continuation", "repair_published")
                or merge_blocked
                or bool(old.get("repair_exhausted") and old.get("failure_posted"))
                or (old.get("outcome") == "findings" and not self.repositories[repo]["merge"]
                    and old.get("semantic") == "findings" and old.get("review_posted")
                    and blocking_findings(old.get("findings", [])))
                or (published_manual_blocking(old, head=sha)
                    and not self.human_reviews_allowed(repo)))

    def enqueue(self, repo, number, sha, source):
        if repo not in self.repositories or not isinstance(number, int) or number < 1:
            return
        key = (repo, number)
        with self.queue_lock:
            if key in self.active:
                old = self.pending.get(key)
                if old != sha:
                    self.pending[key] = sha
                    self.log("%s#%s: newer head noticed while busy" % (repo, number))
                return
            self.active[key] = {"started": time.monotonic(), "phase": "queued", "source": source}
            priority = self.queue_priority(repo, number, sha)
            sequence = self.queue_sequence
            self.queue_sequence += 1
            self.tasks.put((priority, sequence, key))
        self.log("%s#%s queued (%s)" % (repo, number, source))

    def phase(self, key, phase):
        with self.queue_lock:
            if key in self.active:
                self.active[key]["phase"] = phase
                self.active[key]["started"] = time.monotonic()
        self.touch_leases(key)

    def touch_leases(self, key):
        repo, number = key
        with self.state.lock:
            for lease in self.state.data.get("worktree_leases", {}).values():
                if lease.get("repository") == repo and lease.get("number") == number and lease.get("active"):
                    lease["heartbeat"] = time.time()
            try:
                pr_watch_recovery.atomic_leases(self.state.path, self.state.data)
            except OSError as error:
                self.log("lease heartbeat persistence failed; retaining the in-memory lease: " + bounded(error, 300))

    @contextmanager
    def merging(self, repo):
        """Generic merges share the file lock; Persona delegates it to merge-pr.sh."""
        with self.merge_locks_guard:
            lock = self.merge_locks.setdefault(repo, threading.Lock())
        with lock:
            if repo.casefold() == repository("nwverse/persona"):
                yield
            else:
                with pr_watch_merge.merge_lock(self.repositories[repo]["checkout"]):
                    yield

    def worktree(self, repo, number, pr):
        config = self.repositories[repo]
        root = config["checkout"]
        with self.git_lock:
            result = run(["git", "worktree", "prune", "--expire", "now"], cwd=root, timeout=90)
            if result.returncode:
                raise WatchError("cannot prune stale watcher worktree metadata: " + bounded(result.stderr, 800))
        for attempt in range(2):
            try:
                return self.prepare_worktree(repo, number, pr)
            except (WatchError, OSError) as error:
                if attempt or "moved while preparing" in str(error):
                    raise
                with self.git_lock:
                    recovered = pr_watch_recovery.recover_worktree_failure(
                        root, self.config["state"], error, state=self.state, repo=repo)
                if not recovered:
                    raise
                self.log("%s#%s repaired a watcher-owned Git failure; retrying the same head" % (repo, number))
        raise WatchError("Git recovery exhausted before preparing the PR")

    def prepare_worktree(self, repo, number, pr):
        config = self.repositories[repo]
        root = config["checkout"]
        state_root = pr_watch_recovery.owned_root(self.config["state"])
        state_root.mkdir(parents=True, exist_ok=True)
        worktree = Path(tempfile.mkdtemp(prefix="%s-%s-" % (repo.split("/")[1], number), dir=state_root))
        try:
            self.lease_worktree(worktree, repo, number, pr["headRefOid"])
            with self.git_lock:
                identity = checked(["gh", "repo", "view", repo, "--json", "nameWithOwner", "--jq", ".nameWithOwner"], cwd=root)
                if identity.strip() != repo:
                    raise WatchError("checkout does not belong to " + repo)
                base = pr["baseRefOid"]
                # FETCH_HEAD belongs to the checkout, not to this process: merge-pr.sh and
                # every other fetch in the same clone overwrite it between these two lines.
                # Each fetch lands in its own per-PR ref and the check reads that ref (#16759).
                base_ref = "refs/pr-watch/prepare/%s/base" % number
                head_ref = "refs/pr-watch/prepare/%s/head" % number
                checked(["git", "fetch", "-q", "origin", "+refs/heads/" + pr["baseRefName"] + ":" + base_ref],
                        cwd=root, timeout=180)
                fetched_base = checked(["git", "rev-parse", base_ref], cwd=root).strip()
                if fetched_base != base:
                    raise WatchError("base moved while preparing the PR")
                checked(["git", "fetch", "-q", "origin", "+pull/%s/head:%s" % (number, head_ref)], cwd=root, timeout=180)
                if checked(["git", "rev-parse", head_ref], cwd=root).strip() != pr["headRefOid"]:
                    raise WatchError("head moved while preparing the PR")
                # The temporary directory exists only as an mkdtemp reservation.
                worktree.rmdir()
                checked(["git", "worktree", "add", "--detach", str(worktree), pr["headRefOid"]], cwd=root, timeout=180)
            return worktree
        except BaseException:
            try:
                with self.git_lock:
                    pr_watch_recovery.remove_worktree(root, self.config["state"], worktree)
            except (OSError, WatchError) as cleanup_error:
                self.log("temporary worktree cleanup failed: " + bounded(cleanup_error, 300))
            finally:
                self.release_worktree(worktree)
            raise

    def remove_worktree(self, repo, worktree):
        if not worktree:
            return
        with self.git_lock:
            try:
                pr_watch_recovery.remove_worktree(self.repositories[repo]["checkout"], self.config["state"], worktree)
            except (OSError, WatchError) as error:
                self.log("temporary worktree cleanup failed: " + bounded(error, 300))
            finally:
                self.release_worktree(worktree)

    def lease_worktree(self, path, repo, number, head):
        """Persist ownership before any process can use or reclaim the checkout."""
        path = pr_watch_recovery.owned_path(self.config["state"], path)
        with self.state.lock:
            leases = self.state.data.setdefault("worktree_leases", {})
            if not isinstance(leases, dict):
                raise WatchError("worktree_leases state must be a mapping")
            leases[str(path)] = {"repository": repo, "number": number, "head": head,
                                 "created_at": int(time.time()), "heartbeat": time.time(),
                                 "active": True}
            for suffix in ("-base-check",):
                leases[str(path) + suffix] = dict(leases[str(path)])
            pr_watch_recovery.atomic_leases(self.state.path, self.state.data)

    def release_worktree(self, path):
        path = pr_watch_recovery.owned_path(self.config["state"], path)
        with self.state.lock:
            leases = self.state.data.get("worktree_leases")
            if not isinstance(leases, dict):
                return
            lease = leases.get(str(path))
            if isinstance(lease, dict):
                lease["active"] = False
                lease["released_at"] = time.time()
                alias = leases.get(str(path) + "-base-check")
                if isinstance(alias, dict):
                    alias["active"] = False
                    alias["released_at"] = lease["released_at"]
                if not path.exists():
                    leases.pop(str(path), None)
                    if not Path(str(path) + "-base-check").exists():
                        leases.pop(str(path) + "-base-check", None)
                pr_watch_recovery.atomic_leases(self.state.path, self.state.data)

    def active_worktrees(self):
        with self.state.lock:
            leases = self.state.data.get("worktree_leases", {})
            if not isinstance(leases, dict):
                return []
            now = time.time()
            return [path for path, lease in leases.items()
                    if isinstance(lease, dict) and (lease.get("active") or not pr_watch_recovery._lease_expired(lease, now, 86400))]

    def recover_infrastructure(self, repo, worktree, error):
        with self.git_lock:
            return pr_watch_recovery.recover_worktree_failure(
                self.repositories[repo]["checkout"], self.config["state"], error,
                protected=self.active_worktrees(), state=self.state, repo=repo)

    def record_review_publication(self, repo, number, pr, findings, posted):
        """Keep PR-level publication history outside replaceable head evidence."""
        key = repo + "#" + str(number)
        with self.state.lock:
            item = self.state.data.setdefault("finding_publications", {}).setdefault(key, {})
            head = pr.get("headRefOid") or pr.get("head")
            if not isinstance(head, str) or not pr_watch_common.SHA.fullmatch(head):
                raise WatchError("review publication requires an exact head")
            entry = item.setdefault(head, {})
            published = list(entry.get("published_findings") or [])
            if posted:
                known = {finding_anchor(f) for f in published}
                published += [f for f in findings if finding_anchor(f) not in known]
            entry.update({"findings": findings, "published_findings": published,
                          "updated_at": int(time.time())})
            atomic_json(self.state.path, self.state.data)

    def record_merge_verify_publication(self, repo, number, head, field="merge_verify_notice_posted"):
        """Record once-per-head publication of a pre-merge verification refusal or infra-exhaustion notice."""
        key = repo + "#" + str(number)
        with self.state.lock:
            item = self.state.data.setdefault("finding_publications", {}).setdefault(key, {})
            entry = item.setdefault(head, {})
            entry[field] = True
            entry["updated_at"] = int(time.time())
            atomic_json(self.state.path, self.state.data)

    def record_merge_infra_attempt(self, repo, number, head, now=None):
        """Record a pre-merge exit-2/timeout attempt for `head` and return attempts within the sliding window (P3-3)."""
        ts = time.time() if now is None else float(now)
        cutoff = ts - MERGE_VERIFY_INFRA_WINDOW_SECONDS
        key = repo + "#" + str(number)
        with self.state.lock:
            item = self.state.data.setdefault("finding_publications", {}).setdefault(key, {})
            entry = item.setdefault(head, {})
            prev_stamps = [float(t) for t in (entry.get("merge_infra_attempt_timestamps") or [])
                           if isinstance(t, (int, float))]
            stamps = [t for t in prev_stamps if t >= cutoff]
            if prev_stamps and not stamps:
                # nit-a: when every prior timestamp expired out of the window, reset the per-window pause notice count.
                entry.pop("merge_verify_infra_pause_count", None)
                entry.pop("merge_verify_infra_notice_posted", None)
                entry.pop("merge_verify_infra_notice_base", None)
            stamps.append(ts)
            entry["merge_infra_attempt_timestamps"] = stamps
            entry["updated_at"] = int(ts)
            atomic_json(self.state.path, self.state.data)
            return len(stamps)

    def clear_merge_infra_attempts(self, repo, number, head):
        """Clear per-head exit-2 timestamps after a successful merge."""
        key = repo + "#" + str(number)
        with self.state.lock:
            entry = self.state.data.get("finding_publications", {}).get(key, {}).get(head)
            if isinstance(entry, dict) and "merge_infra_attempt_timestamps" in entry:
                entry.pop("merge_infra_attempt_timestamps", None)
                entry["updated_at"] = int(time.time())
                atomic_json(self.state.path, self.state.data)

    def record_merge_verify_infra_pause(self, repo, number, head, base):
        """Record an exit-2 pause notice for `(head, base)` and increment the per-head pause-notice count."""
        key = repo + "#" + str(number)
        with self.state.lock:
            item = self.state.data.setdefault("finding_publications", {}).setdefault(key, {})
            entry = item.setdefault(head, {})
            prev_count = int(entry.get("merge_verify_infra_pause_count",
                                       1 if entry.get("merge_verify_infra_notice_posted") else 0))
            entry["merge_verify_infra_notice_posted"] = True
            entry["merge_verify_infra_notice_base"] = base
            entry["merge_verify_infra_pause_count"] = prev_count + 1
            entry["updated_at"] = int(time.time())
            atomic_json(self.state.path, self.state.data)

    def record_merge_notice_publication(self, repo, number, head, kind, body, base=None):
        """Record a refusal/pause notice after GitHub accepted it."""
        if kind == "verify_refusal":
            self.record_merge_verify_publication(repo, number, head)
        elif kind == "verify_infra_pause":
            self.record_merge_verify_infra_pause(repo, number, head, base)
        elif kind == "local_gate":
            self.state.put(repo, number, head, local_gate_notice=body)

    def publish_merge_notice(self, repo, number, pr, head, kind, body, base=None):
        """Publish one refusal notice without overwriting refusal diagnostics on failure."""
        if self.dry_run:
            return True
        current = self.state.get(repo, number)
        retry = current.get("pending_notice_retry_after")
        if (current.get("pending_notice_body") == body
                and valid_retry_deadline(retry) and retry > time.time()):
            return False
        try:
            self.comment(repo, number, body)
        except WatchError as error:
            attempts = 1
            if current.get("pending_notice_body") == body:
                attempts = int(current.get("pending_notice_attempts", 0)) + 1
            delay = min(1800, 60 * (2 ** min(attempts - 1, 5)))
            self.state.put(
                repo, number, head,
                pending_notice_kind=kind, pending_notice_body=body,
                pending_notice_base=base or pr.get("baseRefOid"),
                pending_notice_attempts=attempts,
                pending_notice_retry_after=time.time() + delay,
                pending_notice_failure=str(error))
            self.log("%s#%s merge refusal notice publication failed; retrying independently: %s" % (
                repo, number, bounded(error, 500)))
            return False
        self.record_merge_notice_publication(repo, number, head, kind, body,
                                             base or pr.get("baseRefOid"))
        cleared = {field: None for field in PENDING_NOTICE_FIELDS}
        self.state.put(repo, number, head, **cleared)
        return True

    def retry_pending_merge_notice(self, repo, number, pr, head, current):
        """Retry a failed refusal notice independently of merge diagnostics and deadlines."""
        body = current.get("pending_notice_body")
        if not isinstance(body, str) or not body:
            return current
        retry = current.get("pending_notice_retry_after")
        if valid_retry_deadline(retry) and retry > time.time():
            return current
        if self.dry_run:
            return current
        try:
            self.comment(repo, number, body)
        except WatchError as error:
            attempts = int(current.get("pending_notice_attempts", 0)) + 1
            delay = min(1800, 60 * (2 ** min(attempts - 1, 5)))
            self.state.put(
                repo, number, head,
                pending_notice_attempts=attempts,
                pending_notice_retry_after=time.time() + delay,
                pending_notice_failure=str(error))
            self.log("%s#%s merge refusal notice publication failed; retrying independently: %s" % (
                repo, number, bounded(error, 500)))
            return None
        kind = current.get("pending_notice_kind")
        base = current.get("pending_notice_base") or pr.get("baseRefOid")
        self.record_merge_notice_publication(repo, number, head, kind, body, base)
        cleared = {field: None for field in PENDING_NOTICE_FIELDS}
        return self.state.put(repo, number, head, **cleared)

    def head_publication(self, repo, number, head):
        """What this watcher already published for one exact head (#11738).

        Evidence records are replaced whenever the base moves, so publication
        history lives beside them, keyed by head."""
        with self.state.lock:
            return dict(self.state.data.get("finding_publications", {}).get(repo + "#" + str(number), {}).get(head) or {})

    def published_p2_count(self, repo, number):
        """Count non-blocking P2 notes already published for this PR across heads."""
        with self.state.lock:
            history = self.state.data.get("finding_publications", {}).get(repo + "#" + str(number), {})
            count = 0
            for entry in history.values():
                if not isinstance(entry, dict):
                    continue
                for finding in entry.get("published_findings") or []:
                    if isinstance(finding, dict) and finding.get("severity") == "P2":
                        count += 1
            return count

    def limit_findings_p2(self, repo, number, findings):
        """Keep every blocking finding; publish at most two P2 notes per PR across heads."""
        findings = [finding for finding in findings if valid_finding(finding)]
        if not any(finding.get("severity") == "P2" for finding in findings):
            return list(findings)
        remaining_p2 = max(0, MAX_P2_FINDINGS - self.published_p2_count(repo, number))
        limited = []
        for finding in findings:
            if finding.get("severity") != "P2":
                limited.append(finding)
            elif remaining_p2 > 0:
                limited.append(finding)
                remaining_p2 -= 1
        return limited

    def filter_findings_for_publication(self, repo, number, head, findings, inline=True):
        """Drop already published anchors and cap P2 notes while preserving every P0/P1."""
        findings = [finding for finding in findings if valid_finding(finding)]
        published_findings = self.head_publication(repo, number, head).get("published_findings") or []
        if published_findings:
            published = {finding_anchor(f) for f in published_findings if valid_finding(f)}
            if inline:
                findings = [f for f in blocking_findings(findings) if finding_anchor(f) not in published]
            else:
                findings = [f for f in findings if finding_anchor(f) not in published]
        return self.limit_findings_p2(repo, number, findings)

    def record_success_publication(self, repo, number, head):
        with self.state.lock:
            item = self.state.data.setdefault("finding_publications", {}).setdefault(repo + "#" + str(number), {})
            item.setdefault(head, {}).update({"success_posted": True, "updated_at": int(time.time())})
            atomic_json(self.state.path, self.state.data)

    def comment_findings(self, repo, number, pr, findings, inline=True):
        head = pr.get("headRefOid") or pr.get("head")
        if not isinstance(head, str) or not pr_watch_common.SHA.fullmatch(head):
            raise WatchError("findings publication requires an exact head")
        # A head's findings are published once (#12302). Re-reviews after main
        # moves publish only new blocking anchors; grouped recovery also drops
        # already published anchors for the original head before capping P2.
        findings = self.filter_findings_for_publication(repo, number, head, findings, inline=inline)
        if not findings:
            return []
        blocking = bool(blocking_findings(findings))
        manual_blocking = bool(manual_repair_blocking_findings(findings))
        if not self.repositories[repo]["merge"]:
            action = "Review-only mode: no automatic repair or merge will be attempted. P2 findings are notes; P0/P1 findings block."
        elif manual_blocking:
            action = "P0/P1 findings block this head; architecture, admission or product P1 findings require author or maintainer resolution and are not automatically repaired. P2 findings are non-blocking notes."
        elif blocking:
            action = "P0/P1 findings block this head; the watcher will use its bounded repair flow. P2 findings are non-blocking notes."
        elif self.dry_run:
            action = "Dry run: P2 findings are non-blocking notes; no automatic verification publication or merge will be attempted."
        else:
            action = "P2 findings are non-blocking notes. Verification and exact-head merging continue."
        if not inline:
            body = "Findings from the previous head; this is not a review of the current head.\n\n%s" % action
        else:
            body = "Automated semantic review at `%s` found %d issue(s).\n\n%s" % (
                head[:9], len(findings), action)
        comments = [{"path": f["path"], "line": f["line"], "side": "RIGHT",
                     "body": "**%s** — %s\n\n**Suggestion:** %s" % (f["severity"], f["summary"], f["suggestion"])}
                    for f in findings]
        payload = {"commit_id": head, "event": "COMMENT", "body": body, "comments": comments}
        if not inline:
            fallback = body + "\n\nThe following findings belong to the previous head; they are grouped because its line anchors are no longer current.\n\n" + "\n\n".join(
                "%d. **%s `%s:%s`** — %s\n   **Suggestion:** %s" %
                (index, f["severity"], f["path"], f["line"], f["summary"], f["suggestion"])
                for index, f in enumerate(findings, 1))
            result = run(["gh", "pr", "review", str(number), "--repo", repo, "--comment", "--body", bounded(fallback, 55000)], timeout=90)
        else:
            result = run(["gh", "api", "repos/%s/pulls/%s/reviews" % (repo, number), "--input", "-"],
                         input_text=json.dumps(payload), timeout=90)
        if result.returncode and inline:
            # A moved diff anchor must not discard the useful review or permit a merge.
            fallback = body + "\n\n" + "\n\n".join(
                "%d. **%s `%s:%s`** — %s\n   **Suggestion:** %s" %
                (index, f["severity"], f["path"], f["line"], f["summary"], f["suggestion"])
                for index, f in enumerate(findings, 1))
            result = run(["gh", "pr", "review", str(number), "--repo", repo, "--comment", "--body", bounded(fallback, 55000)], timeout=90)
        if result.returncode:
            raise WatchError("could not post review findings: " + bounded(result.stderr, 1000))
        self.record_review_publication(repo, number, pr, findings, posted=True)
        return findings

    def comment(self, repo, number, body):
        result = run(["gh", "pr", "comment", str(number), "--repo", repo, "--body", bounded(body, 55000)], timeout=90)
        if result.returncode:
            raise WatchError("could not post PR comment: " + bounded(result.stderr, 1000))

    def success_review(self, repo, number, pr, results, base_failures=None):
        if self.head_publication(repo, number, pr["headRefOid"]).get("success_posted"):
            # Already said for this exact head; a moved base reran the gates.
            return
        visual_missing = any(result.get("name", "").startswith("Visual acceptance not performed:") for result in results)
        checks = "\n".join("- `%s`" % r["name"] for r in results if r.get("ok") and not r.get("skipped")) or "- No additional successful lanes"
        if base_failures:
            body = ("Automated independent semantic review at `%s` found no blocking defects.\n\n"
                    "Some failed checks were independently reproduced on clean main and are not attributed to this PR. They are not claimed as passing tests:\n\n```text\n%s\n```\n\n"
                    "Checks that actually passed:\n%s") % (
                pr["headRefOid"][:9], bounded(public_base_evidence(base_failures), 6000), checks)
        else:
            body = ("Automated independent semantic review at `%s` found no blocking defects.\n\n"
                    "Local checks completed:\n%s\n\n"
                    "This records only the checks listed above; it does not claim unrun device or visual acceptance.") % (
                pr["headRefOid"][:9], checks)
        if self.repositories[repo]["verify"].get("profile") == "semantic_only":
            body += ("\n\nSemantic-only mode: no full build/vet, cross-platform, build-tag or full-test suite was run. "
                     "Only the lightweight checks listed above and the exact-head merge gates apply.")
        if visual_missing:
            body += "\n\nScreenshot acceptance was not performed: no UI evidence adapter is configured."
        result = run(["gh", "pr", "review", str(number), "--repo", repo, "--comment", "--body", body], timeout=90)
        if result.returncode:
            raise WatchError("could not post successful review: " + bounded(result.stderr, 1000))
        self.record_success_publication(repo, number, pr["headRefOid"])

    def notify(self, config, number, head, outcome):
        command = config.get("notify_command")
        if not command:
            return
        if not isinstance(command, list) or not command or not all(isinstance(x, str) and x for x in command):
            raise WatchError("notify_command must be an argv array")
        result = run(command + [config["name"], str(number), head, outcome], timeout=90)
        if result.returncode:
            self.log("notification failed: " + bounded(result.stderr, 300))

    def merge(self, config, pr):
        repo, number, root = config["name"], pr["number"], config["checkout"]
        if pr.get("title", "").startswith("release:"):
            # Release PRs belong only to release-pr.yml: ordinary semantic/portable evidence cannot replace its
            # signed-platform verification, TestFlight receipt or protected administrator merge.
            self.log("%s#%s is a release PR; ordinary watcher merging is disabled" % (repo, number))
            return False
        if self.dry_run or not config["merge"]:
            self.log("%s#%s passed; merge disabled" % (repo, number))
            return False
        if repo.casefold() == repository("nwverse/persona"):
            require_local_gate(repo, pr["headRefOid"], pr["baseRefOid"])
            # merge-pr.sh owns the shared lock for this path. Acquiring it in
            # another process while self.merging() holds it would deadlock.
            wrapper = str(Path(__file__).resolve().parents[2] / "scripts" / "hooks" / "merge-pr.sh")
            # merge-pr.sh holds persona-pr-merge.lock while running static gates and merge_verify.py (up to ~640s);
            # 1380s covers lock wait behind one full in-flight merge plus this PR's verification and squash merge,
            # and stop_grace=60 gives merge_verify.py time to remove its temporary worktree before SIGKILL.
            try:
                result = run([host_bash.bash(), wrapper, "--expect-head", pr["headRefOid"],
                              "--expect-base", pr["baseRefOid"], str(number)], cwd=root, timeout=1380,
                             stop_grace=60, wait_for_group=True)
            except WatchError as error:
                if "command timed out" in str(error).lower():
                    raise MergeVerifyInfraError("pre-merge verification infrastructure/timeout error: " + str(error)) from None
                raise
            if result.returncode == MERGE_VERIFY_REFUSAL_EXIT:
                raise MergeVerifyRefusalError("pre-merge verification refused: " + bounded(result.stderr or result.stdout, 2000))
            if result.returncode == MERGE_VERIFY_INFRA_EXIT:
                raise MergeVerifyInfraError("pre-merge verification infrastructure/timeout error: " + bounded(result.stderr or result.stdout, 2000))
            if result.returncode:
                raise WatchError("exact-head merge failed: " + bounded(result.stderr or result.stdout, 2000))
        else:
            privacy = config.get("privacy")
            generic_merge(repo, number, root, privacy=privacy, timeout=600,
                          expected_head=pr["headRefOid"], expected_base=pr["baseRefOid"],
                          require_issue_link=config.get("require_issue_link", True))
        if pr_snapshot(repo, number)["state"] != "MERGED":
            raise WatchError("merge returned without a merged PR")
        self.log("%s#%s merged at %s" % (repo, number, pr["headRefOid"][:9]))
        return True

    def exhaust_repair(self, repo, number, pr, evidence_key, failure):
        """Persist a terminal reason before its exactly-once best-effort comment."""
        reason = bounded(str(failure) or "The repair worker did not provide a diagnostic.", 12000)
        previous = self.state.get(repo, number)
        if previous.get("head") != pr["headRefOid"] or previous.get("evidence_key") != evidence_key:
            self.log("%s#%s discarded an exhausted repair result for a superseded head" % (repo, number))
            return False
        rounds = int(previous.get("repair_rounds", 0))
        if rounds < REPAIR_LIMIT and not previous.get("repair_exhausted"):
            # Starting a worker is not a completed repair round. An interrupted
            # publication or infrastructure retry must not fabricate exhaustion.
            self.state.put(repo, number, pr["headRefOid"], evidence_key=evidence_key,
                           outcome="retry", retry_after=time.time() + 60,
                           repair_rounds=rounds, failure=reason)
            self.log("%s#%s retains its remaining repair budget after an interrupted attempt" % (repo, number))
            return False
        current = self.state.put(repo, number, pr["headRefOid"], evidence_key=evidence_key,
                                 outcome="repair_exhausted", repair_exhausted=True, failure=reason,
                                 repair_rounds=rounds)
        if not current.get("failure_posted") or current.get("published_failure") != reason:
            if self.dry_run:
                return False
            try:
                self.comment(repo, number, "Automatic repair stopped after %d rounds. The last failure was:\n\n```text\n%s\n```" % (
                        REPAIR_LIMIT, reason))
            except WatchError as error:
                self.state.put(repo, number, pr["headRefOid"], evidence_key=evidence_key,
                               outcome="repair_exhausted", repair_exhausted=True, failure=reason,
                               failure_posted=False, comment_failure=str(error))
                return False
            self.state.put(repo, number, pr["headRefOid"], evidence_key=evidence_key,
                           outcome="repair_exhausted", repair_exhausted=True, failure=reason,
                           failure_posted=True, published_failure=reason)
        return False

    def repair_findings(self, config, pr, worktree, findings):
        """Repair P0/P1 findings with the same sandbox, publication and budget as test failures."""
        repo, number = config["name"], pr["number"]
        old = self.state.get(repo, number)
        evidence_key = old.get("evidence_key")
        rounds = int(old.get("repair_rounds", 0))
        reason = "\n".join("%s %s:%s\n%s\nCorrection: %s" % (
            finding["severity"], finding["path"], finding["line"], finding["summary"], finding["suggestion"])
            for finding in findings)
        if rounds >= REPAIR_LIMIT:
            return self.exhaust_repair(repo, number, pr, evidence_key, old.get("failure") or reason)
        latest = pr_snapshot(repo, number)
        if latest["headRefOid"] != pr["headRefOid"] or latest["baseRefOid"] != pr["baseRefOid"]:
            return False
        self.state.put(repo, number, pr["headRefOid"], evidence_key=evidence_key,
                       outcome="repairing", failure=reason,
                       findings=merge_finding_lists(old.get("findings", []), findings),
                       semantic="findings",
                       semantic_source=None, human_review=None, base=pr["baseRefOid"])
        checked(["git", "reset", "--hard", pr["headRefOid"]], cwd=worktree, timeout=90)
        try:
            pr_watch_repair.repair_with_model(repo, pr, str(worktree), reason, self.config["reviewer"])
        except pr_watch_common.RepairAttemptError:
            self.state.put(repo, number, pr["headRefOid"], evidence_key=evidence_key,
                           repair_rounds=rounds + 1, outcome="repairing", failure=reason)
            raise
        self.state.put(repo, number, pr["headRefOid"], evidence_key=evidence_key,
                       repair_rounds=rounds + 1, outcome="repairing", failure=reason)
        new_number, checks = (None, [])
        try:
            new_number, checks = pr_watch_repair.commit_and_push_repair(
                repo, pr, str(worktree), pr["baseRefOid"], reason, config["verify"],
                require_issue_link=config.get("require_issue_link", True))
        except pr_watch_common.RepairAttemptError:
            self.state.put(repo, number, pr["headRefOid"], evidence_key=evidence_key,
                           repair_rounds=rounds + 1, outcome="repairing", failure=reason)
            raise
        except WatchError as error:
            if isinstance(error, pr_watch_common.VerificationError):
                # A concrete failed verification belongs to this repair round.
                self.state.put(repo, number, pr["headRefOid"], evidence_key=evidence_key,
                               repair_rounds=rounds + 1, outcome="repairing", failure=str(error))
            else:
                # Launch/transport/push outages are not completed repairs.
                self.state.put(repo, number, pr["headRefOid"], evidence_key=evidence_key,
                               repair_rounds=rounds, outcome="repairing", failure=str(error))
            raise
        if new_number == number:
            published = pr_snapshot(repo, number)
            published_head = published["headRefOid"]
            if published_head == pr["headRefOid"]:
                raise WatchError("the repair push returned without advancing the PR head")
            published_key = repo + "#" + str(number) + "@" + published["baseRefOid"] + ".." + published_head
            self.state.put(repo, number, published_head, evidence_key=published_key,
                           base=published["baseRefOid"], repair_rounds=rounds + 1,
                           outcome="retry", retry_after=0, failure=None, checks=checks)
            self.publication_comment(repo, number, published_head, published_key,
                                     "The watcher pushed an automated repair for the P0/P1 semantic findings. The new head will receive a fresh semantic review and verification.")
        else:
            self.record_continuation(repo, pr, evidence_key, new_number, checks)
        return False

    def record_continuation(self, repo, pr, evidence_key, continuation, checks, **fields):
        number, head = pr["number"], pr["headRefOid"]
        self.state.put(repo, number, head, evidence_key=evidence_key, base=pr["baseRefOid"],
                       outcome="continuation", continuation=continuation, failure=None, **fields)
        if checks is None:
            self.log("%s#%s already has continuation PR #%d" % (repo, number, continuation))
        else:
            self.publication_comment(repo, number, head, evidence_key,
                                     "A continuation PR was opened for the fork branch: #%d." % continuation)

    def publication_comment(self, repo, number, head, evidence_key, body):
        """A push is already durable; a later comment outage cannot roll it back."""
        try:
            self.comment(repo, number, body)
        except WatchError as error:
            self.state.put(repo, number, head, evidence_key=evidence_key,
                           comment_failure=str(error))
            self.log("%s#%s publication comment failed after the state was saved: %s" % (
                repo, number, bounded(error, 500)))

    def repair_verification(self, config, pr, worktree, error):
        """Attribute a failure, update a stale base, or perform one repair round."""
        repo, number = config["name"], pr["number"]
        old = self.state.get(repo, number)
        rounds = int(old.get("repair_rounds", 0))
        if rounds >= REPAIR_LIMIT:
            return self.exhaust_repair(repo, number, pr, old.get("evidence_key"), error)
        with temporary_verification_env() as env:
            comparison = pr_watch_repair.main_failure_comparison(repo, pr, str(worktree), getattr(error, "output", "") or str(error),
                                                                 git_root=config["checkout"], command=getattr(error, "command", None),
                                                                 failures=getattr(error, "failures", None), environ=env)
        if comparison.get("reproduced"):
            self.log("%s#%s failure also reproduces on clean main; continue the remaining gates" % (repo, number))
            self.state.put(repo, number, pr["headRefOid"], evidence_key=old.get("evidence_key"),
                           base_failures=comparison, verification="base_failure", checks=getattr(error, "checks", []),
                           outcome="passed_with_base_failures", failure=str(error))
            try:
                self.comment(repo, number, "The failed test(s) also fail on a clean main checkout and are not attributed to this PR. The watcher will continue the remaining gates without claiming those failing tests passed.\n\n```text\n%s\n```" %
                             bounded(str(error), 6000))
            except WatchError as comment_error:
                self.state.put(repo, number, pr["headRefOid"], evidence_key=old.get("evidence_key"),
                               outcome="base_comment_pending", failure=str(error),
                               comment_failure=str(comment_error),
                               base_failures=comparison, verification="base_failure",
                               checks=getattr(error, "checks", []))
                return False
            return "base_failure"
        updated_head = pr_watch_repair.update_branch_with_main(
            repo, pr, str(worktree), pr["baseRefOid"], self.config["reviewer"],
            before_conflict=lambda: self.state.put(repo, number, pr["headRefOid"], evidence_key=old.get("evidence_key"),
                                                  repair_rounds=rounds + 1, outcome="repairing"))
        if updated_head:
            # main may have moved on since the PR was read (#7840): the merged head stands on the main it brought in
            base = pr_watch_repair.merged_main(str(worktree), updated_head)
            merged_pr = dict(pr, headRefOid=updated_head, baseRefOid=base)
            with temporary_verification_env() as env:
                results = verify(repo, merged_pr, str(worktree), config["verify"], environ=env)
            scanner = Path(__file__).resolve().parents[2] / "scripts" / "privacy_check.py"
            checked(["python3", "-I", str(scanner), "--range", base + ".." + updated_head],
                    cwd=worktree, timeout=180, environ=dict(os.environ, PERSONA_PRIVACY_ROOT=str(worktree)))
            if pr.get("isCrossRepository"):
                new_number, repair_checks = pr_watch_repair.commit_and_push_repair(repo, merged_pr, str(worktree), base, str(error), config["verify"], allow_merge_only=True, original_pr=pr,
                                                                                  require_issue_link=config.get("require_issue_link", True))
                self.record_continuation(repo, pr, old.get("evidence_key"), new_number, repair_checks,
                                         repair_rounds=rounds + 1)
            else:
                pr_watch_repair.push_updated_head(repo, pr, str(worktree), updated_head)
                updated_key = repo + "#" + str(number) + "@" + base + ".." + updated_head
                self.state.put(repo, number, updated_head, evidence_key=updated_key,
                               repair_rounds=rounds + 1, outcome="retry", retry_after=0,
                               failure=None, base=base,
                               retry_reason=None, failure_posted=False,
                               review_attempts=0, repair_attempts=0)
                self.publication_comment(repo, number, updated_head, updated_key,
                                         "The verification branch was behind main. The watcher merged current main into the same-repository branch and will review the new head.")
            return False
        latest = pr_snapshot(repo, number)
        if latest["headRefOid"] != pr["headRefOid"] or latest["baseRefOid"] != pr["baseRefOid"]:
            self.state.put(repo, number, pr["headRefOid"], evidence_key=old.get("evidence_key"),
                           outcome="head_moved", repair_rounds=rounds, failure=str(error))
            self.log("%s#%s moved before automatic repair; old checkout discarded" % (repo, number))
            return False
        self.state.put(repo, number, pr["headRefOid"], evidence_key=old.get("evidence_key"),
                       outcome="repairing", failure=str(error))
        if latest["headRefOid"] != pr["headRefOid"] or latest["baseRefOid"] != pr["baseRefOid"]:
            self.state.put(repo, number, pr["headRefOid"], evidence_key=old.get("evidence_key"),
                           outcome="head_moved", repair_rounds=rounds, failure=str(error))
            self.log("%s#%s moved before automatic repair; old checkout discarded" % (repo, number))
            return False
        checked(["git", "reset", "--hard", pr["headRefOid"]], cwd=worktree, timeout=90)
        try:
            pr_watch_repair.repair_with_model(repo, pr, str(worktree), str(error), self.config["reviewer"])
        except pr_watch_common.RepairAttemptError:
            self.state.put(repo, number, pr["headRefOid"], evidence_key=old.get("evidence_key"),
                           repair_rounds=rounds + 1, outcome="repairing", failure=str(error))
            raise
        self.state.put(repo, number, pr["headRefOid"], evidence_key=old.get("evidence_key"),
                       repair_rounds=rounds + 1, outcome="repairing", failure=str(error))
        new_number, repair_checks = pr_watch_repair.commit_and_push_repair(repo, pr, str(worktree), pr["baseRefOid"], str(error), config["verify"],
                                                                          require_issue_link=config.get("require_issue_link", True))
        if new_number == number:
            published = pr_snapshot(repo, number)
            published_head = published["headRefOid"]
            if published_head == pr["headRefOid"]:
                raise WatchError("the repair push returned without advancing the PR head")
            published_key = repo + "#" + str(number) + "@" + published["baseRefOid"] + ".." + published_head
            self.state.put(repo, number, published_head, evidence_key=published_key,
                           base=published["baseRefOid"], repair_rounds=rounds + 1,
                           outcome="retry", retry_after=0, failure=None, checks=repair_checks)
            self.publication_comment(repo, number, published_head, published_key,
                                     "The watcher pushed an automated verification repair. The new head will receive a fresh semantic review and verification.")
        else:
            self.record_continuation(repo, pr, old.get("evidence_key"), new_number, repair_checks)
        return False

    def mergeable(self, pr):
        if pr["state"] != "OPEN" or pr["isDraft"]:
            return False
        if pr["mergeable"] == "CONFLICTING":
            return False
        if pr["mergeable"] == "UNKNOWN":
            # Let the next round observe a definite state; never interpret an
            # unknown GitHub state as either permission or a conflict.
            return False
        if pr["mergeable"] != "MERGEABLE" or pr.get("mergeStateStatus") not in ("CLEAN", "HAS_HOOKS", "UNSTABLE"):
            raise WatchError("PR is not mergeable; update its branch or resolve conflicts")
        if pr.get("reviewDecision") == "CHANGES_REQUESTED":
            raise WatchError("PR has an outstanding changes request")
        return True

    def stale_activity(self, repo, number):
        """Read every activity record through bounded GraphQL cursor pages."""
        owner, name = repository(repo).split("/", 1)
        query = """
query($owner: String!, $name: String!, $number: Int!, $pageSize: Int!,
      $commentsCursor: String, $reviewsCursor: String, $threadsCursor: String,
      $needComments: Boolean!, $needReviews: Boolean!, $needThreads: Boolean!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      comments(first: $pageSize, after: $commentsCursor) @include(if: $needComments) {
        nodes { createdAt body }
        pageInfo { hasNextPage endCursor }
      }
      reviews(first: $pageSize, after: $reviewsCursor) @include(if: $needReviews) {
        nodes { createdAt: submittedAt }
        pageInfo { hasNextPage endCursor }
      }
      reviewThreads(first: $pageSize, after: $threadsCursor) @include(if: $needThreads) {
        nodes {
          comments(first: 100) {
            nodes { createdAt body }
            pageInfo { hasNextPage endCursor }
          }
        }
        pageInfo { hasNextPage endCursor }
      }
    }
  }
}
"""
        cursors = {"comments": None, "reviews": None, "threads": None}
        activity = {"comments": [], "reviews": [], "inline": []}
        seen = set()
        for _ in range(1000):
            variables = {"owner": owner, "name": name, "number": number, "pageSize": 100}
            # `False` marks a finished collection here, but the cursor variable is declared String: sending
            # `false` is rejected ("Could not coerce value false to String") on every second page, which used
            # to block every PR with more than one page of activity (#16737). The @include directive already
            # drops a finished collection, so its cursor only has to be a legal value.
            variables.update({field + "Cursor": None if value is False else value
                              for field, value in cursors.items()})
            variables.update({"needComments": cursors["comments"] is not False,
                              "needReviews": cursors["reviews"] is not False,
                              "needThreads": cursors["threads"] is not False})
            response = gh_json(["api", "graphql", "--input", "-"],
                               input_text=json.dumps({"query": query, "variables": variables}), timeout=90)
            try:
                data = response["data"]["repository"]["pullRequest"]
            except (KeyError, TypeError) as error:
                raise WatchError("stale activity returned an incomplete GraphQL response") from error
            if not isinstance(data, dict):
                raise WatchError("stale activity returned an incomplete GraphQL response")
            pending = False
            for field in ("comments", "reviews", "threads"):
                collection = "reviewThreads" if field == "threads" else field
                if cursors[field] is False:
                    if collection in data:
                        raise WatchError("stale activity repeated a completed collection")
                    continue
                connection = data.get(collection)
                if not isinstance(connection, dict) or not isinstance(connection.get("nodes"), list):
                    raise WatchError("stale activity has an invalid " + collection + " collection")
                page = connection.get("pageInfo")
                if not isinstance(page, dict) or not isinstance(page.get("hasNextPage"), bool):
                    raise WatchError("stale activity has invalid pagination")
                if field == "threads":
                    for thread in connection["nodes"]:
                        if not isinstance(thread, dict) or not isinstance(thread.get("comments"), dict):
                            raise WatchError("stale activity has an invalid review thread")
                        nested = thread["comments"]
                        if not isinstance(nested.get("nodes"), list) or not isinstance(nested.get("pageInfo"), dict):
                            raise WatchError("stale activity has invalid review comments")
                        if nested["pageInfo"].get("hasNextPage") is not False:
                            # Never silently close a PR after truncating its
                            # activity. Fetching nested cursors can be added
                            # separately if a thread ever reaches this bound.
                            raise WatchError("stale activity review-thread pagination is incomplete")
                        activity["inline"].extend(nested["nodes"])
                else:
                    activity[field].extend(connection["nodes"])
                if page["hasNextPage"]:
                    cursor = page.get("endCursor")
                    if not isinstance(cursor, str) or not cursor or (field, cursor) in seen:
                        raise WatchError("stale activity pagination has no advancing cursor")
                    seen.add((field, cursor))
                    cursors[field] = cursor
                    pending = True
                else:
                    cursors[field] = False
            if not pending:
                return activity
        raise WatchError("stale activity exceeded its bounded GraphQL pagination")

    def stale_progress_at(self, repo, number, pr, old, ignore_notice=None):
        """Use actual GitHub activity, never aggregate timestamps or polling."""
        activity = self.stale_activity(repo, number)
        comments, reviews, inline = activity["comments"], activity["reviews"], activity["inline"]
        if isinstance(inline, dict):
            inline = [inline]
        if not isinstance(inline, list):
            raise WatchError("stale review comments must be a JSON array")
        if isinstance(comments, dict):
            comments = [comments]
        if isinstance(reviews, dict):
            reviews = [reviews]
        if not isinstance(comments, list) or not isinstance(reviews, list):
            raise WatchError("stale activity endpoints must return JSON arrays")
        if old.get("stale_notice"):
            comments = [item for item in comments if item.get("body") != old["stale_notice"]]
            inline = [item for item in inline if item.get("body") != old["stale_notice"]]
        if ignore_notice is not None:
            # Only the exact notice posted by this invocation is excluded;
            # other new contributor comments still keep the PR open.
            comments = [item for item in comments if item.get("body") != ignore_notice]
            inline = [item for item in inline if item.get("body") != ignore_notice]
        progress = pr_watch_common.progress_timestamp(pr, comments + inline, reviews, [])
        if old.get("last_progress_at"):
            progress = max(progress, float(old["last_progress_at"]))
        # Aggregate PR timestamps include our own reviews and labels. Only a
        # changed head is independent evidence of new work. A same-head update
        # without any contributor comment/review is not enough to close a PR.
        if old.get("stale_head") != pr["headRefOid"]:
            progress = max(progress, pr_watch_common.github_time(pr["updatedAt"]))
        return progress

    def mark_and_close_stale(self, config, pr, old):
        """Explain and mark before closing; neither action counts as new progress."""
        repo, number = config["name"], pr["number"]
        if (not config.get("close_stale", False) or self.dry_run
                or old.get("outcome") == "continuation" or pr["isDraft"]):
            return False
        last_progress = self.stale_progress_at(repo, number, pr, old)
        elapsed = time.time() - last_progress
        if elapsed <= pr_watch_common.STALE_SECONDS:
            return False
        age = int(elapsed // 86400)
        reason = ("This PR has had no substantive progress for more than seven days (%d days since the last "
                  "new commit, review, comment, newly published failure, or automatic repair). It is marked `stale` "
                  "and closed without merging. Reopen it when work resumes; the exact head was not merged." % age)
        result = run(["gh", "pr", "edit", str(number), "--repo", repo, "--add-label", pr_watch_common.STALE_LABEL],
                     timeout=90)
        if result.returncode:
            # GitHub has no built-in `stale` label in every repository. A
            # missing label is a failed marker, not permission to close silently.
            raise WatchError("could not mark the long-inactive PR: " + bounded(result.stderr, 1000))
        self.state.annotate(repo, number, last_progress_at=last_progress,
                            stale_marked_at=int(time.time()), stale_head=pr["headRefOid"],
                            stale_updated_at=pr_watch_common.github_time(pr["updatedAt"]))
        if old.get("stale_notice") != reason:
            self.comment(repo, number, reason)
            self.state.annotate(repo, number, stale_notice=reason)
        latest = pr_snapshot(repo, number)
        if latest["state"] != "OPEN" or latest["isDraft"] or latest["headRefOid"] != pr["headRefOid"]:
            # A push during publication is substantive work, even if it is an
            # old commit. Leave the marked PR open for its next review cycle.
            self.state.annotate(repo, number, stale_head=pr["headRefOid"])
            return False
        marked = self.state.get(repo, number)
        progress = self.stale_progress_at(repo, number, latest, marked, ignore_notice=reason)
        # Only this exact notice is excluded; other comments, reviews and
        # commits still reset the interval. `old` is the pre-mark snapshot, so
        # the marker write cannot make its own timestamp look like new work.
        if progress > last_progress + 1:
            self.state.annotate(repo, number, stale_head=pr["headRefOid"])
            self.state.annotate(repo, number, stale_close_pending=True,
                                last_progress_at=last_progress, stale_activity_at=progress,
                                failure="New substantive activity arrived while the stale notice was published; the PR stays open.")
            return False
        self.state.annotate(repo, number, outcome="stale_close_pending",
                            stale_close_pending=True, semantic=None, verification=None,
                            verification_policy=None, checks=[], success_posted=False,
                            review_posted=False, base_failures=None)
        result = run(["gh", "pr", "close", str(number), "--repo", repo,
                      "--comment", "Closing after the stale notice above: no substantive progress for more than seven days."],
                     timeout=90)
        if result.returncode:
            raise WatchError("could not close the long-inactive PR after its notice: " + bounded(result.stderr, 1000))
        closed = pr_snapshot(repo, number)
        if closed["state"] != "CLOSED":
            raise WatchError("stale-PR close did not reach CLOSED; no stale terminal state was saved")
        self.state.annotate(repo, number, outcome="stale_closed",
                            last_progress_at=last_progress, stale_closed_at=int(time.time()),
                            failure=None)
        self.log("%s#%s closed after %d days without substantive progress" % (repo, number, age))
        self.notify(config, number, pr["headRefOid"], "stale_closed")
        return True

    def human_review_decision(self, repo, number, head, pr_author=None):
        """Fetch and classify real-user reviews bound to this exact head."""
        if self.gh_login is None:
            with self.gh_login_lock:
                if self.gh_login is None:
                    self.gh_login = pr_watch_human.authenticated_login()
        reviews = pr_watch_human.fetch_reviews(repo, number)
        return pr_watch_human.classify_human_reviews(reviews, head, self.gh_login, pr_author=pr_author)

    def human_review_decision_for_pr(self, repo, number, pr):
        """Classify human reviews for the PR snapshot's exact head."""
        head = pr["headRefOid"]
        author = pr.get("author")
        pr_author = author.get("login") if isinstance(author, dict) and isinstance(author.get("login"), str) else None
        return (self.human_review_decision(repo, number, head, pr_author=pr_author)
                if pr_author else self.human_review_decision(repo, number, head))

    def human_review_exempt(self, item, respect_human_reviews, head=None):
        """True only while a valid exact-head approved review suppresses publication/blocking."""
        if not respect_human_reviews or not isinstance(item, dict):
            return False
        if not human_approval_current(item):
            return False
        if head is not None and item.get("head") != head:
            return False
        return True

    def record_human_review_read_failure(self, repo, number, pr, head, evidence_key, error, clear_human=True):
        """Back off from an unavailable review read without losing pending publication."""
        current = self.state.get(repo, number)
        attempts = int(current.get("review_attempts", 0)) + 1
        delay = min(1800, 30 * (2 ** min(attempts - 1, 6)))
        retry = time.time() + delay
        fields = {
            "evidence_key": evidence_key or current.get("evidence_key"),
            "outcome": "retry", "retry_reason": "semantic_review",
            "review_attempts": attempts, "retry_after": retry,
            "failure": str(error),
        }
        live_base = pr.get("baseRefOid") if isinstance(pr, dict) else None
        if isinstance(live_base, str) and live_base:
            fields["base"] = live_base
        elif current.get("base"):
            fields["base"] = current["base"]
        cached_human = (current.get("semantic_source") == "human"
                        or current.get("human_review") is not None)
        if clear_human and cached_human:
            fields.update({
                "semantic": None, "findings": [], "semantic_source": None,
                "human_review": None, "review_fingerprint": None,
                "review_posted": False, "success_posted": False,
                "published_findings": [], "published_fingerprint": None,
            })
        return self.state.put(repo, number, head, **fields)

    def confirm_human_approval_before_merge(self, repo, number, pr, current):
        """Reclassify the live exact-head human approval inside the merge lock.

        A withdrawn approval or an unreadable review state fails closed: no
        merge happens, the human semantic evidence is removed, and pending
        publication plus same-head P0/P1 blocking resume.
        """
        if not self.human_reviews_allowed(repo):
            return True
        if not (isinstance(current, dict)
                and current.get("semantic_source") == "human"
                and human_approval_current(current)):
            return True
        head = pr["headRefOid"]
        evidence_key = current.get("evidence_key") or exact_evidence_key(
            repo, number, pr["baseRefOid"], head)
        try:
            decision = self.human_review_decision_for_pr(repo, number, pr)
        except WatchError as error:
            self.record_human_review_read_failure(
                repo, number, pr, head, evidence_key, error, clear_human=True)
            self.log("%s#%s human review recheck failed before merge; merge aborted: %s" % (
                repo, number, bounded(error, 500)))
            return False
        kind = decision.get("decision") if isinstance(decision, dict) else None
        record = decision.get("review") if isinstance(decision, dict) else None
        valid_approved = (
            kind == pr_watch_human.DECISION_APPROVED
            and isinstance(record, dict)
            and record.get("state") == pr_watch_human.APPROVED
            and record.get("commit_id") == head
            and isinstance(record.get("id"), int) and not isinstance(record.get("id"), bool)
            and record["id"] >= 1
            and isinstance(record.get("login"), str) and record["login"].strip()
        )
        if valid_approved:
            cached = current.get("human_review") or {}
            if cached.get("id") != record.get("id"):
                self.state.put(repo, number, head, evidence_key=evidence_key,
                               human_review=record)
            return True
        if kind in (pr_watch_human.DECISION_CHANGES_REQUESTED,
                    pr_watch_human.DECISION_COMMENTED):
            try:
                self.apply_human_review_policy(repo, number, pr, evidence_key, decision=decision)
            except WatchError as error:
                self.record_human_review_read_failure(
                    repo, number, pr, head, evidence_key, error, clear_human=True)
            self.log("%s#%s human review changed before merge; merge aborted" % (repo, number))
            return False
        # Withdrawal or an unparseable approved decision clears the human pass.
        try:
            self.apply_human_review_policy(
                repo, number, pr, evidence_key,
                decision={"decision": pr_watch_human.DECISION_NONE})
        except WatchError as error:
            self.record_human_review_read_failure(
                repo, number, pr, head, evidence_key, error, clear_human=True)
        updated = self.state.get(repo, number)
        if updated.get("semantic_source") == "human" or updated.get("human_review") is not None:
            self.state.put(repo, number, head, evidence_key=evidence_key,
                           base=pr["baseRefOid"], format=FORMAT_VERSION, outcome="reviewing",
                           semantic=None, findings=[], semantic_source=None, human_review=None,
                           review_fingerprint=None, review_posted=False, success_posted=False,
                           published_findings=[], published_fingerprint=None, retry_reason=None)
        self.log("%s#%s exact-head human approval is no longer in force; merge aborted" % (repo, number))
        return False

    def apply_human_review_policy(self, repo, number, pr, evidence_key, decision=None):
        """Apply the opt-in human-review policy before any reviewer call.

        Returns True when the head is parked on a human decision (change
        request or comment-only); an approval records human-sourced semantic
        evidence and returns False so the normal verification and merge gates
        continue. A head without a qualifying human review returns False and
        gets the watcher's own semantic review unchanged.
        """
        head = pr["headRefOid"]
        current = self.state.get(repo, number)
        current_pending = pending_publication(current)
        has_explicit_pending = (
            isinstance(current.get("pending_findings"), list)
            or bool(current_pending and current_pending.get("head") == head
                    and guide_evidence_current(current)))
        manual_block = published_manual_blocking(current, head=head, evidence_key=evidence_key)
        if (current.get("head") == head and current.get("evidence_key") == evidence_key
                and current.get("format") == FORMAT_VERSION
                and has_inherited_human_source(current)):
            current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                     base=pr["baseRefOid"], format=FORMAT_VERSION,
                                     semantic_source=None, human_review=None)
        if (current.get("head") == head and current.get("evidence_key") == evidence_key
                and current.get("format") == FORMAT_VERSION
                and current.get("semantic_source") != "human"
                and current.get("semantic") in ("passed", "findings")
                and not has_explicit_pending
                and not manual_block):
            # Valid exact-head watcher evidence already exists; never override it.
            # Human evidence instead tracks later reviews on the same head. A
            # published manual-resolution block is still rechecked so a trusted
            # exact-head human decision can park or approve it.
            return False
        if decision is None:
            decision = self.human_review_decision_for_pr(repo, number, pr)
        kind = decision["decision"]
        if kind == pr_watch_human.DECISION_NONE:
            if (current.get("head") == head and current.get("evidence_key") == evidence_key
                    and current.get("format") == FORMAT_VERSION
                    and current.get("semantic_source") == "human"):
                # A dismissal or superseding neutral state removes the human pass.
                # Keep exact-head verification, but require the normal AI review.
                self.state.put(repo, number, head, evidence_key=evidence_key,
                               base=pr["baseRefOid"], format=FORMAT_VERSION, outcome="reviewing",
                               semantic=None, findings=[], semantic_source=None, human_review=None,
                               review_fingerprint=None, review_posted=False, success_posted=False,
                               published_findings=[], published_fingerprint=None, retry_reason=None)
            return False
        record = decision["review"]
        if kind == pr_watch_human.DECISION_APPROVED:
            # No reviewer call and no watcher review/comment for this head: the
            # human review is the semantic credential; every later gate still runs.
            # Same-head pending publication and blocking records are kept intact
            # so revoking approval or disabling the policy restores them.
            self.state.put(repo, number, head, evidence_key=evidence_key,
                           base=pr["baseRefOid"], format=FORMAT_VERSION, outcome="reviewed",
                           semantic="passed", findings=[], semantic_source="human",
                           human_review=record, review_attempts=0, retry_reason=None,
                           review_fingerprint=None, published_fingerprint=None,
                           review_posted=not self.dry_run, success_posted=not self.dry_run)
            self.log("%s#%s uses human %s review %s on %s; skipping the watcher semantic review" %
                     (repo, number, record["state"], record["id"], head[:9]))
            return False
        outcome = ("human_changes_requested" if kind == pr_watch_human.DECISION_CHANGES_REQUESTED
                   else "human_commented")
        if (current.get("head") == head and current.get("evidence_key") == evidence_key
                and current.get("outcome") == outcome
                and (current.get("human_review") or {}).get("id") == record["id"]):
            # Already parked on this exact decision; do not churn state each poll.
            return True
        self.state.put(repo, number, head, evidence_key=evidence_key,
                       base=pr["baseRefOid"], format=FORMAT_VERSION, outcome=outcome,
                       semantic=None, findings=[], semantic_source="human", human_review=record,
                       review_fingerprint=None, review_posted=False, success_posted=False,
                       published_findings=[], published_fingerprint=None, retry_reason=None)
        self.log("%s#%s parked on human %s review %s on %s; no watcher semantic review or merge" %
                 (repo, number, record["state"], record["id"], head[:9]))
        return True

    def semantic_review(self, repo, pr, worktree):
        """Only actual model calls consume the dedicated reviewer pool.

        PR reads, checkout preparation, publication and merging remain on the
        lifecycle workers and never consume a reviewer slot. Submitting to the
        unbounded ready queue refills a slot as soon as a reviewer returns.
        """
        if self.review_executor is None:
            with self.review_executor_lock:
                if self.review_executor is None:
                    self.review_executor = ThreadPoolExecutor(
                        max_workers=self.config.get("reviewer_concurrency", 16),
                        thread_name_prefix="semantic-reviewer")
        return self.review_executor.submit(
            semantic_review, repo, pr, worktree, self.config["reviewer"]).result()

    def revalidate_review_evidence(self, repo, number, pr, head, evidence_key, old):
        """Invalidate old-loader watcher semantic passes on every recoverable entry point."""
        if old.get("head") != head or old.get("format") != FORMAT_VERSION:
            return old
        allow_human = self.human_reviews_allowed(repo)
        if has_inherited_human_source(old):
            sync = {}
            if old.get("evidence_key"):
                sync["evidence_key"] = old["evidence_key"]
            if old.get("base"):
                sync["base"] = old["base"]
            old = self.state.put(repo, number, head, semantic_source=None,
                                 human_review=None, **sync)
        retry_value = merge_retry_deadline(old)
        if retry_value is not None and (
                old.get("merge_retry_after") != retry_value or old.get("retry_after") != retry_value):
            sync = {"retry_after": retry_value, "merge_retry_after": retry_value}
            if old.get("evidence_key"):
                sync["evidence_key"] = old["evidence_key"]
            if old.get("base"):
                sync["base"] = old["base"]
            old = self.state.put(repo, number, head, **sync)
        stored_key = old.get("evidence_key")
        if stored_key:
            if stored_key != evidence_key:
                return old
        else:
            if old.get("base") not in (None, pr["baseRefOid"]):
                return old
            if old.get("base") == pr["baseRefOid"]:
                # First bind of a legacy record on the same head/base keeps its pause locks.
                old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                     base=pr["baseRefOid"], format=FORMAT_VERSION)
        if not stale_review_guide_evidence(old, respect_human_reviews=allow_human):
            return old
        pending = pending_publication(old)
        merge_retry_after = latest_deadline(
            old.get("merge_retry_after"),
            old.get("retry_after") if old.get("outcome") == "merge_failed" else None)
        merge_failure = old.get("merge_failure")
        if not merge_failure and old.get("outcome") == "merge_failed":
            merge_failure = old.get("failure")
        fields = {
            "evidence_key": evidence_key, "base": pr["baseRefOid"],
            "format": FORMAT_VERSION, "outcome": "retry", "retry_after": 0,
            "retry_reason": "semantic_review", "semantic": None, "findings": None,
            "review_fingerprint": None, "review_posted": False, "published_findings": None,
            "published_fingerprint": None, "success_posted": False, "review_attempts": 0,
            "publication_attempts": 0, "review_guide_policy": None, "blocking_policy": None,
            "semantic_credential": None, "semantic_source": None, "human_review": None,
            "merge_failure": merge_failure, "merge_retry_after": merge_retry_after,
        }
        if pending:
            pending_retry = pending["retry_after"] if valid_retry_deadline(pending["retry_after"]) else 0
            fields.update({
                "retry_after": pending_retry,
                "findings": list(pending["findings"]),
                "publication_attempts": pending["attempts"],
                "pending_findings": list(pending["findings"]),
                "pending_publication_head": pending["head"],
                "pending_publication_base": pending["base"],
                "pending_publication_attempts": pending["attempts"],
                "pending_publication_retry_after": pending["retry_after"],
            })
        return self.state.put(repo, number, head, **fields)

    def merge_refusal_locked(self, record, pr):
        """A prior merge refusal or verifier/infra pause keeps its original unlock rule."""
        if not isinstance(record, dict):
            return False
        if record.get("head") not in (None, pr["headRefOid"]):
            return False
        if record.get("merge_verify_blocked"):
            return record.get("base") == pr["baseRefOid"]
        if record.get("blocking"):
            return True
        return False

    def merge_retry_locked(self, record, pr):
        """A prior merge refusal/infrastructure pause or head-level backoff still locks."""
        if self.merge_refusal_locked(record, pr):
            return True
        if not isinstance(record, dict) or record.get("head") not in (None, pr["headRefOid"]):
            return False
        merge_retry_after = record.get("merge_retry_after")
        if (merge_retry_after is None and record.get("outcome") == "merge_failed"
                and not record.get("merge_verify_blocked") and not record.get("blocking")):
            merge_retry_after = record.get("retry_after")
        return valid_retry_deadline(merge_retry_after) and merge_retry_after > time.time()

    def retain_success_publication_failure(self, repo, number, head, evidence_key, old, error):
        """Keep completed evidence while backing off from a failed success review publication."""
        retry = time.time() + 60
        fields = {"evidence_key": evidence_key,
                  "outcome": old.get("outcome", "passed"),
                  "retry_after": retry, "success_posted": False,
                  "failure": str(error)}
        if old.get("outcome") == "merge_failed":
            prior = old.get("merge_retry_after")
            if valid_retry_deadline(prior) and prior > retry:
                retry = prior
            fields["retry_after"] = retry
            fields["merge_retry_after"] = retry
        return self.state.put(repo, number, head, **fields)

    def record_merge_retry_failure(self, repo, number, head, evidence_key, error):
        """Record a recoverable diagnostic when a direct merge retry is refused."""
        attempts = int(self.state.get(repo, number).get("review_attempts", 0)) + 1
        delay = min(1800, 30 * (2 ** min(attempts - 1, 6)))
        retry = time.time() + delay
        return self.state.put(repo, number, head, evidence_key=evidence_key,
                              outcome="merge_failed", review_attempts=attempts,
                              retry_after=retry, merge_retry_after=retry,
                              failure=str(error), merge_failure=str(error))

    def pause_merge_locked(self, repo, number, head, evidence_key, current, pr):
        """Persist an explicit paused merge_failed record after revalidation review."""
        fields = {"evidence_key": evidence_key, "base": pr["baseRefOid"],
                  "format": FORMAT_VERSION, "outcome": "merge_failed",
                  "blocking": bool(current.get("blocking"))}
        merge_retry_after = current.get("merge_retry_after")
        if valid_retry_deadline(merge_retry_after) and merge_retry_after > time.time():
            fields["retry_after"] = merge_retry_after
        if current.get("merge_verify_blocked"):
            fields["merge_verify_blocked"] = True
        merge_failure = current.get("merge_failure")
        if not merge_failure and (current.get("blocking") or current.get("merge_verify_blocked")
                                  or "retry_after" in fields):
            merge_failure = current.get("failure")
        if merge_failure:
            fields["merge_failure"] = merge_failure
            fields["failure"] = merge_failure
        return self.state.put(repo, number, head, **fields)

    def process(self, repo, number):
        config = self.repositories[repo]
        key = (repo, number)
        self.phase(key, "reading PR")
        try:
            pr = pr_snapshot(repo, number)
        except WatchError as error:
            self.log("%s#%s snapshot unavailable; no state or merge decision: %s" % (repo, number, bounded(error, 500)))
            return
        if pr["baseRefName"] != config["base"] or pr["state"] != "OPEN" or pr["isDraft"]:
            return
        head = pr["headRefOid"]
        old = self.state.get(repo, number)
        if isinstance(old, dict) and old.get(STATE_CORRUPTION_FIELD):
            self.log("%s#%s persisted unresolved-blocking data is malformed; pausing this PR without review or merge" % (repo, number))
            return False
        # A continuation covers the fork head even as the base branch advances.
        if old.get("outcome") == "continuation" and old.get("head") == head:
            return
        evidence_key = repo + "#" + str(number) + "@" + pr["baseRefOid"] + ".." + head
        old = self.revalidate_review_evidence(repo, number, pr, head, evidence_key, old)
        if old.get("head") == head:
            updated = self.retry_pending_merge_notice(repo, number, pr, head, old)
            if updated is None:
                return False
            old = updated
        allow_human = self.human_reviews_allowed(repo)
        if old.get("head") == head and old.get("format") == FORMAT_VERSION and not config.get("close_stale", False):
            if (valid_retry_deadline(old.get("retry_after"))
                    and old["retry_after"] > time.time()
                    and old.get("verification_policy") == VERIFICATION_POLICY_VERSION):
                return
            if old.get("outcome") in ("merged", "repair_published"):
                return
            if old.get("repair_exhausted") and old.get("failure_posted"):
                return
            if old.get("outcome") == "merge_failed" and old.get("blocking") \
                    and not (old.get("findings") and not old.get("review_posted")):
                if not old.get("merge_verify_blocked") or old.get("base") == pr["baseRefOid"]:
                    return
            if old.get("outcome") == "findings" and old.get("semantic") == "findings" \
                    and old.get("review_posted") and not config["merge"] \
                    and blocking_findings(old.get("findings", [])):
                return
            if old.get("outcome") == "findings" and old.get("semantic") == "findings" \
                    and old.get("review_posted") \
                    and manual_repair_blocking_findings(old.get("findings", [])) \
                    and not self.human_reviews_allowed(repo):
                return
        if old.get("outcome") in ("stale_closed", "stale_close_pending"):
            # Closing or an interrupted close invalidates the old approval.
            # A later reopen must produce new semantic and verification evidence.
            self.state.annotate(repo, number, outcome="retry", semantic=None,
                                verification=None, verification_policy=None,
                                checks=[], success_posted=False, review_posted=False,
                                published_findings=[], published_fingerprint=None,
                                base_failures=None, retry_reason=None, retry_after=0)
            old = self.state.get(repo, number)
        try:
            if self.mark_and_close_stale(config, pr, old):
                return
        except WatchError as error:
            # Marking, commenting and closing are independent GitHub writes.
            # A partial notice never proves that the PR was actually closed.
            self.state.annotate(repo, number,
                                stale_close_failure=str(error),
                                stale_close_attempts=int(old.get("stale_close_attempts", 0)) + 1)
            self.log("%s#%s stale-PR cleanup failed; no merge was attempted: %s" % (
                repo, number, bounded(error, 500)))
            return
        latest = self.state.get(repo, number)
        pending_now = pending_publication(latest)
        if (pending_now and pending_now.get("head") == head
                and latest.get("head") not in (None, head)):
            # Returning to the pending head (A -> B -> A): rebind atomically to
            # the real head, discard the other head's evidence and restore this
            # head's unresolved blocking record while keeping its pending task.
            latest = self.state.put(
                repo, number, head, base=pr["baseRefOid"], evidence_key=evidence_key,
                format=FORMAT_VERSION, outcome="retry", retry_reason="semantic_review",
                retry_after=0, verification=None, verification_policy=None, checks=[],
                base_failures=None, repair_rounds=int(latest.get("repair_rounds", 0)))
        human_checked = False
        if config.get("respect_human_reviews"):
            if pending_publication(self.state.get(repo, number)):
                human_checked = True
                try:
                    if self.apply_human_review_policy(repo, number, pr, evidence_key):
                        return False
                except WatchError as error:
                    # Pending work must survive an unavailable human read with
                    # a bounded semantic/human retry backoff, never an escape.
                    self.record_human_review_read_failure(
                        repo, number, pr, head, evidence_key, error, clear_human=True)
                    self.log("%s#%s human review read failed while findings are pending; backing off: %s" % (
                        repo, number, bounded(error, 500)))
                    return False
                old = self.state.get(repo, number)
        latest = self.state.get(repo, number)
        pending = pending_publication(latest)
        if pending and pending.get("head") == head and config.get("respect_human_reviews") and human_approval_current(latest):
            # A valid exact-head human approval exempts this head; keep its
            # same-head pending findings and blocking records for later.
            pending = None
        pending_head = None
        pending_same_head = False
        pending_old_failed = False
        if pending:
            if self.dry_run:
                return False
            pending_head = pending.get("head") or latest.get("head") or head
            pending_same_head = pending_head == head
            pending_retry = pending["retry_after"]
            if valid_retry_deadline(pending_retry) and pending_retry > time.time():
                if pending_same_head:
                    return False
                # An older head's grouped publication has its own retry window
                # and must not hold the current head's review or merge.
                pending = None
        if pending:
            inline = (pending_same_head and pending.get("base") == pr["baseRefOid"])
            pending_pr = pr if inline else {
                "head": pending_head, "headRefOid": pending_head,
                "base": pending.get("base") or latest.get("base") or pr["baseRefOid"],
            }
            legacy_pending = (latest.get("findings") == list(pending["findings"])
                              and not latest.get("review_posted")
                              and latest.get("semantic") in ("passed", "findings"))
            planned_findings = self.filter_findings_for_publication(
                repo, number, pending_head, pending["findings"], inline=inline)
            posted_result = []
            if planned_findings:
                try:
                    if inline:
                        posted_result = self.comment_findings(repo, number, pending_pr, planned_findings)
                    else:
                        posted_result = self.comment_findings(repo, number, pending_pr, planned_findings, inline=False)
                except WatchError as error:
                    attempts = int(pending["attempts"]) + 1
                    retry = time.time() + min(1800, 60 * (2 ** min(attempts - 1, 5)))
                    if not pending_same_head:
                        # Old-head grouped delivery is independent from the
                        # current head: update only its pending retry record,
                        # never the current head's outcome/deadlines.
                        self.state.put(
                            repo, number, latest.get("head") or head,
                            pending_findings=list(pending["findings"]),
                            pending_publication_head=pending.get("head"),
                            pending_publication_base=pending.get("base"),
                            pending_publication_attempts=attempts,
                            pending_publication_retry_after=retry)
                        self.log("%s#%s older-head grouped findings publication failed; keeping its independent retry: %s" % (
                            repo, number, bounded(error, 500)))
                        pending_old_failed = True
                    else:
                        merge_failure = latest.get("merge_failure")
                        if not merge_failure and (latest.get("blocking") or latest.get("merge_verify_blocked")
                                                  or latest.get("merge_retry_after") is not None):
                            merge_failure = latest.get("failure")
                        if latest.get("semantic") in ("passed", "findings"):
                            outcome = latest.get("outcome") if latest.get("outcome") in ("merge_failed", "reviewed") else "reviewed"
                        else:
                            outcome = "retry"
                        fields = {
                            "evidence_key": latest.get("evidence_key") or evidence_key,
                            "outcome": outcome, "review_posted": False,
                            "publication_attempts": attempts,
                            "retry_after": retry, "failure": str(error), "merge_failure": merge_failure,
                            "pending_findings": list(pending["findings"]),
                            "pending_publication_head": pending.get("head"),
                            "pending_publication_base": pending.get("base"),
                            "pending_publication_attempts": attempts,
                            "pending_publication_retry_after": retry,
                        }
                        if latest.get("base"):
                            fields["base"] = latest["base"]
                        if outcome == "retry":
                            fields["retry_reason"] = latest.get("retry_reason") or "semantic_review"
                        self.state.put(repo, number, latest.get("head") or head, **fields)
                        self.log("%s#%s findings publication failed; preserving the completed review: %s" % (
                            repo, number, bounded(error, 500)))
                        return False
            if pending_old_failed:
                old = self.state.get(repo, number)
            else:
                posted_findings = posted_result if isinstance(posted_result, list) else planned_findings
                if not inline and posted_findings:
                    self.record_review_publication(repo, number, pending_pr, posted_findings, posted=True)
                clear_pending = {field: None for field in PENDING_PUBLICATION_FIELDS}
                existing_carried = unresolved_blocking_findings_for_head(latest, head)
                pending_carried = blocking_findings(pending["findings"]) if pending_same_head else []
                carried = merge_finding_lists(existing_carried, pending_carried)
                state_published = posted_findings or (latest.get("published_findings") or [])
                if not pending_same_head:
                    latest = self.state.put(repo, number, latest.get("head") or head,
                                            evidence_key=latest.get("evidence_key"),
                                            **clear_pending)
                    old = latest
                elif carried and not legacy_pending:
                    current_findings = latest.get("findings") if isinstance(latest.get("findings"), list) else []
                    combined = merge_finding_lists(current_findings, carried)
                    fields = {
                        "evidence_key": latest.get("evidence_key") or evidence_key,
                        "outcome": "retry", "retry_reason": "semantic_review", "retry_after": 0,
                        "semantic": None, "findings": combined,
                        "review_fingerprint": None, "semantic_credential": None,
                        "review_guide_policy": None, "blocking_policy": None,
                        "semantic_source": None, "human_review": None,
                        "review_posted": True, "published_findings": state_published,
                        "published_fingerprint": latest.get("review_fingerprint"),
                        "review_attempts": 0, "publication_attempts": 0,
                        "unresolved_blocking_findings": carried,
                    }
                    fields.update(clear_pending)
                    latest = self.state.put(repo, number, latest.get("head") or head, **fields)
                    old = latest
                else:
                    if not legacy_pending:
                        clear_pending["publication_attempts"] = 0
                    if carried:
                        clear_pending["unresolved_blocking_findings"] = carried
                    latest = self.state.put(
                        repo, number, latest.get("head") or head,
                        evidence_key=latest.get("evidence_key") or evidence_key,
                        review_posted=True, published_findings=state_published,
                        published_fingerprint=latest.get("review_fingerprint"),
                        **clear_pending)
                    old = latest
                    if (latest.get("outcome") == "reviewed"
                            and merge_evidence_ready(latest, repo, number, pr, respect_human_reviews=allow_human)
                            and self.merge_retry_locked(latest, pr)):
                        self.pause_merge_locked(repo, number, head, evidence_key, latest, pr)
                        return False
        latest = self.state.get(repo, number)
        if (latest.get("outcome") == "merge_failed"
                and latest.get("head") == head and latest.get("format") == FORMAT_VERSION
                and latest.get("semantic") == "passed"
                and (latest.get("semantic_source") != "human" or not config.get("respect_human_reviews"))
                and not stale_review_guide_evidence(latest, respect_human_reviews=allow_human)
                and not (latest.get("findings") and not latest.get("review_posted"))
                and self.merge_retry_locked(latest, pr)):
            return
        evidence_key = repo + "#" + str(number) + "@" + pr["baseRefOid"] + ".." + head
        if not pending_old_failed and old.get("evidence_key") != evidence_key:
            previous = old
            history = self.state.data.get("finding_publications", {}).get(repo + "#" + str(number), {}).get(previous.get("head"), {})
            published_anchors = {finding_anchor(f) for f in history.get("published_findings") or [] if valid_finding(f)}
            previous_findings = [f for f in previous.get("findings") or [] if valid_finding(f)]
            human_exempt_previous = self.human_review_exempt(
                previous, config.get("respect_human_reviews"), head)
            unpublished = (not human_exempt_previous and previous.get("head") and previous_findings
                           and not all(finding_anchor(f) in published_anchors for f in previous_findings)
                           and not (previous.get("review_posted") and
                                   previous.get("published_findings", previous_findings) == previous_findings))
            if unpublished and not self.dry_run:
                previous_pending = pending_publication(previous)
                publication_attempts = 0
                publication_retry = 0
                if previous_pending:
                    publication_attempts = previous_pending["attempts"]
                    publication_retry = previous_pending["retry_after"]
                else:
                    attempts_value = previous.get("publication_attempts", 0)
                    if (isinstance(attempts_value, int) and not isinstance(attempts_value, bool)
                            and attempts_value > 0):
                        publication_attempts = attempts_value
                        retry_value = stored_deadline(previous.get("retry_after"))
                        publication_retry = retry_value if retry_value is not None else 0
                publication_backoff = (
                    publication_attempts > 0 and valid_retry_deadline(publication_retry)
                    and publication_retry > time.time())
                if publication_backoff:
                    # Only an actual publication failure owns a backoff window.
                    # Keep it as an independent pending task and never hold the
                    # new head's review or merge on the old head's deadline.
                    pending_findings = (list(previous_pending["findings"])
                                        if previous_pending else previous_findings)
                    pending_fields = {
                        "pending_findings": pending_findings,
                        "pending_publication_head": previous.get("head") or head,
                        "pending_publication_base": previous.get("base") or pr["baseRefOid"],
                        "pending_publication_attempts": publication_attempts,
                        "pending_publication_retry_after": publication_retry,
                    }
                    sync = {}
                    if previous.get("evidence_key"):
                        sync["evidence_key"] = previous["evidence_key"]
                    if previous.get("base"):
                        sync["base"] = previous["base"]
                    self.state.put(repo, number, previous.get("head") or head,
                                   **sync, **pending_fields)
                    self.log("%s#%s older-head grouped findings keep their publication backoff; reviewing the new head" % (
                        repo, number))
                else:
                    # A changed head invalidates line anchors, not the usefulness
                    # of the complete old review. Publish it once as grouped text,
                    # then review the new head independently. An old verification
                    # or merge backoff alone is never a publication backoff.
                    planned_findings = self.filter_findings_for_publication(
                        repo, number, previous.get("head") or head, previous_findings, inline=False)
                    posted_result = []
                    if planned_findings:
                        try:
                            posted_result = self.comment_findings(repo, number, previous, planned_findings, inline=False)
                        except WatchError as error:
                            attempts = publication_attempts + 1
                            retry = time.time() + min(1800, 60 * (2 ** min(attempts - 1, 5)))
                            fields = {"outcome": previous.get("outcome", "reviewed"),
                                      "review_posted": False,
                                      "publication_attempts": attempts,
                                      "retry_after": retry, "failure": str(error)}
                            if previous.get("evidence_key"):
                                fields["evidence_key"] = previous["evidence_key"]
                            if previous.get("base"):
                                fields["base"] = previous["base"]
                            if previous.get("outcome") == "merge_failed":
                                fields["merge_retry_after"] = retry
                            if previous_findings:
                                fields.update({
                                    "pending_findings": list(previous_findings),
                                    "pending_publication_head": previous.get("head") or head,
                                    "pending_publication_base": previous.get("base") or pr["baseRefOid"],
                                    "pending_publication_attempts": attempts,
                                    "pending_publication_retry_after": retry,
                                })
                            self.state.put(repo, number, previous.get("head") or head, **fields)
                            self.log("%s#%s grouped findings publication failed; preserving the previous review: %s" % (
                                repo, number, bounded(error, 500)))
                            return False
                    posted_findings = posted_result if isinstance(posted_result, list) else planned_findings
                    if posted_findings:
                        self.record_review_publication(repo, number, previous, posted_findings, posted=True)
                        published_fields = {
                            "review_posted": True,
                            "published_findings": posted_findings,
                            "published_fingerprint": previous.get("review_fingerprint"),
                        }
                        if previous.get("evidence_key"):
                            published_fields["evidence_key"] = previous["evidence_key"]
                        if previous.get("base"):
                            published_fields["base"] = previous["base"]
                        self.state.put(repo, number, previous.get("head") or head, **published_fields)
            old = {"repair_rounds": int(previous.get("repair_rounds", 0))}
        if (old.get("head") == head and old.get("format") == FORMAT_VERSION
                and old.get("retry_reason") not in ("semantic_review", "verification_repair", "semantic_repair", "base_update")
                and old.get("verification_policy") != VERIFICATION_POLICY_VERSION
                and old.get("verification") not in ("passed", "base_failure")
                and not old.get("repair_exhausted")
                and old.get("outcome") not in ("merged", "continuation", "findings", "repair_comment_pending", "reviewed",
                                               "human_changes_requested", "human_commented")):
            # A prerequisite failure is not evidence against this exact head.
            # Retry only its verification under the new policy. Completed gates,
            # published findings and exhausted repair budgets keep their meaning.
            old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                 verification_policy=VERIFICATION_POLICY_VERSION,
                                 outcome="retry", retry_after=0,
                                 repair_rounds=int(old.get("repair_rounds", 0)),
                                 repair_attempts=0, review_attempts=0,
                                 semantic=old.get("semantic"), findings=old.get("findings", []),
                                 review_fingerprint=old.get("review_fingerprint"),
                                 semantic_credential=old.get("semantic_credential"),
                                 review_posted=old.get("review_posted", False),
                                 base=pr["baseRefOid"], format=FORMAT_VERSION)
        if (old.get("head") == head and old.get("evidence_key") == evidence_key
                and valid_retry_deadline(old.get("retry_after"))
                and old["retry_after"] > time.time()):
            return
        if old.get("head") == head and old.get("evidence_key") == evidence_key \
                and old.get("retry_reason") in ("semantic_review", "verification_repair", "semantic_repair", "base_update") \
                and ((old.get("retry_reason") == "semantic_review" and int(old.get("review_attempts", 0)) >= INFRASTRUCTURE_ATTEMPT_LIMIT)
                     or (old.get("retry_reason") in ("verification_repair", "semantic_repair", "base_update")
                         and int(old.get("repair_attempts", 0)) >= INFRASTRUCTURE_ATTEMPT_LIMIT)):
            # The completed backoff permits a fresh independent attempt budget.
            old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                 review_attempts=0, repair_attempts=0, retry_after=0)
        if pr.get("isCrossRepository"):
            # Skip review when another continuation already contains this head.
            # A failed lookup raises so a later poll can retry it.
            existing = pr_watch_repair.existing_continuation(repo, pr)
            if existing:
                self.record_continuation(repo, pr, evidence_key, existing, None,
                                         repair_rounds=int(old.get("repair_rounds", 0)), format=FORMAT_VERSION)
                return
        if (old.get("head") == head and old.get("evidence_key") == evidence_key
                and old.get("outcome") == "retry" and old.get("retry_reason") == "failed_verification"):
            # The migration record is a failed verification, not a success to
            # publish. Reuse the bounded repair path with its saved diagnostic.
            worktree = self.worktree(repo, number, pr)
            try:
                return self.repair_verification(config, pr, worktree,
                                                pr_watch_common.VerificationError(old.get("failure") or "recorded verification failure"))
            finally:
                self.remove_worktree(repo, worktree)
        if (old.get("head") == head and old.get("evidence_key") == evidence_key
                and old.get("outcome") == "findings" and old.get("semantic") == "findings" and old.get("review_posted")
                and blocking_findings(old.get("findings", []))
                and not config["merge"]):
            return
        if old.get("outcome") == "repair_comment_pending":
            if old.get("head") != head or old.get("evidence_key") != evidence_key:
                old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                     outcome="retry", retry_after=0, failure=None,
                                     repair_comment_posted=False)
            elif self.dry_run:
                return False
            else:
                reason = old.get("failure") or "The previous repair budget was exhausted without a recorded diagnostic."
                old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                     outcome="repair_comment_pending", repair_comment_posted=False,
                                     failure=reason)
                try:
                    self.comment(repo, number, "The previous repair budget was exhausted. The last failure was:\n\n```text\n%s\n```\n\nThe new three-round budget permits one more repair attempt." % bounded(reason, 12000))
                except WatchError as error:
                    self.state.put(repo, number, head, evidence_key=evidence_key,
                                   outcome="repair_comment_pending", repair_comment_posted=False,
                                   comment_failure=str(error), failure=reason)
                    return False
                old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                     outcome="retry", retry_after=0, failure=None,
                                     repair_comment_posted=True)
            old = self.revalidate_review_evidence(repo, number, pr, head, evidence_key, old)
        if old.get("outcome") in ("repair_published", "base_updated") \
                and old.get("head") == head and old.get("evidence_key") == evidence_key:
            return
        if old.get("outcome") == "base_comment_pending":
            if not self.dry_run:
                self.comment(repo, number, "The failed test(s) also fail on a clean main checkout and are not attributed to this PR. The watcher will continue the remaining gates without claiming those failing tests passed.\n\n```text\n%s\n```" %
                             bounded(old.get("failure", ""), 6000))
            old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                 outcome="passed_with_base_failures", review_posted=old.get("review_posted", False),
                                 verification=old.get("verification"), checks=old.get("checks", []),
                                 base_failures=old.get("base_failures"), base_comment_posted=True)
        if old.get("repair_exhausted") and old.get("evidence_key") == evidence_key:
            if not old.get("failure_posted"):
                self.exhaust_repair(repo, number, pr, evidence_key, old.get("failure"))
            return
        if old.get("repair_exhausted") and old.get("head") == head:
            # Legacy records may predate evidence keys. Bind them to the
            # current exact head only for terminal-comment publication.
            if old.get("base") == pr["baseRefOid"]:
                self.state.put(repo, number, head, evidence_key=evidence_key,
                               base=pr["baseRefOid"], outcome="repair_exhausted",
                               repair_exhausted=True)
                self.exhaust_repair(repo, number, pr, evidence_key, old.get("failure"))
            return
        if (old.get("head") == head and old.get("evidence_key") == evidence_key
                and old.get("format") == FORMAT_VERSION and old.get("outcome") == "reviewed"
                and old.get("semantic") in ("findings", "passed") and old.get("findings")
                and not self.human_review_exempt(old, config.get("respect_human_reviews"), head)):
            if self.dry_run:
                return False
            if not old.get("review_posted"):
                posted = self.comment_findings(repo, number, pr, old["findings"])
                published = posted if isinstance(posted, list) else old["findings"]
                old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                     review_posted=True, published_findings=published,
                                     published_fingerprint=old.get("review_fingerprint"))
            if not config["merge"] and old.get("semantic") == "findings":
                old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                     outcome="findings")
                return False
            if old.get("semantic") == "passed":
                old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                     outcome="passed_with_findings")
            else:
                old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                     outcome="findings")
        if (old.get("head") == head and old.get("evidence_key") == evidence_key
                and old.get("format") == FORMAT_VERSION and old.get("outcome") == "retry"
                and old.get("semantic") == "passed" and old.get("retry_reason") != "verification_repair"
                and old.get("verification") in ("passed", "base_failure")
                and not blocking_findings(old.get("findings", []))):
            # A completed retry retains valid exact-head evidence. Normalize
            # it into the existing publication path instead of verifying in a
            # loop merely because an infrastructure retry once set `retry`.
            if old.get("verification") == "base_failure":
                outcome = "passed_with_base_failures"
            else:
                outcome = "passed_with_findings" if old.get("findings") else "passed"
            old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                 outcome=outcome, retry_reason=None, retry_after=0)
        # Only human evidence resuming verification or merging follows later same-head reviews.
        if old.get("head") == head and old.get("evidence_key") == evidence_key and old.get("format") == FORMAT_VERSION \
                and (old.get("semantic_source") != "human" or old.get("outcome") not in
                     ("passed", "passed_with_base_failures", "passed_with_findings", "retry", "reviewed")) \
                and old.get("outcome") in ("findings", "failed", "merged", "passed", "passed_with_base_failures", "passed_with_findings", "repairing", "retry", "reviewed") \
                and (old.get("outcome") != "retry" or old.get("semantic") == "passed" and old.get("verification") in ("passed", "base_failure") and old.get("retry_reason") != "verification_repair") \
                and (old.get("outcome") not in ("passed", "passed_with_base_failures", "passed_with_findings")
                     or old.get("verification") in ("passed", "base_failure")) \
                and not blocking_findings(old.get("findings", [])):
            if old.get("outcome") == "merged":
                return
            if self.dry_run:
                return
            if old.get("review_posted") and not config["merge"] and old.get("verification") in ("passed", "base_failure"):
                return
            if old.get("review_posted") and not (old.get("outcome") == "passed_with_base_failures"
                                                and old.get("semantic") == "passed") \
                    and not (old.get("outcome") in ("passed_with_findings", "passed") and not old.get("success_posted")) \
                    and old.get("outcome") != "reviewed" \
                    and not (old.get("outcome") == "findings" and old.get("semantic") == "findings" and config["merge"]) \
                    and old.get("outcome") != "repairing" \
                    and not (old.get("outcome") == "passed_with_findings" and old.get("verification") in ("passed", "base_failure")
                             and not blocking_findings(old.get("findings", []))) \
                    and not (old.get("outcome") == "passed_with_findings" and old.get("merge_attempts", 0) > 0
                             and not old.get("success_posted")):
                return
            if old.get("outcome") in ("passed", "passed_with_base_failures", "passed_with_findings") \
                    and old.get("format") == FORMAT_VERSION and old.get("semantic") == "passed" \
                    and not blocking_findings(old.get("findings", [])) \
                    and old.get("verification") in ("passed", "base_failure") and old.get("success_posted") and config["merge"]:
                if (old.get("merge_attempts", 0) > 0 and valid_retry_deadline(old.get("retry_after"))
                        and old["retry_after"] > time.time()):
                    return
                if self.merge_retry_locked(old, pr):
                    self.pause_merge_locked(repo, number, head, evidence_key, old, pr)
                    self.log("%s#%s previous merge refusal or pause still locks this base" % (repo, number))
                    return
                with self.merging(repo):
                    current_pr = pr_snapshot(repo, number)
                    if current_pr["headRefOid"] != head or current_pr["baseRefOid"] != pr["baseRefOid"] \
                            or not self.mergeable(current_pr):
                        return
                    if config.get("require_issue_link", True) and not linked_issue(current_pr["body"], repo):
                        raise WatchError("PR has no linked issue; not merged")
                    if not self.confirm_human_approval_before_merge(
                            repo, number, current_pr, self.state.get(repo, number)):
                        return
                    self.finish_merge(config, current_pr, old)
                return
            if old.get("outcome") in ("passed", "passed_with_base_failures", "passed_with_findings") \
                    and old.get("format") == FORMAT_VERSION and old.get("semantic") == "passed" \
                    and not blocking_findings(old.get("findings", [])) \
                    and old.get("verification") in ("passed", "base_failure") and not old.get("success_posted") and config["merge"]:
                if old.get("findings") and not old.get("review_posted"):
                    published = old.get("published_findings", [])
                    posted = None
                    if published != old["findings"]:
                        posted = self.comment_findings(repo, number, pr, old["findings"])
                    published = posted if isinstance(posted, list) else old["findings"]
                    old = self.state.put(repo, number, head, evidence_key=evidence_key,
                                         review_posted=True, published_findings=published,
                                         published_fingerprint=old.get("review_fingerprint"))
                if self.merge_retry_locked(old, pr):
                    self.pause_merge_locked(repo, number, head, evidence_key, old, pr)
                    self.log("%s#%s previous merge refusal or pause still locks this base" % (repo, number))
                    return
                with self.merging(repo):
                    current_pr = pr_snapshot(repo, number)
                    if current_pr["headRefOid"] != head or current_pr["baseRefOid"] != pr["baseRefOid"] \
                            or not self.mergeable(current_pr):
                        return
                    if config.get("require_issue_link", True) and not linked_issue(current_pr["body"], repo):
                        raise WatchError("PR has no linked issue; not merged")
                    if not self.confirm_human_approval_before_merge(
                            repo, number, current_pr, self.state.get(repo, number)):
                        return
                    try:
                        self.success_review(repo, number, current_pr, old.get("checks", []), old.get("base_failures"))
                    except WatchError as error:
                        self.retain_success_publication_failure(repo, number, head, evidence_key, old, error)
                        return False
                    current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                             review_posted=True, success_posted=True)
                    self.finish_merge(config, current_pr, current)
                return
            # A dry run keeps semantic/test evidence but has no external side
            # effects. A live run resumes publication and the merge gate.
            if not blocking_findings(old.get("findings", [])):
                if not old.get("review_posted"):
                    self.comment_findings(repo, number, pr, old.get("findings", []))
                    self.state.put(repo, number, head, evidence_key=evidence_key, review_posted=True)
                # a completed exact-head gate into a new review every poll.
                # a completed exact-head gate into a new review every poll.
                if old.get("verification") not in ("passed", "base_failure"):
                    return
                old = self.state.get(repo, number)
            elif old.get("semantic") == "findings":
                if not old.get("review_posted"):
                    self.comment_findings(repo, number, pr, old.get("findings", []))
                    self.state.put(repo, number, head, evidence_key=evidence_key, review_posted=True)
                if not config["merge"]:
                    return
                old = self.state.get(repo, number)
            if old.get("outcome") == "passed_with_base_failures" and old.get("semantic") == "passed" and not old.get("review_posted"):
                old = dict(old, outcome="passed", review_posted=False)
            if old.get("outcome") == "failed":
                if old.get("failure_posted"):
                    return
                self.comment(repo, number, "Automated review at `%s` did not pass. Not merged.\n\n```text\n%s\n```" %
                             (head[:9], bounded(old.get("failure", "verification failed"), 14000)))
                self.state.put(repo, number, head, evidence_key=evidence_key, failure_posted=True)
                return
        if not self.mergeable(pr):
            if pr["mergeable"] == "CONFLICTING" and not self.dry_run:
                worktree = None
                try:
                    rounds = int(self.state.get(repo, number).get("repair_rounds", 0))
                    if rounds >= REPAIR_LIMIT:
                        current = self.state.get(repo, number)
                        if current.get("head") != head or current.get("evidence_key") != evidence_key:
                            self.state.put(repo, number, head, evidence_key=evidence_key,
                                           base=pr["baseRefOid"], repair_rounds=rounds,
                                           repair_exhausted=None, failure_posted=False,
                                           published_failure=None, failure=None)
                        if not self.state.get(repo, number).get("repair_exhausted"):
                            self.exhaust_repair(repo, number, pr, evidence_key,
                                                "The PR still conflicts with main after %d repair rounds; no further base update was attempted." % REPAIR_LIMIT)
                        return
                    conflict_started = [False]
                    def before_conflict():
                        conflict_started[0] = True
                        self.state.put(repo, number, head, evidence_key=evidence_key,
                                       repair_rounds=rounds + 1, outcome="repairing")
                    worktree = self.worktree(repo, number, pr)
                    updated_head = pr_watch_repair.update_branch_with_main(
                        repo, pr, str(worktree), pr["baseRefOid"], self.config["reviewer"],
                        before_conflict=before_conflict)
                    if updated_head:
                        base = pr_watch_repair.merged_main(str(worktree), updated_head)
                        merged_pr = dict(pr, headRefOid=updated_head, baseRefOid=base)
                        with temporary_verification_env() as env:
                            results = verify(repo, merged_pr, str(worktree), config["verify"], environ=env)
                        scanner = Path(__file__).resolve().parents[2] / "scripts" / "privacy_check.py"
                        checked(["python3", "-I", str(scanner), "--range", base + ".." + updated_head],
                                cwd=worktree, timeout=180, environ=dict(os.environ, PERSONA_PRIVACY_ROOT=str(worktree)))
                        if pr.get("isCrossRepository"):
                            new_number, repair_checks = pr_watch_repair.commit_and_push_repair(repo, merged_pr, str(worktree), base, "conflicting base", config["verify"], allow_merge_only=True, original_pr=pr,
                                                                                              require_issue_link=config.get("require_issue_link", True))
                            self.record_continuation(repo, pr, evidence_key, new_number, repair_checks,
                                                     repair_rounds=rounds + 1)
                        else:
                            pr_watch_repair.push_updated_head(repo, pr, str(worktree), updated_head)
                            updated_key = repo + "#" + str(number) + "@" + base + ".." + updated_head
                            self.state.put(repo, number, updated_head, evidence_key=updated_key,
                                           repair_rounds=rounds + 1, outcome="retry", retry_after=0,
                                           failure=None, base=base,
                               retry_reason=None, failure_posted=False,
                               review_attempts=0, repair_attempts=0)
                            self.comment(repo, number, "The watcher merged current main into the same-repository branch to resolve the stale base. The new head will be reviewed.")
                except WatchError as error:
                    self.recover_infrastructure(repo, worktree, error)
                    attempts = int(self.state.get(repo, number).get("repair_attempts", 0)) + 1
                    rounds = int(self.state.get(repo, number).get("repair_rounds", 0))
                    if rounds > REPAIR_LIMIT or rounds == REPAIR_LIMIT and conflict_started[0]:
                        return self.exhaust_repair(repo, number, pr, evidence_key, error)
                    if attempts >= INFRASTRUCTURE_ATTEMPT_LIMIT:
                        self.state.put(repo, number, head, evidence_key=evidence_key,
                                       outcome="retry", repair_attempts=attempts,
                                       retry_after=time.time() + 3600,
                                       retry_reason="base_update", failure=str(error))
                        if not self.state.get(repo, number).get("failure_posted") and not self.dry_run:
                            self.comment(repo, number, "Automatic base update could not complete after three attempts. No merge was attempted.\n\n```text\n%s\n```" % bounded(str(error), 6000))
                            self.state.put(repo, number, head, evidence_key=evidence_key,
                                           outcome="retry", repair_attempts=attempts, retry_after=time.time() + 3600,
                                           retry_reason="base_update", failure=str(error), failure_posted=True)
                    else:
                        self.state.put(repo, number, head, evidence_key=evidence_key,
                                       outcome="retry", repair_attempts=attempts,
                                       retry_after=time.time() + 60 * attempts, failure=str(error))
                    self.log("%s#%s automatic base update failed: %s" % (repo, number, bounded(error, 500)))
                finally:
                    self.remove_worktree(repo, worktree)
            return
        phase = "merge"
        if old.get("head") == head and old.get("outcome") == "merge_failed" \
                and old.get("semantic_source") != "human" \
                and merge_evidence_ready(old, repo, number, pr, respect_human_reviews=allow_human):
            if valid_retry_deadline(old.get("retry_after")) and old["retry_after"] > time.time():
                return
            if old.get("blocking"):
                return
            if self.merge_retry_locked(old, pr):
                self.pause_merge_locked(repo, number, head, evidence_key, old, pr)
                return
            self.phase(key, "retrying exact-head merge")
            merge_context = self.merging(repo)
            try:
                merge_context.__enter__()
            except WatchError as error:
                self.record_merge_retry_failure(
                    repo, number, head, old.get("evidence_key") or evidence_key, error)
                self.log("%s#%s merge retry failed: %s" % (repo, number, bounded(error, 700)))
                return
            try:
                try:
                    current = pr_snapshot(repo, number)
                    if not self.mergeable(current) or current["headRefOid"] != head or current["baseRefOid"] != pr["baseRefOid"]:
                        return
                    if config.get("require_issue_link", True) and not linked_issue(current["body"], repo):
                        raise WatchError("PR has no linked issue; not merged")
                    if not self.confirm_human_approval_before_merge(
                            repo, number, current, self.state.get(repo, number)):
                        return
                except WatchError as error:
                    # Only lock, snapshot and pre-merge checks are merge-retry
                    # failures. finish_merge owns refusal diagnostics and its
                    # notice publication retries independently.
                    self.record_merge_retry_failure(
                        repo, number, head, old.get("evidence_key") or evidence_key, error)
                    self.log("%s#%s merge retry failed: %s" % (repo, number, bounded(error, 700)))
                    return
                if not old.get("success_posted") and not self.dry_run:
                    try:
                        self.success_review(repo, number, current, old.get("checks", []),
                                            old.get("base_failures"))
                    except WatchError as error:
                        self.retain_success_publication_failure(
                            repo, number, head, old.get("evidence_key") or evidence_key, old, error)
                        return False
                    old = self.state.put(repo, number, head,
                                         evidence_key=old.get("evidence_key"),
                                         review_posted=True, success_posted=True)
                self.finish_merge(config, current, old)
            finally:
                merge_context.__exit__(None, None, None)
            return
        worktree = None
        phase = "preparing"
        evidence_key = repo + "#" + str(number) + "@" + pr["baseRefOid"] + ".." + head
        try:
            if config.get("respect_human_reviews") and not human_checked:
                # A real user's review on this exact head can replace the
                # watcher's semantic review. Failures use the semantic-gate
                # retry path below; no worktree is needed for parked heads.
                phase = "semantic"
                self.phase(key, "checking human review state")
                if self.apply_human_review_policy(repo, number, pr, evidence_key):
                    return False
                old = self.state.get(repo, number)
                phase = "preparing"
            parked = self.state.get(repo, number)
            if published_manual_blocking(parked, head=head, evidence_key=evidence_key):
                # The published manual-resolution block is parked for the
                # author or maintainer; a same-head poll must not create a
                # throwaway checkout merely to rediscover the same findings.
                return False
            self.phase(key, "preparing isolated checkout")
            worktree = self.worktree(repo, number, pr)
            phase = "semantic"
            current = self.state.get(repo, number)
            if current.get("evidence_key") != evidence_key or current.get("format") != FORMAT_VERSION:
                rounds = int(self.state.get(repo, number).get("repair_rounds", 0))
                current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                         base=pr["baseRefOid"], format=FORMAT_VERSION, outcome="reviewing",
                                         verification_policy=VERIFICATION_POLICY_VERSION,
                                         review_policy=REVIEW_POLICY_VERSION,
                                         blocking_policy=BLOCKING_POLICY_VERSION,
                                         repair_rounds=rounds)
            if current.get("semantic") != "passed" and current.get("semantic") != "findings" or current.get("retry_reason") in ("semantic_review", "base_update"):
                self.phase(key, "independent semantic review")
                review_attempts = int(current.get("review_attempts", 0))
                if review_attempts >= INFRASTRUCTURE_ATTEMPT_LIMIT:
                    self.state.put(repo, number, head, evidence_key=evidence_key,
                                   outcome="retry", review_attempts=review_attempts,
                                   retry_after=time.time() + 3600,
                                   retry_reason="semantic_review",
                                   failure=current.get("failure") or "semantic review is unavailable")
                    return False
                findings = None
                for attempt in range(INFRASTRUCTURE_ATTEMPT_LIMIT - review_attempts):
                    try:
                        findings = self.semantic_review(repo, pr, str(worktree))
                        break
                    except WatchError as error:
                        attempt_number = review_attempts + attempt + 1
                        current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                                 outcome="retry", review_attempts=attempt_number,
                                                 retry_after=time.time() + 3600 if attempt_number >= INFRASTRUCTURE_ATTEMPT_LIMIT else 0,
                                                 retry_reason="semantic_review")
                        if attempt_number >= INFRASTRUCTURE_ATTEMPT_LIMIT:
                            raise
                        self.log("%s#%s retrying semantic review after infrastructure failure: %s" % (
                            repo, number, bounded(error, 500)))
                if findings is None:
                    raise WatchError(current.get("failure") or "semantic review exhausted its attempts without a valid answer")
                findings = merge_finding_lists(
                    findings, active_unresolved_blocking(current, head, allow_human))
                blocking = blocking_findings(findings)
                semantic = "findings" if blocking else "passed"
                review_fingerprint = semantic_review_fingerprint(repo, number, head, findings)
                published = current.get("published_findings", [])
                published_fingerprint = (semantic_review_fingerprint(repo, number, head, published)
                                         if published and current.get("review_posted")
                                         else current.get("review_fingerprint") if current.get("review_posted") else None)
                credential = semantic_credential(head, pr["baseRefOid"], semantic,
                                                 findings, review_fingerprint)
                current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                         semantic=semantic, findings=findings,
                                         review_fingerprint=review_fingerprint,
                                         semantic_credential=credential,
                                         review_guide_policy=REVIEW_GUIDE_POLICY_VERSION,
                                         blocking_policy=BLOCKING_POLICY_VERSION,
                                         semantic_source=None, human_review=None,
                                         outcome="reviewed",
                                         review_attempts=0,
                                         publication_attempts=0,
                                         retry_reason=None,
                                         review_posted=bool(current.get("review_posted") and
                                                            published_fingerprint == review_fingerprint))
            findings = merge_finding_lists(
                current.get("findings", []),
                active_unresolved_blocking(current, head, allow_human))
            if not current.get("review_posted") and findings:
                phase = "publication"
                self.phase(key, "posting actionable findings")
                posted = None
                if not self.dry_run:
                    posted = self.comment_findings(repo, number, pr, findings)
                published = posted if isinstance(posted, list) else findings
                phase = "semantic"
                current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                         review_posted=not self.dry_run,
                                         published_findings=published if not self.dry_run else current.get("published_findings", []),
                                         published_fingerprint=current.get("review_fingerprint"))
            if blocking_findings(findings):
                manual_blocking = manual_repair_blocking_findings(findings)
                if manual_blocking:
                    current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                             outcome="findings")
                    self.log("%s#%s has architecture, admission or product P1 findings; automatic repair and merge are disabled for author or maintainer resolution" % (repo, number))
                    return False
                if self.dry_run or not config["merge"]:
                    current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                             outcome="findings")
                    self.log("%s#%s has blocking semantic findings; repair is not enabled" % (repo, number))
                    return False
                phase = "semantic_repair"
                return self.repair_findings(config, pr, worktree, blocking_findings(findings))
            if current.get("findings"):
                current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                         outcome="passed_with_findings")
            if current.get("verification") not in ("passed", "base_failure"):
                self.phase(key, "repository verification")
                phase = "verification"
                try:
                    with temporary_verification_env() as env:
                        results = verify(repo, pr, str(worktree), config["verify"], environ=env)
                except pr_watch_common.VerificationError as error:
                    if self.dry_run:
                        raise
                    if self.state.get(repo, number).get("repair_rounds", 0) >= REPAIR_LIMIT:
                        return self.exhaust_repair(repo, number, pr, evidence_key, error)
                    repaired = self.repair_verification(config, pr, worktree, error)
                    if repaired != "base_failure":
                        return
                    current = self.state.get(repo, number)
                    base_evidence = current.get("base_failures")
                    current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                             verification="base_failure", checks=error.checks,
                                             verification_policy=VERIFICATION_POLICY_VERSION,
                                             base_failures=base_evidence)
                else:
                    current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                             verification="passed", checks=results,
                                             verification_policy=VERIFICATION_POLICY_VERSION)
            if current.get("verification") == "base_failure":
                self.phase(key, "continuing after a clean-main failure")
            if self.merge_retry_locked(current, pr):
                self.pause_merge_locked(repo, number, head, evidence_key, current, pr)
                self.log("%s#%s previous merge refusal or pause still locks this base" % (repo, number))
                return False
            with self.merging(repo):
                phase = "merge"
                self.phase(key, "rechecking exact head")
                current_pr = pr_snapshot(repo, number)
                if (current_pr["headRefOid"] != head or current_pr["baseRefOid"] != pr["baseRefOid"]
                        or not self.mergeable(current_pr)):
                    self.log("%s#%s moved during review; old result discarded" % (repo, number))
                    return
                if config.get("require_issue_link", True) and not linked_issue(current_pr["body"], repo):
                    raise WatchError("PR has no linked issue; not merged")
                if not self.confirm_human_approval_before_merge(
                        repo, number, current_pr, self.state.get(repo, number)):
                    return
                if not current.get("success_posted"):
                    self.phase(key, "posting successful review")
                    if not self.dry_run:
                        self.success_review(repo, number, current_pr, current.get("checks", []),
                                            current.get("base_failures"))
                    current = self.state.put(repo, number, head, evidence_key=evidence_key,
                                             review_posted=not self.dry_run,
                                             success_posted=not self.dry_run)
                self.finish_merge(config, current_pr, current)
        except WatchError as error:
            if phase in ("verification", "semantic_repair"):
                self.recover_infrastructure(repo, worktree, error)
            if phase == "verification":
                attempts = int(self.state.get(repo, number).get("repair_attempts", 0)) + 1
                latest = self.state.get(repo, number)
                if isinstance(error, pr_watch_common.RepairAttemptError) and int(latest.get("repair_rounds", 0)) >= REPAIR_LIMIT:
                    return self.exhaust_repair(repo, number, pr, evidence_key, error)
                failure_fingerprint = fingerprint(repo, number, head, "repair-infrastructure", str(error))
                publish = latest.get("infrastructure_fingerprint") != failure_fingerprint
                self.state.put(repo, number, head, evidence_key=evidence_key,
                               outcome="retry",
                               repair_attempts=attempts,
                               repair_rounds=int(latest.get("repair_rounds", 0)),
                               verification=latest.get("verification"), checks=latest.get("checks", []),
                               base_failures=latest.get("base_failures"),
                               retry_after=time.time() + 300, failure=str(error),
                               retry_reason="verification_repair",
                               review_posted=latest.get("review_posted"),
                               published_findings=latest.get("published_findings", []),
                               published_fingerprint=latest.get("published_fingerprint"),
                               infrastructure_fingerprint=latest.get("infrastructure_fingerprint"))
                if attempts >= INFRASTRUCTURE_ATTEMPT_LIMIT:
                    # An unavailable repair worker is not a successfully
                    # completed repair round. Keep its budget intact but leave
                    # a durable diagnostic and a bounded later retry.
                    self.state.put(repo, number, head, evidence_key=evidence_key,
                                   outcome="retry",
                                   repair_attempts=attempts, repair_rounds=int(latest.get("repair_rounds", 0)),
                                   retry_after=time.time() + 3600, retry_reason="verification_repair",
                                   failure=str(error),
                                   review_posted=latest.get("review_posted"),
                                   published_findings=latest.get("published_findings", []),
                                   published_fingerprint=latest.get("published_fingerprint"),
                                   infrastructure_fingerprint=latest.get("infrastructure_fingerprint"))
                if not self.dry_run and publish:
                    self.comment(repo, number, "Automatic verification repair could not complete.\n\n```text\n%s\n```" %
                                 bounded(str(error), 12000))
                    self.state.put(repo, number, head, evidence_key=evidence_key,
                                   infrastructure_fingerprint=failure_fingerprint)
                return
            # A missing semantic answer never becomes approval. Verification
            # Infrastructure failures remain retryable with capped backoff;
            # verification failures and semantic findings stay terminal for
            # this exact base/head until the PR changes.
            human_review_retry = (phase == "semantic" and config.get("respect_human_reviews")
                                  and old.get("head") == head and old.get("evidence_key") == evidence_key
                                  and old.get("semantic_source") == "human")
            # Re-reading stored human evidence stays retryable even after verification passed.
            retry = (phase in ("preparing", "semantic") and old.get("verification") != "passed") or human_review_retry
            exhausted_review = (phase == "semantic" and
                                int(self.state.get(repo, number).get("review_attempts", 0)) >= INFRASTRUCTURE_ATTEMPT_LIMIT)
            if phase == "publication":
                # A completed semantic verdict stays valid. Only its GitHub
                # publication failed; never consume the reviewer retry budget
                # or postpone the already-required P0/P1 repair. Persist the
                # explicit independent pending task atomically with the failure.
                latest = self.state.get(repo, number)
                pending = pending_publication(latest)
                attempts = int(latest.get("publication_attempts", 0)) + 1
                retry = time.time() + min(1800, 60 * (2 ** min(attempts - 1, 5)))
                fields = {
                    "outcome": "reviewed", "review_posted": False,
                    "publication_attempts": attempts, "retry_after": retry,
                    "failure": str(error),
                }
                pending_findings = (pending["findings"] if pending
                                    else latest.get("findings") if isinstance(latest.get("findings"), list)
                                    else [])
                if pending_findings:
                    fields.update({
                        "pending_findings": list(pending_findings),
                        "pending_publication_head": (pending.get("head") if pending else head),
                        "pending_publication_base": (pending.get("base") if pending else pr["baseRefOid"]),
                        "pending_publication_attempts": attempts,
                        "pending_publication_retry_after": retry,
                    })
                self.state.put(repo, number, head, evidence_key=evidence_key, **fields)
                self.log("%s#%s findings publication failed; preserving the completed review: %s" % (
                    repo, number, bounded(error, 500)))
                return False
            if phase == "semantic" and exhausted_review:
                self.state.put(repo, number, head, evidence_key=evidence_key,
                               outcome="retry", retry_after=time.time() + 3600,
                               retry_reason="semantic_review", failure=str(error))
                self.log("%s#%s semantic review is still unavailable; retaining its bounded retry" % (repo, number))
                return False
            if phase == "semantic_repair":
                latest = self.state.get(repo, number)
                repair_attempts = int(latest.get("repair_attempts", 0)) + 1
                if isinstance(error, pr_watch_common.RepairAttemptError) and int(latest.get("repair_rounds", 0)) >= REPAIR_LIMIT:
                    return self.exhaust_repair(repo, number, pr, evidence_key, error)
                if repair_attempts >= INFRASTRUCTURE_ATTEMPT_LIMIT:
                    self.state.put(repo, number, head, evidence_key=evidence_key, outcome="retry",
                                   repair_attempts=repair_attempts, retry_after=time.time() + 3600,
                                   retry_reason="semantic_repair", failure=str(error))
                    return False
                delay = 60 * repair_attempts
                self.state.put(repo, number, head, evidence_key=evidence_key, outcome="retry",
                               repair_attempts=repair_attempts, retry_after=time.time() + delay,
                               retry_reason="semantic_repair", failure=str(error))
                return False
            attempts = int(self.state.get(repo, number).get("review_attempts", 0)) + (0 if phase in ("semantic", "semantic_repair") else 1)
            exhausted_review = phase == "semantic" and attempts >= INFRASTRUCTURE_ATTEMPT_LIMIT
            outcome = ("retry" if retry or phase == "verification" else
                       "merge_failed" if phase == "merge" else "failed")
            delay = 3600 if exhausted_review else min(1800, 30 * (2 ** min(attempts - 1, 6)))
            self.state.put(repo, number, head, evidence_key=evidence_key, outcome=outcome,
                           review_attempts=attempts, retry_after=time.time() + delay,
                           failure=str(error))
            if not retry and phase not in ("verification", "merge") and not old.get("failure_posted") and phase != "semantic_repair":
                if not self.dry_run:
                    self.comment(repo, number, "Automated review at `%s` could not complete. Not merged.\n\n```text\n%s\n```" %
                                 (head[:9], bounded(error, 14000)))
                self.state.put(repo, number, head, evidence_key=evidence_key, failure_posted=True)
            self.log("%s#%s %s failed: %s" % (repo, number, phase, bounded(error, 700)))
        finally:
            self.remove_worktree(repo, worktree)

    def finish_merge(self, config, pr, current):
        repo, number, head = config["name"], pr["number"], pr["headRefOid"]
        if self.merge_refusal_locked(current, pr):
            self.log("%s#%s previous merge refusal or pause still locks this base" % (repo, number))
            return
        try:
            merged = self.merge(config, pr)
            outcome = "merged" if merged else "passed"
            self.state.put(repo, number, head, evidence_key=current.get("evidence_key"),
                           base=pr["baseRefOid"], outcome=outcome, merged=merged,
                           blocking=False, merge_verify_blocked=False,
                           merge_infra_attempts=0, failure=None, merge_failure=None,
                           merge_retry_after=None,
                           **{field: None for field in PENDING_NOTICE_FIELDS})
            self.clear_merge_infra_attempts(repo, number, head)
            if not self.dry_run:
                self.notify(config, number, head, outcome)
        except WatchError as error:
            is_verify_refusal = isinstance(error, MergeVerifyRefusalError)
            is_verify_infra = isinstance(error, MergeVerifyInfraError)
            same_head_base = (
                current.get("head") == head
                and current.get("base") == pr["baseRefOid"]
            )
            prev_merge_attempts = int(current.get("merge_attempts", 0)) if same_head_base else 0
            # P3-3: count exit-2 attempts per head within a sliding 1-hour window so base moves lift a pause
            # without resetting the count or backoff.
            infra_attempts = self.record_merge_infra_attempt(repo, number, head) if is_verify_infra else 0
            infra_exhausted = is_verify_infra and infra_attempts >= INFRASTRUCTURE_ATTEMPT_LIMIT
            if is_verify_refusal or infra_exhausted:
                blocking = True
            elif is_verify_infra:
                # Exit 2 never goes through substring keyword matching (e.g. a package path containing "conflict").
                blocking = False
            else:
                blocking = ("not mergeable" in str(error)
                            or "conflict" in str(error) or "issue" in str(error))
            merge_verify_blocked = is_verify_refusal or infra_exhausted
            backoff_step = max(prev_merge_attempts, infra_attempts - 1) if is_verify_infra else prev_merge_attempts
            retry = 0 if blocking else time.time() + min(900, 60 * (2 ** min(backoff_step, 4)))
            merge_retry_after = retry if valid_retry_deadline(retry) else None
            self.state.put(repo, number, head, evidence_key=current.get("evidence_key"),
                           base=pr["baseRefOid"],
                           outcome="merge_failed", blocking=blocking,
                           merge_verify_blocked=merge_verify_blocked,
                           merge_attempts=prev_merge_attempts + 1,
                           merge_infra_attempts=infra_attempts,
                           retry_after=retry, failure=str(error),
                           merge_failure=str(error),
                           merge_retry_after=merge_retry_after)
            self.log("%s#%s merge blocked: %s" % (repo, number, bounded(error, 700)))
            if is_verify_refusal and not self.dry_run:
                if not self.head_publication(repo, number, head).get("merge_verify_notice_posted"):
                    self.publish_merge_notice(
                        repo, number, pr, head, "verify_refusal",
                        "Pre-merge verification at `%s` refused the merge. Not merged.\n\n```text\n%s\n```" % (
                            head[:9], bounded(error, 6000),
                        ),
                    )
            elif infra_exhausted and not self.dry_run:
                pub = self.head_publication(repo, number, head)
                pause_count = int(pub.get("merge_verify_infra_pause_count",
                                          1 if pub.get("merge_verify_infra_notice_posted") else 0))
                last_notice_base = pub.get("merge_verify_infra_notice_base")
                if pause_count == 0:
                    self.publish_merge_notice(
                        repo, number, pr, head, "verify_infra_pause",
                        "Pre-merge verification at `%s` failed to complete after %d infrastructure/timeout "
                        "attempts within 1 hour and is paused until the head or base changes. Last error:\n\n"
                        "```text\n%s\n```" % (
                            head[:9], infra_attempts, bounded(error, 6000),
                        ),
                        pr["baseRefOid"])
                elif pause_count < MERGE_VERIFY_INFRA_MAX_NOTICES and last_notice_base != pr["baseRefOid"]:
                    self.publish_merge_notice(
                        repo, number, pr, head, "verify_infra_pause",
                        "Pre-merge verification at `%s` paused again on base `%s` (%d infrastructure/timeout "
                        "attempts within 1 hour). Last error:\n\n```text\n%s\n```" % (
                            head[:9], pr["baseRefOid"][:10], infra_attempts, bounded(error, 1500),
                        ),
                        pr["baseRefOid"])
            if isinstance(error, LocalGateError) and current.get("local_gate_notice") != str(error) and not self.dry_run:
                self.publish_merge_notice(repo, number, pr, head, "local_gate", str(error), pr["baseRefOid"])

    def worker(self):
        while True:
            priority, _, key = self.tasks.get()
            if priority == 2:
                self.tasks.task_done()
                return
            repo, number = key
            try:
                self.process(repo, number)
            except Exception as error:
                # Programming errors are logged, never interpreted as a pass.
                self.log("%s#%s worker error: %s: %s" % (repo, number, type(error).__name__, bounded(error, 500)))
                if self.verbose:
                    traceback.print_exc()
            finally:
                requeue = False
                with self.queue_lock:
                    self.active.pop(key, None)
                    latest = self.pending.pop(key, None)
                    if latest is not None:
                        requeue = True
                self.tasks.task_done()
                if requeue and not self.stopping.is_set():
                    self.enqueue(repo, number, latest, "updated head")

    def heartbeat(self):
        while not self.stopping.wait(60):
            with self.queue_lock:
                detail = ", ".join("%s#%s %s %ss" % (repo, number, item["phase"], int(time.monotonic() - item["started"]))
                                   for (repo, number), item in sorted(self.active.items()))
                keys = [key for key, item in self.active.items() if item["phase"] != "queued"]
            for key in keys:
                self.touch_leases(key)
            self.log("workers: " + (detail or "idle"))

    def start_workers(self):
        count = self.config["workers"]
        if not 1 <= count <= 20:
            raise WatchError("workers must be between 1 and 20")
        self.workers = [threading.Thread(target=self.worker, daemon=True) for _ in range(count)]
        concurrency = self.config.get("reviewer_concurrency", 16)
        if not 1 <= concurrency <= 20:
            raise WatchError("reviewer concurrency must be between 1 and 20")
        self.review_executor = ThreadPoolExecutor(
            max_workers=concurrency, thread_name_prefix="semantic-reviewer")
        for worker in self.workers:
            worker.start()

    def start_events(self):
        from pr_watch_events import Events
        settings = self.config["webhook"]
        secret = os.environ.get("PR_WATCH_WEBHOOK_SECRET", "")
        self.events = Events(secret, int(settings.get("port", 18777)), set(self.repositories), self.enqueue, self.log)
        self.events.start()

    def run(self, once=False):
        self.single_instance()
        self.start_workers()
        threading.Thread(target=self.heartbeat, daemon=True).start()
        self.start_events()
        poll = self.config["poll_seconds"]
        if not 30 <= poll <= 3600:
            raise WatchError("poll_seconds must be between 30 and 3600")
        try:
            while not self.stopping.is_set():
                self.discover()
                if once:
                    self.tasks.join()
                    break
                self.wake.wait(poll)
                self.wake.clear()
                if self.fatal:
                    raise self.fatal
        finally:
            self.stopping.set()
            for _ in self.workers:
                self.tasks.put((2, -1, ("", 0)))
            for worker in self.workers:
                worker.join(timeout=30)
            if self.review_executor is not None:
                self.review_executor.shutdown(wait=True, cancel_futures=True)
            if self.events:
                self.events.close()
            if self.instance:
                self.instance.close()


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", default=os.environ.get("PR_WATCH_CONFIG", str(Path.home() / ".config" / "persona" / "pr-watch.json")))
    parser.add_argument("--once", action="store_true", help="one discovery round, then wait for its queued work")
    parser.add_argument("--dry-run", action="store_true", help="review and test locally, but never comment, notify or merge")
    parser.add_argument("--migrate-config", action="store_true",
                        help="with the service stopped, preserve evidence and migrate the reviewed configuration, then exit")
    parser.add_argument("--repository", action="append", help="restrict this run to a configured owner/name; repeatable")
    parser.add_argument("--pr", type=int, action="append", help="restrict this run to PR numbers; requires --repository")
    args = parser.parse_args(argv)
    config = load_config(args.config)
    if args.migrate_config:
        if args.repository or args.pr or args.dry_run or args.once:
            raise WatchError("--migrate-config is an exclusive offline operation")
        watcher = Watcher(config, allow_config_migration=True)
        watcher.single_instance()
        watcher.instance.close()
        return 0
    if args.repository:
        unknown = set(args.repository) - {r["name"] for r in config["repositories"]}
        if unknown:
            raise WatchError("repository is not configured: " + ", ".join(sorted(unknown)))
        config["repositories"] = [r for r in config["repositories"] if r["name"] in args.repository]
    if args.pr:
        if len(config["repositories"]) != 1:
            raise WatchError("--pr requires exactly one selected repository")
        selected = set(args.pr)
        watcher = Watcher(config, args.dry_run)
        watcher.discover = lambda: [watcher.enqueue(config["repositories"][0]["name"], number, "", "manual") for number in sorted(selected)]
    else:
        watcher = Watcher(config, args.dry_run)
    watcher.run(args.once)
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except WatchError as error:
        sys.exit("pr-watch: " + str(error))
