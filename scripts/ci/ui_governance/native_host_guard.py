"""Compare actions in native Core shell, message and task hosts.

The slot catalog names containers, action builders and their bindings. Anonymous controls are counted by surface and kind. Named targets,
IDs and placement keys distinguish substitutions without comparing closure bodies.
compare() takes two path-to-text snapshots. check() reads the relevant Git blobs
for a changed_ratchets.Change, including the result of merging onto the base.
"""
from collections import Counter, defaultdict
from functools import lru_cache
import re

from . import discovery, parity, slots
from .lexical import closing_tokens, literal


VIEWS = 'apple/Persona/Views/'
INDEX = 'harmony/entry/src/main/ets/pages/Index.ets'
CONVERSATION = 'harmony/entry/src/main/ets/components/Conversation.ets'
COMPOSER = 'harmony/entry/src/main/ets/components/ConversationComposerTools.ets'
CHROME = parity.ANDROID_CHAT + 'ChatChrome.kt'
AGENT_MENU = VIEWS + 'Chats/AgentActionMenu.swift'


TOKEN = re.compile(r'[\w$]+|::|==|!=|=>|\S')
COMMENT = re.compile(r'/\*|\*/')
REGEX_PREFIX = set('([{,:;=+-*/%&|^!?~<>') | {
    '==', '!=', '=>', 'return', 'throw', 'case', 'in', 'where', 'if', 'guard', 'while', 'switch', 'try', 'await', 'yield',
}
JS_REGEX_PREFIX = REGEX_PREFIX | {'}', 'of', 'instanceof', 'typeof', 'void', 'delete', 'new', 'else', 'do'}
BARE_REGEX = re.compile(r'(?![\s/*)])(?:\\[^\r\n]|[^\\/\r\n])+(?<![ \t])/')
JS_REGEX = re.compile(r'(?:\\[^\r\n]|\[(?:\\[^\r\n]|[^\\\]\r\n])*\]|[^\\/\r\n\[])+/[a-zA-Z]*')
JS_LANGUAGES = frozenset({'ets', 'ts'})


@lru_cache(maxsize=None)
def span_pattern(language, interpolated):
    if language in JS_LANGUAGES:
        # TypeScript / ArkTS has no triple-quoted or #-raw strings, and supports /.../ regex literals.
        pattern = r'//[^\n]*|/\*|(?P<quote>["\'`])|(?P<regex>/)'
        return re.compile(pattern + (r'|[(){}]' if interpolated else ''))
    # Swift's opening triple quote requires a newline. A raw string can itself start with quotes.
    triple = r'"""(?=[\r\n])' if language == 'swift' else '"""'
    pattern = r'//[^\n]*|/\*|(?P<quote>#*(?:' + triple + r'|["\'`]))'
    if language == 'swift':
        pattern += r'|(?P<regex>#*/)'
    return re.compile(pattern + (r'|[(){}]' if interpolated else ''))


@lru_cache(maxsize=16)
def literal_pattern(quote, raw, language):
    interpolation = '\\' + raw + '(' if language == 'swift' else '${'
    pattern = re.compile('|'.join([re.escape(quote + raw), re.escape(interpolation), re.escape('\\' + raw) + '.']))
    return pattern, interpolation


def literal_end(text, match, language):
    quote = match['quote'].lstrip('#')
    raw = match['quote'].removesuffix(quote)
    pattern, interpolation = literal_pattern(quote, raw, language)
    offset = match.end()
    while marker := pattern.search(text, offset):
        if marker[0] == quote + raw:
            end = marker.end()
            if raw == '' and quote == '"""':
                # A raw string that ends with a literal quote joins that quote to the
                # closing delimiter (e.g. Kotlin's """" ): the whole quote run is the
                # end, with its last three quotes closing the literal.
                while end < len(text) and text[end] == '"':
                    end += 1
            return end
        offset = marker.end()
        if marker[0] == interpolation and (language in ('swift', 'kt') or quote == '`'):
            _, offset = scan(text, language, offset, interpolated=True)
    raise ValueError('unterminated literal')


def _append_chunk(text, start, end, words, lines, cur_line):
    if start >= end:
        return cur_line
    chunk = text[start:end]
    if '\n' not in chunk:
        toks = TOKEN.findall(chunk)
        if toks:
            words.extend(toks)
            lines.extend([cur_line] * len(toks))
        return cur_line
    parts = chunk.split('\n')
    for idx, part in enumerate(parts):
        if part:
            toks = TOKEN.findall(part)
            if toks:
                words.extend(toks)
                lines.extend([cur_line + idx] * len(toks))
    return cur_line + len(parts) - 1


def _scan_tokens(text, language, offset=0, *, interpolated=False, line=1):
    """Split code between literals, tracking 1-based line numbers for every emitted token."""
    words = []
    lines = []
    cur_line = line
    pattern = span_pattern(language, interpolated)
    nesting = 1
    while match := pattern.search(text, offset):
        cur_line = _append_chunk(text, offset, match.start(), words, lines, cur_line)
        token_start = match.start()
        token_line = cur_line
        offset = match.end()
        if match[0].startswith('//'):
            continue
        if match[0] == '/*':
            if language in JS_LANGUAGES:
                end = text.find('*/', offset)
                if end < 0:
                    raise ValueError('unterminated comment')
                offset = end + 2
                cur_line += text.count('\n', token_start, offset)
                continue
            depth = 1
            while depth:
                marker = COMMENT.search(text, offset)
                if not marker:
                    raise ValueError('unterminated comment')
                depth += 1 if marker[0] == '/*' else -1
                offset = marker.end()
            cur_line += text.count('\n', token_start, offset)
            continue
        if match['quote']:
            offset = literal_end(text, match, language)
        elif match[0] == '/':
            # A slash after a value is division, even if another slash follows on this line.
            prefixes = JS_REGEX_PREFIX if language in JS_LANGUAGES else REGEX_PREFIX
            regex_pattern = JS_REGEX if language in JS_LANGUAGES else BARE_REGEX
            if (not words or words[-1] in prefixes) and (regex := regex_pattern.match(text, offset)):
                offset = regex.end()
        elif match.lastgroup == 'regex':
            delimiter = '/' + match[0][:-1]
            end = text.find(delimiter, offset)
            if end < 0:
                raise ValueError('unterminated regex literal')
            offset = end + len(delimiter)
        elif match[0] in ('(', '{'):
            nesting += 1
        elif match[0] in (')', '}'):
            nesting -= 1
            if not nesting:
                cur_line += text.count('\n', token_start, offset)
                return words, lines, offset, cur_line
        cur_line += text.count('\n', token_start, offset)
        words.append(text[token_start:offset])
        lines.append(token_line)
    cur_line = _append_chunk(text, offset, len(text), words, lines, cur_line)
    return words, lines, len(text), cur_line


def scan(text, language, offset=0, *, interpolated=False):
    """Split code between literals, stopping at the matching delimiter inside an interpolation."""
    words, _, end, _ = _scan_tokens(text, language, offset, interpolated=interpolated)
    return words, end


class Source:
    def __init__(self, text, language):
        self.language = language
        self.words, self.lines, _, _ = _scan_tokens(text, language)
        self.ends = closing_tokens(self.words)
        if 2 * len(self.ends) != sum(map(self.words.count, '()[]{}')):
            raise ValueError('unbalanced delimiters')

    def direct(self, start):
        index = start + 1
        while index < self.ends[start]:
            yield index
            index = self.ends.get(index, index) + 1

    def arguments(self, start, stop=None):
        first = start + 1
        for index in self.direct(start):
            if self.words[index] in (',', stop):
                if first < index:
                    yield first, index
                if self.words[index] == stop:
                    return
                first = index + 1
        if first < self.ends[start]:
            yield first, self.ends[start]

    def fields(self, start):
        return {self.words[first]: self.words[first + 2:end] for first, end in self.arguments(start)
                if first + 2 < end and self.words[first + 1] in (':', '=')}

    def after(self, index, symbol):
        return self.ends[index] + 1 if self.words[index:index + 1] == [symbol] else index

    def body(self, index):
        index = self.after(index + 1, '(')
        while index < len(self.words):
            if self.words[index] == '{':
                return index
            if self.words[index:index + 3] == ['=', 'buildList', '{']:
                return index + 2
            if self.words[index] in ('=', ';', '}', 'func', 'var', 'fun'):
                return None
            index = self.ends.get(index, index) + 1


def placements(path, source):
    """Yield (local binding, wire ID, explicitly hidden) for header declarations only."""
    words = source.words
    if path == parity.ANDROID_HEADER:
        start = source.body(words.index('ConversationHeaderAction'))
        for first, end in source.arguments(start, ';'):
            args = [words[left:right] for left, right in source.arguments(first + 1)]
            named = source.fields(first + 1)
            visibility = named.get('defaultVisibility', args[3] if len(args) > 3 else [])
            yield words[first], literal(named.get('placementName', args[0])), visibility in (
                ['UIPlacementVisibility', '.', 'Hidden'], ['Hidden'])
    elif path == parity.HARMONY_CHAT:
        start = words.index('[', words.index('=', words.index('HEADER_ACTIONS')))
        constants = {}
        for index, word in enumerate(words[:start]):
            if word == 'const':
                value = words.index('=', index) + 1
                constants[words[index + 1]] = literal(words[value:value + 1])
        for first, end in source.arguments(start):
            fields = source.fields(first)
            identifier = fields['id']
            yield (literal(fields['menuID']), literal(identifier) or constants.get(identifier[0]),
                   literal(fields.get('defaultVisibility', [])) == 'hidden')
    else:
        start = source.body(words.index('ConversationHeaderPlacement'))
        defaults = next((source.body(index) for index in source.direct(start) if words[index] == 'defaultVisibility'), None)
        if defaults is None:
            raise ValueError('missing Apple header defaults')
        hidden = set()
        for index in range(defaults, source.ends[defaults]):
            if words[index] == 'case':
                colon = words.index(':', index)
                value = colon + 1 + (words[colon + 1] == 'return')
                if words[value:value + 2] == ['.', 'hidden']:
                    hidden.update(words[index + 2:colon:3])
        for index in source.direct(start):
            if words[index] == 'case':
                yield words[index + 1], literal(words[index + 3:index + 4]), words[index + 1] in hidden


def task_toolbar(source, start, scope):
    """Only the inline action row, excluding Harmony task content, forms and retry states."""
    layout, marker = ('Row', 'boardPlacement') if scope == 'listPane' else ('Flex', 'topTaskActions')
    for pos in range(start + 1, source.ends[start]):
        if source.words[pos] == layout:
            body = source.after(pos + 1, '(')
            if source.words[body] == '{' and marker in source.words[body:source.ends[body]]:
                yield body + 1, source.ends[body], scope


def regions(path, source, builders):
    """Only declarations and actual action slots, never the body of a chat screen."""
    words = source.words
    language = path.rsplit('.', 1)[-1]
    slot_owners = {name.partition('.')[0] for name in builders if '.' in name}
    bars = {'TopAppBar', 'CenterAlignedTopAppBar', 'JTopBar', 'ChatTopBar', 'ChatActionsSheet'}
    candidates = builders | slot_owners | bars | {'ToolbarItem', 'ToolbarItemGroup', 'toolbar'}
    for index, word in enumerate(words[:-1]):
        if word not in candidates:
            continue
        previous = words[index - 1] if index else ''
        if word in builders and (previous in ('struct', 'enum', 'func', 'fun', 'var', 'get', 'function', 'component') or
                                 language == 'kt' and previous == 'class' or
                                 previous == '.' and index >= 3 and words[index - 3] == 'fun' or
                                 language == 'ets' and previous != '.' and words[index + 1] == '('):
            if word == 'navigationItems':
                start = words.index('listOf', index) + 1
            else:
                start = source.body(index)
            if start is None:
                continue
            if word in ('listPane', 'detailBody'):
                yield from task_toolbar(source, start, word)
            else:
                yield start + 1, source.ends[start], word
        if language == 'swift' and ('toolbar' in builders and word in ('ToolbarItem', 'ToolbarItemGroup', 'toolbar')
                                        or word == 'pageToolbar' and word in builders):
            start = source.after(index + 1, '(')
            if words[start:start + 1] == ['{']:
                yield index, source.ends[start] + 1, 'pageToolbar' if word == 'pageToolbar' else 'toolbar'
        if language != 'kt':
            continue
        if 'optional' in builders and words[index:index + 4] == ['optional', '=', 'buildMap', '{']:
            yield index + 4, source.ends[index + 3], 'optional'
        app_bar = word in bars
        if previous == 'fun' or not (app_bar or word in slot_owners):
            continue
        if words[index + 1] == '(':
            for first, end in source.arguments(index + 1):
                slot = word + '.' + words[first]
                if words[first + 1] == '=' and (slot in builders or
                                                app_bar and words[first] in ('actions', 'navigationIcon')):
                    yield first + 2, end, slot
        start = source.after(index + 1, '(')
        if word in ('ChatTopBar', 'JTopBar') and words[start:start + 1] == ['{']:
            yield start + 1, source.ends[start], word + '.actions'


def identity(value):
    """A stable ID or named target, never a label, icon or callback implementation."""
    if len(value) > 2 and value[1] == '+' and literal(value[:1]):
        return literal(value[:1]) + '*'
    return literal(value) or (''.join(value) if all(re.fullmatch(r'[\w$]+|\.|::', part) for part in value) else '')


def jaction(source, start):
    """Kotlin puts onClick in the arguments or in a trailing lambda."""
    w = source.words
    end = source.ends[start] + 1
    target = (w[end + 1:source.ends[end]] if w[end:end + 1] == ['{']
              else source.fields(start).get('onClick', []))
    # Some menus dismiss the sheet before dispatching. Retain both calls, never the label.
    return operation(target, multiple=True).removeprefix('::')


def _is_coordinate_tap(words, fields, target):
    """Whether an ``onTapGesture`` is spatial point picking rather than a page action.

    SwiftUI has no separate pointer-input gesture, so chart/canvas/calendar coordinate
    picking uses ``onTapGesture(coordinateSpace:)`` and reads the supplied point's ``x``
    or ``y``. This is the SwiftUI counterpart of Android's ``pointerInput {
    detectTapGestures }``. It must explicitly name a coordinate space and actually read
    the coordinate; dropping the point (``_ in``) or never touching ``x``/``y`` fails
    closed so an ordinary business tap keeps being counted.
    """
    if 'coordinateSpace' not in fields:
        return False
    body = target
    if 'in' in body:
        cut = body.index('in')
        if cut and body[cut - 1] == ')':
            # A single parenthesized parameter: `(point) in ...`.
            if cut < 3 or body[cut - 3] != '(':
                return False
            param = body[cut - 2]
        else:
            param = body[cut - 1] if cut else ''
        if param == '_' or not re.fullmatch(r'[\w$]+', param):
            return False
        tokens = body[cut + 1:]
        return any(tokens[k] == param and tokens[k + 1:k + 2] == ['.']
                   and tokens[k + 2:k + 3] in (['x'], ['y'])
                   for k in range(len(tokens) - 2))
    # Anonymous shorthand has no `in`: `{ select($0.x, ...) }`.
    return any(body[k] == '$0' and body[k + 1:k + 2] == ['.']
               and body[k + 2:k + 3] in (['x'], ['y'])
               for k in range(len(body) - 2))


_KT_CONT_AFTER = frozenset({
    '?', ':', '.', '::', ',', '=', '+', '-', '*', '/', '%', '&', '|', '!',
    '==', '!=', '<', '>', 'else', 'if', 'when', 'is', 'in', 'as',
})
_KT_CONT_BEFORE = frozenset({'.', '::', '?', ':'})
_JROW_TITLE_ONLY = frozenset({
    'title', 'subtitle', 'leadingIcon', 'leading', 'value', 'destructive',
    'subtitleLines', 'titleAccessory', 'changingValue', 'leadingIconTint',
    'titleLead', 'subtitleMark', 'titleLines',
})
_JROW_CONTENT_ONLY = frozenset({'content', 'onClickLabel'})


def _strip_outer_parens_span(source, start, end):
    """Strip balanced outer parentheses enclosing the entire [start, end) token span."""
    words = source.words
    while start + 1 < end and words[start] == '(' and source.ends[start] == end - 1:
        start += 1
        end -= 1
    return start, end


def _split_top_elvis(source, start, end):
    """Return the index of the first top-level Kotlin Elvis `?:` operator in [start, end), or None."""
    words = source.words
    pos = start
    while pos < end:
        if pos + 1 < end and words[pos:pos + 2] == ['?', ':']:
            return pos
        pos = source.ends.get(pos, pos) + 1
    return None


def _find_matching_else(source, then_pos, end):
    """Find the `else` token paired with the `if` whose then-branch starts at `then_pos`."""
    words = source.words
    depth = 0
    pos = then_pos
    while pos < end:
        word = words[pos]
        if word == 'if':
            depth += 1
        elif word == 'else':
            if depth == 0:
                return pos
            depth -= 1
        pos = source.ends.get(pos, pos) + 1
    return None


