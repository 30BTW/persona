"""The local installer stages a complete app before replacing an existing bundle."""
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location("install_mac_link", Path(__file__).resolve().parents[1] / "app/install_mac_link.py")
installer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(installer)


spec = importlib.util.spec_from_file_location("macsign", Path(__file__).resolve().parents[2] / "server/internal/update/macsign.py")
macsign = importlib.util.module_from_spec(spec)
spec.loader.exec_module(macsign)


class MacBuildSigningTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def test_local_mac_build_keeps_the_installed_certificate_and_identifier(self):
        installed, staged = self.root / "persona-hub", self.root / "candidate"
        installed.write_text("old")
        staged.write_text("new")
        old_id, other_id = "A" * 40, "B" * 40
        requirement = 'identifier "local.hub" and certificate leaf = H"' + old_id + '"'
        calls = []

        def run(args, **kwargs):
            calls.append(args)
            if "-d" in args:
                return subprocess.CompletedProcess(args, 0, "", "Identifier=local.hub\ndesignated => " + requirement)
            return subprocess.CompletedProcess(args, int(other_id in " ".join(args)), "", "")

        with patch.object(macsign.subprocess, "run", side_effect=run), patch.object(
            macsign.subprocess, "check_output", return_value=f'  1) {other_id} "Other"\n  2) {old_id} "Local"\n'
        ), patch.dict(os.environ, {"PERSONA_LINK_SIGNING_IDENTITY": ""}):
            macsign.sign_binary(staged, installed, self.root, "persona-hub")
        self.assertIn(["/usr/bin/codesign", "--force", "--sign", old_id, "--identifier", "local.hub",
                       "--timestamp=none", str(staged)], calls)
        self.assertEqual(calls[-1][-3:], ["-R", "=" + requirement, str(staged)])
        self.assertEqual(installed.read_text(), "old")

    def test_local_mac_build_does_not_downgrade_when_the_installed_key_is_missing(self):
        installed = self.root / "personad"
        installed.write_text("old")
        requirement = 'Identifier=local.hub\ndesignated => identifier "local.hub" and anchor trusted'
        with patch.object(macsign.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "", requirement)), \
             patch.object(macsign.subprocess, "check_output", return_value="0 valid identities found"), \
             patch.dict(os.environ, {"PERSONA_LINK_SIGNING_IDENTITY": ""}):
            with self.assertRaisesRegex(ValueError, "signing identity is unavailable"):
                macsign.sign_binary(self.root / "new", installed, self.root, "personad")
        self.assertEqual(installed.read_text(), "old")


    def test_keychain_flag_and_post_sign_cdhash_rejection(self):
        staged = self.root / "candidate"
        staged.write_text("new")
        kc = self.root / "signing.keychain-db"
        kc.write_text("kc")
        cert_id = "c" * 40
        calls = []

        def run(args, **kwargs):
            calls.append(args)
            if "-d" in args:
                return subprocess.CompletedProcess(args, 0, "", '# designated => cdhash H"deadbeef"\nSignature=adhoc\n')
            return subprocess.CompletedProcess(args, 0, "", "")

        with patch.object(macsign.subprocess, "run", side_effect=run), patch.dict(
            os.environ, {"PERSONA_LINK_SIGNING_IDENTITY": cert_id, "PERSONA_SIGNING_KEYCHAIN": str(kc)}
        ):
            with self.assertRaisesRegex(ValueError, "certificate-backed designated requirement"):
                macsign.sign_binary(staged, self.root / "missing", self.root, "personad")
        self.assertIn(
            ["/usr/bin/codesign", "--force", "--sign", cert_id.upper(), "--keychain", str(kc.resolve()),
             "--identifier", "com.nwverse.personad", "--timestamp=none", str(staged)],
            calls,
        )

    def test_rejects_symlink_or_missing_signing_keychain(self):
        real_kc = self.root / "real.keychain-db"
        real_kc.write_text("kc")
        link_kc = self.root / "link.keychain-db"
        link_kc.symlink_to(real_kc)
        for bad in ("-flag", str(self.root / "missing.keychain-db"), str(link_kc)):
            with self.subTest(bad=bad), patch.dict(os.environ, {"PERSONA_SIGNING_KEYCHAIN": bad}):
                with self.assertRaises(ValueError):
                    macsign.signing_keychain()

    def test_skip_if_signed_is_idempotent_when_requirement_already_met(self):
        staged = self.root / "candidate"
        staged.write_text("signed")
        cert_id = "D" * 40
        dr = f'identifier "com.nwverse.personad" and certificate leaf = H"{cert_id.lower()}"'
        calls = []

        def run(args, **kwargs):
            calls.append(args)
            if "-d" in args:
                return subprocess.CompletedProcess(args, 0, "", f"Identifier=com.nwverse.personad\ndesignated => {dr}\n")
            return subprocess.CompletedProcess(args, 0, "", "")

        with patch.object(macsign.subprocess, "run", side_effect=run), patch.dict(
            os.environ, {"PERSONA_LINK_SIGNING_IDENTITY": cert_id, "PERSONA_SIGNING_KEYCHAIN": ""}
        ):
            macsign.sign_binary(staged, self.root / "missing", self.root, "personad", skip_if_signed=True)
        self.assertFalse(any("--sign" in c for c in calls), calls)

    def test_companion_falls_back_to_hub_installed_certificate(self):
        hub_installed = self.root / "personad"
        hub_installed.write_text("old-hub")
        staged_node = self.root / "persona-node"
        staged_node.write_text("new-node")
        hub_id, other_id = "E" * 40, "F" * 40
        hub_dr = f'identifier "com.nwverse.personad" and certificate leaf = H"{hub_id.lower()}"'
        node_dr = f'identifier "com.nwverse.persona-node" and certificate leaf = H"{hub_id.lower()}"'
        calls = []

        def run(args, **kwargs):
            calls.append(args)
            if "-d" in args and str(hub_installed) in args:
                return subprocess.CompletedProcess(args, 0, "", f"Identifier=com.nwverse.personad\ndesignated => {hub_dr}\n")
            if "-d" in args and str(staged_node) in args:
                return subprocess.CompletedProcess(args, 0, "", f"Identifier=com.nwverse.persona-node\ndesignated => {node_dr}\n")
            return subprocess.CompletedProcess(args, int(other_id in " ".join(args)), "", "")

        with patch.object(macsign.subprocess, "run", side_effect=run), patch.object(
            macsign.subprocess, "check_output", return_value=f'  1) {other_id} "Other"\n  2) {hub_id} "Persona"\n'
        ), patch.dict(os.environ, {"PERSONA_LINK_SIGNING_IDENTITY": "", "PERSONA_SIGNING_KEYCHAIN": ""}):
            macsign.sign_binary(staged_node, self.root / "missing-node", self.root, "persona-node",
                                fallback_installed=hub_installed)
        self.assertIn(
            ["/usr/bin/codesign", "--force", "--sign", hub_id, "--identifier", "com.nwverse.persona-node",
             "--timestamp=none", str(staged_node)],
            calls,
        )

    def test_adhoc_opt_out_rejected_when_fallback_hub_is_certified(self):
        hub_installed = self.root / "personad"
        hub_installed.write_text("old-hub")
        hub_dr = 'identifier "com.nwverse.personad" and certificate leaf = H"' + "a" * 40 + '"'
        with patch.object(macsign.subprocess, "run",
                          return_value=subprocess.CompletedProcess([], 0, "", f"Identifier=com.nwverse.personad\ndesignated => {hub_dr}\n")), \
             patch.dict(os.environ, {"PERSONA_LINK_SIGNING_IDENTITY": "-", "PERSONA_SIGNING_KEYCHAIN": ""}):
            with self.assertRaisesRegex(ValueError, "certificate is required"):
                macsign.sign_binary(self.root / "new-node", self.root / "missing-node", self.root, "persona-node",
                                    fallback_installed=hub_installed)

    def test_ssh_keychain_error_reports_actionable_hint(self):
        staged = self.root / "candidate"
        staged.write_text("new")
        with patch.object(macsign.subprocess, "run",
                          return_value=subprocess.CompletedProcess([], 1, "", "errSecInternalComponent")), \
             patch.dict(os.environ, {"PERSONA_LINK_SIGNING_IDENTITY": "A" * 40, "PERSONA_SIGNING_KEYCHAIN": ""}):
            with self.assertRaisesRegex(RuntimeError, "PERSONA_SIGNING_KEYCHAIN"):
                macsign.sign_binary(staged, self.root / "missing", self.root, "personad")


    def test_webdev_signs_all_darwin_targets_with_hub_fallback(self):
        source = (Path(__file__).resolve().parents[2] / "server/internal/update/webdev.py").read_text(encoding="utf-8")
        self.assertIn('if sys.platform == "darwin" and goos == "darwin":', source)
        self.assertNotIn('if sys.platform == "darwin" and platform == request["platform"] and goos == "darwin":', source)
        self.assertIn('"--fallback", str(hub)', source)


