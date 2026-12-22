"""Check ArkUI ownership and compare component mounts with the branch point.

Use the native slot inventory and its ArkTS lexer. The Git parent supplies existing
mounts, so there is no second list of feature exceptions to maintain.
"""
import argparse
from collections import Counter
from pathlib import Path
import posixpath
import sys
from typing import NamedTuple

ROOT = Path(__file__).resolve().parents[2]
ETS = 'harmony/entry/src/main/ets/'
sys.path.insert(0, str(ROOT / 'scripts/ci'))
from changed_ratchets import CheckError, Repository
from ui_governance import native_host_guard as native, slots

CATALOG = slots.local()
SURFACES = {'navigation', 'conversation-row', 'conversation-header', 'hover-deck', 'message-actions', 'conversation-tools'}
HOSTS = {path.removeprefix(ETS).removesuffix('.ets') for (path, _), roles in CATALOG.locations.items()
         if path.startswith(ETS) and any(surface in SURFACES for _, surface, _, _ in roles)}
# Composition and controller files with no independent action slots of their own.
HOSTS.update({'pages/IndexRouteHelpers', 'components/ShellOverlayHost', 'components/ConversationControllers',
              'components/ConversationVoiceHost', 'components/ConversationFallbackSlot', 'components/AssistantWelcome',
              'components/ShellNeedsYou', 'components/ConversationArchivedBanner', 'components/ConversationAsideProvenanceBanner',
              'components/ConversationDesktopWaitCard', 'components/ConversationSpaceCategoriesStrip'})

# Fragments are private leaves of Index, not hosts. The value is the original
# Index builder; an import alone, or a call in a different builder, is not a mount.
INDEX = 'pages/Index.ets'
NAV = 'components/ShellNavigationHost'
BANNER = 'components/ShellBannerOverlayHost'
SHEETS = 'components/ShellTransientSheets'
PHONE = 'models/ShellPhoneNavigation'
WORKSTATION = 'models/ShellWorkstation'
MODELS = {PHONE: 'ShellPhoneNavigation', WORKSTATION: 'ShellWorkstation',
          'models/ShellNavigationCommands': 'executeShellQuickCommand'}
FRAGMENTS = {
    **{model: {} for model in MODELS},
    NAV: {'ShellNavigationHost': 'primaryContent', 'ShellPhonePlaces': 'themedPhonePlaces',
          'ShellPeerTitle': 'peerTitle', 'ShellPeerSegment': 'compactPlaces',
          'ShellDrawerLabel': 'spaceRowLabel', 'ShellAssistantLabel': 'assistantHeading',
          'ShellTopScrim': 'phoneTopScrollScrim', 'ShellDrawerBackdrop': 'build'},
    BANNER: {'ShellBannerOverlayHost': 'build'}, SHEETS: {'ShellTransientSheets': 'build'},
}
HELPERS = {BANNER: {'activeVoiceTarget', 'isViewingActiveVoiceChat', 'toastBottomOffset',
                    'confirmStopWorkspaceRecording', 'sendClipboardOffer', 'insertClipboardOffer'},
           SHEETS: {'ShellSheetState'}}
# Typed inputs introduced by the split (not a license to import other symbols
# from these modules). Every other dependency must come from the Git owner.
INPUTS = {NAV: {(PHONE, MODELS[PHONE])}, BANNER: {(WORKSTATION, MODELS[WORKSTATION])}}
ARKUI = 'package:@kit.ArkUI'
TYPE_INPUTS = {owner: {(ARKUI, 'UIContext')} for owner in (BANNER, PHONE, WORKSTATION)}

# These calls render Index-owned controls without importing them. Keep the two
# branches of compactPlaces and the two distinct agentsList owners explicit.
SLOT_CALLS = {
    NAV: {'railShell': ('personaButton', 'agentsButton', 'expandButton', 'palette', 'agentsList'),
          'build': ('projectRoot', 'agentsList'), 'personaRail': ('railEntries',),
          'personaList': ('connectionState', 'mainEntry', 'sidebarChats', 'widePlaces'),
          'ShellPeerTitle.build': ('shellMenu',), 'ShellPhonePlaces.build': ('compactPlaces', 'compactPlaces'),
          'ShellPeerSegment.build': ('persona', 'agents')},
    BANNER: {'build': ('demo', 'activeRecording')},
    SHEETS: {'autoChatsSheetContent': ('autoChats',), 'TransientSheetTheme.build': ('content',)},
}

