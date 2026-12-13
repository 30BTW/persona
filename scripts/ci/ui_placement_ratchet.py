#!/usr/bin/env python3
"""Check public Core placement parity, migrated Web actions and legacy defaults (#28869).

ui_placement_regions.json inventories the current hosts by region. When a Web region adopts the
typed placement API, list the exact TSX hosts at that boundary and change its status to migrated.
Keep the shared page hosts in pending regions until the corresponding action sets adopt the API.
Native host paths record where each client can migrate.

Form descendants stay local. For a host-owned control that must remain reachable, put
{/* ui-placement-ok: reason */} immediately before its JSX element (a line comment works in code).
Keep the exception at the control. The scan recognizes the repo's JSX controls and literal menu
rows. It complements the typed container and binding tests.

Legacy entries are identified by their keys, so swapping one default for another also fails.
Move new defaults to placements. Use --update to drop entries that have gone away.
"""
import argparse
from collections import Counter, defaultdict
import json
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ratchet_base  # noqa: E402
import ui_placement_parity as parity  # noqa: E402
from ui_placement_parity import PlacementError  # noqa: E402

ROOT = ratchet_base.source_root(__file__)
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
    "server/internal/builtinext/cache_monitor.go": "CacheMonitorID",
    "server/internal/modules/cache-monitor/view.go": "OverviewID",
    "web/src/lib/personal-todos-address.ts": "PERSONAL_TODOS_PAGE",
}
GO_ROOT = "server/internal"
MANIFEST_ROOT = "integrations"
MANIFEST_NAMES = {"persona-extension.json", "persona-plugin.json"}
RAW_TAGS = {"button", "Button", "IconButton", "Menu", "MenuItem", "DropdownMenuItem", "DropdownMenu.Item"}
ITEM_ROLES = {"menuitem", "menuitemcheckbox", "menuitemradio"}

# Only the lexemes needed to recognize JSX openings, literal collections and named object fields.
LEXEME = re.compile(
    r'(?P<comment>//[^\n]*|/\*[\s\S]*?\*/)'
    r"""|"(?:\\.|[^"\\\n])*"|(?<!\w)'(?:\\.|[^'\\\n])*'|\x60(?:\\[\s\S]|[^\\\x60])*\x60"""
    r"|[\w$.-]+|[^\s]"
)
NAME = re.compile(r"[A-Za-z_$][\w$.-]*")
ID = r"""["']([\w:/.-]+)["']"""
ARRAY = r"\[\s*(?:" + ID + r"\s*(?:,\s*" + ID + r"\s*)*,?)?\s*\]"
LINE_EXEMPTION = re.compile(r"\s*//\s*ui-placement-ok:[ \t]*\S[^\n]*\n\s*")
BLOCK_EXEMPTION = re.compile(r"\s*/\*\s*ui-placement-ok:\s*[^*\s][^*]*\*/\s*")


def object_json(text, path):
    try:
        data = json.loads(text)
    except json.JSONDecodeError as error:
        raise PlacementError(f"{path}: {error}") from error
    if not isinstance(data, dict):
        raise PlacementError(f"{path}: expected a JSON object")
    return data


def parse_baseline(text):
    baseline = object_json(text, BASELINE_REL)
    for path, entries in baseline.items():
        if not isinstance(entries, dict) or any(type(n) is not int or n < 1 for n in entries.values()):
            raise PlacementError(f"{BASELINE_REL}: expected positive finding counts for {path}")
    return baseline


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


def migrated_hosts(regions):
    return {path for region in regions.values() if region["status"] == "migrated" for path in region["hosts"]["web"]}


def required_sources(active):
    return set(LEGACY_LISTS) | active | {SIDEBAR_CATALOG}


def source_without_comments(text):
    """Keep string literals and line positions while ignoring actual source comments."""
    return re.sub(LEXEME, lambda token: re.sub(r"[^\n]", " ", token[0]) if token.lastgroup == "comment" else token[0], text)


def tokens(text):
    return [match for match in LEXEME.finditer(text) if match.lastgroup != "comment"]


def closing_tokens(words):
    stack, ends = [], {}
    for i, word in enumerate(words):
        if word in ("(", "[", "{"):
            stack.append(i)
        elif stack and word == {"(": ")", "[": "]", "{": "}"}[words[stack[-1]]]:
            ends[stack.pop()] = i
    return ends


