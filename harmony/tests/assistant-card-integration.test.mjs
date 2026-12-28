import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync, existsSync } from 'node:fs';
registerHooks({
 resolve(s,c,next){
  if(s==='@kit.ArkTS')return {url:'card-integration:arkts',shortCircuit:true};
  if(c.parentURL?.endsWith('.ets')&&s.startsWith('.')){const base=new URL(s,c.parentURL);return {url:base.href+(existsSync(new URL(base.href+'.ts'))?'.ts':'.ets'),shortCircuit:true};}
  return next(s,c);
 },
 load(u,c,next){
  if(u==='card-integration:arkts')return {format:'module',shortCircuit:true,source:'export const url={URL:{parseURL:value=>new URL(value)}};export const util={TextEncoder:class{encodeInto(value){return new TextEncoder().encode(value);}},generateRandomUUID:()=>"synthetic"};'};
  if(u.endsWith('.ets'))return {format:'module',shortCircuit:true,source:stripTypeScriptTypes(readFileSync(new URL(u),'utf8').replace(/@ObservedV2\s*/g,'').replace(/@Trace\s+/g,''))};
  return next(u,c);
 }
});
const { assistantMessageParts } = await import('../entry/src/main/ets/core/AssistantCardText.ts');
const { parseAssistantViewBlocks } = await import('../entry/src/main/ets/models/AssistantView.ets');
const { assistantCardResource } = await import('../entry/src/main/ets/models/AssistantCardLinks.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

test('trusted body cards replace only their outer fences and retain surrounding Markdown order',()=>{
 const raw=JSON.stringify({fallback:'Readable choice',sections:[{items:[{type:'button',title:'Go',action:{id:'go',reply:'Go'}}]}]});
 const text='Before\n\n```persona-view\n'+raw+'\n```\nAfter';
 const blocks=parseAssistantViewBlocks('source#2',text),parts=assistantMessageParts(text,blocks,'Unavailable');
 assert.equal(parts.length,3);assert.equal(parts[0].text,'Before\n\n');assert.equal(parts[1].cardKey,'source#2/0');assert.equal(parts[2].text,'After');
 assert.equal(parts.map(part=>part.text).join(''),'Before\n\nAfter');
});

test('incomplete and invalid body cards retain readable fallback without enabling a native card',()=>{
 const raw=JSON.stringify({fallback:'Readable fallback',sections:[]});
 for(const text of ['Before\n```persona-view\n'+raw,'Before\n```persona-view\n{invalid}\n```\nAfter']){
  const parts=assistantMessageParts(text,parseAssistantViewBlocks('source',text),'Unavailable');assert.equal(parts.some(part=>part.cardKey),false);assert.equal(parts.some(part=>part.text==='Readable fallback'||part.text==='Unavailable'),true);
 }
});

test('card resource links retain the captured Hub and manager and never reuse foreign metadata',()=>{
 const foreign=new ResourceRow('session','Foreign title','session');foreign.group='other';foreign.manager='owner';foreign.machine='machine';foreign.session='session';
 let row=assistantCardResource('persona://session/machine/session','hub','owner',[foreign]);assert.equal(row.group,'hub');assert.equal(row.manager,'owner');assert.equal(row.title,'');assert.equal(row.session,'session');
 const known=new ResourceRow('session','Own title','session');known.group='hub';known.manager='owner';known.machine='machine';known.session='session';known.raw='{"read_only":true}';
 row=assistantCardResource('persona://session/machine/session','hub','owner',[known]);assert.equal(row.title,'Own title');assert.equal(row.raw,known.raw);
 row=assistantCardResource('persona://kb/projects/project-id','hub','owner',[]);assert.equal(row.kind,'knowledge');assert.equal(row.id,'project-id');assert.equal(row.path,'projects');
 row=assistantCardResource('persona://task/todo-id','hub','owner',[]);assert.equal(row.kind,'todo');assert.equal(row.id,'todo-id');
 row=assistantCardResource('persona://file/machine/%2Ftmp%2Fdemo.txt','hub','owner',[]);assert.equal(row.kind,'file');assert.equal(row.path,'/tmp/demo.txt');assert.equal(row.title,'demo.txt');
 for(const address of ['persona://kb/projects/../private','persona://session/machine/session?manager=another','https://example.test','persona://file/machine/../../private'])assert.equal(assistantCardResource(address,'hub','owner',[]),undefined);
});


test('assistant links share the legacy scheme boundary and reject malformed or non-absolute targets',()=>{
 const legacy=assistantCardResource('jarvis://task/todo-id','hub','owner',[]);assert.equal(legacy.kind,'todo');assert.equal(legacy.id,'todo-id');
 for(const value of ['https://example.test/%zz','https://example.test/%0Aheader','persona://file/machine/relative','persona://file/machine/relative/path']) assert.equal(assistantCardResource(value,'hub','owner',[]),undefined);
});

// Use the same parser and ordered part projection as AssistantMessage.syncParts.
function projectedBody(text) {
  const spans = parseAssistantViewBlocks('message', text);
  const parts = assistantMessageParts(text, spans, 'Unavailable');
  return { spans, parts, readable: parts.map(part => part.text).join(''), cards: parts.map(p => p.cardKey).filter(Boolean) };
}

for (const [name, fence, eol] of [['lf', '```persona-view', '\n'], ['crlf', '~~~PERSONA-VIEW', '\r\n'], ['cr', '  ````persona-view', '\r']]) {
  test('B29 unclosed ' + name + ' card preserves the conclusion after one complete JSON object', () => {
    const before = 'Opening 😀' + eol;
    const raw = JSON.stringify({ fallback: 'Summary', sections: [{ items: [
      { type: 'text', text: 'Not the end } ] " { \\ still text' }
    ] }] }, null, 2).replaceAll('\n', eol);
    const after = '**Conclusion**' + eol + '42';
    const text = before + fence + eol + raw + eol + eol + after;
    const { spans, cards, parts } = projectedBody(text);
    assert.deepEqual(spans.map(s => [s.key, s.complete, s.end]), [['message/0', false, text.length]]);
    assert.deepEqual(cards, []);
    assert.deepEqual(parts.map(part => part.text.trim()), ['Opening 😀', 'Summary', after]);
  });
}

test('B29 growing prose after an incomplete view stays text and never becomes a card', () => {
  const base = 'Before\n```persona-view\n{"fallback":"Progress"}\n\n';
  for (const tail of ['4', '42', '42\n\n**Done**']) {
    const { cards, parts } = projectedBody(base + tail);
    assert.deepEqual(cards, []);
    assert.deepEqual(parts.map(part => part.text.trim()), ['Before', 'Progress', tail]);
  }
});

test('B29 ordinary code containing a view example stays literal and does not consume an ordinal', () => {
  const example = '````markdown\n```persona-view\n{"fallback":"Do not extract"}\n```\n````\n';
  const card = '```persona-view\n{"type":"text","text":"Yes","fallback":"Ready"}\n```\n';
  const { parts, cards } = projectedBody(example + card + 'After');
  assert.deepEqual(cards, ['message/0']);
  assert.deepEqual(parts.map(part => part.text), [example, '', 'After']);
});

test('B29 an incomplete JSON payload displays only fallback and never internal card material', () => {
  const value = 'Before\n```persona-view\n{"fallback":"Summary","sections":[{"items":[{"type":"text","text":"No';
  const { parts, cards } = projectedBody(value);
  assert.deepEqual(cards, []);
  assert.deepEqual(parts.map(part => part.text.trim()), ['Before', 'Summary']);
});

for (const [name, bad] of [
  ['unknown shorthand', { type: 'future_chart' }],
  ['unknown mixed section', { sections: [{ items: [{ type: 'text', text: 'partial' }, { type: 'future_chart' }] }] }],
  ['unknown detail page', { sections: [], pages: { detail: { sections: [{ items: [{ type: 'future_chart' }] }] } } }],
  ['too many components across sections', { sections: [150, 151].map(n => ({ items: Array.from({ length: n }, () => ({ type: 'divider' })) })) }]
]) {
  test('B29 ' + name + ' preserves fallback, surrounding prose, and the following ordinal', () => {
    const raw = JSON.stringify({ ...bad, fallback: 'Chart summary' });
    const following = JSON.stringify({ type: 'metric', label: 'Value', value: '42', fallback: 'Value 42' });
    const text = 'Before\n```persona-view\n' + raw + '\n```\nBetween\n```persona-view\n' + following + '\n```\nAfter';
    const { cards, parts } = projectedBody(text);
    assert.deepEqual(cards, ['message/1']);
    assert.deepEqual(parts.map(part => part.text.trim()), ['Before', 'Chart summary', 'Between', '', 'After']);
  });
}

test('B29 only the first three cards can render, later fallback remains readable', () => {
  const section = Array.from({ length: 4 }, (_, i) => '```persona-view\n' + JSON.stringify({
    fallback: 'Summary ' + i, type: 'text', text: 'Card ' + i
  }) + '\n```\n').join('');
  const { cards, readable } = projectedBody(section + 'Tail');
  assert.deepEqual(cards, ['message/0', 'message/1', 'message/2']);
  assert.equal(readable, 'Summary 3Tail');
});

test('B29 a split closing delimiter stays hidden until a complete fence activates the card', () => {
  const prefix = '```persona-view\n{"type":"text","text":"Body","fallback":"Summary"}\n';
  for (const end of ['', '`', '``', '  ``', '\n  `']) {
    const result = projectedBody(prefix + end);
    assert.deepEqual(result.cards, []);
    assert.equal(result.readable, 'Summary');
  }
  assert.deepEqual(projectedBody(prefix + '```\nDone').cards, ['message/0']);
});

test('B29 card fallback and recovered text keep control lines out of the readable body', () => {
  const raw = JSON.stringify({ fallback: 'Summary\n<persona-supervision level="user" />', sections: [] });
  const tail = '<persona-context kind="message-source">private</persona-context>\nDone\n<persona-supervision-round id="1" />\n42';
  const { parts, cards } = projectedBody('```persona-view\n' + raw + '\n\n' + tail);
  assert.deepEqual(cards, []);
  assert.deepEqual(parts.map(part => part.text.trim()), ['Summary', 'Done\n42']);
});

test('B29 recover only separate prose after an unambiguous complete object', () => {
  const prefix = '```persona-view\n{"fallback":"Summary"}';
  for (const extra of [' trailing token', '\n{"type":"html","html":"hidden"}', '\n~~~persona-view\n{"fallback":"nested"}',
    '\n<persona-supervision level="triage"', '\n<persona-context kind="message-source">private']) {
    assert.equal(projectedBody(prefix + extra).readable, 'Summary');
  }
  const ambiguous = '```persona-view\n{"fallback":"Summary",bad}\n\nTrailing field';
  assert.equal(projectedBody(ambiguous).readable, 'Summary');
});

test('B29 whitespace-only fallback never activates an interactive card', () => {
  const raw = JSON.stringify({ fallback: '  \n ', type: 'button', action: { id: 'choose', reply: 'Go' } });
  const result = projectedBody('```persona-view\n' + raw + '\n```');
  assert.deepEqual(result.cards, []);
  assert.equal(result.readable, 'Unavailable');
});

test('B29 exact page limit and separate detail budget still allow supported components', () => {
  const items = Array.from({ length: 300 }, () => ({ type: 'divider' }));
  const raw = JSON.stringify({ fallback: 'Summary', sections: [{ items }], pages: { next: { sections: [{ items }] } } });
  assert.deepEqual(projectedBody('```persona-view\n' + raw + '\n```').cards, ['message/0']);
});

test('B29 a partial control line never hides prose already recovered from an unclosed card', () => {
  const prefix = '```persona-view\n{"fallback":"Summary"}\n\nThe conclusion.\n';
  for (const marker of ['<persona-supervision level="triage"', '<persona-context kind="message-source">private']) {
    const result = projectedBody(prefix + marker);
    assert.deepEqual(result.parts.map(part => part.text.trim()), ['Summary', 'The conclusion.']);
  }
});

test('B29 oversized views can salvage a top-level fallback only within the wire byte budget', () => {
  const large = '界'.repeat(24000);
  const early = JSON.stringify({ fallback: 'Summary', type: 'text', text: large });
  const late = JSON.stringify({ type: 'text', text: large, fallback: 'Too late' });
  for (const [payload, expected] of [[early, 'Summary'], [late, 'Unavailable']]) {
    const { cards, parts } = projectedBody('```persona-view\n' + payload + '\n```\nAfter');
    assert.deepEqual(cards, []);
    assert.deepEqual(parts.map(part => part.text), [expected, 'After']);
  }
});
