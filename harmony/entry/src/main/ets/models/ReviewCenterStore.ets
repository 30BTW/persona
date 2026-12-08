import { util } from '@kit.ArkTS';
import {
  MAX_REVIEW_ASSETS,
  MAX_REVIEW_ASSET_BYTES,
  MAX_REVIEW_BODY_BYTES,
  MAX_REVIEW_DIRECT_HTTP_BYTES,
  MAX_REVIEW_TOTAL_ASSET_BYTES,
  appendBundleComment,
  applyOptimisticCommentResolution,
  applySummaryResolutionCounts,
  applyTargetedSeenBundle,
  applyTargetedSeenSummary,
  applyTargetedShareLockDetail,
  applyTargetedShareLockSummary,
  buildReviewCreatePayload,
  buildReviewInviteCreatePayload,
  buildReviewPatchPayload,
  buildReviewReplyPayload,
  buildReviewResolutionPayload,
  canSubmitReviewCreate,
  classifyReviewError,
  countThreadStatuses,
  encodeBytesToBase64,
  encodeUtf8ToBytes,
  extractLocalReviewAssetRefs,
  isReviewDigestNotification,
  parseReviewCommentEvent,
  parseReviewCreateResponse,
  parseReviewDetailResponse,
  parseReviewDigestResponse,
  parseReviewExternalComment,
  parseReviewInviteSummary,
  parseReviewListResponse,
  parseReviewSnapshotSummary,
  reconcileBundleResolution,
  replaceSummaryInList,
  resolveAllowedReviewAssetMime,
  resolveLocalReviewAssetPath,
  resolveReviewPublicUrl,
  reviewShareCommentsPath,
  reviewShareDigestPath,
  reviewShareInvitePath,
  reviewShareInvitesPath,
  reviewSharePath,
  reviewShareResolutionPath,
  reviewShareSeenPath,
  reviewSharesListPath,
  sanitizeReviewDisplayName,
  sumUnreadReviewComments,
  utf8ByteLength,
  validateReviewPasscode,
  withBundleInvites,
  withBundleReview
} from '../core/ReviewShares';
import type {
  ReviewCommentResolutionStatus,
  ReviewCommentVisibility,
  ReviewCreateResult,
  ReviewDetailBundle,
  ReviewDigestResult,
  ReviewExternalComment,
  ReviewInviteSummary,
  ReviewListFilter,
  ReviewShareDraft,
  ReviewSnapshotSummary
} from '../core/ReviewShares';
import { HttpFailure } from '../platform/HubTransport';
import type { ClientModel } from './ClientModel';
import { segment } from './HubRepository';
import type { HubRepository } from './HubRepository';
import { Wire } from './Wire';

interface ReviewAssetUploadItem {
  readonly original_ref: string;
  readonly filename: string;
  readonly mime_type: string;
  readonly data_base64: string;
}

function isUnsupportedStatus(error: Object | undefined | null): boolean {
  if (!error || typeof error !== 'object') return false;
  const rec = error as Record<string, Object>;
  const status = typeof rec['status'] === 'number' ? rec['status'] as number : 0;
  return status === 404 || status === 405 || status === 501;
}