def _when_branch_values(source, body, close):
    """Yield (start, end) spans for branch value expressions in a Kotlin `when { ... }` body.

    Uses top-level `->` anchors, `;` separators, and 1-based token line breaks so both dead and live
    values separate cleanly from multi-token conditions on the following branch.
    """
    words = source.words
    lines = source.lines
    arrows = []
    pos = body + 1
    while pos < close:
        if pos + 1 < close and words[pos:pos + 2] == ['-', '>']:
            arrows.append(pos)
            pos += 2
            continue
        pos = source.ends.get(pos, pos) + 1
    for idx, arrow in enumerate(arrows):
        val_start = arrow + 2
        limit = arrows[idx + 1] if idx + 1 < len(arrows) else close
        if idx == len(arrows) - 1:
            val_end = close
        else:
            if_limit = limit - 1 if limit > val_start and words[limit - 1] == 'else' else limit
            pos = val_start
            open_ifs = 0
            prev_end_tok = None
            prev_word = None
            val_end = None
            while pos < limit:
                word = words[pos]
                if word == ';':
                    val_end = pos
                    break
                if prev_end_tok is not None and open_ifs == 0 and lines[pos] > lines[prev_end_tok]:
                    if prev_word not in _KT_CONT_AFTER and word not in _KT_CONT_BEFORE:
                        val_end = pos
                        break
                if word == 'if' and pos + 1 < limit and words[pos + 1] == '(':
                    then_pos = source.ends[pos + 1] + 1
                    if _find_matching_else(source, then_pos, if_limit) is not None:
                        open_ifs += 1
                    prev_end_tok = source.ends[pos + 1]
                    prev_word = ')'
                    pos = prev_end_tok + 1
                    continue
                if word == 'when':
                    after_subj = source.after(pos + 1, '(')
                    if after_subj < limit and words[after_subj] == '{':
                        end_tok = source.ends[after_subj]
                        prev_end_tok = end_tok
                        prev_word = '}'
                        pos = end_tok + 1
                        continue
                if word == 'else' and open_ifs > 0:
                    open_ifs -= 1
                end_tok = source.ends.get(pos, pos)
                prev_end_tok = end_tok
                prev_word = words[end_tok]
                pos = end_tok + 1
            if val_end is None:
                val_end = limit - 1 if limit > val_start + 1 else limit
        while val_start < val_end and words[val_start] == ';':
            val_start += 1
        while val_end > val_start and words[val_end - 1] == ';':
            val_end -= 1
        yield val_start, val_end


def _last_kotlin_statement(source, start, end):
    """Return the (stmt_start, stmt_end) span of the last top-level statement in a Kotlin block."""
    words = source.words
    lines = source.lines
    while start < end and words[start] == ';':
        start += 1
    while end > start and words[end - 1] == ';':
        end -= 1
    if start >= end:
        return start, end
    stmt_start = start
    pos = start
    open_ifs = 0
    prev_end_tok = None
    prev_word = None
    while pos < end:
        word = words[pos]
        if word == ';':
            pos += 1
            while pos < end and words[pos] == ';':
                pos += 1
            if pos < end:
                stmt_start = pos
            open_ifs = 0
            prev_end_tok = None
            prev_word = None
            continue
        if prev_end_tok is not None and open_ifs == 0 and lines[pos] > lines[prev_end_tok]:
            if prev_word not in _KT_CONT_AFTER and word not in _KT_CONT_BEFORE and word != 'else':
                stmt_start = pos
        if word == 'if' and pos + 1 < end and words[pos + 1] == '(':
            then_pos = source.ends[pos + 1] + 1
            if _find_matching_else(source, then_pos, end) is not None:
                open_ifs += 1
            prev_end_tok = source.ends[pos + 1]
            prev_word = ')'
            pos = prev_end_tok + 1
            continue
        if word == 'when':
            after_subj = source.after(pos + 1, '(')
            if after_subj < end and words[after_subj] == '{':
                end_tok = source.ends[after_subj]
                prev_end_tok = end_tok
                prev_word = '}'
                pos = end_tok + 1
                continue
        if word == 'else' and open_ifs > 0:
            open_ifs -= 1
        end_tok = source.ends.get(pos, pos)
        prev_end_tok = end_tok
        prev_word = words[end_tok]
        pos = end_tok + 1
    while stmt_start < end and words[stmt_start] == ';':
        stmt_start += 1
    while end > stmt_start and words[end - 1] == ';':
        end -= 1
    return stmt_start, end


def _callback_branches(source, start, end, *, allow_block=False):
    """Yield live (kind, start, end) callback branches for a Kotlin click/long-click expression.

    `kind` is `'lambda'` for a click-executed `{ ... }` lambda literal and `'expr'` for a non-lambda
    expression evaluating to `(() -> Unit)?`. Yields nothing if and only if the expression can never
    execute anything beyond null, Unit, or empty/all-null branches.
    """
    words = source.words
    while start < end and words[start] == ';':
        start += 1
    while end > start and words[end - 1] == ';':
        end -= 1
    had_parens = False
    while start + 1 < end and words[start] == '(' and source.ends[start] == end - 1:
        had_parens = True
        start += 1
        end -= 1
    if had_parens:
        allow_block = False
    if start >= end:
        return
    if end == start + 1 and words[start] in ('null', 'Unit'):
        return
    if words[start] == 'if' and start + 1 < end and words[start + 1] == '(':
        then_pos = source.ends[start + 1] + 1
        else_pos = _find_matching_else(source, then_pos, end)
        if else_pos is not None:
            yield from _callback_branches(source, then_pos, else_pos, allow_block=True)
            yield from _callback_branches(source, else_pos + 1, end, allow_block=True)
            return
        yield from _callback_branches(source, then_pos, end, allow_block=True)
        return
    if words[start] == 'when':
        body = source.after(start + 1, '(')
        if body < end and words[body] == '{' and source.ends[body] == end - 1:
            for val_start, val_end in _when_branch_values(source, body, source.ends[body]):
                yield from _callback_branches(source, val_start, val_end, allow_block=True)
            return
    elvis = _split_top_elvis(source, start, end)
    if elvis is not None:
        yield from _callback_branches(source, start, elvis, allow_block=False)
        yield from _callback_branches(source, elvis + 2, end, allow_block=False)
        return
    if words[start] == '{' and source.ends[start] == end - 1:
        inner = start + 1
        inner_end = end - 1
        while inner < inner_end and words[inner] == ';':
            inner += 1
        while inner_end > inner and words[inner_end - 1] == ';':
            inner_end -= 1
        if not allow_block or words[inner:inner + 2] == ['-', '>']:
            if words[inner:inner + 2] == ['-', '>']:
                inner += 2
                while inner < inner_end and words[inner] == ';':
                    inner += 1
            if inner >= inner_end or all(w in (';', 'Unit', 'null', '(', ')') for w in words[inner:inner_end]):
                return
            yield 'lambda', start, end
            return
        if inner >= inner_end:
            return
        last_start, last_end = _last_kotlin_statement(source, inner, inner_end)
        yield from _callback_branches(source, last_start, last_end, allow_block=False)
        return
    yield 'expr', start, end


def _is_pure_atomic_branch(source, kind, start, end, atomic):
    """Whether a live callback branch can only invoke a single atomic action with no extra work."""
    words = source.words
    if kind == 'expr':
        direct = identity(words[start:end])
        return bool(direct) and atomic(direct)
    inner = start + 1
    inner_end = end - 1
    while inner < inner_end and words[inner] == ';':
        inner += 1
    if words[inner:inner + 2] == ['-', '>']:
        inner += 2
        while inner < inner_end and words[inner] == ';':
            inner += 1
    while inner_end > inner and words[inner_end - 1] == ';':
        inner_end -= 1
    if inner >= inner_end:
        return False
    pos = inner
    if not re.fullmatch(r'[\w$]+', words[pos]):
        return False
    pos += 1
    while pos + 1 < inner_end and words[pos] == '.' and re.fullmatch(r'[\w$]+', words[pos + 1]):
        pos += 2
    if pos >= inner_end or words[pos] != '(' or source.ends.get(pos) != inner_end - 1:
        return False
    if any(w in ('(', '{', '=') for w in words[pos + 1:inner_end - 1]):
        return False
    return atomic(''.join(words[inner:pos]))


def _has_runnable_callback(source, start, end):
    """Whether a Kotlin click callback token range can execute something beyond null, Unit or empty blocks."""
    return any(True for _ in _callback_branches(source, start, end))


def _kotlin_arg_span(source, start, name, position):
    """Return the (first, end) token span for a named or positional Kotlin call argument."""
    for number, (first, end) in enumerate(source.arguments(start)):
        if first + 1 < end and source.words[first + 1] == '=':
            if source.words[first] == name:
                return first + 2, end
        elif number == position:
            return first, end
    return None


def _is_jrow_content_overload(source, start, after_paren, fields):
    """Distinguish JRow's content overload (Lists.kt:509) from its title overload (Lists.kt:426)."""
    words = source.words
    if words[after_paren:after_paren + 1] == ['{'] or (fields.keys() & _JROW_CONTENT_ONLY):
        return True
    if fields.keys() & _JROW_TITLE_ONLY:
        return False
    pos_args = [
        words[first:end]
        for first, end in source.arguments(start)
        if not (first + 1 < end and words[first + 1] == '=')
    ]
    if not pos_args:
        return 'title' not in fields
    # Without a trailing lambda or named `content`, the content overload requires all 10 positional
    # arguments because `content` (pos 9) has no default value in Lists.kt:509.
    if len(pos_args) != 10:
        return False
    is_bool = lambda a: a in (['true'], ['false'])
    is_null = lambda a: a == ['null']
    is_str = lambda a: bool(a) and bool(literal(a[:1]))
    is_call = lambda a: bool(a) and (a[0] in ('{', '::') or (len(a) >= 2 and a[0] == '(' and a[1] == '{'))
    is_mod = lambda a: bool(a) and a[0] in ('Modifier', 'modifier')
    is_role = lambda a: bool(a) and a[0] == 'Role'
    if (
        is_mod(pos_args[0])
        or is_null(pos_args[1]) or is_call(pos_args[1])
        or is_call(pos_args[2]) or is_call(pos_args[3])
        or is_str(pos_args[4])
        or is_bool(pos_args[5]) or is_bool(pos_args[6]) or is_bool(pos_args[7])
        or is_role(pos_args[8])
        or is_call(pos_args[9])
    ):
        return True
    if (
        is_str(pos_args[0])
        or is_mod(pos_args[1])
        or is_str(pos_args[2])
        or is_null(pos_args[5]) or is_str(pos_args[5])
        or is_null(pos_args[6]) or is_call(pos_args[6])
        or is_null(pos_args[7]) or is_call(pos_args[7])
        or is_null(pos_args[8]) or is_call(pos_args[8])
        or is_bool(pos_args[9])
    ):
        return False
    joined = [''.join(arg).lower() for arg in pos_args]
    content_hints = (
        ('modifier' in joined[0])
        + ('role' in joined[8])
        + ('content' in joined[9] or 'slot' in joined[9])
    )
    title_hints = (
        ('title' in joined[0])
        + ('modifier' in joined[1])
        + ('chevron' in joined[9])
    )
    return content_hints > title_hints


def _jcontrol_actions(source, index, strict=False):
    """Return one action label per non-atomic runnable gesture on Kotlin JSectionHeader / JRow."""
    words = source.words
    atomic = discovery.shell_atomic if strict else discovery.atomic
    start = index + 1
    after_paren = source.after(start, '(')
    if source.language != 'kt' or after_paren == start:
        return []
    fields = source.fields(start)
    if words[start:start + 2] == ['(', '{']:
        fields.update(source.fields(start + 1))
    name = identity(fields.get('identity') or fields.get('id') or fields.get('value') or fields.get('navKey') or [])
    if words[index] == 'JSectionHeader':
        specs = (('onClick', 5),)
    elif _is_jrow_content_overload(source, start, after_paren, fields):
        specs = (('onClick', 2), ('onLongClick', 3))
    else:
        specs = (('onClick', 7), ('onLongClick', 8))
    results = []
    for arg_name, pos in specs:
        span = _kotlin_arg_span(source, start, arg_name, pos)
        if span is None:
            continue
        branches = list(_callback_branches(source, *span))
        if not branches:
            continue
        if all(_is_pure_atomic_branch(source, kind, b_start, b_end, atomic) for kind, b_start, b_end in branches):
            continue
        branch_ops = [operation(words[b_start:b_end]) for _, b_start, b_end in branches]
        named = list(dict.fromkeys(op for op in branch_ops if op))
        action = '+'.join(named)
        parts = (name, 'onLongClick', action) if arg_name == 'onLongClick' else (name, action)
        results.append(' '.join(filter(None, parts)))
    return results


def control(source, index, strict=False):
    words = source.words
    atomic = discovery.shell_atomic if strict else discovery.atomic
    start = index + 1
    after_paren = source.after(start, '(')
    after = after_paren
    fields = source.fields(start) if after != start else {}
    if words[start:start + 2] == ['(', '{']:
        fields.update(source.fields(start + 1))
    name = identity(fields.get('identity') or fields.get('id') or fields.get('value') or fields.get('navKey') or [])
    target = (fields.get('onClick') or fields.get('action') or fields.get('onCheckedChange') or
              fields.get('isOn') or fields.get('destination') or fields.get('intent') or fields.get('onToggle') or [])
    if not target and words[index] in ('Button', 'MenuRow', 'onTapGesture', 'clickable') and words[after:after + 1] == ['{']:
        target = words[after + 1:source.ends[after]]
    if words[index] in ('NavItem', 'JIconButton', 'IconButton', 'onClick', 'clickable', 'widgetURL',
                        'setContentIntent', 'startActivityAndCollapse', 'addAction') and after != start:
        args = [words[left:right] for left, right in source.arguments(start)]
        if words[index] == 'NavItem':
            name = ''.join(args[0])
        else:
            position = 2 if words[index] == 'JIconButton' else 0
            if len(args) > position and not target:
                target = args[position]
    if words[index] == 'onClick' and words[index - 6:index - 3] == ['.', 'id', '(']:
        name = literal(words[index - 3:index - 2]) or name
    after = source.after(after, '{')
    if words[after:after + 2] == ['label', ':']:
        after = source.after(after + 2, '{')
    while words[after:after + 1] == ['.'] and words[after + 2:after + 3] == ['(']:
        end = source.ends[after + 2]
        if words[after + 1] == 'id':
            name = name or identity(words[after + 3:end])
        if words[after + 1] == 'onClick':
            target = words[after + 3:end]
        after = end + 1
    # JSectionHeader and JRow are display containers unless given a runnable click or long-click callback (#48819).
    if words[index] in ('JSectionHeader', 'JRow'):
        gestures = _jcontrol_actions(source, index, strict)
        return after, (gestures[0] if gestures else None)
    # Coordinate picking is a canvas/chart/calendar gesture, not an optional page
    # control. Registered core shell hosts stay strict: never exempt them here.
    if (not strict and words[index] == 'onTapGesture'
            and _is_coordinate_tap(words, fields, target)):
        return after, None
    action = jaction(source, start) if words[index] == 'JAction' and words[start] == '(' else operation(target)
    if words[index] == 'Button' and not action and words[start:start + 1] == ['(']:
        if 'role' in fields and identity(fields['role']) == '.cancel':
            return after, None
    if atomic(action or words[index]):
        return after, None
    return after, ' '.join(filter(None, (name, action)))


CONTROLS = {
    'Button', 'NavigationLink', 'Tab', 'ShellCircleButton', 'ShellPersonaButton', 'IconButton', 'IconToggleButton',
    'JIconButton', 'JButton', 'TextButton', 'CompactSidebarIconButton', 'DropdownMenuItem', 'JAction', 'NavItem',
    'NavigationBarItem', 'PhoneIconButton', 'MenuItem', 'onClick', 'QuickActionIconButton', 'barButton',
    'messageShortcut', 'secondaryAction', 'taskPlacementButton',
}
FILTERED = {'collectChatActions', 'buildWave40ChatActions'}
COLLECTIONS = FILTERED | {'menus', 'destinationMenuItems', 'pinnedChatActions', 'placedChatMenuActions',
                          'pinnedConversationActions', 'overflowConversationActions', 'guardConversationLayoutActions'}

# These wrappers are meaningful inside a declared host. Keep searching their content for nested controls.
POSITIONAL_ACTIONS = {'hoverDeckPill': (2, 3), 'shortcut': (1, 4), 'setOnClickPendingIntent': (0, 1),
                      'CapsuleControl': (1, 2), 'AgentTreeHeader': (0, 2), 'AgentBotRow': (0, 4)}
HOST_CONTROLS = {'MenuRow', 'SidebarPageEntry', 'SidebarPageRow', 'SidebarMoreToggleRow', 'JMenu',
                 'JRow', 'JSectionHeader', 'combinedClickable',
                 'selectable', 'AssistPickerChip', 'startActivityAndCollapse', 'setContentIntent', 'addAction'}


def kotlin_argument(source, start, name, position):
    """Kotlin callers can name and reorder arguments after the positional ones."""
    for number, (first, end) in enumerate(source.arguments(start)):
        if source.words[first + 1] == '=':
            if source.words[first] == name:
                return source.words[first + 2:end]
        elif number == position:
            return source.words[first:end]
    return []


