#!/usr/bin/env python3
"""Runs the App Store Connect CLI (`asc`, github.com/rorkai/App-Store-Connect-CLI) with this person's API key.

The key comes from the same place as the rest of the release scripts: ASC_KEY_ID, ASC_ISSUER_ID, ASC_PRIVATE_KEY_PATH
(or ASC_KEY_PATH) and ASC_APP_ID in the environment, else app_store.key_id / issuer_id / key_path / app_id in the
config (docs/operations/config.md). The .p8 file stays outside the repository; nothing here prints it or the issuer id.

  python3 scripts/release/asc_cli.py check                  # offline: binary, key, app id; no request is sent
  python3 scripts/release/asc_cli.py install                # download the pinned release and verify its sha256
  python3 scripts/release/asc_cli.py upload-ipa --ipa <ipa> # verify signed IPA gates, then upload with timeout/retry
  python3 scripts/release/asc_cli.py export-metadata ...    # write ipa-export.json (build, sha256, bytes, checkout)
  python3 scripts/release/asc_cli.py <asc arguments…>       # e.g. builds list --output table

The pinned release is downloaded once into ~/.cache/persona/asc/<version>/. ASC_BIN runs another build instead
(your own fork, `go build -o ~/bin/asc .` in its checkout). Telemetry is always off.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import plistlib
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request
import zipfile

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
import persona_config  # noqa: E402

REPO_ROOT = Path(__file__).resolve().parents[2]
VERSION = "6.4.0"
# From asc_<version>_checksums.txt of the release.
SHA256 = {
    "macOS_arm64": "2743dc84d1351ca62c1ab561dade8026f465158dc09ceff7a6125f54e7788ee1",
    "macOS_amd64": "7a278c00c3f4ec9795baefb09ee1a4d4c7c7aefc06fc6aab71d1a010950e13bf",
    "linux_arm64": "9c065a903762e3f75d9120fdc7b7c52be035f58bccc64eeba8680bb6c0d1977d",
    "linux_amd64": "756b6f7b81b7fda8856723c2ba15fc877e9a4f73f067cda957d5e881415ccf19",
}
RELEASES = "https://github.com/rorkai/App-Store-Connect-CLI/releases/download"
# Credential sources asc would otherwise mix with ours (its stored profiles, an inline key).
FOREIGN = ("ASC_PROFILE", "ASC_BYPASS_KEYCHAIN", "ASC_CONFIG_PATH", "ASC_PRIVATE_KEY", "ASC_PRIVATE_KEY_B64")
SETUP = "See docs/operations/release.md「Releasing with asc」."

# Default ASC upload resilience settings (#33470): asc defaults to a ~30s reservation timeout, which intermittently
# hits `context deadline exceeded` on POST /v1/buildUploadFiles. Allow explicit env overrides for all three knobs.
DEFAULT_UPLOAD_TIMEOUT = "180s"
DEFAULT_UPLOAD_MAX_ATTEMPTS = 3
DEFAULT_UPLOAD_BACKOFF_SECONDS = 15.0

ALLOWED_RECOVERY_WORKFLOWS = (
    ".github/workflows/ios-release.yml",
    ".github/workflows/release-pr.yml",
)
ALLOWED_RECOVERY_PREFIXES = (
    "ios-exported-ipa-",
    "release-pr-apple-ipa-",
)
AUTHORIZED_RECOVERY_ACTOR = "chyroc"
_SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
_COMMIT_SHA_RE = re.compile(r"^[0-9a-f]{40}$")

# Non-transient failures must stop immediately with no retry (auth, invalid IPA, signing, duplicate builds, 4xx).
_NON_TRANSIENT_PATTERNS = (
    re.compile(r"(?:\b(?:http(?:/\d(?:\.\d)?)?|status(?:\s+code)?|code|error)[:\s=(]+|\()4(?:0[0134]|09|22)\b"),
    re.compile(
        r"\b(?:400\s+bad\s+request|401\s+unauthorized|403\s+forbidden|404\s+not\s+found"
        r"|409\s+conflict|422\s+unprocessable)\b"
    ),
    re.compile(r"\bunauthorized\b"),
    re.compile(r"\bnot_authorized\b"),
    re.compile(r"\bforbidden\b"),
    re.compile(r"\bauthentication\s+failed\b"),
    re.compile(r"\binvalid\s+(?:api\s+key|credentials?|token|jwt)\b"),
    re.compile(r"\bpermission\s+denied\b"),
    re.compile(r"\bduplicate\b"),
    re.compile(r"\balready\s+exists\b"),
    re.compile(r"\balready\s+been\s+used\b"),
    re.compile(r"\bredundant\s+binary\b"),
    re.compile(r"\bversion\s+must\s+be\s+higher\b"),
    re.compile(r"\bcfbundleversion\b"),
    re.compile(r"\bbundle\s+version\b"),
    re.compile(r"\binvalid\s+(?:ipa|binary|bundle|archive|signing|signature)\b"),
    re.compile(r"\bmalformed\b"),
    re.compile(r"\bbundle\s+(?:id|identifier)\b"),
    re.compile(r"\bcode\s*sign(?:ing|ature)?\b"),
    re.compile(r"\bprovisioning\s+profile\b"),
    re.compile(r"\bentitlements?\b"),
    re.compile(r"\bapp\s+not\s+found\b"),
    re.compile(r"\bentity_error\b"),
)

# Transient App Store Connect control-plane / reservation / transport failures eligible for bounded retry.
_TRANSIENT_PATTERNS = (
    re.compile(r"\bcontext\s+deadline\s+exceeded\b"),
    re.compile(r"\bclient\.timeout\s+exceeded\b"),
    re.compile(r"\bi/o\s+timeout\b"),
    re.compile(r"\btls\s+handshake\s+timeout\b"),
    re.compile(r"\bdeadline\s+exceeded\b"),
    re.compile(r"\btimed?\s*out\b"),
    re.compile(r"\bconnection\s+reset(?:\s+by\s+peer)?\b"),
    re.compile(r"\bconnection\s+refused\b"),
    re.compile(r"\bunexpected\s+eof\b"),
    re.compile(r":\s*eof\b"),
    re.compile(r"\bbroken\s+pipe\b"),
    re.compile(r"\b(?:service\s+unavailable|bad\s+gateway|gateway\s+timeout|too\s+many\s+requests)\b"),
    re.compile(r"\b(?:http(?:/\d(?:\.\d)?)?|status(?:\s+code)?|code|error)[:\s=(]+(?:429|500|502|503|504)\b"),
)
_RESERVATION_CONTEXT_PATTERNS = (
    re.compile(r"\bfailed\s+to\s+create\s+file\s+reservation\b"),
    re.compile(r"/v1/builduploadfiles\b"),
    re.compile(r"\bbuilduploadfiles\b"),
)
_RESERVATION_TRANSIENT_HINTS = (
    re.compile(r"(?<!_)\btimeout\b(?!_)"),
    re.compile(r"\btemporary\b"),
    re.compile(r"\bstream\s+error\b"),
    re.compile(r"\binternal(?:_|\s+server\s+)error\b"),
    re.compile(r"\bdial\s+tcp\b"),
)


def target() -> str:
    system = {"Darwin": "macOS", "Linux": "linux"}.get(platform.system(), platform.system())
    machine = {"x86_64": "amd64", "AMD64": "amd64", "aarch64": "arm64"}.get(platform.machine(), platform.machine())
    name = f"{system}_{machine}"
    if name not in SHA256:
        sys.exit(f"asc {VERSION} has no pinned build for {name}; set ASC_BIN to one you built. {SETUP}")
    return name


def cached() -> str:
    base = os.environ.get("XDG_CACHE_HOME") or os.path.expanduser("~/.cache")
    return os.path.join(base, "persona", "asc", VERSION, "asc")


def binary() -> str:
    """The asc to run: ASC_BIN if set, else the pinned release (not downloaded here)."""
    custom = os.environ.get("ASC_BIN", "")
    return os.path.expanduser(custom) if custom else cached()


def fetch(url: str) -> bytes:
    with urllib.request.urlopen(url, timeout=600) as resp:
        return resp.read()


def install() -> str:
    path = cached()
    if os.path.isfile(path):
        return path
    name = target()
    url = f"{RELEASES}/{VERSION}/asc_{VERSION}_{name}"
    print(f"downloading asc {VERSION} ({name})…", file=sys.stderr)
    data = fetch(url)
    digest = hashlib.sha256(data).hexdigest()
    if digest != SHA256[name]:
        sys.exit(f"{url}: sha256 {digest} is not the pinned {SHA256[name]}; not installed.")
    os.makedirs(os.path.dirname(path), exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=os.path.dirname(path))
    try:
        try:
            f = os.fdopen(fd, "wb")
        except BaseException:
            os.close(fd)
            raise
        with f:
            f.write(data)
        os.chmod(tmp, 0o755)
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise
    return path


def credentials() -> dict:
    """ASC_* for asc, from the environment first, then the config. Exits naming whatever is missing."""
    store = {}
    if os.path.exists(persona_config.path()):
        store = persona_config.load().get("app_store", {})
    out = {
        "ASC_KEY_ID": os.environ.get("ASC_KEY_ID") or store.get("key_id", ""),
        "ASC_ISSUER_ID": os.environ.get("ASC_ISSUER_ID") or store.get("issuer_id", ""),
        "ASC_PRIVATE_KEY_PATH": os.path.expanduser(
            os.environ.get("ASC_PRIVATE_KEY_PATH") or os.environ.get("ASC_KEY_PATH") or store.get("key_path", "")),
        "ASC_APP_ID": os.environ.get("ASC_APP_ID") or str(store.get("app_id", "")),
    }
    names = {"ASC_KEY_ID": "key_id", "ASC_ISSUER_ID": "issuer_id", "ASC_PRIVATE_KEY_PATH": "key_path"}
    missing = [f"{env} (app_store.{key})" for env, key in names.items() if not out[env]]
    if missing:
        sys.exit(f"no App Store Connect API key: set {', '.join(missing)} in the environment or in "
                 f"{persona_config.path()}. {SETUP}")
    key = out["ASC_PRIVATE_KEY_PATH"]
    if not os.path.isfile(key):
        sys.exit(f"the API key file {key} does not exist (ASC_PRIVATE_KEY_PATH / app_store.key_path). {SETUP}")
    if not os.access(key, os.R_OK):
        sys.exit(f"the API key file {key} is not readable. {SETUP}")
    if not out["ASC_APP_ID"]:
        del out["ASC_APP_ID"]
    return out


def child_env(creds: dict, *, default_timeout: str | None = None) -> dict:
    env = {k: v for k, v in os.environ.items() if k not in FOREIGN}
    env.update(creds)
    env["ASC_TELEMETRY_DISABLED"] = "1"
    env["DO_NOT_TRACK"] = "1"
    if default_timeout and not env.get("ASC_TIMEOUT", "").strip():
        env["ASC_TIMEOUT"] = default_timeout
    return env


def _is_builds_upload(argv: list[str]) -> bool:
    positional = [arg for arg in argv if not arg.startswith("-")]
    return positional[:2] == ["builds", "upload"]


def is_transient_upload_error(output: str) -> bool:
    """Return True only for transient ASC control-plane, reservation or transport timeout failures."""
    if not output:
        return False
    text = output.lower()
    if any(pattern.search(text) for pattern in _NON_TRANSIENT_PATTERNS):
        return False
    if any(pattern.search(text) for pattern in _TRANSIENT_PATTERNS):
        return True
    if any(pattern.search(text) for pattern in _RESERVATION_CONTEXT_PATTERNS):
        return any(pattern.search(text) for pattern in _RESERVATION_TRANSIENT_HINTS)
    return False


def _upload_max_attempts(env: dict[str, str], override: int | None = None) -> int:
    if override is not None:
        attempts = override
    else:
        raw = env.get("ASC_UPLOAD_MAX_ATTEMPTS", "").strip()
        if not raw:
            attempts = DEFAULT_UPLOAD_MAX_ATTEMPTS
        else:
            try:
                attempts = int(raw)
            except ValueError:
                sys.exit(f"ASC_UPLOAD_MAX_ATTEMPTS must be a positive integer, got {raw!r}")
    if attempts < 1:
        sys.exit(f"ASC_UPLOAD_MAX_ATTEMPTS must be >= 1, got {attempts}")
    return attempts


def _upload_backoff_seconds(env: dict[str, str], override: float | None = None) -> float:
    if override is not None:
        seconds = float(override)
    else:
        raw = env.get("ASC_UPLOAD_BACKOFF_SECONDS", "").strip()
        if not raw:
            seconds = DEFAULT_UPLOAD_BACKOFF_SECONDS
        else:
            try:
                seconds = float(raw)
            except ValueError:
                sys.exit(f"ASC_UPLOAD_BACKOFF_SECONDS must be a non-negative number, got {raw!r}")
    if not math.isfinite(seconds) or seconds < 0:
        sys.exit(f"ASC_UPLOAD_BACKOFF_SECONDS must be >= 0, got {seconds}")
    return seconds


def _write_bytes(stream, data: bytes) -> None:
    buf = getattr(stream, "buffer", None)
    if buf is not None:
        buf.write(data)
        buf.flush()
    else:
        stream.write(data.decode("utf-8", "replace"))
        stream.flush()


def _run_streaming(cmd: list[str], env: dict[str, str], *, stdout=None, stderr=None) -> tuple[int, str]:
    out_stream = sys.stdout if stdout is None else stdout
    err_stream = sys.stderr if stderr is None else stderr
    proc = subprocess.Popen(cmd, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    out_chunks: list[bytes] = []
    err_chunks: list[bytes] = []

    def pump(pipe, dst, sink: list[bytes]) -> None:
        try:
            while True:
                chunk = pipe.read(4096)
                if not chunk:
                    break
                sink.append(chunk)
                _write_bytes(dst, chunk)
        finally:
            pipe.close()

    t_out = threading.Thread(target=pump, args=(proc.stdout, out_stream, out_chunks), daemon=True)
    t_err = threading.Thread(target=pump, args=(proc.stderr, err_stream, err_chunks), daemon=True)
    t_out.start()
    t_err.start()
    t_out.join()
    t_err.join()
    code = proc.wait()
    combined = (b"".join(out_chunks) + b"\n" + b"".join(err_chunks)).decode("utf-8", "replace")
    return code, combined


def run_upload_with_retry(
    path: str,
    argv: list[str],
    env: dict[str, str],
    *,
    max_attempts: int | None = None,
    backoff_seconds: float | None = None,
    sleep_fn=time.sleep,
    stdout=None,
    stderr=None,
) -> int:
    """Run `asc builds upload` with bounded exponential backoff on transient control-plane timeouts."""
    attempts = _upload_max_attempts(env, max_attempts)
    backoff = _upload_backoff_seconds(env, backoff_seconds)
    err_stream = sys.stderr if stderr is None else stderr
    cmd = [path, *argv]
    timeout_label = env.get("ASC_TIMEOUT", DEFAULT_UPLOAD_TIMEOUT)

    for attempt in range(1, attempts + 1):
        code, combined = _run_streaming(cmd, env, stdout=stdout, stderr=err_stream)
        if code == 0:
            return 0
        if not is_transient_upload_error(combined):
            return code
        if attempt >= attempts:
            if attempts > 1:
                err_stream.write(
                    f"asc builds upload failed after {attempts} attempts with a transient error "
                    f"(ASC_TIMEOUT={timeout_label}).\n"
                )
                err_stream.flush()
            return code
        delay = backoff * (2 ** (attempt - 1))
        err_stream.write(
            f"asc builds upload attempt {attempt}/{attempts} failed with a transient error; "
            f"retrying in {delay:g}s (ASC_TIMEOUT={timeout_label})...\n"
        )
        err_stream.flush()
        sleep_fn(delay)
    return 1  # pragma: no cover


def _check_zip_member(member: zipfile.ZipInfo, root: str) -> str:
    if ((member.external_attr >> 16) & 0o170000) == 0o120000:
        raise ValueError(f"unsafe symlink member in IPA archive: {member.filename}")
    parts = os.path.normpath(member.filename).split(os.sep)
    if member.filename.startswith(("/", "\\")) or ".." in parts or "\\" in member.filename:
        raise ValueError(f"unsafe archive path in IPA: {member.filename}")
    dest = os.path.realpath(os.path.join(root, member.filename))
    if dest != root and not dest.startswith(root + os.sep):
        raise ValueError(f"unsafe archive path in IPA: {member.filename}")
    return dest


def inspect_ipa(ipa_path: str | Path) -> dict:
    """Validate an exported .ipa archive and return its size, sha256 and Info.plist identity."""
    path = Path(ipa_path)
    if not path.is_file():
        raise ValueError(f"IPA file does not exist: {path}")
    size = path.stat().st_size
    if size <= 0:
        raise ValueError(f"IPA file is empty: {path}")
    hasher = hashlib.sha256()
    with path.open("rb") as handle:
        while True:
            chunk = handle.read(65536)
            if not chunk:
                break
            hasher.update(chunk)
    digest = hasher.hexdigest()

    info_plist_member = "Payload/Persona.app/Info.plist"
    try:
        with zipfile.ZipFile(path) as archive:
            root = os.path.realpath("/ipa-root")
            members = archive.infolist()
            for member in members:
                _check_zip_member(member, root)
            if info_plist_member not in {m.filename for m in members}:
                raise ValueError(f"IPA is missing {info_plist_member}: {path}")
            plist = plistlib.loads(archive.read(info_plist_member))
    except zipfile.BadZipFile as exc:
        raise ValueError(f"IPA is not a valid zip archive ({path}): {exc}") from exc
    except (plistlib.InvalidFileException, ValueError) as exc:
        if str(exc).startswith(("unsafe ", "IPA is missing")):
            raise
        raise ValueError(f"cannot read {info_plist_member} in {path}: {exc}") from exc

    if not isinstance(plist, dict):
        raise ValueError(f"{info_plist_member} in {path} is not a dictionary")
    build = str(plist.get("CFBundleVersion", "")).strip()
    bundle_id = str(plist.get("CFBundleIdentifier", "")).strip()
    marketing = str(plist.get("CFBundleShortVersionString", "")).strip()
    if not build:
        raise ValueError(f"{info_plist_member} in {path} is missing CFBundleVersion")
    if not bundle_id:
        raise ValueError(f"{info_plist_member} in {path} is missing CFBundleIdentifier")
    for field_name, value in (("CFBundleVersion", build), ("CFBundleIdentifier", bundle_id),
                              ("CFBundleShortVersionString", marketing)):
        if any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in value):
            raise ValueError(f"{info_plist_member} {field_name} contains control characters")
    return {
        "ipa_name": path.name,
        "ipa_bytes": size,
        "sha256": digest,
        "build": build,
        "marketing_version": marketing,
        "bundle_id": bundle_id,
    }


def _safe_extract_ipa(ipa_path: Path, dest: Path) -> Path:
    root = os.path.realpath(dest)
    with zipfile.ZipFile(ipa_path) as archive:
        for member in archive.infolist():
            target = _check_zip_member(member, root)
            if member.is_dir():
                os.makedirs(target, exist_ok=True)
                continue
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with archive.open(member) as src, open(target, "wb") as dst:
                shutil.copyfileobj(src, dst)
            mode = (member.external_attr >> 16) & 0o777
            os.chmod(target, (mode | 0o600) if mode else 0o644)
    app = dest / "Payload" / "Persona.app"
    if not app.is_dir():
        raise ValueError(f"extracted IPA is missing Payload/Persona.app: {ipa_path}")
    return app


def write_ipa_metadata(
    ipa_path: str | Path,
    out_path: str | Path,
    *,
    build: str | None = None,
    source_ref: str = "",
    checkout_sha: str = "",
    source_sha: str = "",
    run_id: str = "",
    run_attempt: str = "",
) -> dict:
    """Inspect a signed IPA and write ipa-export.json alongside it for artifact persistence and recovery."""
    info = inspect_ipa(ipa_path)
    if build is not None and str(build).strip():
        expected = str(build).strip()
        if info["build"] != expected:
            raise ValueError(
                f"IPA CFBundleVersion ({info['build']}) does not match expected build number ({expected})"
            )
    metadata = {
        "platform": "ios",
        "build": info["build"],
        "marketing_version": info["marketing_version"],
        "bundle_id": info["bundle_id"],
        "source_ref": source_ref,
        "checkout_sha": checkout_sha,
        "source_sha": source_sha,
        "run_id": str(run_id),
        "run_attempt": str(run_attempt),
        "ipa_name": info["ipa_name"],
        "ipa_bytes": info["ipa_bytes"],
        "sha256": info["sha256"],
    }
    target = Path(out_path)
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(json.dumps(metadata, indent=2) + "\n", encoding="utf-8")
    return metadata


def verify_ipa_metadata(
    ipa_path: str | Path,
    metadata_path: str | Path,
    *,
    expected_build: str | None = None,
    expected_marketing_version: str | None = None,
) -> dict:
    """Verify a persisted IPA's exact bytes, sha256 and bundle identity against ipa-export.json."""
    info = inspect_ipa(ipa_path)
    meta_file = Path(metadata_path)
    if not meta_file.is_file():
        raise ValueError(f"IPA metadata file does not exist: {meta_file}")
    try:
        metadata = json.loads(meta_file.read_text(encoding="utf-8"))
    except json.JSONDecodeError as exc:
        raise ValueError(f"IPA metadata file is not valid JSON ({meta_file}): {exc}") from exc
    if not isinstance(metadata, dict):
        raise ValueError(f"IPA metadata file must contain a JSON object: {meta_file}")

    digest = metadata.get("sha256", "")
    if not isinstance(digest, str) or not _SHA256_RE.fullmatch(digest):
        raise ValueError(f"IPA metadata sha256 is missing or malformed in {meta_file}")
    if digest != info["sha256"]:
        raise ValueError(
            f"IPA sha256 mismatch: expected {digest} from {meta_file.name}, got {info['sha256']}"
        )

    expected_bytes = metadata.get("ipa_bytes")
    if isinstance(expected_bytes, bool) or not isinstance(expected_bytes, int) or expected_bytes <= 0:
        raise ValueError(f"IPA metadata ipa_bytes is missing or invalid in {meta_file}")
    if expected_bytes != info["ipa_bytes"]:
        raise ValueError(
            f"IPA byte size mismatch: expected {expected_bytes} from {meta_file.name}, got {info['ipa_bytes']}"
        )

    meta_build = str(metadata.get("build", "")).strip()
    if not meta_build:
        raise ValueError(f"IPA metadata build is missing in {meta_file}")
    if meta_build != info["build"]:
        raise ValueError(
            f"IPA CFBundleVersion ({info['build']}) does not match metadata build ({meta_build})"
        )

    meta_bundle_id = str(metadata.get("bundle_id", "")).strip()
    if meta_bundle_id and meta_bundle_id != info["bundle_id"]:
        raise ValueError(
            f"IPA CFBundleIdentifier ({info['bundle_id']}) does not match metadata ({meta_bundle_id})"
        )

    meta_marketing = str(metadata.get("marketing_version", "")).strip()
    if meta_marketing and info["marketing_version"] and meta_marketing != info["marketing_version"]:
        raise ValueError(
            f"IPA CFBundleShortVersionString ({info['marketing_version']}) does not match metadata ({meta_marketing})"
        )

    meta_checkout = str(metadata.get("checkout_sha", "")).strip()
    if meta_checkout and not _COMMIT_SHA_RE.fullmatch(meta_checkout):
        raise ValueError(f"IPA metadata checkout_sha is malformed in {meta_file}: {meta_checkout!r}")

    if expected_build is not None and str(expected_build).strip():
        want_build = str(expected_build).strip()
        if info["build"] != want_build:
            raise ValueError(
                f"IPA CFBundleVersion ({info['build']}) does not match requested build number ({want_build})"
            )

    if expected_marketing_version is not None and str(expected_marketing_version).strip():
        want_marketing = str(expected_marketing_version).strip()
        if info["marketing_version"] != want_marketing:
            raise ValueError(
                f"IPA CFBundleShortVersionString ({info['marketing_version']}) does not match "
                f"requested marketing version ({want_marketing})"
            )

    return {"info": info, "metadata": metadata}


