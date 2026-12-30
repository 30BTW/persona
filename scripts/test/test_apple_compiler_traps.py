"""Swift that CI's Xcode 26.0 compiles but another Xcode miscompiles, crashes on or runs into a hang with
(docs/lessons/ios.md, "Minimum compiler"), plus the zero-count bans in BANS (#22564)."""

from __future__ import annotations

from pathlib import Path
import re
import sys
import unittest

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts" / "i18n"))
import apple_comments  # noqa: E402

# Swift 6.4 (Xcode 27.1) crashes in SILGen emitting the Objective-C thunk of a nonisolated async method that takes a
# bridged Foundation struct (URLRequest, URL, Date…) under the project's NonisolatedNonsendingByDefault (#1378). It
# happened in URLSession delegates twice (PushRelay.swift, then LocalProxies.swift); their completion-handler forms
# compile on both compilers. `@MainActor` and `@concurrent` methods compile too.
FUNC_ASYNC = re.compile(r"\bfunc\s+\w+\s*\((?P<params>[^{}]*?)\)\s*async\b")
DELEGATE = re.compile(r"\b(?:willPerformHTTPRedirection|willBeginDelayedRequest)\b")
BRIDGED = re.compile(r":\s*(?:URL|URLRequest|URLComponents|Date|UUID|IndexPath)\b")
SAFE = re.compile(r"@(?:MainActor|concurrent)\b")


# Patterns that are never right, each with why. All are at zero; there is no baseline.
BANS = {
    # Xcode 26.4-26.6 ship Swift 6.3 with the iOS 26 SDK, so a 6.0-6.3 guard is not an SDK check; the iOS 27 SDK is
    # `compiler(>=6.4)`, with the old behaviour under `#else` (#453).
    "compiler-guard-below-6.4": (re.compile(r"#if\s+compiler\s*\(\s*>=\s*6\.[0-3]\b"),
                                 "guard new-SDK symbols with `#if compiler(>=6.4)` and keep the old behaviour in `#else`"),
    # The async forms of UNUserNotificationCenterDelegate's methods are called off the main actor and crash or hang
    # the app on a notification tap; the completion-handler forms with DispatchQueue.main.async work.
    "async-notification-delegate": (re.compile(r"\bfunc\s+userNotificationCenter\s*\([^{}]*?\)\s*async\b"),
                                    "use the completion-handler form of the UNUserNotificationCenterDelegate method"),
    # Toggling the tab bar's visibility changes the safe area and relays out the whole page on the first frame of a
    # finger-following drag; fade it with UIKit alpha instead (docs/apple/ios.md).
    "tab-bar-visibility": (re.compile(r"\.\s*toolbarVisibility\s*\([^()]*\bfor\s*:\s*\.tabBar\b"),
                           "fade the tab bar with UIKit alpha instead of toggling .toolbarVisibility(_, for: .tabBar)"),
    # A system glass button style applied to `Button(configuration)` inside a ButtonStyle recurses until the stack
    # overflows (Styling.swift; `Menu(configuration).buttonStyle(.glass)` in a MenuStyle is fine).
    "glass-in-button-style": (re.compile(r"\bButton\s*\(\s*configuration\s*\)\s*\.\s*buttonStyle\s*\(\s*\.glass"),
                              "never wrap `Button(configuration)` in a system glass style inside a ButtonStyle"),
}