def actions(path, source, start, end, scope, binding='', strict=False):
    words = source.words
    atomic = discovery.shell_atomic if strict else discovery.atomic
    index = start
    while index < end:
        word = words[index]
        if word == '{' and path.endswith('.ts'):
            fields = source.fields(index)
            if 'shortcutId' in fields:
                yield scope, 'shortcut', identity(fields['shortcutId']), identity(fields.get('visible') or fields.get('dest', []))
        if word == '{' and scope in COLLECTIONS:
            fields = source.fields(index)
            if 'action' in fields and fields.keys() & {'identity', 'title', 'value'}:
                name = identity(fields.get('identity', []))
                target = operation(fields['action'])
                if not atomic(target):
                    yield scope, 'action', (name + ' ' + target).strip(), name if scope in FILTERED else ''
                index = source.ends[index] + 1
                continue
        if words[index + 1:index + 2] not in (['('], ['{']):
            index += 1
            continue
        if path == INDEX and word in ('TitleSessionActionsMenu', 'ConversationHeaderShortcuts'):
            if words[index + 2] == '{':
                feed = source.fields(index + 2).get('actions', [])
                if 'chatMenuActions' in feed or 'collectChatActions' in feed:
                    yield scope, 'unfiltered actions', word, ''
        elif word in ('ToolbarItem', 'ToolbarItemGroup', 'Menu', 'DropdownMenu'):
            body = source.after(index + 1, '(')
            fields = source.fields(index + 1) if body != index + 1 else {}
            slot = identity(fields.get('placement', []))
            if slot in ('.confirmationAction', '.cancellationAction', '.keyboard'):
                index = source.after(body, '{')
                continue
            if word != 'DropdownMenu':
                yield scope, word, slot + identity(fields.get('id', [])), binding
            inner = scope + '/' + word + slot
            if 'content' in fields:
                for first, last in source.arguments(index + 1):
                    if words[first] == 'content':
                        yield from actions(path, source, first + 2, last, inner, strict=strict)
                index = body
                continue
            if words[body:body + 1] == ['{']:
                yield from actions(path, source, body + 1, source.ends[body], inner, binding, strict)
                index = source.ends[body] + 1
                continue
        elif word == 'headerVisibility' and words[index + 2] == '.':
            name = words[index + 3]
            after = source.ends[index + 1] + 1
            if words[after:after + 2] == ['==', '.'] and words[after + 2] in ('more', 'pinned'):
                body = after + 3
                if words[body:body + 1] == [',']:
                    body = source.body(body)
                if body is not None and words[body:body + 1] == ['{']:
                    yield from actions(path, source, body + 1, source.ends[body], scope + '.' + words[after + 2], name,
                                       strict=strict)
                    index = source.ends[body] + 1
                    continue
        elif path.endswith('.swift') and word in ('Action', 'AgentActionItem', 'init'):
            fields = source.fields(index + 1)
            if word != 'init' or 'placement' in fields or 'id' in fields:
                target = operation(fields.get('perform', []))
                name = identity(fields.get('placement') or fields.get('id') or [])
                yield scope, 'action', (name + ' ' + target).strip(), binding
        elif scope == 'sideButtons' and word == 'append' and words[index + 2] == '.':
            yield scope, 'pane', words[index + 3], binding
        elif path == AGENT_MENU and word == 'add' and words[index + 2] == '.':
            yield scope, 'add', words[index + 3], binding
        elif word in ('put', 'more') and words[index + 2] in ('HeaderAction', 'ConversationHeaderAction'):
            name = words[index + 4]
            yield scope, word, name, name
            index = source.ends[index + 1] + 1
            continue
        elif scope == 'ChatPageTopBar' and word in ('ChatHeader', 'ChatSlimHeader'):
            for prop, value in source.fields(index + 1).items():
                if prop.startswith('on') and not atomic(prop):
                    yield scope, word, prop, operation(value)
        elif word in POSITIONAL_ACTIONS and words[index + 1] == '(':
            # Match the ID and dispatch, never the title, icon or other presentation arguments.
            args = [words[left:right] for left, right in source.arguments(index + 1)]
            key, target = POSITIONAL_ACTIONS[word]
            if len(args) > max(key, target):
                yield scope, word, identity(args[key]), operation(args[target])
        elif word in CONTROLS:
            index, name = control(source, index, strict)
            if name is not None:
                yield scope, word, name, binding
            continue
        elif word in ('JSectionHeader', 'JRow'):
            for action_name in _jcontrol_actions(source, index, strict):
                yield scope, word, action_name, binding
        elif word in HOST_CONTROLS or extra_control(word):
            _, name = control(source, index, strict)
            if name is not None:
                yield scope, word, name, binding
        elif source.language == 'kt' and words[index + 1] == '(':
            # These suppliers forward existing actions. Compare the dispatch key even at equal counts.
            if word == 'SidebarOrganizerPage':
                yield scope, word, operation(kotlin_argument(source, index + 1, 'key', 0)), binding
            elif word == 'actions' and words[index - 4:index] == ['LocalModuleActions', '.', 'current', '.']:
                yield scope, word, identity(kotlin_argument(source, index + 1, 'slot', 0)), binding
            elif word == 'StatusLine':
                click = kotlin_argument(source, index + 1, 'onClick', 2)
                if click and click != ['null']:
                    yield scope, word, operation(click), binding
            elif scope == 'ConversationShell' and word in ('ChatActionPlacement', 'SecondaryPlacement'):
                # Only class properties own placements, even when a lazy initializer has local variables.
                owner = scope
                for i in source.direct(start - 1):
                    if i >= index:
                        break
                    if words[i] in ('val', 'var'):
                        owner = f'{scope}.{words[i + 1]}'
                field = 'region' if word == 'ChatActionPlacement' else 'surface'
                yield owner, word, identity(kotlin_argument(source, index + 1, field, 2)), binding
        index += 1


# Inspect only display operations, never arbitrary callback bodies or labels.
def operation(words, *, multiple=False):
    if direct := identity(words):
        return direct
    if 'selector' in words and '#' in words:
        return ''.join(words)
    calls = [words[i - 1] for i, token in enumerate(words) if i and token == '(' and
             re.fullmatch(r'[\w$]+', words[i - 1]) and words[i - 1] not in ('log', 'if')]
    return '+'.join(calls) if multiple or len(calls) == 1 else ''


def composer_edges(source):
    """Track attachment keys independently of labels and of how the choices are grouped."""
    w = source.words
    aliases = {}
    for i, word in enumerate(w[:-1]):
        if word.endswith('Key') and w[i + 1] == '=' and (key := literal(w[i + 2:i + 3])):
            aliases[word] = key
        if word == 'ComposerChoice' and w[i - 1] == 'new' and w[i + 1] == '(':
            args = [w[a:b] for a, b in source.arguments(i + 1)]
            key = identity(args[1])
            yield word, aliases.get(key, key)
        if w[i:i + 4] == ['groups', '.', 'set', '('] and (key := literal(w[i + 4:i + 5])):
            yield 'attachment group', key
        if word == 'choices' and w[i + 1] == '.' and w[i + 2] in ('push', 'concat') and w[i + 3] == '(':
            for first, end in source.arguments(i + 3):
                if 'ComposerChoice' not in w[first:end]:
                    yield 'choices', identity(w[first:end])
        if w[i - 2:i + 2] == ['ordered', '.', 'filter', '(']:
            # Collect fall-through cases as well as an unconditional return before the switch.
            cases = []
            for pos in range(i + 2, source.ends[i + 1]):
                if w[pos] in ('case', 'default'):
                    cases.append(w[pos + 1] if w[pos] == 'case' else 'default')
                if w[pos] == 'return':
                    if w[pos + 1] == 'true':
                        for case in cases or ['unconditional']:
                            yield 'direct pass', case
                    cases.clear()


# Collections whose mutations are display/ordering edges. The ID suffixes name explicit UI
# action/menu/tool/shortcut/placement/slot/tab/button sets. The bare `ids` alternative is an exact
# identifier match: managed hosts name their local menu/tool action-id lists `ids` (see
# Conversation.ets), while a broad `ids$` suffix would also match non-UI state/transport sets such
# as `acceptedClientIds` or `mergedNoticeIds`.
DISPLAY_COLLECTION_RE = re.compile(
    r"(?:actions|filters|tools|menuItems|shortcuts|options|buttons|tabs)$"
    r"|(?:menu|action|tool|shortcut|placement|slot|tab|button)Ids$"
    r"|^ids$",
    re.I,
)


def display_edges(source):
    """Inputs to visibility, ordering and direct-pass branches, including helpers outside the named slots."""
    w = source.words
    starts = {end: start for start, end in source.ends.items()}
    ordered = {}
    for i, word in enumerate(w[:-1]):
        following = w[i + 1]
        if following not in ('(', '=') and word not in {'+', 'concat', 'append', 'push', 'plus', 'addAll', 'to'}:
            continue
        if word == 'selector' and following == '(' and i and w[i - 1] == '#':
            yield 'selector', ''.join(w[i + 2:source.ends[i + 1]])
        if word == 'target' and following == '=' and w[i - 1] == '.':
            yield 'target', ''.join(w[i - 2:i + 3])
        if word == 'to' and following == 'JAction' and w[i + 2:i + 3] == ['(']:
            yield w[i - 1] + ' to JAction', jaction(source, i + 2)
        if (source.language == 'kt' and word in ('menu', 'order') and following == '(' and
                i >= 5 and w[i - 1] == '.' and w[i - 3] == '=' and w[i - 5] in ('val', 'var')):
            ordered[w[i - 4]] = min((b for a, b in source.ends.items() if a < i < b and w[a] == '{'), default=len(w))
        if word in ('push', 'append', 'add') and following == '(' and i >= 2 and w[i - 1] == '.':
            owner = w[i - 2]
            if DISPLAY_COLLECTION_RE.search(owner):
                for first, end in source.arguments(i + 1):
                    if w[first] == '{':
                        fields = source.fields(first)
                        key = identity(fields.get('identity') or fields.get('id') or [])
                        name = (key + ' ' + operation(fields.get('action', []))).strip()
                    else:
                        name = identity(w[first:end])
                    if name and not discovery.atomic(name):
                        yield owner, name
        if word == 'if' and following == '(' and ('id' in w[i + 2:source.ends[i + 1]] or
                                                  'identity' in w[i + 2:source.ends[i + 1]]):
            end = source.ends[i + 1]
            if w[end + 1:end + 3] == ['return', 'true'] or w[end + 1:end + 4] == ['{', 'return', 'true']:
                for token in w[i + 2:end]:
                    if literal([token]):
                        yield 'direct pass', token
        if word in ('+', 'concat', 'append', 'push', 'plus', 'addAll') and i:
            prior = i - 2 if w[i - 1] == '.' else i - 1
            while prior in starts:
                prior = starts[prior] - 1
                if w[prior] in ('compactMap', 'map', 'mapNotNull', 'flatMap', 'filter', 'sortedBy'):
                    prior -= 2
            if (i < ordered.get(w[prior], 0) or
                    source.language == 'kt' and w[prior:prior + 2] == ['menu', '('] or
                    re.fullmatch(r'(?:nativeActionOrder|ordered|arranged|sorted\w*|pinnedDeviceEntries|order)', w[prior])):
                yield 'after ordering', ''.join(w[i:i + 3])
        if following == '=' and re.search(r'(?:actions|menuItems|filters|options|tabs|shortcuts|tools)$', word, re.I):
            start = i + 2
            if w[start:start + 1] in (['listOf'], ['arrayOf']):
                start += 1
            if w[start:start + 1] in (['['], ['(']):
                for first, end in source.arguments(start):
                    if name := identity(w[first:end]):
                        yield word, name


def message_filter(source, start):
    """Direct passes are additions checked by display_edges. Only preserve the eligibility predicate."""
    w = source.words
    index = start + 1
    while index < source.ends[start]:
        if w[index:index + 2] == ['if', '(']:
            body = source.ends[index + 1] + 1
            condition = ''.join('ID' if literal([t]) else t for t in w[index + 2:body - 1])
            if re.fullmatch(r'id===ID(?:\|\|id===ID)*', condition):
                end = source.after(body, '{')
                branch = w[body + 1:end - 1] if end != body else w[body:body + 2]
                if branch in (['return', 'true'], ['return', 'true', ';']):
                    index = end if end != body else body + 2
                    index += w[index] == ';'
                    continue
        yield w[index]
        index += 1


def _find_brace_span(source, start):
    """Return (open_brace, close_brace) for the first block opened after start, or None."""
    w = source.words
    for j in range(start, len(w)):
        if w[j] == '{' and j in source.ends:
            return (j, source.ends[j])
        if w[j] in (';', '}'):
            return None
    return None


def _retired_prompt_cache_chrome_span(path, source):
    """Token ranges belonging to the retired ConversationChromePlacement prompt-cache notice (#41029)."""
    w = source.words
    spans = []
    if path == 'apple/Packages/PersonaModuleAPI/Sources/PersonaModuleAPI/ConversationActionPlacements.swift':
        for i, word in enumerate(w[:-2]):
            if word == 'enum' and w[i + 1] == 'ConversationChromePlacement':
                span = _find_brace_span(source, i + 2)
                if span:
                    spans.append(span)
    elif path == 'apple/Packages/PersonaModuleAPI/Sources/PersonaModuleAPI/ShellHosts.swift':
        for i, word in enumerate(w[:-2]):
            if word == 'var' and w[i + 1] == 'showsPromptCacheNotice':
                span = _find_brace_span(source, i + 2)
                if span:
                    spans.append(span)
    return spans


def _in_spans(index, spans):
    return any(start <= index <= end for start, end in spans)


CHOICE_SCOPE = re.compile(r'Placement|Visibility|^placement|^visibility')
CHOICE_MEMBERS = {'placementID', 'placementId', 'visibility', 'pinned', 'hidden', 'order', 'shows', 'inMore', 'placed'}
ROW_TYPES = {'PlacementRow', 'UIPlacementRow'}


def _enclosing_block(source, index):
    return max((a for a, b in source.ends.items() if source.words[a] == '{' and a < index < b), default=None)


def _choice_scopes(source):
    """Keep editor parameters and local visibility lookups within their declaring blocks."""
    w = source.words
    editors, lookups = [], []
    row_scopes, row_lists = defaultdict(list), defaultdict(list)
    for start, end in source.ends.items():
        if w[start] != '(' or not start:
            continue
        name = w[start - 1]
        declaration = start >= 2 and w[start - 2] in ('func', 'fun', 'function')
        if source.language in JS_LANGUAGES and w[end + 1:end + 2] in ([':'], ['{']):
            declaration = start == 1 or w[start - 2] != '.'
        if declaration and name == 'choice' and 'UIPlacementVisibility' in w[end + 1:end + 4]:
            # MessageMenu also tests the result of its local choice(...) helper against nil.
            owner = _enclosing_block(source, start)
            if owner is not None:
                lookups.append((owner, source.ends[owner]))
        if not declaration:
            if CHOICE_SCOPE.search(name) or w[start - 3:start - 1] == ['uiPlacements', '.']:
                editors.append((start, end))
            continue
        editor = bool(CHOICE_SCOPE.search(name))
        rows, lists = [], []
        for j in source.direct(start):
            if j + 2 >= end or w[j + 1] != ':':
                continue
            if w[j + 2] in ROW_TYPES:
                rows.append(w[j])
            elif w[j + 2:j + 4] == ['List', '<'] and w[j + 4] in ROW_TYPES and w[j + 5:j + 6] == ['>']:
                lists.append(w[j])
            elif w[j] == 'choice' and w[j + 2] in ('UIPlacementChoice', 'UIPlacementVisibility'):
                editor = True
        if not (editor or rows or lists):
            continue
        body = source.body(start - 1)
        if body is None:
            continue
        span = body, source.ends[body]
        if editor or rows:
            editors.append(span)
        for key in rows:
            row_scopes[key].append(span)
        for key in lists:
            row_lists[key].append(span)

    for i, word in enumerate(w):
        if word in ROW_TYPES and i >= 3 and w[i - 1] == ':' and w[i - 3] in ('val', 'var', 'let', 'const'):
            owner = _enclosing_block(source, i)
            if owner is not None:
                row_scopes[w[i - 2]].append((i, source.ends[owner]))
        # Kotlin's rows.map { row -> ... } binds the element only inside the lambda.
        if (word in row_lists and w[i + 1:i + 4] == ['.', 'map', '{'] and w[i + 5:i + 7] == ['-', '>']
                and _in_spans(i, row_lists[word])):
            row_scopes[w[i + 4]].append((i + 3, source.ends[i + 3]))
    return editors, lookups, row_scopes


def _choice_lookup(w, index, end, starts):
    """Recognize placement receivers and calls taking placement actions."""
    if index >= 2 and w[index - 1] in ('.', '::'):
        receiver = index - 2
        if w[receiver] in ('?', '!'):
            receiver -= 1
        if receiver in starts:
            receiver = starts[receiver] - 1
        if receiver >= 3 and w[receiver] == '>' and w[receiver - 2] == '<':
            receiver -= 3
        if receiver >= 0 and re.search('Layout|Placement|^layout|^placement', w[receiver]):
            return True
    if w[index + 1:index + 2] != ['(']:
        return False
    return any(t in ('placement', 'HeaderAction', 'MessageFooterAction', 'ComposerTool', 'SecondaryAction')
               or t.endswith('Placement') for t in w[index + 2:end - 1])


