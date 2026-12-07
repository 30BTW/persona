import { pasteboard } from '@kit.BasicServicesKit';
import { LengthMetrics } from '@kit.ArkUI';
import { util } from '@kit.ArkTS';
import type {
  OwnershipClaimPreview,
  PublicShareMessage,
  ShareCatalog,
  ShareGuidance,
  ShareLifetimeDays,
  ShareMetadata,
  SharePreview,
  ShareSelection,
  ShareSelectionMode,
  ShareTargetKind
} from '../core/AgentSharing';
import {
  buildShareCreatePayload,
  buildSharePatchPayload,
  isInsecureShareOrigin,
  mapShareHttpCode,
  omissionLabelKey,
  ownershipClaimPath,
  parseOwnershipClaimPreview,
  parseShareCatalog,
  parseShareListResponse,
  parseShareMetadata,
  parseSharePreview,
  redactedCreateSummary,
  resolveShareGuidance,
  resolveSharingManager,
  shareBasePath,
  shareCatalogPath,
  shareListPath,
  sharePreviewPath
} from '../core/AgentSharing';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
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
import { PersonaEmptyState } from './PersonaEmptyState';

interface OmissionBadgeItem {
  readonly category: string;
  readonly count: number;
}

/**
 * Native Agent & Assistant Sharing sheet (#24445 / #24831 / #24858 / #25543).
 * Supports existing share management, streamlined create/edit without mandatory preview
 * round trips, optional sanitized preview with omission breakdown, ownership claim
 * confirmation for candidate sessions, HTTP transport warning ack, and plain-language guidance.
 */
