"""Compare conversation header entries in Git objects, without loading the Web application.

Run with --base <commit> --head <commit> after npm ci --ignore-scripts in the trusted checkout's web/.
The head can be a topic branch or a precomputed merge commit. Exit 1 means new entries,
2 means the snapshots could not be verified. The incremental runner can call check(change).
"""
import argparse
from collections import Counter
from contextlib import contextmanager
from dataclasses import dataclass, field, replace
from functools import lru_cache
import json
import os
from pathlib import Path
import posixpath
import re
import shutil
import subprocess
import sys
import tempfile
from threading import Timer

if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

import ui_placement_parity as parity
from ui_governance.lexical import source_without_comments


HOST = "web/src/views/chat/ChatView.tsx"
BINDING = "web/src/views/chat/conversation-header-placements.ts"
CALLERS = {
    "web/src/views/PersonaAssistant.tsx",
    "web/src/views/assistant/TaskPanel.tsx",
    "web/src/views/spaces/Space.tsx",
    "web/src/views/tasks/TaskSessionPane.tsx",
    "web/src/modules/health/Health.tsx",
    "web/src/modules/health/HealthWorkspace.tsx",
}
CHILDREN = {
    "web/src/ui/icon-library/Icon.tsx",
    "web/src/ui/icons.tsx",
    "web/src/views/StartSessionButton.tsx",
    "web/src/views/chat/ClaudeTakeoverAction.tsx",
    "web/src/views/chat/TakeoverAction.tsx",
    "web/src/views/spaces/ConversationCategories.tsx",
}
PARSER = Path(__file__).with_name("web_ast.mjs")
LOCK = "web/package-lock.json"
TYPESCRIPT = PARSER.resolve().parents[3] / "web/node_modules/typescript/lib/typescript.js"
EXTENSIONS = (".tsx", ".ts", ".jsx", ".js")
MAX_DEPTH = 6


@dataclass(frozen=True)
class Entry:
    surface: str
    identity: str
    guarded: bool
    path: str = field(compare=False)
    line: int = field(compare=False)
    registered: bool = field(default=False, compare=False)


def violations(before, after):
    """Match identical occurrences first. Hiding a permanent entry is not an addition."""
    base, head = Counter(before), Counter(after)
    removed = base - head
    offered = {entry.identity for entry in base if entry.surface == "offers"}
    failures = []
    for entry, count in (head - base).items():
        if entry.guarded:
            count -= removed[replace(entry, guarded=False)]
        if entry.registered and entry.identity not in offered:
            count -= 1
            offered.add(entry.identity)
        if count > 0:
            failures.append(f"{entry.path}:{entry.line}: conversation.header {entry.surface}: {count} new "
                            f"{'conditional' if entry.guarded else 'permanent'} {entry.identity}. "
                            "Use the registered conversation header placement.")
    return failures


def fetch_typescript(package, target):
    """Read only the compiler from the verified npm tarball. No npm or project configuration."""
    import base64
    import hashlib
    from http.client import HTTPException
    import io
    import tarfile
    from urllib.request import urlopen

    try:
        url = f"https://registry.npmjs.org/typescript/-/typescript-{package['version']}.tgz"
        with urlopen(url, timeout=30) as response:
            archive = response.read()
    except (OSError, HTTPException) as error:
        raise ValueError(f"Cannot download pinned TypeScript: {error}") from error
    digest = base64.b64encode(hashlib.sha512(archive).digest()).decode("ascii")
    if package["integrity"] != "sha512-" + digest:
        raise ValueError(f"TypeScript integrity mismatch against the base {LOCK}")
    try:
        with tarfile.open(fileobj=io.BytesIO(archive), mode="r:gz") as bundle:
            target.write_bytes(bundle.extractfile("package/lib/typescript.js").read())
    except (tarfile.TarError, KeyError) as error:
        raise ValueError(f"Cannot unpack the pinned TypeScript compiler: {error}") from error


