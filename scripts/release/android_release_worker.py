#!/usr/bin/env python3
"""Run the Android release pipeline for new commits on the configured main branch."""
import argparse
import fcntl
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time

STATUS_CONTEXT = "release/android"
VERSION_BASE = 100000
# Low-order stride reserved for the channel rank inside a version code. First
# parent count stays the high-order monotonic component, so every newer commit
# advances the code by STRIDE while the same source can still order its channels:
# beta rank 0 < stable rank 1. This fixes same-source beta and stable sharing
# one versionCode, which made a beta install unable to see the stable build.
VERSION_CHANNEL_STRIDE = 10
VERSION_CODE_LIMIT = 2100000000
CHANNEL_BETA = "beta"
CHANNEL_STABLE = "stable"
CHANNEL_RANK = {CHANNEL_BETA: 0, CHANNEL_STABLE: 1}
BETA_VERSION_RE = re.compile(r"^\d+\.\d+\.\d+-beta\.\d+(?:[.-][0-9A-Za-z]+)*$")

GRADLE_MAX_ATTEMPTS = 3
GRADLE_RETRY_BACKOFF_SECONDS = (5, 15)
# Extend per-request HTTP timeouts and repository retries inside Gradle without
# forcing --refresh-dependencies, tolerating brief mirror hiccups (#33471).
GRADLE_NETWORK_ARGS = (
    "-Dorg.gradle.internal.http.connectionTimeout=60000",
    "-Dorg.gradle.internal.http.socketTimeout=60000",
    "-Dorg.gradle.internal.repository.max.retries=5",
    "-Dorg.gradle.internal.repository.initial.backoff=1000",
)

# Genuine build, compile, R8, signing, test, OOM, or local plugin/script errors
# must fail immediately and never be masked by resolution retries.
_GRADLE_NON_RETRYABLE_PATTERNS = (
    re.compile(r"(?m)^e:\s+(?:file://|\S+\.(?:kt|kts|java):)"),
    re.compile(r"\b(?:Script\s+)?Compilation error\b", re.IGNORECASE),
    re.compile(r"\bUnresolved reference(?::|\s+')", re.IGNORECASE),
    re.compile(r"\bCould not compile (?:build|settings|initialization) (?:file|script)\b", re.IGNORECASE),
    re.compile(r"\berror: (?:cannot find symbol|incompatible types)\b"),
    re.compile(r"\bMissing classes detected while running R8\b", re.IGNORECASE),
    re.compile(r"\bcom\.android\.tools\.r8\.(?:CompilationFailedException|AbortException|internal\.\w*Exception)\b"),
    re.compile(r"(?m)^ERROR:\s*R8\b"),
    re.compile(r"\bR8\s+(?:compilation|shrinking|minification)\s+failed\b", re.IGNORECASE),
    re.compile(r"\bAndroid resource linking failed\b", re.IGNORECASE),
    re.compile(r"\bProGuard\b.*\b(?:error|failed)\b", re.IGNORECASE),
    re.compile(r"\b(?:Keystore|keystore)\b.*\b(?:not found|incorrect|tampered|corrupt|invalid|failed)\b"),
    re.compile(r"\bFailed to read key\b", re.IGNORECASE),
    re.compile(r"\b(?:apksigner|zipalign)\b.*\b(?:failed|error)\b", re.IGNORECASE),
    re.compile(r"\bSigningConfig\b"),
    re.compile(r"\bThere were failing tests\b", re.IGNORECASE),
    re.compile(r"\bLint found errors in the project\b", re.IGNORECASE),
    re.compile(r"\berror\[E\d{4}\]:"),
    re.compile(
        r"Execution failed for task '[^']*:(?:minify\w*WithR8|validateSigning\w*|package\w*|sign\w*)'\.\s*\n>\s*(?!Could not resolve)",
        re.IGNORECASE,
    ),
    re.compile(r"\bOutOfMemoryError\b"),
    re.compile(r"\bGC overhead limit exceeded\b", re.IGNORECASE),
    re.compile(r"\bJVM heap space is exhausted\b", re.IGNORECASE),
    re.compile(r"\bNo space left on device\b", re.IGNORECASE),
    re.compile(r"\bPKIX path building failed\b", re.IGNORECASE),
    re.compile(r"\bunable to find valid certification path\b", re.IGNORECASE),
    re.compile(r"\bplugin dependency must include a version number\b", re.IGNORECASE),
    re.compile(r"\bInvalid plugin request\b", re.IGNORECASE),
    re.compile(r"\bPlugin with id '[^']+' not found\b", re.IGNORECASE),
)

