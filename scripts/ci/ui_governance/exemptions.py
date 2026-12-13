"""Bind legacy Web exemptions to the controls they protect, never to source lines."""
from collections import defaultdict
from functools import lru_cache
from pathlib import Path
import re
import sys

from ui_placement_parity import PlacementError
from .lexical import ID, LEXEME, NAME, closing_tokens, literal, object_fields, opening

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "test"))
from core_paths import is_test_only
import module_classification as classification

CLASSIFICATION = "schema/module-classification.txt"
FROZEN = "spec/ui-governance/legacy_exemptions.json"
MARKER = "ui-placement-ok:"
TARGET = "legacy-target/"
RAW_TAGS = {"button", "Button", "IconButton", "Menu", "MenuItem", "DropdownMenuItem", "DropdownMenu.Item"}
ITEM_ROLES = {"menuitem", "menuitemcheckbox", "menuitemradio"}


def web_source(path):
    return path.startswith("web/src/") and re.search(r"\.[cm]?[jt]sx?$", path) and not is_test_only(path)


def core_web(text):
    """Use the nearest classified directory, including Core-owned extension hosts."""
    try:
        _, rules = classification.parse(text)
    except classification.FormatError as error:
        raise PlacementError(f"{CLASSIFICATION}: {error}") from error

    @lru_cache(maxsize=None)
    def is_core(directory):
        if directory == "web/src":
            return True
        owner, _ = classification.classify(directory, "web", rules)
        return owner == classification.CORE if owner else is_core(directory.rsplit("/", 1)[0])

    def covers(path):
        if not web_source(path):
            return False
        parts = path.split("/")[2:-1]
        if path.endswith(".d.ts") or set(parts) & {"plugins", "modules", "test", "tests", "fixtures", "__fixtures__", "node_modules"}:
            return False
        if "extensions" in parts and parts != ["views", "extensions"]:
            return False
        return is_core(path.rsplit("/", 1)[0])

    return covers


def annotated_tokens(text):
    """Associate each directive with the next token across ordinary comments and JSX comment wrappers."""
    lexed, comments = [], []
    for match in LEXEME.finditer(text):
        if match.lastgroup != "comment":
            lexed.append(match)
        elif MARKER in match[0]:
            comments.append((len(lexed), match))
    words = [match[0] for match in lexed]
    markers = defaultdict(list)
    for at, match in comments:
        if at and words[at - 1:at + 1] == ["{", "}"]:
            at += 1
        while words[at:at + 2] == ["{", "}"] and lexed[at].end() < lexed[at + 1].start():
            at += 2
        markers[at].extend([match] * match[0].count(MARKER))
    return lexed, words, markers


def owners(words, ends):
    """Named function and arrow bodies containing the target, independent of nearby statements."""
    for at, word in enumerate(words[:-2]):
        if word == "function" and words[at + 2] == "(":
            body = ends.get(at + 2, at) + 1
            if words[body:body + 1] == [":"]:
                while body < len(words) and words[body] not in {"{", ";"}:
                    body += 1
        elif word == "const" and words[at + 2] == "=":
            params = at + 3
            arrow = ends.get(params, params) + 1
            if words[arrow:arrow + 2] != ["=", ">"]:
                continue
            body = arrow + 2
        else:
            continue
        if body in ends:
            yield body, ends[body], words[at + 1]
        elif words[body:body + 1] == ["<"]:
            stop = body
            while stop < len(words) and words[stop] not in {";", "}", "const", "export", "function"}:
                stop = ends.get(stop, stop) + 1
            yield body - 1, stop, words[at + 1]


def anchor(value):
    """A literal, a reference, or a call's symbol and simple argument, not its implementation."""
    if not value:
        return ""
    if literal(value) is not None:
        return repr(literal(value))
    for index in range(len(value) - 1):
        if value[index:index + 2] == ["=", ">"]:
            value = value[index + 2:]
            break
    if value[:1] == ["{"]:
        statements = [index for index, word in enumerate(value[:-2]) if word == ";"]
        if statements:
            value = value[statements[-1] + 1:]
    for index, word in enumerate(value):
        if NAME.fullmatch(word) and word not in {"void", "return", "async", "await", "if", "const", "try"}:
            if value[index + 1:index + 2] == ["("] and index + 2 < len(value):
                argument = value[index + 2]
                if argument[0] in "'\"`":
                    return f"{word}({argument[1:-1]!r})"
                if NAME.fullmatch(argument):
                    return f"{word}({argument})"
            return word
    return ""