@contextmanager
def locked_parser(change):
    if not shutil.which("node"):
        raise ValueError("Web host requires Node.js for TypeScript; install node on PATH")
    try:
        lock = change.repo.blobs(change.base, [LOCK])[LOCK]
        package = json.loads(lock)["packages"]["node_modules/typescript"]
        version = package["version"]
        if not re.fullmatch(r"\d+\.\d+\.\d+", version) or not package["integrity"]:
            raise ValueError("missing exact version or integrity")
    except (KeyError, TypeError, ValueError) as error:
        raise ValueError(f"Cannot read the TypeScript pin in the base {LOCK}: {error}") from error
    with tempfile.TemporaryDirectory(prefix="ui-typescript-") as directory:
        compiler = Path(os.environ.get("PERSONA_UI_TYPESCRIPT", TYPESCRIPT))
        if os.environ.get("PERSONA_UI_FETCH_TYPESCRIPT") == "1":
            compiler = Path(directory) / "typescript.js"
            fetch_typescript(package, compiler)
        if not compiler.is_absolute() or not compiler.is_file():
            raise ValueError(f"Missing TypeScript {version}; run npm ci --ignore-scripts in the trusted web directory")
        with parser(compiler, version) as parse:
            yield parse


@contextmanager
def parser(compiler=TYPESCRIPT, version=""):
    """One trusted TypeScript process for both trees; never execute code from either tree."""
    with subprocess.Popen(["node", str(PARSER), str(compiler), version], cwd=PARSER.parent,
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          text=True, encoding="utf-8") as process:
        @lru_cache(maxsize=None)
        def parse(path, text):
            request = {"host": HOST, "files": {path: text}}
            print(json.dumps(request), file=process.stdin, flush=True)
            response = process.stdout.readline()
            if not response:
                raise ValueError(f"{path}: TypeScript parser stopped; run npm ci --ignore-scripts in the trusted web directory")
            result = json.loads(response)
            if "error" in result:
                raise ValueError(result["error"])
            return result["files"][path]

        timeout = Timer(120, process.kill)
        timeout.start()
        try:
            yield parse
        finally:
            timeout.cancel()
            process.stdin.close()


def candidates(owner, specifier):
    if not specifier.startswith("."):
        return []
    path = posixpath.normpath(posixpath.join(posixpath.dirname(owner), specifier))
    if not path.startswith("web/src/") or any(char in path for char in "*?[\\"):
        return []
    stem, extension = posixpath.splitext(path)
    if extension in (".tsx", ".ts"):
        return [path]
    if extension in (".jsx", ".js"):
        path = stem
    return [base + suffix for base in (path, path + "/index") for suffix in EXTENSIONS]


def caller_path(path):
    return (path.startswith("web/src/") and path.endswith((".tsx", ".jsx"))
            and not path.endswith((".test.tsx", ".test.jsx", ".spec.tsx", ".spec.jsx")))


def header_ids(text):
    header = "core/conversation.header"
    return {entry for region, entry in parity.web_registry(source_without_comments(text), {header}) if region == header}


def relevant(before, changed):
    """Route existing roots and their local dependencies by path; discover new JSX callers in edited blobs."""
    if (CALLERS | CHILDREN | {HOST, BINDING}).intersection(changed):
        return True
    if parity.WEB in changed:
        original, merged = before.get(parity.WEB), changed[parity.WEB]
        if not original or not merged or header_ids(original.decode()) != header_ids(merged.decode()):
            return True
    for files in (before, changed):
        for path, data in files.items():
            if not data or not caller_path(path) or b"ChatView" not in data:
                continue
            source = source_without_comments(data.decode("utf-8"))
            if re.search(r"\b(?:headerActions|panel|actions)\s*=", source):
                imports = re.findall(r'''["'](\.[^"'\n]*ChatView(?:\.[jt]sx?)?)["']''', source)
                if any(HOST in candidates(path, specifier) for specifier in imports):
                    return True
    return False


