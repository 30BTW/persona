"""Tests for parallel Runtimes CI (scripts/ci/runtimes.sh) and Server module builds (scripts/ci/server-module-builds.py)."""
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "test"))  # scripts/test/, for fake_exe
import fake_exe  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]


def load_module_builds():
    spec = importlib.util.spec_from_file_location(
        "server_module_builds", ROOT / "scripts/ci/server-module-builds.py"
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


smb = load_module_builds()


class RuntimesParallelTests(unittest.TestCase):
    def make_fixture(self, tmp: Path, *, fail_pkgs=()):
        (tmp / "scripts/ci").mkdir(parents=True)
        (tmp / "sdk/ts").mkdir(parents=True)
        (tmp / "bin").mkdir()
        for name in ("runtimes.sh", "common.sh", "run.py"):
            shutil.copyfile(ROOT / "scripts/ci" / name, tmp / "scripts/ci" / name)
        (tmp / "scripts/ci/opencode-contract.mjs").write_text(
            'console.log("OPENCODE_CONTRACT_OK");\n', encoding="utf-8"
        )
        for pkg in ("antigravity", "alpha", "beta", "gamma"):
            d = tmp / "integrations" / pkg
            d.mkdir(parents=True)
            (d / "package.json").write_text(f'{{"name":"{pkg}"}}\n', encoding="utf-8")

        fail_list = " ".join(fail_pkgs)
        fake_exe.write(
            tmp / "bin/npm",
            f"""#!/usr/bin/env bash
pkg="$(basename "$PWD")"
printf '%s:%s\\n' "$pkg" "$*" >> "$MOCK_CALLS"
if [ "$1" = "test" ]; then
  for bad in {fail_list}; do
    if [ "$pkg" = "$bad" ]; then
      echo "FAILED_$pkg"
      exit 1
    fi
  done
  sleep 0.1
  echo "PASSED_$pkg"
fi
""",
        )
        fake_exe.write(
            tmp / "bin/bun",
            """#!/usr/bin/env bash
printf 'bun:%s\\n' "$*" >> "$MOCK_CALLS"
echo "BUN_OK"
""",
        )
        env = dict(
            os.environ,
            MOCK_CALLS=str(tmp / "calls.log"),
            PATH=str(tmp / "bin") + os.pathsep + os.environ.get("PATH", ""),
            CI_RUNTIMES_JOBS="4",
        )
        return env

    def test_runs_all_suites_in_parallel_and_replays_logs_deterministically(self):
        with tempfile.TemporaryDirectory(prefix="persona-runtimes-ok-") as tmp_str:
            tmp = Path(tmp_str)
            env = self.make_fixture(tmp)
            proc = subprocess.run(
                [host_bash.bash(), str(tmp / "scripts/ci/runtimes.sh")],
                cwd=tmp,
                env=env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
            calls = (tmp / "calls.log").read_text().splitlines()
            # Prerequisites completed before antigravity tests.
            self.assertIn("ts:ci --no-audit --no-fund", calls)
            self.assertIn("antigravity:run check:build", calls)
            agy_test_call = "antigravity:test -- --test-concurrency=3"
            self.assertIn(agy_test_call, calls)
            self.assertLess(calls.index("antigravity:run check:build"), calls.index(agy_test_call))
            for pkg in ("antigravity", "alpha", "beta", "gamma"):
                self.assertIn(f"{pkg}:test -- --test-concurrency=3", calls)
            self.assertIn("bun:test", calls)
            # Replay order is sdk/ts -> sorted integrations/* -> opencode-contract.
            out = proc.stdout
            positions = [
                out.index("::group::TypeScript SDK source authoring"),
                out.index("::group::integrations/alpha tests"),
                out.index("::group::integrations/antigravity tests"),
                out.index("::group::integrations/beta tests"),
                out.index("::group::integrations/gamma tests"),
                out.index("::group::Pinned OpenCode MCP isolation"),
            ]
            self.assertEqual(positions, sorted(positions), out)

    def test_aggregates_all_failures_without_hiding_other_packages(self):
        with tempfile.TemporaryDirectory(prefix="persona-runtimes-fail-") as tmp_str:
            tmp = Path(tmp_str)
            env = self.make_fixture(tmp, fail_pkgs=("alpha", "gamma"))
            proc = subprocess.run(
                [host_bash.bash(), str(tmp / "scripts/ci/runtimes.sh")],
                cwd=tmp,
                env=env,
                capture_output=True,
                text=True,
                timeout=30,
            )
            self.assertEqual(proc.returncode, 1, proc.stdout + proc.stderr)
            self.assertIn("FAILED_alpha", proc.stdout)
            self.assertIn("PASSED_beta", proc.stdout)
            self.assertIn("FAILED_gamma", proc.stdout)
            self.assertIn("OPENCODE_CONTRACT_OK", proc.stdout)
            self.assertIn("integrations/alpha", proc.stderr)
            self.assertIn("integrations/gamma", proc.stderr)
            self.assertIn("2 suite(s) failed", proc.stderr)

    def test_rejects_invalid_jobs_env(self):
        with tempfile.TemporaryDirectory(prefix="persona-runtimes-bad-") as tmp_str:
            tmp = Path(tmp_str)
            env = self.make_fixture(tmp)
            env["CI_RUNTIMES_JOBS"] = "0"
            proc = subprocess.run(
                [host_bash.bash(), str(tmp / "scripts/ci/runtimes.sh")],
                cwd=tmp,
                env=env,
                capture_output=True,
                text=True,
                timeout=15,
            )
            self.assertEqual(proc.returncode, 2)
            self.assertIn("CI_RUNTIMES_JOBS must be a positive integer", proc.stderr)


class ServerModuleBuildsTests(unittest.TestCase):
    def test_tag_and_module_discovery(self):
        with tempfile.TemporaryDirectory(prefix="persona-smb-") as tmp_str:
            server_dir = Path(tmp_str)
            for mod in ("voice", "computer-use", "screen-share"):
                p = server_dir / "internal/modules" / mod / "module.json"
                p.parent.mkdir(parents=True)
                p.write_text("{}", encoding="utf-8")
            (server_dir / "internal/modules/ignored").mkdir(parents=True)
            self.assertEqual(smb.discover_modules(server_dir), ["computer-use", "screen-share", "voice"])
            self.assertEqual(smb.tag_for_module("computer-use"), "persona_without_computer_use")
            self.assertEqual(smb.tag_for_module("voice"), "persona_without_voice")

    def test_parallel_module_builds_and_archguard_order(self):
        with tempfile.TemporaryDirectory(prefix="persona-smb-run-") as tmp_str:
            root = Path(tmp_str)
            server_dir = root / "server"
            for mod in ("alpha", "beta-one"):
                p = server_dir / "internal/modules" / mod / "module.json"
                p.parent.mkdir(parents=True)
                p.write_text("{}", encoding="utf-8")

            seen = []

            def fake_run(cmd, cwd=None, stdout=None, stderr=None, text=None):
                seen.append(cmd)
                return mock.Mock(returncode=0, stdout=f"OK {' '.join(cmd)}\n")

            prev_cwd = os.getcwd()
            os.chdir(root)
            try:
                with mock.patch.object(smb.subprocess, "run", side_effect=fake_run), \
                        mock.patch.dict(os.environ, {"CI_SERVER_MODULE_JOBS": "2", "CI_SERVER_MODULE_GO_PROCS": "3"}):
                    rc = smb.main([])
            finally:
                os.chdir(prev_cwd)

            self.assertEqual(rc, 0)
            self.assertIn(["go", "build", "-p", "3", "-tags", "persona_without_alpha", "./..."], seen)
            self.assertIn(["go", "test", "-p", "3", "-tags", "persona_without_beta_one", "-count=1", "-timeout=4m", "./internal/modules/all/..."], seen)
            self.assertEqual(seen[-1], ["go", "test", "-count=1", "-timeout=4m", "./internal/archguard"])

    def test_failure_in_any_module_returns_nonzero_and_skips_archguard(self):
        with tempfile.TemporaryDirectory(prefix="persona-smb-fail-") as tmp_str:
            root = Path(tmp_str)
            server_dir = root / "server"
            for mod in ("alpha", "beta"):
                p = server_dir / "internal/modules" / mod / "module.json"
                p.parent.mkdir(parents=True)
                p.write_text("{}", encoding="utf-8")

            seen = []

            def fake_run(cmd, cwd=None, stdout=None, stderr=None, text=None):
                seen.append(cmd)
                if "persona_without_beta" in cmd and cmd[1] == "build":
                    return mock.Mock(returncode=2, stdout="compile error in beta\n")
                return mock.Mock(returncode=0, stdout="ok\n")

            prev_cwd = os.getcwd()
            os.chdir(root)
            try:
                with mock.patch.object(smb.subprocess, "run", side_effect=fake_run), \
                        mock.patch.dict(os.environ, {"CI_SERVER_MODULE_JOBS": "2", "CI_SERVER_MODULE_GO_PROCS": "2"}):
                    rc = smb.main([])
            finally:
                os.chdir(prev_cwd)

        self.assertEqual(rc, 1)
        self.assertFalse(any("./internal/archguard" in cmd for cmd in seen))


class ServerBuildSubLanesTests(unittest.TestCase):
    def test_build_sub_lanes_partition_build_steps_exactly_once(self):
        with tempfile.TemporaryDirectory(prefix="persona-server-sublanes-") as tmp_str:
            root = Path(tmp_str)
            for rel in ("scripts/ci/server.sh", "scripts/test/go_trimpath.sh"):
                (root / rel).parent.mkdir(parents=True, exist_ok=True)
                shutil.copy2(ROOT / rel, root / rel)
            steps = root / "steps.log"
            (root / "scripts/ci/common.sh").write_text(
                'ci_run() { printf "%s\\t%s\\t%s\\n" "$1" "$2" "${*:3}" >> "$TEST_STEPS"; }\n',
                encoding="utf-8",
            )
            env = dict(os.environ, TEST_STEPS=str(steps), GOFLAGS="-mod=readonly")

            def trace(lane):
                steps.write_text("", encoding="utf-8")
                proc = subprocess.run(
                    [host_bash.bash(), str(root / "scripts/ci/server.sh"), lane],
                    cwd=root,
                    env=env,
                    capture_output=True,
                    text=True,
                    timeout=30,
                )
                self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
                return [line.split("\t", 2) for line in steps.read_text(encoding="utf-8").splitlines()]

            full_build = trace("build")
            sub_lanes = ("build-compile", "build-windows", "build-modules", "build-smoke", "build-samples", "build-n1")
            split_rows = []
            for sub in sub_lanes:
                rows = trace(sub)
                self.assertTrue(rows, f"{sub} scheduled no steps")
                split_rows.extend(rows)

            self.assertEqual(sorted(split_rows), sorted(full_build))
            self.assertEqual(len(split_rows), len(full_build))
            self.assertEqual(len({row[0] for row in split_rows}), len(split_rows))

    def test_core_install_uses_parallel_full_build_and_gzip(self):
        text = (ROOT / "scripts/ci/core-install.py").read_text(encoding="utf-8")
        self.assertIn("concurrent.futures.ThreadPoolExecutor", text)
        self.assertIn('*(f"./cmd/{program}" for program in PROGRAMS)', text)
        self.assertIn("prepare_containers", text)
        self.assertIn("core_edition.sh", text)


if __name__ == "__main__":
    unittest.main()