def _placement_choices(source):
    """Share the same choice reads between direct projections and filter predicates."""
    w = source.words
    if 'choice' not in w:
        return {}
    editors, lookups, row_scopes = _choice_scopes(source)
    starts = {end: start for start, end in source.ends.items()}

    def row_member(index):
        return (index >= 2 and w[index - 1] == '.' and (index < 3 or w[index - 3] not in ('.', '::'))
                and _in_spans(index, row_scopes.get(w[index - 2], ())))

    choices = {}
    for i, word in enumerate(w):
        if word != 'choice':
            continue
        end = source.after(i + 1, '(')
        comparison = end < len(w) and w[end] in ('==', '!=')
        compares_visibility = comparison and (
            w[end + 1:end + 2] == ['UIPlacementVisibility'] or
            w[end + 1:end + 3] in (['.', 'hidden'], ['.', 'more'], ['.', 'pinned']))
        if i and w[i - 1] in ('.', '::'):
            # A qualified member belongs to its receiver, even inside a placement editor.
            on_row = row_member(i)
            if on_row or compares_visibility or _choice_lookup(w, i, end, starts):
                choices[i] = 'choice'
            # In either order, a typed row identifies both reads in it.choice == row.choice.
            if comparison and end == i + 1 and w[i - 1] == '.':
                peer = end + 3
                if (w[peer - 1:peer + 1] == ['.', 'choice'] and w[peer + 1:peer + 2] not in (['('], ['.'])
                        and (on_row or row_member(peer))):
                    choices[i] = choices[peer] = 'choice'
            continue
        following = w[i + 1] if i + 1 < len(w) else ''
        dot = i + 2 if following in ('?', '!') else i + 1
        if dot < len(w) and w[dot] in ('.', '::'):
            if dot + 1 < len(w) and w[dot + 1] in CHOICE_MEMBERS:
                choices[i] = 'choice.' + w[dot + 1]
            continue
        if following in (':', 'in', '=>', '=') or w[i + 1:i + 3] == ['-', '>']:
            continue
        lookup = following == '(' and (_in_spans(i, lookups) or _choice_lookup(w, i, end, starts))
        if lookup or compares_visibility or _in_spans(i, editors):
            choices[i] = 'choice'
    return choices


def projections(path, source, *, row_host=False):
    """Keep the provenance of a display filter even when its action count stays constant."""
    w = source.words
    retired = _retired_prompt_cache_chrome_span(path, source)
    choices = _placement_choices(source)
    for i, name in choices.items():
        if retired and _in_spans(i, retired):
            continue
        if path == COMPOSER and w[i:i + 4] == ['choice', '.', 'placed', '(']:
            end = source.ends[i + 3]
            if w[i - 3:i] == ['if', '(', '!'] and w[end + 1:end + 3] == [')', 'continue']:
                name = 'choice.placed filter'
            yield name, ''.join(w[i + 4:end])
        else:
            value = w[i + 2:source.ends[i + 1]] if w[i + 1:i + 2] == ['('] else []
            yield name, identity(value)
    for i, word in enumerate(w[:-1]):
        if retired and _in_spans(i, retired):
            continue
        if path in (CONVERSATION, COMPOSER) and word == 'ForEach' and w[i + 1] == '(':
            first, end = next(source.arguments(i + 1))
            for feed in ('messageMenuIds', 'visibleTools'):
                if feed in w[first:end]:
                    yield 'ForEach', feed
        if (path == CONVERSATION and word == 'messageMore' and w[i - 1] == 'private' or
                path == COMPOSER and word == 'inMore' and w[i - 1] == 'function' or
                path == COMPOSER and word == 'placed' and w[i - 1] != '.' and w[i + 1] == '('):
            body = source.body(i)
            yield word + ' eligibility', ''.join(w[body + 1:source.ends[body]])
        if path == COMPOSER:
            if word == 'inMore' and w[i - 1] != 'function' and w[i + 1] == '(':
                yield word, ''.join(w[i + 2:source.ends[i + 1]])
            if w[i - 2:i + 2] == ['ordered', '.', 'filter', '(']:
                predicate = w[i + 2:source.ends[i + 1]]
                yield 'filter', 'ordered switch' if 'switch' in predicate else 'ordered'
        if row_host and w[i:i + 3] == ['pinned', '(', 'SecondaryAction']:
            yield 'secondary placement', identity(w[i + 2:source.ends[i + 1]])
        if word in ('showDirectionBadges', 'showDirectionMark', 'showsDirectionBadge',
                    'shows', 'headerVisibility', 'deviceVisibility', 'messageMore', 'nativeActionOrder',
                    'pinnedDeviceEntries', 'placedChatMenuActions', 'guardConversationLayoutActions') or (
                word in ('order', 'menu', 'visibility', 'pinned', 'more') and i >= 2 and
                w[i - 1] in ('.', '::') and re.search('placement|layout', w[i - 2], re.I)):
            value = w[i + 2:source.ends[i + 1]] if w[i + 1] == '(' else []
            yield word, identity(value)
        if word in ('filter', 'filterNot', 'takeIf', 'sortedBy', 'sorted') and w[i + 1] in ('(', '{'):
            predicate = w[i + 2:source.ends[i + 1]]
            if path == CONVERSATION and 'messageMore' in predicate:
                predicate = list(message_filter(source, i + 1))
            if (any(re.search(r'placement|visibility|pinned|hidden|messageMore|visible', t, re.I)
                    for t in predicate + w[max(0, i - 2):i]) or
                    any(pos in choices for pos in range(i + 2, source.ends[i + 1]))):
                yield word, ''.join(predicate)


EXTRA_CONTROLS = {'Link', 'Toggle', 'Switch', 'Badge', 'Picker', 'SegmentedButton', 'RadioButton',
                  'MenuButton', 'AppShortcut', 'OpenURLIntent', 'StaticConfiguration', 'AppIntentConfiguration',
                  'NSMenuItem', 'clickable', 'onTapGesture', 'widgetURL', 'ActionButton', 'FilterChip'}


@lru_cache(maxsize=4096)
def extra_control(word):
    return word in EXTRA_CONTROLS or re.fullmatch(
        r'[A-Z]\w*(?:Button|Toggle|Shortcut|MenuItem|Badge|Widget|LiveActivity|Control|Complication)', word)


_TYPE_DECL_PREV = frozenset({'interface', 'type'})
_TYPE_ANNOTATION_PREV = frozenset({':', 'as', 'implements', 'extends'})


def in_type_position(words, index):
    """A capitalized name that is a TypeScript/ArkTS type, not a rendered component.

    Declaration heads (``interface Badge {``, ``type Badge = ...``) and annotation/extends clauses
    (``: Badge``, ``as Badge``, ``implements Badge``, ``extends Badge``) name types. A name in an
    annotation slot that is immediately called with ``(`` is a real value/component argument such
    as ``fields: Badge({...})`` and must stay visible, so only the non-call shapes are suppressed.
    """
    prev = words[index - 1] if index else ''
    if prev in _TYPE_DECL_PREV:
        return True
    following = words[index + 1] if index + 1 < len(words) else ''
    return prev in _TYPE_ANNOTATION_PREV and following != '('


_GUARD_IDENT = re.compile(r'^[A-Za-z_$][\w$]*$')
_GUARD_INT = re.compile(r'^\d+$')
_FORBIDDEN_GUARD_KEYWORDS = frozenset({
    'as', 'async', 'await', 'break', 'case', 'catch', 'class', 'const', 'continue',
    'debugger', 'default', 'delete', 'do', 'else', 'enum', 'export', 'extends',
    'finally', 'for', 'fun', 'func', 'function', 'guard', 'if', 'implements',
    'import', 'in', 'instanceof', 'interface', 'is', 'let', 'new', 'of', 'package',
    'private', 'protected', 'public', 'return', 'static', 'struct', 'super', 'switch',
    'throw', 'try', 'type', 'typeof', 'val', 'var', 'void', 'when', 'where', 'while',
    'with', 'yield',
})


_ETS_TYPE_BODY_KEYWORDS = frozenset({'struct', 'class', 'interface', 'enum', 'namespace'})
_ETS_LOOP_OR_CALLBACK_CALLS = frozenset({
    'ForEach', 'LazyForEach', 'Repeat', 'forEach', 'map', 'flatMap',
})
_ETS_STMT_START_KEYWORDS = frozenset({
    'if', 'else', 'for', 'while', 'do', 'return', 'const', 'let', 'var',
    'switch', 'try', 'throw', 'break', 'continue',
})
_MODIFIER_KEYWORDS = frozenset({
    'private', 'public', 'protected', 'static', 'readonly', 'abstract', 'override', 'async',
})
_STMT_CONT_TOKENS = frozenset({
    '.', '(', '[', '{', '?', ':', '==', '!=', '=', '+', '-', '*', '/', '%', '&', '|', '^', '<', '>', ',', '=>',
    'as', 'in', 'instanceof', 'is', 'of',
})
_TWO_WAY_BINDING_DECORATORS = frozenset({
    'Link', 'ObjectLink', 'Consume', 'Consumer', 'Provide', 'Provider',
})
_DEFERRED_UI_CALLBACK_MODIFIERS = frozenset({
    'onClick', 'onChange', 'onFocus', 'onBlur', 'onSubmit', 'onAreaChange',
    'onSizeChange', 'onTouch', 'onHover', 'onKeyEvent', 'onScrollStart',
    'onScrollStop', 'onDragStart', 'onDrop', 'onSelect', 'onCancel', 'onDelete',
    'onVisibleAreaChange',
})
_ARKUI_DEFERRED_MODIFIER_COMPONENTS = frozenset({
    'Row', 'Column', 'Stack', 'Flex', 'Button', 'TextInput', 'TextArea', 'Search',
    'List', 'ListItem', 'Scroll', 'Grid', 'GridItem', 'GridRow', 'GridCol',
    'Tabs', 'TabContent', 'Navigation', 'NavDestination', 'SideBarContainer',
    'RelativeContainer', 'Text', 'Image', 'SymbolGlyph', 'Toggle', 'Checkbox',
    'Radio', 'Slider', 'Refresh', 'Swiper', 'Blank', 'Divider', 'Progress',
    'LoadingProgress', 'Badge', 'Menu', 'MenuItem',
})


def _format_guard_chain(chain):
    parts = []
    for frame_kind, tokens in chain:
        if frame_kind in ('if', 'if_braceless'):
            parts.append(''.join(tokens))
        elif frame_kind in ('not', 'not_braceless'):
            parts.append('!(' + ''.join(tokens) + ')')
        elif frame_kind == 'else':
            parts.append('else')
    return ' && '.join(parts)


def _skip_optional_type_args(w, pos, hi):
    """If `w[pos] == '<'` starts a balanced generic type-argument list `<T, ...>`, return the index
    immediately after matching `'>'`, else `pos`."""
    if pos >= hi or w[pos] != '<':
        return pos
    depth = 0
    j = pos
    while j < hi:
        tok = w[j]
        if tok == '<':
            depth += 1
        elif tok == '>':
            depth -= 1
            if depth == 0:
                return j + 1
        elif (tok in (';', '{', '}', '=', '==', '!=', '+', '-', '*', '/', '%', '^', '!')
                or w[j:j + 2] in (['&', '&'], ['|', '|'])):
            return pos
        j += 1
    return pos


def _preceded_by_conditional_op(source, idx, *, walk_call_head=False):
    """True when the expression/block at `idx` sits on an arm of `? :`, `&&`, `||`, or `??`."""
    w = source.words
    starts = _source_starts(source)
    pos = idx - 1
    if walk_call_head:
        # Walk backwards over a component header such as `Row({ space: 6 })` before `{`.
        while pos >= 0:
            if w[pos] == ')' and pos in starts:
                pos = starts[pos] - 1
                continue
            if _GUARD_IDENT.fullmatch(w[pos]) and w[pos] not in _FORBIDDEN_GUARD_KEYWORDS:
                pos -= 1
                if pos >= 0 and w[pos] == '.':
                    pos -= 1
                    continue
                break
            break
    saw_unary = False
    while pos >= 0 and w[pos] in ('(', '!', '+', '-', '~', 'typeof', 'void', 'await', 'new'):
        if w[pos] != '(':
            saw_unary = True
        pos -= 1
    if saw_unary:
        return True
    if pos < 0:
        return False
    if w[pos] in ('?', ':', '=>', ',', '=', '+', '-', '*', '/', '%', '&', '|', '^', '<', '>', '==', '!='):
        return True
    if pos >= 1 and w[pos - 1:pos + 1] in (['&', '&'], ['|', '|'], ['?', '?']):
        return True
    return False


def _ets_member_name(source, brace_index):
    """Return the enclosing method/`@Builder` name for a member body `{` at `brace_index`, or ''."""
    w = source.words
    starts = _source_starts(source)
    pos = brace_index - 1
    while pos >= 0 and w[pos] != ')':
        if w[pos] in (';', '{', '}', '=', '=>'):
            return ''
        if pos in starts:
            pos = starts[pos] - 1
            continue
        pos -= 1
    if pos < 0 or pos not in starts:
        return ''
    pos = starts[pos] - 1
    if pos >= 0 and w[pos] == '>':
        depth = 0
        while pos >= 0:
            if w[pos] == '>':
                depth += 1
            elif w[pos] == '<':
                depth -= 1
                if depth == 0:
                    pos -= 1
                    break
            elif w[pos] in (';', '{', '}', '='):
                return ''
            pos -= 1
    if pos < 0 or not _GUARD_IDENT.fullmatch(w[pos]):
        return ''
    name = w[pos]
    if name in _NON_METHOD_HEADS or name in _FORBIDDEN_GUARD_KEYWORDS:
        return ''
    if pos > 0 and w[pos - 1] in ('get', 'set', '.', ':', '='):
        return ''
    return name


def _source_starts(source):
    starts = getattr(source, '_starts', None)
    if starts is None:
        starts = {end: start for start, end in source.ends.items()}
        source._starts = starts
    return starts


def _skip_chained_modifiers(source, pos):
    """Advance past chained `.modifier(...)` suffixes."""
    w = source.words
    while pos + 2 < len(w) and w[pos] == '.' and _GUARD_IDENT.fullmatch(w[pos + 1]):
        if w[pos + 2] == '(' and pos + 2 in source.ends:
            pos = source.ends[pos + 2] + 1
        else:
            break
    return pos


def _ets_branch_block_end(source, start):
    """Return `(guard_end, after_branch)` for an ArkTS braced `{ ... }`, nested `if`/`else`,
    or brace-less statement following `if`/`for`/`while`/`do`/`switch`/`try`/`catch`/`finally`."""
    w = source.words
    n = len(w)
    if start >= n:
        return None, None
    if w[start] == '{' and start in source.ends:
        end = source.ends[start]
        return end, end + 1
    if w[start] == 'if':
        body = source.after(start + 1, '(')
        if body == start + 1:
            return None, None
        _, after_if = _ets_branch_block_end(source, body)
        if after_if is None:
            return None, None
        if after_if < n and w[after_if] == 'else':
            _, after_else = _ets_branch_block_end(source, after_if + 1)
            if after_else is None:
                return None, None
            return after_else, after_else
        return after_if, after_if
    pos = start
    while pos < n:
        token = w[pos]
        if token == ';':
            return pos, pos + 1
        if token in ('}', 'else'):
            return (pos, pos) if pos > start else (None, None)
        if pos in source.ends:
            end = source.ends[pos]
            if token == '{':
                after = _skip_chained_modifiers(source, end + 1)
                if after < n and w[after] in _STMT_CONT_TOKENS:
                    pos = after
                    continue
                return after, after
            pos = end + 1
            continue
        if pos > start:
            prev = w[pos - 1]
            if (prev in (')', ']') or _GUARD_IDENT.fullmatch(prev) or _GUARD_INT.fullmatch(prev)
                    or prev[:1] in ("'", '"', '`')) and token not in _STMT_CONT_TOKENS:
                return pos, pos
        pos += 1
    return (n, n) if pos > start else (None, None)


def _ets_type_body_info(source, brace_index):
    """Return `(keyword, type_name, has_extends)` when `{` opens an ArkTS type body."""
    w = source.words
    starts = _source_starts(source)
    pos = brace_index - 1
    has_extends = False
    while pos >= 0:
        token = w[pos]
        if token in (';', '{', '}', '=>'):
            return None
        if token == 'extends':
            has_extends = True
            pos -= 1
            continue
        if token in _ETS_TYPE_BODY_KEYWORDS:
            type_name = w[pos + 1] if pos + 1 < brace_index and _GUARD_IDENT.fullmatch(w[pos + 1]) else ''
            return token, type_name, has_extends
        if token in ('function', 'var', 'let', 'const', 'if', 'else', 'for', 'while', 'do', 'switch', 'try', 'catch', 'finally', 'return'):
            return None
        if pos in starts:
            pos = starts[pos] - 1
            continue
        pos -= 1
    return None


