#!/usr/bin/env python3
"""Tests for scripts/manifest.py: what scripts/ci.sh release picks and the check() invariants.
Run: python3 -I scripts/test-manifest.py."""
import importlib.util
import json
import io
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr
from unittest import mock

spec = importlib.util.spec_from_file_location('manifest', pathlib.Path(__file__).with_name('manifest.py'))
manifest = importlib.util.module_from_spec(spec)
spec.loader.exec_module(manifest)


class SelectedTests(unittest.TestCase):
    def setUp(self):
        self.id = manifest.ids()[0]

    def test_an_id_as_release_sh_takes_it(self):
        for arg in (self.id, self.id + '/', 'extensions/' + self.id, 'extensions/' + self.id + '/'):
            self.assertEqual(manifest.selected([arg]), [self.id], arg)

    def test_a_commit_is_a_base(self):
        self.assertEqual(manifest.selected(['HEAD']), manifest.changed('HEAD'))

    def test_neither_an_id_nor_a_commit_is_refused(self):
        # A misspelled id, or a word a glob expanded to, must not pass for a base where every extension is new.
        for arg in ('no-such-extension', 'README.md', '-h', ''):
            with self.assertRaises(SystemExit, msg=arg):
                manifest.selected([self.id, arg])

    def test_changed_refuses_an_unknown_ref(self):
        # Not "every extension changed": git can't tell what was there at a ref it doesn't have.
        r = subprocess.run([sys.executable, '-I', manifest.__file__, 'changed', 'no-such-ref'], capture_output=True, text=True)
        self.assertNotEqual(r.returncode, 0, r.stdout)
        self.assertEqual(r.stdout, '')

    def test_a_duplicate_key_is_rejected(self):
        # Two "version" lines once shipped silently (json last-wins); load must refuse instead.
        d = pathlib.Path(tempfile.mkdtemp())
        ext = d / 'extensions' / 'dup'
        ext.mkdir(parents=True)
        (ext / manifest.NEW).write_text('{"id": "dup", "version": "0.1.0", "version": "0.1.1"}\n')
        old_root = manifest.ROOT
        manifest.ROOT = str(d)
        try:
            with self.assertRaises(ValueError):
                manifest.load('dup')
        finally:
            manifest.ROOT = old_root


class JunkTests(unittest.TestCase):
    """macOS/editor junk (AppleDouble ._*, .DS_Store, __pycache__) under skills/assistant must fail the check:
    scripts/package.sh copies those trees verbatim, so the junk would ship (issue #99)."""

    def make_ext(self, files):
        d = pathlib.Path(tempfile.mkdtemp())
        ext = d / 'extensions' / 'junk'
        ext.mkdir(parents=True)
        (ext / manifest.NEW).write_text('{"id": "junk", "version": "0.1.0"}\n')
        for rel in files:
            p = ext / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text('')
        self.addCleanup(shutil.rmtree, d)
        return d

    def with_root(self, d):
        self._old_root = manifest.ROOT
        manifest.ROOT = str(d)
        self.addCleanup(self._restore_root)

    def _restore_root(self):
        manifest.ROOT = self._old_root

    def test_junk_under_skills_and_assistant_is_rejected(self):
        planted = [
            'skills/._SKILL.md',
            'skills/.DS_Store',
            'skills/review/__pycache__/mod.pyc',
            'skills/review/._SKILL.md',
            'assistant/.DS_Store',
            'assistant/._answer-style.md',
            # A real skill next to the junk must still be there.
            'skills/review/SKILL.md',
            'assistant/answer-style.md',
        ]
        d = self.make_ext(planted)
        self.with_root(d)
        bad = manifest.check_junk('junk')
        flagged = {b.split(': ', 1)[1].split(' is packaging junk')[0] for b in bad}
        self.assertEqual(flagged, {
            'skills/._SKILL.md',
            'skills/.DS_Store',
            'skills/review/__pycache__',
            'skills/review/._SKILL.md',
            'assistant/.DS_Store',
            'assistant/._answer-style.md',
        })
        with redirect_stderr(io.StringIO()):
            self.assertFalse(manifest.check())

    def test_a_clean_tree_passes(self):
        d = self.make_ext(['skills/review/SKILL.md', 'assistant/answer-style.md'])
        self.with_root(d)
        self.assertEqual(manifest.check_junk('junk'), [])
        self.assertTrue(manifest.check())

    def test_section_source_requires_a_signed_compatibility_release(self):
        root = self.make_ext([])
        self.with_root(root)
        path = root / 'extensions' / 'junk' / manifest.NEW
        prior = json.loads(path.read_text())
        source = dict(prior, version='0.2.0', configuration={'type': 'object', 'properties': {
            'example': {'type': 'string', 'section': 'connection'},
        }})
        market = {'extensions': [{'manifest': prior}]}
        catalog_path = root / 'persona-extensions.json'
        catalog_path.write_text('')
        with mock.patch.object(manifest.catalog, 'CATALOG', catalog_path), \
                mock.patch.object(manifest.catalog, 'verified', return_value=(b'', market)):
            path.write_text(json.dumps(source))
            with redirect_stderr(io.StringIO()) as stderr:
                self.assertFalse(manifest.check())
            self.assertIn("top-level", stderr.getvalue())
            source['engines'] = {'persona': '>=202611250000'}
            path.write_text(json.dumps(source))
            self.assertTrue(manifest.check())
            market['extensions'].clear()
            with redirect_stderr(io.StringIO()) as stderr:
                self.assertFalse(manifest.check())
            self.assertIn("top-level", stderr.getvalue())

    def test_junk_outside_packaged_dirs_is_not_scanned(self):
        # package.sh copies only skills/ and assistant/, so junk elsewhere cannot land in the tarball.
        d = self.make_ext(['.DS_Store', '._foo', 'src/.DS_Store'])
        self.with_root(d)
        self.assertEqual(manifest.check_junk('junk'), [])