def snapshot(read, parse, touched=()):
    """Keep existing prop suppliers as roots for child-only edits and discover new callers in the diff."""
    callers = CALLERS | {path for path in touched if caller_path(path)}
    roots = callers | {HOST, BINDING, parity.WEB}
    sources = read(sorted(roots))
    modules = {path: sources.get(path) for path in roots}

    def load(paths):
        if not paths:
            return None
        missing = [path for path in paths if path not in modules]
        if missing:
            texts = read(missing)
            for path in missing:
                modules[path] = texts.get(path)
        for path in paths:
            text = modules[path]
            if text is not None:
                return path, parse(path, text)
        return None

    def resolve(path, module, name, seen=()):
        if (path, name) in seen or len(seen) >= MAX_DEPTH:
            return None
        seen = (*seen, (path, name))
        specifier, target = module["exports"].get(name, (None, name))
        if not specifier and target in module["components"]:
            return path, module, target
        if not specifier and target in module["imports"]:
            specifier, target = module["imports"][target]
        for source in [specifier] if specifier else module["stars"]:
            imported = load(candidates(path, source))
            if imported:
                found = resolve(*imported, target, seen)
                if found:
                    return found
        return None

    entries = []

    @lru_cache(maxsize=1)
    def registered_offers():
        binding = load([BINDING])
        registry = modules[parity.WEB]
        if not binding or not registry:
            return {}
        live = header_ids(registry)
        return {name: value for name, value in binding[1]["registered"].items() if value in live}

    def visit(path, module, mounts, owner="", seen=(), conditional=False, caller=""):
        for mount in mounts:
            name = mount["name"]
            guarded = conditional or mount["guarded"]
            row = mount.get("surface")
            primitive = mount.get("primitive")
            component = not row and name[0].isupper() and not primitive
            boundaries = ("Dialog", "Modal", "Form") if mount.get("bucket") == "panel launcher" else ("Dialog", "Modal", "Form", "Page")
            child = None
            if component and not name.endswith(boundaries) and len(seen) < MAX_DEPTH:
                child = resolve(path, module, mount["local"])
                if child:
                    name = child[2]
                    if name == "default":
                        name = Path(child[0]).stem
                        if name == "index":
                            name = Path(child[0]).parent.name
            if row or mount["interactive"] or (not owner and (primitive or not mount.get("wrapper"))):
                identity = (name + " " + mount["id"]).strip()
                offer = mount.get("offer")
                registered = None
                if offer and offer[0] == "./conversation-header-placements":
                    registered = registered_offers().get(offer[1])
                    if registered:
                        identity = f"action id={registered}"
                surface = row or mount["bucket"]
                if caller:
                    surface += " from " + caller
                if owner:
                    surface += " via " + owner
                entries.append(Entry(surface, identity, guarded, path, mount["line"], bool(registered)))
            if child:
                child_path, child_module, symbol = child
                edge = (child_path, symbol)
                if edge not in seen and not symbol.endswith(boundaries):
                    visit(child_path, child_module, child_module["components"][symbol], owner or name,
                          (*seen, edge), bool(owner) and guarded, caller)

    host = load([HOST])
    if not host:
        raise ValueError(f"{HOST}: missing conversation header host")
    visit(*host, host[1]["slot"])
    for path in sorted(callers | {HOST}):
        text = modules[path]
        if not text or (path != HOST and "ChatView" not in text):
            continue
        module = parse(path, text)
        for supplied in module["supplied"]:
            binding = module["imports"].get(supplied["local"])
            if path == HOST or (binding and HOST in candidates(path, binding[0])):
                visit(path, module, supplied["mounts"], caller=path)
    return entries


def compare(base, head):
    """Compare two in-memory path-to-source mappings."""
    with parser() as parse:
        paths = base.keys() | head.keys()
        return violations(snapshot(lambda requested: base, parse, paths), snapshot(lambda requested: head, parse, paths))


def check(change):
    """Read just the two reachable graphs. A child-only edit can affect an unchanged host."""
    touched = set(change.touched)
    if touched and not any(path.startswith("web/src/") and path.endswith(EXTENSIONS) for path in touched):
        return []

    def read(paths, merged=False):
        updated = touched.intersection(paths) if merged else set()
        blobs = change.repo.blobs(change.base, [path for path in paths if path not in updated])
        if updated:
            blobs.update(change.as_merged(sorted(updated)))
        texts = {}
        for path, data in blobs.items():
            if data is not None:
                if not isinstance(data, bytes):
                    raise ValueError(f"{path}: resolve the merge conflict before checking the header")
                texts[path] = data.decode("utf-8")
        return texts

    with locked_parser(change) as parse:
        before = snapshot(read, parse, touched)
        after = snapshot(lambda paths: read(paths, merged=True), parse, touched)
        return violations(before, after)


def main():
    import changed_ratchets

    arguments = argparse.ArgumentParser(description=__doc__)
    arguments.add_argument("--root", type=Path, default=Path.cwd())
    arguments.add_argument("--base", required=True)
    arguments.add_argument("--head", required=True)
    args = arguments.parse_args()
    try:
        repo = changed_ratchets.Repository(args.root.resolve())
        failures = check(changed_ratchets.Change(repo, args.base, args.head))
    except (OSError, ValueError, changed_ratchets.CheckError) as error:
        print(f"Cannot verify Web host: {error}", file=sys.stderr)
        return 2
    if failures:
        print(*failures, sep="\n", file=sys.stderr)
        return 1
    print("Web host guard: no new conversation header entries")
    return 0


if __name__ == "__main__":
    sys.exit(main())
