"""Check public Core placement parity, migrated Web actions and legacy defaults (#28869).

The region inventory bounds raw actions. Frozen inline exemptions cover Web Core
independently of region status. Use --update only to retire existing allowances.
"""
import argparse
from collections import Counter, defaultdict
import json
from pathlib import Path
import re
import sys

import ratchet_base
from . import parity
from .parity import PlacementError
from .exemptions import CLASSIFICATION, FROZEN, MARKER, TARGET, core_web, raw_actions, web_findings, web_source
from .lexical import ARRAY, ID, closing_tokens, object_fields, source_without_comments, tokens

ROOT = ratchet_base.source_root()
BASELINE_REL = "scripts/ci/ui_placement_baseline.json"
REGIONS_REL = "scripts/ci/ui_placement_regions.json"
SIDEBAR = "web/src/lib/sidebar-pages.ts"
SIDEBAR_CATALOG = "web/src/views/SidebarParts.tsx"
OVERVIEW = "web/src/lib/overview-cards.ts"
LEGACY_LISTS = {
    SIDEBAR: {"TOP_PAGES": r"new\s+Set(?:<string>)?\s*\(\s*({array})\s*\)"},
    OVERVIEW: {"SECTIONS": r"({array})(?:\s+as\s+const)?", "ALWAYS_SHOWN": r"({array})"},
}
LEGACY_CONSTANTS = {
    "web/src/lib/personal-todos-address.ts": "PERSONAL_TODOS_PAGE",
}
EXTENSIONS = "server/extensions"
CACHE_MONITOR = f"{EXTENSIONS}/cache-monitor/manifest.json"
GO_ROOT = "server/internal"
MANIFEST_ROOT = "integrations"
MANIFEST_NAMES = {"persona-extension.json", "persona-plugin.json"}


def object_json(text, path):
    try:
        data = json.loads(text)
    except json.JSONDecodeError as error:
        raise PlacementError(f"{path}: {error}") from error
    if not isinstance(data, dict):
        raise PlacementError(f"{path}: expected a JSON object")
    return data


def parse_baseline(text, source=BASELINE_REL):
    baseline = object_json(text, source)
    for path, entries in baseline.items():
        if not isinstance(entries, dict) or any(type(n) is not int or n < 1 for n in entries.values()):
            raise PlacementError(f"{source}: expected positive finding counts for {path}")
        if any(key.startswith((MARKER, TARGET)) != (source == FROZEN) for key in entries):
            raise PlacementError(f"{source}: misplaced UI placement allowance for {path}")
    return baseline


def limits_for(config, initial_sources=None):
    """Only the introducing change can freeze debt, and only from the base's own sources."""
    limits = parse_baseline(config[BASELINE_REL])
    if initial_sources is None:
        frozen = parse_baseline(config[FROZEN], FROZEN)
    else:
        covers = core_web(config[CLASSIFICATION])
        frozen = {path: counts(web_findings(text)) for path, text in initial_sources.items()
                  if covers(path) and MARKER in text}
    for path, entries in frozen.items():
        limits.setdefault(path, {}).update(entries)
    return limits


def parse_regions(text):
    regions = object_json(text, REGIONS_REL)
    if not regions:
        raise PlacementError(f"{REGIONS_REL}: the host inventory is empty")
    for name, region in regions.items():
        if region["status"] not in {"pending", "migrated"}:
            raise PlacementError(f"{REGIONS_REL}: {name} must be pending or migrated")
        web = region["hosts"].get("web", [])
        if region["status"] == "migrated" and (not web or any(
            not path.startswith("web/src/") or not path.endswith(".tsx") or ".." in Path(path).parts for path in web
        )):
            raise PlacementError(f"{REGIONS_REL}: {name} needs explicit Web TSX hosts")
    return regions


def migrated_web_hosts(regions):
    return {path for region in regions.values() if region["status"] == "migrated" for path in region["hosts"]["web"]}


def native_action_builders(regions):
    """Only named builders in migrated regions opt into native action checks."""
    builders = defaultdict(set)
    for name, region in regions.items():
        for file, scopes in region.get("nativeActionBuilders", {}).items():
            hosts = {path for paths in region["hosts"].values() for path in paths if Path(path).name == file}
            if (region["status"] != "migrated" or len(hosts) != 1 or not file.endswith((".swift", ".kt", ".ets"))
                    or not isinstance(scopes, list) or not scopes or not all(isinstance(s, str) and s for s in scopes)):
                raise PlacementError(f"{REGIONS_REL}: {name} needs one migrated native host and builders for {file}")
            builders[hosts.pop()].update(scopes)
    return builders


