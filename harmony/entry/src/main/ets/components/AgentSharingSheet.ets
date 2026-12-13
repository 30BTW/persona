import { common } from '@kit.AbilityKit';
import { preferences, uniformTypeDescriptor } from '@kit.ArkData';
import { LengthMetrics } from '@kit.ArkUI';
import { util } from '@kit.ArkTS';
import { pasteboard } from '@kit.BasicServicesKit';
import { systemShare } from '@kit.ShareKit';
import type {
  PublicShareExecution,
  PublicShareMessage,
  ShareCatalog,
  ShareDetailResponse,
  ShareGuidance,
  ShareLifetimeDays,
  ShareMetadata,
  ShareOmissionDisplayItem,
  ShareOpenAt,
  SharePreview,
  ShareSelection,
  ShareSelectionMode,
  ShareTargetKind
} from '../core/AgentSharing';
import {
  appendShareCatalogPage,
  buildOwnershipClaimConfirmPayload,
  withSharePublicUrl,
  buildShareCreatePayload,
  buildSharePatchPayload,
  buildSharePreviewPayload,
  canSubmitShareCreate,
  compactShareExcerpt,
  compactShareSnippet,
  compactSummaryRecentMessages,
  effectiveShareOpenAt,
  effectiveShareTransportWarning,
  formatShareTimeRange,
  isListPreservingShareError,
  isMissingShareEndpointError,
  isPreCommitShareRefusal,
  isPreviewRecoverableShareCode,
  isSafeShareLink,
  isWideningShareEdit,
  mapShareHttpCode,
  mergeExistingShareLink,
  mergePreviewPage,
  mergeShareOmissionItems,
  normalizeShareOpenAt,
  omissionLabelKey,
  ownershipClaimPath,
  parseShareCatalog,
  parseShareDetailResponse,
  parseShareIssueLinkResponse,
  parseShareListResponse,
  parseShareMessagePage,
  parseShareMetadata,
  parseSharePreview,
  redactedCreateSummary,
  requiresShareTransportAck,
  resolveShareGuidance,
  resolveSharingManager,
  sanitizeShareMarkdown,
  SHARE_OPEN_AT_STORAGE,
  SHARE_PAGE_LIMIT,
  shareBasePath,
  shareCatalogPath,
  shareDetailPath,
  shareIssueLinkPath,
  shareListPath,
  shareMessagesPath,
  sharePreviewPath
} from '../core/AgentSharing';
import { Colors } from '../design/Colors';
import { PersonaSectionLabel, PersonaSheetHeader, PersonaStatusPill, PersonaStatusTone } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { ResourceRow, Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { MarkdownText } from './MarkdownText';
import { PersonaEmptyState } from './PersonaEmptyState';

const SHARE_OPEN_AT_PREFS_KEY: string = 'open_at';

/**
 * Native Agent & Assistant Sharing sheet (#24445 / #24831 / #24858 / #25543 / #25558 / #25560 / #25568 / #25614).
 * Provides a one-screen summary card, one-tap link creation, HTTP-only transport warning,
 * simplified candidate ownership claim, on-demand newest-first preview sheet with safe Markdown,
 * `open_at` start/latest toggle (remembered locally for new links), and copyable/recoverable links.
 */
@ComponentV2
export struct AgentSharingSheet {
  @Require @Param model: ClientModel;
  @Require @Param sessionRow: ResourceRow;
  @Event onClose: () => void = (): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private phase: 'loading' | 'list' | 'form' | 'created' | 'claim' | 'edit' = 'loading';
  @Local private busy: boolean = false;
  @Local private previewBusy: boolean = false;
  @Local private previewLoadingMore: boolean = false;
  @Local private editLoadingMore: boolean = false;
  @Local private issuingLinkShareId: string = '';
  @Local private linkRecoveryUnsupported: boolean = false;
  @Local private copyableReadyShareId: string = '';
  @Local private errorCode: string = '';
  @Local private shares: ShareMetadata[] = [];
  @Local private catalog: ShareCatalog | undefined = undefined;
  @Local private preview: SharePreview | undefined = undefined;
  @Local private freshPreviewRequired: boolean = false;
  @Local private previewSheetOpen: boolean = false;
  @Local private selectionMode: ShareSelectionMode = 'all';
  @Local private fromMessageId: string = '';
  @Local private pickedMessageIds: string[] = [];
  @Local private includeFuture: boolean = false;
  @Local private showTools: boolean = false;
  @Local private openAt: ShareOpenAt = 'start';
  @Local private defaultOpenAt: ShareOpenAt = 'start';
  @Local private lifetimeDays: ShareLifetimeDays = 3;
  @Local private httpRiskAck: boolean = false;
  @Local private createdUrl: string = '';
  @Local private createdShare: ShareMetadata | undefined = undefined;
  @Local private editingShare: ShareMetadata | undefined = undefined;
  @Local private editingDetail: ShareDetailResponse | undefined = undefined;
  @Local private editingAgentLabel: string = '';
  @Local private editingMessages: PublicShareMessage[] = [];
  @Local private editingNextCursor: string | null = null;
  @Local private editingRemovedIds: string[] = [];
  @Local private editingReplacingSelection: boolean = false;
  @Local private claimFeedbackKind: '' | 'not_primary_hub' | 'conflict' | 'failed' = '';
  private openAtPrefs: preferences.Preferences | undefined = undefined;
  private readonly previewScroller: Scroller = new Scroller();
  private mounted: boolean = false;
  private reqSeq: number = 0;
  private previewSeq: number = 0;

  private isAssistantMode(): boolean {
    return this.sessionRow.kind === 'conversation';
  }

  private targetKind(): ShareTargetKind {
    return this.isAssistantMode() ? 'assistant' : 'agent';
  }

  private machineId(): string {
    return (this.sessionRow.machine || '').trim();
  }

  private sessionId(): string {
    return (this.sessionRow.session || this.sessionRow.id || '').trim();
  }

  private resolvedManager(): string {
    const machineRow = this.model.machines.find((m: ResourceRow) => m.id === this.machineId());
    return resolveSharingManager({
      sessionManager: this.sessionRow.manager,
      machineManager: machineRow?.manager,
      rosterDefaultId: this.model.profile.manager || this.model.rosterDefaultId,
      rosterConfirmed: this.model.managers.length > 0 || !!this.model.profile.manager
    });
  }

  private shareHeaders(): Record<string, string> | undefined {
    const mgr = this.resolvedManager();
    if (!mgr) return undefined;
    const headers: Record<string, string> = {};
    headers['X-Persona-Manager'] = mgr;
    return headers;
  }

  aboutToAppear(): void {
    this.mounted = true;
    void this.initAndLoad();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.reqSeq++;
    this.previewSheetOpen = false;
    this.createdUrl = '';
  }

  private async initAndLoad(): Promise<void> {
    await this.loadStoredOpenAt();
    if (!this.mounted) return;
    await this.loadInitial();
  }

  private async loadStoredOpenAt(): Promise<void> {
    try {
      const context = this.getUIContext().getHostContext() as common.Context | undefined;
      if (!context) return;
      const store = await preferences.getPreferences(context, SHARE_OPEN_AT_STORAGE);
      if (!this.mounted) return;
      this.openAtPrefs = store;
      const stored = store.getSync(SHARE_OPEN_AT_PREFS_KEY, 'start') as string;
      const normalized = normalizeShareOpenAt(stored);
      this.defaultOpenAt = normalized;
      if (this.phase !== 'edit') {
        this.openAt = normalized;
      }
    } catch (_) {}
  }

  private async saveStoredOpenAt(next: ShareOpenAt): Promise<void> {
    const normalized = normalizeShareOpenAt(next);
    this.defaultOpenAt = normalized;
    if (!this.openAtPrefs) return;
    try {
      await this.openAtPrefs.put(SHARE_OPEN_AT_PREFS_KEY, normalized);
      await this.openAtPrefs.flush();
    } catch (_) {}
  }

  private selectOpenAt(next: ShareOpenAt): void {
    Haptics.tap();
    this.openAt = normalizeShareOpenAt(next);
    if (this.phase === 'form') {
      void this.saveStoredOpenAt(this.openAt);
    }
  }

  private shareReadGuard(): () => boolean {
    const owner = this.model;
    const seq = this.reqSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const kind = this.targetKind();
    const machine = this.machineId();
    const session = this.sessionId();
    const manager = this.resolvedManager();
    return (): boolean => this.mounted && this.reqSeq === seq && this.model === owner &&
      owner.owns(gen, scope) && this.targetKind() === kind && this.machineId() === machine &&
      this.sessionId() === session && this.resolvedManager() === manager;
  }

  private async loadInitial(): Promise<void> {
    const owner = this.model;
    this.reqSeq++;
    const mgr = this.resolvedManager();
    if (!mgr || !owner.connected || owner.demo) {
      this.phase = 'list';
      this.errorCode = owner.demo ? 'source_unsupported' : (!mgr ? 'manager_unsupported' : 'unavailable');
      return;
    }
    const fresh = this.shareReadGuard();
    this.phase = 'loading';
    this.errorCode = '';
    this.freshPreviewRequired = false;
    this.claimFeedbackKind = '';
    try {
      const catRaw = await owner.repo().call(
        shareCatalogPath(this.targetKind(), this.machineId(), this.sessionId()),
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      if (!fresh()) return;
      this.catalog = parseShareCatalog(catRaw);
      try {
        const listRaw = await owner.repo().call(
          shareListPath(this.targetKind(), this.machineId(), this.sessionId()),
          'GET',
          {},
          '',
          undefined,
          false,
          undefined,
          false,
          undefined,
          this.shareHeaders()
        );
        if (!fresh()) return;
        this.shares = parseShareListResponse(listRaw);
      } catch (_) {
        if (!fresh()) return;
        this.shares = [];
      }
      if (!this.catalog.can_share && this.catalog.can_claim && !this.isAssistantMode()) {
        this.phase = 'claim';
      } else if (this.shares.length > 0) {
        this.phase = 'list';
      } else if (this.catalog.can_share) {
        this.resetFormForCreate();
      } else {
        this.phase = 'list';
      }
    } catch (err) {
      if (!fresh()) return;
      this.errorCode = mapShareHttpCode(err as Object, this.isAssistantMode());
      this.phase = 'list';
    }
  }

  private resetFormForCreate(): void {
    this.errorCode = '';
    this.reqSeq++;
    this.preview = undefined;
    this.freshPreviewRequired = false;
    this.previewSheetOpen = false;
    this.selectionMode = 'all';
    this.fromMessageId = '';
    this.pickedMessageIds = [];
    this.includeFuture = false;
    this.showTools = false;
    this.lifetimeDays = 3;
    this.openAt = this.defaultOpenAt;
    this.httpRiskAck = false;
    this.editingShare = undefined;
    this.editingDetail = undefined;
    this.editingAgentLabel = '';
    this.editingMessages = [];
    this.editingNextCursor = null;
    this.editingRemovedIds = [];
    this.editingReplacingSelection = false;
    this.phase = 'form';
  }

  private async confirmOwnershipClaim(): Promise<void> {
    if (this.busy || this.isAssistantMode()) return;
    this.busy = true;
    this.errorCode = '';
    this.claimFeedbackKind = '';
    try {
      await this.model.repo().call(
        ownershipClaimPath(this.machineId(), this.sessionId()),
        'POST',
        buildOwnershipClaimConfirmPayload(),
        util.generateRandomUUID(),
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      Haptics.success();
      toastCenter.success(tr('share_claim_confirmed_toast'));
      await this.loadInitial();
    } catch (err) {
      Haptics.error();
      const code = mapShareHttpCode(err as Object, false);
      if (code === 'not_primary_hub' || code === 'hub_not_primary') {
        this.claimFeedbackKind = 'not_primary_hub';
      } else if (code === 'ownership_conflict' || code === 'revision_conflict') {
        this.claimFeedbackKind = 'conflict';
      } else {
        this.errorCode = code;
        this.claimFeedbackKind = 'failed';
      }
    } finally {
      this.busy = false;
    }
  }

  private currentSelection(): ShareSelection {
    if (this.selectionMode === 'from' && this.fromMessageId) {
      return { mode: 'from', from_message_id: this.fromMessageId };
    }
    if (this.selectionMode === 'individual') {
      return { mode: 'individual', message_ids: this.pickedMessageIds.slice() };
    }
    return { mode: 'all' };
  }

  private isEditingWidening(): boolean {
    if (this.phase !== 'edit' || !this.editingShare) return false;
    return isWideningShareEdit({
      target: this.editingShare,
      replacingSelection: this.editingReplacingSelection,
      includeFuture: this.includeFuture,
      showTools: this.showTools,
      targetKind: this.targetKind()
    });
  }

  private needsHttpRiskAck(): boolean {
    return requiresShareTransportAck({
      catalogRequiresAck: !!this.catalog?.requires_insecure_transport_ack,
      detailRequiresAck: !!this.editingDetail?.requires_insecure_transport_ack,
      previewRequiresAck: !!this.preview?.requires_insecure_transport_ack,
      isCreate: this.phase !== 'edit',
      isWidening: this.isEditingWidening()
    });
  }

  private transportWarningText(): string {
    return effectiveShareTransportWarning({
      previewWarning: this.preview?.transport_warning,
      detailWarning: this.editingDetail?.transport_warning,
      catalogWarning: this.catalog?.transport_warning
    }) || tr('share_transport_http_warning');
  }

  private hasValidSelection(): boolean {
    if (this.selectionMode === 'individual') return this.pickedMessageIds.length > 0;
    if (this.selectionMode === 'from') return !!this.fromMessageId;
    return true;
  }

  private canCreateNow(): boolean {
    return canSubmitShareCreate({
      busy: this.busy,
      canShare: !!this.catalog?.can_share,
      preview: this.preview,
      freshPreviewRequired: this.freshPreviewRequired,
      hasValidSelection: this.hasValidSelection(),
      needsHttpAck: this.needsHttpRiskAck(),
      httpRiskAck: this.httpRiskAck
    });
  }

  private hasPendingEditChanges(): boolean {
    const target = this.editingShare;
    if (!target) return false;
    if (this.includeFuture !== target.include_future) return true;
    if (!this.isAssistantMode() && this.showTools !== target.show_tools) return true;
    if (this.openAt !== effectiveShareOpenAt(target)) return true;
    if (this.editingRemovedIds.length > 0) return true;
    if (this.editingReplacingSelection && this.hasValidSelection()) return true;
    return false;
  }

  private canSaveEditedNow(): boolean {
    if (this.busy || !this.editingShare) return false;
    if (!this.hasPendingEditChanges()) return false;
    if (this.freshPreviewRequired && !this.preview) return false;
    if (this.preview && !this.preview.can_create) return false;
    if (this.isEditingWidening()) {
      if (this.editingDetail && !this.editingDetail.can_widen) return false;
      if (this.editingRemovedIds.length > 0) return false;
      if (this.editingReplacingSelection && !this.hasValidSelection()) return false;
    }
    if (this.needsHttpRiskAck() && !this.httpRiskAck) return false;
    return true;
  }

  private canRequestPreview(): boolean {
    if (this.busy || this.previewBusy || !this.catalog) return false;
    if (this.phase === 'edit') {
      if (!this.editingShare || this.editingRemovedIds.length > 0) return false;
      if (this.editingReplacingSelection && !this.hasValidSelection()) return false;
      return true;
    }
    return this.catalog.can_share && this.hasValidSelection();
  }

  private async openPreviewSheet(): Promise<void> {
    if (!this.canRequestPreview()) return;
    this.previewSheetOpen = true;
    await this.loadSanitizedPreview();
  }

  private async loadSanitizedPreview(): Promise<void> {
    if (!this.catalog || this.previewBusy) return;
    const current = this.shareReadGuard();
    const seq = ++this.previewSeq;
    const phase = this.phase;
    const target = phase === 'edit' ? this.editingShare : undefined;
    const fresh = (): boolean => current() && seq === this.previewSeq && this.phase === phase &&
      (!target || (target.share_id === this.editingShare?.share_id && target.revision === this.editingShare?.revision &&
        target.content_version === this.editingShare?.content_version));
    this.previewBusy = true;
    this.errorCode = '';
    try {
      const isEdit = !!target;
      const body = buildSharePreviewPayload({
        operation: isEdit ? 'update' : 'create',
        target: target,
        snapshotId: isEdit ? (this.editingReplacingSelection ? this.catalog.snapshot_id : undefined) : this.catalog.snapshot_id,
        snapshotVersion: isEdit ? (this.editingReplacingSelection ? this.catalog.snapshot_version : undefined) : this.catalog.snapshot_version,
        selection: isEdit ? (this.editingReplacingSelection ? this.currentSelection() : undefined) : this.currentSelection(),
        includeFuture: this.includeFuture,
        showTools: this.showTools,
        targetKind: this.targetKind(),
        expiresInDays: isEdit ? undefined : this.lifetimeDays,
        expiresAt: target?.expires_at
      });
      const raw = await this.model.repo().call(
        sharePreviewPath(this.targetKind(), this.machineId(), this.sessionId(), '', '', SHARE_PAGE_LIMIT, 'desc'),
        'POST',
        body,
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      if (!fresh()) return;
      this.preview = parseSharePreview(raw);
      this.freshPreviewRequired = false;
      setTimeout(() => {
        try { this.previewScroller.scrollEdge(Edge.Bottom); } catch (_) {}
      }, 60);
    } catch (err) {
      if (!fresh()) return;
      this.errorCode = mapShareHttpCode(err as Object, this.isAssistantMode());
    } finally {
      this.previewBusy = false;
    }
  }

  private async loadOlderPreviewPage(): Promise<void> {
    if (!this.preview || !this.preview.next_cursor || this.previewLoadingMore) return;
    const current = this.shareReadGuard();
    const previous = this.preview;
    const fresh = (): boolean => current() && previous === this.preview;
    this.previewLoadingMore = true;
    try {
      const raw = await this.model.repo().call(
        sharePreviewPath(
          this.targetKind(),
          this.machineId(),
          this.sessionId(),
          this.preview.preview_id,
          this.preview.next_cursor,
          SHARE_PAGE_LIMIT,
          'desc'
        ),
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      if (!fresh()) return;
      const nextPage = parseSharePreview(raw);
      if (nextPage.preview_id && nextPage.preview_id !== previous.preview_id) return;
      this.preview = mergePreviewPage(previous, nextPage);
    } catch (err) {
      if (!fresh()) return;
      this.errorCode = mapShareHttpCode(err as Object, this.isAssistantMode());
    } finally {
      this.previewLoadingMore = false;
    }
  }

  private async loadMoreCatalog(): Promise<void> {
    if (!this.catalog || !this.catalog.next_cursor || this.busy) return;
    const current = this.shareReadGuard();
    const previous = this.catalog;
    const fresh = (): boolean => current() && previous === this.catalog;
    this.busy = true;
    try {
      const raw = await this.model.repo().call(
        shareCatalogPath(this.targetKind(), this.machineId(), this.sessionId(), this.catalog.snapshot_id, this.catalog.next_cursor),
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      if (!fresh()) return;
      const next = parseShareCatalog(raw);
      if (next.snapshot_id !== previous.snapshot_id || next.snapshot_version !== previous.snapshot_version) return;
      this.catalog = appendShareCatalogPage(previous, next);
    } catch (err) {
      if (!fresh()) return;
      this.errorCode = mapShareHttpCode(err as Object, this.isAssistantMode());
    } finally {
      this.busy = false;
    }
  }

  private async createShareLink(): Promise<void> {
    if (!this.catalog || !this.canCreateNow()) return;
    this.busy = true;
    this.errorCode = '';
    try {
      const payload = buildShareCreatePayload({
        clientRequestId: util.generateRandomUUID(),
        machineId: this.machineId(),
        sessionId: this.sessionId(),
        snapshotId: this.catalog.snapshot_id,
        snapshotVersion: this.catalog.snapshot_version,
        selection: this.currentSelection(),
        includeFuture: this.catalog.can_include_future ? this.includeFuture : false,
        showTools: this.showTools,
        openAt: this.openAt,
        targetKind: this.targetKind(),
        expiresInDays: this.lifetimeDays,
        insecureTransportAck: this.needsHttpRiskAck() ? this.httpRiskAck : false,
        previewId: this.preview?.preview_id,
        policyVersion: this.preview?.policy_version
      });
      void this.saveStoredOpenAt(this.openAt);
      const res = await this.model.repo().call(
        shareBasePath(this.targetKind()),
        'POST',
        payload,
        util.generateRandomUUID(),
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      const parsed = parseShareMetadata(Wire.object(res, 'share'));
      const url = Wire.text(res, 'public_url', Wire.text(res, 'url', parsed.public_url || ''));
      const share: ShareMetadata = withSharePublicUrl(parsed, url);
      const redactedLog = redactedCreateSummary(share.share_id, url);
      if (!url && redactedLog) {
        this.errorCode = 'invalid_response';
        return;
      }
      this.createdShare = share;
      this.createdUrl = url;
      this.freshPreviewRequired = false;
      this.previewSheetOpen = false;
      this.shares = [share].concat(this.shares.filter((item: ShareMetadata) => item.share_id !== share.share_id));
      this.phase = 'created';
      Haptics.success();
    } catch (err) {
      Haptics.error();
      const errObj = err as Object;
      const code = mapShareHttpCode(errObj, this.isAssistantMode());
      this.errorCode = code;
      if (isPreCommitShareRefusal(errObj, this.isAssistantMode())) {
        this.freshPreviewRequired = true;
        this.preview = undefined;
        this.httpRiskAck = false;
        this.previewSheetOpen = false;
      }
    } finally {
      this.busy = false;
    }
  }

  private async openEditShare(item: ShareMetadata): Promise<void> {
    this.editingShare = item;
    this.editingDetail = undefined;
    this.editingAgentLabel = '';
    this.editingMessages = [];
    this.editingNextCursor = null;
    this.editingRemovedIds = [];
    this.editingReplacingSelection = false;
    this.selectionMode = 'all';
    this.fromMessageId = '';
    this.pickedMessageIds = [];
    this.includeFuture = item.include_future;
    this.showTools = item.show_tools;
    this.openAt = effectiveShareOpenAt(item);
    this.httpRiskAck = false;
    this.freshPreviewRequired = false;
    this.preview = undefined;
    this.errorCode = '';
    this.phase = 'edit';
    void this.loadEditDetails(item);
  }

  private async loadEditDetails(target: ShareMetadata): Promise<void> {
    this.reqSeq++;
    const current = this.shareReadGuard();
    const fresh = (): boolean => current() && this.phase === 'edit' && this.editingShare?.share_id === target.share_id;
    try {
      const rawDetail = await this.model.repo().call(
        shareDetailPath(this.targetKind(), target.share_id),
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      if (!fresh()) return;
      const detail = parseShareDetailResponse(rawDetail);
      if (detail.share.share_id !== target.share_id) return;
      const mergedShare: ShareMetadata = withSharePublicUrl(detail.share, target.public_url);
      this.editingDetail = detail;
      this.editingShare = mergedShare;
      this.includeFuture = mergedShare.include_future;
      this.showTools = mergedShare.show_tools;
      this.openAt = effectiveShareOpenAt(mergedShare);
      this.shares = this.shares.map((s: ShareMetadata) => s.share_id === mergedShare.share_id ? mergedShare : s);
    } catch (_) {}

    if (!fresh()) return;
    try {
      const rawPage = await this.model.repo().call(
        shareMessagesPath(this.targetKind(), target.share_id),
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      if (!fresh()) return;
      const page = parseShareMessagePage(rawPage);
      if (page.revision !== this.editingShare?.revision || page.content_version !== this.editingShare?.content_version) {
        this.errorCode = 'revision_conflict';
        return;
      }
      this.editingAgentLabel = page.agent_label || '';
      this.editingMessages = page.messages.slice();
      this.editingNextCursor = page.next_cursor;
    } catch (_) {}
  }

  private async loadMoreEditMessages(): Promise<void> {
    if (!this.editingShare || !this.editingNextCursor || this.editLoadingMore) return;
    const current = this.shareReadGuard();
    const target = this.editingShare;
    const fresh = (): boolean => current() && this.phase === 'edit' && this.editingShare?.share_id === target.share_id;
    this.editLoadingMore = true;
    try {
      const raw = await this.model.repo().call(
        shareMessagesPath(this.targetKind(), this.editingShare.share_id, this.editingNextCursor),
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      if (!fresh()) return;
      const page = parseShareMessagePage(raw);
      if (page.revision !== this.editingShare?.revision || page.content_version !== this.editingShare?.content_version) {
        this.errorCode = 'revision_conflict';
        return;
      }
      this.editingAgentLabel = this.editingAgentLabel || page.agent_label || '';
      const seen = new Set<string>(this.editingMessages.map((m: PublicShareMessage) => m.message_id));
      const appended = page.messages.filter((m: PublicShareMessage) => !seen.has(m.message_id));
      this.editingMessages = this.editingMessages.concat(appended);
      this.editingNextCursor = page.next_cursor;
    } catch (err) {
      if (!fresh()) return;
      this.errorCode = mapShareHttpCode(err as Object, this.isAssistantMode());
    } finally {
      this.editLoadingMore = false;
    }
  }

  private async saveEditedShare(): Promise<void> {
    const share = this.editingShare;
    if (!share || !this.canSaveEditedNow()) return;
    this.busy = true;
    this.errorCode = '';
    try {
      const widening = this.isEditingWidening();
      const replacing = this.editingReplacingSelection && !!this.catalog;
      const body = buildSharePatchPayload({
        expectedRevision: share.revision,
        expectedContentVersion: widening ? share.content_version : undefined,
        includeFuture: this.includeFuture,
        showTools: this.showTools,
        openAt: this.openAt,
        targetKind: this.targetKind(),
        removeMessageIds: !replacing && this.editingRemovedIds.length > 0 ? this.editingRemovedIds : undefined,
        snapshotId: replacing ? this.catalog!.snapshot_id : undefined,
        snapshotVersion: replacing ? this.catalog!.snapshot_version : undefined,
        selection: replacing ? this.currentSelection() : undefined,
        insecureTransportAck: this.needsHttpRiskAck() && this.httpRiskAck,
        previewId: this.preview?.preview_id,
        policyVersion: this.preview?.policy_version
      });
      const res = await this.model.repo().call(
        shareBasePath(this.targetKind(), share.share_id),
        'PATCH',
        body,
        util.generateRandomUUID(),
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      const parsed = parseShareMetadata(Wire.object(res, 'share'));
      const updated: ShareMetadata = withSharePublicUrl(parsed, share.public_url);
      this.shares = this.shares.map((item: ShareMetadata) => item.share_id === updated.share_id ? updated : item);
      this.editingShare = undefined;
      this.editingDetail = undefined;
      this.freshPreviewRequired = false;
      this.previewSheetOpen = false;
      this.phase = 'list';
      Haptics.success();
      toastCenter.success(tr('share_saved_toast'));
    } catch (err) {
      Haptics.error();
      const errObj = err as Object;
      this.errorCode = mapShareHttpCode(errObj, this.isAssistantMode());
      if (isPreCommitShareRefusal(errObj, this.isAssistantMode())) {
        this.freshPreviewRequired = true;
        this.preview = undefined;
        this.httpRiskAck = false;
        this.previewSheetOpen = false;
      }
    } finally {
      this.busy = false;
    }
  }

  private async issueCopyableLink(share: ShareMetadata): Promise<void> {
    if (this.issuingLinkShareId || share.status !== 'active') return;
    this.issuingLinkShareId = share.share_id;
    this.errorCode = '';
    try {
      const raw = await this.model.repo().call(
        shareIssueLinkPath(this.targetKind(), share.share_id),
        'POST',
        {},
        util.generateRandomUUID(),
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      const issued = parseShareIssueLinkResponse(raw);
      this.shares = mergeExistingShareLink(this.shares, share.share_id, issued);
      if (this.editingShare && this.editingShare.share_id === share.share_id) {
        const nextEditing = this.shares.find((item: ShareMetadata) => item.share_id === share.share_id);
        if (nextEditing) this.editingShare = nextEditing;
      }
      this.copyableReadyShareId = share.share_id;
      Haptics.success();
    } catch (err) {
      if (isMissingShareEndpointError(err as Object)) {
        // Older Hub without `POST .../{id}/link` degrades quietly without an error banner.
        this.linkRecoveryUnsupported = true;
      } else {
        Haptics.error();
        this.errorCode = mapShareHttpCode(err as Object, this.isAssistantMode());
      }
    } finally {
      this.issuingLinkShareId = '';
    }
  }

  private confirmRevokeShare(share: ShareMetadata): void {
    this.getUIContext().showAlertDialog({
      title: tr('share_revoke_confirm_title'),
      message: tr('share_revoke_confirm_body'),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('share_revoke_action'),
        fontColor: Colors.danger,
        action: () => { void this.revokeShare(share); }
      }
    });
  }

  private async revokeShare(share: ShareMetadata): Promise<void> {
    if (this.busy) return;
    this.busy = true;
    try {
      await this.model.repo().call(
        shareBasePath(this.targetKind(), share.share_id),
        'DELETE',
        Wire.payload(['expected_revision'], [share.revision]),
        util.generateRandomUUID(),
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.shareHeaders()
      );
      Haptics.success();
      toastCenter.success(tr('share_revoked_toast'));
      await this.loadInitial();
    } catch (err) {
      Haptics.error();
      this.errorCode = mapShareHttpCode(err as Object, this.isAssistantMode());
    } finally {
      this.busy = false;
    }
  }

  private copyUrlText(url: string): void {
    const clean = (url || '').trim();
    if (!clean) return;
    try {
      pasteboard.getSystemPasteboard().setData(
        pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, clean)
      ).then(() => {
        Haptics.success();
        toastCenter.success(tr('share_link_copied'));
      }).catch(() => {});
    } catch (_) {}
  }

  private async shareUrlViaSystem(url: string): Promise<void> {
    const clean = (url || '').trim();
    if (!clean) return;
    const context = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
    if (!context) {
      this.copyUrlText(clean);
      return;
    }
    try {
      const record: systemShare.SharedRecord = {
        utd: uniformTypeDescriptor.UniformDataType.PLAIN_TEXT,
        content: clean
      };
      await new systemShare.ShareController(new systemShare.SharedData(record)).show(context, {});
      Haptics.success();
    } catch (_) {
      this.copyUrlText(clean);
    }
  }

  private openSafeUrl(rawUrl: string): void {
    if (!isSafeShareLink(rawUrl)) return;
    const host = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
    host?.openLink(rawUrl).catch(() => {});
  }

  private guidance(): ShareGuidance {
    const blockingCode = this.errorCode ||
      (this.preview && !this.preview.can_create ? (this.preview.reason || '') : (this.catalog && !this.catalog.can_share ? (this.catalog.reason || '') : ''));
    return resolveShareGuidance(blockingCode, !!this.catalog?.can_claim, this.isAssistantMode());
  }

  private isStaleSnapshotError(): boolean {
    return this.errorCode === 'revision_conflict' || this.errorCode === 'snapshot_expired' || this.errorCode === 'stale_snapshot';
  }

  private omissionItems(): ShareOmissionDisplayItem[] {
    if (this.preview) {
      return mergeShareOmissionItems(this.preview.omissions, this.preview.omission_counts);
    }
    if (this.catalog) {
      return mergeShareOmissionItems(this.catalog.omissions, this.catalog.omission_counts);
    }
    return [];
  }

  private omissionDisplayText(item: ShareOmissionDisplayItem): string {
    const label = tr(omissionLabelKey(item.category));
    if (item.count > 0) {
      return tr('share_omit_count_item').replace('{label}', label).replace('{count}', String(item.count));
    }
    return label;
  }

  private recentSummaryMessages(): PublicShareMessage[] {
    return compactSummaryRecentMessages(this.catalog);
  }

  private summaryTimeRangeText(): string {
    if (!this.catalog) return '';
    return formatShareTimeRange(this.catalog.first_message_at, this.catalog.last_message_at);
  }

  private pausedNoticeText(pauseReason: string | null): string {
    const r = (pauseReason || '').toLowerCase();
    if (r.includes('clear')) return tr('share_paused_cleared_notice');
    if (r.includes('rewind') || r.includes('edit')) return tr('share_paused_rewound_notice');
    return tr('share_paused_other_notice');
  }

  private roleLabel(role: string, agentLabel?: string): string {
    if (role === 'user') return tr('share_role_you');
    if (role === 'system') return tr('share_role_system');
    if (this.targetKind() === 'assistant') return agentLabel?.trim() || tr('persona');
    return tr('share_role_assistant');
  }

  private shareTone(status: string): PersonaStatusTone {
    if (status === 'active') return 'unread';
    if (status === 'revoked') return 'danger';
    return 'neutral';
  }

  private invalidateSanitizedPreview(): void {
    this.previewSeq++;
    if (this.preview !== undefined) {
      this.freshPreviewRequired = true;
    }
    this.preview = undefined;
  }

  private togglePickedMessage(messageId: string): void {
    this.invalidateSanitizedPreview();
    if (this.pickedMessageIds.includes(messageId)) {
      this.pickedMessageIds = this.pickedMessageIds.filter((id: string) => id !== messageId);
    } else {
      this.pickedMessageIds = this.pickedMessageIds.concat([messageId]);
    }
  }

  private toggleEditRemoveMessage(messageId: string): void {
    // Removals use sealed message IDs and are excluded from preview policy. Ignore late reads,
    // but keep any existing preview requirement intact until a policy change or a new preview.
    this.previewSeq++;
    if (this.editingRemovedIds.includes(messageId)) {
      this.editingRemovedIds = this.editingRemovedIds.filter((id: string) => id !== messageId);
    } else {
      this.editingRemovedIds = this.editingRemovedIds.concat([messageId]);
    }
  }

  private executionSummaryText(exec: PublicShareExecution): string {
    const parts: string[] = [];
    if (exec.name) parts.push(exec.name);
    if (exec.arguments) parts.push(exec.arguments);
    if (exec.text) parts.push(exec.text);
    if (exec.results && exec.results.length > 0) parts.push(exec.results.join('\n'));
    return sanitizeShareMarkdown(parts.join('\n'));
  }

  @Builder guidanceCard(g: ShareGuidance) {
    Column({ space: Tokens.spaceS }) {
      Text(tr(g.titleKey))
        .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('cardTitle'))
        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
        .fontWeight(FontWeight.Medium)
        .fontColor(Colors.ink)
      Text(tr(g.bodyKey))
        .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
        .fontColor(Colors.secondary)
      if (g.actionHintKey) {
        Text(tr(g.actionHintKey))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.link)
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
    .id('agent_share.guidance')
  }

  @Builder shareLinkControl(shareId: string, url: string | undefined, status: string, allowIssue: boolean) {
    if (url) {
      Column({ space: Tokens.spaceS }) {
        Text(url)
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.link)
          .copyOption(CopyOptions.LocalDevice)
          .padding(Tokens.spaceM)
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
          .width('100%')
          .id('agent_share.url.' + shareId)
        if (this.copyableReadyShareId === shareId) {
          Text(tr('share_copyable_link_ready_notice'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.positive)
            .width('100%')
        }
        Row({ space: Tokens.spaceS }) {
          Button(tr('share_copy_link'), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .onClick(() => this.copyUrlText(url))
            .id('agent_share.copy.' + shareId)
          Button(tr('share_action_share'), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .onClick(() => { void this.shareUrlViaSystem(url); })
            .id('agent_share.share.' + shareId)
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
    } else if (allowIssue && status === 'active' && !this.linkRecoveryUnsupported) {
      Column({ space: Tokens.spaceXs }) {
        Text(tr('share_copyable_link_prompt'))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
        Button(tr(this.issuingLinkShareId === shareId ? 'share_getting_copyable_link' : 'share_get_copyable_link'), { type: ButtonType.Capsule })
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(Colors.control)
          .fontColor(Colors.ink)
          .enabled(this.issuingLinkShareId === '')
          .onClick(() => {
            const target = this.shares.find((item: ShareMetadata) => item.share_id === shareId) || this.editingShare;
            if (target) void this.issueCopyableLink(target);
          })
          .id('agent_share.issue_link.' + shareId)
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
    }
  }

  @Builder openAtPicker() {
    Column({ space: Tokens.spaceXs }) {
      PersonaSectionLabel({ text: tr('share_open_at_heading') })
      Row({ space: Tokens.spaceXs }) {
        Button(tr('share_open_at_start'), { type: ButtonType.Capsule })
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .constraintSize({ minHeight: Tokens.controlBar })
          .layoutWeight(1)
          .backgroundColor(this.openAt === 'start' ? Colors.action : Colors.control)
          .fontColor(this.openAt === 'start' ? Colors.onAction : Colors.ink)
          .accessibilitySelected(this.openAt === 'start')
          .onClick(() => this.selectOpenAt('start'))
          .id('agent_share.open_at.start')
        Button(tr('share_open_at_latest'), { type: ButtonType.Capsule })
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .constraintSize({ minHeight: Tokens.controlBar })
          .layoutWeight(1)
          .backgroundColor(this.openAt === 'latest' ? Colors.action : Colors.control)
          .fontColor(this.openAt === 'latest' ? Colors.onAction : Colors.ink)
          .accessibilitySelected(this.openAt === 'latest')
          .onClick(() => this.selectOpenAt('latest'))
          .id('agent_share.open_at.latest')
      }.width('100%')
      Text(tr('share_open_at_hint'))
        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary)
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
  }

  @Builder httpRiskBanner() {
    if (this.needsHttpRiskAck()) {
      Row({ space: Tokens.spaceS }) {
        Toggle({ type: ToggleType.Checkbox, isOn: this.httpRiskAck })
          .onChange((v: boolean) => { this.httpRiskAck = v; })
          .id('agent_share.http_ack')
        Text(this.transportWarningText())
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(Colors.working)
          .layoutWeight(1)
      }
      .width('100%')
      .constraintSize({ minHeight: Tokens.touch })
      .padding(Tokens.spaceM)
      .backgroundColor(Colors.workingWash)
      .borderRadius(Tokens.radiusControl)
      .id('agent_share.http_warning')
    }
  }

  @Builder omissionsSummaryCard() {
    if (this.omissionItems().length > 0) {
      Column({ space: Tokens.spaceXs }) {
        Text(tr('share_omissions_intro'))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(6), cross: LengthMetrics.vp(6) } }) {
          ForEach(this.omissionItems(), (item: ShareOmissionDisplayItem) => {
            Text(this.omissionDisplayText(item))
              .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('badge'))
              .maxFontScale(Tokens.typeMaxScale('badge'))
              .fontColor(Colors.secondary)
              .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.fine, bottom: Tokens.fine })
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusCapsule)
          }, (item: ShareOmissionDisplayItem) => item.category + ':' + String(item.count))
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding(Tokens.spaceM)
      .backgroundColor(Colors.surface)
      .borderRadius(PhoneStyle.cardRadius)
      .id('agent_share.omissions')
    }
  }

  @Builder messageSelectorRows() {
    if (this.catalog && this.selectionMode !== 'all') {
      Column({ space: Tokens.spaceXs }) {
        ForEach(this.catalog.messages.slice(), (m: PublicShareMessage) => {
          Button({ type: ButtonType.Normal }) {
            Row({ space: Tokens.spaceS }) {
              Text(this.roleLabel(m.role, this.catalog?.agent_label))
                .constraintSize({ maxWidth: '45%' })
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('badge'))
                .maxFontScale(Tokens.typeMaxScale('badge'))
                .fontColor(Colors.secondary)
              Column() {
                MarkdownText({
                  text: compactShareExcerpt(m.text),
                  compact: true,
                  fixedType: true,
                  nativeTextSelection: false,
                  outward: true,
                  linksEnabled: false
                })
              }
              .layoutWeight(1)
              .alignItems(HorizontalAlign.Start)
              if (this.selectionMode === 'from' && this.fromMessageId === m.message_id || this.selectionMode === 'individual' && this.pickedMessageIds.includes(m.message_id)) {
                SymbolGlyph(Symbols.check).fontSize('14vp').fontColor([Colors.action])
              }
            }
            .width('100%')
            .padding(Tokens.spaceS)
            .alignItems(VerticalAlign.Center)
          }
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
          .constraintSize({ minHeight: Tokens.touch })
          .enabled(m.selectable !== false)
          .hitTestBehavior(HitTestMode.Block)
          .accessibilityText(this.roleLabel(m.role, this.catalog?.agent_label) + ': ' + compactShareSnippet(m.text))
          .onClick(() => {
            if (this.selectionMode === 'from') {
              this.fromMessageId = m.message_id;
              this.invalidateSanitizedPreview();
            } else {
              this.togglePickedMessage(m.message_id);
            }
          })
          .id('agent_share.pick.' + m.message_id)
        }, (m: PublicShareMessage) => m.message_id)
        if (this.catalog.next_cursor) {
          Button(tr('share_load_more_messages'), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .constraintSize({ minHeight: Tokens.controlBar })
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .enabled(!this.busy)
            .onClick(() => { void this.loadMoreCatalog(); })
            .id('agent_share.catalog_more')
        }
      }.width('100%')
    }
  }

  @Builder selectionScopeCard() {
    Column({ space: Tokens.spaceS }) {
      PersonaSectionLabel({ text: tr('share_selection_heading') })
      Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
        ForEach(['all', 'from', 'individual'] as ShareSelectionMode[], (mode: ShareSelectionMode) => {
          Button(tr('share_mode_' + mode), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceS, right: Tokens.spaceS })
            .flexGrow(1)
            .backgroundColor(this.selectionMode === mode ? Colors.action : Colors.control)
            .fontColor(this.selectionMode === mode ? Colors.onAction : Colors.ink)
            .onClick(() => {
              this.selectionMode = mode;
              this.invalidateSanitizedPreview();
            })
            .id('agent_share.mode.' + mode)
        }, (mode: ShareSelectionMode) => mode)
      }.width('100%')
      this.messageSelectorRows()
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
  }

  @Builder previewSheetBuilder() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr('share_preview_sheet_title'),
        closeIdentity: 'agent_share.preview.close',
        onClose: () => { this.previewSheetOpen = false; }
      })
      if (this.preview) {
        Row({ space: Tokens.spaceS }) {
          Text(
            tr('share_preview_summary')
              .replace('{selected}', String(this.preview.selected_count))
              .replace('{omitted}', String(this.preview.omitted_count))
          )
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .fontFeature(Tokens.tabularNumerals)
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.spaceS })
      }
      Divider().strokeWidth(Tokens.divider).color(Colors.divider)
      if (this.previewBusy && !this.preview) {
        Column() {
          LoadingProgress().width(28).height(28)
        }
        .width('100%')
        .layoutWeight(1)
        .justifyContent(FlexAlign.Center)
      } else if (!this.preview || this.preview.messages.length === 0) {
        Column() {
          Text(tr('share_preview_empty'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
        }
        .width('100%')
        .layoutWeight(1)
        .justifyContent(FlexAlign.Center)
        .padding(Tokens.spaceL)
      } else {
        Scroll(this.previewScroller) {
          Column({ space: Tokens.spaceS }) {
            if (this.preview.next_cursor) {
              Button(tr(this.previewLoadingMore ? 'share_preview_loading_older' : 'share_preview_load_older'), { type: ButtonType.Capsule })
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .constraintSize({ minHeight: Tokens.touch })
                .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
                .backgroundColor(Colors.control)
                .fontColor(Colors.ink)
                .enabled(!this.previewLoadingMore)
                .onClick(() => { void this.loadOlderPreviewPage(); })
                .id('agent_share.preview.load_older')
            }
            ForEach(this.preview.messages.slice(), (m: PublicShareMessage) => {
              Column({ space: Tokens.spaceXs }) {
                Row({ space: Tokens.spaceS }) {
                  Text(this.roleLabel(m.role, this.preview?.agent_label))
                    .constraintSize({ maxWidth: '45%' })
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                    .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('badge'))
                    .maxFontScale(Tokens.typeMaxScale('badge'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(m.role === 'user' ? Colors.link : Colors.secondary)
                  if (m.created_at) {
                    Text(formatShareTimeRange(m.created_at, m.created_at))
                      .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('badge'))
                      .maxFontScale(Tokens.typeMaxScale('badge'))
                      .fontColor(Colors.tertiary)
                  }
                }.width('100%')
                if (m.text) {
                  MarkdownText({
                    text: sanitizeShareMarkdown(m.text),
                    compact: false,
                    fixedType: true,
                    nativeTextSelection: false,
                    outward: true,
                    linksEnabled: true,
                    onLink: (address: string): void => this.openSafeUrl(address)
                  })
                }
                if (m.execution && m.execution.length > 0) {
                  ForEach(m.execution.slice(), (exec: PublicShareExecution, idx: number) => {
                    Column({ space: 2 }) {
                      MarkdownText({
                        text: this.executionSummaryText(exec),
                        compact: true,
                        fixedType: true,
                        nativeTextSelection: false,
                        outward: true,
                        linksEnabled: true,
                        onLink: (address: string): void => this.openSafeUrl(address)
                      })
                    }
                    .width('100%')
                    .padding(Tokens.spaceXs)
                    .backgroundColor(Colors.control)
                    .borderRadius(Tokens.radiusControl)
                  }, (exec: PublicShareExecution, idx: number) => (exec.tool_id || exec.kind) + ':' + String(idx))
                }
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            }, (m: PublicShareMessage) => m.message_id)
          }
          .width('100%')
          .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceM, bottom: Tokens.spaceXl })
        }
        .width('100%')
        .layoutWeight(1)
        .scrollBar(BarState.Auto)
        .id('agent_share.preview.scroll')
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('agent_share.preview.sheet')
  }

  build() {
    Column({ space: 0 }) {
      PersonaSheetHeader({
        title: tr(
          this.phase === 'edit'
            ? 'share_edit_heading'
            : (this.isAssistantMode() ? 'assistant_share_title' : 'agent_share_title')
        ),
        closeIdentity: 'agent_share.close',
        onClose: () => this.onClose()
      })

      Scroll() {
        Column({ space: Tokens.spaceM }) {
          if (this.phase === 'loading') {
            Row() { LoadingProgress().width(28).height(28) }.width('100%').justifyContent(FlexAlign.Center).padding(Tokens.spaceXl)
          } else if (this.phase === 'created' && this.createdUrl) {
            Column({ space: Tokens.spaceM }) {
              PersonaSectionLabel({ text: tr('share_created_heading') })
              Text(tr('share_created_recoverable_notice'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
              this.shareLinkControl(this.createdShare?.share_id || 'created', this.createdUrl, 'active', false)
              Button(tr('done'), { type: ButtonType.Capsule })
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .constraintSize({ minHeight: Tokens.touch })
                .width('100%')
                .backgroundColor(Colors.control)
                .fontColor(Colors.ink)
                .onClick(() => { this.createdUrl = ''; this.errorCode = ''; this.phase = 'list'; })
                .id('agent_share.created_done')
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
          } else if (this.phase === 'claim' && !this.isAssistantMode()) {
            Column({ space: Tokens.spaceM }) {
              Column({ space: Tokens.spaceS }) {
                Text(tr('share_claim_candidate_title'))
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                Text(tr('share_claim_candidate_body'))
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
                  .fontColor(Colors.secondary)
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceL)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
              .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
              if (this.claimFeedbackKind === 'not_primary_hub') {
                Text(tr('share_claim_primary_hub_notice'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.working)
              } else if (this.claimFeedbackKind === 'conflict') {
                Text(tr('share_claim_conflict_notice'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.danger)
              } else if (this.guidance().blocking && this.errorCode) {
                this.guidanceCard(this.guidance())
              }
              Button(tr('share_claim_candidate_action'), { type: ButtonType.Capsule })
                .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                .constraintSize({ minHeight: Tokens.touch })
                .width('100%')
                .backgroundColor(Colors.action)
                .fontColor(Colors.onAction)
                .enabled(!this.busy)
                .onClick(() => { void this.confirmOwnershipClaim(); })
                .id('agent_share.claim.confirm')
            }
          } else if (this.phase === 'form' && this.catalog) {
            if (this.isStaleSnapshotError()) {
              Column({ space: Tokens.spaceS }) {
                Text(tr('share_stale_refresh_notice'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.danger)
                Button(tr('refresh'), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.ink)
                  .onClick(() => { void this.loadInitial(); })
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.dangerWash)
              .borderRadius(Tokens.radiusControl)
            } else if (this.guidance().kind !== 'none') {
              this.guidanceCard(this.guidance())
            }

            // Compact one-screen summary card (#25560)
            Column({ space: Tokens.spaceS }) {
              PersonaSectionLabel({
                text: tr('share_summary_heading'),
                trailing: tr('share_item_messages').replace('{count}', String(this.catalog.total_messages))
              })
              if (this.summaryTimeRangeText()) {
                Text(this.summaryTimeRangeText())
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .id('agent_share.summary.range')
              }
              Text(tr(this.isAssistantMode() ? 'share_privacy_notice_with_tools' : 'share_privacy_notice_compact'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
              if (this.catalog.automated_summary_warning) {
                Text(tr('share_automated_summary_warning'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.working)
              }
              if (this.recentSummaryMessages().length > 0) {
                Column({ space: Tokens.spaceXs }) {
                  Text(tr('share_summary_recent_heading'))
                    .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('badge'))
                    .maxFontScale(Tokens.typeMaxScale('badge'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.secondary)
                  ForEach(this.recentSummaryMessages(), (m: PublicShareMessage) => {
                    Row({ space: Tokens.spaceXs }) {
                      Text(this.roleLabel(m.role, this.catalog?.agent_label))
                        .constraintSize({ maxWidth: '45%' })
                        .maxLines(1)
                        .textOverflow({ overflow: TextOverflow.Ellipsis })
                        .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('badge'))
                        .maxFontScale(Tokens.typeMaxScale('badge'))
                        .fontColor(m.role === 'user' ? Colors.link : Colors.secondary)
                      Text(compactShareSnippet(m.text))
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.ink)
                        .maxLines(1)
                        .textOverflow({ overflow: TextOverflow.Ellipsis })
                        .layoutWeight(1)
                    }.width('100%').alignItems(VerticalAlign.Center)
                  }, (m: PublicShareMessage) => 'recent:' + m.message_id)
                }
                .width('100%')
                .padding(Tokens.spaceS)
                .backgroundColor(Colors.control)
                .borderRadius(Tokens.radiusControl)
                .id('agent_share.summary.recent')
              }
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            .id('agent_share.summary')

            this.omissionsSummaryCard()

            // Selection scope
            this.selectionScopeCard()

            // Policy, open_at (#25568), and inline HTTP warning (#25543)
            Column({ space: Tokens.spaceS }) {
              PersonaSectionLabel({ text: tr('share_lifetime_heading') })
              Flex({ wrap: FlexWrap.Wrap, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                ForEach([1, 3, 7, 30] as ShareLifetimeDays[], (days: ShareLifetimeDays) => {
                  Button(tr('share_days_' + String(days)), { type: ButtonType.Capsule })
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceS, right: Tokens.spaceS })
                    .flexGrow(1)
                    .backgroundColor(this.lifetimeDays === days ? Colors.action : Colors.control)
                    .fontColor(this.lifetimeDays === days ? Colors.onAction : Colors.ink)
                    .onClick(() => { this.lifetimeDays = days; this.invalidateSanitizedPreview(); })
                    .id('agent_share.days.' + String(days))
                }, (days: ShareLifetimeDays) => String(days))
              }.width('100%')

              this.openAtPicker()

              if (this.catalog.can_include_future) {
                Row() {
                  Text(tr('share_include_future'))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.ink)
                    .layoutWeight(1)
                  Toggle({ type: ToggleType.Switch, isOn: this.includeFuture })
                    .onChange((v: boolean) => { this.includeFuture = v; this.invalidateSanitizedPreview(); })
                    .id('agent_share.include_future')
                }.width('100%').constraintSize({ minHeight: Tokens.touch })
              }
              if (!this.isAssistantMode()) {
                Row() {
                  Text(tr('share_show_tools'))
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.ink)
                    .layoutWeight(1)
                  Toggle({ type: ToggleType.Switch, isOn: this.showTools })
                    .onChange((v: boolean) => { this.showTools = v; this.invalidateSanitizedPreview(); })
                    .id('agent_share.show_tools')
                }.width('100%').constraintSize({ minHeight: Tokens.touch })
              }
              this.httpRiskBanner()
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)

            if (this.shares.length > 0) {
              Button(tr('share_existing_links_heading'), { type: ButtonType.Capsule })
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .constraintSize({ minHeight: Tokens.controlBar })
                .backgroundColor(Colors.control)
                .fontColor(Colors.ink)
                .onClick(() => { this.errorCode = ''; this.phase = 'list'; })
                .id('agent_share.back_to_list')
            }
          } else if (this.phase === 'edit' && this.editingShare) {
            Column({ space: Tokens.spaceM }) {
              if (this.guidance().kind !== 'none' && (this.errorCode || this.guidance().blocking)) {
                this.guidanceCard(this.guidance())
              }
              Column({ space: Tokens.spaceS }) {
                Row({ space: Tokens.spaceS }) {
                  Text(tr('share_item_messages').replace('{count}', String(this.editingShare.selection.count)))
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(Colors.ink)
                    .layoutWeight(1)
                  PersonaStatusPill({
                    label: tr('share_status_' + this.editingShare.status),
                    tone: this.shareTone(this.editingShare.status)
                  })
                }.width('100%')
                if (this.editingShare.publication_status === 'paused') {
                  Text(this.pausedNoticeText(this.editingShare.pause_reason))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.working)
                    .width('100%')
                }
                this.shareLinkControl(
                  this.editingShare.share_id,
                  this.editingShare.public_url,
                  this.editingShare.status,
                  true
                )
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceL)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)

              Column({ space: Tokens.spaceS }) {
                this.openAtPicker()
                if (this.catalog?.can_include_future || this.editingShare.include_future) {
                  Row() {
                    Text(tr('share_include_future'))
                      .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontColor(Colors.ink)
                      .layoutWeight(1)
                    Toggle({ type: ToggleType.Switch, isOn: this.includeFuture })
                      .onChange((v: boolean) => { this.includeFuture = v; this.invalidateSanitizedPreview(); })
                      .id('agent_share.edit.include_future')
                  }.width('100%').constraintSize({ minHeight: Tokens.touch })
                }
                if (!this.isAssistantMode()) {
                  Row() {
                    Text(tr('share_show_tools'))
                      .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontColor(Colors.ink)
                      .layoutWeight(1)
                    Toggle({ type: ToggleType.Switch, isOn: this.showTools })
                      .onChange((v: boolean) => { this.showTools = v; this.invalidateSanitizedPreview(); })
                      .id('agent_share.edit.show_tools')
                  }.width('100%').constraintSize({ minHeight: Tokens.touch })
                }
                this.httpRiskBanner()
              }
              .width('100%')
              .alignItems(HorizontalAlign.Start)
              .padding(Tokens.spaceL)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)

              if (this.editingReplacingSelection && this.catalog) {
                Column({ space: Tokens.spaceS }) {
                  Text(tr('share_replace_mode_hint'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.working)
                    .width('100%')
                  this.selectionScopeCard()
                  Button(tr('cancel'), { type: ButtonType.Capsule })
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .backgroundColor(Colors.control)
                    .fontColor(Colors.ink)
                    .onClick(() => {
                      this.editingReplacingSelection = false;
                      this.invalidateSanitizedPreview();
                    })
                    .id('agent_share.edit.cancel_replace')
                }
                .width('100%')
                .alignItems(HorizontalAlign.Start)
              } else if (this.editingMessages.length > 0) {
                Column({ space: Tokens.spaceS }) {
                  Row({ space: Tokens.spaceS }) {
                    PersonaSectionLabel({ text: tr('share_sealed_messages_heading').replace('{count}', String(this.editingMessages.length)) }).layoutWeight(1)
                    if (this.editingRemovedIds.length > 0) {
                      Text(tr('share_remove_selected_action').replace('{count}', String(this.editingRemovedIds.length)))
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.danger)
                    }
                  }.width('100%').justifyContent(FlexAlign.SpaceBetween)
                  ForEach(this.editingMessages, (m: PublicShareMessage) => {
                    Button({ type: ButtonType.Normal }) {
                      Row({ space: Tokens.spaceS }) {
                        Text(this.roleLabel(m.role, this.editingAgentLabel))
                          .constraintSize({ maxWidth: '45%' })
                          .maxLines(1)
                          .textOverflow({ overflow: TextOverflow.Ellipsis })
                          .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                          .minFontScale(Tokens.typeMinScale('badge'))
                          .maxFontScale(Tokens.typeMaxScale('badge'))
                          .fontColor(Colors.secondary)
                        Column() {
                          MarkdownText({
                            text: compactShareExcerpt(m.text),
                            compact: true,
                            fixedType: true,
                            nativeTextSelection: false,
                            outward: true,
                            linksEnabled: false
                          })
                        }
                        .layoutWeight(1)
                        .alignItems(HorizontalAlign.Start)
                        if (this.editingRemovedIds.includes(m.message_id)) {
                          SymbolGlyph($r('sys.symbol.trash')).fontSize('14vp').fontColor([Colors.danger])
                        }
                      }.width('100%').padding(Tokens.spaceS)
                    }
                    .backgroundColor(this.editingRemovedIds.includes(m.message_id) ? Colors.dangerWash : Colors.control)
                    .borderRadius(Tokens.radiusControl)
                    .constraintSize({ minHeight: Tokens.touch })
                    .accessibilitySelected(this.editingRemovedIds.includes(m.message_id))
                    .hitTestBehavior(HitTestMode.Block)
                    .accessibilityText(this.roleLabel(m.role, this.editingAgentLabel) + ': ' + compactShareSnippet(m.text))
                    .onClick(() => { this.toggleEditRemoveMessage(m.message_id); })
                    .id('agent_share.edit.msg.' + m.message_id)
                  }, (m: PublicShareMessage) => 'edit:' + m.message_id)
                  if (this.editingNextCursor) {
                    Button(tr('share_load_more_messages'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .constraintSize({ minHeight: Tokens.controlBar })
                      .backgroundColor(Colors.control)
                      .fontColor(Colors.ink)
                      .enabled(!this.editLoadingMore)
                      .onClick(() => { void this.loadMoreEditMessages(); })
                  }
                }
                .width('100%')
                .alignItems(HorizontalAlign.Start)
                .padding(Tokens.spaceL)
                .backgroundColor(Colors.surface)
                .borderRadius(PhoneStyle.cardRadius)
              }
              if (!this.editingReplacingSelection && this.catalog?.can_share && (!this.editingDetail || this.editingDetail.can_widen)) {
                Button(tr('share_replace_selection_action'), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.ink)
                  .enabled(this.editingRemovedIds.length === 0 && !this.busy)
                  .onClick(() => {
                    this.editingRemovedIds = [];
                    this.editingReplacingSelection = true;
                    this.invalidateSanitizedPreview();
                  })
                  .id('agent_share.edit.replace')
              }

              if (this.editingShare.status === 'active') {
                Button(tr('share_revoke_action'), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .constraintSize({ minHeight: Tokens.touch })
                  .width('100%')
                  .backgroundColor(Colors.dangerWash)
                  .fontColor(Colors.danger)
                  .onClick(() => this.confirmRevokeShare(this.editingShare!))
                  .id('agent_share.edit.revoke')
              }
            }
          } else {
            if (this.guidance().kind !== 'none' && (this.guidance().blocking || !!this.errorCode)) {
              this.guidanceCard(this.guidance())
            }
            if (!this.guidance().blocking || this.shares.length > 0 || isListPreservingShareError(this.errorCode)) {
              if (this.catalog?.can_share) {
                Button(tr('share_new_link_action'), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                  .constraintSize({ minHeight: Tokens.touch })
                  .width('100%')
                  .backgroundColor(Colors.action)
                  .fontColor(Colors.onAction)
                  .onClick(() => { this.resetFormForCreate(); })
                  .id('agent_share.new_link')
              }
              if (this.shares.length === 0) {
                PersonaEmptyState({
                  symbol: $r('sys.symbol.share'),
                  title: tr('share_list_empty_title'),
                  message: tr('share_list_empty_body'),
                  identity: 'agent_share.empty'
                })
              } else {
                ForEach(this.shares, (item: ShareMetadata) => {
                  Column({ space: Tokens.spaceS }) {
                    Row({ space: Tokens.spaceS }) {
                      Text(tr('share_item_messages').replace('{count}', String(item.selection.count)))
                        .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('cardTitle'))
                        .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                        .fontWeight(FontWeight.Medium)
                        .fontColor(Colors.ink)
                        .layoutWeight(1)
                      PersonaStatusPill({
                        label: tr('share_status_' + item.status),
                        tone: this.shareTone(item.status)
                      })
                    }.width('100%')
                    Text(tr('share_pub_' + item.publication_status) + (item.expires_at ? ' · ' + item.expires_at : ''))
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.secondary)
                    this.shareLinkControl(item.share_id, item.public_url, item.status, true)
                    if (item.status === 'active') {
                      Row({ space: Tokens.spaceS }) {
                        Button(tr('edit'), { type: ButtonType.Capsule })
                          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                          .minFontScale(Tokens.typeMinScale('caption'))
                          .maxFontScale(Tokens.typeMaxScale('caption'))
                          .constraintSize({ minHeight: Tokens.controlBar })
                          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                          .backgroundColor(Colors.control)
                          .fontColor(Colors.ink)
                          .onClick(() => { this.openEditShare(item); })
                          .id('agent_share.edit.' + item.share_id)
                        Button(tr('share_revoke_action'), { type: ButtonType.Capsule })
                          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                          .minFontScale(Tokens.typeMinScale('caption'))
                          .maxFontScale(Tokens.typeMaxScale('caption'))
                          .constraintSize({ minHeight: Tokens.controlBar })
                          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                          .backgroundColor(Colors.dangerWash)
                          .fontColor(Colors.danger)
                          .onClick(() => this.confirmRevokeShare(item))
                          .id('agent_share.revoke.' + item.share_id)
                      }
                    }
                  }
                  .width('100%')
                  .alignItems(HorizontalAlign.Start)
                  .padding(Tokens.spaceL)
                  .backgroundColor(Colors.surface)
                  .borderRadius(PhoneStyle.cardRadius)
                  .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
                }, (item: ShareMetadata) => item.share_id + ':' + String(item.revision) + ':' + item.status + ':' + (item.public_url || '') + ':' + (item.open_at || ''))
              }
            }
          }
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceXl })
      }
      .width('100%')
      .layoutWeight(1)

      if (this.phase === 'form' && this.catalog && (!this.guidance().blocking || this.freshPreviewRequired || isPreviewRecoverableShareCode(this.errorCode))) {
        Divider().strokeWidth(Tokens.divider).color(Colors.divider)
        Row({ space: Tokens.spaceS }) {
          Button(tr('share_preview_action'), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .constraintSize({ minHeight: Tokens.touch })
            .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .enabled(this.canRequestPreview())
            .onClick(() => { void this.openPreviewSheet(); })
            .id('agent_share.preview')
          Button(tr('share_create_action'), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .constraintSize({ minHeight: Tokens.touch })
            .layoutWeight(1)
            .backgroundColor(Colors.action)
            .fontColor(Colors.onAction)
            .enabled(this.canCreateNow())
            .onClick(() => { void this.createShareLink(); })
            .id('agent_share.create')
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceM })
        .backgroundColor(Colors.sheetBackground)
        .id('agent_share.footer')
      } else if (this.phase === 'edit' && this.editingShare) {
        Divider().strokeWidth(Tokens.divider).color(Colors.divider)
        Row({ space: Tokens.spaceS }) {
          Button(tr('share_preview_action'), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .constraintSize({ minHeight: Tokens.touch })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .enabled(this.canRequestPreview())
            .onClick(() => { void this.openPreviewSheet(); })
            .id('agent_share.edit.preview')
          Button(tr('cancel'), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .constraintSize({ minHeight: Tokens.touch })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .fontColor(Colors.ink)
            .onClick(() => { this.editingShare = undefined; this.editingDetail = undefined; this.errorCode = ''; this.freshPreviewRequired = false; this.phase = 'list'; })
          Button(tr(this.busy ? 'share_saving_action' : 'share_save_action'), { type: ButtonType.Capsule })
            .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .constraintSize({ minHeight: Tokens.touch })
            .layoutWeight(1)
            .backgroundColor(Colors.action)
            .fontColor(Colors.onAction)
            .enabled(this.canSaveEditedNow())
            .onClick(() => { void this.saveEditedShare(); })
            .id('agent_share.save_edit')
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceM })
        .backgroundColor(Colors.sheetBackground)
        .id('agent_share.edit.footer')
      }

      Column()
        .width(0)
        .height(0)
        .bindSheet($$this.previewSheetOpen, this.previewSheetBuilder(), {
          height: SheetSize.LARGE,
          showClose: false,
          dragBar: true,
          backgroundColor: Colors.sheetBackground,
          onWillDismiss: (action: DismissSheetAction) => { action.dismiss(); },
          onDisappear: () => { this.previewSheetOpen = false; }
        })
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('agent_share.sheet')
  }
}
