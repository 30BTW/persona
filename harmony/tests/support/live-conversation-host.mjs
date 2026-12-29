import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import './client-model-host.mjs';
import { stopClientTimers } from './test-resources.mjs';

const { ClientModel } = await import('../../entry/src/main/ets/models/ClientModel.ets');
export const wire = await import('../../entry/src/main/ets/models/Wire.ets');
const read = name => readFileSync(new URL('../../entry/src/main/ets/models/' + name + '.ets', import.meta.url), 'utf8');
const reader = read('ConversationTranscriptReading');
const messages = read('ConversationMessages');
// Run the full Messages class and the native list row behind it. The display, scroller,
// account, engine history and catalog have no external state in this fixture.
const lineStart = reader.indexOf('export class ConversationLine');
const projection = reader.slice(lineStart, reader.indexOf('\n}', lineStart) + 2) + '\n' +
  messages.slice(messages.indexOf('const workBatchSize:'));
const native = {
  ...wire,
  ConversationFrame: class { constructor(action) { this.action = action; } },
  replyTranslationStore: {}, nativeTemplateStore: {}, Tokens: { hairline: 1 },
  computeMessageExchangeUsages: () => null,
  tr: key => key,
};
for (const name of ['Domain', 'ConversationTimeline', 'Markdown', 'AssistantDispatch', 'ConversationPlan',
  'MessageImageGallery', 'CardReplyPlace', 'SentQuotes', 'ChatDiagnostics', 'EngineSwitch', 'ChatForwardWire',
  'WorkPresentation', 'PinnedProgressModel']) {
  Object.assign(native, await import('../../entry/src/main/ets/core/' + name + '.ts'));
}
export const ConversationMessages = Function(...Object.keys(native), stripTypeScriptTypes(
  projection.replace(/@(?:ObservedV2|Trace|Computed)\s+/g, '').replaceAll('export ', '')) +
  '\nreturn ConversationMessages;')(...Object.values(native));

export function liveConversation(t, kind = 'session', agent = 'claude') {
  const model = new ClientModel();
  t.after(() => stopClientTimers(model));
  model.profile = new wire.HubProfile('test');
  model.profile.manager = 'personal';
  model.selected = wire.ResourceRow.from({ id: 'chat', session_id: 'chat', machine_id: 'machine', agent, manager: 'personal' }, kind);
  model.sessions = [model.selected];
  const reading = { readingPrefix: () => 0, holdWorkReading: f => f(), readingPlace: () => undefined,
    markLatest() {}, restoreRelationAnchor() {}, keepReadingPlace() {}, pinLatest() {}, followReading() {} };
  const view = new ConversationMessages({
    model: () => model, feed: () => ({ items: [], plans: {} }), reading: () => reading,
    active: () => true, mounted: () => true, getUIContext: () => undefined, dismissedNextStep: () => '',
    engineStretches: () => ({ project: () => ({ messages: [] }) }),
    revisions: () => ({ branchView: () => ({ viewing_history: false }) }),
    activityFeed: rows => rows, displayLines: rows => rows, isAssistantConversationRow: () => kind === 'conversation'
  });
  function render(rows, running = true) {
    const items = rows.map((row, seq) => ({ seq: seq + 1, ...row }));
    model.publishTranscript(items, running, true);
    view.syncTimeline();
    return view.lines;
  }
  return { model, view, render };
}
