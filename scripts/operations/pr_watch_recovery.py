"""Bounded recovery of watcher-owned worktrees and Git fetch debris."""
import json
import math
import os
import re
import shutil
import tempfile
import time
from pathlib import Path

from pr_watch_common import WatchError, bounded, checked, run

STORAGE_ERROR = re.compile(r"(?:no space left|out of diskspace|\bENOSPC\b)", re.I)
OBJECT_ERROR = re.compile(r"(?:object file|corrupt|missing necessary objects|invalid index-pack|unable to read [0-9a-f]{40}|bad object)", re.I)


def owned_root(state_file):
    return Path(state_file).resolve().parent / "worktrees"


def _resolve_or_none(path):
    try:
        return Path(path).resolve(strict=False)
    except (OSError, RuntimeError, ValueError):
        return None


def owned_path(state_file, path):
    """Only a real direct child of the watcher's private directory is removable."""
    try:
        root = owned_root(state_file)
        candidate = Path(path)
        resolved = candidate.resolve(strict=False)
    except (OSError, RuntimeError, ValueError) as exc:
        raise WatchError("refusing to clean a path outside watcher-owned worktrees") from exc
    if candidate.is_symlink() or candidate.parent != root or resolved.parent != root or resolved == root:
        raise WatchError("refusing to clean a path outside watcher-owned worktrees")
    return resolved


def atomic_leases(state_file, data):
    """Store private lease state with atomic temp-file creation and replacement."""
    path = Path(state_file)
    path.parent.mkdir(parents=True, exist_ok=True)
    payload = json.dumps(data, ensure_ascii=False, indent=2, sort_keys=True) + "\n"
    fd, tmp_name = tempfile.mkstemp(dir=path.parent, prefix=path.name + ".", suffix=".tmp")
    tmp_path = Path(tmp_name)
    handle = None
    try:
        os.fchmod(fd, 0o600)
        handle = os.fdopen(fd, "w", encoding="utf-8")
        fd = None
        handle.write(payload)
        handle.flush()
        os.fsync(handle.fileno())
        handle.close()
        handle = None
        os.replace(tmp_path, path)
    except BaseException:
        if handle is not None:
            try:
                handle.close()
            except OSError:
                pass
        elif fd is not None:
            try:
                os.close(fd)
            except OSError:
                pass
        try:
            tmp_path.unlink(missing_ok=True)
        except OSError:
            pass
        raise


def _lease_expired(lease, now, older_than):
    """Return True only when a lease record has a finite, non-boolean expired heartbeat."""
    if not isinstance(lease, dict):
        return False
    heartbeat = lease.get("heartbeat", 0)
    if isinstance(heartbeat, bool):
        return False
    try:
        value = float(heartbeat)
    except (TypeError, ValueError, OverflowError):
        return False
    if not math.isfinite(value):
        return False
    return now - value >= older_than


def _index_leases(state_file, leases):
    """Index leases by canonical owned path while preserving traversal aliases as protection."""
    root = owned_root(state_file)
    raw_keys = {}
    records = {}
    protected_aliases = set()
    for raw_key, lease in leases.items():
        if not isinstance(raw_key, str):
            continue
        try:
            canonical = owned_path(state_file, raw_key)
        except WatchError:
            resolved = _resolve_or_none(raw_key)
            if resolved is not None and resolved.parent == root and resolved != root:
                protected_aliases.add(resolved)
            continue
        raw_keys.setdefault(canonical, []).append(raw_key)
        records.setdefault(canonical, []).append(lease)
    return raw_keys, records, protected_aliases


def _path_blocked(path, records, protected_aliases, keep, now, older_than, repo):
    is_orphan_companion = path.name.endswith("-base-check")
    companion = None if is_orphan_companion else Path(str(path) + "-base-check")
    parent_worktree = Path(str(path)[:-len("-base-check")]) if is_orphan_companion else None
    if (path in keep or (companion is not None and companion in keep)
            or (parent_worktree is not None and parent_worktree in keep)):
        return True
    if (path in protected_aliases or (companion is not None and companion in protected_aliases)
            or (parent_worktree is not None and parent_worktree in protected_aliases)):
        return True
    main_records = records.get(path)
    if not main_records:
        return True
    companion_records = () if companion is None else records.get(companion, ())
    for item in (*main_records, *companion_records):
        if not isinstance(item, dict) or item.get("active") or not _lease_expired(item, now, older_than):
            return True
    if repo is not None:
        if any(item.get("repository") != repo for item in main_records):
            return True
        if any(item.get("repository") not in (None, repo) for item in companion_records):
            return True
    return False