def required_sources(active):
    return active | {*LEGACY_LISTS, *LEGACY_CONSTANTS, SIDEBAR_CATALOG, CACHE_MONITOR}


def legacy_list(source, path, name, shape):
    pattern = r"\bconst\s+" + name + r"\b[^=\n]*=\s*" + shape.replace("{array}", ARRAY) + r"\s*;"
    match = re.search(pattern, source)
    if match is None:
        raise PlacementError(f"{path}: keep {name} a static list while the legacy feed is active")
    line = source.count("\n", 0, match.start()) + 1
    return {f"{name}/{entry[1:-1]}": [line] for entry in re.findall(r"""["'][\w:/.-]+["']""", match[1])}


def legacy_source(path):
    if path in LEGACY_LISTS or path in LEGACY_CONSTANTS or path == SIDEBAR_CATALOG:
        return True
    file = Path(path)
    if {"testdata", "vendor", "node_modules"}.intersection(file.parts):
        return False
    return (
        (path.startswith(GO_ROOT + "/") and path.endswith(".go")
         and not path.endswith("_test.go"))
        or (path.startswith(MANIFEST_ROOT + "/") and file.name in MANIFEST_NAMES)
        or (file.name == "manifest.json" and file.parent.parent.as_posix() == EXTENSIONS)
    )


def has_legacy_placement(text):
    return "overview_card" in text or "nav_page" in text


def legacy_defaults(path, text):
    findings = defaultdict(list)
    if path in LEGACY_LISTS or path in LEGACY_CONSTANTS:
        source = source_without_comments(text)
        for name, shape in LEGACY_LISTS.get(path, {}).items():
            findings.update(legacy_list(source, path, name, shape))
        if path in LEGACY_CONSTANTS:
            name = LEGACY_CONSTANTS[path]
            match = re.search(r"\b" + name + r"\s*=\s*" + ID, source)
            if match is None:
                raise PlacementError(f"{path}: keep the legacy {name} a literal ID")
            findings[f"{name}/{match[1]}"].append(source.count("\n", 0, match.start()) + 1)
    if path == SIDEBAR_CATALOG:
        lexed = tokens(text)
        words = [match[0] for match in lexed]
        for at, fields in object_fields(words, closing_tokens(words), {"k", "top"}):
            if fields.get("top") != ["true"]:
                continue
            key = "".join(fields.get("k", [])).strip("'\"")
            # The personal to-dos split contributes top via a guarded spread.
            if not key and words[at - 10:at] == ["split", "&", "&", "m.key", "=", "=", "=", "PERSONAL_TODOS_PAGE", "&", "&"]:
                key = "PERSONAL_TODOS_PAGE"
            findings[f"top/{key or '(missing key)'}/true"].append(text.count("\n", 0, lexed[at].start()) + 1)
    if path.endswith(".go") and has_legacy_placement(text):
        lexed = tokens(text)
        words = [match[0] for match in lexed]
        for at, fields in object_fields(words, closing_tokens(words), {"ID", "Placement", "Group"}):
            placement = "".join(fields.get("Placement", [])).strip('"\x60')
            if placement == "overview_card" or (placement == "nav_page" and fields.get("Group", ["nil"]) != ["nil"]):
                entry = "".join(fields.get("ID", [])).strip('"\x60') or "(missing ID)"
                findings[f"{placement}/{entry}"].append(text.count("\n", 0, lexed[at].start()) + 1)
    if path.endswith(".json"):
        manifest = object_json(text, path)
        for entry in manifest.get("contributes", {}).get("ui", []):
            placement = entry.get("placement")
            # A legacy sidebar promotes grouped extension pages. Ungrouped pages stay under More.
            if placement == "overview_card" or (placement == "nav_page" and entry.get("group")):
                findings[f"{placement}/{manifest['id']}/{entry['id']}"].append(1)
        if path == CACHE_MONITOR:
            # The migrated card (#31072) must keep its identity. Any other default still counts.
            card = "overview_card/cache-monitor/summary"
            if len(findings.pop(card, [])) != 1:
                raise PlacementError(f"{path}: expected exactly one {card}")
    return findings


def findings_for(path, text, active, covers, frozen):
    findings = legacy_defaults(path, text) if legacy_source(path) else {}
    if covers(path):
        findings.update(web_findings(text, path in active, frozen))
    return findings


def counts(findings):
    return Counter({key: len(lines) for key, lines in findings.items()})


def held(path, baseline, base_source, base_active, covers):
    """Hold each finding to the lower of its baseline or its actual count at the base."""
    return Counter(baseline) & counts(findings_for(path, base_source, base_active, covers, baseline))