CONVERSATION = 'components/Conversation.ets'
FRAGMENT_NAME = 'ConversationTranscriptList'
FRAGMENT = 'components/' + FRAGMENT_NAME
TRANSCRIPT = FRAGMENT + '.ets'
# The fragment inherits shell restrictions and budgets, never host import privileges.
TRACKED = HOSTS | {FRAGMENT}
WIRING = Counter({('import declaration', FRAGMENT, 'named'): 1, ('import', FRAGMENT, FRAGMENT_NAME): 1,
                  ('readingPane', FRAGMENT, FRAGMENT_NAME): 1})

# Mixed files also export ordinary controls and helpers. A named import of these
# never grants access to the menu builders or the sidebar itself.
SHARED = {
    'components/RemovalActions': {'canDeleteConversationRecord', 'confirmAndDeleteAssistantConversation',
                                   'MachineRemoveSection', 'LookSheetScope'},
    'components/SidebarConversationGroups': {'sidebarGroupColor'},
    'components/WorkspacePlacementTabs': {'WorkspacePlacementTabs'},
}


class Binding(NamedTuple):
    name: str
    type_only: bool = False


def imports(source):
    """Yield declaration spans and original/local names, including re-exports."""
    w = source.words
    for i, token in enumerate(w[:-1]):
        if token not in ('import', 'export', 'require') or (i and w[i - 1] == '.'):
            continue
        j = i + 1
        names = {}
        if w[j] == '(':
            if w[j + 2:j + 3] != [')'] or not native.literal(w[j + 1:j + 2]) or '${' in w[j + 1]:
                yield '<computed module>', {}, i, j + 1
                continue
            j += 1
        elif w[j][0] not in "'\"`":
            j += w[j] == 'type'
            if token == 'import' and w[j] not in ('{', '*'):
                names[w[j]] = Binding('default')
                j += 1
                j += w[j] == ','
            if w[j] == '{':
                for a, b in source.arguments(j):
                    inline_type = w[a] == 'type' and a + 1 < b and w[a + 1] != 'as'
                    names[w[b - 1]] = Binding(w[a + 1] if inline_type else w[a], inline_type)
                j = source.ends[j] + 1
            elif w[j] == '*':
                if w[j + 1:j + 2] == ['as'] and j + 2 < len(w):
                    names[w[j + 2]] = Binding('*')
                    j += 3
                else:
                    names['*'] = Binding('*')
                    j += 1
            if w[j:j + 1] != ['from']:
                continue
            j += 1
        target = native.literal(w[j:j + 1])
        if target:
            yield target, names, i, j + 1


def dependencies(path, source):
    for specifier, names, start, end in imports(source):
        if specifier.startswith('.'):
            target = posixpath.normpath(posixpath.join(posixpath.dirname(path), specifier))
            target = target.removesuffix('.ets').removesuffix('.ts')
        else:
            target = 'package:' + specifier
        yield target, names, source.words[start:end]


def named_import(declaration, bindings):
    return (declaration[:2] == ['import', '{'] and bindings and
            all(not binding.type_only for binding in bindings.values()))


