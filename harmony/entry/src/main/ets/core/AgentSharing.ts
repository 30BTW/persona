/**
 * Pure protocol types, authority scope resolution, path helpers, and plain-language guidance
 * for Native Agent & Assistant Sharing (#24445 / #24831 / #24858 / #25543).
 *
 * Zero ArkUI / @kit dependencies so full client contracts run directly in host Node tests.
 */

export type ShareTargetKind = 'agent' | 'assistant';
export type ShareSelectionMode = 'all' | 'from' | 'individual';
export type ShareStatus = 'active' | 'revoked' | 'expired';
export type SharePublicationStatus = 'frozen' | 'live' | 'paused';
export type ShareLifetimeDays = 1 | 3 | 7 | 30;

export interface ShareSelection {
  readonly mode: ShareSelectionMode;
  readonly from_message_id?: string;
  readonly message_ids?: readonly string[];
}

export interface PublicShareExecution {
  readonly kind: 'text' | 'tool' | 'agent';
  readonly tool_id?: string;
  readonly name?: string;
  readonly arguments?: string;
  readonly text?: string;
  readonly results?: readonly string[];
}

export interface PublicShareMessage {
  readonly message_id: string;
  readonly role: 'user' | 'assistant';
  readonly text: string;
  readonly selectable?: boolean;
  readonly execution?: readonly PublicShareExecution[];
}

export interface ShareMetadata {
  readonly share_id: string;
  readonly revision: number;
  readonly content_version: number;
  readonly selection: { readonly mode: ShareSelectionMode; readonly count: number };
  readonly include_future: boolean;
  readonly show_tools: boolean;
  readonly public_url?: string;
  readonly created_at: string;
  readonly updated_at: string;
  readonly expires_at: string;
  readonly status: ShareStatus;
  readonly publication_status: SharePublicationStatus;
  readonly pause_reason: string | null;
}

export interface ShareCatalog {
  readonly can_share: boolean;
  readonly reason: string | null;
  readonly can_include_future: boolean;
  readonly can_claim: boolean;
  readonly claim_kind?: 'candidate' | 'single_owner';
  readonly snapshot_id: string;
  readonly snapshot_version: string;
  readonly expires_at: string;
  readonly complete: boolean;
  readonly total_messages: number;
  readonly omitted_messages: number;
  readonly omissions: readonly string[];
  readonly omission_counts: Readonly<Record<string, number>>;
  readonly automated_summary_warning: boolean;
  readonly requires_insecure_transport_ack: boolean;
  readonly transport_warning: string | null;
  readonly messages: readonly PublicShareMessage[];
  readonly next_cursor: string | null;
}

export interface SharePreview {
  readonly preview_id: string;
  readonly expires_at: string;
  readonly policy_version: number;
  readonly can_create: boolean;
  readonly reason: string | null;
  readonly selected_count: number;
  readonly omitted_count: number;
  readonly omissions: readonly string[];
  readonly omission_counts: Readonly<Record<string, number>>;
  readonly automated_summary_warning: boolean;
  readonly messages: readonly PublicShareMessage[];
  readonly next_cursor: string | null;
  readonly requires_insecure_transport_ack: boolean;
  readonly transport_warning: string | null;
}

export interface OwnershipClaimPreview {
  readonly verification_id: string;
  readonly verification_version: string;
  readonly expires_at: string;
  readonly complete: boolean;
  readonly message_count: number;
  readonly messages: readonly PublicShareMessage[];
  readonly next_cursor: string | null;
}

export interface OwnershipClaimResult {
  readonly owner_subject: string;
  readonly owner_revision: number;
  readonly incarnation: string;
  readonly audit_id: string;
}

export interface ShareCreateResponse {
  readonly share: ShareMetadata;
  readonly url: string;
}

