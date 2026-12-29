"""Tests for POSIX termination race handling in scripts/ci/run.py."""
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import run


class PosixTerminateRaceTests(unittest.TestCase):
    def test_terminate_reaps_child_when_sigterm_killpg_races_with_exit_or_eperm(self):
        for error in (ProcessLookupError("already exited"), PermissionError("zombie group")):
            with self.subTest(error=type(error).__name__):
                process = mock.Mock(pid=4321)
                process.terminate.side_effect = error
                process.wait.return_value = 0
                with mock.patch.object(run, "WINDOWS", False), \
                        mock.patch.object(run.os, "killpg", create=True, side_effect=error) as killpg:
                    run.terminate(process)
                killpg.assert_called_once_with(4321, signal.SIGTERM)
                process.terminate.assert_called_once_with()
                process.wait.assert_called_once_with(timeout=5)

    def test_terminate_reaps_child_when_sigkill_killpg_races_with_exit_or_eperm(self):
        for error in (ProcessLookupError("already exited"), PermissionError("zombie group")):
            with self.subTest(error=type(error).__name__):
                process = mock.Mock(pid=4321)
                process.wait.side_effect = [subprocess.TimeoutExpired("fixture", 5), 0]
                process.kill.side_effect = error
                with mock.patch.object(run, "WINDOWS", False), \
                        mock.patch.object(run.os, "killpg", create=True, side_effect=[None, error]) as killpg:
                    run.terminate(process)
                self.assertEqual(killpg.call_args_list, [
                    mock.call(4321, signal.SIGTERM),
                    mock.call(4321, signal.SIGKILL),
                ])
                process.kill.assert_called_once_with()
                self.assertEqual(process.wait.call_args_list, [mock.call(timeout=5), mock.call(timeout=5)])

    def test_run_timeout_still_closes_group_and_writes_summary_when_killpg_fails(self):
        process = mock.Mock(pid=4321)
        process.wait.side_effect = [subprocess.TimeoutExpired("fixture", 0.1), 0]
        process.terminate.side_effect = ProcessLookupError("already exited")
        with tempfile.TemporaryDirectory() as directory:
            summary = Path(directory) / "summary.md"
            with mock.patch.object(run, "WINDOWS", False), \
                    mock.patch.object(run.subprocess, "Popen", return_value=process), \
                    mock.patch.object(run.os, "killpg", create=True, side_effect=ProcessLookupError("already exited")), \
                    mock.patch.object(run.signal, "signal"), \
                    mock.patch.dict(run.os.environ, {"GITHUB_STEP_SUMMARY": str(summary)}), \
                    mock.patch("builtins.print") as output:
                code = run.run("fixture", 0.1, ["fixture"])
            self.assertEqual(code, 124)
            self.assertIn("::endgroup::\nTIMEOUT fixture", output.call_args_list[-1].args[0])
            self.assertIn("- **TIMEOUT** fixture:", summary.read_text())

    def test_terminate_does_not_hang_if_sigkill_wait_times_out(self):
        process = mock.Mock(pid=4321)
        process.wait.side_effect = [
            subprocess.TimeoutExpired("fixture", 5),
            subprocess.TimeoutExpired("fixture", 5),
        ]
        with mock.patch.object(run, "WINDOWS", False), \
                mock.patch.object(run.os, "killpg", create=True) as killpg:
            run.terminate(process)
        self.assertEqual(killpg.call_args_list, [
            mock.call(4321, signal.SIGTERM),
            mock.call(4321, signal.SIGKILL),
        ])
        self.assertEqual(process.wait.call_args_list, [mock.call(timeout=5), mock.call(timeout=5)])

    @unittest.skipIf(run.WINDOWS, "POSIX process-group test")
    def test_terminate_reaps_already_exited_real_posix_child(self):
        process = subprocess.Popen(
            [sys.executable, "-c", "pass"],
            start_new_session=True,
            stdout=subprocess.PIPE,
        )
        try:
            process.stdout.read()
        finally:
            process.stdout.close()
        run.terminate(process)
        self.assertIsNotNone(process.poll())


if __name__ == "__main__":
    unittest.main()