def violations(path, source, new_component):
    owner = path.rsplit('.', 1)[0]
    for target, bindings, declaration in dependencies(path, source):
        names = {binding.name for binding in bindings.values()}
        if target == 'package:<computed module>':
            yield f'{path}: cannot verify ownership of a computed module import'
        elif '\\' in target:
            yield f'{path}: cannot verify ownership of an escaped module specifier'
        elif owner in MODELS and (target in HOSTS or target.startswith(('components/', 'pages/'))):
            yield f'{path}: non-UI fragment cannot import {target}'
        elif owner in MODELS and target == ARKUI and (
                declaration[:2] != ['import', 'type'] and (not bindings or any(not b.type_only for b in bindings.values()))):
            yield f'{path}: non-UI fragment cannot import runtime symbols from {target}'
        elif target in FRAGMENTS:
            allowed = ({MODELS[target]} if target in MODELS else FRAGMENTS[target].keys() | HELPERS.get(target, set()))
            if path != INDEX:
                allowed = {name for provider, name in INPUTS.get(owner, set()) if provider == target}
            if not named_import(declaration, bindings) or not names <= allowed:
                yield f'{path}: {target} is a private Index fragment; use only its named inputs'
        elif target in HOSTS and (owner in FRAGMENTS or new_component) and owner != FRAGMENT:
            yield f'{path}: components cannot acquire a shell host dependency on {target}'
        elif target == FRAGMENT and (path != CONVERSATION or declaration[:-1] != [
                'import', '{', FRAGMENT_NAME, '}', 'from'] or native.literal(declaration[-1:]) != './' + FRAGMENT_NAME):
            yield f'{path}: only Conversation may directly import the named ConversationTranscriptList fragment'
        elif owner.startswith('core/') and target.startswith(('components/', 'pages/', 'modules/', 'features/')):
            yield f'{path}: Core cannot import UI from {target}'
        elif owner not in HOSTS and target in HOSTS:
            if owner == FRAGMENT or not names or not names <= SHARED.get(target, set()):
                yield f'{path}: {target} is a shell implementation. Use a Core contract or a callback.'
        elif (owner in TRACKED or owner in FRAGMENTS) and target not in HOSTS and target.startswith(('pages/', 'features/', 'modules/')):
            yield f'{path}: route {target} through Core instead of importing a feature into the shell'
        elif (owner in TRACKED or owner in FRAGMENTS) and target in ('core/ConversationPlacements', 'core/SecondaryPlacements', 'core/UIPlacementProjection'):
            if not names or names & {'conversationHeaderLayout', 'conversationActionLayout',
                                                  'secondaryPlacementLayout', 'projectUIPlacements', 'nativePlacementActions'}:
                yield f'{path}: use ShellHosts for the owner and window placement projection'


def builder_regions(path, source):
    """Real ArkUI declarations, not calls to a builder or methods with the same spelling."""
    w = source.words
    owner = Path(path).stem
    for i, word in enumerate(w[:-2]):
        if word != 'struct' or w[i + 2] != '{':
            continue
        for j in source.direct(i + 2):
            if w[j + 1:j + 2] != ['(']:
                continue
            decorator = j - 1
            if w[decorator] in ('private', 'public', 'protected'):
                decorator -= 1
            if w[j] != 'build' and not (w[decorator - 1] == '@' and w[decorator] in ('Builder', 'LocalBuilder')):
                continue
            body = source.body(j)
            if body is not None:
                scope = w[j] if w[i + 1] == owner else f'{w[i + 1]}.{w[j]}'
                yield body + 1, source.ends[body], scope


def component_imports(path, source):
    for target, names, declaration in dependencies(path, source):
        if target.startswith(('components/', 'pages/')):
            kind = declaration[0] + (' type' if declaration[1] == 'type' else '')
            yield kind, target, names


def import_budget(kind, target, names):
    yield kind + ' declaration', target, 'named' if names else '*'
    for binding in names.values():
        yield kind + (' type' if binding.type_only else ''), target, binding.name


def component_calls(path, source, declarations):
    """Only value imports introduce local component bindings, never re-exports or type imports."""
    providers = {local: (target, binding.name) for kind, target, names in declarations if kind == 'import'
                 for local, binding in names.items() if not binding.type_only}
    split_host = path in (CONVERSATION, TRANSCRIPT)
    scopes = CATALOG.builders.get(ETS + path, set())
    regions = list(builder_regions(path, source) if split_host else native.regions(ETS + path, source, scopes))
    words = source.words
    for i, name in enumerate(words[:-1]):
        if name in providers and words[i + 1] == '(' and words[i - 1] not in ('.', 'new'):
            target, original = providers[name]
            scope = next((s for a, b, s in regions if a <= i < b), 'shell')
            yield i, ('shell' if target in HOSTS and not split_host else scope), target, original


