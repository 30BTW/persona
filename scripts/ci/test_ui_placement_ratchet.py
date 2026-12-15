"""Cross-client parity, migrated-host and legacy-default guards for issue #28869."""
from contextlib import redirect_stderr, redirect_stdout
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import changed_ratchets
import ui_placement_parity as parity
import ui_placement_ratchet as ratchet
from ui_governance import policy

ROOT = Path(__file__).resolve().parents[2]
HOST = "web/src/views/ConversationActions.tsx"
PUBLISHER = "server/internal/extmgr/builtin_ui.go"
MANIFEST = "integrations/example/persona-extension.json"
CACHE_MONITOR = "server/extensions/cache-monitor/manifest.json"
CATALOG = parity.CATALOG
FROZEN = "spec/ui-governance/legacy_exemptions.json"
CLASSIFICATION = "schema/module-classification.txt"
TOGGLE = "web/src/views/chat/ChatWidthToggle.tsx"
CONTROL = '''export function Actions() {
  const count = 1;
  return <>
    {/* ui-placement-ok: host-owned */}
    <IconButton label="Back" onClick={goBack} />
  </>;
}'''


def catalog_sources(root):
    return {path: ratchet.source_without_comments((root / path).read_text(encoding="utf-8"))
            for path in ratchet.parity_paths(root) if path.startswith(CATALOG)}


class RawActionsTests(unittest.TestCase):
    def test_conditional_status_navigation_is_local_but_other_actions_still_count(self):
        banner = '''function TaskCoveredByBanner({ onOpen }) {
          const targetId = todo?.covered_by;
          if (!targetId) return null;
          return <div className="task-detail-wait-banner" data-tone="info">
            <span>{title}</span>
            <button type="button" onClick={() => onOpen(targetId)}>Open</button>
          </div>;
        }'''
        for status in (banner, banner.replace('className="task-detail-wait-banner"', 'role="status"'),
                       banner.replace("=> onOpen(targetId)", "=> { onOpen(targetId); }")):
            self.assertFalse(ratchet.raw_actions(status))
        for nonlocal_action in (banner.replace("-banner", "-toolbar"), banner.replace("onOpen(targetId)", "remove(targetId)"),
                                banner.replace('data-tone="info"', 'role="toolbar"'),
                                banner.replace("if (!targetId) return null;", ""),
                                banner.replace("onOpen(targetId)", "onOpen(otherId)"),
                                banner.replace("</div>", "</div><button>Outside</button>"),
                                banner.replace("<button", '<header><button').replace("</button>", "</button></header>")):
            with self.subTest(source=nonlocal_action):
                self.assertEqual(ratchet.counts(ratchet.raw_actions(nonlocal_action)), {"raw/<button>": 1})

    def test_literal_controls_roles_and_menu_rows_are_findings(self):
        text = """
        const rows: MenuItem[] = [{ key: "copy", label: t("copy"), onSelect: () => copy() }];
        return <>
          <IconButton icon="copy" onClick={() => n > 1 && copy()} />
          <button>Copy</button><Button>Export</Button>
          <div role={"menuitemradio"}>Choice</div>
          <DropdownMenu.Item />
          <Menu items={rows} />
        </>;
        """
        self.assertEqual(ratchet.counts(ratchet.raw_actions(text)), {
            "raw/MenuItem row": 1, "raw/<IconButton>": 1, "raw/<button>": 1,
            "raw/<Button>": 1, "raw/menuitemradio": 1, "raw/<DropdownMenu.Item>": 1, "raw/<Menu>": 1,
        })

    def test_forms_registrations_and_code_examples_pass(self):
        text = """
        const sample = '<button>an example</button>';
        const typed: ReadonlyArray<MenuItem> = [];
        // <IconButton />
        return <>
          <PlacementActions ids={ids} />
          <form onSubmit={(e) => n > 2 && submit(e)}>
            <fieldset>
              <button type="submit">Save</button>
              <Button type="reset">Reset</Button>
              <IconButton label="Clear" />
              <Menu items={[{ key: "choice", label: "One", onSelect: pick }]} />
              <div role="menuitemcheckbox" />
            </fieldset>
          </form>
          <div title={'role="menuitem"'} />
        </>;
        """
        self.assertFalse(ratchet.raw_actions(text))
        after_form = text.replace("</form>", "</form><button>Outside the form</button>")
        self.assertEqual(ratchet.counts(ratchet.raw_actions(after_form)), {"raw/<button>": 1})

    def test_exemption_applies_to_one_control_and_requires_a_reason(self):
        text = """
        // ui-placement-ok: back is always reachable
        const back = <button>Back</button>;
        const returnHome = (
          // ui-placement-ok: the only route back to the shell
          <IconButton label="Return" />
        );
        return <>
          {/* ui-placement-ok: stopping an active turn is host-owned */}
          <Button>Stop</Button>
          <Button>Optional</Button>
          {/* ui-placement-ok: */}
          <button>Unexplained</button>
        </>;
        """
        # The comment on the declaration is separated from its button by code.
        findings = ratchet.raw_actions(text)
        self.assertEqual(ratchet.counts(findings), {"raw/<button>": 2, "raw/<Button>": 1})
        line, = findings["raw/<Button>"]
        self.assertIn(">Optional<", text.splitlines()[line - 1])


class GuardTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="ui-placement-ratchet-")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.write(FROZEN, "{}\n")
        self.write(CLASSIFICATION, (ROOT / CLASSIFICATION).read_text(encoding="utf-8"))
        for path in ratchet.parity_paths(ROOT):
            self.write(path, (ROOT / path).read_text(encoding="utf-8"))
        self.write(HOST, "export const view = <PlacementActions ids={ids} />;\n")
        self.write(ratchet.SIDEBAR, 'export const TOP_PAGES: ReadonlySet<string> = new Set(["home", "inbox"]);\n')
        self.write(ratchet.OVERVIEW, 'export const SECTIONS = ["computers"] as const;\n'
                                    'export const ALWAYS_SHOWN: readonly string[] = [];\n')
        self.write(ratchet.SIDEBAR_CATALOG, 'const selected = { k: "tasks", top: true };\n')
        for path, name in ratchet.LEGACY_CONSTANTS.items():
            self.write(path, f'const {name} = "original";\n')
        self.write(CACHE_MONITOR, (ROOT / CACHE_MONITOR).read_text(encoding="utf-8"))
        self.write(PUBLISHER, 'var entries = []UIPlace{{ID: "original", Placement: "overview_card"}}\n')
        self.regions("pending")
        self.baseline = {
            ratchet.SIDEBAR: {"TOP_PAGES/home": 1, "TOP_PAGES/inbox": 1},
            ratchet.OVERVIEW: {"SECTIONS/computers": 1},
            ratchet.SIDEBAR_CATALOG: {"top/tasks/true": 1},
            PUBLISHER: {"overview_card/original": 1},
            **{path: {f"{name}/original": 1} for path, name in ratchet.LEGACY_CONSTANTS.items()},
        }
        self.save_baseline()

    def write(self, path, text):
        file = self.root / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text, encoding="utf-8")

    def regions(self, status):
        self.write(ratchet.REGIONS_REL, json.dumps({"conversation.header": {"status": status, "hosts": {"web": [HOST]}}}))

    def save_baseline(self):
        self.write(ratchet.BASELINE_REL, json.dumps(self.baseline))

    def run_guard(self, *args):
        stdout, stderr = io.StringIO(), io.StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            status = ratchet.main(["--root", str(self.root), *args])
        return status, stdout.getvalue() + stderr.getvalue()

    def git(self, *args):
        return subprocess.check_output(["git", "-C", str(self.root), *args], encoding="utf-8").strip()

    def commit(self, title):
        self.git("add", "-A")
        self.git("-c", "user.name=CI", "-c", "user.email=ci@example.com", "commit", "-qm", title)
        return self.git("rev-parse", "HEAD")

    def replace(self, path, before, after):
        source = (self.root / path).read_text(encoding="utf-8")
        self.assertIn(before, source)
        self.write(path, source.replace(before, after, 1))

    def replace_catalog(self, before, after):
        path, = [path for path, text in catalog_sources(self.root).items() if before in text]
        self.replace(path, before, after)

    def freeze(self, text=CONTROL):
        self.write(HOST, text)
        self.write(FROZEN, json.dumps({HOST: ratchet.counts(ratchet.web_findings(text))}))

    def test_new_self_signed_control_fails_in_all_core_files_and_both_gates(self):
        self.git("init", "-qb", "main")
        base = self.commit("Freeze a clean tree")
        self.write(TOGGLE, CONTROL.replace("Actions", "ChatWidthToggle"))
        self.write(HOST, CONTROL)
        self.write("web/src/new/rows.ts", '// ui-placement-ok: new\nconst extra = {};')
        head = self.commit("Add self-signed controls in pending and unregistered sources")
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        for status in ("pending", "migrated"):
            self.regions(status)
            code, output = self.run_guard("--update")
            self.assertEqual(code, 1, output)
            for path in (TOGGLE, HOST, "web/src/new/rows.ts"):
                for result in (output, "\n".join(failures)):
                    self.assertIn(path, result)
                    self.assertIn("ui-placement-ok:", result)
            self.assertEqual(json.loads((self.root / FROZEN).read_text(encoding="utf-8")), {})

    def test_legacy_targets_survive_formatting_comment_order_and_unrelated_edits(self):
        self.regions("migrated")
        self.freeze()
        self.git("init", "-qb", "main")
        base = self.commit("Keep the host control")
        revised = CONTROL.replace("const count = 1;", "const count = readCount();\n  log(count);")
        revised = revised.replace("host-owned */}", "kept here */}\n    {/* explanatory note */}\n")
        revised = revised.replace('label="Back" onClick={goBack}', "onClick = { goBack }\n disabled={busy} label={'Back'}")
        self.write(HOST, "\n" * 50 + revised)
        head = self.commit("Restyle the original component")
        self.assertEqual(self.run_guard("--base", base)[0], 0)
        self.assertEqual(changed_ratchets.check(self.root, base, head)[0], [])
        self.write(HOST, revised.replace("{ goBack }", "{() => { log(count); goBack(); }}"))
        self.assertEqual(self.run_guard("--base", base)[0], 0)

    def test_copy_or_transfer_to_another_file_owner_handler_or_component_fails(self):
        self.freeze()
        for replacement in (CONTROL * 2, CONTROL.replace("goBack", "remove"), CONTROL.replace("Actions", "Other"),
                            CONTROL.replace("IconButton", "Button"), CONTROL.replace('"Back"', '"New"'),
                            CONTROL.replace("<IconButton", "{/* ui-placement-ok: duplicate */}<IconButton")):
            with self.subTest(source=replacement):
                self.write(HOST, replacement)
                self.assertEqual(self.run_guard()[0], 1)
        self.write(HOST, "")
        self.write(TOGGLE, CONTROL)
        self.assertIn(TOGGLE, self.run_guard()[1])

    def test_moving_the_same_comment_between_sibling_buttons_fails_both_gates(self):
        comment = "{/* ui-placement-ok: host-owned */}"
        first = '<button onClick={choose}>First</button>'
        second = '<button onClick={choose}>Second</button>'
        self.git("init", "-qb", "main")
        self.freeze(f"const choices = <>{comment}{first}{second}</>;")
        base = self.commit("Protect only the first choice")
        self.write(HOST, f"const choices = <>{first}{comment}{second}</>;")
        head = self.commit("Move the old comment to the second choice")
        self.assertEqual(self.run_guard()[0], 1)
        self.assertIn("ui-placement-ok:", "\n".join(changed_ratchets.check(self.root, base, head)[0]))

    def test_concise_arrow_scope_and_dynamic_labels_are_stable_across_formatting(self):
        body = '<>{/* ui-placement-ok: go back */}<button onClick={choose}>{backLabel}</button></>'
        self.freeze(f"const First = () => ({body});")
        self.write(HOST, f"const First = () => {body};")
        self.assertEqual(self.run_guard()[0], 0)
        self.write(HOST, f"const Second = () => {body};")
        self.assertEqual(self.run_guard()[0], 1)
        self.write(HOST, f"const First = () => ({body.replace('backLabel', 'deleteLabel')});")
        self.assertEqual(self.run_guard()[0], 1)

    def test_plain_comments_inside_a_button_do_not_change_its_label(self):
        source = 'const view = <>{/* ui-placement-ok: host */}<button>Back</button></>;'
        self.freeze(source)
        self.write(HOST, source.replace(">Back", ">{/* label */}Back"))
        self.assertEqual(self.run_guard()[0], 0)

    def test_initial_freeze_uses_only_the_base_not_proposed_exemptions(self):
        self.git("init", "-qb", "main")
        self.write(HOST, CONTROL)
        (self.root / FROZEN).unlink()
        base = self.commit("Before the exemption freeze")
        self.freeze()
        head = self.commit("Freeze the existing control")
        self.assertEqual(self.run_guard("--base", base)[0], 0)
        self.assertEqual(changed_ratchets.check(self.root, base, head)[0], [])
        self.freeze(CONTROL.replace("goBack", "goSomewhereElse"))
        head = self.commit("Attempt to freeze a different control")
        self.assertEqual(self.run_guard("--base", base)[0], 1)
        self.assertTrue(changed_ratchets.check(self.root, base, head)[0])

    def test_unreadable_merged_core_source_is_a_failure_not_a_note(self):
        self.git("init", "-qb", "main")
        original = self.commit("A pending host")
        self.write(HOST, CONTROL)
        head = self.commit("Add a marker")
        self.git("switch", "-qc", "other", original)
        self.write(HOST, "const view = <Other />;\n")
        base = self.commit("Change the same line")
        with self.assertRaisesRegex(changed_ratchets.CheckError, "conflicts with the base"):
            changed_ratchets.check(self.root, base, head)

    def test_menu_row_identity_uses_its_key_not_its_implementation(self):
        row = '''const rows = [// ui-placement-ok: host menu
            { key: "back", label: name, onSelect: () => close() }];'''
        self.freeze(row)
        self.write(HOST, row.replace('key: "back", label: name', "label: title, key: 'back'").replace("close()", "go()"))
        self.assertEqual(self.run_guard()[0], 0)
        self.write(HOST, row.replace('"back"', '"delete"'))
        self.assertEqual(self.run_guard()[0], 1)

    def test_removing_a_marker_does_not_create_a_raw_action_or_leave_reusable_credit(self):
        self.regions("migrated")
        self.freeze()
        self.git("init", "-qb", "main")
        original = self.commit("Record the original control")
        self.write(HOST, CONTROL.replace("{/* ui-placement-ok: host-owned */}", ""))
        removed = self.commit("Remove only the marker")
        self.assertEqual(self.run_guard("--base", original)[0], 0)
        self.assertEqual(changed_ratchets.check(self.root, original, removed)[0], [])
        self.write(HOST, CONTROL)
        restored = self.commit("Try to reuse stale permission")
        self.assertEqual(self.run_guard("--base", removed)[0], 1)
        self.assertTrue(changed_ratchets.check(self.root, removed, restored)[0])
        self.git("restore", "--source", removed, "--", HOST)
        self.assertEqual(self.run_guard("--update")[0], 0)
        self.assertEqual(self.run_guard()[0], 0)
        self.write(HOST, CONTROL)
        self.assertEqual(self.run_guard()[0], 1)
        self.write(HOST, "")
        self.assertEqual(self.run_guard("--update")[0], 0)
        self.assertEqual(json.loads((self.root / FROZEN).read_text(encoding="utf-8")), {})

    def test_baseline_edits_cannot_authorize_new_markers(self):
        self.git("init", "-qb", "main")
        base = self.commit("Freeze an empty inventory")
        self.freeze()
        head = self.commit("Add an exemption and edit the inventory")
        self.assertIn("baseline grows", self.run_guard("--base", base)[1])
        self.assertIn("baseline grows", "\n".join(changed_ratchets.check(self.root, base, head)[0]))
        (self.root / FROZEN).unlink()
        self.assertEqual(self.run_guard()[0], 2)
        self.assertTrue(changed_ratchets.check(self.root, base, self.commit("Remove the inventory"))[0])

    def test_modules_extensions_tests_and_string_examples_are_not_core_controls(self):
        for file in ("modules/mail/Page.tsx", "plugins/panel/Page.tsx", "extensions/feature/Page.tsx",
                     "views/knowledge/Page.tsx", "views/knowledge/sub/Page.tsx", "views/Chat.test.tsx",
                     "views/Chat.spec.ts", "test/fixture.tsx", "views/__tests__/Demo.tsx", "lib/testdata/Demo.tsx"):
            self.write("web/src/" + file, CONTROL)
        self.write(HOST, 'const sample = "// ui-placement-ok: not a comment";')
        self.assertEqual(self.run_guard()[0], 0)

    def test_fixture_only_change_checks_the_candidate_not_the_checkout(self):
        self.git("init", "-qb", "main")
        base = self.commit("Cover every placement scope")
        self.replace(parity.BEHAVIOR, '"ios:compact"', '"macos:regular"')
        head = self.commit("Offer mobile choices on the wrong platform")
        self.assertIn("mobile scopes", self.run_guard()[1])
        self.git("restore", "--source", base, "--", parity.BEHAVIOR)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertIn(f"{parity.BEHAVIOR}: mobile scopes", "\n".join(failures))

    def test_incomplete_or_inconsistent_behavior_cannot_pass(self):
        original = (self.root / parity.BEHAVIOR).read_text(encoding="utf-8")
        for change, diagnostic in (
            (lambda data: data["web"]["choices"].pop(), "six distinct"),
            (lambda data: data["web"]["entry_choices"].pop(), "Web entry choices"),
            (lambda data: data["web"]["entry_choices"][1].update(id="core/conversation.share"), "Web entry choices"),
            (lambda data: data["web"]["entry_choices"][0].update(slots=["bottom-bar"]), "unexpected Web entry fields"),
            (lambda data: data["web"]["entry_choices"][0].update(scope="ios:regular"), "unexpected Web entry fields"),
            (lambda data: data["web"]["entry_choices"][-1]["variants"].reverse(), "wrong Web variants or default"),
            (lambda data: data["web"]["entry_choices"][-2]["visibilities"].insert(1, "more"), "unsupported Web visibility"),
            (lambda data: data["cases"].pop(), "four distinct"),
            (lambda data: data["cases"][0]["after"].clear(), "non-minimal"),
            (lambda data: data["mixed"]["after"].pop(), "status reorder"),
            (lambda data: data["mixed"]["steps"][0].update(legacy="hidden"), "V1 fallback"),
            (lambda data: data["sidebar"]["expected"]["sidebar_omitted"].clear(), "sidebar mask"),
        ):
            with self.subTest(diagnostic=diagnostic):
                data = json.loads(original)
                change(data)
                self.write(parity.BEHAVIOR, json.dumps(data))
                status, output = self.run_guard()
                self.assertEqual(status, 1, output)
                self.assertIn(diagnostic, output)

    def test_effective_defaults_and_form_factor_drift(self):
        sources = {path: (self.root / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(self.root)}
        chat = CATALOG + "recommendation_chat.go"
        for path, old, new, scope, entry in (
            (chat, "conversationShare, more", "conversationShare, pinned", "android:compact", "conversation.share"),
            (CATALOG + "recommendation.go", "Visibility: visibility, Binding:", "Visibility: pinned, Binding:",
             "android:compact", "conversation.share"),
            (chat, '"harmony:compact", RegionID: ConversationHeader', '"harmony:regular", RegionID: ConversationHeader',
             "harmony:compact", "conversation.files"),
            (parity.HARMONY_CHAT, "formFactor === 'compact'", "formFactor === 'regular'", "harmony:regular", "conversation.files"),
            (parity.ANDROID_HEADER, "UIPlacementVisibility.More", "UIPlacementVisibility.Pinned", "android:regular", "conversation.share"),
            (parity.APPLE_HEADER, "self != .newChat", "true", "ios:regular", "conversation.new-chat"),
            (parity.APPLE_HEADER, ".mac ? .pinned", ".mac ? .more", "macos:regular", "conversation.terminal"),
            ("web/src/views/chat/conversation-header-placements.ts", 'return "hidden";', 'return "more";',
             "web:regular", "conversation.chat-width"),
        ):
            with self.subTest(path=path, old=old):
                self.assertIn(old, sources[path])
                problems = ratchet.parity_failures({**sources, path: sources[path].replace(old, new, 1)})
                self.assertTrue(any(scope in problem and entry in problem for problem in problems), problems)

    def test_scoped_model_binding_must_match_the_behavior_matrix(self):
        self.replace_catalog('"core/composer.model", pinned, "web", "android", "harmony", "ios"',
                             '"core/composer.model", pinned, "web", "android", "harmony"')
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.assertIn(f"{parity.BEHAVIOR}: mobile scopes", output)
        self.assertIn("ios: no server binding for core/composer.actions: core/composer.model", output)

    def test_both_gates_reject_missing_extra_and_misspelled_registrations(self):
        self.git("init", "-qb", "main")
        base = self.commit("Register the current public placements")
        self.replace(parity.WEB, '"core/conversation.nav-rail",', '/* "core/conversation.nav-rail", */')
        self.replace(parity.APPLE_PROCESS, '[.answer]', '[.answer, .workSteps]')
        self.replace(parity.APPLE_ACTIONS, 'entries: [messages]', 'entries: []')
        self.replace(parity.ANDROID_HEADER, 'Find("find",', 'Find("findd",')
        self.replace(parity.HARMONY_CHAT, "{ id: TOPICS_PLACEMENT,", "{ id: 'core/conversation.extra',")
        head = self.commit("Change registrations without updating the recommendation")
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        for diagnostic in (
            "web: missing registration for core/conversation.chrome: core/conversation.nav-rail",
            "macos: no server binding for core/message.process-blocks: core/message.work-steps",
            "ios: missing registration for core/navigation.mobile-tab-bar: core/navigation.phone-messages",
            "android: missing registration for core/conversation.header: core/conversation.find",
            "android: no server binding for core/conversation.header: core/conversation.findd",
            "harmony: missing registration for core/conversation.header: core/conversation.topics",
            "harmony: no server binding for core/conversation.header: core/conversation.extra",
        ):
            with self.subTest(diagnostic=diagnostic):
                self.assertIn(diagnostic, output)
                self.assertIn(diagnostic, "\n".join(failures))

    def test_server_only_change_uses_scoped_bindings_not_visibility_overrides(self):
        self.git("init", "-qb", "main")
        base = self.commit("Register the current public placements")
        self.replace_catalog('hostedPlacement(conversationFiles, more, "harmony")',
                             'hostedPlacement(conversationFiles, more, "ios")')
        self.replace_catalog('web(ConversationTasks, pinned)',
                             'hostedPlacement(ConversationTasks, pinned, "web", "macos")')
        head = self.commit("Change a scoped and a global binding")
        self.assertEqual(self.run_guard()[0], 1)
        self.git("restore", "--source", base, "--", CATALOG)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertEqual(len(failures), 3, failures)
        self.assertIn("macos:regular core/conversation.header: core/conversation.tasks is newly supported", "\n".join(failures))
        self.assertIn("harmony: no server binding for core/conversation.header: core/conversation.files", "\n".join(failures))
        self.assertIn("macos: missing registration for core/conversation.header: core/conversation.tasks", "\n".join(failures))

    def test_native_secondary_registry_and_web_runtime_bindings_are_checked(self):
        self.replace(parity.APPLE_SECONDARY, 'self == .search || self == .filters', 'self == .search')
        self.replace(parity.ANDROID_SECONDARY, 'SecondaryPlacementRegion.InboxList, "filters"',
                     'SecondaryPlacementRegion.InboxDetail, "filters"')
        self.replace(parity.HARMONY_SECONDARY, "option('core/inbox.search'", "option('core/inbox.find'")
        self.replace("web/src/views/chat/conversation-chrome-placements.ts", '"core/conversation.nav-rail"',
                     '"core/conversation.nav-rail-typo"')
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.assertIn("macos: missing registration for core/agents.directory-actions: core/agents.directory-filters", output)
        self.assertNotIn("ios:", output)
        self.assertIn("android: no server binding for core/inbox.detail-toolbar: core/inbox.filters", output)
        self.assertIn("harmony: missing registration for core/inbox.list-toolbar: core/inbox.search", output)
        self.assertIn("core/conversation.nav-rail-typo", output)

    def test_merge_gate_uses_the_merged_catalog_and_requires_the_registry(self):
        self.git("init", "-qb", "main")
        self.commit("Register the current public placements")
        self.git("switch", "-qc", "change")
        self.replace(parity.APPLE_PROCESS, '[.answer]', '[.answer, .workSteps]')
        head = self.commit("Register work steps on Mac")
        self.git("switch", "-q", "main")
        self.replace_catalog('"core/message.work-steps", pinned, "web", "ios"',
                             'workStepsID, pinned, "web", "ios", "macos"')
        self.write(CATALOG + "recommendation_steps.go", 'package uiplacementshttp\nconst workStepsID = "core/message.work-steps"\n')
        base = self.commit("Bind work steps on Mac")
        self.assertEqual(changed_ratchets.check(self.root, base, head)[0], [])
        (self.root / parity.ANDROID_HEADER).unlink()
        removed = self.commit("Remove a registry")
        failures, _, _ = changed_ratchets.check(self.root, base, removed)
        self.assertIn(parity.ANDROID_HEADER, "\n".join(failures))
        self.assertNotEqual(self.run_guard()[0], 0)

    def test_split_catalog_changes_trigger_both_gates_on_every_host(self):
        self.git("init", "-qb", "main")
        initial = self.commit("Register the current public placements")
        self.replace_catalog('"core/message.answer-body"', 'answerID')
        self.replace_catalog('"core/message.use-as-context"', 'contextID')
        identifiers = CATALOG + "recommendation_ids.go"
        self.write(identifiers, 'package uiplacementshttp\nconst answerID = "core/message.answer-body"\n'
                                'const contextID = "core/message.use-as-context"\n')
        self.write(CATALOG + "recommendation_ids_test.go", 'package uiplacementshttp_test\nconst answerID = "ignored"\n')
        base = self.commit("Move a binding ID into another file")
        self.assertEqual(changed_ratchets.check(self.root, initial, base)[0], [])
        self.assertEqual(self.run_guard()[0], 0)
        self.replace(identifiers, "answer-body", "answer-typo")
        self.replace(identifiers, "use-as-context", "context-typo")
        head = self.commit("Misspell server IDs in the new file")
        status, output = self.run_guard()
        self.assertEqual(status, 1, output)
        self.git("restore", "--source", base, "--", identifiers)
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        for hosts, region, old, new in (
            (("web", "ios", "macos"), "process-blocks", "answer-body", "answer-typo"),
            (("web", "android", "harmony"), "footer", "use-as-context", "context-typo"),
        ):
            for host in hosts:
                for finding in (f"missing registration for core/message.{region}: core/message.{new}",
                                f"no server binding for core/message.{region}: core/message.{old}"):
                    self.assertIn(f"{host}: {finding}", output)
                    for client, size in parity.SCOPES:
                        if client == host:
                            self.assertIn(f"{host}: {finding} ({client}:{size})", failures)

    def test_pending_region_can_activate_without_an_allowance(self):
        self.write(HOST, "const actions = <><button /><IconButton /></>;")
        self.assertEqual(self.run_guard()[0], 0)
        self.regions("migrated")
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        self.assertIn(f"{HOST}:1: raw/<button>", out)
        self.assertIn("raw/<IconButton>", out)

    def test_baselined_control_passes_and_new_same_kind_fails(self):
        self.regions("migrated")
        self.baseline[HOST] = {"raw/<button>": 1}
        self.save_baseline()
        self.write(HOST, "const view = <button>Existing</button>;")
        self.assertEqual(self.run_guard()[0], 0)
        self.write(HOST, "const view = <><button>Existing</button>\n<button>New</button></>;")
        code, out = self.run_guard("--update")
        self.assertEqual(code, 1)
        self.assertIn(f"{HOST}:2: raw/<button>", out)
        self.assertEqual(json.loads((self.root / ratchet.BASELINE_REL).read_text(encoding="utf-8")), self.baseline)

    def test_legacy_sidebar_blocks_a_same_size_substitution_and_dynamic_lists(self):
        self.write(ratchet.SIDEBAR, 'const TOP_PAGES = new Set([/* old */ "home",\n "surprise",]);\n')
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        self.assertIn("TOP_PAGES/surprise", out)
        self.write(ratchet.SIDEBAR, 'const TOP_PAGES = new Set(["home", ...newPages]);\n')
        self.assertIn("keep TOP_PAGES a static list", self.run_guard()[1])

    def test_legacy_sidebar_top_bypass_and_overview_sections(self):
        self.write(ratchet.SIDEBAR_CATALOG, 'const page = { k: "surprise", top: true };\n')
        self.write(ratchet.OVERVIEW, 'const SECTIONS = ["computers", "surprise"] as const;\n'
                                    'const ALWAYS_SHOWN = ["computers"];\n')
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        for name in ("top/surprise/true", "SECTIONS/surprise", "ALWAYS_SHOWN/computers"):
            self.assertIn(name, out)

    def test_hub_catches_new_card_id_and_ignores_consumers_and_test_fixtures(self):
        self.write(PUBLISHER, """
            // var fake = UIPlace{ID: "comment", Placement: "overview_card"}
            var keep = []UIPlace{
                {Placement: "overview_card", Title: i18n.T(locale, "title"), ID: "surprise"},
                {ID: "ordinary-page", Placement: "nav_page"},
            }
            func read(place string) bool { return place == "overview_card" }
        """)
        self.write(PUBLISHER.replace(".go", "_test.go"), 'var fixture = UIPlace{ID: "test", Placement: "overview_card"}')
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        self.assertIn("overview_card/surprise", out)
        self.assertNotIn("comment", out)
        self.assertNotIn("ordinary-page", out)
        self.assertNotIn("_test.go", out)

    def test_both_gates_report_removed_declared_sources(self):
        self.git("init", "-qb", "main")
        base = self.commit("Keep the declared placement sources")
        for path in ("web/src/lib/personal-todos-address.ts", CACHE_MONITOR):
            with self.subTest(path=path):
                (self.root / path).unlink()
                code, out = self.run_guard("--update")
                self.assertEqual(code, 2, out)
                self.assertIn(path, out)
                failures, _, _ = changed_ratchets.check(self.root, base, self.commit("Remove a required source"))
                self.assertTrue(any(path in line and "required" in line for line in failures), failures)
                self.git("restore", "--source", base, path)

    def test_cache_monitor_requires_one_summary_card(self):
        manifest = json.loads((self.root / CACHE_MONITOR).read_text(encoding="utf-8"))
        ui = manifest["contributes"]["ui"]
        card = next(entry for entry in ui if entry["placement"] == "overview_card")
        extra = dict(card, id="extra")
        for cards, expected in (([extra], "summary"), ([card, card], "summary"), ([card, extra], "extra")):
            with self.subTest(cards=cards):
                manifest["contributes"]["ui"] = cards
                self.write(CACHE_MONITOR, json.dumps(manifest))
                code, out = self.run_guard()
                self.assertNotEqual(code, 0)
                self.assertIn(f"overview_card/cache-monitor/{expected}", out)

    def test_shipped_manifest_cards_and_grouped_navigation_are_visible(self):
        self.git("init", "-qb", "main")
        base = self.commit("Keep the shipped placements")
        data = json.dumps({"id": "example", "contributes": {"ui": [
            {"id": "summary", "placement": "overview_card"},
            {"id": "tools", "placement": "nav_page", "group": {"id": "example-tools"}},
            {"id": "discover", "placement": "nav_page"},
            {"id": "new-placement", "placement": "settings_panel"},
        ]}})
        paths = (MANIFEST, "server/extensions/example/manifest.json")
        for path in paths:
            self.write(path, data)
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        failures, _, _ = changed_ratchets.check(self.root, base, self.commit("Publish new defaults"))
        for output in (out, "\n".join(failures)):
            for path in paths:
                self.assertIn(f"{path}:1: overview_card/example/summary", output)
                self.assertIn(f"{path}:1: nav_page/example/tools", output)
            self.assertNotIn("discover", output)
            self.assertNotIn("new-placement", output)

    def test_update_drops_stale_allowances_and_legacy_removals(self):
        self.write(ratchet.OVERVIEW, 'const SECTIONS = [] as const;\nconst ALWAYS_SHOWN = [];\n')
        self.assertEqual(self.run_guard("--update")[0], 0)
        self.assertNotIn(ratchet.OVERVIEW, json.loads((self.root / ratchet.BASELINE_REL).read_text(encoding="utf-8")))

    def test_merge_gate_blocks_a_default_even_if_the_pr_edits_its_baseline(self):
        self.git("init", "-qb", "main")
        base = self.commit("Set up legacy placement guard")
        self.write(ratchet.SIDEBAR, 'const TOP_PAGES = new Set(["home", "inbox", "surprise"]);\n')
        self.baseline[ratchet.SIDEBAR]["TOP_PAGES/surprise"] = 1
        self.save_baseline()
        head = self.commit("Expose a new legacy page and baseline it")
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertTrue(any("baseline grows for TOP_PAGES/surprise" in line for line in failures))
        self.assertTrue(any("TOP_PAGES/surprise exceeds" in line for line in failures))
        self.assertEqual(self.run_guard("--base", base)[0], 1)

    def test_merge_gate_checks_new_migrations_and_disallows_demotion(self):
        self.git("init", "-qb", "main")
        self.write(HOST, "const view = <button>Existing</button>;")
        base = self.commit("Add a pending host with a raw button")
        self.regions("migrated")
        head = self.commit("Start guarding the host")
        failures, _, _ = changed_ratchets.check(self.root, base, head)
        self.assertTrue(any("raw/<button>" in line for line in failures))
        self.write(HOST, "const view = <PlacementActions ids={ids} />;")
        migrated = self.commit("Render registered actions")
        self.assertEqual(changed_ratchets.check(self.root, base, migrated)[0], [])
        self.regions("pending")
        head = self.commit("Turn off the host guard")
        failures, _, _ = changed_ratchets.check(self.root, migrated, head)
        self.assertTrue(any(f"{HOST} loses its migrated guard" in line for line in failures))

    def test_merge_gate_checks_new_hub_producer_files(self):
        self.git("init", "-qb", "main")
        base = self.commit("Set up legacy placement guard")
        producer = "server/internal/assistant/new_overview.go"
        self.write(producer, 'var extra = UIPlace{ID: "new", Placement: "overview_card"}\n')
        failures, _, _ = changed_ratchets.check(self.root, base, self.commit("Add a visible legacy card"))
        self.assertTrue(any(producer in line and "overview_card/new" in line for line in failures))


class InventoryTests(unittest.TestCase):
    def test_public_catalog_matches_go_projection_in_every_scope(self):
        expected = {}
        for line in (ROOT / CATALOG / "testdata/public_projections.golden").read_text(encoding="utf-8").splitlines():
            scope, region, *entries = line.split()
            for item in entries:
                entry, visibility = item.split("=")
                if region.startswith("core/") and entry.startswith("core/"):
                    expected[parity.Key(region, entry, *scope.split(":"))] = visibility
        actual = parity.server_projection(catalog_sources(ROOT))
        self.assertEqual({key: value.default_visibility for key, value in actual.items() if value.supported}, expected)
        self.assertEqual(len({key[2:] for key in expected}), 9)
        triples = {(key.host, key.region, key.entry_id) for key in expected}
        self.assertIn(("web", "core/conversation.header", "core/conversation.chat-width"), triples)
        self.assertEqual(len({region for _, region, _ in triples}), 35)
        self.assertEqual(len({(region, entry) for _, region, entry in triples}), 281)
        self.assertEqual(len(triples), 583)

    def test_collaboration_is_opt_in_on_android_and_keeps_the_web_toolbar(self):
        defaults = parity.server_projection(catalog_sources(ROOT))
        for size in ("compact", "regular"):
            inbox = parity.Key("core/inbox.list-toolbar", "core/inbox.collaboration-groups", "android", size)
            self.assertEqual(defaults[inbox], parity.Default(True, "hidden"))
            for action in ("new-collaboration", "collaboration-mentions"):
                for host, visibility in (("android", "hidden"), ("web", "pinned")):
                    key = parity.Key("core/messages.workspace-toolbar", f"core/messages.{action}", host, size)
                    self.assertEqual(defaults[key], parity.Default(True, visibility), key)

    def test_policy_uses_the_effective_scope_not_the_global_declaration(self):
        def project(global_default, compact_default, hosts='"web"'):
            return parity.server_projection({CATALOG + "recommendation.go": f'''
                func publicRecommendation() assistantwire.UIPlacementRecommendation {{
                    return recommendation([]assistantwire.UIPlacementBucket{{
                        {{Scope: "global", RegionID: "core/chat.header", Entries: []assistantwire.UIPlacementEntry{{
                            hostedPlacement("core/chat.share", {global_default}, {hosts}),
                        }}}},
                        {{Scope: "compact", RegionID: "core/chat.header", Entries: []assistantwire.UIPlacementEntry{{
                            {{ID: "core/chat.share", Visibility: {compact_default}}},
                        }}}},
                    }})
                }}'''})

        for old, new in (("hidden", "more"), ("hidden", "pinned"), ("more", "pinned")):
            with self.subTest(old=old, new=new):
                before, after = project("pinned", old), project("pinned", new)
                self.assertEqual(policy.failures(before, before), [])
                self.assertEqual(policy.failures(after, before), [])
                problem, = policy.failures(before, after)
                self.assertIn("web:compact", problem)
                self.assertIn(f"{old} -> {new}", problem)
        for value in ("more", "pinned"):
            with self.subTest(value=value):
                baseline = project(value, "hidden")
                added, = policy.failures({}, baseline)
                self.assertIn("web:regular", added)
                expanded, = policy.failures(baseline, project(value, "hidden", '"web", "android"'))
                self.assertIn("android:regular", expanded)
                self.assertIn(f"must be hidden, not {value}", expanded)
        self.assertEqual(policy.failures({}, project("hidden", "hidden")), [])
        self.assertEqual(policy.failures(project("hidden", "hidden"), project("hidden", "hidden", '"web", "ios"')), [])

    def test_policy_tracks_host_protection_and_removal_in_each_scope(self):
        sources = {path: (ROOT / path).read_text(encoding="utf-8") for path in ratchet.parity_paths(ROOT)}
        before = parity.snapshot(sources).defaults
        for path, old, new, entry, count in (
            (parity.WEB_SIDEBAR, '["settings"]', '[]', 'settings', 2),
            (parity.NAV_PREFS, 'key != "settings" && ', '', 'settings', 2),
            (parity.WEB, 'protectedSurface("core/composer.input-and-delivery")', 'surface("core/composer.input-and-delivery")',
             'core/composer.input-and-delivery', 2),
            ("web/src/views/chat/message-process-blocks-placements.ts", "nonHideable: true", "nonHideable: false", "answer-body", 2),
            (parity.APPLE_PROCESS, "self != .answer", "true", "answer-body", 3),
            (CATALOG + "recommendation_chat.go", '"core/message.answer-body", pinned', '"core/message.answer-body", more', 'answer-body', 5),
            (CATALOG + "recommendation_chat.go", 'hostedPlacement("core/message.answer-body", pinned, "web", "ios", "macos"),',
             '', 'answer-body', 5),
        ):
            with self.subTest(path=path, old=old):
                self.assertIn(old, sources[path])
                after = parity.snapshot({**sources, path: sources[path].replace(old, new, 1)}).defaults
                failures = policy.failures(before, after)
                self.assertEqual(len(failures), count, failures)
                self.assertTrue(all(entry in problem and "protected" in problem for problem in failures))

    def test_split_helpers_resolve_only_public_buckets_and_local_defaults(self):
        monolith = {CATALOG + "recommendation.go": '''
            func publicRecommendation() assistantwire.UIPlacementRecommendation {
                return recommendation([]assistantwire.UIPlacementBucket{
                    {Scope: "global", RegionID: "core/conversation.header", Entries: []assistantwire.UIPlacementEntry{
                        hostedPlacement("core/conversation.tasks", pinned, "web"),
                        hostedPlacement("core/conversation.files", more, "android"),
                    }},
                    {Scope: "ios:compact", RegionID: "core/conversation.header", Entries: []assistantwire.UIPlacementEntry{
                        {ID: "core/conversation.tasks", Visibility: more},
                        hostedPlacement("core/conversation.files", more, "ios"),
                    }},
                })
            }'''}
        sources = {
            CATALOG + "recommendation.go": '''
                func publicRecommendation() assistantwire.UIPlacementRecommendation {
                    var buckets []assistantwire.UIPlacementBucket
                    buckets = append(buckets, chatBuckets()...)
                    buckets = append(buckets, phoneDefaults()...)
                    return recommendation(buckets)
                }''',
            CATALOG + "recommendation_chat.go": '''
                func chatBuckets() []assistantwire.UIPlacementBucket {
                    return []assistantwire.UIPlacementBucket{{Scope: "global", RegionID: header, Entries: actions()}}
                }
                var fileActions = []assistantwire.UIPlacementEntry{hostedPlacement(files, more, "android")}
                func actions() []assistantwire.UIPlacementEntry {
                    defaults := []assistantwire.UIPlacementEntry{web(tasks, pinned)}
                    return slices.Concat(defaults, fileActions)
                }
                func web(id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility) assistantwire.UIPlacementEntry {
                    return hostedPlacement(id, visibility, "web")
                }''',
            CATALOG + "recommendation_native.go": '''
                const header assistantwire.UIPlacementRegionID = "core/conversation.header"
                const tasks = "core/conversation.tasks"
                const files = "core/conversation.files"
                func phoneDefaults() []assistantwire.UIPlacementBucket {
                    defaults := []assistantwire.UIPlacementEntry{{ID: tasks, Visibility: more}, hostedPlacement(files, more, "ios")}
                    return []assistantwire.UIPlacementBucket{{Scope: "ios:compact", RegionID: header, Entries: defaults}}
                }
                func unused() []assistantwire.UIPlacementBucket {
                    return []assistantwire.UIPlacementBucket{{Scope: "global", RegionID: header, Entries: unknown}}
                }''',
        }
        scopes = dict(parity.server_scopes(sources))
        self.assertEqual(scopes, dict(parity.server_scopes(monolith)))
        self.assertEqual(scopes["web:regular"], {("core/conversation.header", "core/conversation.tasks")})
        self.assertEqual(scopes["ios:compact"], scopes["android:regular"])
        self.assertEqual(scopes["ios:compact"], {("core/conversation.header", "core/conversation.files")})
        self.assertEqual(scopes["ios:regular"], set())
        del sources[CATALOG + "recommendation_chat.go"]
        with self.assertRaises(parity.PlacementError):
            dict(parity.server_scopes(sources))

    def test_scoped_bindings_replace_instead_of_extending_inherited_hosts(self):
        sources = catalog_sources(ROOT)
        for path, source in sources.items():
            source = source.replace('{ID: ConversationTasks, Visibility: more}',
                                    '{ID: ConversationTasks, Visibility: more, '
                                    'Binding: &assistantwire.UIPlacementBinding{Hosts: []string{"ios"}}}')
            sources[path] = source.replace('{ID: messageCopy, Visibility: more}', 'hostedPlacement(messageCopy, more, "ios")')
        scopes = dict(parity.server_scopes(sources))
        tasks = ("core/conversation.header", "core/conversation.tasks")
        copy = ("core/message.footer", "core/message.copy")
        self.assertNotIn(tasks, scopes["web:compact"])
        self.assertIn(tasks, scopes["web:regular"])
        self.assertIn(tasks, scopes["ios:compact"])
        self.assertNotIn(tasks, scopes["ios:regular"])
        self.assertIn(copy, scopes["ios:regular"])
        self.assertNotIn(copy, scopes["harmony:regular"])
        self.assertNotIn(copy, scopes["harmony:compact"])

    def test_every_recorded_region_has_live_host_sources_and_this_tree_passes(self):
        regions = ratchet.parse_regions((ROOT / ratchet.REGIONS_REL).read_text(encoding="utf-8"))
        for name, region in regions.items():
            with self.subTest(region=name):
                self.assertTrue(region["hosts"])
                for hosts in region["hosts"].values():
                    self.assertTrue(hosts)
                    self.assertEqual(len(hosts), len(set(hosts)))
                    for path in hosts:
                        self.assertTrue((ROOT / path).is_file(), path)
        with redirect_stdout(io.StringIO()):
            self.assertEqual(ratchet.check(ROOT), [])


if __name__ == "__main__":
    unittest.main()
