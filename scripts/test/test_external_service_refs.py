"""Tracked files must not point into another nwverse repository that Persona only reaches as an external service.

Persona talks to some services the way it talks to the GitHub API: through their public contract
(OpenAPI, public docs, error codes). A doc, test, prompt or fixture that names another repository's issue (org/repo
followed by #n), links it, or writes a path inside another checkout (a placeholder
followed by its integrations or test fixtures directory) ties Persona to that repository's layout and points readers at
code they are not meant to see. This check makes the rule mechanical. The self-tests build their samples from pieces so
this file passes its own scan.

Only the organisation name on its own is fine (`"publisher": "nwverse"` in a manifest). Repositories Persona openly
builds on are listed in ALLOWED_REPOS with the reason; adding one there is a deliberate, reviewed decision. No word list of
any service's internals lives here: such a list would itself describe what it guards.
"""
from concurrent.futures import ProcessPoolExecutor
import multiprocessing
from pathlib import Path
import os
import re
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from compatibility_identifiers import load_registry, registered_external_ref


def _source_root():
    configured = os.environ.get("PERSONA_CI_SOURCE_ROOT")
    if configured:
        if not Path(configured).is_absolute():
            raise ValueError("PERSONA_CI_SOURCE_ROOT must be absolute")
        return Path(configured)
    return Path(__file__).resolve().parents[2]


ROOT = _source_root()

# The organisation followed by a slash and any repository other than Persona's own: issue refs, bare URLs, blob links.
REPO_REF = re.compile(r"\bnwverse/(?!persona\b)([\w.-]+)", re.IGNORECASE)
REPO_REF_LOWER = re.compile(r"\bnwverse/(?!persona\b)([\w.-]+)")
CASE_FOLD_ONLY = ("\u0131", "\u017f")
# A placeholder for another checkout followed by its integrations or test fixtures directory.
PATH_PLACEHOLDER = re.compile(r"<[a-z-]+>/(?:integrations|test/fixtures)/")
# A complete, existing path in this checkout is not an external repository name.
REPOSITORY_PATH = re.compile(
    r"(?<![\w/])(?:server|apple|android|site|web|schema|sdk|integrations|scripts|extensions|pluginkit|tools|catalog)/[\w./-]+"
)

# Repositories Persona depends on in the open; the docs and code cite them as sources.
ALLOWED_REPOS = {
    "contribution": "the public contribution board Persona tiers are read from (persona_tiers.go)",
    "tap": "public Homebrew tap referenced by migrated marketplace extensions",
}
# Not repository references: keys in the hub's own Persona file store or GitHub org URLs/team handles.
ALLOWED_IN_FILE = {
    ("extensions/custom-looks/persona-extension.json", "tiers"),
    ("scripts/extensions/test-package.py", "tiers"),
    ("scripts/extensions/test-package.py", "pet"),
    ("server/internal/hub/looks_test.go", "pet"),
    ("server/internal/hub/persona_tiers_test.go", "tiers"),
    ("server/internal/hub/persona_tiers_test.go", "dot"),
    ("server/internal/hub/persona_tiers_test.go", "pet"),
    ("server/internal/hub/personas/extension_look_test.go", "secret.txt"),
    # pet: the built-in Milk Frog's art in the organisation's persona package, which the watch's answer-only token reads
    # (#4910, #5069). The answer-role route rule and its cases now live in hub/httpauth.
    ("server/internal/hub/httpauth/scopes.go", "pet"),
    ("server/internal/hub/httpauth/scopes_test.go", "pet"),
    ("server/internal/hub/devicetokens_test.go", "pet"),
    ("docs/protocol/protocol.md", "pet"),
    ("scripts/extensions/publish-oci.py", "packages"),
    ("scripts/extensions/test-manifest.py", "maintainers"),
}


def local_repository_path(path):
    candidate = ROOT / path.rstrip(".,;")
    try:
        candidate.resolve().relative_to(ROOT.resolve())
    except (OSError, ValueError):
        return False
    return candidate.exists()


def hits(text, path="", registry=None):
    """Return (line number, finding) for every external repository reference in text."""
    low = text.lower()
    if len(low) == len(text) and not any(c in text for c in CASE_FOLD_ONLY):
        has_repo = "nwverse/" in low and bool(REPO_REF_LOWER.search(low))
    else:
        has_repo = bool(REPO_REF.search(text))
    has_placeholder = ">/" in text and bool(PATH_PLACEHOLDER.search(text))
    if not has_repo and not has_placeholder:
        return []
    found = []
    for number, line in enumerate(text.splitlines(), 1):
        repo_matches = list(REPO_REF.finditer(line)) if has_repo else []
        if repo_matches:
            local_spans = [match.span() for match in REPOSITORY_PATH.finditer(line)
                           if local_repository_path(match.group(0))]
            for match in repo_matches:
                if any(start <= match.start() and match.end() <= end for start, end in local_spans):
                    continue
                name = match.group(1).rstrip(".").lower()
                if (name not in ALLOWED_REPOS and (path, name) not in ALLOWED_IN_FILE
                        and not registered_external_ref(path, match.group(0), registry)):
                    found.append((number, match.group(0)))
        if has_placeholder and ">/" in line:
            for pattern in (PATH_PLACEHOLDER,):
                found += [(number, match.group(0)) for match in pattern.finditer(line)]
    return found