def mounts(path, source):
    """Count calls by provider and slot, separately from declaration and symbol budgets."""
    declarations = list(component_imports(path, source))
    for kind, target, names in declarations:
        if path == INDEX and target in FRAGMENTS:
            continue  # Checked by fragment_wiring.
        if path in (CONVERSATION, TRANSCRIPT):
            yield from import_budget(kind, target, names)
        else:
            yield 'import', target, 'named' if names else '*'
    for _, scope, target, name in component_calls(path, source, declarations):
        if path != INDEX or name not in FRAGMENTS.get(target, {}):
            yield scope, target, name


def split_baselines(source):
    """Partition the original host's inventory without taking any credit from the new files."""
    host, fragment = Counter(), Counter()
    declarations = list(component_imports(CONVERSATION, source))
    excluded = {i for _, _, start, end in imports(source) for i in range(start, end)}
    moved = set()
    overlay = ('readingContent', 'components/ChatEdgeScrubOverlay', 'ChatEdgeScrubOverlay')
    for i, scope, target, name in component_calls(CONVERSATION, source, declarations):
        key = scope, target, name
        if key == overlay or (scope == 'transcriptList' and target not in HOSTS):
            fragment[key] += 1
            excluded.add(i)
            moved.add(source.words[i])
        elif key == ('transcriptList', 'components/AssistantWelcome', 'AssistantWelcome'):
            host['transcriptWelcomeSlot', target, name] += 1
        else:
            host[key] += 1

    # Declarations and moved calls are not uses in the host. A remaining call or
    # value reference keeps its binding, including aliases passed as callbacks.
    remaining = {word for i, word in enumerate(source.words) if i not in excluded}
    for kind, target, names in declarations:
        child = {local: binding for local, binding in names.items()
                 if kind == 'import' and not binding.type_only and local in moved}
        if child:
            # One original declaration may supply both files, but never two declarations in either.
            fragment.update(import_budget(kind, target, child))
            names = {local: binding for local, binding in names.items() if local not in child or local in remaining}
            if not names:
                continue
        host.update(import_budget(kind, target, names))
    return {CONVERSATION: host + WIRING, TRANSCRIPT: fragment}


def transcript_controls(source):
    # No action budget migrates with the mounts. Check even an unchanged child:
    # a shallow checkout must not grandfather a button (including dismiss-only).
    w = source.words
    for i, word in enumerate(w[:-1]):
        if (w[i + 1] in ('(', '{') and (word in native.CONTROLS or native.extra_control(word))
                and not native.in_type_position(w, i) and native.control(source, i, strict=True)[1] is None):
            yield f'{TRANSCRIPT}: keep {word} in Conversation'
    for _, kind, name, _ in native.page_actions(source, set(), strict=True):
        yield f'{TRANSCRIPT}: keep page action {kind} {name} in Conversation'
    for kind, name in native.display_edges(source):
        yield f'{TRANSCRIPT}: keep shell display rule {kind} {name} in Conversation'
    for _, kind, name, _ in native.actions(ETS + TRANSCRIPT, source, 0, len(w), 'fragment', strict=True):
        yield f'{TRANSCRIPT}: keep shell action {kind} {name} in Conversation'


def fragment_dependencies(path, source):
    for target, bindings, declaration in dependencies(path, source):
        if declaration[:2] == ['import', '{'] and bindings:
            for type_only in (False, True):
                names = {local: b.name for local, b in bindings.items() if b.type_only == type_only}
                if names:
                    yield target, names, 'type' if type_only else 'import'
        else:
            form = 'type' if declaration[:3] == ['import', 'type', '{'] else 'unsupported'
            yield target, {local: binding.name for local, binding in bindings.items()}, form


def direct_calls(source, local):
    w = source.words
    return [i for i, word in enumerate(w[:-1]) if word == local and w[i + 1] == '(' and w[i - 1] not in ('.', 'new')]