# Apple's iOS 26/27 `HKMedicationConcept.h` omits `API_AVAILABLE(ios(26.0), ...)` on `HKMedicationGeneralForm` and all
# 18 `HK_EXTERN` constants, so referencing them directly emits non-weak `_HKMedicationGeneralForm*` references against
# `HealthKit.framework` and aborts launch on iOS 18 with `DYLD 4 Symbol missing` (#50041). Resolve them with `dlsym`.
HK_MEDICATION_FORMS = (
    "capsule", "cream", "device", "drops", "foam", "gel",
    "inhaler", "injection", "liquid", "lotion", "ointment",
    "patch", "powder", "spray", "suppository", "tablet",
    "topical", "unknown",
)
_HK_FORM_CAMEL = "|".join(f[0].upper() + f[1:] for f in HK_MEDICATION_FORMS)
_HK_FORM_LOWER = "|".join(HK_MEDICATION_FORMS)
HK_MEDICATION_FORM_C_CONST = re.compile(rf"\bHKMedicationGeneralForm(?:{_HK_FORM_CAMEL})\b")
HK_MEDICATION_FORM_MEMBER = re.compile(rf"\bHKMedicationGeneralForm\s*\.\s*(?:{_HK_FORM_LOWER})\b")
HK_MEDICATION_FORM_IMPLICIT_CALL = re.compile(
    rf"(?:\bHealthKitMedicationStore\s*\.\s*form\s*\(|\bgeneralForm\s*[=!]=)\s*\.(?:{_HK_FORM_LOWER})\b"
)
HK_MEDICATION_FORM_DOT_MEMBER = re.compile(rf"(?<!\w)\.(?:{_HK_FORM_LOWER})\b")
HK_MEDICATION_FORM_TYPE = re.compile(r"\bHKMedicationGeneralForm\b")
HK_MEDICATION_FORM_FAST_CHECK = re.compile(r"HKMedicationGeneralForm|HealthKitMedicationStore|generalForm")


def without_comments_and_strings(src: str) -> str:
    """The Swift source with comments and string literal contents blanked out, lines kept."""
    code = without_comments(src)
    out = list(code)
    n = len(code)

    def blank(start: int, end: int) -> None:
        for k in range(start, end):
            if out[k] != "\n":
                out[k] = " "

    def scan_string(start: int) -> int:
        j = start
        while j < n and code[j] == "#":
            j += 1
        hashes = j - start
        multi = code.startswith('"""', j)
        close = ('"""' if multi else '"') + "#" * hashes
        esc = "\\" + "#" * hashes
        k = j + (3 if multi else 1)
        seg_start = k
        while k < n:
            if code.startswith(esc, k):
                m = k + len(esc)
                if m < n and code[m] == "(":
                    blank(seg_start, m + 1)
                    k = scan_code(m + 1, stop=")")
                    seg_start = k
                    continue
                k = m + 1
                continue
            if code.startswith(close, k):
                blank(seg_start, k)
                return k + len(close)
            if not multi and code[k] == "\n":
                blank(seg_start, k)
                return k
            k += 1
        blank(seg_start, k)
        return k

    def scan_code(pos: int, stop: str | None = None) -> int:
        depth = 0
        while pos < n:
            ch = code[pos]
            if ch == '"' or (ch == "#" and re.match(r'#+"', code[pos:pos + 8])):
                pos = scan_string(pos)
                continue
            if stop:
                if ch == "(":
                    depth += 1
                elif ch == ")":
                    if depth == 0:
                        return pos + 1
                    depth -= 1
            pos += 1
        return pos

    scan_code(0)
    return "".join(out)


def unannotated_ios26_hk_symbols(src: str) -> list[int]:
    """Lines that hard-reference an unannotated iOS 26 `HKMedicationGeneralForm` C constant (#50041)."""
    if not HK_MEDICATION_FORM_FAST_CHECK.search(src):
        return []
    code = without_comments_and_strings(src)
    lines: set[int] = set()
    for pat in (HK_MEDICATION_FORM_C_CONST, HK_MEDICATION_FORM_MEMBER, HK_MEDICATION_FORM_IMPLICIT_CALL):
        for m in pat.finditer(code):
            lines.add(code.count("\n", 0, m.start()) + 1)
    # Also catch implicit `.capsule` / `.tablet` / ... inside a declaration or block typed with `HKMedicationGeneralForm`.
    n = len(code)
    for m in HK_MEDICATION_FORM_TYPE.finditer(code):
        pos = m.end()
        # Advance past enclosing type annotation / parameter list (e.g. `[(HKMedicationGeneralForm, String)]` or
        # `(_ form: HKMedicationGeneralForm) -> String?`) to find an initializer `=` or block `{`.
        sig_end = pos
        while sig_end < n and code[sig_end] not in "={\n;":
            sig_end += 1
        if sig_end >= n or code[sig_end] in "\n;":
            continue
        start = sig_end
        if code[start] == "=":
            # Scan initializer: if it opens `[`/`{`/`(`, scan to the matching close; else scan to end of line / `;`.
            k = start + 1
            while k < n and code[k] in " \t":
                k += 1
            if k < n and code[k] in "[{(":
                pos, depth = k, 0
                while pos < n:
                    if code[pos] in "[{(":
                        depth += 1
                    elif code[pos] in "]})":
                        depth -= 1
                        if depth == 0:
                            pos += 1
                            break
                    pos += 1
            else:
                pos = k
                while pos < n and code[pos] not in "\n;":
                    pos += 1
        else:
            # Block `{ ... }` belonging to a function / computed property taking or returning `HKMedicationGeneralForm`.
            pos, depth = start, 0
            while pos < n:
                if code[pos] == "{":
                    depth += 1
                elif code[pos] == "}":
                    depth -= 1
                    if depth == 0:
                        pos += 1
                        break
                pos += 1
        segment = code[start:pos]
        for dm in HK_MEDICATION_FORM_DOT_MEMBER.finditer(segment):
            lines.add(code.count("\n", 0, start + dm.start()) + 1)
    return sorted(lines)


