"""Validate the build-time Core UI ledger against its runtime authorities (#28869)."""
from collections import Counter, defaultdict
from datetime import date, datetime, timezone
import json
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import ratchet_base
from ui_governance import parity
from ui_governance.lexical import ID, closing_tokens, literal, object_fields, source_without_comments, tokens


ROOT = ratchet_base.source_root()
LEDGER = Path("spec/ui-governance")
DOMAINS = {"conversation", "composer", "message", "navigation", "overview", "pages",
           "settings", "experiments", "system-surfaces"}
APPLE = {"ios", "macos", "watchos", "visionos"}
HOSTS = {"web", "apple", "android", "harmony"}
SETTINGS = "web/src/views/settings-v2/registry.ts"
COMPAT = "web/src/lib/settings/compat-routes.ts"
ROUTER = "web/src/lib/router.ts"
APP = "web/src/App.tsx"
MAIN = "web/src/main.tsx"
CATALOG = "web/src/lib/labs-catalog.ts"
LABS = "web/src/views/settings/Labs.tsx"
GO_LABS = "server/internal/assistantwire/ui_labs.go"
UI_LAB_SOURCE = "web/src/lib/ui-lab-source.ts"
HEALTH = "web/src/views/settings/HealthWorkspaceLab.tsx"
REGIONS = "scripts/ci/ui_placement_regions.json"
PROJECTIONS = parity.CATALOG + "testdata/public_projections.golden"
SOURCES = {SETTINGS, COMPAT, ROUTER, APP, MAIN, CATALOG, LABS, GO_LABS, UI_LAB_SOURCE, HEALTH,
           "web/src/admin/nav.ts", "web/package.json", "web/vite.config.ts", PROJECTIONS}
INPUT_DIRS = [str(LEDGER / folder) for folder in ("core", "hosts")] + ["web", "web/src/lib", parity.CATALOG.rstrip("/")]


def web_declaration(path):
    return re.fullmatch(r"web/(?:vite[^/]*\.config|src/lib/labs-[\w-]+)\.ts", path)


def relevant(path):
    return path in SOURCES or path.startswith(f"{LEDGER}/") or web_declaration(path)


def input_paths(files):
    """Only read the ledger and its source declarations, never the host implementations."""
    return SOURCES | {REGIONS, f"{LEDGER}/registry.schema.json", f"{LEDGER}/exceptions.json"} | {
        path for path in files if parity.catalog_source(path) or web_declaration(path)
        or re.fullmatch(r"spec/ui-governance/(core|hosts)/[^/]+\.json", path)}


def read_json(path):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError(f"{path}: duplicate key {key}")
            result[key] = value
        return result

    return json.loads(path.read_text(encoding="utf-8"), object_pairs_hook=unique)


def source(root, path):
    return source_without_comments((root / path).read_text(encoding="utf-8"))


def same(label, actual, expected):
    if actual != expected:
        raise ValueError(f"{label}: missing {sorted(expected - actual)}, unexpected {sorted(actual - expected)}")


def check_schema(schema):
    """Reject unsupported rules instead of silently ignoring new constraints."""
    if schema.get("$schema") != "https://json-schema.org/draft/2020-12/schema":
        raise ValueError("expected a draft 2020-12 registry schema")
    definitions = schema["$defs"]
    same("schema roots", {choice["$ref"] for choice in schema["oneOf"]},
         {"#/$defs/domain", "#/$defs/inventory", "#/$defs/exceptions"})
    allowed = {"$schema", "$defs", "$ref", "title", "description", "type", "properties", "additionalProperties",
               "required", "items", "uniqueItems", "minItems", "minProperties", "propertyNames", "enum", "const",
               "pattern", "oneOf"}
    pending = [schema, *definitions.values()]
    while pending:
        rule = pending.pop()
        if not isinstance(rule, dict) or rule.get("type") not in (None, "object", "array", "string", "boolean"):
            raise ValueError(f"invalid schema rule: {rule}")
        if unknown := rule.keys() - allowed:
            raise ValueError(f"unsupported schema keywords: {sorted(unknown)}")
        if "$ref" in rule and (len(rule) != 1 or rule["$ref"] not in {f"#/$defs/{key}" for key in definitions}):
            raise ValueError(f"expected a standalone local reference: {rule}")
        if "pattern" in rule:
            re.compile(rule["pattern"])
        for field in ("minItems", "minProperties"):
            if field in rule and (type(rule[field]) is not int or rule[field] < 0):
                raise ValueError(f"invalid schema {field}")
        if "uniqueItems" in rule and not isinstance(rule["uniqueItems"], bool):
            raise ValueError("invalid schema uniqueItems")
        if "oneOf" in rule and (not isinstance(rule["oneOf"], list) or not rule["oneOf"]):
            raise ValueError("invalid schema oneOf")
        for field in ("required", "enum"):
            if field in rule and (not isinstance(rule[field], list) or not rule[field]
                                  or not all(isinstance(item, str) for item in rule[field])
                                  or len(set(rule[field])) != len(rule[field])):
                raise ValueError(f"invalid schema {field}")
        pending.extend(rule.get("properties", {}).values())
        pending.extend(rule.get("oneOf", []))
        pending.extend(rule[key] for key in ("items", "propertyNames", "additionalProperties")
                       if key in rule and rule[key] is not False)
    return definitions