def fragment_wiring(source, files):
    deps = list(fragment_dependencies(INDEX, source))
    regions = list(builder_regions(INDEX, source))
    w = source.words
    for target, components in FRAGMENTS.items():
        if target + '.ets' not in files:
            yield f'{INDEX}: missing fragment file {target}.ets'
        imports = [names for provider, names, _ in deps if provider == target]
        if len(imports) != 1:
            yield f'{INDEX}: expected one named import from {target}'
        for names in imports:
            for local, original in names.items():
                if original in HELPERS.get(target, set()) and original != 'ShellSheetState':
                    # Only direct calls, not a second callable exported via an alias.
                    sites = direct_calls(source, local)
                    # A matching property key (toastBottomOffset: ...) is not a use.
                    uses = sum(word == local and w[i + 1:i + 2] != [':'] for i, word in enumerate(w))
                    if len(sites) > 1 or uses != 1 + len(sites):
                        yield f'{INDEX}: {target}.{original} may only be called directly once'
        for name, builder in components.items():
            locals_ = [local for names in imports for local, original in names.items() if original == name]
            sites = direct_calls(source, locals_[0]) if len(locals_) == 1 else []
            # An imported component is used directly, once. Do not let a second
            # mount escape the counter through an assignment or a builder alias.
            if (len(locals_) != 1 or w.count(locals_[0]) != 2 or len(sites) != 1 or
                    not any(a <= sites[0] < b and method == builder
                            for a, b, method in regions)):
                yield f'{INDEX}: mount {target}.{name} exactly once in Index.{builder}'


def fragment_slots(path, source):
    """Require exact declarations and direct calls, including private nested sheet content."""
    contract = SLOT_CALLS[path.removesuffix('.ets')]
    expected = Counter((scope, slot) for scope, slots in contract.items() for slot in slots)
    fields = {(scope.rpartition('.')[0] or Path(path).stem, slot) for scope, slot in expected}
    regions = list(builder_regions(path, source))
    declarations, calls = Counter(), Counter()
    w = source.words
    for i, word in enumerate(w[:-2]):
        if word == 'struct' and w[i + 2] == '{':
            for j in source.direct(i + 2):
                if w[j:j + 2] == ['@', 'BuilderParam']:
                    declarations[w[i + 1], w[j + 2]] += 1
    for owner, slot in fields | declarations.keys():
        if declarations[owner, slot] != int((owner, slot) in fields):
            yield f'{path}: unexpected or missing @BuilderParam {owner}.{slot}'
    slots = {slot for _, slot in fields}
    for i, word in enumerate(w):
        if word in slots and w[i - 2:i] == ['this', '.']:
            if w[i + 1:i + 3] != ['(', ')']:
                yield f'{path}: invoke builder slot {word} directly'
            scope = next((s for a, b, s in regions if a <= i < b), '<outside builder>')
            calls[scope, word] += 1
    for key in expected.keys() | calls.keys():
        if calls[key] != expected[key]:
            scope, slot = key
            yield f'{path}: builder slot {slot} in {scope}: expected {expected[key]} calls, got {calls[key]}'


def imported_names(path, source, *, runtime_only=False):
    return Counter((target, name) for target, names, form in fragment_dependencies(path, source)
                   if not runtime_only or form == 'import' for name in names.values())


def mount_bindings(path, source):
    return {local: (target, name) for target, names, form in fragment_dependencies(path, source)
            if form == 'import' and (target.startswith(('components/', 'pages/')) or target == ARKUI)
            for local, name in names.items()}