export interface ShareGuidance {
  readonly kind: 'none' | 'candidate_claim' | 'hub_outdated' | 'empty_after_filter' | 'ownership_unbound' | 'owner_enrollment_required' | 'unavailable';
  readonly titleKey: string;
  readonly bodyKey: string;
  readonly actionHintKey: string;
  readonly blocking: boolean;
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

function asArray(value: Object | undefined | null): Object[] {
  return Array.isArray(value) ? value : [];
}

function readText(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const v = rec[key];
  return typeof v === 'string' ? v.trim() : fallback;
}

function readBool(rec: Record<string, Object>, key: string, fallback: boolean = false): boolean {
  const v = rec[key];
  return typeof v === 'boolean' ? v : fallback;
}

function readNumber(rec: Record<string, Object>, key: string, fallback: number = 0): number {
  const v = rec[key];
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

export function resolveSharingManager(opts: {
  readonly sessionManager?: string;
  readonly machineManager?: string;
  readonly rosterDefaultId?: string;
  readonly rosterConfirmed?: boolean;
}): string {
  const sessionMgr = (opts.sessionManager || '').trim();
  const machineMgr = (opts.machineManager || '').trim();
  const rosterDefault = (opts.rosterDefaultId || '').trim();
  if (sessionMgr && machineMgr && sessionMgr !== machineMgr) return '';
  const candidate = sessionMgr || machineMgr || (opts.rosterConfirmed ? rosterDefault : '');
  if (!candidate) return '';
  if (!opts.rosterConfirmed && !sessionMgr) return '';
  return candidate;
}

export function canOfferChatShare(opts: {
  readonly connected: boolean;
  readonly isDemo: boolean;
  readonly kind: string;
  readonly sessionId: string;
  readonly machineId: string;
  readonly space?: string;
  readonly isSubagent?: boolean;
}): boolean {
  if (!opts.connected || opts.isDemo || !opts.sessionId.trim()) return false;
  if (opts.isSubagent) return false;
  if (opts.kind === 'session') return !!opts.machineId.trim();
  if (opts.kind === 'conversation') {
    return (opts.space || '').trim().toLowerCase() !== 'health';
  }
  return false;
}

export function shareTargetKindFor(kind: string): ShareTargetKind {
  return kind === 'conversation' ? 'assistant' : 'agent';
}

export function isInsecureShareOrigin(hubUrl: string, apiFlag: boolean = false): boolean {
  if (apiFlag) return true;
  const trimmed = (hubUrl || '').trim().toLowerCase();
  return trimmed.startsWith('http://');
}

export function shareCatalogPath(targetKind: ShareTargetKind, machineId: string, sessionId: string, snapshotId: string = '', cursor: string = ''): string {
  const base = targetKind === 'assistant'
    ? `/api/v1/assistant-shares/conversations/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/share-catalog`
    : `/api/v1/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/share-catalog`;
  const params: string[] = ['limit=100'];
  if (snapshotId) params.push('snapshot_id=' + encodeURIComponent(snapshotId));
  if (cursor) params.push('cursor=' + encodeURIComponent(cursor));
  return `${base}?${params.join('&')}`;
}

export function sharePreviewPath(targetKind: ShareTargetKind, machineId: string, sessionId: string, previewId: string = '', cursor: string = ''): string {
  const base = targetKind === 'assistant'
    ? `/api/v1/assistant-shares/conversations/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/share-preview`
    : `/api/v1/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/share-preview`;
  if (!previewId) return base;
  const q = cursor ? `?cursor=${encodeURIComponent(cursor)}&limit=100` : '?limit=100';
  return `${base}/${encodeURIComponent(previewId)}${q}`;
}

export function shareBasePath(targetKind: ShareTargetKind, shareId: string = ''): string {
  const root = targetKind === 'assistant' ? '/api/v1/assistant-shares' : '/api/v1/agent-shares';
  return shareId ? `${root}/${encodeURIComponent(shareId)}` : root;
}

export function shareListPath(targetKind: ShareTargetKind, machineId: string, sessionId: string): string {
  const root = shareBasePath(targetKind);
  return `${root}?machine=${encodeURIComponent(machineId)}&session_id=${encodeURIComponent(sessionId)}`;
}

export function ownershipClaimPath(machineId: string, sessionId: string, verificationId: string = '', cursor: string = ''): string {
  const base = `/api/v1/sessions/${encodeURIComponent(machineId)}/${encodeURIComponent(sessionId)}/ownership-claim`;
  const params: string[] = ['limit=100'];
  if (verificationId) params.push('verification_id=' + encodeURIComponent(verificationId));
  if (cursor) params.push('cursor=' + encodeURIComponent(cursor));
  return `${base}?${params.join('&')}`;
}

function parsePublicMessages(rawList: Object | undefined): PublicShareMessage[] {
  const list = asArray(rawList);
  const out: PublicShareMessage[] = [];
  for (const item of list) {
    const rec = asRecord(item);
    const id = readText(rec, 'message_id');
    if (!id) continue;
    const execs: PublicShareExecution[] = [];
    for (const rawExec of asArray(rec['execution'])) {
      const ex = asRecord(rawExec);
      const kind = readText(ex, 'kind', 'text');
      const results: string[] = [];
      for (const r of asArray(ex['results'])) {
        const rr = asRecord(r);
        const rt = readText(rr, 'text');
        if (rt) results.push(rt);
      }
      execs.push({
        kind: kind === 'tool' || kind === 'agent' ? kind : 'text',
        tool_id: readText(ex, 'tool_id') || undefined,
        name: readText(ex, 'name') || undefined,
        arguments: readText(ex, 'arguments') || undefined,
        text: readText(ex, 'text') || undefined,
        results: results.length ? results : undefined
      });
    }
    out.push({
      message_id: id,
      role: readText(rec, 'role') === 'user' ? 'user' : 'assistant',
      text: readText(rec, 'text'),
      selectable: rec['selectable'] === undefined ? true : readBool(rec, 'selectable', true),
      execution: execs.length ? execs : undefined
    });
  }
  return out;
}

function parseOmissionCounts(raw: Object | undefined): Record<string, number> {
  const rec = asRecord(raw);
  const counts: Record<string, number> = {};
  for (const key of Object.keys(rec)) {
    const val = rec[key];
    if (typeof val === 'number' && Number.isFinite(val) && val > 0) {
      counts[key] = val;
    }
  }
  return counts;
}

export function parseShareCatalog(raw: Object | undefined | null): ShareCatalog {
  const rec = asRecord(raw);
  const omissions: string[] = [];
  for (const item of asArray(rec['omissions'])) {
    if (typeof item === 'string' && item.trim()) omissions.push(item.trim());
  }
  const claimKindRaw = readText(rec, 'claim_kind');
  return {
    can_share: readBool(rec, 'can_share'),
    reason: readText(rec, 'reason') || null,
    can_include_future: readBool(rec, 'can_include_future'),
    can_claim: readBool(rec, 'can_claim'),
    claim_kind: claimKindRaw === 'candidate' || claimKindRaw === 'single_owner' ? claimKindRaw : undefined,
    snapshot_id: readText(rec, 'snapshot_id'),
    snapshot_version: readText(rec, 'snapshot_version'),
    expires_at: readText(rec, 'expires_at'),
    complete: readBool(rec, 'complete', true),
    total_messages: readNumber(rec, 'total_messages', 0),
    omitted_messages: readNumber(rec, 'omitted_messages', 0),
    omissions,
    omission_counts: parseOmissionCounts(rec['omission_counts']),
    automated_summary_warning: readBool(rec, 'automated_summary_warning'),
    requires_insecure_transport_ack: readBool(rec, 'requires_insecure_transport_ack'),
    transport_warning: readText(rec, 'transport_warning') || null,
    messages: parsePublicMessages(rec['messages']),
    next_cursor: readText(rec, 'next_cursor') || null
  };
}

export function parseSharePreview(raw: Object | undefined | null): SharePreview {
  const rec = asRecord(raw);
  const omissions: string[] = [];
  for (const item of asArray(rec['omissions'])) {
    if (typeof item === 'string' && item.trim()) omissions.push(item.trim());
  }
  return {
    preview_id: readText(rec, 'preview_id'),
    expires_at: readText(rec, 'expires_at'),
    policy_version: readNumber(rec, 'policy_version', 1),
    can_create: rec['can_create'] === undefined ? true : readBool(rec, 'can_create', true),
    reason: readText(rec, 'reason') || null,
    selected_count: readNumber(rec, 'selected_count', 0),
    omitted_count: readNumber(rec, 'omitted_count', 0),
    omissions,
    omission_counts: parseOmissionCounts(rec['omission_counts']),
    automated_summary_warning: readBool(rec, 'automated_summary_warning'),
    messages: parsePublicMessages(rec['messages']),
    next_cursor: readText(rec, 'next_cursor') || null,
    requires_insecure_transport_ack: readBool(rec, 'requires_insecure_transport_ack'),
    transport_warning: readText(rec, 'transport_warning') || null
  };
}

export function parseShareMetadata(raw: Object | undefined | null): ShareMetadata {
  const rec = asRecord(raw);
  const selRec = asRecord(rec['selection']);
  const modeRaw = readText(selRec, 'mode', 'all');
  const statusRaw = readText(rec, 'status', 'active');
  const pubRaw = readText(rec, 'publication_status', 'frozen');
  return {
    share_id: readText(rec, 'share_id') || readText(rec, 'id'),
    revision: readNumber(rec, 'revision', 1),
    content_version: readNumber(rec, 'content_version', 1),
    selection: {
      mode: modeRaw === 'from' || modeRaw === 'individual' ? modeRaw : 'all',
      count: readNumber(selRec, 'count', 0)
    },
    include_future: readBool(rec, 'include_future'),
    show_tools: readBool(rec, 'show_tools'),
    public_url: readText(rec, 'public_url') || undefined,
    created_at: readText(rec, 'created_at'),
    updated_at: readText(rec, 'updated_at'),
    expires_at: readText(rec, 'expires_at'),
    status: statusRaw === 'revoked' || statusRaw === 'expired' ? statusRaw : 'active',
    publication_status: pubRaw === 'live' || pubRaw === 'paused' ? pubRaw : 'frozen',
    pause_reason: readText(rec, 'pause_reason') || null
  };
}

export function parseShareListResponse(raw: Object | undefined | null): ShareMetadata[] {
  const rec = asRecord(raw);
  const list = asArray(rec['shares']);
  return list.map((item: Object) => parseShareMetadata(item)).filter((item: ShareMetadata) => !!item.share_id);
}

export function parseOwnershipClaimPreview(raw: Object | undefined | null): OwnershipClaimPreview {
  const rec = asRecord(raw);
  const rawList = rec['preview'] !== undefined ? rec['preview'] : rec['messages'];
  return {
    verification_id: readText(rec, 'verification_id'),
    verification_version: readText(rec, 'verification_version'),
    expires_at: readText(rec, 'expires_at'),
    complete: readBool(rec, 'complete', true),
    message_count: readNumber(rec, 'message_count', 0),
    messages: parsePublicMessages(rawList),
    next_cursor: readText(rec, 'next_cursor') || null
  };
}

export function buildSharePatchPayload(opts: {
  readonly expectedRevision: number;
  readonly expectedContentVersion?: number;
  readonly includeFuture: boolean;
  readonly showTools: boolean;
  readonly targetKind: ShareTargetKind;
  readonly insecureTransportAck?: boolean;
  readonly previewId?: string;
  readonly policyVersion?: number;
}): Record<string, Object> {
  const acknowledgement: Record<string, Object> = { sensitive_content: true };
  if (opts.insecureTransportAck) acknowledgement['insecure_transport'] = true;
  if (opts.previewId) acknowledgement['preview_id'] = opts.previewId;
  if (opts.policyVersion !== undefined) acknowledgement['policy_version'] = opts.policyVersion;
  const payload: Record<string, Object> = {
    expected_revision: opts.expectedRevision,
    include_future: opts.includeFuture,
    show_tools: opts.targetKind === 'assistant' ? false : opts.showTools,
    acknowledgement: acknowledgement as Object
  };
  if (opts.expectedContentVersion !== undefined && opts.expectedContentVersion > 0) {
    payload['expected_content_version'] = opts.expectedContentVersion;
  }
  return payload;
}

export function buildShareCreatePayload(opts: {
  readonly clientRequestId: string;
  readonly machineId: string;
  readonly sessionId: string;
  readonly snapshotId: string;
  readonly snapshotVersion: string;
  readonly selection: ShareSelection;
  readonly includeFuture: boolean;
  readonly showTools: boolean;
  readonly targetKind: ShareTargetKind;
  readonly expiresInDays: ShareLifetimeDays;
  readonly insecureTransportAck: boolean;
  readonly previewId?: string;
  readonly policyVersion?: number;
}): Record<string, Object> {
  const acknowledgement: Record<string, Object> = { sensitive_content: true };
  if (opts.insecureTransportAck) acknowledgement['insecure_transport'] = true;
  if (opts.previewId) acknowledgement['preview_id'] = opts.previewId;
  if (opts.policyVersion !== undefined) acknowledgement['policy_version'] = opts.policyVersion;

  const selectionPayload: Record<string, Object> = { mode: opts.selection.mode };
  if (opts.selection.mode === 'from' && opts.selection.from_message_id) {
    selectionPayload['from_message_id'] = opts.selection.from_message_id;
  } else if (opts.selection.mode === 'individual' && opts.selection.message_ids) {
    selectionPayload['message_ids'] = opts.selection.message_ids.slice();
  }

  return {
    client_request_id: opts.clientRequestId,
    machine: opts.machineId,
    session_id: opts.sessionId,
    snapshot_id: opts.snapshotId,
    snapshot_version: opts.snapshotVersion,
    selection: selectionPayload as Object,
    include_future: opts.includeFuture,
    show_tools: opts.targetKind === 'assistant' ? false : opts.showTools,
    expires_in_days: opts.expiresInDays,
    acknowledgement: acknowledgement as Object
  };
}

export function mapShareHttpCode(rawError: Object | undefined | null, isAssistant: boolean): string {
  const rec = asRecord(rawError);
  const status = readNumber(rec, 'status', 0);
  const rawCode = readText(rec, 'code', readText(rec, 'message')).toLowerCase();
  const cleanCode = /^[a-z][a-z0-9_]{0,63}$/.test(rawCode) ? rawCode : '';
  if (isAssistant && (cleanCode === 'not_implemented' || cleanCode === 'route_not_found' || cleanCode === 'method_not_allowed' || status === 405 || status === 501 || (status === 404 && cleanCode !== 'not_found'))) {
    return 'hub_outdated';
  }
  return cleanCode || 'unavailable';
}

export function resolveShareGuidance(
  code: string | null | undefined,
  canClaim: boolean = false,
  isAssistant: boolean = false
): ShareGuidance {
  const c = (code || '').trim().toLowerCase();
  if (!c) {
    if (canClaim && !isAssistant) {
      return {
        kind: 'candidate_claim',
        titleKey: 'share_claim_title',
        bodyKey: 'share_claim_body',
        actionHintKey: 'share_claim_action',
        blocking: true
      };
    }
    return { kind: 'none', titleKey: '', bodyKey: '', actionHintKey: '', blocking: false };
  }
  if (canClaim && !isAssistant && c === 'ownership_unbound') {
    return {
      kind: 'candidate_claim',
      titleKey: 'share_claim_title',
      bodyKey: 'share_claim_body',
      actionHintKey: 'share_claim_action',
      blocking: true
    };
  }
  switch (c) {
    case 'ownership_unbound':
      return {
        kind: 'ownership_unbound',
        titleKey: 'share_guidance_ownership_unbound_title',
        bodyKey: 'share_guidance_ownership_unbound_body',
        actionHintKey: 'share_guidance_ownership_unbound_hint',
        blocking: true
      };
    case 'owner_enrollment_required':
      return {
        kind: 'owner_enrollment_required',
        titleKey: 'share_guidance_enrollment_title',
        bodyKey: 'share_guidance_enrollment_body',
        actionHintKey: 'share_guidance_enrollment_hint',
        blocking: true
      };
    case 'manager_owner_unbound':
      return {
        kind: 'ownership_unbound',
        titleKey: 'share_guidance_manager_unbound_title',
        bodyKey: 'share_guidance_manager_unbound_body',
        actionHintKey: 'share_guidance_ownership_unbound_hint',
        blocking: true
      };
    case 'empty_after_filter':
      return {
        kind: 'empty_after_filter',
        titleKey: 'share_guidance_empty_filter_title',
        bodyKey: 'share_guidance_empty_filter_body',
        actionHintKey: '',
        blocking: true
      };
    case 'hub_outdated':
    case 'node_outdated':
      return {
        kind: 'hub_outdated',
        titleKey: 'share_guidance_outdated_title',
        bodyKey: 'share_guidance_outdated_body',
        actionHintKey: '',
        blocking: true
      };
    case 'not_owner':
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_not_owner_title',
        bodyKey: 'share_guidance_not_owner_body',
        actionHintKey: '',
        blocking: true
      };
    case 'conversation_cleared':
    case 'conversation_archived':
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_archived_title',
        bodyKey: 'share_guidance_archived_body',
        actionHintKey: '',
        blocking: true
      };
    default:
      return {
        kind: 'unavailable',
        titleKey: 'share_guidance_unavailable_title',
        bodyKey: 'share_guidance_unavailable_body',
        actionHintKey: '',
        blocking: true
      };
  }
}

