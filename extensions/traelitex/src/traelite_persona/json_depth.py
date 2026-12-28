"""Bounded JSON decoding: an explicit nesting limit independent of the interpreter's recursion limit.

Python 3.12 and earlier raise RecursionError for very deeply nested JSON; Python 3.13+ decodes it without error.
The lexical depth check runs in O(n), skips string literals and escapes, and raises ValueError before json.loads.
"""
import json

MAX_JSON_DEPTH = 128


def check_depth(text, max_depth=MAX_JSON_DEPTH):
    """Raise ValueError when text nests arrays or objects deeper than max_depth."""
    depth = 0
    in_string = False
    escaped = False
    for ch in text:
        if in_string:
            if escaped:
                escaped = False
            elif ch == "\\":
                escaped = True
            elif ch == '"':
                in_string = False
        elif ch == '"':
            in_string = True
        elif ch == "[" or ch == "{":
            depth += 1
            if depth > max_depth:
                raise ValueError("JSON nesting too deep")
        elif ch == "]" or ch == "}":
            depth -= 1
            if depth < 0:
                raise ValueError("unbalanced JSON")
    if in_string or depth != 0:
        raise ValueError("malformed JSON")
    return text


def loads(text, max_depth=MAX_JSON_DEPTH):
    """json.loads for untrusted text with an explicit nesting limit (raises ValueError like json.loads)."""
    if text.count("[") + text.count("{") > max_depth:
        check_depth(text, max_depth)
    return json.loads(text)