class LooksFileTests(unittest.TestCase):
    """Every avatar and status-dot file a look names must be in the extension under looks/, the directory
    scripts/package.sh copies; otherwise the package would ship without the image and the hub would refuse it."""

    def make_ext(self, sizes, states, files):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        ext = d / 'extensions' / 'looks-demo'
        ext.mkdir(parents=True)
        look = {'id': 'demo', 'name': 'Demo', 'avatar': {'sizes': sizes},
                'dot': {'states': {k: {'file': v} for k, v in states.items()}}}
        m = {'id': 'looks-demo', 'version': '0.1.0', 'contributes': {'looks': [look]}}
        (ext / manifest.NEW).write_text(json.dumps(m))
        for rel in files:
            (ext / rel).parent.mkdir(parents=True, exist_ok=True)
            (ext / rel).write_bytes(b'png')
        old = manifest.ROOT
        manifest.ROOT = str(d)
        self.addCleanup(setattr, manifest, 'ROOT', old)
        return m

    def test_present_files_under_looks_pass(self):
        m = self.make_ext({'64': 'looks/demo/avatar/64.png'}, {'idle': 'looks/demo/dot/idle.png'},
                          ['looks/demo/avatar/64.png', 'looks/demo/dot/idle.png'])
        self.assertEqual(manifest.check_files('looks-demo', m), [])

    def test_a_missing_avatar_or_dot_file_is_named(self):
        m = self.make_ext({'64': 'looks/demo/avatar/64.png', '128': 'looks/demo/avatar/128.png'},
                          {'idle': 'looks/demo/dot/idle.png', 'working': 'looks/demo/dot/working.png'},
                          ['looks/demo/avatar/64.png', 'looks/demo/dot/idle.png'])
        bad = manifest.check_files('looks-demo', m)
        self.assertEqual(len(bad), 2, bad)
        self.assertIn("looks demo: avatar 128 'looks/demo/avatar/128.png' is not a file", bad[0])
        self.assertIn("looks demo: dot working 'looks/demo/dot/working.png' is not a file", bad[1])

    def test_data_directory_contributions_are_not_in_the_package(self):
        m = self.make_ext({}, {}, [])
        m['contributes'] = {'skills': [{'id': 'learned', 'source': 'data', 'dir': 'assistant/skills'}],
                            'prompts': [{'id': 'i', 'kind': 'instructions', 'source': 'data',
                                         'file': 'assistant/instructions.md'}]}
        self.assertEqual(manifest.check_files('looks-demo', m), [])
        m['contributes']['skills'][0].pop('source')
        self.assertEqual(len(manifest.check_files('looks-demo', m)), 1)

    def test_a_file_outside_looks_would_be_left_out(self):
        m = self.make_ext({'64': 'images/64.png'}, {}, ['images/64.png'])
        bad = manifest.check_files('looks-demo', m)
        self.assertEqual(len(bad), 1, bad)
        self.assertIn('scripts/package.sh would leave it out', bad[0])


class ReservedFeatureTests(unittest.TestCase):
    """A manifest may not declare the hub's module feature names (nwverse/persona#16254): "modules" is the marker
    and "module.<id>" a module's flag, which only the hub announces. An ordinary feature still passes."""

    def make_ext(self, m):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        ext = d / 'extensions' / 'feat'
        ext.mkdir(parents=True)
        (ext / manifest.NEW).write_text(json.dumps(dict({'id': 'feat', 'version': '0.1.0'}, **m)))
        old = manifest.ROOT
        manifest.ROOT = str(d)
        self.addCleanup(setattr, manifest, 'ROOT', old)

    @staticmethod
    def api(*features):
        return {'contributes': {'api': [{'id': 'feed', 'prefix': 'feed', 'features': list(features)}]}}

    def test_ordinary_features_pass(self):
        for features in ([], ['feed_sync'], ['modulesx', 'module', 'module_volc', 'my_modules', 'volc']):
            m = self.api(*features)
            self.assertEqual(manifest.check_features('feat', m), [], features)
            self.make_ext(m)
            self.assertTrue(manifest.check(), features)

    def test_the_modules_marker_and_module_flags_are_refused(self):
        for f in ('modules', 'module.volc', 'module.', 'module.lark'):
            m = self.api('feed_sync', f)
            bad = manifest.check_features('feat', m)
            self.assertEqual(len(bad), 1, (f, bad))
            self.assertIn('contributes.api feed: features declares the reserved feature %r' % f, bad[0])
            self.make_ext(m)
            with redirect_stderr(io.StringIO()) as stderr:
                self.assertFalse(manifest.check(), f)
            self.assertIn('reserved feature %r' % f, stderr.getvalue())

    def test_every_reserved_name_is_named(self):
        m = self.api('modules', 'ok', 'module.volc')
        m['contributes']['api'].append({'id': 'other', 'prefix': 'other', 'features': ['module.screen']})
        bad = manifest.check_features('feat', m)
        self.assertEqual([b.split('reserved feature ')[1].split(';')[0] for b in bad],
                         ["'modules'", "'module.volc'", "'module.screen'"])

    def test_other_places_that_could_carry_features(self):
        for m, where in (({'features': ['module.volc']}, 'features'),
                         ({'api': {'features': ['modules']}}, 'api.features'),
                         ({'contributes': {'transcription': [{'id': 'volc', 'features': ['module.volc']}]}},
                          'contributes.transcription volc: features')):
            bad = manifest.check_features('feat', m)
            self.assertEqual(len(bad), 1, (m, bad))
            self.assertIn(where + ' declares the reserved feature', bad[0])

    def test_malformed_feature_lists_are_left_to_the_schema(self):
        for m in ({'contributes': {'api': {'features': 'modules'}}}, {'contributes': {'api': [{'features': 'modules'}]}},
                  {'contributes': {'api': [{'features': [1, None]}]}}, {'contributes': []}):
            self.assertEqual(manifest.check_features('feat', m), [], m)


