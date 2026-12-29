import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { ConversationMarkdownCache, collectMessageShortFileLabels, markdownVisibleText, parseMarkdown } from '../entry/src/main/ets/core/Markdown.ts';
import { rewriteMathMarkdown } from '../entry/src/main/ets/core/MathMarkdown.ts';
import { BoundedLruMap, CODE_BLOCK_CACHE_LIMIT } from '../entry/src/main/ets/core/RuntimeMemoryBudget.ts';
import { placeCardReplies } from '../entry/src/main/ets/core/CardReplyPlace.ts';
import * as timeline from '../entry/src/main/ets/core/ConversationTimeline.ts';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/StreamMarkdown.ts') && specifier === './Markdown') {
      return { url: new URL('./Markdown.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});
const streaming = await import('../entry/src/main/ets/core/StreamMarkdown.ts');
const read = path => readFileSync(new URL('../entry/src/main/ets/' + path + '.ets', import.meta.url), 'utf8');

function compile(source, name, deps = {}) {
  const plain = source.replace(/@(?:ObservedV2|Trace|Computed|Require|Local|Event|Param)\s+/g, '').replace(/\bexport /g, '');
  return new Function(...Object.keys(deps), stripTypeScriptTypes(plain) + '\nreturn ' + name)(...Object.values(deps));
}

// Exercise production field initializers, lifecycle, parseBlocks, bindings, and the
// actual monitor subscriptions. Only the ArkUI builder and native handles are absent.
const reconcileBoundRows = compile(read('models/RowBinding'), 'reconcileBoundRows');
const messages = read('models/ConversationMessages');
const ConversationMessages = compile(messages.slice(messages.indexOf('const workBatchSize:')), 'ConversationMessages', {
  ...timeline, placeCardReplies, ConversationMarkdownCache, replyTranslationStore: {}
});
const md = read('components/MarkdownText');
const monitors = [];
const state = md.slice(md.indexOf('export struct MarkdownText'), md.indexOf('  @Builder ', md.indexOf('export struct MarkdownText')))
  .replace('export struct', 'class')
  .replace(/@Monitor\(([^)]+)\)\s+(\w+)\(/g, (_, deps, name) => {
    monitors.push({ fields: [...deps.matchAll(/'([^']+)'/g)].map(m => m[1]), name });
    return name + '(';
  });
const clearSelection = md.match(/  private clearSelectionSafely\(\): void \{[\s\S]*?^  \}/m)[0];
const MarkdownText = compile(state + '\n' + clearSelection + '\n}', 'MarkdownText', {
  ...streaming, reconcileBoundRows, parseMarkdown, rewriteMathMarkdown, collectMessageShortFileLabels,
  BoundedLruMap, CODE_BLOCK_CACHE_LIMIT, INLINE_MATH_LIMIT: 24, NOOP_SELECTION_ACTION() {},
  nativeEnvironment: { fontScale: 1 }, Tokens: { body: 16, typeMaxScale: () => 3 },
  $r: key => key, SelectionContainerController: class { clearTextSelection() {} }
});

function bubble(text, running = true) {
  const component = Object.assign(new MarkdownText(), {
    messageId: 'reply-1', text, streaming: running, documents: new ConversationMarkdownCache(), transcript: true, chatReply: true
  });
  component.aboutToAppear();
  function update(changes, reverse = false) {
    const changed = Object.keys(changes).filter(field => changes[field] !== component[field]);
    Object.assign(component, changes);
    for (const { fields, name } of reverse ? monitors.slice().reverse() : monitors) {
      if (fields.some(field => changed.includes(field))) component[name]();
    }
  }
  const visible = () => markdownVisibleText(component.blocks.map(row => row.value));
  return { component, update, visible };
}

test('B28 finishing an unchanged numeric reply publishes the entire held tail without a new message', () => {
  const b = bubble('42');
  assert.equal(b.visible(), '', 'an unfinished ordered-list marker may be held only while streaming');
  b.update({ streaming: false });
  assert.equal(b.visible(), '42');
});

test('B28 appends under one ID preserve completed blocks and restore the last line when the stream stops', () => {
  const b = bubble('First.\n\nAnswer\n4');
  const first = b.component.blocks[0];
  b.update({ text: 'First.\n\nAnswer\n42' });
  assert.equal(b.component.blocks[0], first);
  assert.equal(b.visible(), 'First.\nAnswer');
  b.update({ streaming: false });
  assert.equal(b.visible(), 'First.\nAnswer\n42');
});

test('B28 the same reply can re-enter streaming and settle after the server corrects its content', () => {
  const b = bubble('previous value');
  b.update({ text: '42' });
  assert.equal(b.visible(), '');
  b.update({ text: '42\n' });
  assert.equal(b.visible(), '42');
  let finalParses = 0;
  const parse = b.component.documents.parse.bind(b.component.documents);
  b.component.documents.parse = (...args) => { finalParses++; return parse(...args); };
  b.update({ text: '43', streaming: false });
  assert.equal(finalParses, 1, 'coalesced text and phase changes only require one final parse');
  assert.equal(b.visible(), '43');
  b.update({ streaming: true });
  assert.equal(b.visible(), '');
  b.update({ streaming: false });
  assert.equal(b.visible(), '43');
  b.update({ streaming: true });
  finalParses = 0;
  b.update({ text: '42', streaming: false }, true);
  assert.equal(finalParses, 1, 'the opposite monitor order must also parse only once');
  assert.equal(b.visible(), '42');
});

test('B28 sealing restores a table row temporarily withheld by stream repair', () => {
  const b = bubble('| a | b |\n| --- | --- |\n| 1 | 2 |');
  assert.equal(b.visible(), 'a\tb');
  b.update({ streaming: false });
  assert.equal(b.visible(), 'a\tb\n1\t2');
});

for (const boundary of [{ role: 'user', id: 'next-user' }, { role: 'event', id: 'supervised', event: { supervision_user: true } }]) {
  test('B28 a later ' + boundary.id + ' turn releases the previous numeric answer even while still working', () => {
    const model = { assistantReplyWorking: () => true, canStop: () => true };
    const view = new ConversationMessages({ model: () => model, active: () => true });
    const old = { id: 'reply-1', role: 'assistant', text: '42' };
    view.lines = [{ message: old }, { id: 'card' }];
    assert.equal(view.isStreamingMessage(old), true);
    const b = bubble(old.text, view.isStreamingMessage(old));
    view.lines = [...view.lines, { message: boundary }, { id: 'status' }];
    const stillStreaming = view.isStreamingMessage(old);
    b.update({ streaming: stillStreaming });
    assert.deepEqual({ stillStreaming, answer: b.visible() }, { stillStreaming: false, answer: '42' });
    const next = { id: 'reply-2', role: 'assistant', text: 'next' };
    view.lines = [...view.lines, { message: next }, { id: 'card' }];
    assert.equal(view.isStreamingMessage(old), false);
    assert.equal(view.isStreamingMessage(next), true);
  });
}
