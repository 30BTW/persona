"""Compare actions in native Core shell, message and task hosts.

The placement inventory names migrated action builders. Shell hosts also have
delegated factories. Anonymous controls are counted by surface and kind. Named targets,
IDs and placement keys distinguish substitutions without comparing closure bodies.
compare() takes two path-to-text snapshots. check() reads the relevant Git blobs
for a changed_ratchets.Change, including the result of merging onto the base.
"""
from collections import Counter
from functools import lru_cache
from pathlib import Path
import re

from . import parity, ratchet
from .lexical import closing_tokens, literal


VIEWS = 'apple/Persona/Views/'
ASSISTANT = 'android/feature/assistant/src/main/kotlin/persona/feature/assistant/'
ETS = 'harmony/entry/src/main/ets/'
INDEX = ETS + 'pages/Index.ets'
CHROME = parity.ANDROID_CHAT + 'ChatChrome.kt'
AGENT_MENU = VIEWS + 'Chats/AgentActionMenu.swift'
FACTORY = ETS + 'components/RemovalActions.ets'

SHELL_BUILDERS = {
    VIEWS + 'Chat/ChatView.swift': {
        'moreMenu', 'moreMenuItems', 'legacyMoreMenuItems', 'hostedMenuItems', 'hostedMenuActions', 'sessionTitleControl',
        'pinnedAgentShortcut', 'headerRowOne', 'devChrome', 'sideHeader', 'sideHeaderRows', 'headerBack',
        'headerBackButton', 'sideBarItems', 'infoTitleButton',
    },
    VIEWS + 'Assistant/AssistantTopBar.swift': {
        'body', 'bar', 'drawerRow', 'shellBar', 'shellRow', 'classicBar', 'sidebarFace', 'knowledgeShortcut', 'newChatShortcut',
        'namePill', 'menu', 'menuItems', 'sessionActions',
    },
    AGENT_MENU: {'items', 'AgentActionMenu'},
    VIEWS + 'Assistant/AssistantSidebar.swift': {'unifiedHeader', 'topBar'},
    VIEWS + 'Shell/UnifiedSidebar.swift': {'SidebarUsageStrip', 'UnifiedSidebarColumn'},
    VIEWS + 'Shell/ShellView.swift': set(),
    'apple/Persona/DesignSystem/ShellTabBar.swift': {'ShellSystemTabs'},
    parity.ANDROID_CHAT + 'ChatScreen.kt': {'ChatPageTopBar'},
    CHROME: {'ChatSlimHeader'},
    ASSISTANT + 'AssistantScreen.kt': {'assistantHeaderActions'},
    ASSISTANT + 'SidebarDrawerHeader.kt': {
        'NarrowSidebarHead', 'NarrowSidebarHeaderTrailing', 'WideSidebarHead', 'SidebarDrawerTopBar',
    },
    'android/app/src/main/java/persona/android/ui/Root.kt': {'navigationItems', 'ShellTopNavigationPages'},
    INDEX: {
        'phoneHeader', 'compactPlaces', 'slimSessionHeader', 'quickPaletteButton', 'shellMenu', 'menus', 'personaRail',
        'navigationMenus', 'destinationMenus', 'destinationMenuItems', 'sessionMoreButton', 'placedChatTitleActions',
        'chatActionsMenu', 'collectChatActions', 'placedChatMenuActions', 'pinnedChatActions', 'destinationTitle',
    },
    ETS + 'components/ConversationHeaderShortcuts.ets': {
        'build', 'topicsBadge', 'pinnedConversationActions', 'overflowConversationActions', 'guardConversationLayoutActions',
    },
    ETS + 'components/PhoneSessionHeading.ets': {'build', 'compactTitle'},
    ETS + 'components/SessionReviewMenu.ets': {'TitleSessionActionsMenu'},
    ETS + 'components/ShellHoverDeck.ets': {'build'},
    FACTORY: {'buildWave40ChatActions'},
}
# Use the inventory shipped with the trusted checker, even when checking a different checkout.
INVENTORY = Path(__file__).resolve().parents[3] / ratchet.REGIONS_REL
BUILDERS = ratchet.native_action_builders(ratchet.parse_regions(INVENTORY.read_text(encoding='utf-8')))
for path, scopes in SHELL_BUILDERS.items():
    BUILDERS[path].update(scopes)
PLACEMENTS = {'apple': parity.APPLE_HEADER, 'android': parity.ANDROID_HEADER, 'harmony': parity.HARMONY_CHAT}
PATHS = set(BUILDERS) | set(PLACEMENTS.values())


TOKEN = re.compile(r'//[^\n]*|/\*|(?P<raw>\#+)?(?P<quote>"""|["\'`])|[\w$]+|::|==|!=|=>|\S')
COMMENT = re.compile(r'/\*|\*/')


