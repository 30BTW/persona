"""The migrated-host and legacy-default guards for issue #28869."""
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
import ui_placement_ratchet as ratchet

ROOT = Path(__file__).resolve().parents[2]
HOST = "web/src/views/ConversationActions.tsx"
PUBLISHER = "server/internal/extmgr/builtin_ui.go"
MANIFEST = "integrations/example/persona-extension.json"


class RawActionsTests(unittest.TestCase):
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
        self.write(HOST, "export const view = <PlacementActions ids={ids} />;\n")
        self.write(ratchet.SIDEBAR, 'export const TOP_PAGES: ReadonlySet<string> = new Set(["home", "inbox"]);\n')
        self.write(ratchet.OVERVIEW, 'export const SECTIONS = ["computers"] as const;\n'
                                    'export const ALWAYS_SHOWN: readonly string[] = [];\n')
        self.write(ratchet.SIDEBAR_CATALOG, 'const selected = { k: "tasks", top: true };\n')
        for path, name in ratchet.LEGACY_CONSTANTS.items():
            self.write(path, f'const {name} = "original";\n')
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
        return subprocess.check_output(["git", "-C", str(self.root), *args], text=True).strip()

    def commit(self, title):
        self.git("add", "-A")
        self.git("-c", "user.name=CI", "-c", "user.email=ci@example.com", "commit", "-qm", title)
        return self.git("rev-parse", "HEAD")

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
        self.assertEqual(json.loads((self.root / ratchet.BASELINE_REL).read_text()), self.baseline)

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

    def test_shipped_manifest_cards_and_grouped_navigation_are_visible(self):
        self.write(MANIFEST, json.dumps({"id": "example", "contributes": {"ui": [
            {"id": "summary", "placement": "overview_card"},
            {"id": "tools", "placement": "nav_page", "group": {"id": "example-tools"}},
            {"id": "discover", "placement": "nav_page"},
            {"id": "new-placement", "placement": "settings_panel"},
        ]}}))
        code, out = self.run_guard()
        self.assertEqual(code, 1)
        self.assertIn("overview_card/example/summary", out)
        self.assertIn("nav_page/example/tools", out)
        self.assertNotIn("discover", out)
        self.assertNotIn("new-placement", out)

    def test_update_drops_stale_allowances_and_legacy_removals(self):
        self.write(ratchet.OVERVIEW, 'const SECTIONS = [] as const;\nconst ALWAYS_SHOWN = [];\n')
        self.assertEqual(self.run_guard("--update")[0], 0)
        self.assertNotIn(ratchet.OVERVIEW, json.loads((self.root / ratchet.BASELINE_REL).read_text()))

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