class ReservedIdTests(unittest.TestCase):
    """First-party ids (nwverse/persona#16265): no extension takes one over through "replaces", and .github/CODEOWNERS
    owns each one's directory, scripts/ and .github/, so a community change to any of them needs code-owner review."""

    def codeowners(self, text):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        f = d / 'CODEOWNERS'
        f.write_text(text)
        patcher = mock.patch.object(manifest, 'CODEOWNERS', str(f))
        patcher.start()
        self.addCleanup(patcher.stop)

    @staticmethod
    def rules(*dirs):
        return ''.join('/%s @maintainer\n' % d for d in dirs)

    def test_office_is_reserved_with_the_handed_off_built_ins(self):
        self.assertEqual(set(manifest.RESERVED_IDS), {'imessage', 'office', 'voice', 'volc', 'github', 'mail'})
        self.assertIn('extensions/office/', manifest.CODEOWNED)

    def test_imessage_is_reserved_before_any_package_is_merged(self):
        # nwverse/persona#16271 E0: the first-party Messages id is reserved with the same protection as office,
        # voice and volc, before any package of that id can be merged and signed.
        self.assertEqual(manifest.RESERVED_IDS, ('imessage', 'office', 'voice', 'volc', 'github', 'mail'))
        self.assertIn('extensions/imessage/', manifest.CODEOWNED)
        self.assertEqual(
            manifest.check_reserved('squat', {'id': 'squat', 'replaces': 'imessage'}),
            ["extensions/squat: replaces the reserved first-party id 'imessage'; "
             "only its own extensions/imessage/ carries it"],
        )

    def test_github_and_mail_are_reserved_before_their_sensitive_handoffs(self):
        # nwverse/persona#38964: a third-party package cannot take either sensitive connector's name through
        # "replaces", and adding the top-level directory itself needs the same code-owner review as the other
        # first-party ids.
        for reserved in ('github', 'mail'):
            with self.subTest(reserved=reserved):
                directory = 'extensions/%s/' % reserved
                self.assertIn(reserved, manifest.RESERVED_IDS)
                self.assertIn(directory, manifest.CODEOWNED)
                self.assertEqual(
                    manifest.check_reserved('squat', {'id': 'squat', 'replaces': reserved}),
                    ["extensions/squat: replaces the reserved first-party id %r; only its own %s carries it"
                     % (reserved, directory)],
                )

    def test_the_repository_codeowners_owns_every_reserved_path(self):
        self.assertEqual(manifest.check_codeowners(), [])
        owned = dict(manifest.codeowners()[0])
        for d in manifest.CODEOWNED:
            self.assertTrue(owned.get(d), d)

    def test_replacing_a_reserved_id_is_refused(self):
        for r in manifest.RESERVED_IDS:
            bad = manifest.check_reserved('squat', {'id': 'squat', 'replaces': r})
            self.assertEqual(len(bad), 1, (r, bad))
            self.assertIn('replaces the reserved first-party id %r' % r, bad[0])

    def test_ordinary_ids_and_replacements_pass(self):
        for m in ({'id': 'office-tools'}, {'id': 'docs', 'replaces': 'offices'}, {'id': 'office'}, {'replaces': None}):
            self.assertEqual(manifest.check_reserved('x', m), [], m)

    def test_replacing_a_reserved_id_fails_the_check(self):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        ext = d / 'extensions' / 'squat'
        ext.mkdir(parents=True)
        (ext / manifest.NEW).write_text(json.dumps({'id': 'squat', 'version': '0.1.0', 'replaces': 'office'}))
        old = manifest.ROOT
        manifest.ROOT = str(d)
        self.addCleanup(setattr, manifest, 'ROOT', old)
        with redirect_stderr(io.StringIO()) as stderr:
            self.assertFalse(manifest.check())
        self.assertIn("replaces the reserved first-party id 'office'", stderr.getvalue())

    def test_replacing_imessage_fails_the_check(self):
        # The same end-to-end refusal office gets (nwverse/persona#16271): a manifest elsewhere that replaces
        # imessage is refused by the full check, so the id cannot be taken over by an ordinary merge.
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        ext = d / 'extensions' / 'squat'
        ext.mkdir(parents=True)
        (ext / manifest.NEW).write_text(json.dumps({'id': 'squat', 'version': '0.1.0', 'replaces': 'imessage'}))
        old = manifest.ROOT
        manifest.ROOT = str(d)
        self.addCleanup(setattr, manifest, 'ROOT', old)
        with redirect_stderr(io.StringIO()) as stderr:
            self.assertFalse(manifest.check())
        self.assertIn("replaces the reserved first-party id 'imessage'", stderr.getvalue())

    def test_replacing_github_or_mail_fails_the_check(self):
        # The full check, not only the helper, refuses a spoofed predecessor for either sensitive id.
        old = manifest.ROOT
        self.addCleanup(setattr, manifest, 'ROOT', old)
        for reserved in ('github', 'mail'):
            with self.subTest(reserved=reserved):
                d = pathlib.Path(tempfile.mkdtemp())
                self.addCleanup(shutil.rmtree, d)
                ext = d / 'extensions' / 'squat'
                ext.mkdir(parents=True)
                (ext / manifest.NEW).write_text(
                    json.dumps({'id': 'squat', 'version': '0.1.0', 'replaces': reserved}))
                manifest.ROOT = str(d)
                with redirect_stderr(io.StringIO()) as stderr:
                    self.assertFalse(manifest.check())
                self.assertIn("replaces the reserved first-party id %r" % reserved, stderr.getvalue())

    def test_a_missing_reserved_rule_is_named(self):
        self.codeowners('# owners\n\n' + self.rules('.github/', 'scripts/', 'extensions/imessage/',
                                                      'extensions/voice/', 'extensions/volc/',
                                                      'extensions/github/', 'extensions/mail/'))
        bad = manifest.check_codeowners()
        self.assertEqual(len(bad), 1, bad)
        self.assertIn('no rule owns /extensions/office/', bad[0])
        with redirect_stderr(io.StringIO()) as stderr:
            self.assertFalse(manifest.check())
        self.assertIn('no rule owns /extensions/office/', stderr.getvalue())

    def test_a_missing_imessage_rule_is_named(self):
        # The CODEOWNERS check must require the imessage rule exactly as it requires the office rule.
        self.codeowners('# owners\n\n' + self.rules('.github/', 'scripts/', 'extensions/office/',
                                                      'extensions/voice/', 'extensions/volc/',
                                                      'extensions/github/', 'extensions/mail/'))
        bad = manifest.check_codeowners()
        self.assertEqual(len(bad), 1, bad)
        self.assertIn('no rule owns /extensions/imessage/', bad[0])
        with redirect_stderr(io.StringIO()) as stderr:
            self.assertFalse(manifest.check())
        self.assertIn('no rule owns /extensions/imessage/', stderr.getvalue())

    def test_a_missing_github_or_mail_rule_is_named(self):
        for missing in ('github', 'mail'):
            with self.subTest(missing=missing):
                owned = [i for i in manifest.RESERVED_IDS if i != missing]
                self.codeowners(self.rules('.github/', 'scripts/', *('extensions/%s/' % i for i in owned)))
                bad = manifest.check_codeowners()
                self.assertEqual(len(bad), 1, bad)
                self.assertIn('no rule owns /extensions/%s/' % missing, bad[0])

    def test_a_missing_file_fails_for_every_path(self):
        self.codeowners('')
        os.remove(manifest.CODEOWNERS)
        bad = manifest.check_codeowners()
        self.assertEqual(len(bad), 1 + len(manifest.CODEOWNED), bad)

    def test_a_parent_directory_owns_what_is_inside_it(self):
        self.codeowners(self.rules('.github/', 'scripts/', 'extensions/'))
        self.assertEqual(manifest.check_codeowners(), [])

    def test_patterns_and_owners_it_cannot_evaluate_are_refused(self):
        rules = self.rules('.github/', 'scripts/', 'extensions/voice/', 'extensions/volc/',
                           'extensions/github/', 'extensions/mail/')
        location = 'CODEOWNERS:%d:' % (len(rules.splitlines()) + 1)
        for line, rule_error, missing in (
                ('* @maintainer', True, ('office', 'imessage')),
                ('/extensions/office/** @maintainer', False, ('imessage',)),
                ('extensions/office/ @maintainer', True, ('office', 'imessage')),
                ('/extensions/office @maintainer', False, ('imessage',)),
                ('/extensions/../office/ @maintainer', True, ('office', 'imessage')),
                ('/extensions/off?ce/ @maintainer', True, ('office', 'imessage')),
                ('/extensions/[o]ffice/ @maintainer', True, ('office', 'imessage')),
                ('/extensions/office/', False, ('office', 'imessage')),
                ('/extensions/office/ maintainer', True, ('office', 'imessage')),
                ('/extensions/office/ me@example.com', True, ('office', 'imessage'))):
            self.codeowners(rules + line + '\n')
            bad = manifest.check_codeowners()
            # Invalid paths and owners add a line diagnostic. Valid rules that cover the office directory satisfy the
            # reserved directory check; ownerless resets leave it without an owner.
            self.assertEqual(len(bad), (1 if rule_error else 0) + len(missing), (line, bad))
            joined = '\n'.join(bad)
            if rule_error:
                self.assertIn(location, bad[0])
            else:
                self.assertNotIn(location, joined)
            for name in missing:
                self.assertIn('no rule owns /extensions/%s/' % name, joined)

    def test_anchored_wildcard_reset_and_restore(self):
        base = self.rules('.github/', 'scripts/', 'extensions/')
        self.codeowners(base)
        self.assertEqual(manifest.check_codeowners(), [])
        # `/extensions/*/` covers each reserved extension directory (not .github/ or scripts/extensions/).
        self.codeowners(base + '/extensions/*/\n')
        bad = manifest.check_codeowners()
        self.assertEqual(len(bad), len(manifest.RESERVED_IDS), bad)
        joined = '\n'.join(bad)
        for reserved in manifest.RESERVED_IDS:
            self.assertIn('no rule owns /extensions/%s/' % reserved, joined)
        self.assertNotIn('/scripts/extensions/', joined)
        self.assertNotIn('/.github/', joined)
        # Re-authorizing the same wildcard restores every reserved extension directory.
        self.codeowners(base + '/extensions/*/\n/extensions/*/ @maintainer\n')
        self.assertEqual(manifest.check_codeowners(), [])
        # `/extensions/office/**` covers everything inside the office directory.
        self.codeowners(base + '/extensions/office/**\n')
        bad = manifest.check_codeowners()
        self.assertEqual(len(bad), 1, bad)
        self.assertIn('no rule owns /extensions/office/', bad[0])
        self.codeowners(base + '/extensions/office/**\n/extensions/office/** @maintainer\n')
        self.assertEqual(manifest.check_codeowners(), [])
        # A no-trailing-slash anchored rule matches the directory too.
        self.codeowners(base + '/extensions/office\n')
        bad = manifest.check_codeowners()
        self.assertEqual(len(bad), 1, bad)
        self.assertIn('no rule owns /extensions/office/', bad[0])
        self.codeowners(base + '/extensions/office\n/extensions/office @maintainer\n')
        self.assertEqual(manifest.check_codeowners(), [])
        self.codeowners(base + '/extensions/office\n/extensions/office/ @maintainer\n')
        self.assertEqual(manifest.check_codeowners(), [])

    def test_internal_reset_and_restore(self):
        base = self.rules('.github/', 'scripts/', 'extensions/')
        # A reset that only reaches inside the office directory loses ownership even though the directory rule remains.
        for reset, restore in (
                ('/extensions/office/*', '/extensions/office/* @team'),
                ('/extensions/office/go.mod', '/extensions/office/go.mod @team'),
                ('/extensions/office/internal/', '/extensions/office/internal/ @team'),
                ('/extensions/office/**/*.go', '/extensions/office/**/*.go @team')):
            with self.subTest(reset=reset):
                self.codeowners(base + reset + '\n')
                bad = manifest.check_codeowners()
                self.assertEqual(len(bad), 1, bad)
                self.assertIn('/extensions/office/', bad[0])
                self.codeowners(base + reset + '\n' + restore + '\n')
                self.assertEqual(manifest.check_codeowners(), [])
                self.codeowners(base + reset + '\n/extensions/office/ @team\n')
                self.assertEqual(manifest.check_codeowners(), [])
        # A narrow file rule cannot restore a wildcard reset; the same pattern or the whole directory can.
        self.codeowners(base + '/extensions/office/*\n/extensions/office/README.md @team\n')
        self.assertTrue(manifest.check_codeowners())
        # A directory-only or trailing-/** rule never restores a same-named non-directory file gap.
        for restore in ('/extensions/office/go.mod/', '/extensions/office/go.mod/**'):
            self.codeowners(base + '/extensions/office/go.mod\n' + restore + ' @chyroc\n')
            bad = manifest.check_codeowners()
            self.assertEqual(len(bad), 1, (restore, bad))
            self.assertIn('/extensions/office/', bad[0])
        for restore in ('/extensions/office/go.mod @chyroc', '/extensions/office/ @chyroc'):
            self.codeowners(base + '/extensions/office/go.mod\n' + restore + '\n')
            self.assertEqual(manifest.check_codeowners(), [], restore)
        # A trailing /** owner covers the whole strict subtree, including every directory/file gap form inside it.
        for gap in ('/extensions/office/internal/', '/extensions/office/internal/**',
                    '/extensions/office/internal/*', '/extensions/office/internal/sub/x.go',
                    '/extensions/office/internal/**/*.go'):
            self.codeowners(base + gap + '\n/extensions/office/internal/** @team\n')
            self.assertEqual(manifest.check_codeowners(), [], gap)
        # It never covers the same-named non-directory file path itself.
        self.codeowners(base + '/extensions/office/internal\n/extensions/office/internal/** @team\n')
        self.assertTrue(manifest.check_codeowners())
        # One-level wildcards never restore the whole directory or a deeper subtree gap.
        self.codeowners(base + '/extensions/office/\n/extensions/office/* @team\n')
        self.assertTrue(manifest.check_codeowners())
        self.codeowners(base + '/extensions/office/internal/\n/extensions/office/internal/* @team\n')
        self.assertTrue(manifest.check_codeowners())
        # A bare-name reset can hit a go.mod inside any reserved directory; restoring one directory is not enough.
        self.codeowners(base + 'go.mod\n')
        bad = manifest.check_codeowners()
        self.assertEqual(len(bad), len(manifest.CODEOWNED), bad)
        self.assertTrue(all('go.mod' in message for message in bad), bad)
        self.codeowners(base + 'go.mod\n/extensions/office/ @team\n')
        bad = manifest.check_codeowners()
        self.assertEqual(len(bad), len(manifest.CODEOWNED) - 1, bad)
        self.assertFalse(any('/extensions/office/ lost' in message for message in bad), bad)
        self.codeowners(base + 'go.mod\n/extensions/office/ @team\ngo.mod @team\n')
        self.assertEqual(manifest.check_codeowners(), [])

    def test_bare_name_reset_applies_to_every_reserved_tree(self):
        base = self.rules('.github/', 'scripts/', 'extensions/')
        self.codeowners(base + 'office\n/extensions/office/ @team\n')
        bad = manifest.check_codeowners()
        self.assertEqual(len(bad), len(manifest.CODEOWNED) - 1, bad)
        self.assertTrue(any('/extensions/mail/ lost ownership inside' in message for message in bad), bad)
        self.assertFalse(any('/extensions/office/ lost ownership inside' in message for message in bad), bad)
        self.codeowners(base + 'office\n/extensions/office/ @team\noffice @team\n')
        self.assertEqual(manifest.check_codeowners(), [])
        self.codeowners(base + 'extensions\n/extensions/ @team\n/scripts/extensions/ @team\n')
        bad = manifest.check_codeowners()
        self.assertEqual(len(bad), 1, bad)
        self.assertIn('/.github/ lost ownership inside', bad[0])
        self.codeowners(base + 'extensions\n/extensions/ @team\n/scripts/extensions/ @team\nextensions @team\n')
        self.assertEqual(manifest.check_codeowners(), [])

    def test_single_level_wildcard_owner_is_not_whole_tree(self):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        office = d / 'extensions' / 'office'
        office.mkdir(parents=True)
        newfile = office / 'newfile.go'
        old_root = manifest.ROOT
        manifest.ROOT = str(d)
        self.addCleanup(setattr, manifest, 'ROOT', old_root)
        base = self.rules('.github/', 'scripts/', 'extensions/')
        negatives = (
            '/extensions/office/newfile.go\n/extensions/* @chyroc\n',
            '/extensions/office/newfile.go\n/* @chyroc\n',
            '/extensions/office/newfile.go\n/extensions/off* @chyroc\n',
            '/extensions/office/newfile.go\n/extensions/office/* @chyroc\n',
            '/extensions/office/newfile.go\n/extensions/office/**/ @chyroc\n',
            '/extensions/office/newfile.go\n/extensions/office/*/ @chyroc\n',
            '/extensions/office/\n/extensions/* @chyroc\n',
            '/extensions/office/\n/* @chyroc\n',
        )
        positives = (
            '/extensions/office/newfile.go\n/extensions/*/ @chyroc\n',
            '/extensions/office/newfile.go\n/extensions/**/ @chyroc\n',
            '/extensions/office/newfile.go\n/extensions/** @chyroc\n',
            '/extensions/office/newfile.go\n/extensions/office/** @chyroc\n',
            '/extensions/office/newfile.go\n/extensions/office/ @chyroc\n',
        )
        for created in (False, True):
            if created:
                newfile.write_text('package x\n', encoding='utf-8')
            for extra in negatives:
                with self.subTest(extra=extra, created=created):
                    self.codeowners(base + extra)
                    self.assertTrue(manifest.check_codeowners())
            for extra in positives:
                with self.subTest(extra=extra, created=created):
                    self.codeowners(base + extra)
                    self.assertEqual(manifest.check_codeowners(), [])

    def test_repository_codeowners_owns_every_existing_reserved_file(self):
        self.assertEqual(manifest.check_codeowners(), [])
        rules = manifest.codeowners()[0]
        for d in manifest.CODEOWNED:
            self.assertEqual(manifest._unowned_reserved_files(rules, d), [], d)
        office = manifest._reserved_files('extensions/office/')
        self.assertIn('extensions/office/go.mod', office)
        self.assertIn('extensions/office/internal/lazyre/gate.go', office)
        out = subprocess.run(['git', '-C', manifest.ROOT, 'ls-files', '-z', '--', 'extensions/office/'],
                             check=True, capture_output=True).stdout
        tracked = sorted(p.decode('utf-8') for p in out.split(b'\0') if p)
        self.assertEqual(sorted(office), tracked)

    def test_repository_reserved_paths_match_git_ls_files(self):
        got = sorted(path for d in manifest.CODEOWNED for path in manifest._reserved_files(d))
        out = subprocess.run(['git', '-C', manifest.ROOT, 'ls-files', '-z', '--', *manifest.CODEOWNED],
                             check=True, capture_output=True).stdout
        tracked = sorted(p.decode('utf-8') for p in out.split(b'\0') if p)
        self.assertEqual(got, tracked)
        self.assertIn('extensions/imessage/internal/imessage/testdata', got)  # tracked directory symlink leaf

    def test_directory_symlink_is_a_checked_leaf_not_followed(self):
        d = pathlib.Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, d)
        office = d / 'extensions' / 'office'
        (office / 'target').mkdir(parents=True)
        (office / 'target' / 'inside.go').write_text('package x\n', encoding='utf-8')
        (office / 'linked-dir').symlink_to('target', target_is_directory=True)
        old_root = manifest.ROOT
        manifest.ROOT = str(d)
        self.addCleanup(setattr, manifest, 'ROOT', old_root)
        self.assertEqual(manifest._reserved_files('extensions/office/'),
                         ['extensions/office/linked-dir', 'extensions/office/target/inside.go'])
        self.codeowners(self.rules('.github/', 'scripts/', 'extensions/') + '/extensions/office/linked-dir\n')
        rules = manifest.codeowners()[0]
        self.assertIn('extensions/office/linked-dir',
                      manifest._unowned_reserved_files(rules, 'extensions/office/'))
        bad = manifest.check_codeowners()
        self.assertTrue(bad)
        self.assertTrue(any('extensions/office/linked-dir' in message for message in bad), bad)

    def test_team_owners_are_accepted(self):
        self.codeowners(self.rules('.github/', 'scripts/') + '/extensions/ @nwverse/maintainers @someone\n')
        self.assertEqual(manifest.check_codeowners(), [])

    def test_unanchored_exact_names_are_accepted(self):
        # GitHub CODEOWNERS: a pattern with no slash (REVIEW.md in the review-arbiter block) matches a file or directory
        # of that exact name at any depth and owns reserved paths whose segments include it.
        self.codeowners(self.rules('.github/', 'scripts/', 'extensions/') + 'REVIEW.md @maintainer\n/docs/review/ @maintainer\n')
        self.assertEqual(manifest.check_codeowners(), [])
        self.codeowners('extensions @maintainer\n.github @maintainer\n')
        self.assertEqual(manifest.check_codeowners(), [])

    def test_later_ownerless_rule_clears_reserved_ownership(self):
        # Last match wins: an ownerless rule after the owner (anchored or bare name) leaves the reserved path un-owned.
        base = self.rules('.github/', 'scripts/', 'extensions/')
        self.codeowners(base)
        self.assertEqual(manifest.check_codeowners(), [])
        for reset, whole_missing, internal in (
                ('/extensions/office/', ['extensions/office/'], []),
                ('office', ['extensions/office/'],
                 [d for d in manifest.CODEOWNED if d != 'extensions/office/']),
                ('extensions', [d for d in manifest.CODEOWNED if d != '.github/'], ['.github/'])):
            with self.subTest(reset=reset):
                self.codeowners(base + reset + '\n')
                bad = manifest.check_codeowners()
                joined = '\n'.join(bad)
                self.assertEqual(len(bad), len(whole_missing) + len(internal), bad)
                for d in whole_missing:
                    self.assertIn('no rule owns /%s' % d, joined)
                for d in internal:
                    self.assertIn('/%s lost ownership inside' % d, joined)

    def test_later_rule_restores_ownership_after_reset(self):
        base = self.rules('.github/', 'scripts/', 'extensions/')
        for lines in (
                '/extensions/office/\n/extensions/office/ @maintainer\n',
                '/extensions/office/\noffice @maintainer\n'):  # a later bare name re-owns the directory
            with self.subTest(lines=lines):
                self.codeowners(base + lines)
                self.assertEqual(manifest.check_codeowners(), [])

    def test_unanchored_name_matches_exact_segments_only(self):
        self.assertTrue(manifest._owns_reserved('extensions/office/', 'office'))
        self.assertFalse(manifest._owns_reserved('extensions/office-tools/', 'office'))
        self.assertTrue(manifest._owns_reserved('scripts/extensions/', 'extensions'))
        self.assertFalse(manifest._owns_reserved('.github/', 'extensions'))
        base = self.rules('.github/', 'scripts/', 'extensions/')
        # A later anchored reset beats an earlier bare owner; a later bare owner beats an earlier anchored reset.
        self.codeowners(base + 'office @maintainer\n/extensions/office/\n')
        self.assertIn('no rule owns /extensions/office/', '\n'.join(manifest.check_codeowners()))
        self.codeowners(base + '/extensions/office/\noffice @maintainer\n')
        self.assertEqual(manifest.check_codeowners(), [])