def validate(value, rule, definitions, path):
    """Apply only the JSON Schema vocabulary used by registry.schema.json."""
    if "$ref" in rule:
        return validate(value, definitions[rule["$ref"].removeprefix("#/$defs/")], definitions, path)
    if "type" in rule:
        types = {"object": dict, "array": list, "string": str, "boolean": bool}
        if not isinstance(value, types[rule["type"]]):
            raise ValueError(f"{path}: expected {rule['type']}")
    if ("enum" in rule and value not in rule["enum"]) or ("const" in rule and value != rule["const"]):
        raise ValueError(f"{path}: invalid value {value!r}")
    if "pattern" in rule and not re.search(rule["pattern"], value):
        raise ValueError(f"{path}: invalid format {value!r}")
    if isinstance(value, list):
        if len(value) < rule.get("minItems", 0):
            raise ValueError(f"{path}: empty list")
        for index, item in enumerate(value):
            validate(item, rule["items"], definitions, f"{path}[{index}]")
        if rule.get("uniqueItems") and len(value) != len(set(value)):
            raise ValueError(f"{path}: duplicate item")
    if isinstance(value, dict):
        missing = set(rule.get("required", [])) - value.keys()
        if missing or len(value) < rule.get("minProperties", 0):
            raise ValueError(f"{path}: missing {sorted(missing) or 'properties'}")
        for key, item in value.items():
            if "propertyNames" in rule:
                validate(key, rule["propertyNames"], definitions, path)
            child = rule.get("properties", {}).get(key, rule.get("additionalProperties"))
            if child is False:
                raise ValueError(f"{path}: unknown field {key}")
            if child is not None:
                validate(item, child, definitions, f"{path}.{key}")
    if "oneOf" in rule:
        matches = 0
        for choice in rule["oneOf"]:
            try:
                validate(value, choice, definitions, path)
            except ValueError:
                continue
            matches += 1
        if matches != 1:
            raise ValueError(f"{path}: invalid classification, owner or required policy fields")


def placements(root):
    """Use the public Go builder for membership and its tested projections for effective defaults."""
    catalog = root / parity.CATALOG
    sources = {str(path.relative_to(root)): source(root, path) for path in catalog.glob("recommendation*.go")
               if parity.catalog_source(str(path.relative_to(root)))}
    pairs = {(region, entry) for _, region, entries in parity.public_catalog(sources) for entry, *_ in entries}
    policies = defaultdict(dict)
    for line in (catalog / "testdata/public_projections.golden").read_text(encoding="utf-8").splitlines():
        scope, region, *entries = line.split()
        for item in entries:
            entry, visibility = item.split("=")
            policies[region, entry][scope] = visibility
    same("public recommendation vs Go projections", set(policies), pairs)
    expected = {(key.region, key.entry_id, f"{key.host}:{key.form_factor}", value.default_visibility)
                for key, value in parity.server_projection(sources).items() if value.supported}
    projected = {(region, entry, scope, visibility) for (region, entry), policy in policies.items()
                 if region.startswith("core/") and entry.startswith("core/") for scope, visibility in policy.items()}
    same("scoped Core defaults vs Go projections", projected, expected)
    return policies


def differences(label, actual, registered):
    return ({f"{label}: unregistered {name}" for name in actual - registered} |
            {f"{label}: missing {name}" for name in registered - actual})