_GRADLE_RESOLUTION_CONTEXT_PATTERNS = (
    re.compile(r"\bcould not resolve plugin artifact\b", re.IGNORECASE),
    re.compile(r"\bwas not found in any of the following sources\b", re.IGNORECASE),
    re.compile(r"\bCould not resolve all (?:files|artifacts|dependencies) for configuration\b", re.IGNORECASE),
    re.compile(r"\bCould not resolve\s+\S+:\S+", re.IGNORECASE),
    re.compile(r"\bCould not (?:GET|HEAD)\s+['\"]?https?://", re.IGNORECASE),
    re.compile(r"\bCould not get resource\s+['\"]?https?://", re.IGNORECASE),
    re.compile(r"\b(?:Could not|Failed to) download\b", re.IGNORECASE),
    re.compile(r"\bDownloading https://services\.gradle\.org/distributions/", re.IGNORECASE),
)

_GRADLE_TRANSIENT_NETWORK_PATTERNS = (
    re.compile(r"\bReceived status code (?:408|429|5\d\d)\b", re.IGNORECASE),
    re.compile(r"\bServer returned HTTP response code:\s*(?:408|429|5\d\d)\b", re.IGNORECASE),
    re.compile(r"\bHTTP(?:/\d(?:\.\d)?)?\s+(?:408|429|5\d\d)\b"),
    re.compile(r"\bRead timed out\b", re.IGNORECASE),
    re.compile(r"\bConnect(?:ion)? timed out\b", re.IGNORECASE),
    re.compile(r"\bSocketTimeoutException\b"),
    re.compile(r"\bConnection reset\b", re.IGNORECASE),
    re.compile(r"\bConnection refused\b", re.IGNORECASE),
    re.compile(r"\bRemote host (?:closed connection|terminated the handshake)\b", re.IGNORECASE),
    re.compile(r"\bNoHttpResponseException\b"),
    re.compile(r"\bPremature end of Content-Length\b", re.IGNORECASE),
    re.compile(r"\bTruncatedChunkException\b"),
    re.compile(r"\bUnexpected end of file from server\b", re.IGNORECASE),
    re.compile(r"\bUnknownHostException\b"),
    re.compile(r"\bTemporary failure in name resolution\b", re.IGNORECASE),
    re.compile(r"\bSSL(?:Handshake)?Exception\b"),
)

_GRADLE_PLUGIN_NOT_FOUND_PATTERN = re.compile(
    r"\bwas not found in any of the following sources\b", re.IGNORECASE
)
_GRADLE_PLUGIN_ARTIFACT_PATTERN = re.compile(
    r"\bcould not resolve plugin artifact\b", re.IGNORECASE
)
_GRADLE_PERMANENT_RESOLUTION_PATTERNS = (
    re.compile(r"\bReceived status code (?!408\b|429\b)4\d\d\b", re.IGNORECASE),
    re.compile(r"\bServer returned HTTP response code:\s*(?!408\b|429\b)4\d\d\b", re.IGNORECASE),
    re.compile(r"\bHTTP(?:/\d(?:\.\d)?)?\s+(?!408\b|429\b)4\d\d\b"),
    re.compile(r"\bModuleVersionNotFoundException\b"),
    re.compile(r"\bCould not find\s+[^\s]+:[^\s]+:[^\s]+", re.IGNORECASE),
)


