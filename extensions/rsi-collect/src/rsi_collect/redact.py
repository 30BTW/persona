"""Credential redaction for untrusted troubleshooting records."""

import json
import math
import re

RULES_VERSION = "rsi-redact/v2"
MASK = "[REDACTED]"
SECRET = (r"(?:[a-z0-9_-]*[-_])?"
          r"(?:token|secret|password|passwd|pwd|credential|credentials|passphrase"
          r"|bearer|authorization|cookie|signature|encrypted[ _-]?content"
          r"|api[ _-]?key|access[ _-]?key|private[ _-]?key|secret[ _-]?key"
          r"|access[ _-]?token|refresh[ _-]?token|id[ _-]?token|auth[ _-]?token"
          r"|session[ _-]?token|csrf[ _-]?token"
          r"|client[ _-]?secret|app[ _-]?secret|webhook[ _-]?secret|signing[ _-]?secret)")
KEY = re.compile(SECRET, re.I)
CONTROL = re.compile(
    r"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f\u061c\u200b-\u200f\u2028-\u202e\u2060-\u206f\ufeff\U000e0000-\U000e007f]"
)
PATTERNS = tuple(re.compile(pattern, re.I) for pattern in (
    r"-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----|$)",
    r"""\b(?:proxy-)?(?:authorization|(?:set-)?cookie)["']?[ \t]*[:=][ \t]*(?:\r?\n[ \t]+)?[^\r\n]+""",
    r"\bbearer\s+[^\s,;\"']+",
    r"\beyJ[a-z0-9_-]+\.[a-z0-9_-]+\.[a-z0-9_-]+",
    r"\b(?:gh[pousr]_[a-z0-9_-]{6,}|github_pat_[a-z0-9_-]{6,}|xox[baprs]-[a-z0-9_-]{6,}|xapp-\d-[a-z0-9_-]{10,}"
    r"|sk-[a-z0-9_-]{6,}|sk_live_[a-z0-9_-]{6,}|sk_test_[a-z0-9_-]{6,}|rk_live_[a-z0-9_-]{6,}|rk_test_[a-z0-9_-]{6,}"
    r"|glpat-[a-z0-9_-]{6,}|AIza[a-z0-9_-]{6,}|(?-i:(?:AKIA|ASIA)[A-Z0-9]{6,})|age-secret-key-1[a-z0-9_-]{6,}"
    r"|npm_[a-z0-9]{16,}|hf_[a-z0-9]{16,}|pypi-[a-z0-9_-]{16,})",
    r"(?<=://)[^\s/?#@:]*:(?!\d+(?:[/@]))[^\s?#:]+(?=@)",
    r"(?<=://)[^\s/@:]*:[^\s/@]+(?=@)",
    r"(?<![\w.-])[A-Za-z0-9_.-]+:[^\s/@:]+@(?:[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+|localhost)\b",
    r"\b[A-Za-z]:[\\/]+Users[\\/]+[^\s\"'<>|,;)}\]]+",
    r"(?<![\w.])(?:/System/Volumes/Data|/private|/mnt/[A-Za-z])?/(?:Users|home)/[^\s\"'<>|,;)}\]]+",
    r"(?<![\w.])/root(?:/[^\s\"'<>|,;)}\]]*)?(?![A-Za-z0-9_.-])",
))
ASSIGNMENT = re.compile(
    r"""(?<![\w-])(?P<label>""" + SECRET + r"""["']?[ \t]*[:=][ \t]*(?:\r?\n[ \t]+)?)"""
    r"""(?P<value>\[REDACTED\]|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|["'][^\r\n]*|[^\r\n,;&"'<>}\]]+)""",
    re.I,
)


def _mask_assignment(match):
    label, value = match["label"], match["value"]
    quote = value[0] if value[:1] in ("'", '"') else ""
    if quote and len(value) >= 2 and value.endswith(quote):
        return label + quote + MASK + quote
    if quote:
        return label + quote + MASK
    return label + MASK


