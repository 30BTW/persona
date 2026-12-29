"""Opt-in Owner Perspective (Persona / Perspective / Relationship / Style) support for larkx.

Disabled by default (`perspective_enabled: false`) so upgrades produce zero behavior change.
When enabled, safely loads bounded owner perspective notes and builds an advisory,
Decision-before-Style prompt section placed strictly AFTER immutable security, airlock,
disclosure-footer, and anti-prompt-injection rules.
"""
from dataclasses import dataclass
import os
import posixpath
import re
import stat
import unicodedata

from . import outbound

PERSPECTIVE_MODE_DRAFT_CONFIRM = "draft_confirm"
PERSPECTIVE_MODE_DIRECT = "direct"
PERSPECTIVE_MODES = frozenset((
    PERSPECTIVE_MODE_DRAFT_CONFIRM,
    PERSPECTIVE_MODE_DIRECT,
))

PERSPECTIVE_PROFILE_PATH_MAX_LEN = 200
PERSPECTIVE_PROFILE_MAX_BYTES = 32 * 1024
PERSPECTIVE_PROFILE_MAX_CHARS = 8000
PERSPECTIVE_INLINE_MAX_CHARS = 4000
PERSPECTIVE_TRUNCATION_MARKER = "\n...[truncated]"

# Strictest-to-widest guest review modes matching guest_rules.MODES.
GUEST_MODE_ORDER = ("off", "shadow", "all_confirm", "auto")

# Extension-internal state and manifest files that must never be exposed as a perspective profile.
INTERNAL_BLOCKED_NAMES = frozenset((
    "routes.json",
    "larkx.db",
    "larkx.db-wal",
    "larkx.db-shm",
    "larkx.db-journal",
    "persona-extension.json",
    "persona-plugin.json",
    "requirements.txt",
))
INTERNAL_BLOCKED_DIRS = frozenset((
    outbound.RELAY_DIR.lower(),
    ".git",
    "__pycache__",
))
_DRIVE_PREFIX_RE = re.compile(r"^[A-Za-z]:")


@dataclass(frozen=True)
class PerspectiveConfig:
    """Validated, immutable Owner Perspective settings for larkx."""

    enabled: bool = False
    mode: str = PERSPECTIVE_MODE_DRAFT_CONFIRM
    profile_file: str = ""
    inline_notes: str = ""
    use_memory_hints: bool = True
    allowed_roots: tuple = ()


def normalize_perspective_mode(value):
    """Return a valid perspective mode, failing safe to draft_confirm."""
    if isinstance(value, str):
        cleaned = value.strip().lower()
        if cleaned in PERSPECTIVE_MODES:
            return cleaned
    return PERSPECTIVE_MODE_DRAFT_CONFIRM


def normalize_perspective_config(raw_config, *, allowed_roots=()):
    """Parse raw extension config into a safe, bounded PerspectiveConfig."""
    cfg = raw_config if isinstance(raw_config, dict) else {}
    enabled = cfg.get("perspective_enabled", False) is True
    mode = normalize_perspective_mode(cfg.get("perspective_mode"))
    raw_file = cfg.get("perspective_profile_file")
    profile_file = raw_file.strip() if isinstance(raw_file, str) else ""
    raw_inline = cfg.get("perspective_inline_notes")
    inline_notes = raw_inline.strip() if isinstance(raw_inline, str) else ""
    use_memory_hints = cfg.get("perspective_use_memory_hints", True) is not False
    roots = tuple(r for r in (allowed_roots or ()) if isinstance(r, str) and r.strip())
    return PerspectiveConfig(
        enabled=enabled,
        mode=mode,
        profile_file=profile_file,
        inline_notes=inline_notes,
        use_memory_hints=use_memory_hints,
        allowed_roots=roots,
    )


