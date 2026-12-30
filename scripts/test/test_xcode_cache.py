"""Exercise the local Xcode wrapper with a fake compiler, no Xcode or simulator required."""

import json
import os
from pathlib import Path
import shlex
import shutil
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import fake_exe  # noqa: E402


ROOT = Path(__file__).resolve().parents[2]
HELPER = Path('scripts/app/xcode_cache.py')


@unittest.skipIf(os.name == 'nt', 'POSIX executable fixtures')
class XcodeCacheTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.base = Path(tmp.name).resolve()
        self.tree = self.base / 'work tree'
        (self.tree / 'apple').mkdir(parents=True)
        (self.tree / HELPER).parent.mkdir(parents=True)
        shutil.copyfile(ROOT / HELPER, self.tree / HELPER)
        self.home = self.base / 'home'
        self.cache = self.home / 'Library/Caches/persona/xcode-cas.noindex'
        self.probe = self.base / 'probe'
        self.tool = fake_exe.write(self.base / 'fake-build', fake_exe.PYTHON + '''import json, os, sys
from pathlib import Path
if sys.argv[1:] == ['-version']:
    Path(os.environ['PROBE']).write_text(os.environ['DEVELOPER_DIR'])
    print(os.environ['VERSION'])
    sys.exit(int(os.getenv('PROBE_EXIT', '0')))
print(json.dumps(sys.argv[1:]))
sys.exit(37)
''')

    def build(self, *args, tree=None, **overrides):
        self.probe.unlink(missing_ok=True)
        env = dict(PATH=os.environ['PATH'], HOME=str(self.home), PROBE=str(self.probe),
                   DEVELOPER_DIR='/selected Xcode/Contents/Developer', VERSION='Xcode 27.3\nBuild version 27C1')
        env.update(overrides)
        result = subprocess.run([sys.executable, str((tree or self.tree) / HELPER), str(self.tool), *args],
                                cwd=self.tree / 'apple', env=env, text=True, capture_output=True, timeout=20)
        self.assertEqual(result.returncode, 37, result.stderr)
        argv = json.loads(result.stdout)
        self.assertEqual(argv[:len(args)], list(args))
        return dict(arg.split('=', 1) for arg in argv[len(args):])

    def test_selected_xcode_and_default_cache_only_for_local_builds(self):
        flags = self.build('test', '-derivedDataPath', '../build/DerivedData', '-only-testing:My UI Tests')
        self.assertEqual(self.probe.read_text(), '/selected Xcode/Contents/Developer')
        self.assertTrue(self.cache.is_dir())
        self.assertEqual(flags['COMPILATION_CACHE_CAS_PATH'], str(self.cache))
        self.assertEqual(flags['COMPILATION_CACHE_ENABLE_CACHING'], 'YES')
        self.assertEqual(flags['COMPILER_INDEX_STORE_ENABLE'], 'NO')
        self.assertEqual(flags['INDEX_ENABLE_DATA_STORE'], 'NO')
        for compiler in ('SWIFT', 'CLANG'):
            self.assertEqual(flags[f'{compiler}_ENABLE_PREFIX_MAPPING'], 'YES')
            self.assertEqual(flags[f'{compiler}_ENABLE_PROJECT_PREFIX_MAPPING'], 'YES')
            self.assertEqual(shlex.split(flags[f'{compiler}_OTHER_PREFIX_MAPPINGS']),
                             ['$(inherited)', f'{self.tree}=/^wt'])

    def test_real_worktree_and_external_roots_in_both_scanners(self):
        link = self.base / 'symlink'
        link.symlink_to(self.tree, target_is_directory=True)
        packages = self.base / 'shared packages'
        packages.mkdir()
        (self.tree / 'packages').symlink_to(packages, target_is_directory=True)
        # A sibling whose name starts with the worktree's name is not inside it.
        dd = self.base / 'work tree-dd'
        cache = self.base / 'custom cache'
        flags = self.build('build-for-testing', '-derivedDataPath', '../../work tree-dd',
                           '-clonedSourcePackagesDirPath', '../packages', tree=link,
                           VERSION='Xcode 28.0 beta', PERSONA_XCODE_CAS_PATH=str(cache))
        self.assertEqual(flags['COMPILATION_CACHE_CAS_PATH'], str(cache))
        self.assertTrue(cache.is_dir())
        self.assertFalse(self.cache.exists())
        for compiler in ('SWIFT', 'CLANG'):
            mappings = shlex.split(flags[f'{compiler}_OTHER_PREFIX_MAPPINGS'])
            for path, name in ((self.tree, 'wt'), (link, 'wt'), (dd, 'dd'), (packages, 'spm')):
                self.assertIn(f'{path}=/^{name}', mappings)

    def test_no_new_settings_or_directory_on_old_unknown_or_failed_xcode(self):
        for env in ({'VERSION': 'Xcode 26.4\nBuild version 27X'}, {'VERSION': 'unknown 27'}, {'PROBE_EXIT': '1'}):
            with self.subTest(env=env):
                self.assertEqual(self.build('build', **env), {})
                self.assertTrue(self.probe.exists())
                self.assertFalse(self.cache.exists())

    def test_no_probe_when_disabled_on_ci_or_outside_a_compile(self):
        for args, env in ((['build'], {'PERSONA_XCODE_CAS': '0'}), (['test'], {'CI': 'true'}),
                          (['build'], {'GITHUB_ACTIONS': 'true'}), (['build', 'archive'], {}),
                          (['test-without-building'], {}), (['-resolvePackageDependencies'], {})):
            with self.subTest(args=args, env=env):
                self.assertEqual(self.build(*args, **env), {})
                self.assertFalse(self.probe.exists())
                self.assertFalse(self.cache.exists())

    def test_bad_cache_path_does_not_block_the_build(self):
        self.assertEqual(self.build('build', PERSONA_XCODE_CAS_PATH=str(self.tool)), {})

    def test_one_runner_for_probe_and_compile_unless_already_in_a_slot(self):
        runner = self.home / '.local/bin/xcode-slot'
        runner.parent.mkdir(parents=True)
        fake_exe.write(runner, '#!/bin/sh\nmkdir "$HOME/entered" || exit 1\nexec "$@"\n')
        self.assertTrue(self.build('build'))
        self.assertTrue((self.home / 'entered').is_dir())
        self.assertTrue(self.build('build-for-testing', PERSONA_XCODE_SLOT_HELD='1'))
        self.assertEqual(self.build('build', CI='true'), {})
        self.assertEqual(self.build('archive'), {})


if __name__ == '__main__':
    unittest.main()