class GitFailureTests(unittest.TestCase):
    """Issue #100: git failing for a reason other than a name git does not know must surface and fail, not look
    like nothing changed (empty release) or every extension changed (a release of everything)."""

    def setUp(self):
        self.run = manifest.subprocess.run
        self.id = manifest.ids()[0]

    def tearDown(self):
        manifest.subprocess.run = self.run

    def stub(self, rules):
        # rules maps git's subcommand (argv[3] of "git -C ROOT <sub> ...") to its CompletedProcess.
        def run(argv, **kwargs):
            return rules[argv[3]]
        manifest.subprocess.run = run

    def cp(self, code, stdout='', stderr=''):
        return subprocess.CompletedProcess([], code, stdout=stdout, stderr=stderr)

    def test_version_at_hits_show_without_touching_ls_tree(self):
        # The happy path adds no extra git call: a missing 'ls-tree' rule raises if the code asks anyway.
        self.stub({'show': self.cp(0, stdout='{"version": "0.1.0"}\n')})
        self.assertEqual(manifest.version_at('HEAD', self.id), '0.1.0')

    def test_a_missing_git_binary_is_a_one_line_failure(self):
        def boom(argv, **kwargs):
            raise OSError('git not found')
        manifest.subprocess.run = boom
        with self.assertRaises(SystemExit) as cm:
            manifest.is_commit('HEAD')
        self.assertIn('could not run git', str(cm.exception))

    def test_version_at_none_when_the_path_is_absent_at_the_ref(self):
        # git show's "path does not exist" with an empty ls-tree is the one failure that means "not there yet".
        self.stub({'show': self.cp(128, stderr="fatal: path 'x' does not exist in 'HEAD'\n"),
                   'ls-tree': self.cp(0, stdout='')})
        self.assertIsNone(manifest.version_at('HEAD', self.id))

    def test_version_at_fails_when_git_reading_the_tree_fails(self):
        # ls-tree itself failing is git broken, not an absent path: None here would mark the extension new.
        self.stub({'show': self.cp(128, stderr='fatal: unable to read object\n'),
                   'ls-tree': self.cp(128, stderr='fatal: object store on fire\n')})
        with self.assertRaises(SystemExit) as cm:
            manifest.version_at('HEAD', self.id)
        self.assertIn('object store on fire', str(cm.exception))

    def test_version_at_fails_when_show_fails_for_a_path_that_is_present(self):
        # ls-tree lists the path, so show's failure is operational and must not be read as absence.
        self.stub({'show': self.cp(128, stderr='fatal: unable to read blob abc\n'),
                   'ls-tree': self.cp(0, stdout='100644 blob abc\textensions/x/f.json\n')})
        with self.assertRaises(SystemExit) as cm:
            manifest.version_at('HEAD', self.id)
        self.assertIn('though that path is in the tree', str(cm.exception))
        self.assertIn('unable to read blob abc', str(cm.exception))

    def test_is_commit_false_for_a_name_git_does_not_know(self):
        self.stub({'rev-parse': self.cp(1)})  # --quiet: an unknown revision fails with no stderr
        self.assertFalse(manifest.is_commit('no-such-ref'))

    def test_is_commit_surfaces_an_operational_failure(self):
        self.stub({'rev-parse': self.cp(128, stderr='fatal: not a git repository\n')})
        with self.assertRaises(SystemExit) as cm:
            manifest.is_commit('HEAD')
        self.assertIn('not a git repository', str(cm.exception))

    def test_changed_fails_instead_of_marking_every_extension_new(self):
        # A valid ref but a broken git: changed() must die, not return every id ("everything changed").
        self.stub({'rev-parse': self.cp(0),
                   'show': self.cp(128, stderr='fatal: object store on fire\n'),
                   'ls-tree': self.cp(128, stderr='fatal: object store on fire\n')})
        with self.assertRaises(SystemExit) as cm:
            manifest.changed('HEAD')
        self.assertIn('object store on fire', str(cm.exception))

    def test_selected_propagates_a_changed_failure(self):
        self.stub({'rev-parse': self.cp(0),
                   'show': self.cp(128, stderr='fatal: object store on fire\n'),
                   'ls-tree': self.cp(128, stderr='fatal: object store on fire\n')})
        with self.assertRaises(SystemExit):
            manifest.selected(['HEAD'])

    def test_changed_legitimately_reports_nothing_without_failing(self):
        # A synthetic unchanged source is independent of uncommitted version edits.
        self.stub({'rev-parse': self.cp(0),
                   'show': self.cp(0, stdout=json.dumps({'version': '1.2.3'}))})
        with mock.patch.object(manifest, 'ids', return_value=['synthetic']), \
                mock.patch.object(manifest, 'load', return_value={'version': '1.2.3'}):
            self.assertEqual(manifest.changed('HEAD'), [])

    def test_selected_takes_several_ids_and_keeps_order(self):
        ids = manifest.ids()[:2]
        self.assertEqual(manifest.selected(list(reversed(ids))), list(reversed(ids)))