class MacLinkInstallTests(unittest.TestCase):
    def check_update(self, reject):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source, installed = root / "Built.app", root / "Installed.app"
            for bundle, version in ((source, "new"), (installed, "old")):
                bundle.mkdir()
                (bundle / "version").write_text(version)
                for path in installer.COMPONENTS[1:]:
                    (bundle / path).parent.mkdir(parents=True, exist_ok=True)
                    (bundle / path).touch()
            requirements = []

            def run(argv, **kwargs):
                if argv[0] == "ditto":
                    shutil.copytree(argv[1], argv[2])
                elif "-d" in argv:
                    return subprocess.CompletedProcess(argv, 0, 'designated => identifier "local.app" and anchor trusted', "")
                elif "-R" in argv:
                    self.assertEqual((installed / "version").read_text(), "old")
                    requirements.append(argv[-1].name)
                    if reject and argv[-1].name == "Persona Screen.app":
                        raise subprocess.CalledProcessError(1, argv)
                return subprocess.CompletedProcess(argv, 0)
            with patch.object(installer.subprocess, "run", side_effect=run):
                if reject:
                    with self.assertRaises(subprocess.CalledProcessError):
                        installer.install(source, installed)
                    self.assertEqual((installed / "version").read_text(), "old")
                else:
                    installer.install(source, installed)
                    self.assertEqual(len(requirements), len(installer.COMPONENTS))
                    self.assertEqual((installed / "version").read_text(), "new")
            self.assertEqual(sorted(p.name for p in root.iterdir()), ["Built.app", "Installed.app"])

    @unittest.skipUnless(sys.platform == "darwin", "uses the macOS directory exchange")
    def test_exchanges_the_complete_bundle(self):
        self.check_update(False)

    def test_keeps_the_existing_bundle_when_a_helper_fails_verification(self):
        self.check_update(True)


if __name__ == "__main__":
    unittest.main()