def tracked_text_files():
    names = subprocess.run(["git", "ls-files", "-z"], cwd=ROOT, check=True, capture_output=True).stdout.split(b"\0")
    for name in filter(None, names):
        path = ROOT / name.decode()
        if not path.is_file() or path.is_symlink():
            continue
        data = path.read_bytes()
        if b"\0" in data[:8192]:  # binary
            continue
        yield path.relative_to(ROOT).as_posix(), data.decode("utf-8", errors="ignore")


_WORKER_REGISTRY = None
_WORKER_ROOT = None


def _scan_tracked_chunk(chunk):
    found = []
    root = _WORKER_ROOT
    registry = _WORKER_REGISTRY
    for rel in chunk:
        full_path = os.path.join(root, rel)
        try:
            if os.path.islink(full_path) or not os.path.isfile(full_path):
                continue
            with open(full_path, "rb") as source:
                data = source.read()
        except OSError:
            continue
        if b"\0" in data[:8192]:  # binary
            continue
        low_bytes = data.lower()
        if b"nwverse/" not in low_bytes and b">/integrations/" not in data and b">/test/fixtures/" not in data:
            continue
        text = data.decode("utf-8", errors="ignore")
        for number, ref in hits(text, rel, registry=registry):
            found.append(f"{rel}:{number}: {ref}")
    return found


def _scan_tracked_repository():
    names = [
        name.decode()
        for name in subprocess.run(["git", "ls-files", "-z"], cwd=ROOT, check=True, capture_output=True).stdout.split(b"\0")
        if name
    ]
    registry = load_registry()
    workers = max(1, min(os.cpu_count() or 1, 4))
    global _WORKER_REGISTRY, _WORKER_ROOT
    _WORKER_REGISTRY = registry
    _WORKER_ROOT = str(ROOT)
    try:
        if workers > 1 and len(names) >= 1000 and os.name == "posix" and hasattr(os, "fork"):
            try:
                mp_ctx = multiprocessing.get_context("fork")
                chunk_count = min(len(names), workers * 8)
                chunk_size = (len(names) + chunk_count - 1) // chunk_count
                chunks = [names[i:i + chunk_size] for i in range(0, len(names), chunk_size)]
                with ProcessPoolExecutor(max_workers=workers, mp_context=mp_ctx) as pool:
                    return [item for chunk_found in pool.map(_scan_tracked_chunk, chunks) for item in chunk_found]
            except (OSError, PermissionError, RuntimeError):
                pass
        return _scan_tracked_chunk(names)
    finally:
        _WORKER_REGISTRY = None
        _WORKER_ROOT = None


class ExternalServiceRefTests(unittest.TestCase):
    def test_another_repository_reference_is_rejected(self):
        # Split so the repository scan of this file does not flag it.
        org = "nwverse"
        self.assertEqual([(1, org + "/example-service")], hits("see " + org + "/example-service#1"))
        self.assertEqual(1, len(hits("https://github.com/" + org + "/example-service/blob/main/x.md")))
        self.assertEqual(1, len(hits("PROGRAM=<service>" + "/integrations/plugin/bin/run")))

    def test_organisation_name_and_own_repository_pass(self):
        org = "nwverse"
        self.assertEqual([], hits('"publisher": "' + org + '"'))
        self.assertEqual([], hits("github.com/" + org + "/persona/server"))
        self.assertEqual([], hits("see #1420 and the service's public API reference"))

    def test_a_persona_store_key_passes_only_where_it_is_listed(self):
        org = "nwverse"
        route = "GET /api/v1/personas/" + org + "/pet/pet.json"
        self.assertEqual([], hits(route, path="server/internal/hub/httpauth/scopes.go"))
        self.assertEqual([(1, org + "/pet")], hits(route, path="server/internal/hub/other.go"))

    def test_existing_local_paths_are_not_repository_references(self):
        org = "nwverse"
        relative = "server/testdata/" + org + "/example-art/frames"
        with tempfile.TemporaryDirectory(prefix="service-ref-paths-") as directory:
            root = Path(directory)
            (root / relative).mkdir(parents=True)
            with patch(__name__ + ".ROOT", root):
                self.assertEqual([], hits('default="' + relative + '"'))
                self.assertEqual(1, len(hits(relative + "/missing")))
                self.assertEqual(1, len(hits("https://github.com/" + org + "/example-art")))
                self.assertEqual(1, len(hits(relative + " and " + org + "/example-service#1")))
            with tempfile.TemporaryDirectory(prefix="service-ref-outside-", dir=root.parent) as outside_dir:
                outside = Path(outside_dir)
                (outside / org / "example-art").mkdir(parents=True)
                (root / "server/link").symlink_to(outside, target_is_directory=True)
                with patch(__name__ + ".ROOT", root):
                    self.assertEqual(1, len(hits("server/link/" + org + "/example-art")))
                    traversal = "server/../../" + outside.name + "/" + org + "/example-art"
                    self.assertEqual(1, len(hits(traversal)))

    def test_tracked_files_have_no_external_repository_refs(self):
        found = _scan_tracked_repository()
        self.assertEqual([], found, "cite the service's public contract (OpenAPI, public docs, error codes) instead")


if __name__ == "__main__":
    unittest.main()