def arkui_type_reference(source, i):
    w = source.words
    if not native.in_type_position(w, i):
        return False
    if w[i - 1] != ':':
        return True
    # A colon also introduces an object value or a ternary branch. Accept
    # annotations on variables, return types, parameters and declared fields only.
    if w[i - 3] in ('let', 'const', 'var'):
        return True
    if w[i - 2] == ')':
        # Only a return-type annotation follows a function/method parameter list,
        # never a call inside a ternary branch (`flag ? fallback() : Control`).
        open_paren = next((a for a, b in source.ends.items() if b == i - 2), None)
        if open_paren is None:
            return False
        j = i + 1
        while j < len(w) and (w[j] in ('|', '&', '.', '<', '>', '[', ']', ',') or (
                j > i + 1 and w[j - 1] in ('|', '&', '.', '<', ',') and w[j][0].isalnum())):
            j += 1
        if w[j:j + 1] == ['=>']:
            return open_paren == 0 or w[open_paren - 1] in ('=', '(', ',', ':', '?', 'return', '=>', 'async', '{', ';')
        if w[j:j + 1] == ['{']:
            if open_paren >= 1 and w[open_paren - 1] == 'function':
                return True
            if open_paren >= 2 and w[open_paren - 2] == 'function':
                return True
            enclosing = max((a for a, b in source.ends.items() if a < open_paren < b), default=None)
            if enclosing is not None and w[enclosing] == '{' and (open_paren - 1) in source.direct(enclosing) and w[open_paren - 2] not in ('?', '=', ':'):
                k = enclosing - 1
                while k >= 0 and w[k] not in (';', '{', '}', '(', ')'):
                    if w[k] in ('struct', 'class', 'interface'):
                        return True
                    k -= 1
            return False
        return False
    parent = max((a for a, b in source.ends.items() if a < i < b), default=None)
    if parent is None:
        return False
    if w[parent] == '(':
        return w[i - 3] in ('(', ',')
    return w[parent] == '{' and w[parent - 2] in ('struct', 'class', 'interface')


def indirect_mounts(path, source):
    providers = mount_bindings(path, source)
    w = source.words
    declarations = {i for _, _, start, end in imports(source) for i in range(start, end)}
    for i, word in enumerate(w):
        if word not in providers or i in declarations:
            continue
        if w[i + 1:i + 2] == ['('] and w[i - 1] not in ('.', 'new'):
            continue
        target, name = providers[word]
        if target == ARKUI:
            if arkui_type_reference(source, i):
                continue
            # Metrics and segment items are data inputs, not callable controls.
            if name in ('ColorMetrics', 'LengthMetrics') and w[i + 1:i + 2] == ['.']:
                continue
            if name == 'SegmentButtonV2Items' and w[i - 1] == 'new':
                continue
        yield f'{path}: use imported {target}.{name} directly; indirect mounts cannot be verified'


def model_ui(path, source):
    # Even a shallow checkout must reject native controls and local components
    # with no import or click handler. Constructors and scalar conversions are not mounts.
    w = source.words
    for i, word in enumerate(w[:-1]):
        if word == 'struct' or (word == '@' and w[i + 1] in ('Builder', 'LocalBuilder', 'BuilderParam', 'Component', 'ComponentV2')):
            yield f'{path}: non-UI fragment cannot declare ArkUI content'
        if (word[0].isupper() and w[i + 1] == '(' and w[i - 1] not in ('.', 'new')
                and word not in ('Number', 'String', 'Boolean') and not native.in_type_position(w, i)):
            yield f'{path}: non-UI fragment cannot mount {word}'


def extracted_edges(path, source, *, landed=False):
    """Keep the original builder as the accounting unit even if its body became build()."""
    fragment = path.removesuffix('.ets')
    scopes = []
    for a, b, scope in builder_regions(path, source):
        if not landed and fragment in FRAGMENTS:
            owner, _, method = scope.rpartition('.')
            scope = FRAGMENTS[fragment].get(owner or Path(path).stem, method) if method == 'build' else method
        scopes.append((a, b, scope))
    providers = mount_bindings(path, source)
    # Include free helpers and local structs: moving a new menu outside build()
    # must not take it outside the action guard.
    end = 0
    w = source.words
    for a, b, scope in scopes + [(len(w), len(w), '')]:
        for start, stop, label in ((end, a, '<outside builder>'), (a, b, scope)):
            for i in range(start, stop):
                if w[i] in providers and w[i + 1:i + 2] == ['('] and w[i - 1] not in ('.', 'new'):
                    yield 'mount', label, *providers[w[i]]
            for _, kind, name, binding in native.actions(native.INDEX, source, start, stop, label, strict=True):
                yield 'action', label, kind, name, binding
        end = b