def _simple_ets_braceless_else_end(source, start):
    """Return end index ONLY for a single leaf call chain with `(...)`, zero `{` blocks,
    and an unambiguous statement boundary immediately after (e.g. `else Blank().layoutWeight(1)`).
    Any complex brace-less `else` (such as `else fallback ? Row() {} : Column() {}`) returns None."""
    w = source.words
    n = len(w)
    if start >= n or not _GUARD_IDENT.fullmatch(w[start]) or w[start] in _FORBIDDEN_GUARD_KEYWORDS:
        return None
    pos = start + 1
    saw_call = False
    while pos < n:
        token = w[pos]
        if token == '{':
            return None
        if token in ('(', '[') and pos in source.ends:
            if token == '(':
                saw_call = True
            end = source.ends[pos]
            if any(w[k] == '{' for k in range(pos + 1, end)):
                return None
            pos = end + 1
            continue
        if token == '.' and pos + 1 < n and _GUARD_IDENT.fullmatch(w[pos + 1]):
            pos += 2
            continue
        if token == '?' and pos + 2 < n and w[pos + 1] == '.' and _GUARD_IDENT.fullmatch(w[pos + 2]):
            pos += 3
            continue
        break
    if not saw_call:
        return None
    if pos >= n:
        return n
    stop = w[pos]
    if stop in (';', '}') or stop in _ETS_STMT_START_KEYWORDS:
        return pos
    if stop[0].isupper() and _GUARD_IDENT.fullmatch(stop) and pos + 1 < n and w[pos + 1] == '(':
        return pos
    return None


def _page_action_entries(source, covered, strict=False):
    """Yield `(surface, kind, name, guard_chain, meta)` with exact scanned guard token tuples."""
    w = source.words
    if source.language != 'ets':
        guards = []
        for i, word in enumerate(w[:-1]):
            if word != 'if' and w[i + 1] not in ('(', '{'):
                continue
            while guards and guards[-1][0] <= i:
                guards.pop()
            if word == 'if':
                body = source.after(i + 1, '(')
                if body == i + 1 and w[body:body + 2] and w[body + 1:body + 2] == ['{']:
                    body += 1
                if w[body:body + 1] == ['{']:
                    guards.append((source.ends[body], ('if', tuple(w[i + 1:body]))))
            if w[i + 1] not in ('(', '{') or w[i - 1] in ('fun', 'func', 'class', 'struct'):
                continue
            if source.language in JS_LANGUAGES and in_type_position(w, i):
                continue
            if word in CONTROLS:
                if i in covered:
                    continue
            elif not extra_control(word):
                continue
            _, name = control(source, i, strict)
            if name is not None:
                yield 'page', word, name, tuple(frame for _, frame in guards), None
        return

    guards = []
    scopes = []
    scope_blocks = []
    branch_braces = set()
    else_chains = {}
    barrier_keywords = frozenset({'for', 'while', 'do', 'switch', 'try', 'catch', 'finally'})
    for i, word in enumerate(w[:-1]):
        if (word not in ('if', 'else', '{', '(', '[', 'function') and word not in barrier_keywords
                and word not in _ETS_LOOP_OR_CALLBACK_CALLS and w[i + 1] not in ('(', '{')):
            continue
        while guards and guards[-1][0] <= i:
            guards.pop()
        while scopes and scopes[-1][0] <= i:
            scopes.pop()
        while scope_blocks and scope_blocks[-1][0] <= i:
            scope_blocks.pop()
        if word in ('(', '[') and i in source.ends:
            if any(skind == 'member' for _, skind, _, _, _ in scopes):
                end = source.ends[i]
                guards.append((end, ('scope', ()), -1))
                scope_blocks.append((end, i))
            continue
        if word == '{':
            if i in source.ends:
                if i > 0 and w[i - 1] in ('=>', '(', ',', '=', ':'):
                    end = source.ends[i]
                    guards.append((end, ('scope', ()), -1))
                    scope_blocks.append((end, i))
                    branch_braces.add(i)
                    continue
                if i not in branch_braces:
                    type_info = _ets_type_body_info(source, i)
                    if type_info is not None:
                        if any(skind == 'member' for _, skind, _, _, _ in scopes):
                            end = source.ends[i]
                            guards.append((end, ('scope', ()), -1))
                            scope_blocks.append((end, i))
                        scopes.append((source.ends[i], 'type', i, type_info[1], type_info[2]))
                    elif not scopes or scopes[-1][1] == 'type':
                        scopes.append((source.ends[i], 'member', i, _ets_member_name(source, i), False))
                    elif _preceded_by_conditional_op(source, i, walk_call_head=True):
                        end = source.ends[i]
                        guards.append((end, ('scope', ()), -1))
                        scope_blocks.append((end, i))
                        branch_braces.add(i)
            continue
        if word == 'function':
            pos = i + 1
            if pos < len(w) and _GUARD_IDENT.fullmatch(w[pos]):
                pos += 1
            if pos < len(w) and w[pos] == '(' and pos in source.ends:
                pos = source.ends[pos] + 1
                while pos < len(w) and w[pos] not in ('{', ';', '}'):
                    pos = source.ends.get(pos, pos) + 1
                if pos < len(w) and w[pos] == '{' and pos in source.ends:
                    if any(skind == 'member' for _, skind, _, _, _ in scopes):
                        end = source.ends[pos]
                        guards.append((end, ('scope', ()), -1))
                        scope_blocks.append((end, pos))
                        branch_braces.add(pos)
            continue
        if word == 'if':
            inherited = else_chains.pop(i, [])
            body = source.after(i + 1, '(')
            cond_tokens = tuple(w[i + 1:body]) if body > i + 1 else ()
            if cond_tokens:
                is_braced = body < len(w) and w[body] == '{' and body in source.ends
                guard_end, after_branch = _ets_branch_block_end(source, body)
                if guard_end is None:
                    guard_end = scopes[-1][0] if scopes else len(w)
                    after_branch = guard_end
                if is_braced:
                    branch_braces.add(body)
                for frame, origin_if in inherited:
                    guards.append((guard_end, frame, origin_if))
                if_kind = 'if' if is_braced else 'if_braceless'
                not_kind = 'not' if is_braced else 'not_braceless'
                guards.append((guard_end, (if_kind, cond_tokens), i))
                if after_branch < len(w) and w[after_branch] == 'else':
                    else_chains[after_branch] = inherited + [((not_kind, cond_tokens), i)]
            continue
        if word == 'else':
            inherited = else_chains.pop(i, None)
            nxt = i + 1
            if nxt < len(w) and w[nxt] == 'if':
                else_chains[nxt] = inherited if inherited is not None else [(('else', ()), -1)]
            elif nxt < len(w) and w[nxt] == '{' and nxt in source.ends:
                guard_end = source.ends[nxt]
                branch_braces.add(nxt)
                frames = inherited if inherited is not None else [(('else', ()), -1)]
                for frame, origin_if in frames:
                    guards.append((guard_end, frame, origin_if))
            else:
                guard_end = _simple_ets_braceless_else_end(source, nxt)
                if guard_end is None:
                    guard_end = scopes[-1][0] if scopes else len(w)
                    guards.append((guard_end, ('else', ()), -1))
                else:
                    frames = inherited if inherited is not None else [(('else', ()), -1)]
                    for frame, origin_if in frames:
                        fk, ft = frame
                        if fk == 'not':
                            frame = ('not_braceless', ft)
                        guards.append((guard_end, frame, origin_if))
            continue
        if word in barrier_keywords:
            if word in ('do', 'try', 'finally'):
                body = i + 1
            elif word == 'catch':
                body = source.after(i + 1, '(')
            else:
                body = source.after(i + 1, '(')
                if body == i + 1:
                    body = None
            if body is not None:
                block_end, _ = _ets_branch_block_end(source, body)
                if block_end is None:
                    block_end = scopes[-1][0] if scopes else len(w)
                if body < len(w) and w[body] == '{':
                    branch_braces.add(body)
                guards.append((block_end, ('scope', ()), -1))
                scope_blocks.append((block_end, i))
            continue
        if word in _ETS_LOOP_OR_CALLBACK_CALLS and (i == 0 or w[i - 1] not in ('function', 'class', 'struct')):
            after = source.after(i + 1, '(')
            if after < len(w) and w[after] == '{' and after in source.ends:
                end = source.ends[after]
                branch_braces.add(after)
                guards.append((end, ('scope', ()), -1))
                scope_blocks.append((end, after))
        if w[i + 1] not in ('(', '{') or w[i - 1] in ('function', 'class', 'struct'):
            continue
        if in_type_position(w, i):
            continue
        if word in CONTROLS:
            if i in covered:
                continue
        elif not extra_control(word):
            continue
        _, name = control(source, i, strict)
        if name is not None:
            owner_start, owner_end, owner_name = 0, len(w), ''
            type_start, type_end, type_name, has_extends = -1, -1, '', False
            for sc_end, skind, sc_start, sc_name, sc_ext in reversed(scopes):
                if skind == 'member' and owner_start == 0 and owner_end == len(w):
                    owner_start, owner_end, owner_name = sc_start, sc_end, sc_name
                elif skind == 'type':
                    type_start, type_end, type_name, has_extends = sc_start, sc_end, sc_name, sc_ext
                    break
            scope_id = scope_blocks[-1][1] if scope_blocks else -1
            last_if_idx = guards[-1][2] if guards else -1
            branch_end = guards[-1][0] if guards else owner_end
            chain = tuple(frame for _, frame, _ in guards)
            if _preceded_by_conditional_op(source, i):
                chain = chain + (('scope', ()),)
            yield (
                'page', word, name, chain,
                (owner_start, owner_end, owner_name, type_start, type_end, type_name, has_extends, scope_id, last_if_idx, branch_end),
            )


def page_actions(source, covered, strict=False):
    """Continue through the rest of a registered file. Exact slots own controls they already inspected."""
    for surface, word, name, guard_chain, _ in _page_action_entries(source, covered, strict=strict):
        yield surface, word, name, _format_guard_chain(guard_chain)


def row_marks(source, block, visibility, condition=''):
    """Count leaf views in a row builder. Skip arguments, layout wrappers and styling modifiers."""
    w = source.words
    guards = {}
    for i in source.direct(block):
        word = w[i]
        guard = guards.get(i, condition)
        if word == 'if':
            body = source.after(i + 1, '(')
            if body == i + 1:  # Swift uses an unparenthesized condition.
                body = w.index('{', body, source.ends[block])
            predicate = ''.join(w[i + 1:body])
            predicate = visibility.get(predicate, predicate)
            guards[body] = ' && '.join(filter(None, (guard, predicate)))
            # The next branch runs only if every earlier test in this chain failed.
            following = source.after(body, '{') if w[body] == '{' else source.after(body + 1, '(')
            if w[following] == 'else':
                guards[following + 1] = ' && '.join(filter(None, (guard, f'!({predicate})')))
        elif word == '{':
            if w[i - 2:i] != ['.', 'background']:
                yield from row_marks(source, i, visibility, guard)
        elif word[0].isupper() and w[i + 1] == '(' and w[i - 1] not in ('.', '='):
            end = source.ends[i + 1]
            # Named Compose slots live inside the row call's argument list.
            for first, last in source.arguments(i + 1):
                if (w[first] in ('accessory', 'titleAccessory', 'leading', 'trailing', 'trailingAccessory')
                        and w[first + 1:first + 3] == ['=', '{']):
                    yield from row_marks(source, first + 2, visibility, guard)
                if w[first:first + 2] == ['symbol', ':'] or source.language == 'ets' and first == i + 2:
                    if '?' in w[first:last]:
                        guard += ''.join(w[first:w.index('?', first, last)])
            if w[end + 1] == '{' or word in ('Text', 'Span', 'Spacer', 'EmptyView', 'Divider') or word in CONTROLS:
                continue
            yield word, guard


def row_entries(path, source, hosts):
    w = source.words
    for start, _, name in regions(path, source, hosts):
        if name not in hosts:
            continue
        block = start - 1
        visibility = {}
        if source.language == 'swift':
            # A SwiftUI Button's label contains the whole row. Its action and menus are separate.
            for i in source.direct(block):
                if w[i] == 'let' and w[i + 2] == '=' and w[i + 4:i + 7] == ['.', 'isVisible', '(']:
                    visibility[w[i + 1]] = ''.join(w[i + 3:source.ends[i + 6] + 1])
                if w[i - 2:i + 1] == ['label', ':', '{']:
                    block = i
                    break
        elif source.language == 'ets':
            block = next((source.body(i) for i in source.direct(block) if w[i] == 'build'), block)
        for view, guard in row_marks(source, block, visibility):
            yield name, view, guard


def _snapshot(files, catalog, parse, discover, *, structured_page_guards=False, page_meta=None, parsed_sources=None):
    entries = Counter()
    hidden = set()
    offered = set()
    builders = catalog.builders
    consumers = {client: catalog.consumers(client) | {path} for client, path in catalog.placements.items()}
    paths = (catalog.native_paths | discover).intersection(files)
    for path in sorted(paths, key=lambda path: (path not in catalog.placements.values(), path)):
        platform = next((client for client, hosts in consumers.items() if path in hosts), None)
        try:
            source = parse(files[path], path.rsplit('.', 1)[1])
            if parsed_sources is not None:
                parsed_sources[path] = source
            # Registered core shell hosts reject the broad verb-name exemption; ordinary discover
            # pages keep it because their bodies are covered by the page policy/page_roots.
            strict = path in catalog.native_paths
            if path in catalog.row_hosts:
                for owner, view, guard in row_entries(path, source, set(catalog.row_hosts[path])):
                    entries[path, catalog.location(path, owner), 'row mark', view, guard] += 1
            if path in catalog.placements.values():
                for name, wire, is_hidden in placements(path, source):
                    if not name or not wire:
                        raise ValueError('missing header ID or binding')
                    if is_hidden:
                        hidden.add((platform, name))
                    else:
                        entries[path, 'default must be hidden', name, wire, ''] += 1
                continue
            # display_edges guard managed shell/placement hosts against ordering and display-filter
            # bypasses. Ordinary discovered pages are covered by page_actions/page policy; state and
            # transport files must not be read as UI display collections.
            if strict:
                for kind, name in display_edges(source):
                    entries[path, 'display', kind, name, ''] += 1
            if path == COMPOSER:
                for kind, name in composer_edges(source):
                    entries[path, 'display', kind, name, ''] += 1
            covered = 0
            inspected = set()
            for start, end, scope in regions(path, source, builders.get(path, set())):
                if start < covered:
                    continue
                covered = end
                inspected.update(range(start, end))
                for surface, kind, name, binding in actions(path, source, start, end, scope, strict=strict):
                    offer = ('harmony', 'overflow', binding) if surface in FILTERED else (path, surface, binding)
                    if (platform, binding) in hidden and offer not in offered:
                        offered.add(offer)
                        continue
                    location = catalog.location(path, scope)
                    entries[path, f'{location} {surface}', kind, name, binding] += 1
            if path in discover:
                use_structured = structured_page_guards and path.endswith('.ets')
                for surface, kind, name, guard_chain, meta in _page_action_entries(source, inspected, strict=strict):
                    binding = guard_chain if use_structured else _format_guard_chain(guard_chain)
                    key = (path, surface, kind, name, binding)
                    entries[key] += 1
                    if page_meta is not None and use_structured:
                        page_meta.setdefault(key, []).append(meta)
        except (IndexError, KeyError, ValueError, StopIteration) as error:
            raise ValueError(f'{path}: cannot verify native host: {error}') from error
    return entries


def snapshot(files, catalog, parse, discover):
    return _snapshot(files, catalog, parse, discover, structured_page_guards=False)


def _strip_outer_parens(tokens):
    """Strip balanced outer parentheses enclosing the entire token sequence."""
    start, end = 0, len(tokens)
    while end - start >= 2 and tokens[start] == '(' and tokens[end - 1] == ')':
        depth = 0
        matched_whole = True
        for idx in range(start, end):
            token = tokens[idx]
            if token == '(':
                depth += 1
            elif token == ')':
                depth -= 1
                if depth == 0 and idx != end - 1:
                    matched_whole = False
                    break
        if not matched_whole or depth != 0:
            break
        start += 1
        end -= 1
    return tuple(tokens[start:end])


def _is_plain_string_literal(token):
    """Allow only non-interpolated single/double-quoted string literals."""
    if len(token) < 2:
        return False
    if token[0] == "'" and token[-1] == "'" and not token.startswith("'''"):
        return True
    if token[0] == '"' and token[-1] == '"' and not token.startswith('"""'):
        # Reject Kotlin `$x` / `${...}`, JS/TS `${...}`, and Swift `\(...` interpolations.
        return '$' not in token and '\\(' not in token
    return False


def _is_pure_member_chain(tokens):
    """Match `ident ( ('.' | '?.' | '::') ident )*` with no calls, indexing, or operators."""
    if not tokens:
        return False
    first = tokens[0]
    if not _GUARD_IDENT.fullmatch(first) or first in _FORBIDDEN_GUARD_KEYWORDS:
        return False
    pos = 1
    n = len(tokens)
    while pos < n:
        if tokens[pos] in ('.', '::'):
            pos += 1
        elif tokens[pos:pos + 2] == ('?', '.'):
            pos += 2
        else:
            return False
        if pos >= n or not _GUARD_IDENT.fullmatch(tokens[pos]):
            return False
        pos += 1
    return True


