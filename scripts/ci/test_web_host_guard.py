"""Conversation header entry ratchet, including the lazy mount from #31234."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import changed_ratchets
from ui_governance import web_host_guard as guard


ROOT = Path(__file__).resolve().parents[2]
CHAT = "web/src/views/chat/"
HOST = CHAT + "ChatView.tsx"
ANCHOR = '<ChatHeaderActions actions={toolbar} />'
CHILD = CHAT + "Shell.tsx"
TYPESCRIPT = ROOT / "web/node_modules/typescript/lib/typescript.js"


def header(slot="", declarations="", imports=""):
    return f'''{imports}
        function Header() {{
          {declarations}
          return <header><div>{ANCHOR}{slot}</div>
            {{menu.anchor && <Menu anchor={{menu.anchor}} items={{items}} />}}
          </header>;
        }}'''


class CounterTests(unittest.TestCase):
    def test_tightening_cannot_pay_for_an_extra_copy_or_a_promotion(self):
        shown = guard.Entry("toolbar", "Foo", False, HOST, 3)
        gated = guard.Entry("toolbar", "Foo", True, HOST, 90)
        self.assertFalse(guard.violations([shown], [gated]))
        self.assertEqual(len(guard.violations([shown], [gated, gated])), 1)
        self.assertEqual(len(guard.violations([shown, gated], [shown, shown])), 1)


@unittest.skipUnless(TYPESCRIPT.is_file(), "requires npm ci in web (the scripts-only lane has no Web install)")
class WebHostTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.parse = staticmethod(cls.enterClassContext(guard.parser()))

    def check(self, before, after, *expected):
        candidate = {**before, **after}
        failures = guard.violations(guard.snapshot(lambda paths: before, self.parse),
                                    guard.snapshot(lambda paths: candidate, self.parse))
        self.assertEqual(len(failures), len(expected), failures)
        for name in expected:
            self.assertIn(name, "\n".join(failures))

    def test_replay_lazy_sibling_on_real_header_even_without_a_button(self):
        source = (ROOT / HOST).read_text(encoding="utf-8")
        self.assertEqual(source.count(ANCHOR), 1)
        mount = '<Suspense fallback={null}><ChatWidthToggle /></Suspense>'
        lazy = 'const ChatWidthToggle = lazy(() => import("./ChatWidthToggle").then((m) => ({ default: m.ChatWidthToggle })));'
        self.check({HOST: source}, {
            HOST: lazy + "\n" + source.replace(ANCHOR, ANCHOR + mount),
            CHAT + "ChatWidthToggle.tsx": 'export function ChatWidthToggle() { return <span />; }',
        }, "ChatWidthToggle")

    def test_fragments_conditions_and_duplicate_mounts(self):
        before = {HOST: header('<FooToggle />')}
        self.check(before, {HOST: header('''<React.Fragment><FooToggle />
          {ok && <React.Suspense fallback={null}>{flag ? <FooToggle /> : <Other />}</React.Suspense>}
        </React.Fragment>''')}, "FooToggle", "Other")
        self.check(before, {HOST: header('<Replacement />')}, "Replacement")
        self.check({HOST: header('<IconButton icon="first" />')},
                   {HOST: header('<IconButton icon="second" />')}, "second")
        self.check({HOST: header('<MenuItem key="copy" />')},
                   {HOST: header('<MenuItem key="move" />')}, "move")

    def test_only_child_changes_through_lazy_alias_and_barrel(self):
        before = {
            HOST: header('<Suspense><Tools /></Suspense>', imports='''
                const Tools = React.lazy(() => import("./tools").then(mod => ({default: mod.Panel})));'''),
            CHAT + "tools/index.ts": 'export { Shell as Panel } from "../Shell";',
            CHILD: 'export const Shell = () => <span />;',
        }
        self.check(before, {CHILD: '''export const Shell = () => <><IconButton icon="pin" />
            <div onClick={openPanel} /></>;'''}, "IconButton", "openPanel")

    def test_nested_reexport_and_reachable_component_only(self):
        before = {
            HOST: header('<Tools />', imports='import Tools from "./tools";'),
            CHAT + 'tools.ts': 'export {default} from "./Shell";',
            CHILD: '''import {Leaf} from "./parts";
                const Shell = () => <Leaf />; export default React.memo(Shell);''',
            CHAT + 'parts.ts': 'export * from "./Leaf";',
            CHAT + 'Leaf.tsx': 'export function Leaf() { return null; }',
        }
        self.check(before, {CHAT + 'Leaf.tsx': '''export function Leaf() {
            const content = <button data-testid="jump" />;
            return <div>{content}</div>;
        }'''}, "jump")

    def test_suspense_fallback_and_text_are_not_layout_escapes(self):
        self.check({HOST: header()}, {HOST: header('''<Suspense fallback={<button onClick={open} />}>
            <FooToggle>{label}</FooToggle></Suspense>''')}, "open", "FooToggle")

    def test_reachable_exports_only_and_independent_boundaries(self):
        before = {
            HOST: header('<Tools />', imports='import {Shell as Tools} from "./Shell";'),
            CHILD: '''export function Shell() { return <><Child /><EditDialog /><form /><Modal /><OtherPage /></>; }
                const Child = () => <span />;
                function EditDialog() { return null; }
                export function Unused() { return null; }''',
        }
        independent = before[CHILD].replace('return null;', 'return <button />;').replace(
            '<form /><Modal /><OtherPage />', '<form><Button /></form><Modal><IconButton /></Modal><OtherPage><button /></OtherPage>')
        self.check(before, {CHILD: independent, CHAT + 'Unrelated.tsx': 'export default () => <Button />;'})
        self.check(before, {CHILD: independent.replace('<span />', '<MenuItem testId="move" />')}, "move")

    def test_promotion_in_host_child_and_action_array(self):
        self.check({HOST: header('{visible && <Tools />}')}, {HOST: header('<Tools />')}, "Tools")
        before = {HOST: header('<Shell />', imports='import Shell from "./Shell";'),
                  CHILD: 'export default function Shell() { if (!active) return null; return <button />; }'}
        self.check(before, {CHILD: 'export default function Shell() { return <button />; }'}, "button")
        item = 'offeredHeaderActions.push({id: LEGACY, onSelect: open});'
        self.check({HOST: header('', 'if (show) ' + item)}, {HOST: header('', item)}, "LEGACY")

    def test_second_header_branch_and_nested_conditional_shell(self):
        source = '''function Header() { return compact
            ? <div><ChatHeaderActions actions={toolbar} /></div>
            : <div><ChatHeaderActions actions={toolbar} /><Shell /></div>; }'''
        self.check({HOST: source}, {HOST: source.replace('<Shell />', '<Shell /><Another />')}, 'Another')
        shell = '''export function Shell() { return <>{ready && <Leaf />}</>; }
            function Leaf() { return <Button testId="launch" />; }'''
        before = {HOST: header('<Shell />', imports='import {Shell} from "./Shell";'), CHILD: shell}
        self.check(before, {CHILD: shell.replace('ready && ', '')}, 'launch')

    def test_menu_jsx_is_not_toolbar_credit_and_renderer_is_a_boundary(self):
        source = header('<MenuItem testId="move" />', imports='import {ChatHeaderActions} from "./ChatHeaderActions";')
        after = source.replace('<MenuItem testId="move" />', '').replace('items={items} />',
            'items={items}><MenuItem testId="move" /></Menu>')
        self.check({HOST: source}, {HOST: after}, 'overflow')
        self.check({HOST: source}, {CHAT + 'ChatHeaderActions.tsx': 'export const ChatHeaderActions = () => <Button />;'})

    def test_toolbar_and_overflow_construction(self):
        actions = '''const own = [{key: "old", label: "Old", onSelect: run}];
            const items = [...own, ...overflowMenuItems];'''
        before = {HOST: header('', actions)}
        self.check(before, {HOST: header('', actions.replace('"old"', '"new"'))}, "new")
        self.check(before, {HOST: header('', actions + '''
            if (ready) offeredHeaderActions.push({id: EXTRA, onSelect: run});
            toolbar.push({key: "raw", onSelect: run});
            overflowMenuItems.push({key: "overflow-row", onSelect: run});''')}, "EXTRA", "raw", "overflow-row")
        self.check(before, {HOST: header('', actions.replace('...own', '...own, ...(ok ? [{key:"extra", onSelect: go}] : [])'))}, "extra")
        self.check(before, {HOST: header('', actions.replace('label: "Old", onSelect: run',
                                                             'label: "Edit", onSelect: () => log()'))})

    def test_registered_projection_is_not_credit_for_a_raw_mount_or_duplicate(self):
        imports = '''import {CONVERSATION_CHAT_WIDTH as WIDTH, resolveConversationHeaderPlacements}
            from "./conversation-header-placements";'''
        declarations = '''const offeredHeaderActions = [];
            const {toolbar} = resolveConversationHeaderPlacements(width, offeredHeaderActions, layout);'''
        offer = 'if (visible) offeredHeaderActions.push({ id: WIDTH, onSelect: toggle });'
        registry = 'web/src/lib/ui-placements-registry.ts'
        before = {HOST: header('', declarations, imports),
                  guard.BINDING: (ROOT / guard.BINDING).read_text(encoding='utf-8'),
                  registry: (ROOT / registry).read_text(encoding='utf-8')}
        self.check(before, {HOST: header('', declarations + offer, imports)})
        self.check(before, {HOST: header('<Toggle />', declarations + offer, imports)}, 'Toggle')
        self.check(before, {HOST: header('', declarations + offer * 2, imports)}, 'chat-width')
        self.check(before, {HOST: header('', declarations + offer, imports),
                            registry: before[registry].replace('core/conversation.chat-width', 'core/other')}, 'WIDTH')

    def test_real_header_layout_action_edits_and_conditional_jump_are_unchanged(self):
        source = (ROOT / HOST).read_text(encoding='utf-8')
        edited = source.replace(ANCHOR, '<span>' + ANCHOR + '</span>').replace(
            'onClick={readNow}', 'onClick={() => { log(); readNow(); }}').replace(
            'key: "info", label:', 'key: "info", className: "new", label:')
        self.check({HOST: source}, {HOST: '\n' * 50 + edited})
        self.check({HOST: source}, {HOST: edited.replace(ANCHOR, ANCHOR + '<NewAction />')}, 'NewAction')

    def test_edits_layout_deletion_and_contextual_banner_do_not_create_entries(self):
        button = '<IconButton icon="pin" label="Pin" className="old" onClick={() => save()} />'
        before = {HOST: header(button + '<button onClick={close} />')}
        edited = '<IconButton\n className="new" label="Keep" title="Hint" icon={"pin"} onClick={() => { log(); save(); }} />'
        banner = '''function TaskCoveredByBanner() { if (!targetId) return null;
          return <div role="status"><button onClick={() => onOpen(targetId)}>Open</button></div>; }'''
        self.check(before, {HOST: '\n' * 100 + header('<Row><div>' + edited + '</div></Row>', imports=banner)})
        self.check(before, {HOST: header()})

    def test_changed_binding_under_same_local_alias_and_aliased_renderer(self):
        source = header('<Action />', imports='''import {ChatHeaderActions as Placement} from "./ChatHeaderActions";
            import {First as Action} from "./actions";''').replace('<ChatHeaderActions ', '<Placement ')
        self.check({HOST: source}, {HOST: source.replace('First as', 'Second as')}, "Second")
        self.check({HOST: source}, {HOST: source.replace('as Action', 'as Alias').replace('<Action', '<Alias')})

    def test_invalid_or_lost_host_is_not_a_clean_snapshot(self):
        for broken in (header('<Button>'), 'function Header() { return null; }'):
            with self.subTest(broken=broken), self.assertRaisesRegex(ValueError, 'ChatView.tsx'):
                guard.compare({HOST: header()}, {HOST: broken})

    def test_git_merge_uses_base_only_host_change_and_branch_only_child_not_checkout(self):
        with tempfile.TemporaryDirectory() as directory, patch.dict(os.environ):
            for key in ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_COMMON_DIR'):
                os.environ.pop(key, None)
            root = Path(directory).resolve()

            def git(*args):
                return subprocess.check_output(['git', '-C', str(root), *args], text=True, timeout=30).strip()

            def commit(path, content):
                (root / path).write_text(content, encoding='utf-8')
                git('add', path)
                git('-c', 'user.name=Test', '-c', 'user.email=me@example.com', 'commit', '-qm', 'fixture')
                return git('rev-parse', 'HEAD')

            git('init', '-q', '-b', 'base')
            (root / CHAT).mkdir(parents=True)
            commit(HOST, header())
            initial = commit(CHILD, 'export default () => null;')
            base = commit(HOST, header('<Shell />', imports='import Shell from "./Shell";'))
            git('switch', '-q', '-c', 'topic', initial)
            head = commit(CHILD, 'export default () => <IconButton icon="more" />;')
            (root / CHILD).unlink()
            change = changed_ratchets.Change(changed_ratchets.Repository(root), base, head)
            failures = guard.check(change)
            self.assertEqual(len(failures), 1, failures)
            self.assertIn(CHILD, failures[0])
            self.assertFalse((root / CHILD).exists())


if __name__ == "__main__":
    unittest.main()
