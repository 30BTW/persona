import { ShareError, type SharesClient } from "./client";
import type { Catalog, CreatePolicy, MessagePage, Preview, Selection, ShareMetadata, ShareOpenAt, UpdatePolicy } from "./types";
const OPEN_AT_STORAGE_KEY = "persona.share.open_at";
export function loadLastShareOpenAt(): ShareOpenAt {
  try {
    const value = typeof localStorage !== "undefined" ? localStorage.getItem(OPEN_AT_STORAGE_KEY) : null;
    return value === "latest" ? "latest" : "start";
  } catch {
    return "start";
  }
}
function saveLastShareOpenAt(value: ShareOpenAt) {
  try {
    if (typeof localStorage !== "undefined") localStorage.setItem(OPEN_AT_STORAGE_KEY, value);
  } catch {
    // Ignore restricted storage environments.
  }
}
export interface SharingState {
  stage: "list" | "create" | "edit" | "created"; busy: boolean; error: string | null;
  catalog: Catalog | null; shares: ShareMetadata[]; target: ShareMetadata | null; canWiden: boolean; widenReason: string | null;
  selection: Selection; includeFuture: boolean; showTools: boolean; openAt: ShareOpenAt; days: 1 | 3 | 7 | 30; expiresAt: string;
  replacing: boolean; sealed: MessagePage | null; removed: string[];
  preview: Preview | null; loadingOlderPreview: boolean; loadingMoreCatalog: boolean; loadingMoreSealed: boolean;
  requiresInsecureTransportAck: boolean; transportWarning: string | null; transportAcknowledged: boolean; publicURL: string | null;
  issuingLinkID: string | null; issuedLinks: Record<string, boolean>;
}
function validShareURL(raw: string | undefined, requireHTTPS = false): string | null {
  if (!raw) return null;
  try {
    const url = new URL(raw);
    if (!["http:", "https:"].includes(url.protocol) || url.origin === location.origin || (requireHTTPS && url.protocol === "http:") || url.username || url.password || url.search || url.hash || !/^\/share\/[A-Za-z0-9_-]{64}$/.test(url.pathname)) return null;
    return raw;
  } catch {
    return null;
  }
}
function sanitizeShare(share: ShareMetadata): ShareMetadata {
  const url = share.status === "active" ? validShareURL(share.public_url) : null;
  if (url) return { ...share, public_url: url };
  if (!("public_url" in share)) return share;
  const { public_url: _drop, ...rest } = share;
  return rest;
}
function dedupeMessages<T extends { message_id: string }>(items: T[]): T[] {
  const seen = new Set<string>();
  const out: T[] = [];
  for (const item of items) {
    if (seen.has(item.message_id)) continue;
    seen.add(item.message_id);
    out.push(item);
  }
  return out;
}
export class SharingModel {
  state: SharingState = {
    stage: "list", busy: false, error: null, catalog: null, shares: [], target: null, canWiden: false, widenReason: null,
    selection: { mode: "all" }, includeFuture: false, showTools: false, openAt: loadLastShareOpenAt(), days: 3, expiresAt: "", replacing: false, sealed: null, removed: [],
    preview: null, loadingOlderPreview: false, loadingMoreCatalog: false, loadingMoreSealed: false,
    requiresInsecureTransportAck: false, transportWarning: null, transportAcknowledged: false, publicURL: null,
    issuingLinkID: null, issuedLinks: {},
  };
  private dead = false;
  private epoch = 0;
  private prepared: { fingerprint: string; policy: CreatePolicy | UpdatePolicy } | null = null;
  constructor(readonly client: SharesClient, private readonly changed: () => void) {}
  get targetKind() { return this.client.targetKind; }
  dispose() { this.dead = true; this.epoch++; this.client.dispose(); this.state.publicURL = null; this.state.preview = null; this.state.loadingOlderPreview = false; this.state.loadingMoreCatalog = false; this.state.loadingMoreSealed = false; this.state.catalog = null; this.state.sealed = null; this.state.shares = []; this.state.target = null; this.state.requiresInsecureTransportAck = false; this.state.transportWarning = null; this.state.transportAcknowledged = false; this.state.issuingLinkID = null; this.state.issuedLinks = {}; this.prepared = null; }
  private emit() { if (!this.dead) this.changed(); }
  private async run(operation: () => Promise<void>) {
    if (this.dead || this.state.busy) return;
    this.state.busy = true; this.state.error = null; const epoch = this.epoch; this.emit();
    try { await operation(); }
    catch (e) {
      if (!this.dead && epoch === this.epoch) this.state.error = e instanceof ShareError ? e.code : "failure";
    } finally { if (!this.dead && epoch === this.epoch) { this.state.busy = false; this.emit(); } }
  }
  private valid() { if (this.dead || !this.client.valid()) throw new ShareError("scope_changed"); }
  private invalidate() { this.state.preview = null; this.state.loadingOlderPreview = false; this.state.transportAcknowledged = false; this.prepared = null; }
  private applyTransportMeta(meta: { requires_insecure_transport_ack?: boolean; transport_warning?: string | null } | null | undefined) {
    if (!meta) return;
    if (meta.requires_insecure_transport_ack !== undefined) {
      this.state.requiresInsecureTransportAck = Boolean(meta.requires_insecure_transport_ack);
    }
    if (meta.transport_warning !== undefined) {
      this.state.transportWarning = meta.transport_warning;
    }
  }
  change(patch: Partial<Pick<SharingState, "selection" | "includeFuture" | "showTools" | "openAt" | "days" | "expiresAt" | "removed">>) {
    if (this.state.busy || this.dead) return;
    if (patch.openAt !== undefined) saveLastShareOpenAt(patch.openAt);
    const next = this.client.targetKind === "assistant" && patch.showTools ? { ...patch, showTools: false } : patch;
    Object.assign(this.state, next); this.invalidate(); this.emit();
  }
  acknowledgeTransport(value: boolean) { this.state.transportAcknowledged = value && this.requiresTransportAck(); this.emit(); }
  previewValid() {
    const p = this.state.preview;
    return !!p && !!p.preview_id && p.can_create !== false && !p.next_cursor && Date.parse(p.expires_at) > Date.now() && this.prepared?.fingerprint === JSON.stringify(this.policy()) && this.client.valid();
  }
  async list() {
    await this.run(async () => {
      const { shares } = await this.client.list(); this.valid();
      this.state.shares = (shares ?? []).map(sanitizeShare); this.state.stage = "list"; this.state.publicURL = null; this.state.requiresInsecureTransportAck = false; this.state.transportWarning = null; this.state.issuingLinkID = null; this.state.issuedLinks = {}; this.invalidate();
    });
  }
  async issueLink(id: string) {
    await this.run(async () => {
      this.state.issuingLinkID = id; this.emit();
      try {
        const result = await this.client.issueLink(id); this.valid();
        const url = validShareURL(result.public_url);
        if (!url) throw new ShareError("invalid_response");
        const updated = sanitizeShare({ ...result.share, public_url: url });
        this.state.shares = this.state.shares.map((s) => (s.share_id === id ? updated : s));
        if (this.state.target?.share_id === id) this.state.target = updated;
        this.state.issuedLinks = { ...this.state.issuedLinks, [id]: true };
      } finally {
        if (this.state.issuingLinkID === id) this.state.issuingLinkID = null;
      }
    });
  }
  async beginCreate() {
    await this.run(async () => {
      this.state.stage = "create"; this.state.target = null; this.state.publicURL = null; this.state.catalog = null;
      this.state.selection = { mode: "all" }; this.state.includeFuture = false; this.state.showTools = false; this.state.openAt = loadLastShareOpenAt(); this.state.days = 3;
      this.state.requiresInsecureTransportAck = false; this.state.transportWarning = null; this.invalidate(); this.emit();
      this.state.catalog = await this.client.catalog(); this.valid();
      this.applyTransportMeta(this.state.catalog);
    });
  }
  async refreshCatalog() {
    await this.run(async () => {
      this.invalidate(); this.state.selection = { mode: "all" };
      this.state.requiresInsecureTransportAck = false; this.state.transportWarning = null;
      this.state.catalog = await this.client.catalog(); this.valid();
      this.applyTransportMeta(this.state.catalog);
    });
  }
  async claim() {
    await this.run(async () => {
      await this.client.claimConfirm(); this.valid();
      this.invalidate();
      this.state.selection = { mode: "all" };
      this.state.requiresInsecureTransportAck = false; this.state.transportWarning = null;
      this.state.catalog = await this.client.catalog(); this.valid();
      this.applyTransportMeta(this.state.catalog);
    });
  }
  async moreCatalog() {
    const base = this.state.catalog;
    if (this.dead || this.state.busy || this.state.loadingMoreCatalog || !base?.snapshot_id || !base.next_cursor) return;
    this.state.loadingMoreCatalog = true; this.state.error = null; const epoch = this.epoch; this.emit();
    try {
      const page = await this.client.catalog(base.snapshot_id, base.next_cursor); this.valid();
      if (epoch !== this.epoch || this.state.catalog !== base) return;
      if (page.snapshot_id !== base.snapshot_id || page.snapshot_version !== base.snapshot_version) throw new ShareError("revision_conflict");
      this.state.catalog = {
        ...base,
        ...page,
        first_message_at: page.first_message_at ?? base.first_message_at,
        last_message_at: page.last_message_at ?? base.last_message_at,
        recent_messages: base.recent_messages ?? page.recent_messages,
        messages: dedupeMessages([...base.messages, ...page.messages]),
      };
    } catch (e) {
      if (!this.dead && epoch === this.epoch) this.state.error = e instanceof ShareError ? e.code : "failure";
    } finally {
      if (!this.dead && epoch === this.epoch) { this.state.loadingMoreCatalog = false; this.emit(); }
    }
  }
  async edit(id: string) {
    await this.run(async () => {
      const result = await this.client.get(id); this.valid();
      const share = sanitizeShare(result.share);
      this.state.stage = "edit"; this.state.target = share; this.state.canWiden = result.can_widen; this.state.widenReason = result.reason;
      this.state.includeFuture = share.include_future; this.state.showTools = this.client.targetKind === "assistant" ? false : share.show_tools; this.state.openAt = share.open_at === "latest" ? "latest" : "start"; this.state.expiresAt = share.expires_at;
      this.state.replacing = false; this.state.removed = []; this.state.catalog = null; this.state.sealed = null;
      this.state.requiresInsecureTransportAck = false; this.state.transportWarning = null; this.applyTransportMeta(result); this.invalidate(); this.emit();
      const messages = await this.client.messages(id); this.valid();
      if (messages.revision !== share.revision || messages.content_version !== share.content_version) throw new ShareError("revision_conflict");
      this.state.sealed = messages;
    });
  }
  async moreSealed() {
    const base = this.state.sealed; const target = this.state.target;
    if (this.dead || this.state.busy || this.state.loadingMoreSealed || !base?.next_cursor || !target) return;
    this.state.loadingMoreSealed = true; this.state.error = null; const epoch = this.epoch; this.emit();
    try {
      const page = await this.client.messages(target.share_id, base.next_cursor); this.valid();
      if (epoch !== this.epoch || this.state.sealed !== base) return;
      if (page.revision !== base.revision || page.content_version !== base.content_version) { this.state.sealed = null; this.state.removed = []; throw new ShareError("revision_conflict"); }
      this.state.sealed = { ...page, messages: dedupeMessages([...base.messages, ...page.messages]) };
    } catch (e) {
      if (!this.dead && epoch === this.epoch) this.state.error = e instanceof ShareError ? e.code : "failure";
    } finally {
      if (!this.dead && epoch === this.epoch) { this.state.loadingMoreSealed = false; this.emit(); }
    }
  }
  async replaceSelection() {
    if (!this.state.canWiden) return;
    await this.run(async () => {
      this.state.replacing = true; this.state.removed = []; this.state.selection = { mode: "all" }; this.invalidate();
      this.state.catalog = await this.client.catalog(); this.valid();
      this.applyTransportMeta(this.state.catalog);
    });
  }
  policy(): CreatePolicy | UpdatePolicy | null {
    const s = this.state, c = s.catalog;
    const selected = s.selection.mode === "individual" ? s.selection.message_ids.length > 0 && s.selection.message_ids.length <= 1000 : s.selection.mode === "from" ? !!s.selection.from_message_id : true;
    if (s.stage === "create" || s.replacing) {
      if (!c?.can_share || !c.complete || !c.snapshot_id || !c.snapshot_version || !c.expires_at || Date.parse(c.expires_at) <= Date.now() || !selected || (s.includeFuture && !c.can_include_future)) return null;
    }
    if (s.stage === "create" && c?.snapshot_id && c.snapshot_version) return {
      snapshot_id: c.snapshot_id, snapshot_version: c.snapshot_version, selection: s.selection,
      include_future: s.includeFuture, show_tools: this.client.targetKind === "assistant" ? false : s.showTools, open_at: s.openAt, expires_in_days: s.days,
    };
    const target = s.target; if (!target || target.status !== "active") return null;
    const expiry = Date.parse(s.expiresAt);
    if (!Number.isFinite(expiry) || expiry <= Date.now() || expiry > Date.parse(target.created_at) + 30 * 86400000) return null;
    const update: UpdatePolicy = { expected_revision: target.revision };
    if (s.includeFuture !== target.include_future || (s.includeFuture && target.publication_status === "paused")) update.include_future = s.includeFuture;
    if (this.client.targetKind !== "assistant" && s.showTools !== target.show_tools) update.show_tools = s.showTools;
    const targetOpenAt: ShareOpenAt = target.open_at === "latest" ? "latest" : "start";
    if (s.openAt !== targetOpenAt) update.open_at = s.openAt;
    if (expiry !== Date.parse(target.expires_at)) update.expires_at = new Date(expiry).toISOString();
    if (s.replacing && c?.snapshot_id && c.snapshot_version) Object.assign(update, { snapshot_id: c.snapshot_id, snapshot_version: c.snapshot_version, selection: s.selection });
    else if (s.removed.length) update.remove_message_ids = s.removed;
    if (this.isWideningFor(update)) {
      if (!s.canWiden || s.removed.length) return null;
      update.expected_content_version = target.content_version;
    }
    return Object.keys(update).length > 1 ? update : null;
  }
  private isWideningFor(policy: UpdatePolicy) {
    const target = this.state.target;
    return !!policy.selection || policy.show_tools === true || policy.include_future === true || (!!policy.expires_at && !!target && Date.parse(policy.expires_at) > Date.parse(target.expires_at));
  }
  isWidening() { const p = this.policy(); return this.state.stage === "create" || (!!p && this.isWideningFor(p as UpdatePolicy)); }
  requiresTransportAck() {
    const insecure = this.state.requiresInsecureTransportAck || Boolean(this.state.preview?.requires_insecure_transport_ack);
    if (!insecure) return false;
    return this.state.stage === "create" || this.isWidening();
  }
  canPreview() {
    const p = this.policy();
    return !this.state.busy && !!p && !("remove_message_ids" in p && p.remove_message_ids?.length);
  }
  async preview() {
    const policy = this.policy(); if (!policy || ("remove_message_ids" in policy && policy.remove_message_ids?.length)) return;
    await this.run(async () => {
      this.invalidate();
      const p = await this.client.preview(policy, this.state.target?.share_id); this.valid();
      this.prepared = { policy, fingerprint: JSON.stringify(policy) }; this.state.preview = p;
      this.applyTransportMeta(p);
    });
  }
  async morePreview() {
    const base = this.state.preview;
    if (this.dead || this.state.busy || this.state.loadingOlderPreview || !base?.next_cursor) return;
    this.state.loadingOlderPreview = true; this.state.error = null; const epoch = this.epoch; this.emit();
    try {
      const page = await this.client.previewPage(base.preview_id, base.next_cursor); this.valid();
      if (epoch !== this.epoch || this.state.preview !== base) return;
      if (page.preview_id !== base.preview_id || page.policy_version !== base.policy_version || page.expires_at !== base.expires_at || page.requires_insecure_transport_ack !== base.requires_insecure_transport_ack) { this.invalidate(); throw new ShareError("revision_conflict"); }
      // Preview pages arrive newest-batch-first (order=desc), so older batches prepend above the currently shown messages.
      this.state.preview = { ...base, ...page, messages: dedupeMessages([...page.messages, ...base.messages]) };
    } catch (e) {
      if (!this.dead && epoch === this.epoch) this.state.error = e instanceof ShareError ? e.code : "failure";
    } finally {
      if (!this.dead && epoch === this.epoch) { this.state.loadingOlderPreview = false; this.emit(); }
    }
  }
  canSave() {
    if (this.state.busy || !this.policy()) return false;
    const p = this.state.preview;
    if (p && (p.can_create === false || p.reason === "empty_after_filter")) return false;
    if (this.requiresTransportAck() && !this.state.transportAcknowledged) return false;
    return true;
  }
  async save() {
    if (!this.canSave()) return;
    const policy = this.policy()!;
    const acknowledgement = this.requiresTransportAck() && this.state.transportAcknowledged ? { insecure_transport: true as const } : undefined;
    const create = this.state.stage === "create";
    await this.run(async () => {
      if (create) {
        try {
          const result = await this.client.create(policy as CreatePolicy, acknowledgement); this.valid();
          const url = validShareURL(result.public_url, !acknowledgement?.insecure_transport);
          if (!url) throw new ShareError("invalid_response");
          this.state.publicURL = url; this.state.target = sanitizeShare({ ...result.share, public_url: url }); this.state.stage = "created"; this.invalidate();
        } catch (e) {
          this.invalidate();
          if (e instanceof ShareError && ["public_origin_unavailable", "revision_conflict", "owner_enrollment_required", "manager_owner_unbound", "empty_after_filter", "conversation_cleared", "conversation_archived", "not_owner", "scope_changed", "source_unsupported", "source_incomplete", "source_limit", "node_outdated", "machine_offline", "mesh_machine_unsupported", "manager_unsupported", "insecure_transport_ack_required"].includes(e.code)) throw e;
          throw new ShareError("lost");
        }
      } else {
        const result = await this.client.update(this.state.target!.share_id, policy as UpdatePolicy, acknowledgement); this.valid();
        const updated = sanitizeShare(result.share);
        this.state.target = updated; this.state.shares = this.state.shares.map((s) => (s.share_id === updated.share_id ? updated : s));
        this.invalidate(); this.state.sealed = null; this.state.removed = []; this.state.replacing = false;
        this.state.includeFuture = updated.include_future; this.state.showTools = this.client.targetKind === "assistant" ? false : updated.show_tools; this.state.openAt = updated.open_at === "latest" ? "latest" : "start"; this.state.expiresAt = updated.expires_at;
        const messages = await this.client.messages(updated.share_id); this.valid();
        if (messages.revision !== updated.revision || messages.content_version !== updated.content_version) throw new ShareError("revision_conflict");
        this.state.sealed = messages;
      }
    });
  }
  async revoke() {
    const target = this.state.target; if (!target || target.status !== "active") return;
    await this.run(async () => {
      const result = await this.client.revoke(target.share_id, target.revision); this.valid();
      if (result.share_id !== target.share_id || result.status !== "revoked" || result.revision !== target.revision + 1) throw new ShareError("invalid_response");
      const revoked = sanitizeShare({ ...target, status: "revoked", revision: result.revision });
      this.state.target = revoked; this.state.shares = this.state.shares.map((s) => (s.share_id === revoked.share_id ? revoked : s));
      this.state.sealed = null; this.state.publicURL = null; this.invalidate();
    });
  }
}