def _is_atomic_negation_target(tokens):
    """True only when leading `!` applies to the entire token sequence, not a binary prefix."""
    if not tokens:
        return False
    # Case 1: whole expression is wrapped in one balanced `(...)` group, e.g. `!(a && b)`.
    if tokens[0] == '(' and tokens[-1] == ')':
        depth = 0
        for idx, token in enumerate(tokens):
            if token == '(':
                depth += 1
            elif token == ')':
                depth -= 1
                if depth == 0:
                    if idx == len(tokens) - 1:
                        return True
                    break
    # Case 2: pure member chain with no calls, indexing, or top-level operators.
    return _is_pure_member_chain(tokens)


def _is_pure_guard_expr(tokens):
    """Strict recursive-descent allowlist for side-effect-free boolean/comparison guard expressions.

    Grammar:
      expr        := or_expr
      or_expr     := and_expr ( ('|' '|') and_expr )*
      and_expr    := cmp_expr ( ('&' '&') cmp_expr )*
      cmp_expr    := unary_expr ( cmp_op unary_expr )?
      cmp_op      := '===' | '!==' | '==' | '!=' | '<=' | '>=' | '<' | '>'
      unary_expr  := '!' unary_expr | primary
      primary     := '(' expr ')' | pure_member_chain | plain_number | plain_string
    """
    n = len(tokens)
    if n == 0 or n > 256:
        return False
    pos = 0

    def parse_primary():
        nonlocal pos
        if pos >= n:
            return False
        token = tokens[pos]
        if token == '(':
            pos += 1
            if not parse_or():
                return False
            if pos >= n or tokens[pos] != ')':
                return False
            pos += 1
            return True
        if _is_plain_string_literal(token):
            pos += 1
            return True
        if _GUARD_INT.fullmatch(token):
            pos += 1
            if pos + 1 < n and tokens[pos] == '.' and _GUARD_INT.fullmatch(tokens[pos + 1]):
                pos += 2
            return True
        if _GUARD_IDENT.fullmatch(token) and token not in _FORBIDDEN_GUARD_KEYWORDS:
            pos += 1
            while pos < n:
                if tokens[pos] in ('.', '::'):
                    step = 1
                elif tokens[pos:pos + 2] == ('?', '.'):
                    step = 2
                else:
                    break
                if pos + step >= n or not _GUARD_IDENT.fullmatch(tokens[pos + step]):
                    return False
                pos += step + 1
            return True
        return False

    def parse_unary():
        nonlocal pos
        if pos < n and tokens[pos] == '!':
            pos += 1
            return parse_unary()
        return parse_primary()

    def parse_cmp():
        nonlocal pos
        if not parse_unary():
            return False
        if pos < n:
            if tokens[pos:pos + 2] in (('==', '='), ('!=', '='), ('<', '='), ('>', '=')):
                pos += 2
                return parse_unary()
            if tokens[pos] in ('==', '!=', '<', '>'):
                pos += 1
                return parse_unary()
        return True

    def parse_and():
        nonlocal pos
        if not parse_cmp():
            return False
        while pos + 1 < n and tokens[pos:pos + 2] == ('&', '&'):
            pos += 2
            if not parse_cmp():
                return False
        return True

    def parse_or():
        nonlocal pos
        if not parse_and():
            return False
        while pos + 1 < n and tokens[pos:pos + 2] == ('|', '|'):
            pos += 2
            if not parse_and():
                return False
        return True

    return parse_or() and pos == n


def _frame_polarity(frame):
    """Return `(is_negated, canonical_base_tokens)` for a pure guard frame, or None."""
    frame_kind, tokens = frame
    if frame_kind not in ('if', 'not') or not tokens:
        return None
    inner = _strip_outer_parens(tokens)
    if not inner:
        return None
    if inner[0] == '!':
        operand = inner[1:]
        if not _is_atomic_negation_target(operand):
            return None
        base = _strip_outer_parens(operand)
        if not base or base[0] == '!' or not _is_pure_guard_expr(base):
            return None
        negated = True
    else:
        if not _is_pure_guard_expr(inner):
            return None
        base = inner
        negated = False
    if frame_kind == 'not':
        negated = not negated
    return negated, base


_NON_SYMBOL_IDENTS = frozenset({'this', 'self', 'true', 'false', 'null', 'undefined', 'nil'})
_COMPOUND_ASSIGN_PREFIX = frozenset({'+', '-', '*', '/', '%', '&', '|', '^', '<', '>', '?'})


def _expr_identifiers(tokens):
    """Extract referenced identifier and property names from a pure guard expression."""
    return frozenset(
        token for token in tokens
        if _GUARD_IDENT.fullmatch(token) and token not in _NON_SYMBOL_IDENTS
    )


def _direct_this_props(tokens):
    """Return frozenset of property names if EVERY identifier reference in pure `tokens` is
    strictly depth-1 `this.<prop>` (no bare identifiers, no `this.a.b`, no `this.a?.b`), else None."""
    props = set()
    n = len(tokens)
    i = 0
    while i < n:
        tok = tokens[i]
        if tok == 'this':
            if i + 2 >= n or tokens[i + 1] != '.' or not _GUARD_IDENT.fullmatch(tokens[i + 2]):
                return None
            if tokens[i + 2] in _NON_SYMBOL_IDENTS:
                return None
            if i + 3 < n and (tokens[i + 3] == '.' or tokens[i + 3:i + 5] == ('?', '.')):
                return None
            props.add(tokens[i + 2])
            i += 3
            continue
        if _GUARD_IDENT.fullmatch(tok) and tok not in ('true', 'false', 'null', 'undefined'):
            return None
        i += 1
    return frozenset(props) if props else None


_NON_METHOD_HEADS = frozenset({
    'if', 'else', 'for', 'while', 'do', 'switch', 'when', 'catch',
    'guard', 'return', 'throw', 'new', 'typeof', 'delete', 'void', 'constructor',
})
_FIELD_BLOCKED_PREV = frozenset({
    '@', 'get', 'set', ':', '=', '.', ',', '|', '&', '?', '!', '+', '-', '*', '/', '%', '<',
    'return', 'throw', 'new', 'as', 'in', 'of', 'typeof', 'delete', 'class', 'struct', 'interface',
})


def _preceding_member_attrs(source, type_start, idx):
    """Return `(modifiers, decorators)` directly preceding a member name at `idx` inside `type_start`."""
    w = source.words
    starts = _source_starts(source)
    modifiers = set()
    decorators = set()
    pos = idx - 1
    while pos > type_start:
        tok = w[pos]
        if tok in _MODIFIER_KEYWORDS:
            modifiers.add(tok)
            pos -= 1
            continue
        if tok == ')' and pos in starts:
            open_p = starts[pos]
            if open_p >= type_start + 3 and w[open_p - 2] == '@' and _GUARD_IDENT.fullmatch(w[open_p - 1]):
                decorators.add(w[open_p - 1])
                pos = open_p - 3
                continue
        if pos >= type_start + 2 and w[pos - 1] == '@' and _GUARD_IDENT.fullmatch(tok):
            decorators.add(tok)
            pos -= 2
            continue
        break
    return modifiers, decorators


def _ets_decl_body_brace(source, after_paren, type_end):
    """Return the opening `{` index of an ArkTS method/accessor body immediately following `)`
    (with optional `: ReturnType`), or None if `after_paren` does not introduce a body."""
    w = source.words
    if after_paren >= type_end or w[after_paren] not in (':', '{'):
        return None
    if w[after_paren] == '{':
        return after_paren if after_paren in source.ends else None
    pos = after_paren + 1
    while pos < type_end:
        tok = w[pos]
        if tok == '{':
            return pos if pos in source.ends else None
        if tok in (';', '}', '=', '@') or tok in _MODIFIER_KEYWORDS:
            return None
        if _GUARD_IDENT.fullmatch(tok) and pos + 1 < type_end and w[pos + 1] == '(':
            return None
        pos = source.ends.get(pos, pos) + 1
    return None


def _scan_ets_type_members(source, type_start):
    """Scan ONLY direct members of the ArkTS `struct`/`class` body at `type_start`.

    Returns `(getters, accessor_spans, methods, fields, two_way_fields, direct_field_assign_eqs)`.
    """
    cache = getattr(source, '_ets_type_members', None)
    if cache is None:
        cache = {}
        source._ets_type_members = cache
    if type_start in cache:
        return cache[type_start]
    w = source.words
    type_end = source.ends[type_start]
    getters = {}
    accessor_spans = {}
    methods = {}
    fields = set()
    two_way_fields = set()
    direct_field_assign_eqs = set()

    def record_getter(name, kind, deps=()):
        if name in getters and getters[name][0] == 'impure':
            return
        if kind == 'impure':
            getters[name] = ('impure', ())
        elif name in getters:
            getters[name] = ('computed_pure', getters[name][1] | frozenset(deps))
        else:
            getters[name] = ('computed_pure', frozenset(deps))

    for i in source.direct(type_start):
        word = w[i]
        if (word in ('get', 'set') and i + 2 < type_end
                and (i == type_start + 1 or w[i - 1] not in _FIELD_BLOCKED_PREV)
                and _GUARD_IDENT.fullmatch(w[i + 1]) and w[i + 2] == '(' and i + 2 in source.ends):
            name = w[i + 1]
            pos = _ets_decl_body_brace(source, source.ends[i + 2] + 1, type_end)
            if pos is not None:
                modifiers, decorators = _preceding_member_attrs(source, type_start, i)
                if 'static' not in modifiers:
                    accessor_spans.setdefault(name, []).append((i + 2, pos, source.ends[pos]))
                if word == 'get':
                    body = tuple(w[pos + 1:source.ends[pos]])
                    if body and body[-1] == ';':
                        body = body[:-1]
                    if ('static' not in modifiers and 'Computed' in decorators
                            and len(body) >= 2 and body[0] == 'return' and _is_pure_guard_expr(body[1:])):
                        props = _direct_this_props(body[1:])
                        if props is not None:
                            record_getter(name, 'computed_pure', props)
                        else:
                            record_getter(name, 'impure')
                    else:
                        record_getter(name, 'impure')
            continue
        if (not _GUARD_IDENT.fullmatch(word) or word in _NON_METHOD_HEADS
                or word in _MODIFIER_KEYWORDS or word in _FORBIDDEN_GUARD_KEYWORDS):
            continue
        if i > type_start + 1 and w[i - 1] in _FIELD_BLOCKED_PREV:
            continue
        modifiers, decorators = _preceding_member_attrs(source, type_start, i)
        if 'static' in modifiers:
            continue
        # Method / `@Builder` declaration (with optional `<...>` type parameters).
        p = i + 1
        if p < type_end and w[p] == '<':
            depth = 0
            while p < type_end:
                if w[p] == '<':
                    depth += 1
                elif w[p] == '>':
                    depth -= 1
                    if depth == 0:
                        p += 1
                        break
                elif w[p] in ('{', '}', ';', '='):
                    p = type_end
                    break
                p += 1
        if p < type_end and w[p] == '(' and p in source.ends:
            pos = _ets_decl_body_brace(source, source.ends[p] + 1, type_end)
            if pos is not None:
                methods.setdefault(word, []).append((
                    p, pos, source.ends[pos], 'private' in modifiers, 'Builder' in decorators,
                ))
                continue
        # Instance field declaration (`name: T`, `name?: T`, `name!: T`, or `name = init`).
        if (i == type_start + 1 or w[i - 1] != '>') and i + 1 < type_end and (
            w[i + 1] == ':'
            or (w[i + 1] in ('?', '!') and i + 2 < type_end and w[i + 2] == ':')
            or (w[i + 1] == '=' and (i + 2 >= type_end or w[i + 2] != '='))
        ):
            fields.add(word)
            if decorators & _TWO_WAY_BINDING_DECORATORS:
                two_way_fields.add(word)
            if w[i + 1] == '=':
                direct_field_assign_eqs.add(i + 1)
    result = (
        getters, accessor_spans, methods, frozenset(fields),
        frozenset(two_way_fields), frozenset(direct_field_assign_eqs),
    )
    cache[type_start] = result
    return result


def _shadowed_arkui_names(source):
    """Return built-in ArkUI component names shadowed by any declaration/import/binding in `source`."""
    cached = getattr(source, '_shadowed_arkui', None)
    if cached is not None:
        return cached
    w = source.words
    n = len(w)
    shadowed = set()
    i = 0
    while i < n:
        tok = w[i]
        if tok == 'import':
            j = i + 1
            while j < n and w[j] not in (';', 'from'):
                if w[j] in _ARKUI_DEFERRED_MODIFIER_COMPONENTS:
                    shadowed.add(w[j])
                j += 1
            i = j + 1
            continue
        if tok in ('function', 'class', 'struct', 'const', 'let', 'var', 'as') and i + 1 < n:
            if w[i + 1] in _ARKUI_DEFERRED_MODIFIER_COMPONENTS:
                shadowed.add(w[i + 1])
            elif tok in ('const', 'let', 'var') and w[i + 1] in ('{', '[') and (i + 1) in source.ends:
                for k in range(i + 2, source.ends[i + 1]):
                    if w[k] in _ARKUI_DEFERRED_MODIFIER_COMPONENTS:
                        shadowed.add(w[k])
        elif tok in _ARKUI_DEFERRED_MODIFIER_COMPONENTS and (i + 1 >= n or w[i + 1] != '('):
            if i == 0 or w[i - 1] not in (':', 'as', 'extends', 'implements', '.', 'interface', 'type', '<', '|', '&'):
                shadowed.add(tok)
        i += 1
    source._shadowed_arkui = frozenset(shadowed)
    return source._shadowed_arkui


def _is_arrow_literal(source, start, end):
    """True only when `[start, end)` is an arrow-function literal `(...) => ...` or `ident => ...`."""
    w = source.words
    if start >= end:
        return False
    pos = start
    if w[pos] == 'async':
        pos += 1
        if pos >= end:
            return False
    if w[pos] == '(' and pos in source.ends and source.ends[pos] < end:
        pos = source.ends[pos] + 1
        if pos < end and w[pos] == ':':
            pos += 1
            while pos < end and w[pos] != '=>':
                if w[pos] in ('(', '?', ',', ';', '='):
                    return False
                pos = source.ends.get(pos, pos) + 1
        return pos < end and w[pos] == '=>'
    return bool(_GUARD_IDENT.fullmatch(w[pos]) and pos + 1 < end and w[pos + 1] == '=>')


def _builtin_arkui_chain_root(source, dot_idx):
    """Return the built-in ArkUI component name at the root of a `.modifier(...)` fluent chain, or None."""
    w = source.words
    starts = _source_starts(source)
    pos = dot_idx - 1
    while pos >= 0:
        if w[pos] == ')' and pos in starts:
            open_p = starts[pos]
            if open_p >= 2 and w[open_p - 2] == '.' and _GUARD_IDENT.fullmatch(w[open_p - 1]):
                pos = open_p - 3
                continue
            if open_p >= 1 and w[open_p - 1] in _ARKUI_DEFERRED_MODIFIER_COMPONENTS:
                comp_idx = open_p - 1
                if comp_idx == 0 or w[comp_idx - 1] not in ('.', '::', 'new', 'function', 'class', 'struct'):
                    return w[comp_idx]
            return None
        if w[pos] == '}' and pos in starts:
            open_b = starts[pos]
            if open_b >= 1 and w[open_b - 1] == ')' and (open_b - 1) in starts:
                open_p = starts[open_b - 1]
                if open_p >= 1 and w[open_p - 1] in _ARKUI_DEFERRED_MODIFIER_COMPONENTS:
                    comp_idx = open_p - 1
                    if comp_idx == 0 or w[comp_idx - 1] not in ('.', '::', 'new', 'function', 'class', 'struct'):
                        return w[comp_idx]
            return None
        return None
    return None


def _deferred_arkui_arrow_ranges(source, start, end):
    """Return sorted disjoint `(arg_start, arg_end)` spans of arrow-function literals passed to
    unshadowed built-in ArkUI deferred event/layout modifiers inside `[start, end)`."""
    cache = getattr(source, '_deferred_arrow_cache', None)
    if cache is None:
        cache = {}
        source._deferred_arrow_cache = cache
    key = (start, end)
    if key in cache:
        return cache[key]
    w = source.words
    hi = min(end, len(w))
    shadowed = _shadowed_arkui_names(source)
    ranges = []
    k = max(0, start)
    while k < hi:
        if (w[k] == '.' and k + 2 < hi and w[k + 1] in _DEFERRED_UI_CALLBACK_MODIFIERS
                and w[k + 2] == '(' and k + 2 in source.ends):
            root = _builtin_arkui_chain_root(source, k)
            if root is not None and root not in shadowed:
                for arg_s, arg_e in source.arguments(k + 2):
                    if _is_arrow_literal(source, arg_s, arg_e):
                        ranges.append((arg_s, min(arg_e, hi)))
                k = source.ends[k + 2] + 1
                continue
        k += 1
    result = tuple(ranges)
    cache[key] = result
    return result