@lru_cache(maxsize=16)
def literal_pattern(quote, raw, language):
    interpolation = {'swift': '\\' + raw + '(', 'kt': '${', 'ets': '${', 'ts': '${'}[language]
    pattern = re.compile('|'.join([re.escape(quote + raw), re.escape(interpolation), re.escape('\\' + raw) + '.']))
    return pattern, interpolation


def literal_end(text, match, language):
    raw = match['raw'] or ''
    quote = match['quote']
    pattern, interpolation = literal_pattern(quote, raw, language)
    offset = match.end()
    while marker := pattern.search(text, offset):
        if marker[0] == quote + raw:
            return marker.end()
        offset = marker.end()
        if marker[0] == interpolation and (language in ('swift', 'kt') or quote == '`'):
            depth = 1
            for word, offset in tokens(text, language, offset):
                if word in ('(', '{'):
                    depth += 1
                elif word in (')', '}'):
                    depth -= 1
                    if not depth:
                        break
    raise ValueError('unterminated literal')


def tokens(text, language, offset=0):
    """Keep quoted IDs atomic; punctuation in copy, raw strings or comments is never syntax."""
    while match := TOKEN.search(text, offset):
        offset = match.end()
        if match[0].startswith('//'):
            continue
        if match[0] == '/*':
            depth = 1
            while depth:
                marker = COMMENT.search(text, offset)
                if not marker:
                    raise ValueError('unterminated comment')
                depth += 1 if marker[0] == '/*' else -1
                offset = marker.end()
        elif match['quote']:
            offset = literal_end(text, match, language)
            yield text[match.start():offset], offset
        else:
            yield match[0], offset


class Source:
    def __init__(self, text, language):
        self.words = [word for word, _ in tokens(text, language)]
        self.ends = closing_tokens(self.words)
        if 2 * len(self.ends) != sum(word in ('(', ')', '[', ']', '{', '}') for word in self.words):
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


def regions(path, source):
    """Only declarations and actual action slots, never the body of a chat screen."""
    words = source.words
    builders = BUILDERS[path]
    slot_owners = {name.partition('.')[0] for name in builders if '.' in name}
    for index, word in enumerate(words[:-1]):
        previous = words[index - 1] if index else ''
        if word in builders and (previous in ('struct', 'func', 'fun', 'var', 'get') or
                                 path.endswith('.ets') and previous != '.' and words[index + 1] == '('):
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
        if path.endswith('.swift') and (word in ('ToolbarItem', 'ToolbarItemGroup', 'toolbar')
                                        or word == 'pageToolbar' and word in builders):
            start = source.after(index + 1, '(')
            if words[start:start + 1] == ['{']:
                yield index, source.ends[start] + 1, 'pageToolbar' if word == 'pageToolbar' else 'toolbar'
        if not path.endswith('.kt'):
            continue
        if path == CHROME and words[index:index + 4] == ['optional', '=', 'buildMap', '{']:
            yield index + 4, source.ends[index + 3], 'optional'
        app_bar = word in ('TopAppBar', 'CenterAlignedTopAppBar', 'JTopBar', 'ChatTopBar', 'ChatActionsSheet')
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


def control(source, index):
    words = source.words
    start = index + 1
    after = source.after(start, '(')
    fields = source.fields(start) if after != start else {}
    if words[start:start + 2] == ['(', '{']:
        fields.update(source.fields(start + 1))
    name = identity(fields.get('identity') or fields.get('id') or fields.get('value') or [])
    target = fields.get('onClick') or fields.get('action') or []
    if words[index] in ('NavItem', 'JIconButton', 'IconButton', 'onClick') and after != start:
        args = [words[left:right] for left, right in source.arguments(start)]
        if words[index] == 'NavItem':
            name = ''.join(args[0])
        else:
            position = 2 if words[index] == 'JIconButton' else 0
            if len(args) > position and not target:
                target = args[position]
    if words[index] == 'onClick' and words[index - 6:index - 3] == ['.', 'id', '(']:
        name = literal(words[index - 3:index - 2]) or name
    if modifier := fields.get('modifier'):
        if 'testTag' in modifier:
            tag = modifier.index('testTag')
            name = literal(modifier[tag + 2:tag + 3]) or name
    after = source.after(after, '{')
    if words[after:after + 2] == ['label', ':']:
        after = source.after(after + 2, '{')
    while words[after:after + 1] == ['.'] and words[after + 2:after + 3] == ['(']:
        end = source.ends[after + 2]
        if words[after + 1] in ('id', 'accessibilityIdentifier', 'testTag'):
            name = identity(words[after + 3:end]) or name
        if words[after + 1] == 'onClick':
            target = words[after + 3:end]
        after = end + 1
    return after, name or identity(target)


