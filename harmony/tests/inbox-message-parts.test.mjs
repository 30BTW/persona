import test from 'node:test';
import assert from 'node:assert/strict';
import { groupInboxMessageParts, inboxInlineMarkStyle, inboxListIndentSteps } from '../entry/src/main/ets/core/InboxMessageParts.ts';

const text = (value, fields = {}) => ({ kind: 'text', text: value, ...fields });
const mention = (value, fields = {}) => ({ kind: 'mention', text: value, user_id: 'u1', ...fields });
const link = (value, url, fields = {}) => ({ kind: 'link', text: value, url, ...fields });
const emoji = (key, value, fields = {}) => ({ kind: 'emoji', key, text: value, ...fields });

test('parts without block fields stay standalone so older payloads render unchanged', () => {
  const parts = [
    text('hi '),
    emoji('OK', '👌'),
    text(' there'),
    { kind: 'image', media: 'messages/m1/media/0' },
  ];
  const groups = groupInboxMessageParts(parts);
  assert.equal(groups.length, 4);
  assert.deepEqual(groups.map((group) => group.block), ['', '', '', '']);
  assert.deepEqual(groups.map((group) => group.marker), ['', '', '', '']);
  assert.deepEqual(groups.map((group) => group.parts[0]), parts);
  assert.deepEqual(groupInboxMessageParts([]), []);
});

test('consecutive spans sharing a block_id form one paragraph, and another id starts another', () => {
  const parts = [
    text('请 ', { block: 'paragraph', block_id: 'p1' }),
    mention('@张三', { block: 'paragraph', block_id: 'p1' }),
    text(' 看一下 ', { block: 'paragraph', block_id: 'p1' }),
    link('文档', 'https://example.com/doc', { block: 'paragraph', block_id: 'p1' }),
    text('第二段', { block: 'paragraph', block_id: 'p2' }),
    emoji('OK', '👌', { block: 'paragraph', block_id: 'p2' }),
  ];
  const groups = groupInboxMessageParts(parts);
  assert.equal(groups.length, 2);
  assert.deepEqual(groups.map((group) => group.block), ['paragraph', 'paragraph']);
  assert.deepEqual(groups.map((group) => group.marker), ['', '']);
  assert.deepEqual(groups[0].parts.map((part) => part.text), ['请 ', '@张三', ' 看一下 ', '文档']);
  assert.deepEqual(groups[1].parts.map((part) => part.text), ['第二段', '👌']);
});

test('a list item draws one bullet for all its spans and ordered items advance', () => {
  const item = { block: 'list_item', list: { ordered: true, level: 0 } };
  const parts = [
    text('first ', { ...item, block_id: 'i1' }),
    link('link', 'https://example.com/a', { ...item, block_id: 'i1' }),
    emoji('OK', '👌', { ...item, block_id: 'i1' }),
    text('second', { ...item, block_id: 'i2' }),
    text('third', { ...item, block_id: 'i3' }),
  ];
  const groups = groupInboxMessageParts(parts);
  assert.deepEqual(groups.map((group) => group.marker), ['1. ', '2. ', '3. ']);
  assert.equal(groups[0].parts.length, 3);
  assert.deepEqual(groups[1].parts.map((part) => part.text), ['second']);

  const bullets = groupInboxMessageParts([
    text('one ', { block: 'list_item', block_id: 'u1', list: { ordered: false, level: 0 } }),
    mention('@Bob', { block: 'list_item', block_id: 'u1', list: { ordered: false, level: 0 } }),
    emoji('OK', '👌', { block: 'list_item', block_id: 'u2', list: { ordered: false, level: 0 } }),
    text('two', { block: 'list_item', block_id: 'u2', list: { ordered: false, level: 0 } }),
  ]);
  assert.deepEqual(bullets.map((group) => group.marker), ['• ', '• ']);
  assert.equal(bullets[0].parts.length, 2);
  assert.equal(bullets[1].parts.length, 2);
});

test('ordered lists respect start, keep per-level counters, and restart after a break or kind change', () => {
  const ordered = (orderedValue, level, start) => {
    const list = { ordered: orderedValue, level };
    if (start !== undefined) list.start = start;
    return list;
  };
  const groups = groupInboxMessageParts([
    text('a', { block: 'list_item', block_id: 'b1', list: ordered(true, 0) }),
    text('a1', { block: 'list_item', block_id: 'b2', list: ordered(true, 1, 3) }),
    text('a2', { block: 'list_item', block_id: 'b3', list: ordered(true, 1, 3) }),
    text('b', { block: 'list_item', block_id: 'b4', list: ordered(true, 0) }),
    text('b1', { block: 'list_item', block_id: 'b5', list: ordered(true, 1, 3) }),
    text('c', { block: 'list_item', block_id: 'b6', list: ordered(false, 0) }),
    text('d', { block: 'list_item', block_id: 'b7', list: ordered(true, 0, 5) }),
    text('e', { block: 'list_item', block_id: 'b8', list: ordered(true, 0, 5) }),
    text('paragraph', { block: 'paragraph', block_id: 'p1' }),
    text('restart', { block: 'list_item', block_id: 'b9', list: ordered(true, 0, 4) }),
  ]);
  assert.deepEqual(groups.map((group) => group.marker), ['1. ', '3. ', '4. ', '2. ', '3. ', '• ', '5. ', '6. ', '', '4. ']);
  assert.deepEqual(groups.map((group) => group.level), [0, 1, 1, 0, 1, 0, 0, 0, 0, 0]);

  // A multi-span item with an explicit start numbers once, then advances.
  const started = groupInboxMessageParts([
    text('a', { block: 'list_item', block_id: 's1', list: { ordered: true, level: 0, start: 4 } }),
    link('b', 'https://example.com/b', { block: 'list_item', block_id: 's1', list: { ordered: true, level: 0, start: 4 } }),
    text('c', { block: 'list_item', block_id: 's2', list: { ordered: true, level: 0, start: 4 } }),
  ]);
  assert.deepEqual(started.map((group) => group.marker), ['4. ', '5. ']);
  assert.deepEqual(started.map((group) => group.parts.length), [2, 1]);
});