def _run_gate(runner, cmd: list[str], *, cwd: Path, env: dict[str, str] | None = None) -> None:
    res = runner(cmd, cwd=str(cwd), env=env)
    if res.returncode != 0:
        raise ValueError(f"release gate failed (exit {res.returncode}): {' '.join(cmd)}")


def verify_ipa_gates(
    ipa_path: str | Path,
    *,
    build_number: str | None = None,
    metadata_path: str | Path | None = None,
    marketing_version: str | None = None,
    repo_root: Path | None = None,
    ensure_xcodeproj: bool = True,
    runner=subprocess.run,
) -> dict:
    """Enforce full signing, entitlements, privacy, push-relay and build-number gates on an exported IPA."""
    ipa = Path(ipa_path).resolve()
    root = REPO_ROOT if repo_root is None else Path(repo_root).resolve()

    metadata = None
    if metadata_path is not None:
        verified = verify_ipa_metadata(
            ipa,
            metadata_path,
            expected_build=build_number,
            expected_marketing_version=marketing_version,
        )
        info = verified["info"]
        metadata = verified["metadata"]
    else:
        info = inspect_ipa(ipa)
        if build_number is not None and str(build_number).strip():
            want_build = str(build_number).strip()
            if info["build"] != want_build:
                raise ValueError(
                    f"IPA CFBundleVersion ({info['build']}) does not match requested build number ({want_build})"
                )
        if marketing_version is not None and str(marketing_version).strip():
            want_marketing = str(marketing_version).strip()
            if info["marketing_version"] != want_marketing:
                raise ValueError(
                    f"IPA CFBundleShortVersionString ({info['marketing_version']}) does not match "
                    f"requested marketing version ({want_marketing})"
                )

    if os.path.exists(persona_config.path()):
        configured_bundle = persona_config.get(persona_config.load(), "app.bundle_id", "")
        if configured_bundle and info["bundle_id"] != configured_bundle:
            raise ValueError(
                f"IPA CFBundleIdentifier ({info['bundle_id']}) does not match configured app.bundle_id ({configured_bundle})"
            )

    _run_gate(runner, [sys.executable, str(root / "scripts/release/check_push_relay.py"), "config"], cwd=root)

    expected_sha = str((metadata or {}).get("checkout_sha", "")).strip()
    if expected_sha and (root / ".git").exists():
        rev = runner(["git", "rev-parse", "HEAD"], cwd=str(root), capture_output=True)
        if rev.returncode != 0:
            raise ValueError(f"failed to resolve git HEAD in {root} while validating IPA checkout_sha")
        raw_head = rev.stdout if isinstance(rev.stdout, bytes) else str(rev.stdout).encode("utf-8")
        actual_sha = raw_head.decode("utf-8", "replace").strip()
        if actual_sha.lower() != expected_sha.lower():
            raise ValueError(
                f"checked-out repository HEAD ({actual_sha}) does not match IPA metadata checkout_sha ({expected_sha})"
            )

    if ensure_xcodeproj:
        _run_gate(runner, [sys.executable, str(root / "scripts/persona_config.py"), "xcconfig"], cwd=root)
        gen_env = {k: v for k, v in os.environ.items() if k != "PERSONA_LEAN_DEV_BUILD"}
        if os.path.exists(persona_config.path()):
            cfg = persona_config.load()
            for key, value in persona_config.env(cfg).items():
                if key.startswith("PERSONA_") and key not in gen_env:
                    gen_env[key] = value
        _run_gate(runner, ["xcodegen", "generate", "-q"], cwd=root / "apple", env=gen_env)

    with tempfile.TemporaryDirectory(prefix="persona-ipa-verify-") as tmp:
        app = _safe_extract_ipa(ipa, Path(tmp))
        cs = runner(["codesign", "-d", "--entitlements", "-", "--xml", str(app)], capture_output=True)
        if cs.returncode != 0:
            raw_err = cs.stderr or cs.stdout or b""
            detail = raw_err.decode("utf-8", "replace").strip() if isinstance(raw_err, bytes) else str(raw_err).strip()
            raise ValueError(f"codesign verification failed for {app.name}: {detail}")
        raw_out = cs.stdout if isinstance(cs.stdout, bytes) else str(cs.stdout).encode("utf-8")
        try:
            signed_ents = plistlib.loads(raw_out) if raw_out.strip() else {}
        except Exception as exc:
            raise ValueError(f"cannot parse signed entitlements from {app.name}: {exc}") from exc
        if not isinstance(signed_ents, dict) or signed_ents.get("aps-environment") != "production":
            got = signed_ents.get("aps-environment") if isinstance(signed_ents, dict) else None
            raise ValueError(f"aps-environment is not production in the exported IPA: got {got!r}")

        binary_file = app / "Persona"
        if not binary_file.is_file():
            raise ValueError(f"exported IPA is missing executable {app.name}/Persona")

        _run_gate(runner, [sys.executable, str(root / "scripts/release/check_bundle_strings.py"), str(app)], cwd=root)
        watch_app = app / "Watch" / "Persona.app"
        if watch_app.is_dir():
            _run_gate(
                runner,
                [sys.executable, str(root / "scripts/release/check_bundle_strings.py"), str(watch_app)],
                cwd=root,
            )
        _run_gate(runner, [sys.executable, str(root / "scripts/release/check_bundle_privacy.py"), str(app)], cwd=root)
        _run_gate(runner, [sys.executable, str(root / "scripts/release/check_push_relay.py"), "bundle", str(app)], cwd=root)
        _run_gate(runner, [sys.executable, str(root / "scripts/release/debug_switches.py"), "check", str(binary_file)], cwd=root)

    _run_gate(runner, [sys.executable, str(root / "scripts/release/entitlements.py"), "check", str(ipa)], cwd=root)
    return info


