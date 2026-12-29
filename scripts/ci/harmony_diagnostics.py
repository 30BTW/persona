"""Stream Hvigor output and reject invalid ArkUI monitor or duplicate ID diagnostics on a successful build."""

import re
import signal
import subprocess
import sys


INVALID_MONITOR = b"The '@Monitor' decorator needs to monitor the state variables that exist."
DUPLICATE_ID = re.compile(rb'The current component id "[^"\r\n]*" is duplicate with ')
COLOR = re.compile(rb"\x1b\[[0-?]*[ -/]*[@-~]")


def forward_diagnostics(stream):
    pending = b""
    invalid = 0
    duplicate_ids = 0
    while chunk := stream.read1(65536):
        sys.stdout.buffer.write(chunk)
        sys.stdout.buffer.flush()
        # Only the diagnostic copy waits for a line boundary. Keep progress output and colors intact.
        lines, _, pending = (pending + chunk.replace(b"\r", b"\n")).rpartition(b"\n")
        clean = COLOR.sub(b"", lines)
        invalid += clean.count(INVALID_MONITOR)
        duplicate_ids += len(DUPLICATE_ID.findall(clean))
    clean_tail = COLOR.sub(b"", pending)
    invalid += clean_tail.count(INVALID_MONITOR)
    duplicate_ids += len(DUPLICATE_ID.findall(clean_tail))
    return invalid, duplicate_ids


def forward(stream):
    return forward_diagnostics(stream)[0]


def main():
    # scripts/ci/run.py cancels the process group via killpg, so build receives SIGTERM directly.
    # Catch (never SIG_IGN, which execve would inherit) so this wrapper stays alive to drain and reap build.
    cancelled = False
    build = None

    def _on_term(_signum, _frame):
        nonlocal cancelled
        if build is None:
            cancelled = True

    previous_term = signal.signal(signal.SIGTERM, _on_term)
    try:
        if cancelled:
            return 128 + int(signal.SIGTERM)
        try:
            build = subprocess.Popen(["hvigorw", *sys.argv[1:]], stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        except OSError as error:
            print(f"harmony-native: FAIL could not start hvigorw: {error}", file=sys.stderr)
            return 127
        with build:
            invalid, duplicate_ids = forward_diagnostics(build.stdout)
    finally:
        signal.signal(signal.SIGTERM, previous_term)
    if build.returncode:
        return build.returncode if build.returncode > 0 else 128 - build.returncode
    if invalid:
        print(f"harmony-native: FAIL {invalid} invalid @Monitor diagnostics", file=sys.stderr)
    if duplicate_ids:
        print(f"harmony-native: FAIL {duplicate_ids} duplicate ArkUI ID diagnostics", file=sys.stderr)
    if invalid or duplicate_ids:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