class CliGitFailureTests(unittest.TestCase):
    """End to end through the command scripts/ci.sh captures: a broken git must exit non-zero with the reason on
    stderr and nothing on stdout, so set -e stops the release instead of printing "nothing to release"."""

    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.fake_git = pathlib.Path(self.dir) / 'git'
        self.env = dict(os.environ, PATH=self.dir + os.pathsep + os.environ.get('PATH', ''))

    def install_git(self, cases):
        # cases is the body of a POSIX sh case statement after the fixed "-C ROOT" prefix has been stripped.
        self.fake_git.write_text('#!/bin/sh\nif [ "$1" = "-C" ]; then shift 2; fi\ncase "$1" in\n'
                                 + cases + '\nesac\n')
        self.fake_git.chmod(0o755)

    def run_manifest(self, *args):
        return subprocess.run([sys.executable, '-I', str(pathlib.Path(manifest.__file__)), *args],
                              capture_output=True, text=True, env=self.env)

    def test_changed_fails_when_git_is_broken(self):
        self.install_git('rev-parse) exit 0 ;;\n'
                         '*) echo "fatal: simulated object-store failure" >&2; exit 128 ;;')
        r = self.run_manifest('changed', 'HEAD')
        self.assertNotEqual(r.returncode, 0)
        self.assertEqual(r.stdout, '')
        self.assertIn('simulated object-store failure', r.stderr)

    def test_selected_fails_when_git_is_broken(self):
        self.install_git('rev-parse) exit 0 ;;\n'
                         '*) echo "fatal: simulated object-store failure" >&2; exit 128 ;;')
        r = self.run_manifest('selected', 'HEAD')
        self.assertNotEqual(r.returncode, 0)
        self.assertEqual(r.stdout, '')
        self.assertIn('simulated object-store failure', r.stderr)

    def test_changed_fails_when_show_dies_but_the_path_is_listed(self):
        self.install_git('rev-parse) exit 0 ;;\n'
                         'show) echo "fatal: simulated blob read failure" >&2; exit 128 ;;\n'
                         'ls-tree) printf "100644 blob x\\t%s\\n" "$4"; exit 0 ;;')
        r = self.run_manifest('changed', 'HEAD')
        self.assertNotEqual(r.returncode, 0)
        self.assertEqual(r.stdout, '')
        self.assertIn('simulated blob read failure', r.stderr)


