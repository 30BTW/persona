"""deploy.sh web's swap on the hub (scripts/deploy/web-swap.sh, #20716): the new build replaces web/, and the previous
build's own hashed assets stay one more deploy so a page still open loads its lazy chunks instead of a 404.

Runs the script as upload_web sends it, with PERSONA_HOME in a temporary directory and the build as a tar stream.
"""
import io
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))  # scripts/, for host_bash
import host_bash  # noqa: E402
sys.path.insert(0, str(Path(__file__).resolve().parent))
import fake_exe  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
SWAP = ROOT / 'scripts/deploy/web-swap.sh'
DEPLOY = ROOT / 'scripts/deploy/deploy.sh'
BASH = host_bash.bash_path() or '/bin/bash'


def tarball(files):
    out = io.BytesIO()
    with tarfile.open(fileobj=out, mode='w:gz') as tar:
        for name, text in files.items():
            data = text.encode()
            info = tarfile.TarInfo('./' + name)
            info.size = len(data)
            tar.addfile(info, io.BytesIO(data))
    return out.getvalue()


def build(n, shared='shared-AAAA.js'):
    """A web build: its shell, two chunks of its own and one whose name (content hash) did not change."""
    return {'index.html': f'build {n}', f'assets/main-{n}.js': f'main {n}', f'assets/Dialog-{n}.js': f'dialog {n}', f'assets/{shared}': f'shared from {n}'}