def resolve_recovery_artifact(
    run_data: dict,
    artifacts: list[dict],
    *,
    repository: str,
    requested_name: str = "",
) -> dict:
    """Validate that a workflow run and its persisted IPA artifact belong to an authorized same-repo release."""
    if not isinstance(run_data, dict):
        raise ValueError("workflow run metadata must be a JSON object")
    run_repo = (run_data.get("repository") or {}).get("full_name", "")
    if run_repo != repository:
        raise ValueError(f"recovery run belongs to {run_repo!r}, expected {repository!r}")
    workflow_path = run_data.get("path", "")
    if workflow_path not in ALLOWED_RECOVERY_WORKFLOWS:
        raise ValueError(
            f"recovery run workflow {workflow_path!r} is not an authorized Apple release workflow"
        )
    actor = (run_data.get("actor") or {}).get("login", "")
    triggering = (run_data.get("triggering_actor") or {}).get("login", "")
    if actor != AUTHORIZED_RECOVERY_ACTOR or triggering != AUTHORIZED_RECOVERY_ACTOR:
        raise ValueError(
            f"recovery run actors ({actor!r}/{triggering!r}) are not authorized ({AUTHORIZED_RECOVERY_ACTOR!r})"
        )

    run_id = run_data.get("id")
    wanted = requested_name.strip()
    if wanted and not wanted.startswith(ALLOWED_RECOVERY_PREFIXES):
        raise ValueError(
            f"requested artifact {wanted!r} does not start with an authorized IPA artifact prefix"
        )

    candidates = []
    for item in artifacts:
        if not isinstance(item, dict) or item.get("expired"):
            continue
        name = str(item.get("name", ""))
        if not name.startswith(ALLOWED_RECOVERY_PREFIXES):
            continue
        wf_run_id = (item.get("workflow_run") or {}).get("id")
        if run_id is not None and wf_run_id is not None and int(wf_run_id) != int(run_id):
            continue
        if wanted and name != wanted:
            continue
        candidates.append(item)

    if not candidates:
        if wanted:
            raise ValueError(f"no unexpired IPA artifact named {wanted!r} found in run {run_id}")
        raise ValueError(f"no unexpired persisted IPA artifact found in run {run_id}")
    if len(candidates) > 1:
        names = ", ".join(sorted(str(c.get("name", "")) for c in candidates))
        raise ValueError(
            f"multiple IPA artifacts found in run {run_id} ({names}); specify ipa_artifact_name explicitly"
        )
    return candidates[0]