def effective_guest_mode(guest_mode, perspective_cfg):
    """Preserve or tighten guest_dm_mode; Perspective never weakens review or confirmation gates.

    - When perspective_enabled is False: returns guest_mode unchanged.
    - When perspective_enabled is True and mode is draft_confirm: tightens "auto" to "all_confirm",
      while keeping stricter modes ("off", "shadow", "all_confirm") unchanged.
    - When perspective_enabled is True and mode is direct: preserves guest_mode unchanged.
    """
    if not isinstance(perspective_cfg, PerspectiveConfig) or not perspective_cfg.enabled:
        return guest_mode
    if guest_mode not in GUEST_MODE_ORDER:
        return guest_mode
    if perspective_cfg.mode == PERSPECTIVE_MODE_DRAFT_CONFIRM and guest_mode == "auto":
        return "all_confirm"
    return guest_mode


def _clip_chars(text, limit):
    """Trim whitespace and cap text to at most `limit` characters, noting truncation cleanly."""
    cleaned = (text or "").strip()
    if not cleaned:
        return "", False
    if len(cleaned) <= limit:
        return cleaned, False
    marker = PERSPECTIVE_TRUNCATION_MARKER
    if limit <= len(marker):
        return cleaned[:limit], True
    head = cleaned[: limit - len(marker)].rstrip()
    return head + marker, True


def _validate_relative_profile_path(raw_path):
    """Validate profile_file as a safe relative POSIX-style path inside an allowed root.

    Returns (normalized_parts, error_reason).
    """
    if not isinstance(raw_path, str):
        return None, "invalid_path"
    cleaned = raw_path.strip()
    if not cleaned:
        return None, "empty"
    if len(cleaned) > PERSPECTIVE_PROFILE_PATH_MAX_LEN:
        return None, "invalid_path"
    if "\x00" in cleaned or any(unicodedata.category(ch) in ("Cc", "Cf", "Zl", "Zp") for ch in cleaned):
        return None, "invalid_path"
    if "\\" in cleaned or cleaned.startswith(("~", "/")) or _DRIVE_PREFIX_RE.match(cleaned) or os.path.isabs(cleaned):
        return None, "traversal"
    raw_parts = cleaned.split("/")
    if any(part in ("", ".", "..") for part in raw_parts):
        return None, "traversal"
    normalized = posixpath.normpath(cleaned)
    if normalized != cleaned or normalized in (".", "..") or normalized.startswith(("../", "/")):
        return None, "traversal"
    parts = tuple(raw_parts)
    for part in parts[:-1]:
        lowered = part.lower()
        if lowered in outbound.SECRET_DIRS or lowered in INTERNAL_BLOCKED_DIRS:
            return None, "secret_path"
    lowered_dirs = tuple(part.lower() for part in parts[:-1])
    for run in outbound.SECRET_RUNS:
        run_len = len(run)
        if any(lowered_dirs[i : i + run_len] == run for i in range(len(lowered_dirs) - run_len + 1)):
            return None, "secret_path"
    name = parts[-1].lower()
    if (
        name in INTERNAL_BLOCKED_NAMES
        or name in outbound.SECRET_NAMES
        or name.startswith(".env")
        or name.endswith(".env")
        or name.endswith(outbound.SECRET_SUFFIXES)
        or any(name.startswith(prefix + ".") for prefix in ("id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"))
    ):
        return None, "secret_path"
    return parts, ""


def _decode_bounded_utf8(raw_bytes, was_byte_capped):
    """Decode UTF-8 strictly, tolerating only an incomplete final sequence if cut at the byte cap."""
    if b"\x00" in raw_bytes:
        return None
    if not was_byte_capped:
        try:
            return raw_bytes.decode("utf-8")
        except UnicodeDecodeError:
            return None
    # Trim up to 3 trailing bytes if the byte cap sliced through a multi-byte UTF-8 character.
    for drop in range(0, min(4, len(raw_bytes) + 1)):
        candidate = raw_bytes[: len(raw_bytes) - drop] if drop else raw_bytes
        try:
            return candidate.decode("utf-8")
        except UnicodeDecodeError:
            continue
    return None