def reclaim_worktrees(checkout, state_file, protected=(), older_than=86400, state=None, repo=None):
    """Reclaim expired leases using one lock-protected state snapshot."""
    if state is not None:
        state.lock.acquire()
    try:
        current = state.data if state is not None else json.loads(Path(state_file).read_text(encoding="utf-8"))
        if not isinstance(current, dict):
            return 0
        leases = current.get("worktree_leases", {})
        if not isinstance(leases, dict):
            return 0
        keep = set()
        for path in protected:
            resolved = _resolve_or_none(path)
            if resolved is not None:
                keep.add(resolved)
        raw_keys, records, protected_aliases = _index_leases(state_file, leases)
        now = time.time()
        candidates = []
        for path in list(records):
            is_orphan_companion = path.name.endswith("-base-check")
            if is_orphan_companion:
                parent_worktree = Path(str(path)[:-len("-base-check")])
                if parent_worktree in records or parent_worktree in protected_aliases:
                    continue
            if _path_blocked(path, records, protected_aliases, keep, now, older_than, repo):
                continue
            candidates.append(path)
        if not candidates:
            return 0
        removed = 0
        for path in candidates:
            is_orphan_companion = path.name.endswith("-base-check")
            companion = None if is_orphan_companion else Path(str(path) + "-base-check")
            if is_orphan_companion:
                parent_worktree = Path(str(path)[:-len("-base-check")])
                if parent_worktree in records or parent_worktree in protected_aliases:
                    continue
            if _path_blocked(path, records, protected_aliases, keep, time.time(), older_than, repo):
                continue
            try:
                existed = path.exists() or (companion is not None and companion.exists())
                if companion is not None and companion.exists():
                    remove_worktree(checkout, state_file, companion)
                if path.exists():
                    remove_worktree(checkout, state_file, path)
                if not path.exists() and (companion is None or not companion.exists()):
                    for key in raw_keys.pop(path, ()):
                        leases.pop(key, None)
                    records.pop(path, None)
                    if companion is not None:
                        for key in raw_keys.pop(companion, ()):
                            leases.pop(key, None)
                        records.pop(companion, None)
                    if existed:
                        removed += 1
                    try:
                        atomic_leases(state_file, current)
                    except OSError:
                        # The confirmed removal still freed storage. Keep
                        # the in-memory lease cleanup for the next write;
                        # a metadata outage must not undo that recovery.
                        pass
            except (WatchError, OSError):
                continue
        run(["git", "worktree", "prune", "--expire", "now"], cwd=checkout, timeout=90)
        return removed
    finally:
        if state is not None:
            state.lock.release()


def _gitdir_target(admin_dir):
    pointer = admin_dir / "gitdir"
    if not pointer.is_file() or pointer.is_symlink():
        return None
    try:
        raw = pointer.read_text(encoding="utf-8").strip()
    except (OSError, UnicodeDecodeError):
        return None
    if not raw:
        return None
    target = Path(raw)
    if not target.is_absolute():
        target = admin_dir / target
    return _resolve_or_none(target)


def registration_path(checkout, candidate):
    """Resolve only this checkout's own administrative worktree directory."""
    common_text = checked(["git", "rev-parse", "--git-common-dir"], cwd=checkout).strip()
    common = (Path(checkout).resolve() / common_text).resolve() if not Path(common_text).is_absolute() else Path(common_text).resolve()
    worktrees_dir = (common / "worktrees").resolve(strict=False)
    expected_marker = (candidate / ".git").resolve(strict=False)

    marker = candidate / ".git"
    if marker.is_symlink():
        raise WatchError("worktree registration does not match the owned checkout")
    if marker.is_dir():
        raise WatchError("refusing to remove a standalone Git repository")
    if marker.is_file():
        try:
            lines = marker.read_text(encoding="utf-8").splitlines()
        except (OSError, UnicodeDecodeError) as exc:
            raise WatchError("worktree registration does not match the owned checkout") from exc
        if not lines or not lines[0].strip().startswith("gitdir:") or any(line.strip() for line in lines[1:]):
            raise WatchError("worktree registration does not match the owned checkout")
        raw_ref = lines[0].strip()[len("gitdir:"):].strip()
        if not raw_ref:
            raise WatchError("worktree registration does not match the owned checkout")
        referenced = Path(raw_ref)
        if not referenced.is_absolute():
            referenced = candidate / referenced
        try:
            resolved_ref = referenced.resolve(strict=False)
        except (OSError, RuntimeError, ValueError) as exc:
            raise WatchError("worktree registration does not match the owned checkout") from exc
        if referenced.is_symlink() or resolved_ref.is_symlink() or resolved_ref.parent != worktrees_dir:
            raise WatchError("worktree registration does not match the owned checkout")
        if resolved_ref.exists():
            target = _gitdir_target(resolved_ref)
            if target is not None and target != expected_marker:
                raise WatchError("worktree registration does not match the owned checkout")
            return resolved_ref

    if worktrees_dir.is_symlink():
        raise WatchError("worktree registration does not match the owned checkout")
    if worktrees_dir.is_dir():
        matched = None
        for entry in sorted(worktrees_dir.iterdir()):
            if entry.is_symlink():
                raise WatchError("worktree registration does not match the owned checkout")
            if not entry.is_dir():
                continue
            if matched is None and _gitdir_target(entry) == expected_marker:
                matched = entry.resolve(strict=False)
        if matched is not None:
            return matched

    destination = worktrees_dir / candidate.name
    if destination.is_symlink():
        raise WatchError("worktree registration does not match the owned checkout")
    if not destination.exists():
        return None
    target = _gitdir_target(destination)
    if target is not None and target != expected_marker:
        return None
    return destination