def violations(path, findings, limit):
    messages = []
    for key, number in sorted((counts(findings) - Counter(limit)).items()):
        line = sorted(findings[key])[-number]
        if key.startswith(MARKER):
            hint = "New or reassigned inline exemptions are not allowed."
        elif key.startswith(("raw/", TARGET)):
            hint = "Use the registered placement slot."
        else:
            hint = "Publish new defaults through placements."
        messages.append(f"{path}:{line}: {key} exceeds its UI placement baseline by {number}. {hint}")
    return messages


def baseline_raises(before, after):
    return [f"{FROZEN if key.startswith((MARKER, TARGET)) else BASELINE_REL}: {path}: baseline grows for {key}"
            for path, entries in sorted(after.items())
            for key in sorted(Counter(entries) - Counter(before.get(path, {})))]


def scan(root, active, covers, limits):
    paths = required_sources(active)
    paths.update(rel for file in (root / "web/src").rglob("*") if covers(rel := file.relative_to(root).as_posix()))
    for pattern in (f"{GO_ROOT}/**/*.go", f"{MANIFEST_ROOT}/**/persona-*.json", f"{EXTENSIONS}/*/manifest.json"):
        paths.update(rel for p in root.glob(pattern)
                     if legacy_source(rel := p.relative_to(root).as_posix()))
    return {path: findings_for(path, (root / path).read_text(encoding="utf-8"), active, covers, limits.get(path, {}))
            for path in sorted(paths)}


def parity_paths(root):
    views = {file.relative_to(root).as_posix() for file in (root / parity.WEB_VIEWS).rglob("*-placements.ts")}
    catalog = {path for file in (root / parity.CATALOG).glob("*.go")
               if parity.catalog_source(path := file.relative_to(root).as_posix())}
    return parity.SOURCES | views | catalog


def parity_failures(sources):
    return parity.failures(sources)


def check_parity(root):
    return parity_failures({p: (root / p).read_text(encoding="utf-8") for p in sorted(parity_paths(root))})


def check(root, base_ref=None, update=False):
    baseline = limits_for({rel: (root / rel).read_text(encoding="utf-8") for rel in (BASELINE_REL, FROZEN)})
    covers = core_web((root / CLASSIFICATION).read_text(encoding="utf-8"))
    regions = parse_regions((root / REGIONS_REL).read_text(encoding="utf-8"))
    active = migrated_web_hosts(regions)
    native = native_action_builders(regions)
    actual = scan(root, active, covers, baseline)
    limits = baseline
    problems = check_parity(root)
    base = ratchet_base.resolve(root, base_ref)
    if base:
        previous = base.texts([BASELINE_REL, REGIONS_REL, FROZEN, CLASSIFICATION])
        if BASELINE_REL in previous:
            prior = limits_for(previous, base.texts(baseline) if FROZEN not in previous else None)
            problems.extend(baseline_raises(prior, baseline))
            previous_active = migrated_web_hosts(parse_regions(previous[REGIONS_REL]))
            previous_covers = core_web(previous[CLASSIFICATION])
            problems.extend(f"{REGIONS_REL}: {p} loses its migrated guard" for p in sorted(previous_active - active)
                            if (root / p).is_file())
            changed = actual.keys() & base.changed() & baseline.keys()
            sources = base.texts(changed)
            limits = dict(baseline)
            for p in changed:
                if p not in sources:
                    limits[p] = {}
                elif legacy_source(p) or p in previous_active or previous_covers(p):
                    limits[p] = held(p, baseline[p], sources[p], previous_active, previous_covers)
    for p, entries in actual.items():
        problems.extend(violations(p, entries, limits.get(p, {})))
    if update and not problems:
        reduced = {BASELINE_REL: {}, FROZEN: {}}
        for path, entries in actual.items():
            for key, count in counts(entries).items():
                rel = FROZEN if key.startswith((MARKER, TARGET)) else BASELINE_REL
                reduced[rel].setdefault(path, {})[key] = count
        for rel, entries in reduced.items():
            (root / rel).write_text(json.dumps(entries, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    if not problems:
        print(f"UI placement ratchet: {len(regions)} regions, {len(active)} migrated Web hosts, "
              f"{len(native)} native hosts with registered action builders, 0 violations")
    return problems


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, default=ROOT, help="repository root")
    parser.add_argument("--base", help="hold changes to this merge base (default: CI_BASE_SHA when set)")
    parser.add_argument("--update", action="store_true", help="lower the baseline")
    args = parser.parse_args(argv)
    try:
        problems = check(args.root, args.base, args.update)
    except (OSError, UnicodeDecodeError, PlacementError, ratchet_base.BaseError) as error:
        print(error, file=sys.stderr)
        return 2
    if problems:
        print("\n".join(problems), file=sys.stderr)
        return 1
    return 0