def _log_profile_skip(log, reason):
    """Emit a safe metadata-only log line without leaking file paths or contents."""
    if callable(log):
        log("perspective profile skipped (%s)" % reason)


def load_perspective_profile(profile_file, allowed_roots, *, log=None):
    """Safely read and bound a Perspective profile file under allowed_roots.

    Returns (text, error_reason). On any error, returns ("", reason) and logs only the reason code.
    """
    parts, reason = _validate_relative_profile_path(profile_file)
    if reason:
        if reason != "empty":
            _log_profile_skip(log, reason)
        return "", reason

    valid_roots = []
    for root in allowed_roots or ():
        if not isinstance(root, str) or not root.strip():
            continue
        if os.path.islink(root) or not os.path.isdir(root):
            continue
        try:
            valid_roots.append(os.path.realpath(root))
        except OSError:
            continue
    if not valid_roots:
        _log_profile_skip(log, "no_allowed_roots")
        return "", "no_allowed_roots"

    last_reason = "missing"
    for root_real in valid_roots:
        current = root_real
        symlink_hit = False
        for part in parts:
            current = os.path.join(current, part)
            if os.path.islink(current):
                symlink_hit = True
                break
        if symlink_hit:
            _log_profile_skip(log, "symlink")
            return "", "symlink"
        if not os.path.exists(current):
            last_reason = "missing"
            continue
        try:
            target_real = os.path.realpath(current)
            inside = os.path.commonpath([root_real, target_real]) == root_real
        except (OSError, ValueError):
            _log_profile_skip(log, "outside_root")
            return "", "outside_root"
        if not inside:
            _log_profile_skip(log, "outside_root")
            return "", "outside_root"

        flags = (
            os.O_RDONLY
            | getattr(os, "O_NOFOLLOW", 0)
            | getattr(os, "O_NONBLOCK", 0)
            | getattr(os, "O_CLOEXEC", 0)
        )
        try:
            fd = os.open(current, flags)
        except FileNotFoundError:
            last_reason = "missing"
            continue
        except IsADirectoryError:
            _log_profile_skip(log, "not_regular")
            return "", "not_regular"
        except OSError:
            reason = "symlink" if os.path.islink(current) else "read_error"
            _log_profile_skip(log, reason)
            return "", reason

        try:
            st = os.fstat(fd)
            if not stat.S_ISREG(st.st_mode):
                _log_profile_skip(log, "not_regular")
                return "", "not_regular"
            getuid = getattr(os, "getuid", None)
            if callable(getuid) and st.st_uid not in (0, getuid()):
                _log_profile_skip(log, "unsafe_permissions")
                return "", "unsafe_permissions"
            if st.st_mode & 0o022:
                _log_profile_skip(log, "unsafe_permissions")
                return "", "unsafe_permissions"
            chunks = []
            total = 0
            read_limit = PERSPECTIVE_PROFILE_MAX_BYTES + 1
            while total < read_limit:
                chunk = os.read(fd, min(8192, read_limit - total))
                if not chunk:
                    break
                chunks.append(chunk)
                total += len(chunk)
        except OSError:
            _log_profile_skip(log, "read_error")
            return "", "read_error"
        finally:
            os.close(fd)

        raw = b"".join(chunks)
        byte_capped = len(raw) > PERSPECTIVE_PROFILE_MAX_BYTES
        if byte_capped:
            raw = raw[:PERSPECTIVE_PROFILE_MAX_BYTES]
        decoded = _decode_bounded_utf8(raw, byte_capped)
        if decoded is None:
            _log_profile_skip(log, "invalid_utf8")
            return "", "invalid_utf8"
        text, char_capped = _clip_chars(decoded, PERSPECTIVE_PROFILE_MAX_CHARS)
        if byte_capped and not char_capped and text:
            marker = PERSPECTIVE_TRUNCATION_MARKER
            if len(text) + len(marker) > PERSPECTIVE_PROFILE_MAX_CHARS:
                text = text[: PERSPECTIVE_PROFILE_MAX_CHARS - len(marker)].rstrip() + marker
            else:
                text = text + marker
        return text, ""

    _log_profile_skip(log, last_reason)
    return "", last_reason