CONTROLS = {
    'Button', 'NavigationLink', 'Tab', 'ShellCircleButton', 'ShellPersonaButton', 'IconButton', 'IconToggleButton',
    'JIconButton', 'JButton', 'TextButton', 'CompactSidebarIconButton', 'DropdownMenuItem', 'JAction', 'NavItem',
    'NavigationBarItem', 'PhoneIconButton', 'MenuItem', 'onClick', 'QuickActionIconButton', 'barButton',
    'messageShortcut', 'secondaryAction', 'taskPlacementButton',
}
FILTERED = {'collectChatActions', 'buildWave40ChatActions'}
COLLECTIONS = FILTERED | {'menus', 'destinationMenuItems', 'pinnedChatActions', 'placedChatMenuActions',
                          'pinnedConversationActions', 'overflowConversationActions', 'guardConversationLayoutActions'}


def actions(path, source, start, end, scope, binding=''):
    words = source.words
    index = start
    while index < end:
        word = words[index]
        if word == '{' and scope in COLLECTIONS:
            fields = source.fields(index)
            if 'action' in fields and fields.keys() & {'identity', 'title', 'value'}:
                name = identity(fields.get('identity', []))
                yield scope, 'action', name or identity(fields['action']), name if scope in FILTERED else ''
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
            if slot in ('.confirmationAction', '.cancellationAction', '.destructiveAction', '.keyboard'):
                index = source.after(body, '{')
                continue
            if word != 'DropdownMenu':
                yield scope, word, slot + identity(fields.get('id', [])), binding
            inner = scope + '/' + word + slot
            if 'content' in fields:
                for first, last in source.arguments(index + 1):
                    if words[first] == 'content':
                        yield from actions(path, source, first + 2, last, inner)
                index = body
                continue
            if words[body:body + 1] == ['{']:
                yield from actions(path, source, body + 1, source.ends[body], inner, binding)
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
                    yield from actions(path, source, body + 1, source.ends[body], scope + '.' + words[after + 2], name)
                    index = source.ends[body] + 1
                    continue
        elif path == AGENT_MENU and word == 'add' and words[index + 2] == '.':
            yield scope, 'add', words[index + 3], binding
        elif word in ('put', 'more') and words[index + 2] in ('HeaderAction', 'ConversationHeaderAction'):
            name = words[index + 4]
            yield scope, word, name, name
            index = source.ends[index + 1] + 1
            continue
        elif word in CONTROLS:
            index, name = control(source, index)
            yield scope, word, name, binding
            continue
        index += 1


def snapshot(files):
    entries = Counter()
    hidden = set()
    offered = set()
    for path in sorted(PATHS.intersection(files), key=lambda path: (path in BUILDERS, path)):
        platform = path.split('/')[0]
        try:
            source = Source(files[path], path.rsplit('.', 1)[1])
            if path not in BUILDERS:
                for name, wire, is_hidden in placements(path, source):
                    if not name or not wire:
                        raise ValueError('missing header ID or binding')
                    if is_hidden:
                        hidden.add((platform, name))
                    else:
                        entries[path, 'default must be hidden', name, wire, ''] += 1
                continue
            covered = 0
            for start, end, scope in regions(path, source):
                if start < covered:
                    continue
                covered = end
                for surface, kind, name, binding in actions(path, source, start, end, scope):
                    offer = ('harmony', 'overflow', binding) if surface in FILTERED else (path, surface, binding)
                    if (platform, binding) in hidden and offer not in offered:
                        offered.add(offer)
                        continue
                    entries[path, surface, kind, name, binding] += 1
        except (IndexError, KeyError, ValueError, StopIteration) as error:
            raise ValueError(f'{path}: cannot verify native host: {error}') from error
    return entries


def compare(base, head):
    added = snapshot(head) - snapshot(base)
    failures = []
    for (path, scope, kind, name, binding), count in sorted(added.items()):
        entry = ' '.join(dict.fromkeys(filter(None, (kind, name, binding))))
        failures.append(f'{path}: {scope}: {count} new {entry}. Check the native placement binding.')
    return failures


def check(change):
    touched = PATHS.intersection(change.touched)
    if not touched:
        return []
    paths = touched | {PLACEMENTS[path.split('/')[0]] for path in touched if path in SHELL_BUILDERS}
    paths.update(path for path in SHELL_BUILDERS if PLACEMENTS[path.split('/')[0]] in touched)
    before = change.repo.blobs(change.base, sorted(paths))
    after = {**before, **change.as_merged(sorted(touched))}

    def decode(blobs):
        for path, data in blobs.items():
            if data is not None and not isinstance(data, bytes):
                raise ValueError(f'{path}: resolve the merge conflict before checking native hosts')
        return {path: data.decode('utf-8') for path, data in blobs.items() if data is not None}

    return compare(decode(before), decode(after))