def run_tee(args, cwd=None, env=None):
    """Run args, streaming combined stdout/stderr live while capturing it for inspection."""
    chunks = []
    proc = subprocess.Popen(
        args,
        cwd=cwd,
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        bufsize=1,
        errors="replace",
    )
    try:
        assert proc.stdout is not None
        for line in proc.stdout:
            sys.stdout.write(line)
            sys.stdout.flush()
            chunks.append(line)
    except BaseException:
        proc.kill()
        proc.wait()
        raise
    finally:
        if proc.stdout is not None:
            proc.stdout.close()
    returncode = proc.wait()
    output = "".join(chunks)
    if returncode != 0:
        raise subprocess.CalledProcessError(returncode, args, output=output)
    return output


def run(args, cwd=None, capture=False, env=None):
    """Run args; capture=True returns stdout, capture='tee' streams and captures combined output."""
    if capture == "tee":
        return run_tee(args, cwd=cwd, env=env)
    return subprocess.run(args, cwd=cwd, env=env, check=True, text=True,
                          stdout=subprocess.PIPE if capture else None).stdout


def _error_output(error):
    parts = []
    for value in (error.output, error.stderr):
        if isinstance(value, bytes):
            parts.append(value.decode("utf-8", errors="replace"))
        elif isinstance(value, str):
            parts.append(value)
    return "\n".join(part for part in parts if part)


def is_transient_gradle_resolution_failure(output):
    """Return True only when Gradle failed on a transient plugin/dependency repository error."""
    if not output or not output.strip():
        return False
    if any(pattern.search(output) for pattern in _GRADLE_NON_RETRYABLE_PATTERNS):
        return False
    has_context = any(pattern.search(output) for pattern in _GRADLE_RESOLUTION_CONTEXT_PATTERNS)
    if has_context and any(pattern.search(output) for pattern in _GRADLE_TRANSIENT_NETWORK_PATTERNS):
        return True
    # Gradle's default plugin-repository summary omits underlying HTTP details; retry a
    # plugin-marker artifact failure only when no permanent 4xx/NotFound cause is present.
    if (_GRADLE_PLUGIN_NOT_FOUND_PATTERN.search(output)
            and _GRADLE_PLUGIN_ARTIFACT_PATTERN.search(output)
            and not any(pattern.search(output) for pattern in _GRADLE_PERMANENT_RESOLUTION_PATTERNS)):
        return True
    return False


def run_gradle(args, cwd=None, env=None, max_attempts=GRADLE_MAX_ATTEMPTS,
               backoff_seconds=GRADLE_RETRY_BACKOFF_SECONDS, runner=None, sleep=None):
    """Run Gradle with bounded retries for transient plugin/dependency resolution failures."""
    if max_attempts < 1:
        raise ValueError("max_attempts must be at least 1")
    execute = run if runner is None else runner
    pause = time.sleep if sleep is None else sleep
    for attempt in range(1, max_attempts + 1):
        try:
            return execute(args, cwd, capture="tee", env=env)
        except subprocess.CalledProcessError as error:
            output = _error_output(error)
            if attempt >= max_attempts or not is_transient_gradle_resolution_failure(output):
                raise
            delay = backoff_seconds[min(attempt - 1, len(backoff_seconds) - 1)] if backoff_seconds else 0
            print(
                f"Transient Gradle plugin/dependency resolution failure "
                f"(attempt {attempt}/{max_attempts}); retrying in {delay}s",
                file=sys.stderr,
                flush=True,
            )
            if delay > 0:
                pause(delay)


def atomic_json(path, value):
    temporary = path.with_suffix(".tmp")
    with temporary.open("w") as stream:
        json.dump(value, stream, indent=2)
        stream.write("\n")
        stream.flush()
        os.fsync(stream.fileno())
    temporary.replace(path)


def digest(path):
    hasher = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(64 * 1024), b""):
            hasher.update(chunk)
    return hasher.hexdigest()


def gzip_file(source, destination):
    """Write source gzipped to destination, flushed before it takes the name."""
    temporary = destination.with_name(destination.name + ".tmp")
    with source.open("rb") as plain, temporary.open("wb") as raw:
        with gzip.GzipFile(filename="", mode="wb", compresslevel=6, fileobj=raw, mtime=0) as packed:
            shutil.copyfileobj(plain, packed, 1024 * 1024)
        raw.flush()
        os.fsync(raw.fileno())
    temporary.replace(destination)