def check_fragments(files, before):
    paths = [p + '.ets' for p in FRAGMENTS if p + '.ets' in files]
    if not paths:
        return
    old_index, index = (native.Source(tree.get(INDEX, ''), 'ets') for tree in (before, files))
    # A first extraction can spend only what Index actually gave up, and the
    # fragments cannot spend the same import/mount twice. Once landed, each
    # fragment ratchets against its own blob, not a replenishable Index budget.
    inherited = imported_names(INDEX, old_index)
    inherited_runtime = imported_names(INDEX, old_index, runtime_only=True)
    ui_imports = inherited - imported_names(INDEX, index)
    transferred = Counter(extracted_edges(INDEX, old_index)) - Counter(extracted_edges(INDEX, index))
    for path in paths:
        fragment = path.removesuffix('.ets')
        source = native.Source(files[path], 'ets')
        previous = native.Source(before[path], 'ets') if path in before else None
        if previous is not None:
            allowed = imported_names(path, previous)
            runtime = imported_names(path, previous, runtime_only=True)
        else:
            inputs = Counter(INPUTS.get(fragment, set()))
            allowed = inherited + inputs + Counter(TYPE_INPUTS.get(fragment, set()))
            runtime = inherited_runtime + inputs
        if fragment in MODELS:
            yield from model_ui(path, source)
        else:
            yield from fragment_slots(path, source)
        yield from indirect_mounts(path, source)
        exported = {source.words[i + 2] for i, w in enumerate(source.words[:-2])
                    if w == 'export' and source.words[i + 1] == 'struct'}
        if exported != FRAGMENTS[fragment].keys():
            yield f'{path}: unexpected or missing exported fragments: {sorted(exported ^ FRAGMENTS[fragment].keys())}'
        for target, names, form in fragment_dependencies(path, source):
            if form not in ('import', 'type') or not names or 'default' in names.values():
                yield f'{path}: only explicit named imports are allowed from {target}'
        current = imported_names(path, source)
        excess = (current - allowed) | (imported_names(path, source, runtime_only=True) - runtime)
        for target, name in excess:
            yield f'{path}: new import {target}.{name} outside the original owner'
        if not previous:
            for key, count in current.items():
                if key[0].startswith(('components/', 'pages/')):
                    ui_imports[key] -= count
                    if ui_imports[key] < 0:
                        yield f'{path}: UI import {key[0]}.{key[1]} was not transferred from Index'
        if fragment in MODELS:
            budget = Counter()  # Neither the split nor an existing blob can fund UI here.
        else:
            budget = Counter(extracted_edges(path, previous, landed=True)) if previous else transferred
        for edge, count in Counter(extracted_edges(path, source, landed=previous is not None)).items():
            budget[edge] -= count
            if budget[edge] < 0:
                yield f'{path}: new {" ".join(edge)} outside the original owner'
        # The page owns interactive controls. Inspect even unregistered helpers
        # and controls nested inside another control's closure.
        for _, kind, name, _ in native.page_actions(source, set(), strict=True):
            yield f'{path}: fragment cannot publish {kind} {name}'
        for kind, name in native.display_edges(source):
            yield f'{path}: fragment cannot publish display edge {kind} {name}'
        for i, word in enumerate(source.words[:-1]):
            if word in FRAGMENTS[fragment] and source.words[i - 1] != 'struct':
                yield f'{path}: only Index can mount {word}'
            if (word.startswith('on') and source.words[i + 1] == '(' and source.words[i - 1] == '.'
                    and source.words[i - 2] != 'this'):
                yield f'{path}: fragment cannot install an event handler {word}'