export function omissionLabelKey(category: string): string {
  switch ((category || '').trim().toLowerCase()) {
    case 'unknown_provenance': return 'share_omit_unknown_provenance';
    case 'unfinished_turn': return 'share_omit_unfinished_turn';
    case 'unassociated_execution': return 'share_omit_unassociated_execution';
    case 'component_incomplete': return 'share_omit_component_incomplete';
    case 'component_limit': return 'share_omit_component_limit';
    case 'context_snapshot': return 'share_omit_context_snapshot';
    case 'forwarded_content': return 'share_omit_forwarded_content';
    case 'relayed_turn': return 'share_omit_relayed_turn';
    case 'tool_output': return 'share_omit_tool_output';
    case 'unattended_turn': return 'share_omit_unattended_turn';
    case 'compaction_summary': return 'share_omit_compaction_summary';
    case 'card_or_approval': return 'share_omit_card_or_approval';
    case 'delegation_brief': return 'share_omit_delegation_brief';
    case 'incomplete_or_unclosed': return 'share_omit_incomplete_or_unclosed';
    default: return 'share_omit_filtered';
  }
}

export function redactedCreateSummary(shareId: string | undefined, url: string | undefined): string {
  const id = (shareId || '').trim() || 'share';
  const hasUrl = !!(url || '').trim();
  return `Share(${id}, url=${hasUrl ? '<redacted>' : '<empty>'})`;
}