def remove_worktree(checkout, state_file, path):
    """Remove one known checkout; never delete a still-registered Git worktree."""
    if not path:
        return
    candidate = owned_path(state_file, path)
    registration = registration_path(checkout, candidate)
    result = run(["git", "worktree", "remove", "--force", str(candidate)], cwd=checkout, timeout=90)
    if result.returncode:
        if candidate.exists():
            if registration is not None and registration.exists():
                raise WatchError("refusing to delete a registered worktree: " + bounded(result.stderr, 800))
            # A missing registration is the only case where a directory can be
            # residual debris. Prune stale metadata, then verify once more.
            run(["git", "worktree", "prune", "--expire", "now"], cwd=checkout, timeout=90)
            registration = registration_path(checkout, candidate)
            if registration is not None and registration.exists():
                raise WatchError("worktree registration remains after pruning: " + bounded(result.stderr, 800))
            if candidate.exists():
                # The caller created this exact mkdtemp reservation. Once Git
                # no longer registers it, clean only that watcher-owned path;
                # no other directory is eligible for recursive deletion.
                shutil.rmtree(candidate)
    run(["git", "worktree", "prune", "--expire", "now"], cwd=checkout, timeout=90)
    if candidate.exists():
        raise WatchError("Git returned success but the watcher-owned worktree still exists")


def recover_object_debris(checkout):
    """Discard only incomplete local objects; refetching restores their contents.

    Never prune reachable objects, expire reflogs, reset a checkout, or remove
    the shared object database. A corrupt nonempty object remains a fail-closed
    error for the caller rather than being mistaken for repaired source code.
    """
    checkout = Path(checkout).resolve()
    common_text = checked(["git", "rev-parse", "--git-common-dir"], cwd=checkout).strip()
    common = (checkout / common_text).resolve() if not Path(common_text).is_absolute() else Path(common_text).resolve()
    if common.name != ".git" or not common.is_dir() or common.is_symlink():
        raise WatchError("refusing to repair objects outside the trusted Git common directory")
    objects = common / "objects"
    if objects.is_symlink():
        raise WatchError("refusing to repair symlinked Git objects directory")
    if not objects.is_dir():
        return 0
    removed = 0
    try:
        entries = list(objects.iterdir())
    except FileNotFoundError:
        return 0
    for directory in entries:
        if not re.fullmatch(r"[0-9a-f]{2}", directory.name) or directory.is_symlink() or not directory.is_dir():
            continue
        try:
            items = list(directory.iterdir())
        except FileNotFoundError:
            continue
        for item in items:
            if not re.fullmatch(r"[0-9a-f]{38}", item.name) or item.is_symlink():
                continue
            try:
                if item.is_file() and item.stat().st_size == 0:
                    item.unlink()
                    removed += 1
            except FileNotFoundError:
                continue
    pack = objects / "pack"
    # Temporary pack files can belong to long-running index-pack operations;
    # age alone is not proof of abandonment and never authorizes deletion.
    return removed


def recover_worktree_failure(checkout, state_file, error, protected=(), state=None, repo=None):
    """Repair a known infrastructure condition and report whether to retry once."""
    if STORAGE_ERROR.search(str(error)):
        removed = reclaim_worktrees(checkout, state_file, protected, state=state, repo=repo)
        if not removed:
            return False
        return True
    if OBJECT_ERROR.search(str(error)):
        return recover_object_debris(checkout) > 0
    return False