def banned(src: str) -> list[tuple[str, int]]:
    """(ban, line) for each banned pattern in one Swift file, comments ignored."""
    code = without_comments(src)
    return sorted(((name, code.count("\n", 0, m.start()) + 1)
                   for name, (pattern, _) in BANS.items() for m in pattern.finditer(code)), key=lambda x: (x[1], x[0]))


def without_comments(src: str) -> str:
    """The source with its comments blanked out, lines kept."""
    out = list(src)
    for start, end in apple_comments.c_comments(src):
        for i in range(start, end):
            if out[i] != "\n":
                out[i] = " "
    return "".join(out)


def traps(src: str) -> list[int]:
    """The lines where a function Xcode 27.1 cannot compile starts."""
    code = without_comments(src)
    found = []
    for m in FUNC_ASYNC.finditer(code):
        # Its attributes and modifiers: back to where the declaration before it ended.
        head = code[max(code.rfind(c, 0, m.start()) for c in "{};") + 1:m.start()]
        if SAFE.search(head):
            continue
        params = m.group("params")
        if DELEGATE.search(params) or ("@objc" in head and BRIDGED.search(params)):
            found.append(code.count("\n", 0, m.start()) + 1)
    return found


class AppleCompilerTrapTests(unittest.TestCase):
    def test_none_in_the_apple_sources(self):
        found = [
            f"{Path(path).relative_to(ROOT).as_posix()}:{line}"
            for path in apple_comments.sources() if path.endswith(".swift")
            for line in traps(Path(path).read_text(errors="replace"))
        ]
        self.assertEqual(found, [], "Xcode 27.1 crashes compiling these (#1378): use the completion-handler form")

    def test_no_banned_patterns(self):
        found = [
            f"{Path(path).relative_to(ROOT).as_posix()}:{line} {name}: {BANS[name][1]}"
            for path in apple_comments.sources() if path.endswith(".swift")
            and "Tests" not in Path(path).relative_to(ROOT).parts[1]
            for name, line in banned(Path(path).read_text(errors="replace"))
        ]
        self.assertEqual(found, [])

    def test_no_unannotated_ios26_hk_symbols(self):
        found = [
            f"{Path(path).relative_to(ROOT).as_posix()}:{line}"
            for path in apple_comments.sources() if path.endswith(".swift")
            for line in unannotated_ios26_hk_symbols(Path(path).read_text(errors="replace"))
        ]
        self.assertEqual(
            found, [],
            "HKMedicationGeneralForm constants lack API_AVAILABLE(ios(26.0)) in Apple's SDK headers and emit non-weak "
            "symbols that abort launch on iOS 18 (#50041); resolve them at runtime with dlsym instead",
        )

    def test_unannotated_ios26_hk_symbols(self):
        self.assertEqual(unannotated_ios26_hk_symbols("let f = HKMedicationGeneralFormCapsule"), [1])
        self.assertEqual(unannotated_ios26_hk_symbols("let f = HKMedicationGeneralForm.capsule"), [1])
        self.assertEqual(unannotated_ios26_hk_symbols("HealthKitMedicationStore.form(.tablet)"), [1])
        self.assertEqual(unannotated_ios26_hk_symbols("if concept.generalForm == .unknown {}"), [1])
        self.assertEqual(
            unannotated_ios26_hk_symbols(
                'private static let forms: [(HKMedicationGeneralForm, String)] = [\n'
                '    (.capsule, "capsule"), (.tablet, "tablet"),\n'
                ']'
            ),
            [2],
        )
        self.assertEqual(
            unannotated_ios26_hk_symbols(
                'static func form(_ form: HKMedicationGeneralForm) -> String? {\n'
                '    switch form { case .injection: "injection"; default: nil }\n'
                '}'
            ),
            [2],
        )
        # Runtime dlsym string names, comments, rawValue init, and unrelated SwiftUI `.capsule` shapes are allowed.
        self.assertEqual(
            unannotated_ios26_hk_symbols(
                '// HKMedicationGeneralFormCapsule\n'
                'let sym = "HKMedicationGeneralFormCapsule"\n'
                'let f = HKMedicationGeneralForm(rawValue: sym)\n'
                'Text("hi").clipShape(.capsule)\n'
            ),
            [],
        )

    def test_bans(self):
        self.assertEqual(banned("#if compiler(>=6.3)\nx\n#endif"), [("compiler-guard-below-6.4", 1)])
        self.assertEqual(banned("#if compiler(>=6.4)\nx\n#else\ny\n#endif\n// #if compiler(>=6.2)"), [])
        self.assertEqual(banned("nonisolated func userNotificationCenter(_ c: UNUserNotificationCenter,\n"
                                "    didReceive r: UNNotificationResponse) async {}"), [("async-notification-delegate", 1)])
        self.assertEqual(banned("nonisolated func userNotificationCenter(_ c: UNUserNotificationCenter, didReceive r: "
                                "UNNotificationResponse, withCompletionHandler done: @escaping () -> Void) {}"), [])
        self.assertEqual(banned(".toolbarVisibility(hidden ? .hidden : .visible, for: .tabBar)"), [("tab-bar-visibility", 1)])
        self.assertEqual(banned(".toolbar(picked == nil ? .automatic : .hidden, for: .tabBar)"), [])
        self.assertEqual(banned(".toolbarVisibility(.hidden, for: .navigationBar)"), [])
        self.assertEqual(banned("Button(configuration).buttonStyle(.glass)"), [("glass-in-button-style", 1)])
        self.assertEqual(banned("Button(configuration)\n    .buttonStyle(.glassProminent)"), [("glass-in-button-style", 1)])
        self.assertEqual(banned("Menu(configuration).buttonStyle(.glass)"), [])

    def test_what_is_found_and_what_is_not(self):
        redirect = "willPerformHTTPRedirection response: HTTPURLResponse, newRequest request: URLRequest"
        self.assertEqual(traps(f"/* a\nblock */\nfunc urlSession(_ s: URLSession, task: URLSessionTask, {redirect}) async -> URLRequest? {{ nil }}"), [3])
        self.assertEqual(traps("func urlSession(_ s: URLSession, task: URLSessionTask,\n    willBeginDelayedRequest request: URLRequest) async -> (URLSession.DelayedRequestDisposition, URLRequest?) { (.continueLoading, nil) }"), [1])
        self.assertEqual(traps("@objc func open(_ url: URL) async {}"), [1])
        # The completion-handler form, a comment that names the method, and the isolations that compile.
        self.assertEqual(traps(f"func urlSession(_ s: URLSession, task: URLSessionTask, {redirect},\n    completionHandler: @escaping @Sendable (URLRequest?) -> Void) {{ completionHandler(nil) }}"), [])
        self.assertEqual(traps("// willPerformHTTPRedirection: see below\nfunc load(_ id: String) async {}"), [])
        self.assertEqual(traps(f"@MainActor func download(_ d: WKDownload, {redirect}) async -> WKDownload.RedirectPolicy {{ .allow }}"), [])
        self.assertEqual(traps(f"@concurrent func urlSession(_ s: URLSession, task: URLSessionTask, {redirect}) async -> URLRequest? {{ nil }}"), [])
        self.assertEqual(traps("@objc func open(_ name: String) async {}"), [])


if __name__ == "__main__":
    unittest.main()
