"""Declared-and-referenced liveness evidence for non-JSX binding anchors.

The TypeScript web-host guard credits JSX and DOM surfaces through
``web_ast.mjs``. A few managed bindings are plain handler/resolver functions
that never build a surface -- the linktray panel action runner and the
browser-extension hotkey resolver. For those, a slot binding is live only when
the same file declares the symbol and references it outside that declaration.

This is intentionally lexical and dependency-free: it reuses the CI lexer that
drops comments and keeps string literals as one quoted token, so the scripts
lane can run it without installing TypeScript. ``test_web_host_guard`` reuses
:func:`binding_anchor_is_live` for the whole-catalog assertion and keeps
declared JSX components on the strict surface path.
"""
from __future__ import annotations

import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ui_governance.lexical import tokens  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
PANEL_JS = ROOT / "server" / "internal" / "linktray" / "web" / "panel.js"
HOTKEYS_JS = ROOT / "browser-extension" / "lib" / "hotkeys.js"


def _declaration_indexes(words, name):
    """Token indexes that bind ``name`` via a function or plain variable declaration."""
    indexes = set()
    for i, word in enumerate(words):
        if word == "function":
            j = i + 1
            if j < len(words) and words[j] == "*":  # function* name
                j += 1
            if j < len(words) and words[j] == name:
                indexes.add(j)
        elif word in ("const", "let", "var") and i + 1 < len(words) and words[i + 1] == name:
            indexes.add(i + 1)
    return indexes


def binding_anchor_is_live(source, name):
    """Return whether ``name`` is declared in ``source`` and used outside it.

    Comments are removed by the lexer and string literals stay a single quoted
    token, so a mention in prose or a string cannot be a reference. A member
    access such as ``obj.run`` is one lexeme and never matches the bare ``run``
    binding. A declaration by itself is dead and returns false.
    """
    words = [match.group() for match in tokens(source)]
    declared = _declaration_indexes(words, name)
    if not declared:
        return False
    return any(index not in declared and word == name for index, word in enumerate(words))


class RealBindingAnchorsTests(unittest.TestCase):
    """The two production owners behind the masked whole-catalog failures."""

    def test_linktray_panel_render_and_run_are_live_anchors(self):
        source = PANEL_JS.read_text(encoding="utf-8")
        for name in ("render", "run"):
            with self.subTest(name=name):
                self.assertTrue(binding_anchor_is_live(source, name),
                                f"{PANEL_JS.relative_to(ROOT)}::{name} must be declared and referenced")

    def test_hotkey_resolver_is_declared_and_exported(self):
        source = HOTKEYS_JS.read_text(encoding="utf-8")
        self.assertTrue(binding_anchor_is_live(source, "resolveHotkeyAction"),
                        "hotkeys.js::resolveHotkeyAction must be declared and referenced by the export")


class BindingAnchorMutationTests(unittest.TestCase):
    """Renaming or dropping the reference must make the registered name dead."""

    def test_renamed_declaration_with_call_sites_fails(self):
        panel = PANEL_JS.read_text(encoding="utf-8")
        renamed_declaration = panel.replace("function run(a)", "function runAction(a)", 1)
        self.assertFalse(binding_anchor_is_live(renamed_declaration, "run"))

    def test_consistent_rename_leaves_registered_name_absent(self):
        panel = PANEL_JS.read_text(encoding="utf-8")
        renamed = panel.replace("run", "runAction")
        self.assertFalse(binding_anchor_is_live(renamed, "run"))
        # The renamed symbol is itself live, proving the predicate tracks the name.
        self.assertTrue(binding_anchor_is_live(renamed, "runAction"))

    def test_declaration_without_call_reference_fails(self):
        panel = PANEL_JS.read_text(encoding="utf-8")
        without_calls = panel.replace("() => run(a)", "() => sendAction(a)")
        self.assertNotIn("() => run(a)", without_calls)
        self.assertFalse(binding_anchor_is_live(without_calls, "run"))

    def test_hotkey_rename_and_removed_export_fail(self):
        hotkeys = HOTKEYS_JS.read_text(encoding="utf-8")
        renamed = hotkeys.replace("resolveHotkeyAction", "resolveHotkeyActionV2")
        self.assertFalse(binding_anchor_is_live(renamed, "resolveHotkeyAction"))
        without_export = hotkeys.replace("commandBindings, resolveHotkeyAction,", "commandBindings,")
        self.assertNotIn("resolveHotkeyAction,", without_export)
        self.assertFalse(binding_anchor_is_live(without_export, "resolveHotkeyAction"))


class BindingAnchorPredicateTests(unittest.TestCase):
    def test_function_and_const_anchors(self):
        self.assertTrue(binding_anchor_is_live("function handler(event) { return event }\nhandler(event);",
                                              "handler"))
        self.assertTrue(binding_anchor_is_live("const resolve = (value) => value;\nresolve(1);", "resolve"))

    def test_declaration_alone_is_dead(self):
        self.assertFalse(binding_anchor_is_live("function handler(event) {}\n", "handler"))
        self.assertFalse(binding_anchor_is_live("const handler = () => {};\n", "handler"))

    def test_comment_and_string_mentions_do_not_count(self):
        self.assertFalse(binding_anchor_is_live("// handler is documented here\n", "handler"))
        source = 'function handler() {}\nconst label = "handler";\n'
        self.assertFalse(binding_anchor_is_live(source, "handler"))

    def test_member_access_does_not_reference_the_bare_binding(self):
        source = "const run = () => {};\nbutton.onClick = () => actions.run();\n"
        self.assertFalse(binding_anchor_is_live(source, "run"))


if __name__ == "__main__":
    unittest.main()