def check() -> int:
    creds = credentials()
    key = creds["ASC_PRIVATE_KEY_PATH"]
    mode = stat.S_IMODE(os.stat(key).st_mode)
    path = binary()
    if os.environ.get("ASC_BIN"):
        where = f"{path} (ASC_BIN)"
        if not os.path.isfile(path) or not os.access(path, os.X_OK):
            sys.exit(f"ASC_BIN={path} is not an executable file.")
    else:
        where = f"{path} ({'installed' if os.path.isfile(path) else 'not installed yet: the first run downloads it'})"
    print(f"asc       {VERSION} pinned, {where}")
    print(f"key id    …{creds['ASC_KEY_ID'][-4:]}")
    print("issuer id set")
    print(f"key file  {key} (mode {mode:o}{', readable by others: chmod 600 it' if mode & 0o077 else ''})")
    print(f"app id    {creds.get('ASC_APP_ID', 'not set (pass --app to commands that need it)')}")
    print("ok: asc will run with this key (nothing was sent to App Store Connect)")
    return 0


def _cmd_export_metadata(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog="asc_cli.py export-metadata")
    parser.add_argument("--ipa", required=True)
    parser.add_argument("--out", required=True)
    parser.add_argument("--build-number", default="")
    parser.add_argument("--source-ref", default="")
    parser.add_argument("--checkout-sha", default="")
    parser.add_argument("--source-sha", default="")
    parser.add_argument("--run-id", default="")
    parser.add_argument("--run-attempt", default="")
    args = parser.parse_args(argv)
    try:
        meta = write_ipa_metadata(
            args.ipa,
            args.out,
            build=args.build_number or None,
            source_ref=args.source_ref,
            checkout_sha=args.checkout_sha,
            source_sha=args.source_sha,
            run_id=args.run_id,
            run_attempt=args.run_attempt,
        )
    except ValueError as exc:
        sys.exit(str(exc))
    print(
        f"exported IPA metadata: build={meta['build']} bytes={meta['ipa_bytes']} sha256={meta['sha256']}"
    )
    return 0