def _type_escapes_this(source, type_start, type_end):
    """True when any `this` / `$$this` inside `(type_start, type_end)` is NOT immediately followed
    by `.ident` or `?.ident`, or when any interpolated template literal `${...}` appears in the type."""
    cache = getattr(source, '_ets_escapes_this', None)
    if cache is None:
        cache = {}
        source._ets_escapes_this = cache
    if type_start in cache:
        return cache[type_start]
    w = source.words
    hi = min(type_end, len(w))
    escaped = False
    for k in range(type_start + 1, hi):
        tok = w[k]
        if tok.startswith('`') and '${' in tok:
            escaped = True
            break
        if tok == 'this':
            if k + 2 < hi and w[k + 1] == '.' and _GUARD_IDENT.fullmatch(w[k + 2]):
                continue
            if k + 3 < hi and w[k + 1:k + 3] == ['?', '.'] and _GUARD_IDENT.fullmatch(w[k + 3]):
                continue
            escaped = True
            break
        if tok == '$$this':
            if k + 2 < hi and w[k + 1] == '.' and _GUARD_IDENT.fullmatch(w[k + 2]):
                continue
            escaped = True
            break
    cache[type_start] = escaped
    return escaped


def _type_mutates_symbols(source, start, end, symbols, deferred_ranges, direct_field_assign_eqs):
    """True when `(start, end)` contains any mutation of `symbols` or interpolated template literal
    outside `deferred_ranges` and direct untyped field initializers (`direct_field_assign_eqs`)."""
    if not symbols:
        return False
    w = source.words
    starts = _source_starts(source)
    hi = min(end, len(w))
    dr = 0
    k = max(0, start) + 1
    while k < hi:
        while dr < len(deferred_ranges) and deferred_ranges[dr][1] <= k:
            dr += 1
        if dr < len(deferred_ranges) and deferred_ranges[dr][0] <= k < deferred_ranges[dr][1]:
            k = deferred_ranges[dr][1]
            continue
        token = w[k]
        if token.startswith('`') and '${' in token:
            return True
        if token == '=':
            if k in direct_field_assign_eqs:
                k += 1
                continue
            # Skip equality/comparison operators (`===`, `!==`, `<=`, `>=`) but NOT shifts (`<<=`, `>>=`).
            if k > 0 and w[k - 1] in ('==', '!='):
                k += 1
                continue
            if k > 0 and w[k - 1] in ('<', '>') and (k < 2 or w[k - 2] != w[k - 1]):
                k += 1
                continue
            lhs = k - 1
            while lhs > start and (w[lhs] in _COMPOUND_ASSIGN_PREFIX or w[lhs] == '!'):
                lhs -= 1
            if lhs > start:
                if w[lhs] in symbols:
                    if not (k == lhs + 1 and lhs > start + 1 and w[lhs - 1] == 'const'):
                        return True
                elif w[lhs] in (']', '}', ')') and lhs in starts:
                    if any(t in symbols for t in w[starts[lhs]:lhs + 1]):
                        return True
        elif token == '$$this' and k + 2 < hi and w[k + 1] == '.' and w[k + 2] in symbols:
            return True
        elif token == 'delete':
            j = k + 1
            while j < hi and (_GUARD_IDENT.fullmatch(w[j]) or w[j] in ('.', '?', '[', ']')):
                if w[j] in symbols:
                    return True
                j += 1
        elif token == 'for' and k + 1 < hi and w[k + 1] == '(' and k + 1 in source.ends:
            header = w[k + 2:source.ends[k + 1]]
            for kw in ('of', 'in'):
                if kw in header and any(t in symbols for t in header[:header.index(kw)]):
                    return True
        elif token in ('+', '-') and k + 1 < hi and w[k + 1] == token:
            if k > start + 1 and w[k - 1] in symbols:
                return True
            if k > start + 1 and w[k - 1] == ')' and (k - 1) in starts:
                if any(t in symbols for t in w[starts[k - 1]:k]):
                    return True
            j = k + 2
            while j < hi and (_GUARD_IDENT.fullmatch(w[j]) or w[j] in ('.', '?', '(', ')')):
                if w[j] in symbols:
                    return True
                j += 1
        elif token == 'this' and k + 2 < hi and w[k + 1] == '.' and w[k + 2] in symbols:
            j = k + 3
            while j < hi:
                if w[j] == '.' and j + 1 < hi and _GUARD_IDENT.fullmatch(w[j + 1]):
                    j += 2
                elif w[j:j + 2] == ['?', '.'] and j + 2 < hi and _GUARD_IDENT.fullmatch(w[j + 2]):
                    j += 3
                else:
                    break
            j = _skip_optional_type_args(w, j, hi)
            if j < hi and (w[j] == '(' or w[j].startswith('`')):
                return True
        k += 1
    return False


def _range_has_tokens(source, start, end, forbidden_tokens, deferred_ranges):
    """True when `[start, end)` contains any token in `forbidden_tokens` or any interpolated
    template literal `${...}` outside `deferred_ranges`."""
    w = source.words
    hi = min(end, len(w))
    dr = 0
    k = max(0, start)
    while k < hi:
        while dr < len(deferred_ranges) and deferred_ranges[dr][1] <= k:
            dr += 1
        if dr < len(deferred_ranges) and deferred_ranges[dr][0] <= k < deferred_ranges[dr][1]:
            k = deferred_ranges[dr][1]
            continue
        tok = w[k]
        if tok in forbidden_tokens or (tok.startswith('`') and '${' in tok):
            return True
        k += 1
    return False


def _owner_has_abrupt_exit(source, owner_start, owner_end):
    """True when `(owner_start, owner_end)` has any `return`/`throw`/`break`/`continue` or
    interpolated template literal outside deferred ArkUI event/layout callback arrows."""
    hi = min(owner_end, len(source.words))
    deferred_ranges = _deferred_arkui_arrow_ranges(source, owner_start, hi)
    return _range_has_tokens(source, owner_start + 1, hi, ('return', 'throw', 'break', 'continue'), deferred_ranges)


def _is_deferred_builder_ref_arg(source, this_idx, name, methods, shadowed):
    """True only when `this.<name>` is a bare `@Builder` reference passed directly to an unshadowed
    built-in ArkUI `.bindMenu(...)` or `.bindContextMenu(...)` modifier."""
    w = source.words
    if this_idx < 3 or w[this_idx - 1] != '(' or w[this_idx - 2] not in ('bindMenu', 'bindContextMenu') or w[this_idx - 3] != '.':
        return False
    if this_idx + 3 >= len(w) or w[this_idx + 1] != '.' or w[this_idx + 3] not in (')', ','):
        return False
    spans = methods.get(name)
    if not spans or len(spans) != 1 or not spans[0][4]:
        return False
    root = _builtin_arkui_chain_root(source, this_idx - 3)
    return root is not None and root not in shadowed


def _synchronous_ets_this_calls(source, start, end, methods, deferred_ranges, accessor_spans=None):
    """Return `[('method', name) | ('accessor', name), ...]` invoked synchronously via `this.<name>`
    inside `[start, end)` outside `deferred_ranges`. Returns `None` if a declared method is
    referenced without a direct call (e.g. `const fn = this.fail; fn()`, `(this.fail)()`) outside
    a built-in ArkUI `.bindMenu(this.<@Builder>)` / `.bindContextMenu(this.<@Builder>, ...)`."""
    w = source.words
    hi = min(end, len(w))
    shadowed = _shadowed_arkui_names(source)
    calls = []
    dr = 0
    k = max(0, start)
    while k < hi:
        while dr < len(deferred_ranges) and deferred_ranges[dr][1] <= k:
            dr += 1
        if dr < len(deferred_ranges) and deferred_ranges[dr][0] <= k < deferred_ranges[dr][1]:
            k = deferred_ranges[dr][1]
            continue
        if w[k] == 'this':
            name_idx = -1
            if k + 2 < hi and w[k + 1] == '.' and _GUARD_IDENT.fullmatch(w[k + 2]):
                name_idx = k + 2
            elif k + 3 < hi and w[k + 1:k + 3] == ['?', '.'] and _GUARD_IDENT.fullmatch(w[k + 3]):
                name_idx = k + 3
            if name_idx >= 0:
                name = w[name_idx]
                after_t = _skip_optional_type_args(w, name_idx + 1, hi)
                is_direct_call = (
                    (after_t < hi and (w[after_t] == '(' or w[after_t].startswith('`')))
                    or (after_t + 2 < hi and w[after_t:after_t + 3] == ['?', '.', '('])
                )
                if is_direct_call:
                    calls.append(('method', name))
                    k = after_t
                    continue
                # Parenthesized indirect invocation like `(this.fail)()` or `((this.fail))?.()`.
                close_p = after_t
                while close_p < hi and w[close_p] == ')':
                    close_p += 1
                if close_p > after_t and (
                    (close_p < hi and (w[close_p] == '(' or w[close_p].startswith('`')))
                    or (close_p + 2 < hi and w[close_p:close_p + 3] == ['?', '.', '('])
                ):
                    return None
                if name in methods and not _is_deferred_builder_ref_arg(source, k, name, methods, shadowed):
                    return None
                if accessor_spans and name in accessor_spans:
                    calls.append(('accessor', name))
        k += 1
    return calls


def _callees_resolve_without_throw(source, start, end, methods, deferred_ranges, accessor_spans=None, fields=None):
    """True when every transitive synchronous `this.<callee>()` and `this.<accessor>` in `[start, end)`
    resolves inside the enclosing type with zero `throw`, zero interpolated template literal, and
    zero non-call method tear-off outside `deferred_ranges`."""
    call_queue = _synchronous_ets_this_calls(source, start, end, methods, deferred_ranges, accessor_spans)
    if call_queue is None:
        return False
    visited = set()
    while call_queue:
        item = call_queue.pop()
        if item in visited:
            continue
        visited.add(item)
        kind, callee = item
        if kind == 'method':
            if fields and callee in fields:
                return False
            spans = methods.get(callee)
            if not spans or len(spans) != 1:
                return False
            scan_spans = ((spans[0][0], spans[0][2]),)
        else:
            aspans = accessor_spans.get(callee) if accessor_spans else None
            if not aspans:
                return False
            scan_spans = tuple((a_param, a_end) for a_param, _, a_end in aspans)
        for s_start, s_end in scan_spans:
            if _range_has_tokens(source, s_start, s_end, ('throw',), deferred_ranges):
                return False
            sub_calls = _synchronous_ets_this_calls(source, s_start, s_end, methods, deferred_ranges, accessor_spans)
            if sub_calls is None:
                return False
            for nxt in sub_calls:
                if nxt not in visited:
                    call_queue.append(nxt)
    return True


def _owner_scan_start(methods, owner_name, owner_start):
    spans = methods.get(owner_name)
    if spans and len(spans) == 1 and spans[0][1] == owner_start:
        return spans[0][0]
    return owner_start


def _same_if_else_is_sound(source, base_tokens, type_start, type_end, has_extends, owner_name, owner_start, branch_end):
    """Verify a single `if (cond) { ... } else { ... }` pair has no inherited `this`, no impure
    getter in `base_tokens`, and no throwing/unknown/indirect synchronous `this.<callee>()` or
    `this.<accessor>` from `owner_start` (including parameter initializers) through `branch_end`."""
    if 'this' in base_tokens and (type_start < 0 or has_extends):
        return False
    if type_start >= 0:
        if _type_escapes_this(source, type_start, type_end):
            return False
        getters, accessor_spans, methods, fields, _, _ = _scan_ets_type_members(source, type_start)
        check_q = list(_expr_identifiers(base_tokens))
        checked = set()
        while check_q:
            sym = check_q.pop()
            if sym in checked:
                continue
            checked.add(sym)
            if sym in getters:
                gkind, deps = getters[sym]
                if gkind != 'computed_pure':
                    return False
                check_q.extend(deps)
        deferred_ranges = _deferred_arkui_arrow_ranges(source, type_start, type_end)
        scan_start = _owner_scan_start(methods, owner_name, owner_start)
        if scan_start >= 0 and branch_end > scan_start:
            if _range_has_tokens(source, scan_start, owner_start, ('throw',), deferred_ranges):
                return False
            if not _callees_resolve_without_throw(
                source, scan_start, branch_end, methods, deferred_ranges, accessor_spans, fields
            ):
                return False
    return True


def _separate_if_pair_is_pure(source, base_tokens, type_start, type_end, has_extends, owner_name, owner_start, max_branch_end):
    """Verify two separate ArkTS `if (cond)` / `if (!cond)` blocks inside `(type_start, type_end)`
    depend solely on declared depth-1 `this.<prop>` / pure `@Computed` state with zero `this` escape,
    zero non-deferred mutations anywhere in the enclosing type, and uniquely resolved non-throwing
    synchronous `this.<callee>()` / `this.<accessor>` accesses across `[owner_scan_start, max_branch_end)`."""
    if type_start < 0 or has_extends or owner_start < 0 or max_branch_end <= owner_start:
        return False
    direct_props = _direct_this_props(base_tokens)
    if direct_props is None:
        return False
    if _type_escapes_this(source, type_start, type_end):
        return False
    getters, accessor_spans, methods, fields, two_way_fields, direct_field_assign_eqs = _scan_ets_type_members(source, type_start)
    symbols = set(direct_props)
    queue = list(symbols)
    seen = set()
    while queue:
        sym = queue.pop()
        if sym in seen:
            continue
        seen.add(sym)
        if sym in two_way_fields:
            return False
        if sym in getters:
            gkind, deps = getters[sym]
            if gkind != 'computed_pure':
                return False
            for dep in deps:
                symbols.add(dep)
                if dep not in seen:
                    queue.append(dep)
        elif sym not in fields:
            return False
    deferred_ranges = _deferred_arkui_arrow_ranges(source, type_start, type_end)
    if _type_mutates_symbols(source, type_start, type_end, symbols, deferred_ranges, direct_field_assign_eqs):
        return False
    scan_start = _owner_scan_start(methods, owner_name, owner_start)
    if _range_has_tokens(source, scan_start, owner_start, ('throw',), deferred_ranges):
        return False
    return _callees_resolve_without_throw(
        source, scan_start, max_branch_end, methods, deferred_ranges, accessor_spans, fields
    )


def _ets_type_name_count(source, type_name):
    """Count how many top-level/nested `struct`/`class`/`interface`/`enum`/`namespace` declarations
    in `source` share `type_name`."""
    if not type_name:
        return 0
    cache = getattr(source, '_ets_type_counts', None)
    if cache is None:
        counts = Counter()
        for idx, tok in enumerate(source.words):
            if tok == '{' and idx in source.ends:
                info = _ets_type_body_info(source, idx)
                if info is not None and info[1]:
                    counts[info[1]] += 1
        source._ets_type_counts = counts
        cache = counts
    return cache[type_name]


