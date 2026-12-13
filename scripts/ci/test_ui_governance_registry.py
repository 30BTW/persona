"""Core registry contracts and negative drift cases for #28869."""
import copy
from datetime import date
from pathlib import Path
import re
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from ui_governance import registry


ROOT = registry.ROOT
LEDGER = ROOT / registry.LEDGER


class RegistryTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.schema = registry.read_json(LEDGER / "registry.schema.json")
        cls.definitions = registry.check_schema(cls.schema)
        cls.domains = {path.stem: registry.read_json(path) for path in (LEDGER / "core").glob("*.json")}

    def test_live_registry(self):
        registry.check()

    def test_schema_cannot_silently_skip_validation(self):
        for rule in ({"$ref": "#/$defs/unknown"}, {"$ref": "#/$defs/text", "pattern": "ignored"},
                     {"enum": ["web", "web"]}, {"minLength": 1}, {"minItems": -1}, {"required": [False]},
                     {"minProperties": "1"}, {"uniqueItems": 1}, {"oneOf": []}):
            with self.subTest(rule=rule), self.assertRaises(ValueError):
                schema = copy.deepcopy(self.schema)
                schema["$defs"]["identity"] = rule
                registry.check_schema(schema)

    def test_duplicate_json_keys_are_not_last_writer_wins(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "entry.json"
            path.write_text('{"owner":"page","owner":"settings"}', encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "duplicate key owner"):
                registry.read_json(path)

    def test_classification_owner_and_platform_are_independent(self):
        entry = {"id": "route:home", "classification": "page", "owner": "page", "hosts": ["web"]}
        for change in ({"classification": "labs"}, {"owner": "required"}, {"owner": "settings"},
                       {"hosts": ["desktop"]}, {"hosts": ["ios", "ios"]}, {"hosts": []},
                       {"classification": "optional", "owner": "ui_placements"}, {"id": ""}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                registry.validate({**entry, **change}, self.definitions["entry"], self.definitions, "page")

    def test_duplicate_id_across_domains(self):
        domains = copy.deepcopy(self.domains)
        domains["message"]["entries"].append(domains["conversation"]["entries"][-1])
        with self.assertRaisesRegex(ValueError, "duplicate ID"):
            registry.check_domains(ROOT, domains, self.definitions)

    def test_scoped_catalog_detects_a_stale_projection_without_losing_module_shortcuts(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            catalog = root / registry.parity.CATALOG
            (catalog / "testdata").mkdir(parents=True)
            (catalog / "recommendation.go").write_text('''
                func publicRecommendation() assistantwire.UIPlacementRecommendation {
                    return recommendation([]assistantwire.UIPlacementBucket{
                        {Scope: "web:regular", RegionID: "core/composer.actions", Entries: []assistantwire.UIPlacementEntry{
                            hostedPlacement("core/composer.example", hidden, "web"),
                            hostedPlacement("module/voice/dictation", pinned, "web"),
                        }},
                    })
                }''', encoding="utf-8")
            golden = catalog / "testdata/public_projections.golden"
            row = "web:regular core/composer.actions core/composer.example=hidden module/voice/dictation=pinned"
            golden.write_text(row, encoding="utf-8")
            policies = registry.placements(root)
            self.assertEqual(policies["core/composer.actions", "module/voice/dictation"], {"web:regular": "pinned"})
            golden.write_text(row.replace("=hidden", "=more"), encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "scoped Core defaults"):
                registry.placements(root)

    def test_scoped_placement_is_not_a_global_default(self):
        for change in ({"id": "core/conversation.unknown"}, {"region": "core/message.footer"},
                       {"policy": {"web:regular": "more"}}, {"policy": {"web:compact": "hidden"}},
                       {"policy": {"web:regular": "invalid"}}, {"hosts": ["android"]}):
            domains = copy.deepcopy(self.domains)
            width = next(entry for entry in domains["conversation"]["entries"]
                         if entry["id"] == "core/conversation.chat-width")
            width.update(change)
            with self.subTest(change=change), self.assertRaises(ValueError):
                registry.check_domains(ROOT, domains, self.definitions)

    def test_missing_entry_or_plugin_page_cannot_replace_core(self):
        for domain, name in (("settings", "settings:general"), ("pages", "route:artifact-sign-in"),
                             ("pages", "build:public-review/index.html"), ("pages", "path:/login/device"),
                             ("composer", "module/voice/dictation"), ("experiments", "lab:graph-narrow")):
            domains = copy.deepcopy(self.domains)
            entries = domains[domain]["entries"]
            entry = next(item for item in entries if item["id"] == name)
            if domain == "pages":
                entry["id"] = "route:extension"
            else:
                entries.remove(entry)
            with self.subTest(name=name), self.assertRaises(ValueError):
                registry.check_domains(ROOT, domains, self.definitions)

    def test_experiments_need_lifecycle_and_rollback_policy(self):
        for field in ("stage", "requiresTriState", "exit"):
            entry = dict(self.domains["experiments"]["entries"][0])
            del entry[field]
            with self.subTest(field=field), self.assertRaises(ValueError):
                registry.validate(entry, self.definitions["entry"], self.definitions, "experiment")

    def test_labs_cover_native_controls_and_go_choices(self):
        def on(platform):
            return {item["id"].removeprefix("lab:") for item in self.domains["experiments"]["entries"]
                    if platform in item["hosts"]}

        android = "android/feature/settings/src/main/kotlin/persona/feature/settings/"
        flags = re.findall(r'wireKey = "(\w+)"', registry.source(ROOT, android + "LabsState.kt"))
        local = re.findall(r'labs-toggle-(\w+)"', registry.source(ROOT, android + "LabsScreen.kt"))
        self.assertEqual(on("android"), set(flags + local))
        apple = registry.source(ROOT, "apple/Persona/Views/Settings/LabsSettingsView.swift")
        shared = {re.sub(r"([A-Z])", r"_\1", name).lower()
                  for name in re.findall(r"case (\w+)", apple.split("enum Area")[0])}
        self.assertEqual(on("visionos"), shared)
        self.assertEqual(on("ios"), shared | {"tasks_kernel", "terminal_native_vt"})
        harmony = registry.source(ROOT, "harmony/entry/src/main/ets/core/LabsSettings.ts")
        aliases = {"verify_drawer": "verify-drawer"}
        declared = re.findall(r"const LAB_ID_\w+: string = " + registry.ID, harmony)
        self.assertEqual(on("harmony"), {aliases.get(name, name) for name in declared}
                         | {"visual_answers_density", "collaboration_roles"})
        choices = registry.source(ROOT, "server/internal/assistantwire/ui_labs.go")
        for name in re.findall(r'json:"(\w+)"', choices):
            self.assertIn(name, on("web"))

    def test_navigation_and_overview_stay_with_their_existing_owner(self):
        navigation = {item["id"]: item["owner"] for item in self.domains["navigation"]["entries"]}
        catalog = registry.source(ROOT, "web/src/lib/persona-nav.ts")
        for key in re.findall(registry.ID, registry.parity.body(r"const NAV_PAGES = \[", catalog)):
            self.assertEqual(navigation[f"nav:{key}"], "page" if key == "settings" else "navprefs")
        overview = registry.source(ROOT, "web/src/lib/overview-cards.ts")
        sections = re.findall(registry.ID, registry.parity.body(r"const SECTIONS = \[", overview))
        self.assertEqual([item["id"] for item in self.domains["overview"]["entries"] if item["owner"] == "navprefs"],
                         [f"core/overview.{key}" for key in sections])

    def test_host_boundaries_cannot_be_reassigned_or_promoted(self):
        inventories = {path.stem: registry.read_json(path) for path in (LEDGER / "hosts").glob("*.json")}
        for change in ({"platform": "ios"}, {"region": "extensions.content-surfaces"},
                       {"status": "pending"}, {"status": "migrated"}, {"files": ["web/src/App.tsx"]}):
            altered = copy.deepcopy(inventories)
            binding = next(item for item in altered["web"]["bindings"] if item["status"] == "inventory")
            binding.update(change)
            with self.subTest(change=change), self.assertRaises(ValueError):
                registry.check_hosts(ROOT, altered, self.definitions)

    def test_exception_needs_approval_link_and_future_expiry(self):
        issue = "https://github.com/nwverse/persona/issues/28869"
        exception = {"rule": "new-hidden", "target": "core/conversation.tasks", "reason": "Review an upgrade",
                     "issue": issue, "expires": "2030-01-02", "approval": issue + "#issuecomment-1"}

        def check(record):
            registry.check_exceptions({"description": "Test", "exceptions": [record]}, self.definitions,
                                      {exception["target"]}, date(2030, 1, 1))

        check(exception)
        for change in ({"approval": "self"}, {"expires": "never"}, {"expires": "2030-02-30"},
                       {"expires": "2030-01-01"}, {"reason": " "}, {"target": "unknown"}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                check({**exception, **change})

    def test_web_guard_covers_lazy_imports_reexports_and_asset_loads(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            path = root / "web/src/nested/entry.ts"
            path.parent.mkdir(parents=True)
            path.write_text('// import "../../../spec/ui-governance/core/pages.json"', encoding="utf-8")
            registry.check_web(root)
            for code in ('import data from "../../../spec/ui-governance/core/pages.json"',
                         'export * from "@/spec/ui-governance/core/pages.json"',
                         "import(`../../../spec/ui-governance/${file}`)",
                         "fetch('/spec/ui-governance/exceptions.json')"):
                path.write_text(code, encoding="utf-8")
                with self.subTest(code=code), self.assertRaisesRegex(ValueError, "entry.ts"):
                    registry.check_web(root)


if __name__ == "__main__":
    unittest.main()