def settings_problems(root, settings):
    text = source(root, SETTINGS)
    rows = parity.body(r"\bconst\s+V2_CATEGORIES\b[^=]*=\s*\[", text)
    categories = [parity.required(r"\bid\s*:\s*" + ID, row) for row in parity.parts(rows)]
    compat = source(root, COMPAT)
    groups = parity.body(r"\bconst\s+SETTINGS_CATEGORY_GROUPS\b[^=]*=\s*\{", compat)
    grouped = [name for _, group in parity.blocks(r":\s*\[", groups) for name in re.findall(ID, group)]
    registered = {entry["id"] for entry in settings["entries"]}
    problems = set()
    for label, names in (("V2_CATEGORIES", categories), ("SETTINGS_CATEGORY_GROUPS", grouped)):
        problems.update(differences(label, {f"settings:{name}" for name in names}, registered))
        if len(names) != len(set(names)):
            raise ValueError(f"duplicate SettingsV2 category in {label}")
    index = int(parity.required(r"\?\?\s*V2_CATEGORIES\s*\[\s*(\d+)\s*\]", text))
    fallback = parity.required(r"\broute\s*\?\?\s*\{\s*category\s*:\s*" + ID, compat)
    for label, name in (("V2_CATEGORIES", categories[index]), ("compat-routes", fallback)):
        if settings.get("defaultCategory") and f"settings:{name}" != settings["defaultCategory"]:
            problems.add(f"{label}: SettingsV2 default category settings:{name} differs from {settings['defaultCategory']}")
    return problems


def enabled_trials(text, trials, implicit=()):
    """Read literal experiment defaults, not user choices, badges or preview state."""
    words = [token[0] for token in tokens(text)]
    defaults = {"default", "defaultEnabled", "enabledByDefault", "defaultOn", "defaultValue"}
    enabled = set()
    for _, fields in object_fields(words, closing_tokens(words), defaults | {"id", "kind"}):
        if any(fields.get(key) == ["true"] for key in defaults):
            name = literal(fields.get("id", []))
            if name:
                enabled.add(name)
            elif literal(fields.get("kind", [])) == "toggle":
                enabled.update(implicit)
    for _, values in parity.blocks(r"(?i)\b(?:const\s+\w*default\w*[^=;]*=|defaults?\s*:)\s*\{", text):
        enabled.update(re.findall(r'''["']?([\w-]+)["']?\s*:\s*true\b''', values))
    enabled.update(re.findall(r'''\b([\w-]+)["']?\]?\s*(?:\?\?|\|\|)\s*true\b''', text))
    enabled.update(re.findall(r"\buiLabSource\s*\([^,]+,\s*" + ID + r"\s*,\s*true\b", text))
    return trials & enabled


def web_labs(root, trials):
    """The seen-badge catalog is only a subset of the cards in Settings."""
    catalog = source(root, CATALOG)
    groups = {group: set(re.findall(ID, parity.body(rf"const\s+{group}\s*=\s*\[", catalog)))
              for group in ("ASSISTANT_LABS", "UI_LABS")}
    labs = groups["ASSISTANT_LABS"] | groups["UI_LABS"]
    constants = dict(re.findall(r"const\s+(\w+)\s*=\s*" + ID, catalog))
    for item in parity.parts(parity.body(r"const\s+LABS_CATALOG\s*=\s*\[", catalog)):
        if item.startswith("..."):
            group = item[3:].strip()
            if group not in groups:
                labs.update(re.findall(ID, parity.body(rf"const\s+{re.escape(group)}\s*=\s*\[", catalog)))
        else:
            labs.add(parity.resolve(item, constants))
    page = source(root, LABS)
    labs.update(re.findall(r"\b(?:card\s*\(|uiLabSource\s*\([^,]+,)\s*" + ID, page))
    labs.update(re.findall(r"\bid\s*:\s*" + ID + r"\s*,\s*(?:kind|defaultOn|defaultEnabled|default)\s*:", page))
    enabled = enabled_trials(catalog, trials) | enabled_trials(page, trials)
    shared_source = source(root, UI_LAB_SOURCE)
    enabled.update(enabled_trials(shared_source, trials, groups["UI_LABS"]))
    if re.search(r"\braw\s*(?:\?\?|\|\|)\s*true\b", shared_source):
        enabled.update(groups["UI_LABS"])
    for module in re.findall(r'''from\s*["']\.\./\.\./lib/(labs-[\w-]+)["']''', page):
        text = source(root, f"web/src/lib/{module}.ts")
        ids = set(re.findall(r"const\s+(?:field|[A-Z_]*ID)\s*=\s*" + ID, text))
        ids.update(re.findall(r"\bid\s*:\s*" + ID + r"\s*,\s*kind\s*:", text))
        labs.update(ids)
        enabled.update(enabled_trials(text, trials, ids))
    if "<HealthWorkspaceLab" in page:
        health = source(root, HEALTH)
        name = parity.required(r"const\s+ID\s*=\s*" + ID, health)
        labs.add(name)
        enabled.update(enabled_trials(health, trials, {name}))
    wire = source(root, GO_LABS)
    fields = parity.body(r"type\s+UILabs\s+struct\s*\{", wire)
    shared = dict(re.findall(r'(\w+)\s+\S+\s+`json:"([\w-]+)', fields))
    same("Go UILabs", set(shared.values()), groups["UI_LABS"])
    for _, defaults in parity.blocks(r"\bUILabs\s*\{", wire):
        enabled.update(shared.get(field) for field in re.findall(r"\b(\w+)\s*:\s*LabOn\b", defaults))
    if (re.search(r"if\s+\w+\s*==\s*nil\s*\{\s*return\s+LabOn\b|LabOn\s+LabChoice\s*=\s*iota", wire) or
            re.search(r'case\s+LabUnset\s*:\s*return\s+\[\]byte\(\s*"true"|case\s+"null"\s*:\s*\*\w+\s*=\s*LabOn\b', wire)):
        enabled.update(groups["UI_LABS"] & trials)
    return labs, enabled & trials


