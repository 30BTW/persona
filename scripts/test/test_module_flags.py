#!/usr/bin/env python3
"""Every module flag a client gates on has a server-side sender (#14236, docs/architecture/core-and-modules.md).

A hub that publishes module flags sends the marker "modules"; a client then turns a module with feature module.<id> off
when the flag is missing. So each id a client depends on needs a sender the current hub can announce:

  * the built-in module's manifest (server/internal/modules/<id>/module.json) or registered metadata in
    server/internal/modules/all/*.go (its Info Feature),
  * modapi.ExtensionModules(): ids an installed, verified extension may supply,
  * modapi.ExtensionAliases(): ids whose flag the manager adds while the alias's verified provider runs
    (settings.BuiltinModuleAliases: weekly-review, whose server half is a built-in extension since #30745),
  * modapi.ClientModules(): client-only ids the hub hello carries, and
  * host projections that derive a flag from authority state instead of a static registration (health via
    healthhost.ProjectModuleFeatures).

Client dependencies scanned: the Web manifest descriptors and every moduleFeature("…"), moduleOn("…") and
module.<id> literal in web/src; Android's HubModule enum and its moduleFeature("…")/module.<id> literals (phone and
the standalone Space Pro app); Harmony's HubModules.ts constants and module.<id> literals; Apple's ModuleDescriptor
ids and module.<id> literals. Test files and fixtures are not client dependencies.

A dependency kept only for compatibility with older servers may be listed in
scripts/ci/module_flag_allowlist.json with its reason and the earliest release in which it can be removed. An entry
is valid only while the flag is still gated by a client and has no current sender; an entry whose flag now has a
sender or no client reference is stale and fails this check, so the list only shrinks.
"""
import json
import re
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SKIP = {"node_modules", "build", ".build", "dist", "DerivedData"}
ID = r"[a-z0-9]+(?:-[a-z0-9]+)*"
ALLOWLIST = ROOT / "scripts/ci/module_flag_allowlist.json"
VERSION_RE = re.compile(r"^v\d+\.\d+\.\d+$")


def files(top, *suffixes):
    base = ROOT / top
    if not base.is_dir():
        return
    for path in base.rglob("*"):
        if path.suffix in suffixes and not SKIP & set(path.parts) and "test" not in path.name.lower() \
                and "Tests" not in path.parts and "test" not in path.parts:
            yield path


def line_at(text, pos):
    return text.count("\n", 0, pos) + 1


class Locations(dict):
    """Module id -> list of (platform, path, line, kind) dependency sites."""

    def add(self, mid, platform, path, line, kind):
        self.setdefault(mid, []).append((platform, str(path.relative_to(ROOT)), line, kind))


def android_descriptor_id_matches(text):
    """`override val id = "<id>"` matches in a module descriptor whose feature is `moduleFeature(id)`.

    The flag is built from the same file's id property, so a literal `moduleFeature("…")` scan alone misses it
    (TaskWorkspaceModule, VoiceModule, KnowledgeModule, ...). Returns the id regex matches for line locations.
    """
    if not re.search(r"override\s+val\s+feature\s*=\s*ModuleRegistry\.moduleFeature\(id\)", text):
        return []
    return list(re.finditer(r'override\s+val\s+id\s*=\s*"(' + ID + r')"', text))


def web_constants(text):
    """Same-file string constants the Web passes to moduleFeature/moduleOn (HEALTH_TRACK, PERSONAL_TODOS_PAGE, ...)."""
    return {m.group(1): m.group(2) for m in
            re.finditer(r"(?:const|let)\s+([A-Za-z_][A-Za-z0-9_]*)\s*=\s*\"(" + ID + r")\"", text)}