def _ets_find_helper_calls(source, type_start, helper_name):
    """Return list of `(member_start, member_end, guard_chain, last_if_idx, branch_end)` for every
    call to `this.<helper_name>(...)` inside `(type_start, type_end)`, or `None` if `helper_name`
    is referenced outside `(type_start, type_end)` or used without an immediate `(` call."""
    w = source.words
    type_end = source.ends[type_start]
    # Fail closed if `helper_name` appears anywhere outside the enclosing type body.
    if any(w[k] == helper_name for k in range(0, type_start)) or any(w[k] == helper_name for k in range(type_end + 1, len(w))):
        return None
    decl_indices = []
    for idx in source.direct(type_start):
        if w[idx] == helper_name and (idx == type_start + 1 or w[idx - 1] not in _FIELD_BLOCKED_PREV):
            after_t = _skip_optional_type_args(w, idx + 1, type_end)
            if after_t < type_end and w[after_t] == '(' and after_t in source.ends:
                decl_indices.append(idx)
    if len(decl_indices) != 1:
        return None
    decl_idx = decl_indices[0]

    guards = []
    scopes = [(type_end, 'type', type_start)]
    branch_braces = set()
    else_chains = {}
    barrier_keywords = frozenset({'for', 'while', 'do', 'switch', 'try', 'catch', 'finally'})
    calls = []
    for i in range(type_start + 1, type_end):
        word = w[i]
        while guards and guards[-1][0] <= i:
            guards.pop()
        while scopes and scopes[-1][0] <= i:
            scopes.pop()
        if word in ('(', '[') and i in source.ends:
            if any(skind == 'member' for _, skind, _ in scopes):
                guards.append((source.ends[i], ('scope', ()), -1))
            continue
        if word == '{' and i in source.ends:
            if i > 0 and w[i - 1] in ('=>', '(', ',', '=', ':'):
                guards.append((source.ends[i], ('scope', ()), -1))
                branch_braces.add(i)
                continue
            if i not in branch_braces:
                if _ets_type_body_info(source, i) is not None:
                    guards.append((source.ends[i], ('scope', ()), -1))
                    scopes.append((source.ends[i], 'type', i))
                elif scopes[-1][1] == 'type':
                    scopes.append((source.ends[i], 'member', i))
                elif _preceded_by_conditional_op(source, i, walk_call_head=True):
                    guards.append((source.ends[i], ('scope', ()), -1))
                    branch_braces.add(i)
            continue
        if word == 'function':
            pos = i + 1
            if pos < type_end and _GUARD_IDENT.fullmatch(w[pos]):
                pos += 1
            if pos < type_end and w[pos] == '(' and pos in source.ends:
                pos = source.ends[pos] + 1
                while pos < type_end and w[pos] not in ('{', ';', '}'):
                    pos = source.ends.get(pos, pos) + 1
                if pos < type_end and w[pos] == '{' and pos in source.ends:
                    guards.append((source.ends[pos], ('scope', ()), -1))
                    branch_braces.add(pos)
            continue
        if word == 'if':
            inherited = else_chains.pop(i, [])
            body = source.after(i + 1, '(')
            cond_tokens = tuple(w[i + 1:body]) if body > i + 1 else ()
            if cond_tokens:
                is_braced = body < type_end and w[body] == '{' and body in source.ends
                guard_end, after_branch = _ets_branch_block_end(source, body)
                if guard_end is None:
                    guard_end = scopes[-1][0]
                    after_branch = guard_end
                if is_braced:
                    branch_braces.add(body)
                for frame, origin_if in inherited:
                    guards.append((guard_end, frame, origin_if))
                if_kind = 'if' if is_braced else 'if_braceless'
                not_kind = 'not' if is_braced else 'not_braceless'
                guards.append((guard_end, (if_kind, cond_tokens), i))
                if after_branch < type_end and w[after_branch] == 'else':
                    else_chains[after_branch] = inherited + [((not_kind, cond_tokens), i)]
            continue
        if word == 'else':
            inherited = else_chains.pop(i, None)
            nxt = i + 1
            if nxt < type_end and w[nxt] == 'if':
                else_chains[nxt] = inherited if inherited is not None else [(('else', ()), -1)]
            elif nxt < type_end and w[nxt] == '{' and nxt in source.ends:
                guard_end = source.ends[nxt]
                branch_braces.add(nxt)
                frames = inherited if inherited is not None else [(('else', ()), -1)]
                for frame, origin_if in frames:
                    guards.append((guard_end, frame, origin_if))
            else:
                guard_end = _simple_ets_braceless_else_end(source, nxt)
                if guard_end is None:
                    guard_end = scopes[-1][0]
                    guards.append((guard_end, ('else', ()), -1))
                else:
                    frames = inherited if inherited is not None else [(('else', ()), -1)]
                    for frame, origin_if in frames:
                        fk, ft = frame
                        if fk == 'not':
                            frame = ('not_braceless', ft)
                        guards.append((guard_end, frame, origin_if))
            continue
        if word in barrier_keywords:
            if word in ('do', 'try', 'finally'):
                body = i + 1
            elif word == 'catch':
                body = source.after(i + 1, '(')
            else:
                body = source.after(i + 1, '(')
                if body == i + 1:
                    body = None
            if body is not None:
                block_end, _ = _ets_branch_block_end(source, body)
                if block_end is None:
                    block_end = scopes[-1][0]
                if body < type_end and w[body] == '{':
                    branch_braces.add(body)
                guards.append((block_end, ('scope', ()), -1))
            continue
        if word in _ETS_LOOP_OR_CALLBACK_CALLS and (i == type_start + 1 or w[i - 1] not in ('function', 'class', 'struct')):
            after = source.after(i + 1, '(')
            if after < type_end and w[after] == '{' and after in source.ends:
                branch_braces.add(after)
                guards.append((source.ends[after], ('scope', ()), -1))
        if word == helper_name and i != decl_idx:
            is_this_dot = i >= type_start + 2 and w[i - 1] == '.' and w[i - 2] == 'this'
            is_this_opt = i >= type_start + 3 and w[i - 2:i] == ['?', '.'] and w[i - 3] == 'this'
            if not (is_this_dot or is_this_opt):
                return None
            after_t = _skip_optional_type_args(w, i + 1, type_end)
            if after_t >= type_end or w[after_t] != '(':
                return None
            this_idx = i - 2 if is_this_dot else i - 3
            member = next(((sc_start, sc_end) for sc_end, skind, sc_start in reversed(scopes) if skind == 'member'), None)
            if member is None:
                return None
            chain = tuple(frame for _, frame, _ in guards)
            if _preceded_by_conditional_op(source, this_idx):
                chain = chain + (('scope', ()),)
            last_if_idx = guards[-1][2] if guards else -1
            branch_end = guards[-1][0] if guards else member[1]
            calls.append((member[0], member[1], chain, last_if_idx, branch_end))
    return calls


def _validate_head_destination(head_src, head_m, base_type_name, base_owner_name, binding, pair_base):
    """Verify an added `.ets` control in `head` is either inline in the exact same `(type, member)`
    or extracted into a helper `@Builder` inside the same type called once unconditionally (or twice
    under the exact same complementary guard pair) exclusively from `base_owner_name`."""
    h_owner_start, h_owner_end, h_owner_name, h_type_start, h_type_end, h_type_name, h_has_extends, _, _, _ = head_m
    if h_type_start < 0 or h_has_extends or not h_type_name or h_type_name != base_type_name or not h_owner_name:
        return False
    if _ets_type_name_count(head_src, h_type_name) != 1:
        return False
    if _owner_has_abrupt_exit(head_src, h_owner_start, h_owner_end):
        return False
    # Case A: Inline consolidation inside the same member block.
    if h_owner_name == base_owner_name:
        return True
    # Case B: Extracted into a `private @Builder` helper in the same enclosing type.
    if _type_escapes_this(head_src, h_type_start, h_type_end):
        return False
    _, h_accessor_spans, h_methods, h_fields, _, _ = _scan_ets_type_members(head_src, h_type_start)
    h_helper_spans = h_methods.get(h_owner_name, ())
    h_base_spans = h_methods.get(base_owner_name, ())
    if len(h_helper_spans) != 1 or len(h_base_spans) != 1:
        return False
    h_helper_param, h_helper_start, h_helper_end, h_is_private, h_is_builder = h_helper_spans[0]
    if not (h_is_private and h_is_builder):
        return False
    h_base_param, h_base_start, h_base_end, _, _ = h_base_spans[0]
    if _owner_has_abrupt_exit(head_src, h_base_start, h_base_end):
        return False
    h_deferred = _deferred_arkui_arrow_ranges(head_src, h_type_start, h_type_end)
    if _range_has_tokens(head_src, h_helper_param, h_helper_end, ('throw',), h_deferred):
        return False
    if _range_has_tokens(head_src, h_base_param, h_base_start, ('throw',), h_deferred):
        return False
    if not _callees_resolve_without_throw(
        head_src, h_helper_param, h_helper_end, h_methods, h_deferred, h_accessor_spans, h_fields
    ):
        return False
    calls = _ets_find_helper_calls(head_src, h_type_start, h_owner_name)
    if calls is None or not (1 <= len(calls) <= 2):
        return False
    for cm_start, cm_end, c_chain, _, _ in calls:
        if (cm_start, cm_end) != (h_base_start, h_base_end):
            return False
        if any(fk in ('else', 'scope', 'if_braceless', 'not_braceless') for fk, _ in c_chain):
            return False
    if len(calls) == 1:
        return calls[0][2] == ()
    # Two calls: only valid when the helper control itself is unconditional (`binding == ()`) and
    # the two call sites in `base_owner_name` form the exact complementary guard pair `pair_base`.
    if binding != ():
        return False
    c0, c1 = calls[0], calls[1]
    if len(c0[2]) != 1 or len(c1[2]) != 1:
        return False
    p0 = _frame_polarity(c0[2][0])
    p1 = _frame_polarity(c1[2][0])
    if p0 is None or p1 is None or p0[0] == p1[0] or p0[1] != pair_base or p1[1] != pair_base:
        return False
    head_same_if_else = (c0[3] == c1[3] >= 0 and c0[2][0][0] != c1[2][0][0])
    if head_same_if_else:
        return _same_if_else_is_sound(
            head_src, pair_base, h_type_start, h_type_end, h_has_extends, base_owner_name, h_base_start, max(c0[4], c1[4])
        )
    if min(c0[3], c1[3]) < 0:
        return False
    return _separate_if_pair_is_pure(
        head_src, pair_base, h_type_start, h_type_end, h_has_extends, base_owner_name, h_base_start, max(c0[4], c1[4])
    )


def _consume_complementary_guards(
    removed, before_meta, after_meta, base_sources, head_sources, path, scope, kind, name, guard_chain, count
):
    """Offset an added ArkTS (`.ets`) `page` control when base removed a complementary braced
    `(cond)` / `(!cond)` pair in the same enclosing member block and head places the consolidated
    control inline in that member or in a helper called once (or under the same complementary pair)."""
    if not path.endswith('.ets') or not isinstance(guard_chain, tuple):
        return count
    if any(frame[0] in ('else', 'scope', 'if_braceless', 'not_braceless') for frame in guard_chain):
        return count
    src = base_sources.get(path)
    head_src = head_sources.get(path)
    if src is None or head_src is None:
        return count
    added_key = (path, scope, kind, name, guard_chain)
    # Identify the exact `count` newly added destination occurrences in `head`.
    existing_slots = Counter(
        (m[5], m[2]) for m in before_meta.get(added_key, []) if m is not None
    )
    remaining_head = []
    for hm in after_meta.get(added_key, []):
        if hm is None:
            return count
        slot = (hm[5], hm[2])
        if existing_slots[slot] > 0:
            existing_slots[slot] -= 1
        else:
            remaining_head.append(hm)
    if len(remaining_head) != count:
        return count

    positives = {}
    negatives = {}
    for key, qty in sorted(removed.items()):
        if qty <= 0:
            continue
        r_path, r_scope, r_kind, r_name, r_chain = key
        if (r_path, r_scope, r_kind, r_name) != (path, scope, kind, name):
            continue
        if not isinstance(r_chain, tuple) or len(r_chain) != len(guard_chain) + 1 or r_chain[:-1] != guard_chain:
            continue
        polarity = _frame_polarity(r_chain[-1])
        if polarity is None:
            continue
        negated, base = polarity
        (negatives if negated else positives).setdefault(base, []).append(key)
    for base in sorted(positives.keys() & negatives.keys()):
        for pos_key in positives[base]:
            pos_metas = before_meta.get(pos_key, [])
            pos_scopes = {
                (m[0], m[1], m[2], m[3], m[4], m[5], m[6], m[7])
                for m in pos_metas if m is not None
            }
            if len(pos_scopes) != 1 or len(pos_metas) != sum(1 for m in pos_metas if m is not None):
                continue
            owner_start, owner_end, owner_name, type_start, type_end, type_name, has_extends, _ = next(iter(pos_scopes))
            if not owner_name or not type_name or _ets_type_name_count(src, type_name) != 1:
                continue
            if _owner_has_abrupt_exit(src, owner_start, owner_end):
                continue
            pos_ifs = {m[8] for m in pos_metas}
            pos_ends = {m[9] for m in pos_metas}
            for neg_key in negatives[base]:
                if not count:
                    return 0
                neg_metas = before_meta.get(neg_key, [])
                if any(m is None for m in neg_metas):
                    continue
                if {(m[0], m[1], m[2], m[3], m[4], m[5], m[6], m[7]) for m in neg_metas} != pos_scopes:
                    continue
                neg_ifs = {m[8] for m in neg_metas}
                neg_ends = {m[9] for m in neg_metas}
                max_branch_end = max(pos_ends | neg_ends)
                same_if_else = (
                    len(pos_ifs) == 1 and pos_ifs == neg_ifs and next(iter(pos_ifs)) >= 0
                    and pos_key[4][-1][0] != neg_key[4][-1][0]
                )
                if same_if_else:
                    if not _same_if_else_is_sound(
                        src, base, type_start, type_end, has_extends, owner_name, owner_start, max_branch_end
                    ):
                        continue
                else:
                    all_ifs = pos_ifs | neg_ifs
                    if not all_ifs or min(all_ifs) < 0:
                        continue
                    if not _separate_if_pair_is_pure(
                        src, base, type_start, type_end, has_extends, owner_name, owner_start, max_branch_end
                    ):
                        continue
                avail = min(count, removed[pos_key], removed[neg_key])
                matched_indices = []
                for idx_hm, hm in enumerate(remaining_head):
                    if len(matched_indices) >= avail:
                        break
                    if _validate_head_destination(head_src, hm, type_name, owner_name, guard_chain, base):
                        matched_indices.append(idx_hm)
                used = len(matched_indices)
                if used:
                    for idx_hm in reversed(matched_indices):
                        remaining_head.pop(idx_hm)
                    removed[pos_key] -= used
                    removed[neg_key] -= used
                    count -= used
    return count


def compare(base, head, catalog=None, discover=None, *, moved=()):
    catalog = catalog or slots.local()
    # A binding-only change compares unchanged consumers with two different sets of defaults.
    parse = lru_cache(maxsize=None)(Source)
    if discover is None:
        discover = {p for p in base.keys() | head.keys() if slots.native_source(p)}
    for path in sorted(set(catalog.placements.values()).intersection(moved)):
        # Hidden entries do not appear in the visible action count. Keep their local-to-wire bindings too.
        language = path.rsplit('.', 1)[1]
        try:
            old, new = (Counter(placements(path, parse(files[path], language))) for files in (base, head))
        except (IndexError, KeyError, ValueError, StopIteration) as error:
            raise ValueError(f'{path}: cannot verify migrated header placements: {error}') from error
        if not old or old != new:
            return [f'{path}: migration changes header placement bindings']
    if base == head:
        # Validate the catalog anchors once even when the trees are identical.
        _snapshot(base, catalog, parse, discover, structured_page_guards=True)
        return []
    after_meta = {}
    head_sources = {}
    after_entries = _snapshot(head, catalog, parse, discover, structured_page_guards=True,
                              page_meta=after_meta, parsed_sources=head_sources)
    before_meta = {}
    base_sources = {}
    before_entries = _snapshot(base, catalog, parse, discover, structured_page_guards=True,
                               page_meta=before_meta, parsed_sources=base_sources)
    added = after_entries - before_entries
    removed = before_entries - after_entries
    failures = [
        f'{path}: migration loses {kind} {name} '
        f'{_format_guard_chain(binding) if scope == "page" and isinstance(binding, tuple) else binding} in {scope}'
        for path, scope, kind, name, binding in sorted(removed) if path in moved
    ]
    for path in sorted((base.keys() & head.keys()) & (catalog.native_paths | discover)):
        if base[path] == head[path]:
            continue
        lang = path.rsplit('.', 1)[1]
        row_host = path in catalog.row_hosts
        before = Counter(projections(path, parse(base[path], lang), row_host=row_host))
        after = Counter(projections(path, parse(head[path], lang), row_host=row_host))
        for name, key in before - after:
            # A shared candidate filter can replace the per-group attachment checks.
            if name == 'inMore' and ('choice.placed filter', 'layout') in after - before:
                continue
            failures.append(f'{path}: lost visibility or ordering source {name} {key[:80]}')
    for (path, scope, kind, name, binding), count in sorted(added.items()):
        # Even a required operation cannot lose an existing placement binding. Managed shell hosts
        # only honour the narrow dismiss-only name set here too, so a renamed `onConfirm`/`onStop`
        # cannot ride this display-edge suppression.
        is_atomic = discovery.shell_atomic if path in catalog.native_paths else discovery.atomic
        if kind == 'null to JAction' and is_atomic(name):
            if not any(p == path and k.endswith(' to JAction') and n == name for p, _, k, n, _ in removed):
                continue
        if scope == 'page':
            if binding:
                old = path, scope, kind, name, (() if isinstance(binding, tuple) else '')
                used = min(count, removed[old])
                removed[old] -= used
                count -= used
                if not count:
                    continue
            count = _consume_complementary_guards(
                removed, before_meta, after_meta, base_sources, head_sources,
                path, scope, kind, name, binding, count,
            )
            if not count:
                continue
        display_binding = _format_guard_chain(binding) if scope == 'page' and isinstance(binding, tuple) else binding
        entry = ' '.join(dict.fromkeys(filter(None, (kind, name, display_binding))))
        failures.append(f'{path}: {scope}: {count} new {entry}. Check the native placement binding.')
    return failures


def check(change, catalog, discover=(), *, moved=()):
    touched = catalog.native_paths.intersection(change.touched) | set(discover)
    if not touched:
        return []
    paths = set(touched)
    for platform, placement in catalog.placements.items():
        consumers = catalog.consumers(platform)
        if placement in touched:
            paths.update(consumers)
        elif touched & consumers:
            paths.add(placement)
    before = change.repo.blobs(change.base, sorted(paths))
    after = {**before, **change.as_merged(sorted(touched))}
    for path in touched.intersection(moved):
        before[path], after[path] = moved[path]

    def decode(blobs):
        for path, data in blobs.items():
            if data is not None and not isinstance(data, bytes):
                raise ValueError(f'{path}: resolve the merge conflict before checking native hosts')
        return {path: data.decode('utf-8') for path, data in blobs.items() if data is not None}

    return compare(decode(before), decode(after), catalog, set(discover), moved=moved)
