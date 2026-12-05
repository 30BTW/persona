"""Validate docs/feature-map.md without introducing a second metadata format.

A doc is cited by its section, `docs/x.md` ("Section"), resolved as scripts/test/test_doc_sections.py resolves quoted
section names; never by line number. Line numbers in the large docs moved every day while the map kept them: on
2026-12-06, 70 of the map's 127 doc anchors pointed at other text, and this test only noticed the one that fell on a
blank line.
"""
import ast
from pathlib import Path
import re
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import test_doc_sections  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
DOC = ROOT / "docs/feature-map.md"
HEADER = [
    "Subsystem", "Capability", "Public entry", "Implementation", "Code",
    "Test evidence", "Deployment", "Known gap", "Next step",
]
REF = re.compile(r"^([A-Za-z0-9_+@./-]+):(\d+|[A-Za-z_][A-Za-z0-9_]*\.test_[A-Za-z0-9_]+)$")
STATUS = {
    3: {"merged"},
    5: {"NOT_RUN", "PASS", "FAIL"},
    6: {"NOT_RUN", "deployed", "N/A"},
}


def cells(line):
    return [part.strip() for part in line.strip().strip("|").split("|")]


# A doc section, as the map writes it: `docs/x.md` ("Section").
DOC_SECTION = re.compile(r'`([A-Za-z0-9_+@./-]+\.md)` \("([^"]+)"\)')
# A doc cited by line, in backticks or in prose ("docs/x.md:19-21"): refused (name its section).
DOC_LINE = re.compile(r"(?<![A-Za-z0-9_+@./-])([A-Za-z0-9_+@./-]+\.md):(\d+(?:-\d+)?)")


def doc_sections(text):
    return DOC_SECTION.findall(text)


def references(text):
    for token in re.findall(r"`([^`]+)`", text):
        match = REF.fullmatch(token)
        if match and "/" in match[1]:
            yield match[1], match[2]


def has_python_test(text, path, anchor):
    class_name, method_name = anchor.split(".")
    return any(
        isinstance(node, ast.ClassDef)
        and node.name == class_name
        and any(
            isinstance(method, (ast.FunctionDef, ast.AsyncFunctionDef)) and method.name == method_name
            for method in node.body
        )
        for node in ast.parse(text, filename=path).body
    )


def feature_rows(lines):
    rows = []
    number = 0
    while number < len(lines):
        if cells(lines[number]) != HEADER:
            number += 1
            continue
        header = number + 1
        number += 2  # Skip the header and its Markdown delimiter.
        while number < len(lines) and lines[number].startswith("|"):
            rows.append((header, number + 1, cells(lines[number])))
            number += 1
    return rows


def validate(root, doc):
    errors = []
    lines = doc.read_text(encoding="utf-8").splitlines()
    rows = feature_rows(lines)
    if not rows:
        return ["no Feature Map rows found"]
    seen = set()
    for header, number, row in rows:
        where = f"docs/feature-map.md:{number}"
        if len(row) != len(HEADER):
            errors.append(f"{where}: expected {len(HEADER)} columns, found {len(row)}")
            continue
        if any(not value for value in row):
            errors.append(f"{where}: empty required cell")
        key = (row[0], row[1])
        if key in seen:
            errors.append(f"{where}: duplicate feature {key[0]} / {key[1]}")
        seen.add(key)
        for index, allowed in STATUS.items():
            status = row[index].split(" ", 1)[0]
            if status not in allowed:
                errors.append(f"{where}: {HEADER[index]} has invalid status {status!r}")
        if not any(anchor.isdecimal() for _, anchor in references(row[4])):
            errors.append(f"{where}: Code needs a `file:line` reference")
        if not list(references(row[5])) and not doc_sections(row[5]):
            errors.append(f"{where}: Test evidence needs a `file:line` or `file.py:Class.test_method` reference")
        if number == header + 2 and len(cells(lines[header])) != len(HEADER):
            errors.append(f"{where}: malformed table delimiter")
    checked = set()
    for number, line in enumerate(lines, 1):
        for path, line_number in DOC_LINE.findall(line):
            errors.append(f"docs/feature-map.md:{number}: {path}:{line_number} cites a doc by line, which moves; "
                          f"name its section: `{path}` (\"Section\")")
        for path, name in doc_sections(line):
            if (path, name) in checked:
                continue
            checked.add((path, name))
            source = root / path
            if path.startswith("/") or ".." in Path(path).parts or not source.is_file():
                errors.append(f"docs/feature-map.md:{number}: missing doc {path}")
                continue
            names, leads = test_doc_sections.targets(source.read_text(encoding="utf-8", errors="replace"))
            if not test_doc_sections.resolves(test_doc_sections.normalize(name), names, leads):
                errors.append(f"docs/feature-map.md:{number}: {path} has no section \"{name}\"")
        for path, anchor in references(line):
            if (path, anchor) in checked or path.endswith(".md"):  # a doc's line number is refused above
                continue
            checked.add((path, anchor))
            if path.startswith("/") or ".." in Path(path).parts:
                errors.append(f"docs/feature-map.md:{number}: {path} is not repository-relative")
                continue
            source = root / path
            if not source.is_file():
                errors.append(f"docs/feature-map.md:{number}: missing file {path}")
                continue
            text = source.read_text(encoding="utf-8", errors="replace")
            if not anchor.isdecimal():
                if source.suffix != ".py" or not has_python_test(text, path, anchor):
                    errors.append(f"docs/feature-map.md:{number}: missing Python test {path}:{anchor}")
                continue
            line_number = int(anchor)
            source_lines = text.splitlines()
            if not 1 <= line_number <= len(source_lines):
                errors.append(f"docs/feature-map.md:{number}: {path}:{line_number} is outside 1..{len(source_lines)}")
            elif not source_lines[line_number - 1].strip():
                errors.append(f"docs/feature-map.md:{number}: {path}:{line_number} is blank")
    return errors


