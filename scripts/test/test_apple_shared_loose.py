#!/usr/bin/env python3
"""Code that moved out of the Apple host into a Swift package does not flow back (#7891, #7895, #49263, #49264).

Each group of files that moves adds its names here: the file may not reappear in its original directory,
and no Swift file in the app or extensions may define the moved types again.

  python3 scripts/test/test_apple_shared_loose.py
"""
from pathlib import Path
import re
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_apple_module_refs import blank  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
APPLE = ROOT / "apple"

# (package, target) -> (original directory, files and directories that left it, types the target now owns)
MOVED = {
    ("PersonaAppCore", "PersonaAppCore"): (
        "Persona/App",
        ["CoalescedRefresh.swift", "HintWindow.swift"],
        [],
        ["CoalescedRefresh", "HintWindow"],
    ),
    ("PersonaClientInfo", "PersonaClientInfo"): (
        "Shared",
        ["AppVersion.swift", "RequestClientMetadata.swift"],
        [],
        ["AppVersion", "RequestClientMetadata"],
    ),
    ("PersonaSettings", "PersonaSettings"): (
        "Persona/Views/Settings",
        ["ExtensionFieldValues.swift"],
        [],
        ["ExtensionFieldValues"],
    ),
    ("PersonaWire", "PersonaWire"): (
        "Shared",
        ["JSONValue.swift", "AppClock.swift", "AssistantCardText.swift", "AssistantViewBlocks.swift", "BrowserCookies.swift", "ChatUserInputIndex.swift", "CloudflareAccess.swift", "ExtensionOperation.swift", "RetryIDs.swift", "SecretReference.swift", "TaskBrief.swift", "TextMemo.swift", "UsageWindows.swift", "TokenUsage.swift", "ModelID.swift", "Closeout.swift", "ExtensionAuthState.swift", "HubTransport.swift", "Keychain.swift", "MachineMetrics.swift", "StateCache.swift", "HubFanOut.swift"],
        ["Generated"],
        ["JSONValue", "JSON", "AppClock", "AssistantCardText", "AssistantViewBlocks", "BrowserCookie", "BrowserCookies", "BrowserCookieSite", "BrowserSiteList", "ChatUserInputIndex", "CloudflareAccess", "CloudflareAccessError", "CookieFile", "CookieFileSite", "ExtensionOperation", "ExtensionOperationStep", "HubAccess", "HubRedirects", "MachineUsageSeries", "MemoScope", "ModelID", "RetryIDs", "SecretReference", "TaskBrief", "TextMemo", "TokenFormat", "UsageAccount", "UsageCard", "UsageKind", "UsagePoint", "UsageRange", "UsageShare", "UsageTokens", "UsageWindow", "UsageWindows", "ClaimState", "Closeout", "Debouncer", "ExtensionAuth", "HubFanOut", "HubTransport", "InAppTunnelRoute", "Keychain", "KeychainAccess", "LocalProxyRoute", "MachineMetrics", "MachineSystem", "MetricAlert", "MetricFormat", "MetricLevel", "MetricPoint", "MetricRange", "MetricSample", "OSFamily", "SSHRoute", "StateCache", "Throttle", "WorkArtifact"],
    ),
    ("PersonaWire", "PersonaExtensionWire"): (
        "Shared",
        ["ExtensionActionValues.swift", "ExtensionStreamJSON.swift"],
        [],
        ["ExtensionActionInputError", "ExtensionActionValues", "ExtensionStreamSchema"],
    ),
}


def swift_files():
    for f in APPLE.rglob("*.swift"):
        parts = f.relative_to(APPLE).parts
        if parts[0] != "Packages" and "build" not in parts:  # other packages are separate modules
            yield f


class MovedCodeStaysMoved(unittest.TestCase):
    def test_packages_own_the_moved_files(self):
        for (package, target), (_, files, _, _) in MOVED.items():
            sources = APPLE / 'Packages' / package / 'Sources' / target
            for name in files:
                self.assertTrue((sources / name).is_file(), f"{package}/{target} is missing {name}")

    def test_files_do_not_reappear_in_the_host(self):
        for (_, target), (origin, files, dirs, _) in MOVED.items():
            for name in files + dirs:
                self.assertFalse((APPLE / origin / name).exists(), f"{name} lives in {target}")

    def test_settings_field_values_are_standalone(self):
        host = APPLE / 'Persona/Views/Settings'
        package = APPLE / 'Packages/PersonaSettings'
        self.assertFalse((host / 'ExtensionFieldValues.swift').exists())
        self.assertFalse((APPLE / 'PersonaTests/ExtensionFieldValuesTests.swift').exists())
        tests = package / 'Tests/PersonaSettingsTests/ExtensionFieldValuesTests.swift'
        for path in (tests, host / 'ExtensionFields.swift', host / 'ExtensionViewControlling.swift'):
            self.assertIn('import PersonaSettings', path.read_text().splitlines(), path)

        # No app, UI or sibling package dependency. The host supplies the clock and the page's zone.
        self.assertNotRegex(blank((package / 'Package.swift').read_text()), r'\.package\s*\(')
        sources = [blank(path.read_text()) for path in (package / 'Sources').rglob('*.swift')]
        imports = {module for code in sources for module in re.findall(r'\bimport\s+(\w+)', code)}
        self.assertEqual(imports, {'Foundation'})
        for code in sources:
            self.assertNotRegex(code, r'\.(?:current|autoupdatingCurrent|now)\b|\bDate\(\)')

    def test_types_are_not_defined_again(self):
        owners = {t: target for (_, target), (_, _, _, types) in MOVED.items() for t in types}
        names = '|'.join(map(re.escape, owners))
        declaration = re.compile(rf"^\s*(?:@?\w+\s+)*(?:enum|struct|class|actor)\s+({names})\b", re.M)
        for f in swift_files():
            text = f.read_text(encoding="utf-8")
            for t in declaration.findall(text):
                self.fail(f"{f.relative_to(ROOT).as_posix()} defines {t}, which {owners[t]} owns")

    def test_only_the_pure_refresh_suite_moved_to_the_package(self):
        host = APPLE / 'PersonaTests'
        package = APPLE / 'Packages/PersonaAppCore/Tests/PersonaAppCoreTests'
        self.assertFalse((host / 'CoalescedRefreshTests.swift').exists())
        pure = (package / 'CoalescedRefreshTests.swift').read_text()
        self.assertIn('import PersonaAppCore\n', pure)
        self.assertIn('struct CoalescedRefreshTests', pure)
        self.assertNotRegex(pure, r'\bimport\s+Persona\b')
        # Other hosted suites still call the bounded drain that used to live in the pure test file.
        self.assertIn('func waitForRefreshTest(', (host / 'RefreshTestSupport.swift').read_text())
        for suite in ('SessionRefreshTests', 'SessionHintsInSightTests'):
            text = (host / f'{suite}.swift').read_text()
            self.assertIn('@testable import Persona\n', text)
            self.assertIn('import PersonaAppCore\n', text)
            self.assertIn('SessionListModel<', text)


if __name__ == "__main__":
    unittest.main()