class BaseTests(unittest.TestCase):
    """manifest.base(<last release run>, <before>) is where a push's release diffs from: a run dropped while it waited
    (GitHub keeps one waiting run per concurrency group) released nothing, so the next one diffs from what was
    released last, not from its own push."""

    def setUp(self):
        self.old_root = manifest.ROOT
        self.dir = tempfile.mkdtemp()
        manifest.ROOT = self.dir
        self.git('init', '-q', '-b', 'main')

    def tearDown(self):
        manifest.ROOT = self.old_root
        shutil.rmtree(self.dir, ignore_errors=True)

    def git(self, *args):
        return subprocess.run(['git', '-C', self.dir, '-c', 'user.name=test', '-c', 'user.email=test@example.com', *args],
                              capture_output=True, text=True, check=True).stdout.strip()

    def put(self, id, version):
        d = pathlib.Path(self.dir, 'extensions', id)
        d.mkdir(parents=True, exist_ok=True)
        (d / manifest.NEW).write_text('{"id": "%s", "version": "%s"}\n' % (id, version))

    def commit(self, message='change'):
        self.git('add', '-A')
        self.git('commit', '-q', '--allow-empty', '-m', message)
        return self.git('rev-parse', 'HEAD')

    def test_last_release_run_first_then_before(self):
        self.put('alpha', '1.0.0')
        released = self.commit()
        self.put('alpha', '1.0.1')  # a push whose run was dropped while it waited
        dropped = self.commit()
        self.put('beta', '0.1.0')
        self.commit()
        self.assertEqual(manifest.base(released, dropped), released)
        self.assertEqual(manifest.changed(manifest.base(released, dropped)), ['alpha', 'beta'])
        # No release run finished yet, or the commit it names is not behind HEAD: the push's own before.
        self.assertEqual(manifest.base('', dropped), dropped)
        self.assertEqual(manifest.base('f' * 40, dropped), dropped)
        # Nothing usable (the all-zero before of a new branch): "", so CI runs the checks only.
        self.assertEqual(manifest.base('', '0' * 40), '')

    def test_last_released_is_the_newest_index_commit(self):
        self.put('alpha', '1.0.0')
        first = self.commit()
        self.assertEqual(manifest.last_released(), '')
        self.commit('market: index after %s' % first[:7])
        self.put('alpha', '1.0.1')
        self.commit()
        self.assertEqual(manifest.last_released(), first)
        self.assertEqual(manifest.changed(manifest.base(manifest.last_released(), 'HEAD~1')), ['alpha'])

    def test_a_commit_not_behind_head_is_not_a_base(self):
        self.put('alpha', '1.0.0')
        first = self.commit()
        self.git('checkout', '-q', '-b', 'side')
        self.put('alpha', '2.0.0')
        side = self.commit()
        self.git('checkout', '-q', 'main')
        self.assertEqual(manifest.base(side, first), first)


if __name__ == '__main__':
    unittest.main()