def gated():
    """{module id: [(platform, location, line, kind), ...]} for every module a client gates on the hub hello."""
    found = Locations()

    # Web: descriptors, typed host calls and flag literals. Test files and fixtures are skipped like the other clients.
    for path in files("web/src", ".ts", ".tsx"):
        text = path.read_text(encoding="utf-8")
        constants = web_constants(text)
        for m in re.finditer(r'moduleFeature\(\s*"(' + ID + r')"\s*\)', text):
            found.add(m.group(1), "web", path, line_at(text, m.start()), "moduleFeature()")
        for m in re.finditer(r'moduleFeature\(\s*([A-Za-z_][A-Za-z0-9_]*)\s*[,)]', text):
            mid = constants.get(m.group(1))
            if mid:
                found.add(mid, "web", path, line_at(text, m.start()), "moduleFeature(const " + m.group(1) + ")")
        for m in re.finditer(r'moduleOn\(\s*"(' + ID + r')"', text):
            found.add(m.group(1), "web", path, line_at(text, m.start()), "moduleOn()")
        for m in re.finditer(r'moduleOn\(\s*([A-Za-z_][A-Za-z0-9_]*)\s*[,)]', text):
            mid = constants.get(m.group(1))
            if mid:
                found.add(mid, "web", path, line_at(text, m.start()), "moduleOn(const " + m.group(1) + ")")
        for m in re.finditer(r'["\'`]module\.(?!(?:ts|tsx|js|jsx|mjs|cjs|json|go|kt|swift|ets|h|m|mm|py|css|html|md|yml|yaml))('
                             + ID + r')["\'`]', text):
            found.add(m.group(1), "web", path, line_at(text, m.start()), "module.<id> literal")
        # The descriptor's own `feature:` field, including a local alias (externalReviewFeature, weeklyReviewFeature).
        if path.name == "module.ts" and "/modules/" in path.as_posix():
            for m in re.finditer(r"\bfeature:\s*moduleFeature\(\s*\"(" + ID + r")\"\s*\)", text):
                found.add(m.group(1), "web", path, line_at(text, m.start()), "descriptor feature")
            for m in re.finditer(r"\bfeature:\s*\"module\.(" + ID + r")\"", text):
                found.add(m.group(1), "web", path, line_at(text, m.start()), "descriptor feature")
            for m in re.finditer(r"\bfeature:\s*([A-Za-z_][A-Za-z0-9_]*)\s*,", text):
                mid = constants.get(m.group(1))
                if mid:
                    found.add(mid, "web", path, line_at(text, m.start()), "descriptor feature")

    # Android phone and the standalone Space Pro app: the HubModule enum, explicit moduleFeature calls and literals.
    for top in ("android/app", "android/feature", "android/core", "android/module", "android/platform",
                "android/spacepro"):
        for path in files(top, ".kt"):
            text = path.read_text(encoding="utf-8")
            for m in re.finditer(r'moduleFeature\(\s*"(' + ID + r')"\s*\)', text):
                found.add(m.group(1), "android", path, line_at(text, m.start()), "moduleFeature()")
            for m in re.finditer(r'["\']module\.(?!(?:kt|java|xml))(' + ID + r')["\']', text):
                found.add(m.group(1), "android", path, line_at(text, m.start()), "module.<id> literal")
            # A module descriptor that names its flag via the same file's `override val id`
            # (TaskWorkspaceModule, VoiceModule, KnowledgeModule, ...): moduleFeature(id) is not a literal.
            for m in android_descriptor_id_matches(text):
                found.add(m.group(1), "android", path, line_at(text, m.start()), "module descriptor feature")
            if path.name == "ModuleRegistry.kt":
                for m in re.finditer(r'^\s*[A-Za-z0-9_]+\("(' + ID + r')"\)', text, re.M):
                    found.add(m.group(1), "android", path, line_at(text, m.start()), "HubModule enum")

    # HarmonyOS: HubModules.ts is the canonical list; the scan also covers every literal in main source.
    for path in files("harmony/entry/src/main", ".ts", ".ets"):
        text = path.read_text(encoding="utf-8")
        for m in re.finditer(r'["\'`]module\.(?!(?:ts|ets|json))(' + ID + r')["\'`]', text):
            kind = "HubModules constant" if path.name == "HubModules.ts" else "module.<id> literal"
            found.add(m.group(1), "harmony", path, line_at(text, m.start()), kind)

    # Apple: hub-gated ModuleDescriptor ids and module.<id> literals in production sources.
    for path in files("apple", ".swift"):
        text = path.read_text(encoding="utf-8")
        for m in re.finditer(r'ModuleDescriptor\(\s*id:\s*"(' + ID + r')"', text):
            found.add(m.group(1), "apple", path, line_at(text, m.start()), "ModuleDescriptor")
        for m in re.finditer(r'["\']module\.(' + ID + r')["\']', text):
            found.add(m.group(1), "apple", path, line_at(text, m.start()), "module.<id> literal")

    return found


def read(path):
    return (ROOT / path).read_text(encoding="utf-8")


def go_body(text, signature):
    """The body of the Go function whose declaration starts with signature (after "func "), or None."""
    m = re.search(r"\nfunc " + signature + r"[^\n]*\{\n(.*?)\n\}\n", text, re.S)
    return m.group(1) if m else None