def channel_rank(channel):
    """Canonicalize a release channel to its monotonic rank within one source."""
    channel = (channel or CHANNEL_STABLE).strip().lower()
    if channel in ("dev", "canary"):
        channel = CHANNEL_BETA
    if channel not in CHANNEL_RANK:
        raise ValueError("unknown android release channel: " + channel)
    return CHANNEL_RANK[channel]


def channel_for_version(version):
    """A version tag's name selects beta versus stable, matching tag_release."""
    if version and BETA_VERSION_RE.match(version.strip()):
        return CHANNEL_BETA
    return CHANNEL_STABLE


def encode_version_code(count, channel=CHANNEL_STABLE, base=VERSION_BASE):
    """Encode first-parent history count plus channel rank into one int.

    The count is the monotonic high-order component and the channel rank the
    low-order one. For one source the stable code is exactly one above beta;
    the next commit's beta stays above the previous stable because the stride
    is larger than the rank range.
    """
    if type(base) is not int or base < 0:
        raise ValueError("version_base must be a nonnegative integer")
    if type(count) is not int or count < 0:
        raise ValueError("history count must be a nonnegative integer")
    code = base + count * VERSION_CHANNEL_STRIDE + channel_rank(channel)
    if not base < code <= VERSION_CODE_LIMIT:
        raise ValueError("Android version range exhausted")
    return code


def version_code(checkout, sha, base=VERSION_BASE, channel=CHANNEL_STABLE):
    # First-parent history orders master merges independently of wall clocks,
    # queue timing and retries. A rewritten history is rejected before building.
    count = int(run(["git", "rev-list", "--first-parent", "--count", sha], checkout, True))
    return encode_version_code(count, channel, base)


def status(config, sha, state, description):
    if config.get("report_commit_status") is not True:
        print(f"GitHub commit status disabled: {STATUS_CONTEXT} {state}", flush=True)
        return
    gh = config.get("gh", "gh")
    run([gh, "api", f"repos/{config['repository']}/statuses/{sha}",
         "-f", "state=" + state, "-f", "context=" + STATUS_CONTEXT,
         "-f", "description=" + description[:140]])


def prepare(config):
    checkout = Path(config["checkout"]).expanduser().resolve()
    if not checkout.exists():
        checkout.parent.mkdir(parents=True, exist_ok=True)
        run(["git", "clone", "--no-checkout", config["git_url"], str(checkout)])
    if not (checkout / ".git").exists():
        raise ValueError("pipeline checkout is not a Git repository")
    actual = run(["git", "remote", "get-url", "origin"], checkout, True).strip()
    if actual != config["git_url"]:
        raise ValueError("pipeline origin differs from configured repository")
    branch = config.get("branch", "master")
    run(["git", "check-ref-format", "refs/heads/" + branch], checkout)
    run(["git", "fetch", "origin", f"+refs/heads/{branch}:refs/remotes/origin/{branch}"], checkout)
    sha = run(["git", "rev-parse", f"refs/remotes/origin/{branch}"], checkout, True).strip()
    return checkout, sha


def check_history(checkout, previous, sha):
    if previous:
        run(["git", "merge-base", "--is-ancestor", previous, sha], checkout)