function asArray(value: Object | undefined | null): Object[] {
  return Array.isArray(value) ? value as Object[] : [];
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

@ObservedV2
export class ReviewCenterStore {
  @Trace reviews: ReviewSnapshotSummary[] = [];
  @Trace selectedId: string = '';
  @Trace detail: ReviewDetailBundle | undefined = undefined;
  @Trace unreadTotal: number = 0;
  @Trace loadingList: boolean = false;
  @Trace loadingDetail: boolean = false;
  @Trace mutating: boolean = false;
  @Trace digestBusy: boolean = false;
  @Trace unsupported: boolean = false;
  @Trace listError: string = '';
  @Trace detailError: string = '';
  @Trace mutationError: string = '';
  @Trace filter: ReviewListFilter = 'all';
  @Trace query: string = '';
  @Trace lastCreatedPublicUrl: string = '';
  @Trace lastCreatedSnapshotId: string = '';
  @Trace lastCreatedPasscode: string = '';
  @Trace lastDigest: ReviewDigestResult | undefined = undefined;
  @Trace urlRevision: number = 0;

  private knownUrlsById: Map<string, string> = new Map<string, string>();
  private retainers: Set<string> = new Set<string>();
  private nextLeaseId: number = 1;
  private boundModel: ClientModel | undefined = undefined;
  private boundScope: string = '';
  private boundHub: string = '';
  private boundGeneration: number = -1;
  private boundDemo: boolean = false;
  private boundConnected: boolean = false;
  private scopeEpoch: number = 0;
  private listSeq: number = 0;
  private detailSeq: number = 0;
  private detailMutationVersion: number = 0;
  private stopObservingEvents: (() => void) | undefined = undefined;

  /**
   * Acquires a component-scoped store lease so multiple views sharing `reviewCenterStore`
   * do not clobber each other on unmount, while the final unmount cleanly tears down observers.
   */
  attach(model: ClientModel): () => void {
    const lease = 'w43a-' + String(this.nextLeaseId++);
    this.retainers.add(lease);
    this.configure(model);
    let released = false;
    return (): void => {
      if (released) return;
      released = true;
      this.retainers.delete(lease);
      if (this.retainers.size === 0) {
        this.dispose(model);
      }
    };
  }

  configure(model: ClientModel): void {
    const scope = model.scope();
    const hub = model.profile.id;
    const generation = model.connectionGeneration();
    const demo = model.demo;
    const connected = model.connected;

    if (!hub) {
      this.reset(model);
      return;
    }

    const identityChanged =
      model !== this.boundModel ||
      scope !== this.boundScope ||
      hub !== this.boundHub ||
      generation !== this.boundGeneration ||
      demo !== this.boundDemo;

    if (identityChanged) {
      this.detachObserver();
      this.scopeEpoch++;
      this.listSeq++;
      this.detailSeq++;
      this.detailMutationVersion++;
      this.boundModel = model;
      this.boundScope = scope;
      this.boundHub = hub;
      this.boundGeneration = generation;
      this.boundDemo = demo;
      this.boundConnected = connected;
      this.reviews = [];
      this.selectedId = '';
      this.detail = undefined;
      this.unreadTotal = 0;
      this.loadingList = false;
      this.loadingDetail = false;
      this.mutating = false;
      this.digestBusy = false;
      this.unsupported = false;
      this.listError = '';
      this.detailError = '';
      this.mutationError = '';
      this.lastCreatedPublicUrl = '';
      this.lastCreatedSnapshotId = '';
      this.lastCreatedPasscode = '';
      this.lastDigest = undefined;
      this.knownUrlsById.clear();
      this.urlRevision++;
      this.stopObservingEvents = model.observeEvents((payload: string, type: string) => {
        this.handleEvent(model, payload, type);
      });
      if (connected && !demo) {
        void this.refreshList(model);
      }
      return;
    }

    if (connected !== this.boundConnected) {
      this.boundConnected = connected;
      if (connected && !demo) {
        void this.refreshList(model);
      }
    }
  }

  reset(model?: ClientModel): void {
    if (model && this.boundModel && model !== this.boundModel) return;
    this.detachObserver();
    this.scopeEpoch++;
    this.listSeq++;
    this.detailSeq++;
    this.detailMutationVersion++;
    this.boundModel = undefined;
    this.boundScope = '';
    this.boundHub = '';
    this.boundGeneration = -1;
    this.boundDemo = false;
    this.boundConnected = false;
    this.reviews = [];
    this.selectedId = '';
    this.detail = undefined;
    this.unreadTotal = 0;
    this.loadingList = false;
    this.loadingDetail = false;
    this.mutating = false;
    this.digestBusy = false;
    this.unsupported = false;
    this.listError = '';
    this.detailError = '';
    this.mutationError = '';
    this.lastCreatedPublicUrl = '';
    this.lastCreatedSnapshotId = '';
    this.lastCreatedPasscode = '';
    this.lastDigest = undefined;
    this.knownUrlsById.clear();
    this.urlRevision++;
  }

  dispose(model?: ClientModel): void {
    if (model && this.boundModel && model !== this.boundModel) return;
    this.retainers.clear();
    this.detachObserver();
    this.scopeEpoch++;
    this.listSeq++;
    this.detailSeq++;
    this.detailMutationVersion++;
    this.boundModel = undefined;
    this.boundScope = '';
    this.boundHub = '';
    this.boundGeneration = -1;
    this.boundConnected = false;
  }

  closeShare(): void {
    this.detailSeq++;
    this.detailMutationVersion++;
    this.selectedId = '';
    this.detail = undefined;
    this.loadingDetail = false;
    this.detailError = '';
    this.mutationError = '';
  }

  private detachObserver(): void {
    if (this.stopObservingEvents) {
      try {
        this.stopObservingEvents();
      } catch (_) {}
      this.stopObservingEvents = undefined;
    }
  }

  private resolveModel(explicit?: ClientModel): ClientModel | undefined {
    if (explicit) {
      const changed =
        this.boundModel !== explicit ||
        this.boundScope !== explicit.scope() ||
        this.boundHub !== explicit.profile.id ||
        this.boundGeneration !== explicit.connectionGeneration() ||
        this.boundDemo !== explicit.demo ||
        this.boundConnected !== explicit.connected;
      if (changed) this.configure(explicit);
      return explicit;
    }
    if (this.boundModel) {
      const m = this.boundModel;
      if (
        this.boundScope !== m.scope() ||
        this.boundHub !== m.profile.id ||
        this.boundGeneration !== m.connectionGeneration() ||
        this.boundDemo !== m.demo ||
        this.boundConnected !== m.connected
      ) {
        this.configure(m);
      }
    }
    return this.boundModel;
  }

  private isScopeCurrent(model: ClientModel, generation: number, scope: string, epoch: number): boolean {
    if (epoch !== this.scopeEpoch) return false;
    if (this.boundModel !== model) return false;
    return model.owns(generation, scope);
  }

  private handleEvent(model: ClientModel, payload: string, type: string): void {
    if (model !== this.boundModel || model.demo) return;
    if (!model.owns(this.boundGeneration, this.boundScope)) return;
    if (type === 'hello') {
      Promise.resolve().then(() => {
        if (model === this.boundModel && model.owns(this.boundGeneration, this.boundScope) && model.connected && !model.demo) {
          void this.refreshList(model);
        }
      });
      return;
    }
    const signal = isReviewDigestNotification(type, payload);
    if (!signal.shouldRefresh) return;
    void this.refreshList(model);
    if (signal.snapshotId && this.selectedId === signal.snapshotId) {
      void this.openShare(signal.snapshotId, model);
    }
  }

  private ownerActorName(model: ClientModel, overrideName?: string): string {
    const cleanOverride = overrideName ? sanitizeReviewDisplayName(overrideName) : '';
    if (cleanOverride) return cleanOverride;
    const fromProfile = sanitizeReviewDisplayName(model.profile.name);
    return fromProfile || 'Owner';
  }

  baseOrigin(explicit?: ClientModel): string {
    const model = explicit || this.boundModel;
    if (!model) return '';
    const candidate = model.activeRouteUrl() || model.profile.baseUrl || '';
    return candidate.trim().replace(/\/+$/, '');
  }

  knownPublicUrl(snapshotId: string): string {
    const revision = this.urlRevision;
    void revision;
    return this.knownUrlsById.get(snapshotId.trim()) || '';
  }

  rememberPublicUrl(snapshotId: string, rawUrl: string): string {
    const id = snapshotId.trim();
    if (!id) return '';
    const resolved = resolveReviewPublicUrl(this.baseOrigin(), rawUrl);
    if (resolved) {
      this.knownUrlsById.set(id, resolved);
      this.urlRevision++;
    }
    return resolved;
  }

  clearLastCreated(): void {
    this.lastCreatedPublicUrl = '';
    this.lastCreatedSnapshotId = '';
    this.lastCreatedPasscode = '';
    this.mutationError = '';
  }

  private setSummaryList(next: ReviewSnapshotSummary[]): void {
    this.reviews = next;
    this.unreadTotal = sumUnreadReviewComments(next);
  }

  private async requestJson(
    repo: HubRepository,
    path: string,
    method: string,
    body: Record<string, Object>,
    admit: () => boolean
  ): Promise<Record<string, Object>> {
    if (!admit()) throw new HttpFailure(0, 'request_updated', false);
    if (method === 'GET') {
      return await repo.call(path, 'GET', {}, '', admit);
    }
    const repoObj = repo as Object as Record<string, Object>;
    if (typeof repoObj['requestDirect'] === 'function') {
      return await repo.requestDirect(path, method, body);
    }
    return await repo.call(path, method, body, '', admit);
  }

  async refreshList(explicit?: ClientModel): Promise<void> {
    const model = this.resolveModel(explicit);
    if (!model || !model.profile.id) return;
    if (model.demo) {
      this.unsupported = true;
      this.listError = '';
      this.setSummaryList([]);
      return;
    }
    if (!model.connected) {
      this.listError = 'review_share_error_offline';
      return;
    }
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const seq = ++this.listSeq;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch) && seq === this.listSeq;
    this.loadingList = true;
    this.listError = '';
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewSharesListPath(), 'GET', {}, admit);
      if (!admit()) return;
      this.unsupported = false;
      this.setSummaryList(parseReviewListResponse(raw));
    } catch (error) {
      if (!this.isScopeCurrent(model, generation, scope, epoch) || seq !== this.listSeq) return;
      if (isUnsupportedStatus(error as Object)) {
        this.unsupported = true;
        this.listError = '';
        this.setSummaryList([]);
      } else {
        this.listError = classifyReviewError(error as Object);
      }
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch) && seq === this.listSeq) {
        this.loadingList = false;
      }
    }
  }

  async openShare(id: string, explicit?: ClientModel): Promise<ReviewDetailBundle | undefined> {
    const cleanId = id.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !model || model.demo || !model.profile.id) return undefined;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const seq = ++this.detailSeq;
    this.detailMutationVersion++;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch) && seq === this.detailSeq;

    if (this.detail && this.detail.review.id !== cleanId) {
      this.detail = undefined;
    }
    this.selectedId = cleanId;
    this.loadingDetail = true;
    this.detailError = '';
    this.mutationError = '';
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewSharePath(cleanId), 'GET', {}, admit);
      if (!admit()) return undefined;
      const bundle = parseReviewDetailResponse(raw);
      this.detail = bundle;
      this.setSummaryList(replaceSummaryInList(this.reviews, bundle.review));
      if (bundle.review.unread_comment_count > 0) {
        const seenVer = this.detailMutationVersion;
        void this.markSeen(cleanId, model, epoch, generation, scope, seenVer);
      }
      return bundle;
    } catch (error) {
      if (!this.isScopeCurrent(model, generation, scope, epoch) || seq !== this.detailSeq) return undefined;
      this.detailError = classifyReviewError(error as Object);
      return undefined;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch) && seq === this.detailSeq) {
        this.loadingDetail = false;
      }
    }
  }

  private async markSeen(
    id: string,
    model: ClientModel,
    epoch: number,
    generation: number,
    scope: string,
    mutationVer: number
  ): Promise<void> {
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewShareSeenPath(id), 'POST', {}, admit);
      if (!admit()) return;
      const rec = asRecord(raw['review']);
      if (Wire.text(rec, 'id')) {
        const updated = parseReviewSnapshotSummary(rec);
        this.setSummaryList(
          applyTargetedSeenSummary(this.reviews, updated.id, updated.owner_seen_at, updated.unread_comment_count)
        );
        if (this.detail && this.detail.review.id === updated.id && this.detailMutationVersion === mutationVer) {
          this.detail = applyTargetedSeenBundle(this.detail, updated.owner_seen_at, updated.unread_comment_count);
        }
      }
    } catch (_) {}
  }

  async refreshInvites(id: string, explicit?: ClientModel): Promise<readonly ReviewInviteSummary[]> {
    const cleanId = id.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !model || model.demo) return [];
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewShareInvitesPath(cleanId), 'GET', {}, admit);
      if (!admit()) return [];
      const invites: ReviewInviteSummary[] = [];
      for (const item of asArray(raw['invites'])) {
        const parsed = parseReviewInviteSummary(asRecord(item));
        if (parsed.id) invites.push(parsed);
      }
      if (this.detail && this.detail.review.id === cleanId) {
        this.detail = withBundleInvites(this.detail, invites);
      }
      return invites;
    } catch (_) {
      return this.detail && this.detail.review.id === cleanId ? this.detail.invites : [];
    }
  }

  private async collectLocalAssets(
    repo: HubRepository,
    draft: ReviewShareDraft,
    admit: () => boolean
  ): Promise<ReviewAssetUploadItem[]> {
    const machine = (draft.source_machine || '').trim();
    const docPath = (draft.source_item_id || '').trim();
    const refs = extractLocalReviewAssetRefs(draft.markdown);
    if (!machine || refs.length === 0 || typeof repo.transport?.requestBytes !== 'function') return [];

    const out: ReviewAssetUploadItem[] = [];
    let totalBytes = 0;
    for (const ref of refs) {
      if (!admit() || out.length >= MAX_REVIEW_ASSETS) break;
      const absPath = resolveLocalReviewAssetPath(docPath, ref, draft.cwd || '');
      if (!absPath) continue;
      try {
        const downloaded = await repo.transport.requestBytes(
          '/api/v1/machines/' + segment(machine) + '/file/download?path=' + segment(absPath)
        );
        if (!admit()) break;
        if (!downloaded || !downloaded.data || downloaded.data.byteLength <= 0 || downloaded.data.byteLength > MAX_REVIEW_ASSET_BYTES) {
          continue;
        }
        if (totalBytes + downloaded.data.byteLength > MAX_REVIEW_TOTAL_ASSET_BYTES) {
          continue;
        }
        const leaf = absPath.split('/').pop() || 'asset';
        const allowedMime = resolveAllowedReviewAssetMime(downloaded.contentType || '', leaf);
        if (!allowedMime) continue;
        totalBytes += downloaded.data.byteLength;
        out.push({
          original_ref: ref,
          filename: leaf,
          mime_type: allowedMime,
          data_base64: encodeBytesToBase64(new Uint8Array(downloaded.data))
        });
      } catch (_) {}
    }
    return out;
  }

  private async sendCreateRequest(
    repo: HubRepository,
    body: Record<string, Object>,
    admit: () => boolean
  ): Promise<Record<string, Object>> {
    if (!admit()) throw new HttpFailure(0, 'request_updated', false);
    const jsonText = JSON.stringify(body);
    const totalBytes = utf8ByteLength(jsonText);
    if (totalBytes > MAX_REVIEW_BODY_BYTES) {
      throw new HttpFailure(0, 'request_too_large', false);
    }
    if (totalBytes <= MAX_REVIEW_DIRECT_HTTP_BYTES) {
      return await this.requestJson(repo, '/api/v1/review-shares', 'POST', body, admit);
    }
    if (typeof repo.transport?.requestBytes === 'function') {
      const encoded = encodeUtf8ToBytes(jsonText);
      const buf = encoded.buffer.slice(encoded.byteOffset, encoded.byteOffset + encoded.byteLength) as ArrayBuffer;
      const res = await repo.transport.requestBytes(
        '/api/v1/review-shares',
        'POST',
        buf,
        'application/json',
        '',
        MAX_REVIEW_BODY_BYTES
      );
      if (!res || !res.data) return {};
      const text = util.TextDecoder.create('utf-8', { fatal: true }).decodeToString(new Uint8Array(res.data));
      return Wire.parse(text);
    }
    throw new HttpFailure(0, 'request_too_large', false);
  }

  async createShare(
    title: string,
    draft: ReviewShareDraft,
    passcode: string,
    expiresInHours: number,
    confirmed: boolean,
    explicit?: ClientModel
  ): Promise<ReviewCreateResult | undefined> {
    const model = this.resolveModel(explicit);
    this.mutationError = '';
    if (!canSubmitReviewCreate({ title, markdown: draft.markdown, passcode, confirmed })) {
      this.mutationError = !confirmed
        ? 'review_share_confirm_required'
        : !validateReviewPasscode(passcode)
          ? 'review_share_passcode_hint'
          : 'review_share_title_required';
      return undefined;
    }
    if (!model || !model.profile.id || model.demo || !model.connected) {
      this.mutationError = 'review_share_error_offline';
      return undefined;
    }

    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    this.mutating = true;
    try {
      const repo = model.repo();
      const assets = await this.collectLocalAssets(repo, draft, admit);
      if (!admit()) return undefined;
      const body = buildReviewCreatePayload({
        title,
        markdown: draft.markdown,
        source_machine: draft.source_machine,
        source_session: draft.source_session,
        source_item_id: draft.source_item_id,
        supersedes_snapshot_id: draft.supersedes_snapshot_id,
        passcode: passcode || undefined,
        expires_in_hours: expiresInHours > 0 ? expiresInHours : undefined,
        confirmed: true,
        assets
      });
      const raw = await this.sendCreateRequest(repo, body, admit);
      if (!admit()) return undefined;
      const parsed = parseReviewCreateResponse(raw);
      const resolvedUrl = resolveReviewPublicUrl(this.baseOrigin(model), parsed.public_url);
      this.lastCreatedPublicUrl = resolvedUrl;
      this.lastCreatedSnapshotId = parsed.review.id;
      this.lastCreatedPasscode = passcode;
      if (parsed.review.id && resolvedUrl) {
        this.knownUrlsById.set(parsed.review.id, resolvedUrl);
        this.urlRevision++;
      }
      if (parsed.review.id) {
        this.setSummaryList(replaceSummaryInList(this.reviews, parsed.review));
      }
      return {
        review: parsed.review,
        public_url: resolvedUrl
      };
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return undefined;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutating = false;
      }
    }
  }

  async setShareLocked(id: string, locked: boolean, explicit?: ClientModel): Promise<boolean> {
    const cleanId = id.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !model || model.demo || this.mutating) return false;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    const existingSummary = this.reviews.find((r: ReviewSnapshotSummary) => r.id === cleanId);
    const prevLocked = this.detail?.review.id === cleanId ? this.detail.review.locked : (existingSummary?.locked ?? false);
    const prevStatus = this.detail?.review.id === cleanId ? this.detail.review.status : (existingSummary?.status ?? 'active');
    const nextStatus = locked ? 'locked' : 'active';

    this.detailMutationVersion++;
    this.setSummaryList(applyTargetedShareLockSummary(this.reviews, cleanId, locked, nextStatus));
    if (this.detail && this.detail.review.id === cleanId) {
      this.detail = applyTargetedShareLockDetail(this.detail, locked, nextStatus);
    }

    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewSharePath(cleanId), 'PATCH', buildReviewPatchPayload({ locked }), admit);
      if (!admit()) return false;
      const reviewRec = asRecord(raw['review']);
      if (Wire.text(reviewRec, 'id')) {
        const updated = parseReviewSnapshotSummary(reviewRec);
        this.setSummaryList(replaceSummaryInList(this.reviews, updated));
        if (this.detail && this.detail.review.id === updated.id) {
          this.detail = withBundleReview(this.detail, updated);
        }
      }
      return true;
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.setSummaryList(applyTargetedShareLockSummary(this.reviews, cleanId, prevLocked, prevStatus));
        if (this.detail && this.detail.review.id === cleanId) {
          this.detail = applyTargetedShareLockDetail(this.detail, prevLocked, prevStatus);
        }
        this.mutationError = classifyReviewError(error as Object);
      }
      return false;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async updateSharePasscode(
    id: string,
    passcode: string,
    clearPasscode: boolean,
    explicit?: ClientModel
  ): Promise<boolean> {
    const cleanId = id.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !model || model.demo || this.mutating) return false;
    if (!clearPasscode && (!passcode.trim() || !validateReviewPasscode(passcode))) {
      this.mutationError = 'review_share_passcode_hint';
      return false;
    }
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    this.detailMutationVersion++;
    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const body = clearPasscode
        ? buildReviewPatchPayload({ clear_passcode: true })
        : buildReviewPatchPayload({ passcode });
      const raw = await this.requestJson(repo, reviewSharePath(cleanId), 'PATCH', body, admit);
      if (!admit()) return false;
      const reviewRec = asRecord(raw['review']);
      if (Wire.text(reviewRec, 'id')) {
        const updated = parseReviewSnapshotSummary(reviewRec);
        this.setSummaryList(replaceSummaryInList(this.reviews, updated));
        if (this.detail && this.detail.review.id === updated.id) {
          this.detail = withBundleReview(this.detail, updated);
        }
      }
      if (this.lastCreatedSnapshotId === cleanId || this.selectedId === cleanId) {
        this.lastCreatedPasscode = clearPasscode ? '' : passcode;
      }
      return true;
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return false;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async revokeShare(id: string, explicit?: ClientModel): Promise<boolean> {
    const cleanId = id.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !model || model.demo || this.mutating) return false;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    this.detailMutationVersion++;
    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewSharePath(cleanId), 'DELETE', {}, admit);
      if (!admit()) return false;
      const reviewRec = asRecord(raw['review']);
      if (Wire.text(reviewRec, 'id')) {
        const updated = parseReviewSnapshotSummary(reviewRec);
        this.setSummaryList(replaceSummaryInList(this.reviews, updated));
        if (this.detail && this.detail.review.id === updated.id) {
          this.detail = withBundleReview(this.detail, updated);
        }
      } else {
        await this.refreshList(model);
      }
      if (this.lastCreatedSnapshotId === cleanId) {
        this.lastCreatedPasscode = '';
      }
      return true;
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return false;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async replyToComment(
    snapshotId: string,
    parent: ReviewExternalComment,
    body: string,
    visibility: ReviewCommentVisibility,
    explicit?: ClientModel,
    authorName?: string
  ): Promise<ReviewExternalComment | undefined> {
    const cleanId = snapshotId.trim();
    const trimmedBody = body.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !trimmedBody || !model || model.demo || this.mutating) return undefined;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    this.detailMutationVersion++;
    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const payload = buildReviewReplyPayload({
        parent_id: parent.id,
        section_key: parent.section_key,
        body: trimmedBody,
        author_name: this.ownerActorName(model, authorName),
        visibility
      });
      const raw = await this.requestJson(repo, reviewShareCommentsPath(cleanId), 'POST', payload, admit);
      if (!admit()) return undefined;
      const comment = parseReviewExternalComment(asRecord(raw['comment']));
      if (comment.id && this.detail && this.detail.review.id === cleanId) {
        const nextBundle = appendBundleComment(this.detail, comment);
        this.detail = nextBundle;
        this.setSummaryList(replaceSummaryInList(this.reviews, nextBundle.review));
      }
      return comment.id ? comment : undefined;
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return undefined;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async updateCommentResolution(
    snapshotId: string,
    commentId: string,
    status: ReviewCommentResolutionStatus,
    note: string,
    explicit?: ClientModel,
    actorName?: string
  ): Promise<boolean> {
    const cleanId = snapshotId.trim();
    const cleanCommentId = commentId.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !cleanCommentId || !model || model.demo || this.mutating) return false;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    const prevComment = this.detail?.review.id === cleanId
      ? this.detail.comments.find((c: ReviewExternalComment) => c.id === cleanCommentId)
      : undefined;

    this.detailMutationVersion++;
    if (prevComment && this.detail && this.detail.review.id === cleanId) {
      const optimistic = applyOptimisticCommentResolution(this.detail, cleanCommentId, status, note.trim());
      this.detail = optimistic;
      this.setSummaryList(
        applySummaryResolutionCounts(
          this.reviews,
          cleanId,
          optimistic.review.open_comment_count,
          optimistic.review.resolved_comment_count
        )
      );
    }

    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const payload = buildReviewResolutionPayload({
        resolution_status: status,
        resolution_note: note,
        actor_name: this.ownerActorName(model, actorName)
      });
      const raw = await this.requestJson(
        repo,
        reviewShareResolutionPath(cleanId, cleanCommentId),
        'PATCH',
        payload,
        admit
      );
      if (!admit()) return false;
      const updatedComment = parseReviewExternalComment(asRecord(raw['comment']));
      const updatedEvent = parseReviewCommentEvent(asRecord(raw['event']));
      if (updatedComment.id && this.detail && this.detail.review.id === cleanId) {
        const reconciled = reconcileBundleResolution(
          this.detail,
          updatedComment,
          updatedEvent.id ? updatedEvent : undefined
        );
        this.detail = reconciled;
        this.setSummaryList(
          applySummaryResolutionCounts(
            this.reviews,
            cleanId,
            reconciled.review.open_comment_count,
            reconciled.review.resolved_comment_count
          )
        );
      }
      return true;
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        if (prevComment && this.detail && this.detail.review.id === cleanId) {
          const rolledBack = applyOptimisticCommentResolution(
            this.detail,
            cleanCommentId,
            prevComment.resolution_status,
            prevComment.resolution_note,
            prevComment.resolved_by,
            prevComment.resolved_at,
            prevComment.resolved_in_snapshot_id
          );
          const counts = countThreadStatuses(rolledBack.comments);
          this.detail = rolledBack;
          this.setSummaryList(applySummaryResolutionCounts(this.reviews, cleanId, counts.open, counts.resolved));
        }
        this.mutationError = classifyReviewError(error as Object);
      }
      return false;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async createInvite(
    snapshotId: string,
    reviewerLabel: string,
    bypassPasscode: boolean,
    expiresInHours: number,
    explicit?: ClientModel
  ): Promise<ReviewInviteSummary | undefined> {
    const cleanId = snapshotId.trim();
    const label = reviewerLabel.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !label || !model || model.demo || this.mutating) return undefined;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    this.detailMutationVersion++;
    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const payload = buildReviewInviteCreatePayload({
        reviewer_label: label,
        bypass_passcode: bypassPasscode,
        expires_in_hours: expiresInHours > 0 ? expiresInHours : undefined
      });
      const raw = await this.requestJson(repo, reviewShareInvitesPath(cleanId), 'POST', payload, admit);
      if (!admit()) return undefined;
      const invite = parseReviewInviteSummary(asRecord(raw['invite']));
      if (invite.id && this.detail && this.detail.review.id === cleanId) {
        const nextInvites = [invite].concat(
          this.detail.invites.filter((item: ReviewInviteSummary) => item.id !== invite.id)
        );
        this.detail = withBundleInvites(this.detail, nextInvites);
      }
      return invite.id ? invite : undefined;
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return undefined;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async revokeInvite(snapshotId: string, inviteId: string, explicit?: ClientModel): Promise<boolean> {
    const cleanId = snapshotId.trim();
    const cleanInviteId = inviteId.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !cleanInviteId || !model || model.demo || this.mutating) return false;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    this.detailMutationVersion++;
    this.mutating = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewShareInvitePath(cleanId, cleanInviteId), 'DELETE', {}, admit);
      if (!admit()) return false;
      const invite = parseReviewInviteSummary(asRecord(raw['invite']));
      if (invite.id && this.detail && this.detail.review.id === cleanId) {
        const nextInvites = this.detail.invites.map((item: ReviewInviteSummary): ReviewInviteSummary =>
          item.id === invite.id ? invite : item
        );
        this.detail = withBundleInvites(this.detail, nextInvites);
      }
      return true;
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return false;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.mutating = false;
    }
  }

  async sendDigest(snapshotId: string, explicit?: ClientModel): Promise<ReviewDigestResult | undefined> {
    const cleanId = snapshotId.trim();
    const model = this.resolveModel(explicit);
    if (!cleanId || !model || model.demo) return undefined;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const epoch = this.scopeEpoch;
    const admit = (): boolean => this.isScopeCurrent(model, generation, scope, epoch);

    this.digestBusy = true;
    this.mutationError = '';
    try {
      const repo = model.repo();
      const raw = await this.requestJson(repo, reviewShareDigestPath(cleanId), 'POST', {}, admit);
      if (!admit()) return undefined;
      const digest = parseReviewDigestResponse(raw);
      this.lastDigest = digest;
      return digest;
    } catch (error) {
      if (this.isScopeCurrent(model, generation, scope, epoch)) {
        this.mutationError = classifyReviewError(error as Object);
      }
      return undefined;
    } finally {
      if (this.isScopeCurrent(model, generation, scope, epoch)) this.digestBusy = false;
    }
  }
}

export const reviewCenterStore = new ReviewCenterStore();