def registered_features(text):
    """Ids from modules = append(modules, name{}) registrations whose own Info declares matching ID and Feature."""
    for name in re.findall(r"modules\s*=\s*append\(modules,\s*(\w+)\{\}\)", text):
        body = go_body(text, rf"\({name}\) Info\(\) modapi\.Info") or ""
        identity = re.search(r'\bID:\s*"(' + ID + r')"', body)
        if identity and re.search(r'\bFeature:\s*"module\.' + re.escape(identity.group(1)) + '"', body):
            yield identity.group(1)


def manifest_ids():
    ids = set()
    for manifest in (ROOT / "server/internal/modules").glob("*/module.json"):
        info = json.loads(manifest.read_text(encoding="utf-8"))
        if info.get("feature") == "module." + info.get("id", ""):
            ids.add(info["id"])
    return ids


def built_in_feature_ids():
    """Ids of registrations appended in server/internal/modules/all whose Info declares matching ID and Feature.

    A Feature literal in an unregistered type is not a sender: deleting the registration (the init append) must drop
    the id from this set, which the deletion proof relies on. Ids whose Info lives in another package arrive through
    that package's module.json; extension-supplied ids arrive through modapi.ExtensionModules below.
    """
    ids = set()
    for path in (ROOT / "server/internal/modules/all").glob("*.go"):
        if path.name.endswith("_test.go"):
            continue
        ids.update(registered_features(path.read_text(encoding="utf-8")))
    return ids


def modapi_list(function_name):
    """The quoted module ids in a modapi.Extension*/ClientModules function body."""
    text = read("server/internal/modapi/modapi.go")
    signature = r"func " + function_name + r"\(\) (?:\[\]ExtensionModule|\[\]string) \{"
    m = re.search(signature + r"([\s\S]*?)\n\}", text)
    if not m:
        return set()
    body = m.group(1)
    return set(re.findall(r'\{\s*ID:\s*"(' + ID + r')"', body)) | set(re.findall(r'"(' + ID + r')"', body))


MANAGER_FEATURES = "server/internal/assistant/modules.go"
SETTINGS = "server/internal/assistant/settings"


def alias_projected():
    """({ids}, [unread]): the built-in module aliases whose module.<id> flag the manager adds while the alias's verified
    provider runs (#30917). moduleFeatures (assistant/modules.go) passes its features through
    ModuleChanges.Features (settings/module_projection.go), which appends "module."+id for every alias the extension
    manager reports loaded; that manager projects settings.BuiltinModuleAliases, handed to it in assistant/main.go.
    With a link of that chain gone, no id comes from here; unread names list entries the scan could not resolve."""
    features = go_body(read(MANAGER_FEATURES), r"\(\w+ \*Service\) moduleFeatures\(\)") or ""
    projection = go_body(read(SETTINGS + "/module_projection.go"), r"\(\w+ \*ModuleChanges\) Features\(") or ""
    if ".moduleChanges.Features(" not in features or "ProjectAliases(" not in projection \
            or not re.search(r"range view\.Loaded\b", projection) or not re.search(r'"module\."\s*\+\s*id\b', projection) \
            or not re.search(r"BuiltinModuleAliases:\s*settings\.BuiltinModuleAliases\(\)", read("server/internal/assistant/main.go")):
        return set(), ["the alias projection chain (assistant/modules.go, settings/module_projection.go, assistant/main.go)"]
    aliases = go_body(read(SETTINGS + "/module_switch.go"), r"BuiltinModuleAliases\(") or ""
    if not re.search(r"for _, (\w+) := range modapi\.ExtensionAliases\(\) \{\s*ids = append\(ids, string\(\1\.ID\)\)", aliases):
        return set(), ["BuiltinModuleAliases in " + SETTINGS + "/module_switch.go"]
    body = go_body(read("server/internal/modapi/modapi.go"), r"ExtensionAliases\(") or ""
    entries = re.findall(r"\{ID:\s*([^,]+),", body)
    ids, unread = set(), []
    for entry in entries:
        literal = re.fullmatch(r'"(' + ID + r')"', entry.strip())
        if literal:
            ids.add(literal.group(1))
        else:
            unread.append(entry.strip())
    if not entries:
        unread.append("modapi.ExtensionAliases")
    return ids, unread


def client_only():
    text = read("server/internal/modapi/modapi.go")
    body = re.search(r"func ClientModules\(\) \[\]string \{\s*return \[\]string\{([^}]*)\}", text)
    return set(re.findall(r'"(' + ID + r')"', body.group(1))) if body else set()


