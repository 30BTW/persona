import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

const readEts = (rel) => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');

test('FoldInspectorPanel header ⌘/ shortcut enforces visibility across all 16 keyboard × width × fontScale combinations', () => {
  const foldSrc = readEts('components/FoldInspectorPanel.ets');
  const headerShortcutIdx = foldSrc.indexOf("'⌘/'");
  assert.ok(headerShortcutIdx > 0, 'FoldInspectorPanel header shortcut badge must exist');
  const start = foldSrc.lastIndexOf('if (', headerShortcutIdx);
  const end = foldSrc.indexOf(".id('fold.inspector.shortcuts')", headerShortcutIdx);
  assert.ok(start >= 0 && end > headerShortcutIdx);
  const header = foldSrc.slice(start, end);
  const guard = header.match(/^if \((.*)\) \{\s+Button\(/)?.[1];
  assert.ok(guard?.includes('this.showShortcutHints'), 'shortcut requires a desktop hardware keyboard');
  const visibility = header.match(/\.visibility\(([^\n]+)\)/)?.[1] || 'Visibility.Visible';
  const shown = new Function('Visibility', 'return (' + guard + ') && (' + visibility + ') === Visibility.Visible');
  for (const showShortcutHints of [false, true]) {
    for (const isCompactPane of [false, true]) {
      for (const fontScale of [1, 1.29, 1.3, 1.45]) {
        const state = { showShortcutHints, isCompactPane, env: { fontScale } };
        assert.equal(
          shown.call(state, { Visible: 1, None: 0 }),
          showShortcutHints && !isCompactPane && fontScale < 1.3,
          'header shortcut visibility: ' + JSON.stringify(state)
        );
      }
    }
  }
});

test('SessionTools terminal input enforces visibility across all terminalControlRequested × terminalControlState combinations', () => {
  const toolsSrc = readEts('components/SessionTools.ets');
  const anchor = toolsSrc.indexOf("tr('session_tools_terminal_input')");
  assert.ok(anchor > 0, 'SessionTools terminal input anchor must exist');
  const start = toolsSrc.lastIndexOf('if (this.workspace.terminalControlState', anchor);
  assert.ok(start >= 0 && start < anchor);
  const tail = toolsSrc.indexOf("this.terminalKeyButton('Ctrl-C'", anchor);
  assert.ok(tail > anchor);
  const end = toolsSrc.indexOf('\n      }', tail);
  assert.ok(end > tail);
  const block = toolsSrc.slice(start, end);
  const guard = block.match(/^if \(([^\n]+)\) \{/)?.[1];
  assert.ok(guard, 'expected terminalControlState mount guard');
  const visibilityMatch = block.match(/\.visibility\(([\s\S]*?Visibility\.None)\)/);
  assert.ok(visibilityMatch, 'terminal input column must carry explicit .visibility(...) gate');
  const shown = new Function('Visibility', 'return (' + guard + ') && (' + visibilityMatch[1] + ') === Visibility.Visible');
  for (const terminalControlRequested of [false, true]) {
    for (const terminalControlState of ['off', 'busy', 'starting', 'active', 'fitted', 'unsupported']) {
      const state = { workspace: { terminalControlRequested, terminalControlState } };
      const expected = terminalControlRequested && (terminalControlState === 'active' || terminalControlState === 'fitted');
      assert.equal(
        shown.call(state, { Visible: 1, None: 0 }),
        expected,
        'terminal input visibility: ' + JSON.stringify(state.workspace)
      );
    }
  }
});

test('Conversation chooserContextChanged monitors observed model root instead of nonexistent model.selected.raw', () => {
  const convSrc = readEts('components/Conversation.ets');
  const match = convSrc.match(/@Monitor\(([^\n]+)\)\s*\n\s*chooserContextChanged\(\)/);
  assert.ok(match, 'expected @Monitor decorator on chooserContextChanged');
  assert.doesNotMatch(match[1], /'model\.selected\.raw'/, 'nonexistent model.selected.raw triggers ArkUI invalid @Monitor diagnostic');
  assert.match(match[1], /'model'/, 'chooserContextChanged must monitor observed model');
});
