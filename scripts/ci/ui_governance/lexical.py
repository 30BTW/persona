"""Shared JSX, collection and object lexemes for the placement checks."""
import re


LEXEME = re.compile(
    r'(?P<comment>//[^\n]*|/\*[\s\S]*?\*/)'
    r"""|"(?:\\.|[^"\\\n])*"|(?<!\w)'(?:\\.|[^'\\\n])*'|\x60(?:\\[\s\S]|[^\\\x60])*\x60"""
    r"|[\w$.-]+|[^\s]"
)
NAME = re.compile(r"[A-Za-z_$][\w$.-]*")
ID = r"""["']([\w:/.-]+)["']"""
ARRAY = r"\[\s*(?:" + ID + r"\s*(?:,\s*" + ID + r"\s*)*,?)?\s*\]"


def source_without_comments(text):
    """Keep string literals and line positions while ignoring actual source comments."""
    return re.sub(LEXEME, lambda token: re.sub(r"[^\n]", " ", token[0]) if token.lastgroup == "comment" else token[0], text)


def tokens(text):
    return [match for match in LEXEME.finditer(text) if match.lastgroup != "comment"]


def closing_tokens(words):
    stack, ends = [], {}
    pairs = {"(": ")", "[": "]", "{": "}"}
    for i, word in enumerate(words):
        if word in pairs:
            stack.append(i)
        elif stack and word == pairs[words[stack[-1]]]:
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


def opening(words, ends, start):
    """Read just the direct attributes of a JSX opening, skipping nested expressions."""
    attrs = {}
    at = start
    while at < len(words):
        word = words[at]
        if word == ">" or words[at:at + 2] == ["/", ">"]:
            return at, attrs
        if word == "{" and at in ends:
            at = ends[at] + 1
            continue
        if not NAME.fullmatch(word):
            break
        at += 1
        if words[at:at + 1] == ["="]:
            value = at + 1
            at = ends.get(value, value) + 1
            attrs[word] = words[value + 1:at - 1] if value in ends else words[value:at]
    return None, {}


def literal(value):
    if len(value) == 1 and value[0][0] in "'\"`":
        return value[0][1:-1]
    return None