def build(config, checkout, sha, directory, name=None, release_only=False, channel=None):
    """Build the unsigned release APK of sha. name is its version name: a version tag's release version
    (android_tag_release.py), else the main branch's 0.1.<code>-<commit>. release_only is valid only after
    the standard sharded CI has already passed every required test on this same source commit."""
    run(["git", "checkout", "--detach", "--force", sha], checkout)
    # The dedicated clone never contains user work. Do not remove its build caches.
    env = dict(os.environ, **config.get("build_environment", {}))
    if channel is None:
        # The untagged main-branch build is the beta feed; a tag name classifies itself.
        channel = channel_for_version(name) if name else CHANNEL_BETA
    code = version_code(checkout, sha, config.get("version_base", VERSION_BASE), channel)
    name = name or f"0.1.{code}-{sha[:12]}"
    unsigned = directory / "unsigned.apk"
    receipt = directory / "build.json"
    if receipt.exists() and unsigned.exists():
        built = json.loads(receipt.read_text())
        if (built.get("repository") == config["repository"] and built.get("source_sha") == sha
                and built.get("version_code") == code and built.get("version_name") == name
                and built.get("package") == config["application_id"]
                # A receipt from before the build commit was injected has no such field: its APK shows Unknown in About.
                and built.get("build_commit") == sha
                and built.get("unsigned_sha256") == digest(unsigned)):
            return built
    if not release_only:
        tests = ["python3", "-m", "unittest", "discover", "-s", "scripts/release", "-p", "test_*android*.py"]
        run(tests, checkout, env=env)
        run(["python3", "-m", "unittest", "discover", "-s", "scripts/test",
             "-p", "test_persona_script_identity.py"], checkout, env=env)
        run(["python3", "scripts/privacy_check.py"], checkout, env=env)
    outputs = checkout / "android/app/build/outputs"
    # The checks and the copy below read these: an APK or R8 output an earlier build left must never pass for this one.
    for stale in (outputs / "apk/release", outputs / "mapping/release"):
        if stale.exists():
            shutil.rmtree(stale)
    gradle_tasks = ([":app:assembleRelease"] if release_only else
                    [":core:hub:test", ":feature:settings:testDebugUnitTest",
                     ":feature:agents:testDebugUnitTest", ":platform:notify:testDebugUnitTest",
                     ":app:assembleRelease"])
    run_gradle(["./gradlew", "--no-daemon", "--console=plain",
                *GRADLE_NETWORK_ARGS,
                "-PpersonaApplicationId=" + config["application_id"],
                f"-PpersonaVersionCode={code}", "-PpersonaVersionName=" + name,
                # The About page shows the commit this APK is built from: the checkout's full sha, passed explicitly.
                "-PpersonaBuildCommit=" + sha,
                *gradle_tasks], checkout / "android", env=env)
    apk = outputs / "apk/release/app-release-unsigned.apk"
    # R8 keeps only what code references; stop before signing when it dropped something reached by name.
    run(["python3", "scripts/release/check_android_shrink.py", str(apk), str(outputs / "mapping/release")],
        checkout, env=env)
    # About's commit comes from the APK's own resources: missing, wrong or left over from an earlier build stops here.
    run(["python3", "scripts/release/check_android_build_commit.py", str(apk), sha], checkout, env=env)
    shutil.copyfile(apk, unsigned)
    unsigned_sha256 = digest(unsigned)
    # Frames of optimized code need R8's mapping to read (docs/android/android.md "Release shrinking"); it is about
    # 200 MB, gzip makes it about 12 MB. Named by the APK it belongs to, and kept beside it.
    mapping = outputs / "mapping/release/mapping.txt"
    if mapping.exists():
        gzip_file(mapping, directory / f"mapping-{unsigned_sha256}.txt.gz")
    result = dict(repository=config["repository"], source_sha=sha, unsigned_sha256=unsigned_sha256,
                  package=config["application_id"], version_code=code, version_name=name,
                  build_commit=sha)
    atomic_json(receipt, result)
    return result


