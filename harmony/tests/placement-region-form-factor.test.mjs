import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync, existsSync } from 'node:fs';
import { stopClientTimers } from './support/test-resources.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';

// Mount-driven form-factor tests for managed placement visibility: the window class passed
// by the rendering surface must decide compact/regular reads, independently of the cached
// background-activity factor. The ClientModel construction boundary mirrors
// follow-up-delivery.test.mjs, with the real placement projection chain loaded.
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/ClientModel.ets') && specifier === '../core/PhoneInterfaceStyle')
      return { url: new URL('../core/PhoneInterfaceStyle.ts', context.parentURL).href, shortCircuit: true };
    if ((context.parentURL?.endsWith('/Compatibility.ets') || context.parentURL?.endsWith('/ClientModel.ets')) && specifier === '../core/ChatForwardWire')
      return { url: new URL('../core/ChatForwardWire.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets') &&
      (specifier === '../core/Markdown' || specifier === '../core/RuntimeMemoryBudget'))
      return resolveArkTSImport(specifier, context.parentURL);
    if (specifier === '@kit.ArkTS' || specifier.startsWith('@kit.'))
      return { url: 'fold-sync-boundary:' + specifier, shortCircuit: true };
    if (specifier === '../core/SessionSnapshot' || context.parentURL?.endsWith('/SessionSnapshot.ts') && specifier === './TranscriptCache' || context.parentURL?.endsWith('/BotmuxSettings.ts') && (specifier === './BotmuxPresentation' || specifier === './UnreadQuietRules') || context.parentURL?.endsWith('/WithdrawnMessages.ts') && specifier === './WireCompatibility')
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if (['./Wire', './ClientBootstrap', './ClientConnectionObserver', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore', './HubRepository', './MutationStore', './TaskRouteCompat', './Compatibility', './InteractionDecision', '../core/RequestSource', '../core/ClientLocale', '../core/Domain', '../core/AgentEvents', '../core/ConversationPlan', '../core/ScopePolicy', '../core/StorageOwnership', '../core/MessageContent', '../core/MessageImageGallery', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/BackgroundActivity', '../core/ChatSendFeedback', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules', './AgentAttention', './SessionArchive', './SessionRelations', '../core/WorkPresentation', '../core/HubModules', '../core/HubCompat', '../core/XiaoYiActions', '../core/NextSuggestions', '../core/RewindEdit', '../core/CardReplyPlace', '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement', '../core/CountsView', '../core/NotificationSettings', '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch', '../core/SidebarNavigation', '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover', '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet', '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue', '../core/TurnChanges', '../core/BotmuxSettings', '../core/ConversationOrder', '../core/ConversationPins', '../core/FollowUpDelivery', '../core/PendingWriteSummary', '../core/HubUrlSigner', '../core/HubFileLinks', '../core/ConversationPlacements', '../core/TimelinePolicy', '../core/UIPlacementsLegacyCompat'].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'fold-sync-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/DemoRepository.ets') || context.parentURL?.endsWith('/DemoTransport.ets') || context.parentURL?.endsWith('/HubRepository.ets') || context.parentURL?.endsWith('/MutationStore.ets')) {
      if (['./Wire', './TodoViewWire', './IDsWire', './HubRepository', './InteractionDecision', './MutationStore', './DemoTransport', './TaskRouteCompat'].includes(specifier))
        return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
      if (['../core/StorageOwnership', '../core/DemoRichMediaFixtures', '../core/ClientLocale', '../core/SupervisionFleet'].includes(specifier))
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      return { url: 'fold-sync-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/AssistantView.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('/SessionArchive.ets') || context.parentURL?.endsWith('/SessionRelations.ets') || context.parentURL?.endsWith('/NavigationContext.ets') || context.parentURL?.endsWith('/ChatDraftStore.ets') || context.parentURL?.endsWith('/Compatibility.ets')) && specifier === './Wire')
      return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && (specifier === '../core/OutboundSenders' || specifier === '../core/ItemsLoadRecovery' || specifier === '../core/SupervisionFleet' || specifier === '../core/DriverDescriptor' || specifier === '../core/QuickApprovalGuard' || specifier === '../core/ScreenNotice'))
      return resolveArkTSImport(specifier, context.parentURL);
    if (context.parentURL?.endsWith('/AgentAttention.ets') || (context.parentURL?.endsWith('/InteractionDecision.ets') && specifier.startsWith('.')))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    // The real placement projection chain uses extensionless relative imports from .ts files; resolve
    // only that narrow chain so native/platform modules stay behind the boundary stub.
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') &&
      (context.parentURL.includes('/core/ConversationPlacements.ts') || context.parentURL.includes('/core/UIPlacementProjection.ts') || context.parentURL.includes('/core/UIPlacementResolve.ts') || context.parentURL.includes('/core/TimelinePolicy.ts') || context.parentURL.includes('/core/UIPlacementsLegacyCompat.ts')))
      return resolveArkTSImport(specifier, context.parentURL);
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('fold-sync-boundary:')) return { format: 'module', shortCircuit: true, source: `
      export const hilog = { info() {}, warn() {}, error() {} };
      export class HttpFailure extends Error { constructor(status=0,codeOrUnknown=false,unknownOrPending=false,pending=false,userMessage='') { super(typeof codeOrUnknown==='string' && codeOrUnknown ? codeOrUnknown : 'synthetic failure'); this.status=status; this.code=typeof codeOrUnknown==='string' && codeOrUnknown ? codeOrUnknown : 'request_failed'; this.userMessage=userMessage; } }
      export class HubTransport { async request(...args) { return globalThis.foldSyncTestRequest?.(...args); } close() {} }
      export class EndpointConfig { constructor(baseUrl='',hubId='',token='',pin='',managerId='',alternateUrls=[]) { Object.assign(this,{baseUrl,hubId,token,pin,managerId,alternateUrls}); } }
      export class CredentialVault {}
      export class LocalStore { data=new Map(); revision(){return 0;} accepts(){return true;} async put(k,v){this.data.set(k,v);} async get(k){return this.data.get(k)||'';} async remove(k){this.data.delete(k);} allowHub(){} async purgeHub(){} }
      export class TranscriptModel { async open(){} async latest(){} }
      export class SessionWorkspace {}
      export class SshTunnel { initialize(){} stop(){} async bind(){} async acquire(){return undefined;} async forget(){} }
      export class KnowledgeRecording { static async forgetProfile(){} }
      export const dictationPreference = { choice: 'auto', last: '', load(){}, remember(){} };
      export const deviceLook = { async forgetHub(){} };
      export class Pairing { static async selectRoutes(c){ return { winner: c[0], attempts: [] }; } }
      export class PairingTarget {}
      export class ChatAttachments { static allowHub(){} static async forgetHub(){} static suppressStoredSnapshot(){} static async commitStoredSnapshot(){} }
      export function clearImagePreviews() {}
      export const common = {};
      export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ versionCode: 1000000 }) };
      export function getCachedVersionCode() { return 1000000; }
      export const preferences = { async getPreferences(){ return { getSync:()=>'', putSync(){}, async flush(){} }; } };
      export const replyTranslationStore = { pauseAll(){}, resumeAll(){}, resetAll(){}, async loadLocalPrefs(){}, toggle(){}, retry(){}, async setDefaultReplyMode(){}, async fetchRemotePrefs(){ return { enabled:false, target:'zh-Hans', mail:true }; }, async saveRemotePrefs(){ return true; } };
      export class ReplyTranslationOwner { constructor(){} }
      export const url = { URL: { parseURL: v => new URL(v) } };
      export const util = { TextEncoder: class { static create(){ return new this(); } encodeInto(v){ return new TextEncoder().encode(v); } }, generateRandomUUID: () => 'op-' + (++globalThis.foldSyncUUID) };
      export const tr = key => key;
      export const Strings = { refresh(){} };
      export const i18n = { getSystemLanguage(){ return 'en-US'; }, System: { setAppPreferredLanguage(){} } };
      export const segment = encodeURIComponent;
      export const withSourceContext = text => text;
      export const messageDisplay = text => text;
      export const nativeNotifications = { async clear(){}, features(){ return []; } };
      export const nativeLiveView = { async initialize(){}, async receiveFleetEvent(){}, async syncFromModel(){}, async syncActive(){}, async stopNow(){}, setForeground(){} };
      export function decodeContinuationState(){ return undefined; }
      export async function clearWidgetSnapshot(){}
      export const conversationTopicsStore = { forgetHub(){}, invalidate(){}, reconnect(){} };
      export function parseReplyTokenUsage(){ return undefined; }
      export class IndexedArchiveStore { allowHub(){} hubEpoch(){return 0;} scopeFor(h,m,e=0){return JSON.stringify([h,m,e]);} isOpen(){return false;} isScopeCurrent(){return true;} async open(){} async close(){} async purgeHub(){} async clearOnDemo(){} async search(){return [];} async indexMessages(){return [];} async indexKnowledge(){return [];} }
      export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedMessageCount:0,lastError:''};} }
      export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',lastProbeError:''};} }
      export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
      export class NativeCalendarService {}
      export function scheduleWidgetSnapshotSync() {}
      export function reconcilePendingWidgetTodoToggles() {}
      export const nativeOfflineArchive = { async init(){}, async syncSessions(){}, async search(){ return []; } };
      export const nativeOfflineOutbox = { async init(){}, async list(){ return []; }, async enqueue(){}, async remove(){}, async update(){} };
      export const UI_PLACEMENTS_FEATURE = 'ui_placements_v1';
      export const UI_PLACEMENTS_PRESENTATION_FEATURE = 'ui_placements_entry_presentation_v1';
      export class UIPlacementReads { carrier=''; disconnect(){} async setCarrierAvailable(){} async retry(){} }
      export function parseUIPlacementRead() { return undefined; }
      export function readCollaborationRoles() { return null; }
      export function saveCollaborationRole() { return null; }
      export function deleteCollaborationRole() { return null; }
      export function collaborationRoleDispatchSupported() { return false; }
      export function isDuplicateMentionContext() { return false; }
    ` };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s+|@Trace\s+|@Computed\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source, { mode: 'transform' }) };
    }
    if (url.endsWith('.ts')) {
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

registerSnapshotTaskpool();
globalThis.foldSyncUUID = 0;

// The mount that renders a control supplies its current window class. The model must not
// infer it from the background-activity cache, which stays 'compact' until that surface or
// the layout settings page is opened.
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');

const REPO_ROOT = new URL('../../', import.meta.url);
const readSrc = (path) => readFileSync(new URL(path, REPO_ROOT), 'utf8');

const OWNER = { kind: 'hub_public', hub_scope: 'form-factor', manager_id: 'carrier' };
const TARGETS = [
  ['core/devices.actions', 'core/devices.remove-machine'],
  ['core/conversation.header-overflow', 'core/conversation.review-session'],
  ['core/conversation.header-overflow', 'core/conversation.review-session-with'],
];

function placementRead(compactHidden, regularHidden) {
  const byScopeRegion = new Map();
  for (const [form, hidden] of [['compact', compactHidden], ['regular', regularHidden]]) {
    for (const [region, id] of TARGETS) {
      const key = `${form}|${region}`;
      if (!byScopeRegion.has(key)) byScopeRegion.set(key, { scope: `harmony:${form}`, region_id: region, count_rule: 'none', entries: [] });
      byScopeRegion.get(key).entries.push({ id, visibility: hidden ? 'hidden' : 'pinned', source: 'override' });
    }
  }
  const resolved = [...byScopeRegion.values()];
  return {
    layout: { owner: OWNER, revision: 'r-1', baseline: [], overrides: [] },
    recommendation: { digest: 'd-1', baseline: [] },
    resolved,
  };
}

function visible(model, formFactor, region, id) {
  return model.placementRegionActionVisible(formFactor, region, id);
}

for (const [region, id] of TARGETS) {
  test(`${id}: compact hidden / regular shown follows the supplied width without opening background activity`, () => {
    const model = new ClientModel();
    try {
      // The private cache starts at compact and this test never opens background activity or settings.
      assert.equal(model.backgroundFoldFormFactor, 'compact');
      model.publicPlacementRead = placementRead(true, false);

      assert.equal(visible(model, 'compact', region, id), false);
      assert.equal(visible(model, 'regular', region, id), true);
      // The read must not update or read the cached factor: forcing it to regular still answers compact.
      model.backgroundFoldFormFactor = 'regular';
      assert.equal(visible(model, 'compact', region, id), false);
      assert.equal(model.backgroundFoldFormFactor, 'regular');
      assert.equal(visible(model, 'regular', region, id), true);
    } finally {
      stopClientTimers(model);
    }
  });

  test(`${id}: compact shown / regular hidden follows the supplied width in reverse`, () => {
    const model = new ClientModel();
    try {
      assert.equal(model.backgroundFoldFormFactor, 'compact');
      model.publicPlacementRead = placementRead(false, true);

      assert.equal(visible(model, 'compact', region, id), true);
      assert.equal(visible(model, 'regular', region, id), false);
      model.backgroundFoldFormFactor = 'compact';
      assert.equal(visible(model, 'regular', region, id), false);
      assert.equal(visible(model, 'compact', region, id), true);
    } finally {
      stopClientTimers(model);
    }
  });
}

test('ClientModel.placementRegionActionVisible requires the current form factor and never reads the fold cache', () => {
  const modelSrc = readSrc('harmony/entry/src/main/ets/models/ClientModel.ets');
  assert.match(
    modelSrc,
    /placementRegionActionVisible\(formFactor: UIPlacementFormFactor, regionId: string, id: string\): boolean \{/,
  );
  const start = modelSrc.indexOf('placementRegionActionVisible(');
  const body = modelSrc.slice(start, modelSrc.indexOf('\n  }', start));
  assert.doesNotMatch(body, /backgroundFoldFormFactor/);
  assert.match(body, /regionActionVisibility\(this\.publicPlacementRead, formFactor, regionId, id\)/);
});

test('MachineRemoveSection receives the width and MachineDirectory passes it from all three mounts', () => {
  const removal = readSrc('harmony/entry/src/main/ets/components/RemovalActions.ets');
  assert.match(removal, /@Require @Param placementFormFactor: UIPlacementFormFactor;/);
  assert.match(
    removal,
    /placementRegionActionVisible\(this\.placementFormFactor, 'core\/devices\.actions', 'core\/devices\.remove-machine'\)/,
  );

  const directory = readSrc('harmony/entry/src/main/ets/components/MachineDirectory.ets');
  assert.match(directory, /@Require @Param placementFormFactor: UIPlacementFormFactor;/);
  assert.match(directory, /MachineRemoveSection\(\{[\s\S]{0,400}?placementFormFactor: this\.placementFormFactor,/);

  const resources = readSrc('harmony/entry/src/main/ets/components/ResourcesPage.ets');
  assert.match(resources, /@Require @Param placementFormFactor: UIPlacementFormFactor;/);
  assert.match(resources, /MachineDirectory\(\{[\s\S]{0,500}?placementFormFactor: this\.placementFormFactor,/);

  const hosts = readSrc('harmony/entry/src/main/ets/pages/IndexSheetHosts.ets');
  assert.match(hosts, /struct IndexPhoneMachineDirectoryHost \{[\s\S]{0,400}?@Require @Param placementFormFactor: UIPlacementFormFactor;/);
  assert.match(hosts, /MachineDirectory\(\{[\s\S]{0,600}?placementFormFactor: this\.placementFormFactor,/);

  const index = readSrc('harmony/entry/src/main/ets/pages/Index.ets');
  assert.match(index, /ResourcesPage\(\{ model: this\.model, placementFormFactor: this\.placementFormFactor\(\),/);
  assert.match(index, /MachineDirectory\(\{model:this\.model,placementFormFactor:this\.placementFormFactor\(\),settingsScope/);
  assert.match(index, /IndexPhoneMachineDirectoryHost\(\{[\s\S]{0,120}?placementFormFactor: this\.placementFormFactor\(\),/);
});

test('Session review menus and height accounting receive the current width from every mount', () => {
  const menu = readSrc('harmony/entry/src/main/ets/components/SessionReviewMenu.ets');
  assert.match(menu, /function reviewEntryVisible\(model: ClientModel, formFactor: UIPlacementFormFactor, id: string\)/);
  assert.match(
    menu,
    /export function sessionActionsChooserHeights\([\s\S]*?formFactor: UIPlacementFormFactor[\s\S]*?\)/,
  );
  assert.match(menu, /reviewEntryVisible\(model, formFactor, REVIEW_SESSION_ID\)/);
  assert.match(menu, /reviewEntryVisible\(model, formFactor, REVIEW_WITH_ID\)/);

  for (const structName of ['TitleSessionActionsMenu', 'SessionActionsMenu', 'SessionActionsChooserList']) {
    const start = menu.indexOf(`export struct ${structName}`);
    const next = menu.indexOf('export struct ', start + 1);
    const slice = menu.slice(start, next === -1 ? undefined : next);
    assert.match(slice, /@Require @Param placementFormFactor: UIPlacementFormFactor;/, structName);
  }
  const titleCalls = menu.match(
    /this\.model\.placementRegionActionVisible\(this\.placementFormFactor, REVIEW_OVERFLOW_REGION, REVIEW_(SESSION|WITH)_ID\)/g,
  ) || [];
  assert.equal(titleCalls.length, 4, 'two review entries in title menu and chooser');
  // SessionActionsMenu delegates to Title and forwards the width.
  const fallback = menu.slice(menu.indexOf('export struct SessionActionsMenu'), menu.indexOf('export struct SessionActionsChooserList'));
  assert.match(fallback, /placementFormFactor: this\.placementFormFactor,/);

  const conversation = readSrc('harmony/entry/src/main/ets/components/Conversation.ets');
  assert.match(
    conversation,
    /sessionActionsChooserHeights\(this\.chooserHeights, this\.sessionReviewMenu, this\.model, this\.placementFormFactor, this\.environment\.fontScale\)/,
  );
  assert.match(
    conversation,
    /SessionActionsChooserList\(\{[\s\S]{0,300}?placementFormFactor: this\.placementFormFactor,/,
  );
  const menuMounts = conversation.match(/SessionActionsMenu\(\{[\s\S]{0,250}?placementFormFactor: this\.placementFormFactor,/g) || [];
  assert.equal(menuMounts.length, 2, 'inline menu and actionsMenu builder both pass width');

  const index = readSrc('harmony/entry/src/main/ets/pages/Index.ets');
  assert.match(
    index,
    /TitleSessionActionsMenu\(\{[\s\S]{0,300}?placementFormFactor: this\.placementFormFactor\(\),/,
  );
});

const SIDEBAR_REGION = 'core/navigation.sidebar-conversations';

function sidebarVariantRead(compactVariant, regularVariant) {
  const overrides = [];
  for (const [form, variant] of [['compact', compactVariant], ['regular', regularVariant]]) {
    if (variant) {
      overrides.push({ scope: `harmony:${form}`, region_id: SIDEBAR_REGION, variant });
    }
  }
  return {
    layout: { owner: OWNER, revision: 'r-sidebar', baseline: [], overrides },
    recommendation: { digest: 'd-sidebar', baseline: [] },
  };
}

for (const [compactVariant, regularVariant, compactOn, regularOn, label] of [
  ['default', 'three-column', false, true, 'compact three-column off / regular on'],
  ['three-column', 'default', true, false, 'compact three-column on / regular off'],
]) {
  test(`sidebar three-column resolves per supplied width (${label})`, () => {
    const model = new ClientModel();
    try {
      assert.equal(model.backgroundFoldFormFactor, 'compact');
      model.publicPlacementRead = sidebarVariantRead(compactVariant, regularVariant);

      assert.equal(model.sidebarThreeColumnEnabled('compact'), compactOn);
      assert.equal(model.sidebarThreeColumnEnabled('regular'), regularOn);

      // The private cache must not decide either width.
      model.backgroundFoldFormFactor = 'regular';
      assert.equal(model.sidebarThreeColumnEnabled('compact'), compactOn);
      assert.equal(model.backgroundFoldFormFactor, 'regular');
      assert.equal(model.sidebarThreeColumnEnabled('regular'), regularOn);
    } finally {
      stopClientTimers(model);
    }
  });
}

test('ClientModel.sidebarThreeColumnEnabled requires the form factor without a cache default', () => {
  const modelSrc = readSrc('harmony/entry/src/main/ets/models/ClientModel.ets');
  const start = modelSrc.indexOf('sidebarThreeColumnEnabled(');
  const body = modelSrc.slice(start, modelSrc.indexOf('\n  }', start));
  assert.match(body, /sidebarThreeColumnEnabled\(formFactor: UIPlacementFormFactor\): boolean \{/);
  assert.doesNotMatch(body, /backgroundFoldFormFactor/);
});

test('TodoWorkspacePage passes its width to three-column resolution and monitors width changes', () => {
  const page = readSrc('harmony/entry/src/main/ets/components/TodoWorkspacePage.ets');
  assert.match(
    page,
    /this\.model\.sidebarThreeColumnEnabled\(this\.placementFormFactor\)/,
  );
  assert.match(
    page,
    /@Monitor\('model\.publicPlacementRead', 'model\.legacySidebarDerivedNavServer', 'placementFormFactor'\)\s*\n\s*onSidebarLayoutVariantUpdated\(\)/,
  );

  const index = readSrc('harmony/entry/src/main/ets/pages/Index.ets');
  assert.match(index, /TodoWorkspacePage\(\{ placementFormFactor: this\.placementFormFactor\(\),/);
  const background = readSrc('harmony/entry/src/main/ets/components/PhoneBackgroundActivity.ets');
  assert.match(background, /TodoWorkspacePage\(\{ model: this\.model, placementFormFactor: this\.placementFormFactor,/);
});