def build_pages(root):
    web = root / "web"
    build = read_json(web / "package.json")["scripts"]["build"]
    configs = {file.name for file in web.glob("vite*.config.ts")}
    required = {"vite.config.ts", *re.findall(r"--config\s+([\w.-]+)", build)}
    if required - configs:
        raise ValueError(f"missing Web build configuration: {sorted(required - configs)}")
    for config in sorted(configs):
        text = source(root, "web/" + config)
        folder = re.search(r'''(?:const\s+root\s*=|\broot\s*:)\s*(?:[^;]*?new\s+URL\s*\(\s*)?["'](?:\./)?([\w/-]+)["']''', text)
        inputs = set()
        for _, block in parity.blocks(r"\binput\s*:\s*[{\[]", text):
            inputs.update(path for path in re.findall(ID, block) if path.endswith(".html"))
        inputs.update(re.findall(r'''\binput\s*:\s*["']([\w./-]+\.html)["']''', text))
        if folder and not inputs:
            inputs.add("index.html")
        if not inputs and config in required:
            raise ValueError(f"cannot read Web build entries in {config}")
        for path in inputs:
            yield ((folder[1].rstrip("/") + "/") if folder else "") + path.removeprefix("./")


def route_cases(block):
    """Only the outer switch dispatches routes; nested switches are page logic."""
    words = [token[0] for token in tokens(block)]
    ends = closing_tokens(words)
    index = 0
    while index < len(words):
        if words[index] == "case" and (name := literal(words[index + 1:index + 2])):
            yield name
        index = ends.get(index, index) + 1


def pages(root, exists):
    """Register the shell's own destinations, not module or extension dispatch slots."""
    router = source(root, ROUTER)
    declaration = parity.required(r"export\s+type\s+Route\s*=([\s\S]+)", router)
    union, parser = re.split(r"(?=\b(?:function|const|type|interface)\s+\w+)", declaration, maxsplit=1)
    dispatch = {"module", "extension"}
    names = set(re.findall(r"\bname\s*:\s*" + ID, union)) - dispatch
    parser, writer = re.split(r"export\s+function\s+routePath\b", parser, maxsplit=1)
    same("router.ts parsing", set(re.findall(r"\bname\s*:\s*" + ID, parser)) - dispatch, names)
    paths = parity.body(r"switch\s*\(\s*r\.name\s*\)\s*\{", writer)
    same("router.ts routePath", set(route_cases(paths)) - dispatch - {"home"}, names - {"home"})
    app = source(root, APP)
    switch = parity.body(r"switch\s*\(\s*route\.name\s*\)\s*\{", app)
    rendered = set(route_cases(switch)) - dispatch
    if re.search(r"default\s*:\s*main\s*=", switch):
        rendered.add("home")
    boundaries = set(re.findall(r"<PageBoundary\b[^>]*?\bpage\s*=\s*\{?\s*" + ID, app)) - dispatch
    outside = set(re.findall(r"route\.name\s*===\s*" + ID, app.split("<PageBoundary", 1)[0]))
    same("App.tsx routes", rendered | (boundaries & outside), names)
    result = {f"route:{name}" for name in names}
    result.update(f"boundary:{name}" for name in boundaries - names)
    main = source(root, MAIN)
    result.update(f"path:{path}" for path in re.findall(r"\bpathname\s*===\s*" + ID, main + "\n" + app))
    admin = source(root, "web/src/admin/nav.ts")
    result.update(f"admin:{page}" for page in re.findall(r"\bpage\s*:\s*" + ID, admin))
    for path in build_pages(root):
        if not exists("web/" + path):
            raise ValueError(f"missing Web entry {path}")
        result.add(f"build:{path}")
    return result


