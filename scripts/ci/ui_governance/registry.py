"""Validate the build-time Core UI ledger against its runtime authorities (#28869)."""
from collections import defaultdict
from datetime import date, datetime, timezone
import json
from pathlib import Path
import re
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import ratchet_base
from ui_governance import parity
from ui_governance.lexical import ID, source_without_comments


ROOT = ratchet_base.source_root()
LEDGER = Path("spec/ui-governance")
DOMAINS = {"conversation", "composer", "message", "navigation", "overview", "pages",
           "settings", "experiments", "system-surfaces"}
APPLE = {"ios", "macos", "watchos", "visionos"}
HOSTS = {"web", "apple", "android", "harmony"}
SETTINGS = "web/src/views/settings-v2/registry.ts"
REGIONS = "scripts/ci/ui_placement_regions.json"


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


def settings_categories(root):
    categories = parity.body(r"\bconst\s+V2_CATEGORIES\b[^=]*=\s*\[", source(root, SETTINGS))
    return [parity.required(r"\bid\s*:\s*" + ID, row) for row in parity.parts(categories)]


def web_labs(root):
    """The seen-badge catalog is only a subset of the cards in Settings."""
    catalog = source(root, "web/src/lib/labs-catalog.ts")
    labs = set()
    for group in ("ASSISTANT_LABS", "UI_LABS"):
        labs.update(re.findall(ID, parity.body(rf"const {group}\s*=\s*\[", catalog)))
    page = source(root, "web/src/views/settings/Labs.tsx")
    for module in re.findall(r'from "\.\./\.\./lib/(labs-[\w-]+)"', page):
        text = source(root, f"web/src/lib/{module}.ts")
        labs.update(re.findall(r"const (?:field|[A-Z_]*ID)\s*=\s*" + ID, text))
        labs.update(re.findall(r"\bid:\s*" + ID + r",\s*kind:", text))
    if "<HealthWorkspaceLab" in page:
        labs.add(parity.required(r"const ID\s*=\s*" + ID, source(root, "web/src/views/settings/HealthWorkspaceLab.tsx")))
    return labs


def pages(root):
    """Register the shell's own destinations, not module or extension dispatch slots."""
    router = source(root, "web/src/lib/router.ts")
    declaration = parity.required(r"export\s+type\s+Route\s*=([\s\S]+)", router)
    end = next(parity.boundaries(declaration, 0, ";")).start()
    dispatch = {"module", "extension"}
    names = set(re.findall(r"\bname\s*:\s*" + ID, declaration[:end])) - dispatch
    parser, _, writer = declaration[end:].partition("export function routePath")
    same("router.ts parsing", set(re.findall(r"\bname\s*:\s*" + ID, parser)) - dispatch, names)
    paths = parity.body(r"switch\s*\(r\.name\)\s*\{", writer)
    same("router.ts routePath", set(re.findall(r"\bcase\s+" + ID, paths)) - dispatch, names - {"home"})
    app = source(root, "web/src/App.tsx")
    switch = parity.body(r"switch\s*\(route\.name\)\s*\{", app)
    rendered = set(re.findall(r"\bcase\s+" + ID, switch)) - dispatch
    if re.search(r"default:\s*main\s*=\s*<Home\b", switch):
        rendered.add("home")
    boundaries = set(re.findall(r"<PageBoundary\s+page=" + ID, app)) - dispatch
    outside = set(re.findall(r"route\.name\s*===\s*" + ID, app.split("<PageBoundary", 1)[0]))
    same("App.tsx routes", rendered | (boundaries & outside), names)
    result = {f"route:{name}" for name in names}
    result.update(f"boundary:{name}" for name in boundaries - names)
    main = source(root, "web/src/main.tsx")
    result.update(f"path:{path}" for path in re.findall(r"\bpathname\s*===\s*" + ID, main))
    admin = source(root, "web/src/admin/nav.ts")
    result.update(f"admin:{page}" for page in re.findall(r"\bpage\s*:\s*" + ID, admin))
    inputs = parity.body(r"\binput:\s*\{", source(root, "web/vite.config.ts"))
    builds = {path for path in re.findall(ID, inputs) if path.endswith(".html")}
    build = read_json(root / "web/package.json")["scripts"]["build"]
    for config in re.findall(r"--config\s+([\w.-]+)", build):
        folder = parity.required(r'const root\s*=.*?new URL\("\./([\w-]+)"', source(root, "web/" + config))
        builds.add(folder + "/index.html")
    for path in builds:
        if not (root / "web" / path).is_file():
            raise ValueError(f"missing Web entry {path}")
        result.add(f"build:{path}")
    return result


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


def check_web(root):
    for path in (root / "web/src").rglob("*"):
        if path.is_file() and b"ui-governance" in path.read_bytes():
            text = source(root, path)
            if "spec/ui-governance" in text:
                raise ValueError(f"{path}: build-time UI governance data cannot enter Web")


def check_domains(root, domains, definitions):
    identities = set()
    actual = {}
    for domain, data in domains.items():
        validate(data, definitions["domain"], definitions, domain)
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
    page_ids = {entry["id"] for entry in domains["pages"]["entries"] if entry["classification"] == "page"}
    same("Core pages", page_ids, pages(root))
    categories = settings_categories(root)
    settings = domains["settings"]["entries"]
    same("SettingsV2 categories", {entry["id"] for entry in settings}, {f"settings:{name}" for name in categories})
    if len(categories) != len(settings):
        raise ValueError("duplicate SettingsV2 category")
    anchors = re.findall(r"category:\s*" + ID + r",\s*anchor:\s*" + ID, source(root, SETTINGS))
    compat = source(root, "web/src/lib/settings/compat-routes.ts")
    sections = parity.body(r"const ANCHORED_CATEGORIES\s*=\s*\{", compat)
    for category, items in re.findall(r'"?([\w-]+)"?:\s*\[([^\]]*)\]', sections):
        anchors.extend((category, item) for item in re.findall(ID, items))
    for category, anchor in anchors:
        if f"settings:{category}/{anchor}" not in identities:
            raise ValueError(f"missing SettingsV2 item {category}/{anchor}")
    same("Web Labs", {entry["id"] for entry in domains["experiments"]["entries"] if "web" in entry["hosts"]},
         {f"lab:{name}" for name in web_labs(root)})
    return identities


def check_hosts(root, inventories, definitions):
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
                if not (root / path).is_file():
                    raise ValueError(f"{key}: missing host {path}")


def check_exceptions(data, definitions, identities, today):
    validate(data, definitions["exceptions"], definitions, "exceptions.json")
    for record in data["exceptions"]:
        if record["target"] not in identities or date.fromisoformat(record["expires"]) <= today:
            raise ValueError(f"unknown target or expired exception: {record['target']}")


def check(root=ROOT):
    ledger = root / LEDGER
    definitions = check_schema(read_json(ledger / "registry.schema.json"))
    domains = {path.stem: read_json(path) for path in (ledger / "core").glob("*.json")}
    inventories = {path.stem: read_json(path) for path in (ledger / "hosts").glob("*.json")}
    same("domains", set(domains), DOMAINS)
    same("platform files", set(inventories), HOSTS)
    identities = check_domains(root, domains, definitions)
    check_hosts(root, inventories, definitions)
    check_exceptions(read_json(ledger / "exceptions.json"), definitions, identities, datetime.now(timezone.utc).date())
    check_web(root)


if __name__ == "__main__":
    try:
        check()
    except (OSError, ValueError, KeyError, re.error) as error:
        sys.exit(f"UI governance: {error}")
    print("UI governance: registry matches Core sources")