def signature(tag, attrs, words, end):
    fields = []
    for name in ("data-testid", "testId", "data-ui-placement", "id", "key", "role", "name", "href", "items",
                 "anchor", "onClick", "onSelect", "aria-label", "label", "title", "icon"):
        if name in attrs and (value := anchor(attrs[name])):
            fields.append(f"{name}={value}")
    if words[end] == ">" and not {"label", "aria-label", "testId", "data-testid"}.intersection(attrs):
        start = end + 1
        while words[start:start + 2] == ["{", "}"]:
            start += 2
        if words[start:start + 2] == ["{", "t"]:
            fields.append(anchor(words[start + 1:start + 5]))
        elif words[start:start + 1] == ["{"] and words[start + 2:start + 3] == ["}"]:
            fields.append("{" + words[start + 1] + "}")
        else:
            while start < len(words) and words[start] not in {"<", "{"}:
                fields.append(words[start])
                start += 1
    return " ".join([f"<{tag}>", *fields]).strip()


def status_jump(parent, attrs, guarded):
    """Only a direct jump to the record whose presence gates the inline status."""
    tag, container = parent
    if tag not in {"div", "aside", "section", "p", "span"}:
        return False
    classes = literal(container.get("className", [])) or ""
    role = literal(container.get("role", []))
    banner = role is None and any(name.endswith("-banner") for name in classes.split())
    if not banner and role not in {"status", "alert"}:
        return False
    handler = attrs.get("onClick", [])
    if handler[:4] != ["(", ")", "=", ">"]:
        return False
    call = handler[4:]
    if call[:1] == ["{"] and call[-1:] == ["}"]:
        call = call[1:-1]
        if call[-1:] == [";"]:
            call.pop()
    return (len(call) == 4 and call[0] in {"onOpen", "open", "navigate"} and call[1] == "("
            and call[2] in guarded and call[3] == ")")


def web_findings(text, migrated=False, frozen=()):
    """Count directives everywhere in Core; count raw actions only in migrated hosts.

    A migrated target and its comment have separate ceilings. Removing only the
    comment cannot create a new action, nor can it free a slot for a new target.
    """
    findings = defaultdict(list)
    if not migrated and MARKER not in text:
        return findings
    lexed, words, markers = annotated_tokens(text)
    ends = closing_tokens(words)
    scopes = list(owners(words, ends))

    def record(at, node, raw=None):
        comments = markers.pop(at, [])
        owner = next((name for start, end, name in reversed(scopes) if start < at < end), "module")
        identity = f"{owner}/{node}"
        for comment in comments:
            findings[MARKER + identity].append(text.count("\n", 0, comment.start()) + 1)
        if raw:
            allowed = any(re.match(r"(?:/\*|//)\s*ui-placement-ok:\s*[^\s*]", comment[0]) for comment in comments)
            target = TARGET + identity
            if migrated or allowed:
                key = target if allowed or target in frozen else "raw/" + raw
                findings[key].append(text.count("\n", 0, lexed[at].start()) + 1)

    stack, forms, guards = [], [], []
    for at, word in enumerate(words[:-1]):
        if word == "if" and words[at + 1:at + 3] == ["(", "!"] and words[at + 4:at + 5] == [")"]:
            start = at + 5
            if words[start:start + 1] == ["{"]:
                start += 1
            if words[start:start + 2] == ["return", "null"]:
                end = next((end for begin, end, _ in reversed(scopes) if begin < at < end), at)
                guards.append((words[at + 3], end))
        if word != "<" or lexed[at].end() != lexed[at + 1].start():
            continue
        if words[at + 1] == "/":
            if stack and words[at + 2:at + 3] == [stack[-1][0]]:
                tag, _, start = stack.pop()
                if tag == "form":
                    forms.append((start, at))
            continue
        tag = words[at + 1]
        if not NAME.fullmatch(tag) or (at and lexed[at - 1].end() == lexed[at].start()
                                      and NAME.fullmatch(words[at - 1]) and words[at - 1] != "return"):
            continue
        end, attrs = opening(words, ends, at + 2)
        if end is None:
            continue
        role = literal(attrs.get("role", []))
        if at in markers or (migrated and (tag in RAW_TAGS or role in ITEM_ROLES)):
            raw = role if role in ITEM_ROLES else f"<{tag}>" if tag in RAW_TAGS else None
            if any(name == "form" for name, _, _ in stack) or (
                tag == "button" and stack and status_jump(stack[-1][:2], attrs, {name for name, stop in guards if at < stop})
            ):
                raw = None
            record(at, signature(tag, attrs, words, end), raw)
        if words[end] == ">":
            stack.append((tag, attrs, at))
    for at, fields in object_fields(words, ends, {"key", "label", "onSelect"}):
        if "key" not in fields or (not migrated and at not in markers):
            continue
        row = len(fields) == 3 and re.fullmatch(ID, "".join(fields["key"]))
        raw = "MenuItem row" if row and not any(start < at < end for start, end in forms) else None
        record(at, "MenuItem key=" + anchor(fields["key"]), raw)
    for at in list(markers):
        record(at, "unbound")
    return findings


def raw_actions(text):
    return {key: lines for key, lines in web_findings(text, migrated=True).items() if key.startswith("raw/")}