def signing(config, request, directory):
    queue = Path(config["signing_queue"]).expanduser().resolve()
    queue.mkdir(parents=True, exist_ok=True, mode=0o700)
    signed = queue / "signed.apk"
    receipt = queue / "receipt.json"
    request_file = queue / "request.json"
    queued_unsigned = queue / "unsigned.apk"
    # Publish the request last so the remote signer never sees a partial input.
    existing = None
    if request_file.exists():
        try:
            existing = json.loads(request_file.read_text())
        except json.JSONDecodeError:
            existing = None
    restage = existing != request
    if not restage and not (receipt.exists() and signed.exists()) and (directory / "unsigned.apk").exists():
        restage = not queued_unsigned.exists() or digest(queued_unsigned) != request["unsigned_sha256"]
    if restage:
        request_file.unlink(missing_ok=True)
        receipt.unlink(missing_ok=True)
        signed.unlink(missing_ok=True)
        unsigned_tmp = queue / "unsigned.tmp"
        try:
            shutil.copyfile(directory / "unsigned.apk", unsigned_tmp)
            unsigned_tmp.replace(queued_unsigned)
        finally:
            unsigned_tmp.unlink(missing_ok=True)
        atomic_json(request_file, request)
    deadline = time.monotonic() + config.get("signing_timeout_seconds", 1200)
    print("Waiting for the configured signing host", flush=True)
    while time.monotonic() < deadline:
        if receipt.exists() and signed.exists():
            result = json.loads(receipt.read_text())
            if isinstance(result, dict) and result.get("source_sha") == request["source_sha"]:
                for key in ("unsigned_sha256", "package", "version_code"):
                    if result.get(key) != request[key]:
                        raise ValueError("signing receipt identity mismatch")
                if result.get("certificate_sha256") != config["certificate_sha256"]:
                    raise ValueError("signing receipt certificate mismatch")
                if result.get("signed_sha256") != digest(signed):
                    raise ValueError("signing receipt digest mismatch")
                target = directory / "signed.apk"
                if signed.resolve() != target.resolve():
                    signed_tmp = directory / "signed.tmp"
                    try:
                        shutil.copyfile(signed, signed_tmp)
                        signed_tmp.replace(target)
                    finally:
                        signed_tmp.unlink(missing_ok=True)
                atomic_json(directory / "signature.json", result)
                return
        time.sleep(5)
    raise TimeoutError("signing host did not return a verified APK before the deadline")


def publish(config, checkout, request, directory):
    env = dict(os.environ, **config.get("build_environment", {}))
    command = ["python3", "scripts/release/publish_android_apk.py", str(directory / "signed.apk"),
               "--source-sha", request["source_sha"], "--version-code", str(request["version_code"]),
               "--version-name", request["version_name"], "--expected-package", config["application_id"],
               "--expected-cert-sha256", config["certificate_sha256"],
               "--hub-ssh", config["hub_ssh"], "--remote-dir", config["remote_directory"]]
    if config.get("ssh_command"):
        command += ["--ssh-command", json.dumps(config["ssh_command"])]
    run(command, checkout, env=env)
    # This private adapter must GET latest and the complete APK over verified TLS,
    # check authentication rejection, then verify hash and certificate independently.
    run(config["verify_command"] + [str(directory / "signature.json")], checkout, env=env)


def finish_verified(config, directory, sha, code, complete):
    """Retry only the status/checkpoint after the full publication verifier succeeded."""
    verified = json.loads((directory / "verified.json").read_text())
    request = verified["request"]
    if request.get("repository") != config["repository"] or request.get("source_sha") != sha:
        raise ValueError("verified receipt belongs to a different repository or commit")
    if (request.get("package") != config["application_id"]
            or request.get("version_code") != code
            or verified.get("certificate_sha256") != config["certificate_sha256"]
            or verified.get("signed_sha256") != digest(directory / "signed.apk")):
        raise ValueError("verified artifact identity changed")
    status(config, sha, "success", "Tests, signed Release APK and authenticated TLS Hub download verified")
    atomic_json(complete, request)
    print("Published " + sha)


def recovery_request(config, checkout, sha, directory, code):
    """Validate the existing artifact before a verification-only retry."""
    if run(["git", "remote", "get-url", "origin"], checkout, True).strip() != config["git_url"]:
        raise ValueError("recovery repository mismatch")
    if run(["git", "rev-parse", "HEAD"], checkout, True).strip() != sha:
        raise ValueError("recovery checkout must retain the artifact source")
    request = json.loads((directory / "build.json").read_text())
    signature = json.loads((directory / "signature.json").read_text())
    expected = dict(repository=config["repository"], source_sha=sha,
                    package=config["application_id"], version_code=code)
    if any(request.get(k) != v or signature.get(k) != v for k, v in expected.items()):
        raise ValueError("recovery artifact identity mismatch")
    if (signature.get("certificate_sha256") != config["certificate_sha256"]
            or signature.get("signed_sha256") != digest(directory / "signed.apk")
            or signature.get("unsigned_sha256") != request.get("unsigned_sha256")):
        raise ValueError("recovery artifact digest or certificate mismatch")
    return request


