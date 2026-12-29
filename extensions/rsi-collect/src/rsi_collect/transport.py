"""Publish complete sanitized bundle directories."""

import json
from pathlib import Path
import os
import select
import shlex
import shutil
import string
import subprocess
import tempfile
import time

HOOK_TIMEOUT = 120
HOOK_OUTPUT_LIMIT = 65536


def _make_private_parents(path):
    missing = []
    current = path
    while not current.exists():
        missing.append(current)
        if current.parent == current:
            break
        current = current.parent
    for folder in reversed(missing):
        try:
            folder.mkdir(mode=0o700)
        except FileExistsError:
            pass


class Directory:
    def __init__(self, path):
        self.path = Path(path)
        if not self.path.is_absolute():
            raise ValueError("Choose an absolute archive directory")

    def put(self, bundle, key):
        _make_private_parents(self.path.parent)
        self.path.mkdir(mode=0o700, exist_ok=True)
        destination = self.path / key
        if destination.is_symlink():
            raise ValueError("Archive destination is a symlink")
        with tempfile.TemporaryDirectory(prefix=".rsi-", dir=self.path) as staging:
            staged = Path(staging) / "bundle"
            shutil.copytree(bundle, staged)
            try:
                staged.rename(destination)
            except OSError:
                if destination.is_symlink() or not destination.is_dir():
                    raise


class Hook:
    fields = frozenset(("src", "dst", "prefix", "op"))

    def __init__(self, command):
        self.argv = shlex.split(command)
        if not self.argv or "{" in self.argv[0] or "}" in self.argv[0]:
            raise ValueError("Specify a fixed hook executable")
        for arg in self.argv:
            for _, field, spec, conversion in string.Formatter().parse(arg):
                if field is not None and (field not in self.fields or spec or conversion):
                    raise ValueError("Use only supported hook placeholders")

    def put(self, bundle, key):
        values = dict(src=str(bundle), dst="hook://custom/" + key, prefix=key, op="put")
        argv = [arg.format_map(values) for arg in self.argv]
        env = {**os.environ, **{"RSI_" + k.upper(): v for k, v in values.items()}}
        deadline = time.monotonic() + HOOK_TIMEOUT
        process = subprocess.Popen(argv, shell=False, env=env, stdin=subprocess.DEVNULL,
                                   stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        try:
            raw = b""
            while True:
                remaining = deadline - time.monotonic()
                if remaining <= 0 or not select.select([process.stdout], [], [], remaining)[0]:
                    raise subprocess.TimeoutExpired(argv, HOOK_TIMEOUT)
                chunk = os.read(process.stdout.fileno(), HOOK_OUTPUT_LIMIT + 1 - len(raw))
                if not chunk:
                    break
                raw += chunk
                if len(raw) > HOOK_OUTPUT_LIMIT:
                    raise ValueError("Hook response exceeds the size limit")
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise subprocess.TimeoutExpired(argv, HOOK_TIMEOUT)
            returncode = process.wait(timeout=remaining)
        except BaseException:
            process.kill()
            raise
        finally:
            process.stdout.close()
            try:
                process.wait(timeout=1)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
        if raw.strip():
            try:
                answer = json.loads(raw)
            except (ValueError, RecursionError):
                raise ValueError("Hook rejected archive") from None
        else:
            answer = {}
        if (returncode or not isinstance(answer, dict)
                or answer.get("status", "success") not in ("ok", "success")
                or answer.get("error") or answer.get("ok") is False):
            raise ValueError("Hook rejected archive")
        data = answer.get("data", answer)
        if not isinstance(data, dict) or any(data.get(key) for key in ("failed", "failed_count", "skipped_count")):
            raise ValueError("Hook reported an incomplete archive")


def configured_transport(target):
    if not target:
        return None
    if target.startswith("hook://"):
        return Hook(target.removeprefix("hook://"))
    if target.startswith("dir://") or target.startswith("/"):
        return Directory(target.removeprefix("dir://"))
    raise ValueError("Use dir:// or hook:// for the archive destination")
