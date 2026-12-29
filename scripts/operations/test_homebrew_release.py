"""Exercise stable tap updates without GitHub, Homebrew or real downloads."""
import hashlib
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import homebrew_release as brew


class HomebrewReleaseTests(unittest.TestCase):
    def setUp(self):
        workspace = tempfile.TemporaryDirectory()
        self.addCleanup(workspace.cleanup)
        self.root = Path(workspace.name)
        self.cask = self.root / "Casks/persona.rb"
        self.formula = self.root / "Formula/personad.rb"
        self.cask.parent.mkdir()
        self.formula.parent.mkdir()
        self.tag = "v0.10.0"
        self.image = "Persona-0.10.0-mac-universal.dmg"
        self.assets = []
        self.release = {"tagName": self.tag, "isDraft": False, "isPrerelease": False, "assets": self.assets}
        self.digests = {}
        for name in ("personad-darwin-arm64.gz", "personad-darwin-amd64.gz", self.image):
            data = name.encode()
            (self.root / name).write_bytes(data)
            self.digests[name] = hashlib.sha256(data).hexdigest()
            self.assets.append({"name": name, "url": f"{brew.DOWNLOAD}{self.tag}/{name}",
                                "digest": "sha256:" + self.digests[name]})
        old = "0" * 64
        self.cask.write_text('cask "persona" do\n  version "0.9.0"\n'
                             f'  sha256 "{old}"\n\n  url "{brew.DOWNLOAD}'
                             'v#{version}/Persona-#{version}-mac-universal.dmg"\nend\n')
        self.formula.write_text("".join(
            f'    url "{brew.DOWNLOAD}v0.9.0/personad-darwin-{arch}.gz"\n    sha256 "{old}"\n'
            for arch in ("amd64", "arm64")))

    def prepare(self):
        brew.prepare(self.root, self.tag, self.release, self.root)

    def assert_rejected(self):
        before = self.cask.read_bytes(), self.formula.read_bytes()
        with self.assertRaises(ValueError):
            self.prepare()
        self.assertEqual(before, (self.cask.read_bytes(), self.formula.read_bytes()))

    def test_update_keeps_the_hash_next_to_its_url_and_is_idempotent(self):
        self.prepare()
        self.assertIn(f'version "0.10.0"\n  sha256 "{self.digests[self.image]}"', self.cask.read_text())
        for name in brew.CLI:
            self.assertIn(f'{self.tag}/{name}"\n    sha256 "{self.digests[name]}"', self.formula.read_text())
        with patch.object(Path, "write_text", side_effect=AssertionError("unexpected rewrite")):
            self.prepare()

    def test_wrong_release_or_channel(self):
        for key, value in (("tagName", "v0.9.0"), ("isDraft", True), ("isPrerelease", True)):
            with self.subTest(key=key), patch.dict(self.release, {key: value}):
                self.assert_rejected()
        self.tag = self.release["tagName"] = "v0.10.0-beta.1"
        self.assert_rejected()

    def test_missing_duplicate_or_substituted_asset(self):
        for assets in (self.assets[:-1], self.assets * 2, None):
            with patch.dict(self.release, {"assets": assets}):
                self.assert_rejected()
        with patch.dict(self.assets[0], {"url": "https://example.com/other.gz"}):
            self.assert_rejected()
        (self.root / self.image).write_bytes(b"truncated")
        self.assert_rejected()

    def test_changed_recipe_cannot_leave_a_half_updated_tap(self):
        self.formula.write_text(self.formula.read_text().replace("amd64", "other"))
        self.assert_rejected()

    def test_reject_downgrade_or_changed_same_version_hash(self):
        original = self.cask.read_text()
        for version in ("0.10.0", "0.11.0"):
            with self.subTest(version=version):
                self.cask.write_text(original.replace("0.9.0", version))
                self.assert_rejected()

    def test_commented_out_url_does_not_authorize_a_new_download_source(self):
        self.cask.write_text(self.cask.read_text().replace(
            '  url "', '  url "https://example.com/unrelated.dmg"\n  # url "'))
        self.assert_rejected()

    def test_command_only_downloads_the_three_pinned_assets(self):
        def download(command, **kwargs):
            destination = Path(command[command.index("--dir") + 1])
            names = [command[i + 1] for i, arg in enumerate(command) if arg == "--pattern"]
            self.assertCountEqual(names, self.digests)
            for name in names:
                (destination / name).write_bytes((self.root / name).read_bytes())

        with patch.object(sys, "argv", ["homebrew_release.py", self.tag, str(self.root)]), \
                patch.object(brew.subprocess, "check_output", return_value=json.dumps(self.release)), \
                patch.object(brew.subprocess, "run", side_effect=download) as run:
            brew.main()
        self.assertEqual(run.call_count, 1)
        self.assertIn(self.tag, self.formula.read_text())


if __name__ == "__main__":
    unittest.main()