def object_fields(words, ends, names):
    """Yield the direct named fields of brace literals, skipping nested values."""
    for start, end in ends.items():
        if words[start] != "{":
            continue
        fields = {}
        field = start + 1
        while field < end:
            delimiter = field
            while delimiter < end and words[delimiter] != ",":
                delimiter = ends.get(delimiter, delimiter) + 1
            if field + 2 < delimiter and words[field] in names and words[field + 1] == ":":
                fields[words[field]] = words[field + 2:delimiter]
            field = delimiter + 1
        if fields:
            yield start, fields


def tag_end(words, ends, start):
    """Read a JSX opening's attributes and literal role, including brace-wrapped strings."""
    at, role = start, None
    while at < len(words):
        word = words[at]
        if word == ">" or (word == "/" and words[at + 1:at + 2] == [">"]):
            return at, role
        if word == "{" and at in ends:
            at = ends[at] + 1
            continue
        if not NAME.fullmatch(word):
            break
        at += 1
        if words[at:at + 1] != ["="]:
            continue
        value = at + 1
        at = ends.get(value, value) + 1
        if word == "role":
            literal = words[value:at]
            if literal[:1] == ["{"]:
                literal = literal[1:-1]
            if len(literal) == 1 and literal[0][0] in "'\"":
                role = literal[0][1:-1]
    return None, None


def exempt(text, lexed, at):
    previous = lexed[at - 1].end() if at else 0
    gap = text[previous:lexed[at].start()]
    if at >= 2 and [lexed[at - 2][0], lexed[at - 1][0]] == ["{", "}"]:
        gap = text[lexed[at - 2].end():lexed[at - 1].start()] if not gap.strip() else gap
    return bool(LINE_EXEMPTION.fullmatch(gap) or BLOCK_EXEMPTION.fullmatch(gap))


def exemption_growth(path, previous, source):
    def count(text):
        return sum(1 for token in LEXEME.finditer(text) if token.lastgroup == "comment" and
                   (LINE_EXEMPTION.fullmatch(token[0] + "\n") or BLOCK_EXEMPTION.fullmatch(token[0])))

    added = count(source) - count(previous)
    return [f"{path}: adds {added} ui-placement-ok exemption(s); use the registered placement slot"] if added > 0 else []