class FeatureMapTests(unittest.TestCase):
    def test_repository_feature_map(self):
        self.assertEqual([], validate(ROOT, DOC))

    def test_python_test_reference_survives_line_insertions(self):
        header = "| " + " | ".join(HEADER) + " |\n" + "| " + " | ".join(["---"] * len(HEADER)) + " |\n"
        anchor = "scripts/test_pairing.py:PairingTests.test_exact_pair"
        row = (
            "| Hub | Pairing | Pair | merged — code | `server/pair.go:1` | "
            f"NOT_RUN — `{anchor}` | NOT_RUN — no environment | Gap | Next |\n"
        )
        definition = "class PairingTests:\n    def test_exact_pair(self):\n        pass\n"
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "server").mkdir()
            (root / "server/pair.go").write_text("func Pair() {}\n", encoding="utf-8")
            (root / "scripts").mkdir()
            source = root / "scripts/test_pairing.py"
            doc = root / "feature-map.md"
            doc.write_text(header + row, encoding="utf-8")

            source.write_text(definition, encoding="utf-8")
            self.assertEqual([], validate(root, doc))
            source.write_text("# An unrelated edit\n\n" + definition, encoding="utf-8")
            self.assertEqual([], validate(root, doc))
            source.write_text(definition.replace("PairingTests", "OtherTests"), encoding="utf-8")
            self.assertEqual([f"docs/feature-map.md:3: missing Python test {anchor}"], validate(root, doc))

    def test_fixture_checks(self):
        header = "| " + " | ".join(HEADER) + " |\n" + "| " + " | ".join(["---"] * len(HEADER)) + " |\n"
        row = "| Hub | Pairing | `POST /api/v1/pair` | merged — code | `server/pair.go:1` | NOT_RUN — `server/pair_test.go:2` | NOT_RUN — no environment | Gap | Next |\n"
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "server").mkdir()
            (root / "server/pair.go").write_text("func Pair() {}\n", encoding="utf-8")
            (root / "server/pair_test.go").write_text("package hub\nfunc TestPair() {}\n", encoding="utf-8")
            doc = root / "feature-map.md"
            doc.write_text(header + row, encoding="utf-8")
            self.assertEqual([], validate(root, doc))
            doc.write_text(header + row.replace("merged —", "unknown —"), encoding="utf-8")
            self.assertTrue(any("invalid status" in error for error in validate(root, doc)))
            doc.write_text(header + row.replace("server/pair.go:1", "server/missing.go:1"), encoding="utf-8")
            self.assertTrue(any("missing file" in error for error in validate(root, doc)))
            doc.write_text(header + row.replace("server/pair_test.go:2", "server/pair_test.go:3"), encoding="utf-8")
            self.assertTrue(any("outside 1..2" in error for error in validate(root, doc)))
            doc.write_text(header + row.replace("server/pair.go:1", "/tmp/pair.go:1"), encoding="utf-8")
            self.assertTrue(any("not repository-relative" in error for error in validate(root, doc)))

    def test_a_doc_is_cited_by_section_not_line(self):
        header = "| " + " | ".join(HEADER) + " |\n" + "| " + " | ".join(["---"] * len(HEADER)) + " |\n"
        row = ("| Hub | Pairing | Pair | merged — code.<br>Guide: GUIDE | `server/pair.go:1` | "
               "NOT_RUN — `server/pair_test.go:2` | NOT_RUN — no environment | GAP | Next |\n")
        guide = "# Hub\n\nIntro.\n\n## Pairing (#12)\n\nA code is good for five minutes.\n"
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "server").mkdir()
            (root / "server/pair.go").write_text("func Pair() {}\n", encoding="utf-8")
            (root / "server/pair_test.go").write_text("package hub\nfunc TestPair() {}\n", encoding="utf-8")
            (root / "docs").mkdir()
            (root / "docs/hub.md").write_text(guide, encoding="utf-8")
            doc = root / "feature-map.md"

            def check(guide_ref, gap="Gap"):
                doc.write_text(header + row.replace("GUIDE", guide_ref).replace("GAP", gap), encoding="utf-8")
                return validate(root, doc)

            self.assertEqual([], check('`docs/hub.md` ("Pairing")'))
            # The section survives lines added above it; a line number would not.
            (root / "docs/hub.md").write_text("# Hub\n\nMore intro.\n" + guide[5:], encoding="utf-8")
            self.assertEqual([], check('`docs/hub.md` ("Pairing")'))
            self.assertEqual(['docs/feature-map.md:3: docs/hub.md has no section "Unpairing"'],
                             check('`docs/hub.md` ("Unpairing")'))
            for cited, line in (("`docs/hub.md:7`", "7"), ("docs/hub.md:6-7", "6-7")):
                errors = check('`docs/hub.md` ("Pairing")', gap=f"See {cited}")
                self.assertEqual(1, len(errors), errors)
                self.assertIn(f"docs/hub.md:{line} cites a doc by line", errors[0])


if __name__ == "__main__":
    unittest.main()
