"""PersonaMacLoom screen controls and their bindings, independent of layout and copy."""

from .discovery import atomic
from .lexical import literal


CONTROLS = {'Button', 'Menu', 'MenuItem', 'Toggle', 'Switch', 'Segments', 'Picker',
            'SwitchRow', 'PermissionRow', 'NavItem', 'onTap', 'onChange'}


def dispatch(source, body):
    """Loom uses emit(event, ...) and app operations. The first argument can be a route."""
    w = source.words
    for i in range(body + 1, source.ends[body]):
        if w[i + 1] != '(' or not (w[i] == 'emit' or w[i - 2:i] == ['app', '.']):
            continue
        arg = literal(w[i + 2:i + 3]) or ''
        yield arg if w[i] == 'emit' else w[i] + (arg if w[i].startswith('open') else '')


def actions(source):
    w = source.words
    for i, kind in enumerate(w[:-1]):
        if kind not in CONTROLS or w[i + 1] not in ('(', '{') or w[i - 1] in ('component', 'func', 'on'):
            continue
        body = source.after(i + 1, '(')
        fields = source.fields(i + 1) if body != i + 1 else {}
        name = next((''.join(fields[k]) for k in ('name', 'route', 'kind', 'isOn', 'binding', 'value', 'action')
                     if k in fields), '')
        if kind in ('Button', 'MenuItem', 'onTap', 'onChange') and w[body:body + 1] == ['{']:
            # A custom button's first block draws the label. Its onTap is inspected separately.
            if w[source.ends[body] + 1:source.ends[body] + 3] == ['.', 'onTap']:
                continue
            name = ' '.join(dispatch(source, body)) or name
            if atomic(name):
                continue
        yield kind, name