def raw_actions(text):
    lexed = tokens(text)
    words = [match[0] for match in lexed]
    ends = closing_tokens(words)
    form_start = None
    forms, findings = [], defaultdict(list)
    for at, word in enumerate(words[:-1]):
        if word != "<" or lexed[at].end() != lexed[at + 1].start():
            continue
        if words[at + 1:at + 4] == ["/", "form", ">"]:
            if form_start is not None:
                forms.append((form_start, at))
                form_start = None
            continue
        tag = words[at + 1]
        if not NAME.fullmatch(tag) or (at and lexed[at - 1].end() == lexed[at].start()
                                      and NAME.fullmatch(words[at - 1]) and words[at - 1] != "return"):
            continue  # Skip fragments, closing tags and TypeScript type arguments.
        end, role = tag_end(words, ends, at + 2)
        if end is None:
            continue
        if tag == "form" and words[end] == ">":
            form_start = at
        if form_start is None and (tag in RAW_TAGS or role in ITEM_ROLES) and not exempt(text, lexed, at):
            key = f"raw/{role}" if role in ITEM_ROLES else f"raw/<{tag}>"
            findings[key].append(text.count("\n", 0, lexed[at].start()) + 1)
    for at, fields in object_fields(words, ends, {"key", "label", "onSelect"}):
        # Persona's Menu consumes data rows with these fields. A literal key distinguishes a row
        # from a type declaration or an arbitrary onSelect callback.
        if (len(fields) == 3 and re.fullmatch(ID, "".join(fields["key"]))
                and not any(start < at < end for start, end in forms) and not exempt(text, lexed, at)):
            findings["raw/MenuItem row"].append(text.count("\n", 0, lexed[at].start()) + 1)
    return findings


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
    parts = Path(path).parts
    if {"testdata", "vendor", "node_modules"}.intersection(parts):
        return False
    return (
        (path.startswith(GO_ROOT + "/") and path.endswith(".go")
         and not path.endswith("_test.go"))
        or (path.startswith(MANIFEST_ROOT + "/") and parts[-1] in MANIFEST_NAMES)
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
    return findings


def findings_for(path, text, active):
    findings = legacy_defaults(path, text) if legacy_source(path) else {}
    if path in active:
        findings.update(raw_actions(text))
    return findings


def counts(findings):
    return Counter({key: len(lines) for key, lines in findings.items()})


def held(path, baseline, base_source, base_active):
    """Hold each finding to the lower of its baseline or its actual count at the base."""
    return Counter(baseline) & counts(findings_for(path, base_source, base_active))


def violations(path, findings, limit):
    messages = []
    for key, number in sorted((counts(findings) - Counter(limit)).items()):
        line = sorted(findings[key])[-number]
        hint = "Use the registered placement slot." if key.startswith("raw/") else "Publish new defaults through placements."
        messages.append(f"{path}:{line}: {key} exceeds its UI placement baseline by {number}. {hint}")
    return messages


def baseline_raises(before, after):
    return [f"{BASELINE_REL}: {path}: baseline grows for {key}"
            for path, entries in sorted(after.items())
            for key in sorted(Counter(entries) - Counter(before.get(path, {})))]


def scan(root, active):
    paths = required_sources(active) | {p for p in LEGACY_CONSTANTS if (root / p).is_file()}
    for directory, pattern in [(GO_ROOT, "*.go"), (MANIFEST_ROOT, "persona-*.json")]:
        paths.update(rel for p in (root / directory).rglob(pattern)
                     if legacy_source(rel := p.relative_to(root).as_posix()))
    return {path: findings_for(path, (root / path).read_text(encoding="utf-8"), active) for path in sorted(paths)}


def parity_paths(root):
    views = {file.relative_to(root).as_posix() for file in (root / parity.WEB_VIEWS).rglob("*-placements.ts")}
    catalog = {path for file in (root / parity.CATALOG).glob("*.go")
               if parity.catalog_source(path := file.relative_to(root).as_posix())}
    return parity.SOURCES | views | catalog


def parity_failures(sources):
    return parity.failures({path: text if path == parity.BEHAVIOR else source_without_comments(text)
                            for path, text in sources.items()})


def check_parity(root):
    return parity_failures({p: (root / p).read_text(encoding="utf-8") for p in sorted(parity_paths(root))})


def check(root, base_ref=None, update=False):
    path = root / BASELINE_REL
    baseline = parse_baseline(path.read_text(encoding="utf-8"))
    regions = parse_regions((root / REGIONS_REL).read_text(encoding="utf-8"))
    active = migrated_hosts(regions)
    actual = scan(root, active)
    limits = baseline
    problems = check_parity(root)
    base = ratchet_base.resolve(root, base_ref)
    if base:
        previous = base.texts([BASELINE_REL, REGIONS_REL])
        if BASELINE_REL in previous:
            prior = parse_baseline(previous[BASELINE_REL])
            problems.extend(baseline_raises(prior, baseline))
            previous_active = migrated_hosts(parse_regions(previous[REGIONS_REL]))
            problems.extend(f"{REGIONS_REL}: {p} loses its migrated guard" for p in sorted(previous_active - active)
                            if (root / p).is_file())
            changed = base.texts(actual.keys() & base.changed())
            limits = dict(baseline)
            for path in sorted(active & base.changed()):
                problems.extend(exemption_growth(path, changed.get(path, ""), (root / path).read_text(encoding="utf-8")))
            for p, source in changed.items():
                if legacy_source(p) or p in previous_active:
                    limits[p] = held(p, baseline.get(p, {}), source, previous_active)
    for p, entries in actual.items():
        problems.extend(violations(p, entries, limits.get(p, {})))
    if update and not problems:
        reduced = {p: dict(counts(entries)) for p, entries in actual.items() if entries}
        path.write_text(json.dumps(reduced, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    if not problems:
        print(f"UI placement ratchet: {len(regions)} regions, {len(active)} migrated Web hosts, 0 violations")
    return problems


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, default=ROOT, help="repository root")
    parser.add_argument("--base", help="hold changes to this merge base (default: CI_BASE_SHA when set)")
    parser.add_argument("--update", action="store_true", help="lower the baseline")
    args = parser.parse_args(argv)
    try:
        problems = check(args.root, args.base, args.update)
    except (OSError, PlacementError, ratchet_base.BaseError) as error:
        print(error, file=sys.stderr)
        return 2
    if problems:
        print("\n".join(problems), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