def host_projected():
    """Host authority projections that replace a compiled flag (the Health claim projection).

    Returns (ids, unread). The health flag is removed and re-added from healthhost's claim authority in
    assistant.moduleFeatures; if that chain changes, the scan says so instead of silently dropping the sender.
    """
    ids, unread = set(), []
    try:
        health_host = read("server/internal/healthhost/healthhost.go")
        provider = read("server/internal/healthhost/provider.go")
        manager = read(MANAGER_FEATURES)
    except OSError:
        return ids, ["health host projection files"]
    if (re.search(r'const ModuleID\s*=\s*"health"', health_host)
            and re.search(r'"module\."\s*\+\s*ModuleID', provider)
            and "healthhost.ProjectModuleFeatures(" in manager):
        ids.add("health")
    else:
        unread.append("health host projection (healthhost/*, assistant/modules.go)")
    return ids, unread


def announced():
    """Ids the server's built-in/extension/alias/host sources announce (ClientModules is checked separately)."""
    aliases, _ = alias_projected()
    hosts, _ = host_projected()
    return (manifest_ids() | built_in_feature_ids() | modapi_list("ExtensionModules")
            | aliases | hosts)


def load_allowlist(path=ALLOWLIST):
    """Validated compatibility entries keyed by module id; malformed data raises ValueError."""
    try:
        data = json.loads(Path(path).read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}
    entries = data.get("entries") if isinstance(data, dict) else None
    if not isinstance(entries, list):
        raise ValueError(f"{path}: expected an \"entries\" list")
    allowed = {}
    for index, entry in enumerate(entries):
        if not isinstance(entry, dict):
            raise ValueError(f"{path}: entries[{index}] must be an object")
        flag = entry.get("flag")
        reason = entry.get("reason")
        earliest = entry.get("earliest_remove_version")
        if not isinstance(flag, str) or not re.fullmatch(r"module\.(" + ID + r")", flag):
            raise ValueError(f"{path}: entries[{index}].flag must be \"module.<id>\"")
        if not isinstance(reason, str) or not reason.strip():
            raise ValueError(f"{path}: entries[{index}].reason must state why the old-server dependency stays")
        if not isinstance(earliest, str) or not VERSION_RE.fullmatch(earliest):
            raise ValueError(f"{path}: entries[{index}].earliest_remove_version must look like v0.30.0")
        mid = flag.split(".", 1)[1]
        if mid in allowed:
            raise ValueError(f"{path}: duplicate entry for {flag}")
        allowed[mid] = {"flag": flag, "reason": reason.strip(), "earliest": earliest}
    return allowed


def classify(gated_ids, known_ids, allowlist):
    """Return (missing, stale): missing flags with no sender and no valid allowance; stale allowlist entries."""
    missing = sorted(mid for mid in gated_ids if mid not in known_ids and mid not in allowlist)
    stale = []
    for mid, entry in sorted(allowlist.items()):
        if mid in known_ids or mid not in gated_ids:
            why = "the server now emits it" if mid in known_ids else "no client gates on it anymore"
            stale.append(f"{entry['flag']}: stale allowlist entry ({why}); remove it from scripts/ci/module_flag_allowlist.json")
    return missing, stale


def format_missing(missing, gated):
    lines = ["module flag(s) a client gates on but no hub source emits them:"]
    for mid in missing:
        lines.append(f"  module.{mid}")
        for platform, path, line, kind in sorted(set(gated[mid])):
            lines.append(f"    {platform} {path}:{line} ({kind})")
        lines.append("    give the server module a Feature in its manifest/registration, add it to "
                     "modapi.ExtensionModules/ExtensionAliases/ClientModules, or add a time-boxed compatibility entry to "
                     "scripts/ci/module_flag_allowlist.json with the reason and earliest removable version")
    return "\n".join(lines)