def check_page_upgrade(base, root, entries):
    def addresses(tree):
        parser = parity.body(r"function\s+parse\s*\([^)]*\)\s*:\s*Route\s*\{", source(tree, ROUTER))
        return {f"path:/{part}" for part in re.findall(r"\bp\s*\[\s*0\s*\]\s*===\s*" + ID, parser)}

    live = {item["id"] for item in entries if item["classification"] == "page"}
    aliases = set()
    for item in entries:
        for alias in item.get("aliases", []):
            if alias in live or alias in aliases or item["id"] not in live:
                raise ValueError(f"invalid or duplicate page alias {alias}")
            aliases.add(alias)
    if base:
        previous = read_json(base / LEDGER / "core/pages.json")["entries"]
        old = {name for item in previous if item["classification"] == "page"
               for name in (item["id"], *item.get("aliases", []))}
        removed = (old - live) | (addresses(base) - addresses(root))
        if missing := removed - aliases:
            raise ValueError(f"removed Core pages need an alias: {sorted(missing)}")


def host_inventory(root):
    inventory = defaultdict(list)
    for region, record in read_json(root / REGIONS).items():
        if region.startswith("extensions."):
            continue
        status = {"pending": "inventory", "migrated": "migrated"}[record["status"]]
        for platform, files in record["hosts"].items():
            group = "apple" if platform in APPLE else platform
            inventory[group].append({"region": region, "platform": platform, "status": status, "files": files})
    return inventory


def web_references(data):
    if b"ui-governance" not in data:
        return Counter()
    text = source_without_comments(data.decode("utf-8", "replace"))
    return Counter(re.findall(r"spec/ui-governance\b(?:/[\w./-]*)?", text))


def check_web(root):
    for path in (root / "web/src").rglob("*"):
        if path.is_file() and web_references(path.read_bytes()):
            raise ValueError(f"{path}: build-time UI governance data cannot enter Web")


def registration_problems(root, domains, exists):
    registered = {entry["id"] for entry in domains["pages"]["entries"] if entry["classification"] == "page"}
    problems = differences("Core pages", pages(root, exists), registered)
    problems.update(settings_problems(root, domains["settings"]))
    experiments = {entry["id"]: entry["stage"] for entry in domains["experiments"]["entries"] if "web" in entry["hosts"]}
    trials = {name.removeprefix("lab:") for name, stage in experiments.items() if stage == "trial"}
    labs, enabled = web_labs(root, trials)
    problems.update(differences("Web Labs", {f"lab:{name}" for name in labs}, experiments.keys()))
    problems.update(f"Stage 1 Labs must not default on: {name}" for name in enabled)
    return problems