def cycle(config, verify_source=None):
    state = Path(config["state_directory"]).expanduser().resolve()
    state.mkdir(parents=True, exist_ok=True, mode=0o700)
    with (state / "worker.lock").open("a") as lock:
        try:
            fcntl.flock(lock.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            print("Another Android release is already running")
            return
        if verify_source is None:
            checkout, sha = prepare(config)
        else:
            if not re.fullmatch(r"[0-9a-f]{40}", verify_source):
                raise ValueError("verification source must be a complete commit SHA")
            checkout, sha = Path(config["checkout"]).expanduser().resolve(), verify_source
        complete = state / "published.json"
        previous = json.loads(complete.read_text()) if complete.exists() else {}
        if previous and previous.get("repository") != config["repository"]:
            raise ValueError("checkpoint repository mismatch; migrate to a separate state directory")
        if previous.get("source_sha") == sha:
            print("Already published " + sha)
            return
        check_history(checkout, previous.get("source_sha"), sha)
        directory = state / "runs" / sha
        directory.mkdir(parents=True, exist_ok=True)
        # The untagged main-branch build is the beta feed, matching build(name=None).
        code = version_code(checkout, sha, config.get("version_base", VERSION_BASE), CHANNEL_BETA)
        if previous and code <= previous["version_code"]:
            raise ValueError("new source version must exceed the published version")
        if (directory / "verified.json").exists():
            finish_verified(config, directory, sha, code, complete)
            return
        if verify_source is None and (directory / "failure.json").exists():
            # A timer tick is not authorization to retry the same failed artifact.
            # Leave its failure status and receipts intact; new commits are independent.
            print("Previous release failed for " + sha + "; explicit recovery or a new source is required")
            return
        status(config, sha, "pending", "Android tests, release build, signing and Hub publication")
        try:
            with (directory / "release.log").open("a", buffering=1) as log:
                # Child commands and Python diagnostics share a durable per-source log.
                stdout, stderr = os.dup(1), os.dup(2)
                try:
                    sys.stdout.flush(); sys.stderr.flush()
                    os.dup2(log.fileno(), 1); os.dup2(log.fileno(), 2)
                    print("SOURCE_SHA=" + sha, flush=True)
                    if verify_source is None:
                        request = build(config, checkout, sha, directory)
                        signing(config, request, directory)
                        publish(config, checkout, request, directory)
                    else:
                        request = recovery_request(config, checkout, sha, directory, code)
                        # Preserve the failed attempt before the adapter replaces its reports.
                        attempt = directory / ("verification-retry-" + str(time.time_ns()))
                        attempt.mkdir()
                        for name in ("failure.json", "android-live-test-attempt.xml"):
                            if (directory / name).exists():
                                shutil.copyfile(directory / name, attempt / name)
                        env = dict(os.environ, **config.get("build_environment", {}))
                        env["PERSONA_ANDROID_VERIFY_ONLY"] = "1"
                        run(config["verify_command"] + [str(directory / "signature.json")], checkout, env=env)
                    signature = json.loads((directory / "signature.json").read_text())
                    atomic_json(directory / "verified.json", dict(
                        request=request, signed_sha256=signature["signed_sha256"],
                        certificate_sha256=signature["certificate_sha256"]))
                    print("ANDROID_RELEASE_SUCCESS " + sha, flush=True)
                finally:
                    sys.stdout.flush(); sys.stderr.flush()
                    os.dup2(stdout, 1); os.dup2(stderr, 2)
                    os.close(stdout); os.close(stderr)
            finish_verified(config, directory, sha, code, complete)
        except Exception as error:
            atomic_json(directory / "failure.json", {"source_sha": sha, "error": str(error)})
            if not (directory / "verified.json").exists():
                status(config, sha, "failure", "Android release failed; inspect worker log and Hub metadata")
            raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--config", type=Path, required=True)
    parser.add_argument("--verify-source", help="Retry only verification for an existing signed source; never fetch, build, sign or publish")
    args = parser.parse_args()
    os.umask(0o077)
    config = json.loads(args.config.read_text())
    if not re.fullmatch(r"[0-9a-f]{64}", config["certificate_sha256"]):
        parser.error("certificate_sha256 must be the existing signing certificate digest")
    cycle(config, args.verify_source)


if __name__ == "__main__":
    main()
