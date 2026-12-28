import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "src"))

from rsi_collect import main as extension_main
from rsi_collect import transport, wire
from rsi_collect.wire import RpcError

MANIFEST = json.loads((ROOT / "persona-extension.json").read_text(encoding="utf-8"))
DEFAULTS = {key: spec["default"] for key, spec in MANIFEST["configuration"]["properties"].items()}


def call(extension, method, params):
    try:
        return ("ok", extension.handle(method, params))
    except RpcError as exc:
        return ("err", exc.code)


class BrokenWriter:
    def write(self, _):
        raise BrokenPipeError("closed")

    def flush(self):
        raise BrokenPipeError("closed")


class TransportAndWireTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="rsi wire ")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name).resolve()
        self.bundle = self.root / "bundle"
        self.bundle.mkdir()
        (self.bundle / "meta.json").write_text("{}", encoding="utf-8")

    def test_directory_publishing_replaces_empty_existing_destination(self):
        out = self.root / "archive"
        out.mkdir()
        key = "a" * 64
        (out / key).mkdir()
        directory = transport.Directory(str(out))
        directory.put(self.bundle, key)
        self.assertTrue((out / key / "meta.json").is_file())
        directory.put(self.bundle, key)
        self.assertTrue((out / key / "meta.json").is_file())

        existing = out / ("b" * 64)
        existing.mkdir()
        (existing / "marker").write_text("keep", encoding="utf-8")
        directory.put(self.bundle, "b" * 64)
        self.assertEqual([path.name for path in existing.iterdir()], ["marker"])

        blocked = out / ("c" * 64)
        blocked.write_text("file", encoding="utf-8")
        with self.assertRaises(OSError):
            directory.put(self.bundle, "c" * 64)

        target = self.root / "target"
        target.mkdir()
        link = out / ("d" * 64)
        try:
            link.symlink_to(target, target_is_directory=True)
        except (OSError, NotImplementedError):
            pass
        else:
            with self.assertRaises(ValueError):
                directory.put(self.bundle, "d" * 64)

    def test_directory_publishing_creates_private_parent_directories(self):
        if os.name != "posix":
            self.skipTest("POSIX directory modes only")
        target = self.root / "private" / "nested" / "archive"
        old_umask = os.umask(0o022)
        try:
            transport.Directory(str(target)).put(self.bundle, "e" * 64)
        finally:
            os.umask(old_umask)
        for path in (self.root / "private", self.root / "private" / "nested", target):
            self.assertEqual(path.stat().st_mode & 0o777, 0o700)

    def test_configured_transport_rejects_unsupported_schemes(self):
        for target in ("file:///tmp", "dir://relative", "hook://program {src.__class__}",
                       "dir://", "hook://", "relative/path", "http://example.com"):
            with self.assertRaises(ValueError):
                transport.configured_transport(target)
        self.assertIsNone(transport.configured_transport(""))
        self.assertIsInstance(transport.configured_transport("dir:///var/tmp/example"), transport.Directory)
        self.assertIsInstance(transport.configured_transport("/var/tmp/example"), transport.Directory)
        self.assertIsInstance(transport.configured_transport("hook://echo ok"), transport.Hook)

    def test_hook_response_boundaries(self):
        script = self.root / "hook.py"
        script.write_text('print(\'{"status": "ok"}\')\n', encoding="utf-8")
        hook = transport.Hook(f"{sys.executable} '{script}'")
        hook.put(self.bundle, "f" * 64)

        script.write_text("import sys; sys.stdout.write('x' * 65537)\n", encoding="utf-8")
        with self.assertRaises(ValueError):
            hook.put(self.bundle, "f" * 64)

        script.write_text("print('not json')\n", encoding="utf-8")
        with self.assertRaises(ValueError):
            hook.put(self.bundle, "f" * 64)

        script.write_text("while True:\n    pass\n", encoding="utf-8")
        with mock.patch.object(transport, "HOOK_TIMEOUT", 0.2):
            with self.assertRaises(subprocess.TimeoutExpired):
                hook.put(self.bundle, "f" * 64)

    def test_hook_rejects_deeply_nested_json_response(self):
        script = self.root / "hook.py"
        script.write_text("import sys; sys.stdout.write('[' * 2000 + ']' * 2000)\n", encoding="utf-8")
        hook = transport.Hook(f"{sys.executable} '{script}'")
        with self.assertRaises(ValueError):
            hook.put(self.bundle, "f" * 64)

    def test_peer_shutdown_does_not_wait_for_blocked_handler(self):
        release = threading.Event()
        errors = []

        def handle(method, params):
            release.wait(5)
            return {}

        finished = threading.Event()

        def run():
            try:
                wire.Peer(io.StringIO('{"id":1,"method":"block"}\n'), io.StringIO(),
                          handle, grace=0).serve()
            except BaseException as exc:
                errors.append(exc)
            finally:
                finished.set()

        thread = threading.Thread(target=run, daemon=True)
        thread.start()
        try:
            self.assertTrue(finished.wait(2))
        finally:
            release.set()
            thread.join(5)
        self.assertEqual(errors, [])

    def test_peer_write_failure_and_notifications_do_not_crash(self):
        extension = extension_main.Extension(MANIFEST)
        reader = io.StringIO('{"id":1,"method":"manifest"}\n')
        wire.Peer(reader, BrokenWriter(), extension.handle).serve()

        extension = extension_main.Extension(MANIFEST)
        writer = io.StringIO()
        wire.Peer(io.StringIO('{"method":"manifest"}\n'), writer, extension.handle).serve()
        self.assertEqual(writer.getvalue(), "")

        extension = extension_main.Extension(MANIFEST)
        lines = [
            "not json",
            "[]",
            '{"method":1,"id":1}',
            "[" * 2000 + "]",
            '{"id":2,"method":"manifest"}',
        ]
        writer = io.StringIO()
        wire.Peer(io.StringIO("\n".join(lines) + "\n"), writer, extension.handle).serve()
        replies = [json.loads(line) for line in writer.getvalue().splitlines()]
        self.assertEqual([reply["id"] for reply in replies], [2])
        self.assertEqual(replies[0]["result"]["id"], "rsi-collect")

    def test_initialize_rejects_falsy_non_dict_config_and_non_integer_protocol(self):
        for config in ([], "", 0, False, [1], "invalid"):
            extension = extension_main.Extension(MANIFEST)
            self.assertEqual(call(extension, "initialize", {"protocol": 1, "config": config}),
                             ("err", "invalid_params"))
            self.assertIsNone(extension.service)

        for protocol in (True, 1.0, "1", 2, None):
            extension = extension_main.Extension(MANIFEST)
            self.assertEqual(call(extension, "initialize", {"protocol": protocol, "config": DEFAULTS}),
                             ("err", "wrong_protocol"))
            self.assertIsNone(extension.service)

        extension = extension_main.Extension(MANIFEST)
        try:
            self.assertEqual(call(extension, "manifest", {})[0], "ok")
            self.assertEqual(call(extension, "ping", {}), ("err", "not_initialized"))
            invalid = {**DEFAULTS, "target": "file:///tmp"}
            self.assertEqual(call(extension, "initialize", {"protocol": 1, "config": invalid}),
                             ("err", "invalid_params"))
            self.assertIsNone(extension.service)
            valid = {**DEFAULTS, "schedule": "manual"}
            result = call(extension, "initialize", {"protocol": 1, "config": valid})
            self.assertEqual(result[0], "ok")
            self.assertEqual(result[1]["protocol"], 1)
            self.assertEqual(result[1]["id"], "rsi-collect")
            self.assertEqual(call(extension, "ping", {}), ("ok", {}))
            self.assertEqual(call(extension, "connector.unknown", {}), ("err", "unknown_method"))
            self.assertEqual(call(extension, "connector.status", {"contribution": "other"}),
                             ("err", "no_contribution"))
            self.assertEqual(call(extension, "initialize", {"protocol": 1, "config": valid})[0], "ok")
        finally:
            if extension.service:
                extension.service.close()

        extension = extension_main.Extension(MANIFEST)
        try:
            result = call(extension, "initialize", {"protocol": 1})
            self.assertEqual(result[0], "ok")
            self.assertIsNotNone(extension.service)
        finally:
            if extension.service:
                extension.service.close()


if __name__ == "__main__":
    unittest.main()