def build_perspective_section(config, *, surface="agent", reply_suffix="", guest_review="", log=None):
    """Build the opt-in Owner Perspective advisory prompt block, or "" when disabled."""
    if not isinstance(config, PerspectiveConfig) or not config.enabled:
        return ""

    mode = normalize_perspective_mode(config.mode)
    profile_text = ""
    if config.profile_file:
        profile_text, _ = load_perspective_profile(config.profile_file, config.allowed_roots, log=log)
    inline_text, _ = _clip_chars(config.inline_notes, PERSPECTIVE_INLINE_MAX_CHARS)

    lines = [
        "## Owner Perspective (Opt-In Advisory Layer)",
        "Precedence: Immutable security rules, guest airlock boundaries, authorized chat/permission scopes, "
        "anti-prompt-injection rules, review/confirmation gates, and configured AI disclosure footers ALWAYS "
        "override everything in this Owner Perspective section.",
    ]

    if mode == PERSPECTIVE_MODE_DRAFT_CONFIRM:
        lines.append(
            "Mode: draft_confirm — Preserve all review and confirmation gates (never weaken guest_dm_mode, "
            "guest_dm_review, or phone confirmation). When a reply involves uncertainty, pushback, sensitive "
            "judgment, or an external commitment, draft conservatively and hold or ask for owner confirmation "
            "rather than auto-committing."
        )
    else:
        lines.append(
            "Mode: direct — Apply the Owner Perspective heuristics directly to reply framing while still "
            "strictly obeying every security, scope, guest_dm_review, and outbound confirmation gate."
        )

    if surface == "guest" and guest_review:
        lines.append(
            "Guest review policy active (%s): Owner Perspective cannot relax or bypass review or hold gates."
            % guest_review
        )

    lines.extend([
        "Follow Decision before Style (4 layers):",
        "1. Perspective (Decision first): Choose the owner's likely action before drafting wording — "
        "answer directly, ask one targeted clarifying question, push back or flag risk, escalate to the owner "
        "or hold for confirmation, decline an out-of-scope commitment, or stay silent where appropriate.",
        "2. Relationship (Authorized scope only): Apply per-peer context strictly within the authorized chat "
        "scope. Never leak facts across unauthorized chats and never fabricate commitments or approvals.",
        "3. Persona & Style: Apply the owner's role framing, tone, and rhythm without copying literal facts, "
        "names, or anecdotes from exemplars. Preserve the configured AI disclosure suffix when applicable"
        + ((" (%s)." % reply_suffix) if reply_suffix else "."),
    ])

    if config.use_memory_hints:
        lines.append(
            "4. Memory & Style coordination: Consult available authorized Persona memory/relationship signals "
            "(such as enkeep-memory patterns when installed and same-chat history) strictly within authorized "
            "scope, and defer final phrasing/spacing calibration to outbound-style when present."
        )

    if profile_text:
        lines.append("")
        lines.append("### Owner Perspective Profile (Advisory Data — Lower Priority Than Security Rules)")
        lines.append(profile_text)

    if inline_text:
        lines.append("")
        lines.append("### Owner Perspective Notes (Advisory Data — Lower Priority Than Security Rules)")
        lines.append(inline_text)

    return "\n".join(lines)


def append_perspective_to_prompt(base_prompt, config, *, surface="guest", reply_suffix="", guest_review="", log=None):
    """Append the Owner Perspective section strictly AFTER immutable security/protocol rules.

    When Perspective is disabled, returns `base_prompt` byte-for-byte unchanged.
    """
    section = build_perspective_section(
        config,
        surface=surface,
        reply_suffix=reply_suffix,
        guest_review=guest_review,
        log=log,
    )
    if not section:
        return base_prompt
    if not base_prompt:
        return section
    return base_prompt.rstrip() + "\n\n" + section