test('a quote block draws one marker for all its spans, and each quote block draws its own', () => {
  const quote = { block: 'quote', block_id: 'q1' };
  const groups = groupInboxMessageParts([
    text('quoted ', quote),
    mention('@Bob', quote),
    link('see', 'https://example.com', quote),
    emoji('OK', '👌', quote),
    text('second quote', { block: 'quote', block_id: 'q2' }),
  ]);
  assert.deepEqual(groups.map((group) => group.block), ['quote', 'quote']);
  assert.deepEqual(groups.map((group) => group.marker), ['› ', '› ']);
  assert.equal(groups[0].parts.length, 4);
  assert.equal(groups[1].parts.length, 1);
});

test('inline parts without a block join the block around them; blocks without block_id merge by kind', () => {
  const groups = groupInboxMessageParts([
    mention('@Alice'),
    text(' first', { block: 'paragraph', block_id: 'p1' }),
    emoji('OK', '👌'),
    text(' second', { block: 'paragraph', block_id: 'p1' }),
    link('doc', 'https://example.com/doc'),
    { kind: 'image', media: 'messages/m1/media/0' },
    mention('@Bob'),
    text(' after', { block: 'paragraph', block_id: 'p2' }),
    text('tail', { block: 'paragraph', block_id: 'p2' }),
    emoji('HI', '👋'),
  ]);
  assert.deepEqual(groups.map((group) => group.block), ['paragraph', '', 'paragraph']);
  assert.deepEqual(groups[0].parts.map((part) => part.text), ['@Alice', ' first', '👌', ' second', 'doc']);
  assert.deepEqual(groups[1].parts.map((part) => part.kind), ['image']);
  assert.deepEqual(groups[2].parts.map((part) => part.text), ['@Bob', ' after', 'tail', '👋']);

  const merged = groupInboxMessageParts([
    text('one', { block: 'list_item', list: { ordered: true, level: 0 } }),
    text('two', { block: 'list_item', list: { ordered: true, level: 0 } }),
    text('para ', { block: 'paragraph' }),
    text('merged', { block: 'paragraph' }),
    text('second para', { block: 'paragraph', block_id: 'p2' }),
  ]);
  assert.deepEqual(merged.map((group) => group.marker), ['1. ', '2. ', '', '']);
  assert.deepEqual(merged.map((group) => group.parts.length), [1, 1, 2, 1]);
});

test('a blockless picture inside an ordered item keeps one marker and the list numbering', () => {
  const item = (id) => ({ block: 'list_item', block_id: id, list: { ordered: true, level: 0 } });
  const groups = groupInboxMessageParts([
    text('before ', item('i1')),
    { kind: 'image', media: 'messages/m1/media/0' },
    text('after', item('i1')),
    { kind: 'image', media: 'messages/m1/media/1' },
    text(' again', item('i1')),
    text('second', item('i2')),
  ]);
  assert.deepEqual(groups.map((group) => group.marker), ['1. ', '', '', '2. ']);
  assert.deepEqual(groups[0].parts.map((part) => part.text), ['before ', 'after', ' again']);
  assert.equal(groups.filter((group) => group.marker === '1. ').length, 1);
});

test('inline marks expose bold, italic, underline, strike and inline code', () => {
  assert.deepEqual(inboxInlineMarkStyle(text('x', { marks: ['bold', 'italic', 'underline', 'strike', 'code'] })), {
    bold: true, italic: true, underline: true, strike: true, code: true
  });
  assert.deepEqual(inboxInlineMarkStyle(text('plain')), {
    bold: false, italic: false, underline: false, strike: false, code: false
  });
  assert.deepEqual(inboxInlineMarkStyle({ kind: 'text', text: 'odd', marks: ['unknown', 1] }), {
    bold: false, italic: false, underline: false, strike: false, code: false
  });
});

test('list item indentation steps follow nesting level within the parser limit', () => {
  assert.equal(inboxListIndentSteps(0), 0);
  assert.equal(inboxListIndentSteps(1), 1);
  assert.equal(inboxListIndentSteps(3.9), 3);
  assert.equal(inboxListIndentSteps(-2), 0);
  assert.equal(inboxListIndentSteps(99), 8);
});