@ComponentV2
export struct AgentSharingSheet {
  @Require @Param model: ClientModel;
  @Require @Param sessionRow: ResourceRow;
  @Event onClose: () => void = (): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private phase: 'loading' | 'list' | 'form' | 'created' | 'claim' | 'edit' = 'loading';
  @Local private busy: boolean = false;
  @Local private errorCode: string = '';
  @Local private shares: ShareMetadata[] = [];
  @Local private catalog: ShareCatalog | undefined = undefined;
  @Local private preview: SharePreview | undefined = undefined;
  @Local private previewExpanded: boolean = false;
  @Local private selectionMode: ShareSelectionMode = 'all';
  @Local private fromMessageId: string = '';
  @Local private pickedMessageIds: string[] = [];
  @Local private includeFuture: boolean = false;
  @Local private showTools: boolean = false;
  @Local private lifetimeDays: ShareLifetimeDays = 3;
  @Local private httpRiskAck: boolean = false;
  @Local private createdUrl: string = '';
  @Local private createdShare: ShareMetadata | undefined = undefined;
  @Local private claimPreview: OwnershipClaimPreview | undefined = undefined;
  @Local private claimConfirmedAck: boolean = false;
  @Local private editingShare: ShareMetadata | undefined = undefined;
  private mounted: boolean = false;
  private reqSeq: number = 0;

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
    void this.loadInitial();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.reqSeq++;
    this.createdUrl = '';
  }

  private async loadInitial(): Promise<void> {
    const owner = this.model;
    const seq = ++this.reqSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    const mgr = this.resolvedManager();
    if (!mgr || !owner.connected || owner.demo) {
      this.phase = 'list';
      this.errorCode = owner.demo ? 'source_unsupported' : (!mgr ? 'manager_unsupported' : 'unavailable');
      return;
    }
    const fresh = (): boolean => this.mounted && seq === this.reqSeq && owner === this.model && owner.owns(gen, scope);
    this.phase = 'loading';
    this.errorCode = '';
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
        void this.loadClaimPreview();
      } else if (this.shares.length > 0) {
        this.phase = 'list';
      } else if (this.catalog.can_share) {
        this.phase = 'form';
      } else {
        this.phase = 'list';
      }
    } catch (err) {
      if (!fresh()) return;
      this.errorCode = mapShareHttpCode(err as Object, this.isAssistantMode());
      this.phase = 'list';
    }
  }

  private async loadClaimPreview(): Promise<void> {
    if (this.isAssistantMode()) return;
    this.busy = true;
    try {
      const raw = await this.model.repo().call(
        ownershipClaimPath(this.machineId(), this.sessionId()),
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
      this.claimPreview = parseOwnershipClaimPreview(raw);
    } catch (err) {
      this.errorCode = mapShareHttpCode(err as Object, false);
    } finally {
      this.busy = false;
    }
  }

  private async confirmOwnershipClaim(): Promise<void> {
    if (!this.claimPreview || !this.claimConfirmedAck || this.busy || this.isAssistantMode()) return;
    this.busy = true;
    this.errorCode = '';
    try {
      await this.model.repo().call(
        ownershipClaimPath(this.machineId(), this.sessionId()),
        'POST',
        Wire.payload(
          ['verification_id', 'verification_version', 'confirmed'],
          [this.claimPreview.verification_id, this.claimPreview.verification_version, true]
        ),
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
      this.errorCode = mapShareHttpCode(err as Object, false);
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

  private needsHttpRiskAck(): boolean {
    const baseUrl = this.model.profile.baseUrl || '';
    return isInsecureShareOrigin(baseUrl, !!this.catalog?.requires_insecure_transport_ack || !!this.preview?.requires_insecure_transport_ack);
  }

  private canCreateNow(): boolean {
    if (this.busy || !this.catalog || !this.catalog.can_share) return false;
    if (this.preview && !this.preview.can_create) return false;
    if (this.selectionMode === 'individual' && this.pickedMessageIds.length === 0) return false;
    if (this.selectionMode === 'from' && !this.fromMessageId) return false;
    if (this.needsHttpRiskAck() && !this.httpRiskAck) return false;
    return true;
  }

  private async loadSanitizedPreview(): Promise<void> {
    if (!this.catalog || this.busy) return;
    this.busy = true;
    this.errorCode = '';
    try {
      const sel = this.currentSelection();
      const selPayload: Record<string, Object> = Wire.payload(['mode'], [sel.mode]);
      if (sel.from_message_id) selPayload['from_message_id'] = sel.from_message_id;
      if (sel.message_ids) selPayload['message_ids'] = sel.message_ids.slice();
      const body = Wire.payload(
        ['operation', 'snapshot_id', 'snapshot_version', 'selection', 'include_future', 'show_tools', 'expires_in_days'],
        ['create', this.catalog.snapshot_id, this.catalog.snapshot_version, selPayload as Object, this.includeFuture, this.isAssistantMode() ? false : this.showTools, this.lifetimeDays]
      );
      const raw = await this.model.repo().call(
        sharePreviewPath(this.targetKind(), this.machineId(), this.sessionId()),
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
      this.preview = parseSharePreview(raw);
      this.previewExpanded = true;
    } catch (err) {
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
        targetKind: this.targetKind(),
        expiresInDays: this.lifetimeDays,
        insecureTransportAck: this.needsHttpRiskAck() ? this.httpRiskAck : false,
        previewId: this.preview?.preview_id,
        policyVersion: this.preview?.policy_version
      });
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
      const share = parseShareMetadata(Wire.object(res, 'share'));
      const url = Wire.text(res, 'public_url', Wire.text(res, 'url', share.public_url || ''));
      const redactedLog = redactedCreateSummary(share.share_id, url);
      if (!url && redactedLog) {
        this.errorCode = 'invalid_response';
        return;
      }
      this.createdShare = share;
      this.createdUrl = url;
      this.shares = [share].concat(this.shares.filter((item: ShareMetadata) => item.share_id !== share.share_id));
      this.phase = 'created';
      Haptics.success();
    } catch (err) {
      Haptics.error();
      this.errorCode = mapShareHttpCode(err as Object, this.isAssistantMode());
    } finally {
      this.busy = false;
    }
  }

  private async saveEditedShare(): Promise<void> {
    const share = this.editingShare;
    if (!share || this.busy) return;
    this.busy = true;
    this.errorCode = '';
    try {
      const body = buildSharePatchPayload({
        expectedRevision: share.revision,
        expectedContentVersion: share.content_version,
        includeFuture: this.includeFuture,
        showTools: this.showTools,
        targetKind: this.targetKind(),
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
      const updated = parseShareMetadata(Wire.object(res, 'share'));
      this.shares = this.shares.map((item: ShareMetadata) => item.share_id === updated.share_id ? updated : item);
      this.editingShare = undefined;
      this.phase = 'list';
      Haptics.success();
      toastCenter.success(tr('saved'));
    } catch (err) {
      Haptics.error();
      this.errorCode = mapShareHttpCode(err as Object, this.isAssistantMode());
    } finally {
      this.busy = false;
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

  private copyShareLink(): void {
    if (!this.createdUrl) return;
    try {
      pasteboard.getSystemPasteboard().setData(
        pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, this.createdUrl)
      ).then(() => {
        Haptics.success();
        toastCenter.success(tr('share_link_copied'));
      }).catch(() => {});
    } catch (_) {}
  }

  private guidance(): ShareGuidance {
    const blockingCode = this.errorCode || (this.preview && !this.preview.can_create ? (this.preview.reason || '') : (this.catalog && !this.catalog.can_share ? (this.catalog.reason || '') : ''));
    return resolveShareGuidance(blockingCode, !!this.catalog?.can_claim, this.isAssistantMode());
  }

  private omissionItems(counts: Readonly<Record<string, number>>): OmissionBadgeItem[] {
    const rec = Wire.record(counts as Object);
    const items: OmissionBadgeItem[] = [];
    for (const k of Object.keys(rec)) {
      const n: number = Wire.number(rec, k, 0);
      if (n > 0) items.push({ category: k, count: n });
    }
    return items;
  }

  private shareTone(status: string): PersonaStatusTone {
    if (status === 'active') return 'unread';
    if (status === 'revoked') return 'danger';
    return 'neutral';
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

  build() {
    Column({ space: Tokens.spaceM }) {
      PersonaSheetHeader({
        title: tr(this.isAssistantMode() ? 'assistant_share_title' : 'agent_share_title'),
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
              Text(tr('share_created_once_notice'))
                .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontColor(Colors.secondary)
              Text(this.createdUrl)
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .padding(Tokens.spaceM)
                .backgroundColor(Colors.control)
                .borderRadius(Tokens.radiusControl)
                .width('100%')
                .id('agent_share.created_url')
              Row({ space: Tokens.spaceS }) {
                Button(tr('share_copy_link'), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .constraintSize({ minHeight: Tokens.touch })
                  .layoutWeight(1)
                  .backgroundColor(Colors.action)
                  .fontColor(Colors.onAction)
                  .onClick(() => this.copyShareLink())
                  .id('agent_share.copy_link')
                Button(tr('done'), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .constraintSize({ minHeight: Tokens.touch })
                  .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.ink)
                  .onClick(() => { this.createdUrl = ''; this.phase = 'list'; })
                  .id('agent_share.created_done')
              }.width('100%')
            }
            .width('100%')
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
          } else if (this.phase === 'claim' && !this.isAssistantMode()) {
            Column({ space: Tokens.spaceM }) {
              this.guidanceCard(this.guidance())
              if (this.claimPreview) {
                Column({ space: Tokens.spaceS }) {
                  PersonaSectionLabel({ text: tr('share_claim_preview_heading') })
                  ForEach(this.claimPreview.messages.slice(0, 6), (m: PublicShareMessage) => {
                    Column({ space: 2 }) {
                      Text(m.role === 'user' ? tr('voice_you') : tr('assistant'))
                        .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('badge'))
                        .maxFontScale(Tokens.typeMaxScale('badge'))
                        .fontColor(Colors.secondary)
                      Text(m.text)
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.ink)
                        .maxLines(3)
                        .textOverflow({ overflow: TextOverflow.Ellipsis })
                    }
                    .width('100%')
                    .alignItems(HorizontalAlign.Start)
                    .padding(Tokens.spaceS)
                    .backgroundColor(Colors.control)
                    .borderRadius(Tokens.radiusControl)
                  }, (m: PublicShareMessage) => m.message_id)
                }
              }
              Row({ space: Tokens.spaceS }) {
                Toggle({ type: ToggleType.Checkbox, isOn: this.claimConfirmedAck })
                  .onChange((v: boolean) => { this.claimConfirmedAck = v; })
                  .id('agent_share.claim.ack')
                Text(tr('share_claim_confirm_label'))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.ink)
                  .layoutWeight(1)
              }.width('100%').constraintSize({ minHeight: Tokens.touch })
              Button(tr('share_claim_action'), { type: ButtonType.Capsule })
                .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                .constraintSize({ minHeight: Tokens.touch })
                .width('100%')
                .backgroundColor(Colors.action)
                .fontColor(Colors.onAction)
                .enabled(this.claimConfirmedAck && !!this.claimPreview && !this.busy)
                .onClick(() => { void this.confirmOwnershipClaim(); })
                .id('agent_share.claim.submit')
            }.width('100%')
          } else {
            if (this.guidance().kind !== 'none') {
              this.guidanceCard(this.guidance())
            }

            if (this.catalog && this.omissionItems(this.catalog.omission_counts).length > 0) {
              Column({ space: Tokens.spaceXs }) {
                PersonaSectionLabel({ text: tr('share_omissions_heading') })
                Flex({ wrap: FlexWrap.Wrap, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                  ForEach(this.omissionItems(this.catalog.omission_counts), (item: OmissionBadgeItem) => {
                    Text(tr(omissionLabelKey(item.category)) + ' · ' + String(item.count))
                      .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('badge'))
                      .maxFontScale(Tokens.typeMaxScale('badge'))
                      .fontColor(Colors.secondary)
                      .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: 4, bottom: 4 })
                      .backgroundColor(Colors.control)
                      .borderRadius(Tokens.radiusCapsule)
                  }, (item: OmissionBadgeItem) => item.category + ':' + String(item.count))
                }.width('100%')
              }.width('100%').id('agent_share.omissions')
            }

            if (this.catalog?.automated_summary_warning) {
              Text(tr('share_automated_summary_warning'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.working)
                .padding(Tokens.spaceM)
                .backgroundColor(Colors.workingWash)
                .borderRadius(Tokens.radiusControl)
                .width('100%')
                .id('agent_share.summary_warning')
            }

            if (this.phase === 'form' || this.phase === 'edit') {
              Column({ space: Tokens.spaceM }) {
                if (this.phase === 'form') {
                  PersonaSectionLabel({ text: tr('share_selection_heading') })
                  Flex({ wrap: FlexWrap.Wrap, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                    ForEach(['all', 'from', 'individual'], (modeStr: string) => {
                      Button(tr('share_mode_' + modeStr), { type: ButtonType.Capsule })
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .constraintSize({ minHeight: Tokens.controlBar })
                        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                        .backgroundColor(this.selectionMode === modeStr ? Colors.action : Colors.control)
                        .fontColor(this.selectionMode === modeStr ? Colors.onAction : Colors.ink)
                        .onClick(() => {
                          this.selectionMode = modeStr === 'from' ? 'from' : (modeStr === 'individual' ? 'individual' : 'all');
                          this.preview = undefined;
                          this.previewExpanded = false;
                        })
                        .id('agent_share.mode.' + modeStr)
                    }, (modeStr: string) => modeStr)
                  }.width('100%')

                  if (this.selectionMode !== 'all' && this.catalog) {
                    Column({ space: Tokens.spaceXs }) {
                      ForEach(this.catalog.messages.slice(0, 24), (msg: PublicShareMessage) => {
                        Row({ space: Tokens.spaceS }) {
                          Toggle({
                            type: ToggleType.Checkbox,
                            isOn: this.selectionMode === 'from' ? this.fromMessageId === msg.message_id : this.pickedMessageIds.includes(msg.message_id)
                          })
                            .enabled(msg.selectable !== false)
                            .onChange((checked: boolean) => {
                              if (this.selectionMode === 'from') {
                                this.fromMessageId = checked ? msg.message_id : '';
                              } else if (checked && !this.pickedMessageIds.includes(msg.message_id)) {
                                this.pickedMessageIds = this.pickedMessageIds.concat([msg.message_id]);
                              } else if (!checked) {
                                this.pickedMessageIds = this.pickedMessageIds.filter((id: string) => id !== msg.message_id);
                              }
                              this.preview = undefined;
                              this.previewExpanded = false;
                            })
                          Text((msg.role === 'user' ? tr('voice_you') : tr('assistant')) + ': ' + (msg.text || '...'))
                            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                            .minFontScale(Tokens.typeMinScale('caption'))
                            .maxFontScale(Tokens.typeMaxScale('caption'))
                            .fontColor(Colors.ink)
                            .maxLines(2)
                            .textOverflow({ overflow: TextOverflow.Ellipsis })
                            .layoutWeight(1)
                        }.width('100%').constraintSize({ minHeight: Tokens.touch })
                      }, (msg: PublicShareMessage) => msg.message_id)
                    }.width('100%')
                  }

                  PersonaSectionLabel({ text: tr('share_lifetime_heading') })
                  Flex({ wrap: FlexWrap.Wrap, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                    ForEach([1, 3, 7, 30], (days: number) => {
                      Button(tr('share_days_' + String(days)), { type: ButtonType.Capsule })
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .constraintSize({ minHeight: Tokens.controlBar })
                        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                        .backgroundColor(this.lifetimeDays === days ? Colors.action : Colors.control)
                        .fontColor(this.lifetimeDays === days ? Colors.onAction : Colors.ink)
                        .onClick(() => {
                          this.lifetimeDays = days === 1 ? 1 : (days === 7 ? 7 : (days === 30 ? 30 : 3));
                          this.preview = undefined;
                          this.previewExpanded = false;
                        })
                        .id('agent_share.days.' + String(days))
                    }, (days: number) => String(days))
                  }.width('100%')
                }

                if (this.catalog?.can_include_future) {
                  Row({ space: Tokens.spaceS }) {
                    Text(tr('share_include_future')).layoutWeight(1).fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink)
                    Toggle({ type: ToggleType.Switch, isOn: this.includeFuture })
                      .onChange((v: boolean) => { this.includeFuture = v; this.preview = undefined; this.previewExpanded = false; })
                      .id('agent_share.include_future')
                  }.width('100%').constraintSize({ minHeight: Tokens.touch })
                }

                if (!this.isAssistantMode()) {
                  Row({ space: Tokens.spaceS }) {
                    Text(tr('share_show_tools')).layoutWeight(1).fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink)
                    Toggle({ type: ToggleType.Switch, isOn: this.showTools })
                      .onChange((v: boolean) => { this.showTools = v; this.preview = undefined; this.previewExpanded = false; })
                      .id('agent_share.show_tools')
                  }.width('100%').constraintSize({ minHeight: Tokens.touch })
                }

                if (this.needsHttpRiskAck()) {
                  Row({ space: Tokens.spaceS }) {
                    Toggle({ type: ToggleType.Checkbox, isOn: this.httpRiskAck })
                      .onChange((v: boolean) => { this.httpRiskAck = v; })
                      .id('agent_share.http_ack')
                    Text(this.catalog?.transport_warning || tr('share_http_risk_ack'))
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.working)
                      .layoutWeight(1)
                  }.width('100%').constraintSize({ minHeight: Tokens.touch })
                }

                if (this.phase === 'form') {
                  Row({ space: Tokens.spaceS }) {
                    Button(tr('share_preview_action'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                      .constraintSize({ minHeight: Tokens.touch })
                      .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                      .backgroundColor(Colors.control)
                      .fontColor(Colors.link)
                      .enabled(!this.busy && !!this.catalog?.can_share)
                      .onClick(() => { void this.loadSanitizedPreview(); })
                      .id('agent_share.preview_btn')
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
                      .id('agent_share.create_btn')
                  }.width('100%')

                  if (this.preview && this.previewExpanded) {
                    Column({ space: Tokens.spaceXs }) {
                      Text(tr('share_preview_summary')
                        .replace('{selected}', String(this.preview.selected_count))
                        .replace('{omitted}', String(this.preview.omitted_count)))
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.secondary)
                      ForEach(this.preview.messages.slice(0, 8), (pm: PublicShareMessage) => {
                        Text((pm.role === 'user' ? tr('voice_you') : tr('assistant')) + ': ' + (pm.text || '...'))
                          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                          .minFontScale(Tokens.typeMinScale('caption'))
                          .maxFontScale(Tokens.typeMaxScale('caption'))
                          .fontColor(Colors.ink)
                          .maxLines(3)
                          .padding(Tokens.spaceXs)
                          .backgroundColor(Colors.control)
                          .borderRadius(Tokens.radiusControl)
                          .width('100%')
                      }, (pm: PublicShareMessage) => pm.message_id)
                    }.width('100%').id('agent_share.preview_panel')
                  }
                } else {
                  Row({ space: Tokens.spaceS }) {
                    Button(tr('save'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                      .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                      .constraintSize({ minHeight: Tokens.touch })
                      .layoutWeight(1)
                      .backgroundColor(Colors.action)
                      .fontColor(Colors.onAction)
                      .enabled(!this.busy)
                      .onClick(() => { void this.saveEditedShare(); })
                      .id('agent_share.edit.save')
                    Button(tr('cancel'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                      .constraintSize({ minHeight: Tokens.touch })
                      .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
                      .backgroundColor(Colors.control)
                      .fontColor(Colors.secondary)
                      .onClick(() => { this.editingShare = undefined; this.phase = 'list'; })
                      .id('agent_share.edit.cancel')
                  }.width('100%')
                }
              }
              .width('100%')
              .padding(Tokens.spaceL)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
            } else {
              if (this.catalog?.can_share) {
                Button(tr('share_new_link_action'), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                  .constraintSize({ minHeight: Tokens.touch })
                  .width('100%')
                  .backgroundColor(Colors.action)
                  .fontColor(Colors.onAction)
                  .onClick(() => { this.phase = 'form'; this.preview = undefined; })
                  .id('agent_share.new_link')
              }
              if (this.shares.length === 0 && !this.guidance().blocking) {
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
                          .onClick(() => {
                            this.editingShare = item;
                            this.includeFuture = item.include_future;
                            this.showTools = item.show_tools;
                            this.phase = 'edit';
                          })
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
                }, (item: ShareMetadata) => item.share_id + ':' + String(item.revision) + ':' + item.status)
              }
            }
          }
        }
        .width('100%')
        .padding({ left: Tokens.page, right: Tokens.page, bottom: Tokens.spaceXl })
      }
      .width('100%')
      .layoutWeight(1)
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('agent_share.sheet')
  }
}