class WebSwapTests(unittest.TestCase):
    def setUp(self):
        self.home = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.home)

    def deploy(self, files):
        subprocess.run([BASH, str(SWAP)], input=tarball(files), env={**os.environ, 'PERSONA_HOME': str(self.home)}, check=True)

    def served(self):
        web = self.home / 'web'
        return sorted(str(p.relative_to(web)) for p in web.rglob('*') if p.is_file())

    def own(self):
        return sorted((self.home / 'web/.assets-own').read_text().split())

    def test_keeps_the_previous_builds_assets_one_deploy_more(self):
        self.deploy(build(1))
        self.assertEqual(self.served(), ['.assets-own', 'assets/Dialog-1.js', 'assets/main-1.js', 'assets/shared-AAAA.js', 'index.html'])
        self.deploy(build(2))
        # the shell is the new one; build 1's chunks are still there for a page loaded before
        self.assertEqual((self.home / 'web/index.html').read_text(), 'build 2')
        self.assertEqual(self.served(), ['.assets-own', 'assets/Dialog-1.js', 'assets/Dialog-2.js', 'assets/main-1.js', 'assets/main-2.js', 'assets/shared-AAAA.js', 'index.html'])
        # a file of the new build is never overwritten by the old one's
        self.assertEqual((self.home / 'web/assets/shared-AAAA.js').read_text(), 'shared from 2')
        # only the build's own files are listed: the next deploy carries build 2, not build 1 again
        self.assertEqual(self.own(), ['assets/Dialog-2.js', 'assets/main-2.js', 'assets/shared-AAAA.js'])
        self.deploy(build(3))
        self.assertEqual(self.served(), ['.assets-own', 'assets/Dialog-2.js', 'assets/Dialog-3.js', 'assets/main-2.js', 'assets/main-3.js', 'assets/shared-AAAA.js', 'index.html'])
        self.assertFalse((self.home / 'web.new').exists())
        self.assertFalse((self.home / 'web.old').exists())

    def test_a_build_deployed_before_the_lists_is_carried_whole_once(self):
        old = self.home / 'web/assets'
        old.mkdir(parents=True)
        (old / 'main-0.js').write_text('main 0')
        (self.home / 'web/index.html').write_text('build 0')
        self.deploy(build(1))
        self.assertIn('assets/main-0.js', self.served())
        self.assertNotIn('.assets-previous', self.served())
        self.assertEqual(self.own(), ['assets/Dialog-1.js', 'assets/main-1.js', 'assets/shared-AAAA.js'])
        self.deploy(build(2))
        self.assertNotIn('assets/main-0.js', self.served())

    def test_upload_web_sends_this_script(self):
        self.assertIn('$(cat ../scripts/deploy/web-swap.sh)', DEPLOY.read_text())

    def test_rejects_missing_empty_relative_or_root_persona_home(self):
        base_env = {k: v for k, v in os.environ.items() if k != 'PERSONA_HOME'}
        root_link = self.home / 'link-to-root'
        root_link.symlink_to('/')
        for label, value in (
            ('unset', None),
            ('empty', ''),
            ('relative', 'relative/state'),
            ('root', '/'),
            ('slashes', '///'),
            ('root-dot', '/.'),
            ('root-dot-slash', '/./.'),
            ('root-dotdot', '/..'),
            ('parent-to-root', '/a/..'),
            ('nested-parent-to-root', '/a/b/../..'),
            ('symlink-to-root', str(root_link)),
        ):
            with self.subTest(case=label):
                env = dict(base_env) if value is None else {**base_env, 'PERSONA_HOME': value}
                res = subprocess.run(
                    ['/bin/sh', str(SWAP)],
                    input=tarball(build(1)),
                    cwd=self.home,
                    env=env,
                    capture_output=True,
                )
                self.assertNotEqual(res.returncode, 0, f'expected failure for PERSONA_HOME={value!r}')
                self.assertIn(b'PERSONA_HOME', res.stderr)

    def test_rolls_back_previous_web_dir_when_swap_move_fails(self):
        self.deploy(build(1))
        real_mv = shutil.which('mv')
        bin_dir = self.home / 'fake-bin'
        bin_dir.mkdir()
        counter = self.home / 'mv-count'
        fake_mv = bin_dir / 'mv'
        fake_exe.write(
            fake_mv,
            '#!/bin/sh\n'
            f'c=0; [ -f "{counter}" ] && c=$(cat "{counter}")\n'
            'c=$((c + 1))\n'
            f'printf "%s" "$c" > "{counter}"\n'
            'if [ "$c" -eq 2 ]; then echo "simulated mv failure" >&2; exit 1; fi\n'
            f'exec "{real_mv}" "$@"\n',
        )
        env = {**os.environ, 'PERSONA_HOME': str(self.home), 'PATH': f'{bin_dir}:{os.environ.get("PATH", "")}'}
        res = subprocess.run(['/bin/sh', str(SWAP)], input=tarball(build(2)), env=env, capture_output=True)
        self.assertNotEqual(res.returncode, 0)
        self.assertTrue((self.home / 'web/index.html').is_file(), 'previous web/ must be restored on swap failure')
        self.assertEqual((self.home / 'web/index.html').read_text(), 'build 1')
        self.assertFalse((self.home / 'web.new').exists())

    def test_assets_own_ignores_symlinks_parent_symlinks_and_paths_outside_assets(self):
        # Include a nested regular asset to ensure legitimate subdirectories are still carried over.
        first = {**build(1), 'assets/nested/chunk-1.js': 'nested 1'}
        self.deploy(first)
        outside_dir = self.home / 'outside'
        outside_dir.mkdir()
        outside_file = outside_dir / 'leaked.js'
        outside_file.write_text('outside secret', encoding='utf-8')
        # Non-vacuous traversal target: exists in web/ but NOT in web.new/.
        (self.home / 'web/stale.html').write_text('stale page', encoding='utf-8')
        # Direct file symlink and symlinked parent directory under web/assets/.
        (self.home / 'web/assets/link.js').symlink_to(outside_file)
        (self.home / 'web/assets/chunks').symlink_to(outside_dir)
        (self.home / 'web/.assets-own').write_text(
            'stale.html\n'
            'assets/../stale.html\n'
            'assets/link.js\n'
            'assets/chunks/leaked.js\n'
            'assets/nested/chunk-1.js\n'
            'assets/main-1.js\n',
            encoding='utf-8',
        )
        self.deploy(build(2))
        served = self.served()
        self.assertIn('assets/main-1.js', served)
        self.assertIn('assets/nested/chunk-1.js', served)
        self.assertNotIn('stale.html', served)
        self.assertNotIn('assets/link.js', served)
        self.assertNotIn('assets/chunks/leaked.js', served)

        # Also reject when web/assets itself is a symlink to an outside directory.
        shutil.rmtree(self.home / 'web/assets')
        (self.home / 'web/assets').symlink_to(outside_dir)
        (self.home / 'web/.assets-own').write_text('assets/leaked.js\n', encoding='utf-8')
        self.deploy(build(3))
        self.assertNotIn('assets/leaked.js', self.served())


if __name__ == '__main__':
    unittest.main()