def check(files, before):
    if INDEX in before and INDEX not in files:
        yield f'{INDEX}: missing fragment owner'
    yield from check_fragments(files, before)
    split = TRANSCRIPT in files and TRANSCRIPT not in before
    baselines = {}
    if split:
        if CONVERSATION not in before:
            yield f'{TRANSCRIPT}: missing original Conversation for split comparison'
        old = native.Source(before.get(CONVERSATION, ''), 'ets')
        baselines = split_baselines(old)
    if TRANSCRIPT in files and CONVERSATION not in files:
        yield f'{TRANSCRIPT}: missing Conversation host'
    if TRANSCRIPT in before and TRANSCRIPT not in files:
        yield f'{TRANSCRIPT}: missing governed fragment'
    for path, text in files.items():
        source = native.Source(text, path.rsplit('.', 1)[1])
        yield from violations(path, source, path.startswith('components/') and path not in before)
        if path == INDEX:
            yield from fragment_wiring(source, files)
        if path == TRANSCRIPT:
            yield from transcript_controls(source)
        if path.removesuffix('.ets') not in TRACKED:
            continue
        current = Counter(mounts(path, source))
        if path == CONVERSATION:
            wiring = Counter({key: count for key, count in current.items() if key[1] == FRAGMENT})
            if wiring != (WIRING if TRANSCRIPT in files else Counter()):
                yield f'{path}: expected one direct ConversationTranscriptList import and one mount in readingPane with its fragment'
            if TRANSCRIPT in files:
                for start, end, scope in builder_regions(path, source):
                    if scope == 'readingPane':
                        for _, kind, name, _ in native.actions(ETS + path, source, start, end, scope, strict=True):
                            yield f'{path}: readingPane wires the fragment, not a shell action {kind} {name}'
        if path not in baselines and text == before.get(path):
            continue
        if path in baselines:
            expected = baselines[path]
            for scope, target, name in expected - current:
                yield f'{path}: split loses {target}.{name} in {scope}'
        else:
            expected = Counter(mounts(path, native.Source(before.get(path, ''), 'ets')))
        if path == INDEX:
            for target in HELPERS:
                if target + '.ets' not in before:
                    # Wiring enforces the exact builder independently. Helpers
                    # can add at most one direct call each in the initial split.
                    for name in HELPERS[target] - {'ShellSheetState'}:
                        scope = 'activeRecordingWorkspaceBanner' if name == 'confirmStopWorkspaceRecording' else 'shell'
                        expected[scope, target, name] = 1
        for scope, target, name in current - expected:
            yield f'{path}: new {target}.{name} in {scope}. Supply shell entries through Core.'
        full = ETS + path
        yield from native.compare({full: before.get(path, '')}, {full: text}, CATALOG,
                                  moved=(full,) if split and path == CONVERSATION else ())


def comparison_base(repo, base):
    # A depth-one checkout can have origin/main but no reachable common ancestor.
    try:
        return repo.merge_base(base or 'origin/main', 'HEAD')
    except CheckError:
        if base or repo.run(['rev-parse', '--is-shallow-repository']).strip() != b'true':
            raise
        print('Shallow checkout: checking imports and local mounts against HEAD', file=sys.stderr)
        return 'HEAD'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base', help='Compare mounts from the merge base with this ref (default origin/main)')
    args = parser.parse_args()
    repo = Repository(ROOT)
    base = comparison_base(repo, args.base)
    parent = repo.blobs(base, [ETS + name + '.ets' for name in TRACKED | FRAGMENTS.keys()])
    before = {path.removeprefix(ETS): data.decode() for path, data in parent.items()}
    # Existing ordinary components may still import the named SHARED helpers.
    for path in repo.tree_entries(base, ETS + 'components/'):
        before.setdefault(path.removeprefix(ETS), '')
    root = ROOT / ETS
    files = {path.relative_to(root).as_posix(): path.read_text(encoding='utf-8')
             for path in root.rglob('*') if path.suffix in ('.ets', '.ts')}
    failures = list(check(files, before))
    for error in failures:
        print(error, file=sys.stderr)
    print(f'ArkUI shell boundaries: {len(files)} files, {len(failures)} violations')
    return int(bool(failures))


if __name__ == '__main__':
    sys.exit(main())