def clean_text(text):
    text = CONTROL.sub("", text)
    for _ in range(8):
        updated = text
        for pattern in PATTERNS:
            updated = pattern.sub(MASK, updated)
        updated = ASSIGNMENT.sub(_mask_assignment, updated)
        if updated == text:
            return text
        text = updated
    return text


def _structured(value):
    if not value.lstrip().startswith(("{", "[")):
        return None
    try:
        parsed = json.loads(value)
    except (ValueError, RecursionError):
        return None
    return parsed if isinstance(parsed, (dict, list)) else None


def scrub(value):
    results = []
    stack = [("value", value)]
    while stack:
        action, payload = stack.pop()
        if action == "value":
            if isinstance(payload, dict):
                keys, items = [], []
                for key, item in payload.items():
                    if isinstance(key, str):
                        if KEY.fullmatch(CONTROL.sub("", key)):
                            continue
                        cleaned_key = clean_text(key)
                        if KEY.fullmatch(cleaned_key):
                            continue
                        keys.append(cleaned_key)
                    else:
                        keys.append(key)
                    items.append(item)
                stack.append(("dict", keys))
                for item in reversed(items):
                    stack.append(("value", item))
            elif isinstance(payload, list):
                stack.append(("list", len(payload)))
                for item in reversed(payload):
                    stack.append(("value", item))
            elif isinstance(payload, str):
                structured = _structured(payload)
                fallback = payload
                if structured is None:
                    fallback = clean_text(payload)
                    structured = _structured(fallback)
                if structured is not None:
                    stack.append(("dump", fallback))
                    stack.append(("value", structured))
                else:
                    results.append(fallback)
            elif isinstance(payload, float) and not math.isfinite(payload):
                results.append(str(payload))
            else:
                results.append(payload)
        elif action == "list":
            count = payload
            items = results[-count:] if count else []
            if count:
                del results[-count:]
            results.append(items)
        elif action == "dict":
            count = len(payload)
            items = results[-count:] if count else []
            if count:
                del results[-count:]
            results.append(dict(zip(payload, items)))
        else:
            cleaned = results.pop()
            try:
                results.append(json.dumps(cleaned, ensure_ascii=False, allow_nan=False))
            except (ValueError, RecursionError):
                results.append(clean_text(payload))
    return results[0]


def verify(value):
    stack = [value]
    while stack:
        current = stack.pop()
        if isinstance(current, dict):
            for key, item in current.items():
                if isinstance(key, str) and (KEY.fullmatch(key) or clean_text(key) != key):
                    return False
                stack.append(item)
        elif isinstance(current, list):
            stack.extend(current)
        elif isinstance(current, str):
            structured = _structured(current)
            if structured is not None:
                stack.append(structured)
            elif clean_text(current) != current:
                return False
    return True


def run_canary_self_test():
    canaries = (
        "api_key = synthetic-secret",
        "Authorization: Bearer synthetic-secret",
        "postgres://demo:synthetic-secret@example.com",
        "redis://:synthetic-secret@example.com",
        "postgres://demo:synthetic-secret/extra@example.com",
        "user:synthetic-secret@example.com",
        "-----BEGIN PRIVATE KEY-----\nsynthetic-secret\n-----END PRIVATE KEY-----",
        "-----BEGIN PGP PRIVATE KEY BLOCK-----\nsynthetic-secret\n-----END PGP PRIVATE KEY BLOCK-----",
        "pass\u200bword: synthetic-secret",
        'password="synthetic-secret',
        "password:\n  synthetic-secret",
        '{"token":"synthetic-secret","valid":true}',
        '{"secretKey":"synthetic-secret","valid":true}',
        "/Users/synthetic-secret/project/file.txt",
    )
    return all("synthetic-secret" not in scrub(value) and verify(scrub(value)) for value in canaries)