class ModuleFlags(unittest.TestCase):
    def test_the_scan_sees_the_gated_modules(self):
        self.assertTrue(gated(), "no gated module found: the patterns in this test no longer match the clients")
        self.assertTrue(client_only(), "modapi.ClientModules was not found")
        self.assertTrue(modapi_list("ExtensionModules"), "modapi.ExtensionModules was not found")

    def test_every_gated_module_is_announced(self):
        aliases, unread_aliases = alias_projected()
        self.assertEqual([], unread_aliases, "the scan could not read the built-in module aliases "
                                            "(settings.BuiltinModuleAliases): update alias_projected in this test")
        hosts, unread_hosts = host_projected()
        self.assertEqual([], unread_hosts, "the scan could not read the host module projection chain: "
                                           "update host_projected in this test")
        known = (manifest_ids() | built_in_feature_ids() | modapi_list("ExtensionModules")
                 | aliases | client_only() | hosts)
        allowlist = load_allowlist()
        missing, stale = classify(gated(), known, allowlist)
        self.assertEqual([], stale, "\n".join(stale))
        self.assertEqual([], missing, format_missing(missing, gated()))

    def test_extension_modules_are_emitters(self):
        # office moved to an installed extension but is still gated by the Web descriptor.
        self.assertIn("office", modapi_list("ExtensionModules"))
        self.assertIn("recording", modapi_list("ExtensionModules"))

    def test_clients_each_name_a_flag(self):
        gated_ids = gated()
        for mid in ("mail", "health", "external-review", "personal-todos", "screen-share", "weekly-review"):
            self.assertIn(mid, gated_ids, f"the scan no longer sees {mid} on a client")
        for mid in ("task-workspace", "voice", "knowledge-ui"):
            sites = gated_ids.get(mid, [])
            self.assertTrue(
                any(platform == "android" and kind == "module descriptor feature"
                    for platform, _path, _line, kind in sites),
                f"{mid} Android descriptor (moduleFeature(id)) missing from the scan: {sites}",
            )
        platforms = {site[0] for sites in gated_ids.values() for site in sites}
        self.assertEqual({"web", "android", "harmony", "apple"}, platforms)

    def test_android_descriptor_feature_id_association(self):
        source = (
            'class VoiceModule : PersonaModule {\n'
            '    override val id = "voice"\n'
            '    override val feature = ModuleRegistry.moduleFeature(id)\n'
            '}\n'
        )
        matches = android_descriptor_id_matches(source)
        self.assertEqual(["voice"], [m.group(1) for m in matches])
        self.assertEqual(2, source.count("\n", 0, matches[0].start()) + 1)
        # Without the feature override, an id declaration alone is not a gated dependency.
        self.assertEqual([], android_descriptor_id_matches('override val id = "voice"\n'))

    def test_registered_metadata_needs_the_matching_feature(self):
        source = """
func (example) Info() modapi.Info {
    return modapi.Info{ID: "sample", Feature: "module.sample"}
}
func init() { modules = append(modules, example{}) }
"""
        self.assertEqual(["sample"], list(registered_features(source)))
        self.assertEqual([], list(registered_features(source.replace("module.sample", "module.wrong"))))
        self.assertEqual([], list(registered_features(source.replace("example{}", "other{}"))))

    def test_no_id_is_both_built_in_and_client_only(self):
        self.assertEqual(set(), announced() & client_only(),
                         "a built-in server module is still in modapi.ClientModules")

    def test_allowlist_classification(self):
        gated_ids = {"old", "served", "gone"}
        known = {"served"}
        allowlist = {
            "old": {"flag": "module.old", "reason": "old servers", "earliest": "v0.31.0"},
            "served": {"flag": "module.served", "reason": "stale", "earliest": "v0.31.0"},
            "unused": {"flag": "module.unused", "reason": "stale", "earliest": "v0.31.0"},
        }
        missing, stale = classify(gated_ids, known, allowlist)
        self.assertEqual(["gone"], missing)
        self.assertEqual(2, len(stale))
        self.assertTrue(any("served" in s and "now emits" in s for s in stale))
        self.assertTrue(any("unused" in s and "no client" in s for s in stale))

    def test_allowlist_file_validation(self):
        valid = '{"entries": [{"flag": "module.old", "reason": "old hub", "earliest_remove_version": "v0.31.0"}]}'
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "allow.json"
            path.write_text(valid)
            self.assertEqual({"old"}, set(load_allowlist(path)))
            for bad in (
                '{"entries": [{"flag": "old", "reason": "x", "earliest_remove_version": "v0.31.0"}]}',
                '{"entries": [{"flag": "module.old", "reason": "", "earliest_remove_version": "v0.31.0"}]}',
                '{"entries": [{"flag": "module.old", "reason": "x", "earliest_remove_version": "0.31"}]}',
                '{"entries": [{"flag": "module.old", "reason": "x", "earliest_remove_version": "v0.31.0"},'
                '{"flag": "module.old", "reason": "y", "earliest_remove_version": "v0.32.0"}]}',
            ):
                path.write_text(bad)
                with self.assertRaises(ValueError):
                    load_allowlist(path)


if __name__ == "__main__":
    unittest.main()