def _cmd_resolve_recovery_artifact(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(prog="asc_cli.py resolve-recovery-artifact")
    parser.add_argument("--run-json", required=True)
    parser.add_argument("--artifacts-json", required=True)
    parser.add_argument("--repository", required=True)
    parser.add_argument("--name", default="")
    args = parser.parse_args(argv)
    try:
        run_data = json.loads(Path(args.run_json).read_text(encoding="utf-8"))
        raw_artifacts = json.loads(Path(args.artifacts_json).read_text(encoding="utf-8"))
        artifacts = raw_artifacts.get("artifacts", []) if isinstance(raw_artifacts, dict) else raw_artifacts
        chosen = resolve_recovery_artifact(
            run_data,
            artifacts,
            repository=args.repository,
            requested_name=args.name,
        )
    except (OSError, json.JSONDecodeError, ValueError) as exc:
        sys.exit(str(exc))
    print(chosen["name"])
    return 0


def _cmd_upload_ipa(argv: list[str], *, sleep_fn=time.sleep) -> int:
    parser = argparse.ArgumentParser(prog="asc_cli.py upload-ipa")
    parser.add_argument("--ipa", required=True, help="Path to an exported signed Persona.ipa")
    parser.add_argument("--build-number", default="", help="Expected CFBundleVersion (defaults to IPA Info.plist)")
    parser.add_argument("--marketing-version", default="", help="Optional expected CFBundleShortVersionString")
    parser.add_argument("--metadata", default="", help="Optional ipa-export.json to verify sha256/bytes/build against")
    parser.add_argument("--repo-root", default="", help="Target source checkout to validate entitlements and gates against")
    parser.add_argument("--output", default="table", help="asc output format (default: table)")
    parser.add_argument("--skip-xcodegen", action="store_true", help="Do not run xcodegen before entitlements check")
    args = parser.parse_args(argv)
    try:
        info = verify_ipa_gates(
            args.ipa,
            build_number=args.build_number or None,
            metadata_path=args.metadata or None,
            marketing_version=args.marketing_version or None,
            repo_root=Path(args.repo_root) if args.repo_root else None,
            ensure_xcodeproj=not args.skip_xcodegen,
        )
    except ValueError as exc:
        sys.exit(str(exc))

    check()
    creds = credentials()
    path = binary() if os.environ.get("ASC_BIN") else install()
    upload_argv = [
        "builds",
        "upload",
        "--ipa",
        str(Path(args.ipa).resolve()),
        "--build-number",
        info["build"],
        "--output",
        args.output,
    ]
    env = child_env(creds, default_timeout=DEFAULT_UPLOAD_TIMEOUT)
    return run_upload_with_retry(path, upload_argv, env, sleep_fn=sleep_fn)


def main(argv) -> int:
    if argv[:1] == ["check"]:
        return check()
    if argv[:1] == ["install"]:
        print(install())
        return 0
    if argv[:1] == ["export-metadata"]:
        return _cmd_export_metadata(argv[1:])
    if argv[:1] == ["resolve-recovery-artifact"]:
        return _cmd_resolve_recovery_artifact(argv[1:])
    if argv[:1] == ["upload-ipa"]:
        return _cmd_upload_ipa(argv[1:])
    offline = not argv or argv[0] in ("version", "help") or "--help" in argv or "-h" in argv
    creds = {} if offline else credentials()
    path = binary() if os.environ.get("ASC_BIN") else install()
    if not offline and _is_builds_upload(argv):
        return run_upload_with_retry(path, argv, child_env(creds, default_timeout=DEFAULT_UPLOAD_TIMEOUT))
    os.execve(path, [path, *argv], child_env(creds))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