def check_domains(root, domains, definitions, base=None, exists=None):
    exists = exists or (lambda path: (root / path).is_file())
    identities = set()
    actual = {}
    for domain, data in domains.items():
        validate(data, definitions["domain"], definitions, domain)
        if ("defaultCategory" in data) != (domain == "settings"):
            raise ValueError(f"{domain}: only Settings must declare defaultCategory")
        for entry in data["entries"]:
            name = entry["id"]
            for identity in [name, *(f"{name}/{item}" for item in entry.get("items", []))]:
                if identity in identities:
                    raise ValueError(f"{domain}: duplicate ID {identity}")
                identities.add(identity)
            owner = entry["owner"]
            if (owner == "labs") != (domain == "experiments") or (owner == "settings") != (domain == "settings"):
                raise ValueError(f"{domain}: incorrect owner {owner} for {name}")
            if ("items" in entry) != (owner == "settings"):
                raise ValueError(f"{name}: only Settings categories have item anchors")
            if entry["classification"] == "page" and (domain != "pages" or entry["hosts"] != ["web"]):
                raise ValueError(f"{name}: expected a Core Web page")
            if "aliases" in entry and entry["classification"] != "page":
                raise ValueError(f"{name}: only pages have aliases")
            if owner == "ui_placements":
                area = entry["region"].removeprefix("core/").split(".")[0]
                expected_domain = "navigation" if area == "usage" else area if area in DOMAINS else "pages"
                if domain != expected_domain:
                    raise ValueError(f"{name}: placement belongs in {expected_domain}.json")
                actual[entry["region"], name] = entry["policy"]
                same(name, set(entry["hosts"]), {scope.split(":")[0] for scope in entry["policy"]})
            elif "policy" in entry:
                raise ValueError(f"{name}: placement policy without ui_placements owner")
    expected = placements(root)
    same("Go placement IDs and regions", set(actual), set(expected))
    for pair, policy in expected.items():
        if policy != actual[pair]:
            raise ValueError(f"{pair}: scoped defaults differ from Go projections")
    problems = registration_problems(root, domains, exists)
    if problems and base:
        previous = {name: read_json(base / LEDGER / "core" / f"{name}.json")
                    for name in ("pages", "settings", "experiments")}
        problems -= registration_problems(base, previous, lambda path: True)
    if problems:
        raise ValueError("\n".join(sorted(problems)))
    check_page_upgrade(base, root, domains["pages"]["entries"])
    return identities


def check_hosts(root, inventories, definitions, exists=None):
    exists = exists or (lambda path: (root / path).is_file())
    expected = host_inventory(root)
    same("host inventories", set(inventories), set(expected))
    for group, data in inventories.items():
        validate(data, definitions["inventory"], definitions, group)
        bindings = {(item["region"], item["platform"]): item for item in data["bindings"]}
        if len(bindings) != len(data["bindings"]):
            raise ValueError(f"{group}: duplicate host binding")
        required = {(item["region"], item["platform"]): item for item in expected[group]}
        same(group, set(bindings), set(required))
        for key, item in bindings.items():
            same(f"{group} {key}", set(item["files"]), set(required[key]["files"]))
            if item["status"] != required[key]["status"]:
                raise ValueError(f"{group} {key}: status differs from {REGIONS}")
            for path in item["files"]:
                if not exists(path):
                    raise ValueError(f"{key}: missing host {path}")


def check_exceptions(data, definitions, identities, today):
    validate(data, definitions["exceptions"], definitions, "exceptions.json")
    for record in data["exceptions"]:
        if record["target"] not in identities or date.fromisoformat(record["expires"]) <= today:
            raise ValueError(f"unknown target or expired exception: {record['target']}")


def check(root=ROOT, base=None, exists=None):
    ledger = root / LEDGER
    definitions = check_schema(read_json(ledger / "registry.schema.json"))
    domains = {path.stem: read_json(path) for path in (ledger / "core").glob("*.json")}
    inventories = {path.stem: read_json(path) for path in (ledger / "hosts").glob("*.json")}
    exceptions = read_json(ledger / "exceptions.json")
    same("domains", set(domains), DOMAINS)
    same("platform files", set(inventories), HOSTS)
    if base:
        trusted = check_schema(read_json(base / LEDGER / "registry.schema.json"))
        if trusted != definitions:
            check_previous_rules(trusted, definitions, domains, inventories, exceptions)
    identities = check_domains(root, domains, definitions, base, exists)
    check_hosts(root, inventories, definitions, exists)
    check_exceptions(exceptions, definitions, identities, datetime.now(timezone.utc).date())
    if not base:
        check_web(root)


def check_previous_rules(trusted, definitions, domains, inventories, exceptions):
    """Allow additive properties, but never let an edited schema waive its own violations."""
    for name, rule in trusted.items():
        if "properties" in rule:
            rule["properties"] = definitions[name]["properties"] | rule["properties"]
    rules = definitions | trusted
    for name, data in domains.items():
        validate(data, rules["domain"], rules, name)
    for name, data in inventories.items():
        validate(data, rules["inventory"], rules, name)
    validate(exceptions, rules["exceptions"], rules, "exceptions.json")


if __name__ == "__main__":
    try:
        check()
    except (OSError, ValueError, KeyError, re.error) as error:
        sys.exit(f"UI governance: {error}")
    print("UI governance: registry matches Core sources")
