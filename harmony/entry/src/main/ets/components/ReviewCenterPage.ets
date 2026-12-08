import { common } from '@kit.AbilityKit';
import { pasteboard } from '@kit.BasicServicesKit';
import { interfaceIntlLocale } from '../core/ClientLocale';
import {
  buildReviewInviteUrl,
  buildReviewThreadGroups,
  extractReviewTokenPath,
  filterReviewSnapshots,
  filterReviewThreadGroups,
  formatReviewTime,
  isResolvedStatus,
  isSafeExternalReviewUrl,
  nextToggleResolutionStatus,
  rewriteReviewMarkdownAssets,
  validateReviewPasscode
} from '../core/ReviewShares';
import type {
  ReviewCommentEvent,
  ReviewCommentResolutionStatus,
  ReviewCommentVisibility,
  ReviewDetailBundle,
  ReviewDetailTab,
  ReviewExternalComment,
  ReviewInviteSummary,
  ReviewListFilter,
  ReviewSnapshotStatus,
  ReviewSnapshotSummary,
  ReviewThreadGroup
} from '../core/ReviewShares';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaSheetHeader, PersonaStatusPill, PersonaStatusTone } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import type { ClientModel } from '../models/ClientModel';
import { ReviewCenterStore, reviewCenterStore } from '../models/ReviewCenterStore';
import { toastCenter } from '../models/ToastCenter';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { MarkdownText } from './MarkdownText';
import { PersonaEmptyState } from './PersonaEmptyState';

const REVIEW_LIST_FILTERS: ReviewListFilter[] = ['all', 'open', 'unread', 'archived'];
const REVIEW_DETAIL_TABS: ReviewDetailTab[] = ['open', 'all', 'resolved', 'invites', 'ledger', 'doc'];

@ComponentV2
export struct ReviewCenterPage {
  @Require @Param model: ClientModel;
  @Param store: ReviewCenterStore = reviewCenterStore;
  @Param initialSnapshotId: string = '';
  @Event onClose: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private nowMs: number = Date.now();
  @Local private detailTab: ReviewDetailTab = 'open';
  @Local private sectionFilter: string = '';
  @Local private baseLinkInput: string = '';
  @Local private editingBaseLink: boolean = false;
  @Local private passcodeDraft: string = '';
  @Local private showPasscodeEditor: boolean = false;
  @Local private revealPasscode: boolean = false;
  @Local private inviteLabelDraft: string = '';
  @Local private inviteBypassPasscode: boolean = true;
  @Local private activeThreadId: string = '';
  @Local private replyDraft: string = '';
  @Local private noteDraft: string = '';
  @Local private replyVisibility: ReviewCommentVisibility = 'public';

  private alive: boolean = false;
  private releaseStore: (() => void) | undefined = undefined;

  aboutToAppear(): void {
    this.alive = true;
    this.nowMs = Date.now();
    this.releaseStore = this.store.attach(this.model);
    if (this.initialSnapshotId) {
      void this.openSnapshot(this.initialSnapshotId);
    } else {
      this.store.closeShare();
      void this.store.refreshList(this.model);
    }
  }

  aboutToDisappear(): void {
    this.alive = false;
    if (this.releaseStore) {
      this.releaseStore();
      this.releaseStore = undefined;
    }
  }

  @Monitor('model', 'model.connected', 'model.profile')
  syncReviewStore(): void {
    this.store.configure(this.model);
  }

  private async openSnapshot(id: string): Promise<void> {
    this.nowMs = Date.now();
    this.sectionFilter = '';
    this.activeThreadId = '';
    this.replyDraft = '';
    this.noteDraft = '';
    this.showPasscodeEditor = false;
    this.passcodeDraft = '';
    this.baseLinkInput = this.store.knownPublicUrl(id);
    this.editingBaseLink = !this.baseLinkInput;
    this.detailTab = 'open';
    await this.store.openShare(id, this.model);
  }

  private backToList(): void {
    this.activeThreadId = '';
    this.replyDraft = '';
    this.noteDraft = '';
    this.editingBaseLink = false;
    this.store.closeShare();
    this.nowMs = Date.now();
    void this.store.refreshList(this.model);
  }

  private copyPlainText(value: string, toastKey: string): void {
    const clean = (value || '').trim();
    if (!clean) return;
    try {
      pasteboard.getSystemPasteboard().setData(
        pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, clean)
      ).then(() => {
        if (!this.alive) return;
        Haptics.success();
        toastCenter.success(tr(toastKey));
      }).catch(() => {});
    } catch (_) {}
  }

  private openExternalUrl(rawUrl: string): void {
    if (!isSafeExternalReviewUrl(rawUrl)) return;
    const host = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
    host?.openLink(rawUrl).catch(() => {});
  }

  private filterLabelKey(filter: ReviewListFilter): string {
    if (filter === 'open') return 'review_center_filter_open';
    if (filter === 'unread') return 'review_center_filter_unread';
    if (filter === 'archived') return 'review_center_filter_archived';
    return 'review_center_filter_all';
  }

  private tabLabelKey(tab: ReviewDetailTab): string {
    if (tab === 'all') return 'review_center_tab_all';
    if (tab === 'resolved') return 'review_center_tab_resolved';
    if (tab === 'invites') return 'review_center_tab_invites';
    if (tab === 'ledger') return 'review_center_tab_ledger';
    if (tab === 'doc') return 'review_center_tab_doc';
    return 'review_center_tab_open';
  }

  private snapshotStatusLabelKey(status: ReviewSnapshotStatus): string {
    if (status === 'locked') return 'review_share_status_locked';
    if (status === 'expired') return 'review_share_status_expired';
    if (status === 'revoked') return 'review_share_status_revoked';
    return 'review_share_status_active';
  }

  private snapshotStatusTone(status: ReviewSnapshotStatus): PersonaStatusTone {
    if (status === 'locked') return 'needs';
    if (status === 'expired') return 'neutral';
    if (status === 'revoked') return 'danger';
    return 'unread';
  }

  private resolutionLabelKey(status: ReviewCommentResolutionStatus): string {
    if (status === 'in_progress') return 'review_share_status_in_progress';
    if (status === 'resolved') return 'review_share_status_resolved';
    if (status === 'wontfix') return 'review_share_status_wontfix';
    return 'review_share_status_open';
  }

  private resolutionTone(status: ReviewCommentResolutionStatus): PersonaStatusTone {
    if (status === 'in_progress') return 'working';
    if (status === 'resolved') return 'unread';
    if (status === 'wontfix') return 'neutral';
    return 'needs';
  }

  private effectiveShareUrl(reviewId: string): string {
    return this.store.knownPublicUrl(reviewId);
  }

  private saveBaseLink(reviewId: string): void {
    const resolved = this.store.rememberPublicUrl(reviewId, this.baseLinkInput);
    if (resolved) {
      this.baseLinkInput = resolved;
      this.editingBaseLink = false;
      Haptics.success();
    }
  }

  private sectionKeysFor(bundle: ReviewDetailBundle): string[] {
    const seen = new Set<string>();
    const keys: string[] = [];
    for (const c of bundle.comments) {
      if (c.section_key && !seen.has(c.section_key)) {
        seen.add(c.section_key);
        keys.push(c.section_key);
      }
    }
    return keys;
  }

  private sectionDisplayName(bundle: ReviewDetailBundle, key: string, fallbackLabel: string = ''): string {
    return bundle.section_titles[key] || fallbackLabel || key;
  }

  private confirmRevoke(snapshot: ReviewSnapshotSummary): void {
    if (this.store.mutating) return;
    try {
      this.getUIContext().showAlertDialog({
        title: tr('review_share_revoke_action'),
        message: tr('review_share_revoke_confirm'),
        autoCancel: true,
        alignment: DialogAlignment.Center,
        primaryButton: {
          value: tr('cancel'),
          action: () => {}
        },
        secondaryButton: {
          value: tr('review_share_revoke_action'),
          fontColor: Colors.danger,
          action: () => {
            void this.store.revokeShare(snapshot.id, this.model);
          }
        }
      });
    } catch (_) {
      void this.store.revokeShare(snapshot.id, this.model);
    }
  }

  private async runDigest(snapshotId: string): Promise<void> {
    const res = await this.store.sendDigest(snapshotId, this.model);
    if (!this.alive) return;
    if (res) {
      Haptics.success();
      toastCenter.success(tr('review_share_digest_sent').replace('{count}', String(res.digested_count)));
    }
  }

  private async submitReply(snapshotId: string, root: ReviewExternalComment): Promise<void> {
    const body = this.replyDraft.trim();
    if (!body || this.store.mutating) return;
    const sent = await this.store.replyToComment(snapshotId, root, body, this.replyVisibility, this.model);
    if (!this.alive) return;
    if (sent) {
      this.replyDraft = '';
      Haptics.success();
    }
  }

  private async applyResolution(
    snapshotId: string,
    root: ReviewExternalComment,
    nextStatus: ReviewCommentResolutionStatus
  ): Promise<void> {
    if (this.store.mutating) return;
    const note = this.activeThreadId === root.id ? this.noteDraft : '';
    const ok = await this.store.updateCommentResolution(snapshotId, root.id, nextStatus, note, this.model);
    if (!this.alive) return;
    if (ok) {
      if (this.activeThreadId === root.id) {
        this.noteDraft = '';
      }
      Haptics.success();
    }
  }

  private async submitCreateInvite(snapshotId: string): Promise<void> {
    const label = this.inviteLabelDraft.trim();
    if (!label || this.store.mutating) return;
    const created = await this.store.createInvite(
      snapshotId,
      label,
      this.inviteBypassPasscode,
      168,
      this.model
    );
    if (!this.alive) return;
    if (created) {
      this.inviteLabelDraft = '';
      Haptics.success();
    }
  }

  private async submitPasscodeUpdate(snapshotId: string): Promise<void> {
    if (!validateReviewPasscode(this.passcodeDraft) || !this.passcodeDraft.trim() || this.store.mutating) return;
    const ok = await this.store.updateSharePasscode(snapshotId, this.passcodeDraft, false, this.model);
    if (!this.alive) return;
    if (ok) {
      this.passcodeDraft = '';
      this.showPasscodeEditor = false;
      Haptics.success();
    }
  }

  @Builder listCard(item: ReviewSnapshotSummary) {
    Column({ space: Tokens.spaceS }) {
      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        Text(item.title || item.token_preview || item.id)
          .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(600)
          .fontColor(Colors.ink)
          .flexGrow(1)
          .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
        PersonaStatusPill({
          tone: this.snapshotStatusTone(item.status),
          label: tr(this.snapshotStatusLabelKey(item.status)),
          identity: 'review_center.card.status.' + item.id
        })
      }.width('100%')

      if (item.source_item_id) {
        Text((item.source_machine ? item.source_machine + ' · ' : '') + item.source_item_id)
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .maxLines(1)
          .textOverflow({ overflow: TextOverflow.Ellipsis })
          .width('100%')
      }

      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        if (item.unread_comment_count > 0 && item.status !== 'revoked' && item.status !== 'expired') {
          Row() {
            PersonaStatusPill({
              tone: 'unread',
              label: tr('review_center_unread_badge').replace('{count}', String(item.unread_comment_count)),
              showDot: true,
              identity: 'review_center.card.unread.' + item.id
            })
          }.margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
        }
        if (item.has_passcode) {
          Row() {
            PersonaStatusPill({
              tone: 'ai',
              label: tr('review_share_passcode_protected'),
              symbol: $r('sys.symbol.lock'),
              identity: 'review_center.card.passcode.' + item.id
            })
          }.margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
        }
        Text(
          tr('review_center_open_threads_count').replace('{count}', String(item.open_comment_count)) +
          ' · ' +
          tr('review_center_resolved_count').replace('{count}', String(item.resolved_comment_count))
        )
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontFeature(Tokens.tabularNumerals)
          .fontColor(Colors.secondary)
          .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
        if (item.asset_count > 0) {
          Text(tr('review_center_assets_count').replace('{count}', String(item.asset_count)))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
        }
        if (formatReviewTime(item.updated_at || item.created_at, this.nowMs, interfaceIntlLocale())) {
          Text(formatReviewTime(item.updated_at || item.created_at, this.nowMs, interfaceIntlLocale()))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .margin({ bottom: Tokens.spaceXs })
        }
      }.width('100%')
    }
    .width('100%')
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
    .onClick(() => {
      Haptics.tap();
      void this.openSnapshot(item.id);
    })
    .accessibilityText((item.title || item.id) + ', ' + tr(this.snapshotStatusLabelKey(item.status)))
    .id('review_center.card.' + item.id)
  }

  @Builder threadCard(bundle: ReviewDetailBundle, group: ReviewThreadGroup) {
    Column({ space: Tokens.spaceS }) {
      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        Text(group.root.author_name || group.root.invite_label || 'Reviewer')
          .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontWeight(600)
          .fontColor(Colors.ink)
          .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })

        if (group.root.author_role === 'owner') {
          Row() {
            PersonaStatusPill({ tone: 'ai', label: tr('review_share_owner_badge') })
          }.margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
        }
        if (group.root.visibility === 'internal') {
          Row() {
            PersonaStatusPill({ tone: 'neutral', label: tr('review_share_internal_badge') })
          }.margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
        }
        Row() {
          PersonaStatusPill({
            tone: this.resolutionTone(group.resolvedStatus),
            label: tr(this.resolutionLabelKey(group.resolvedStatus)),
            identity: 'review_center.thread.status.' + group.root.id
          })
        }.margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
        if (formatReviewTime(group.root.created_at, this.nowMs, interfaceIntlLocale())) {
          Text(formatReviewTime(group.root.created_at, this.nowMs, interfaceIntlLocale()))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .margin({ bottom: Tokens.spaceXs })
        }
      }.width('100%')

      if (group.root.section_key) {
        Text(this.sectionDisplayName(bundle, group.root.section_key, group.root.section_label))
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.link)
          .width('100%')
      }

      if (group.root.quote_text) {
        Text('“' + group.root.quote_text + '”')
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
          .fontColor(Colors.secondary)
          .padding({ left: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
          .border({ width: { left: 2 }, color: Colors.divider })
          .width('100%')
      }

      Text(group.root.body)
        .fontSize(Tokens.typeSize('bodyReading', this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyReading'))
        .maxFontScale(Tokens.typeMaxScale('bodyReading'))
        .lineHeight(Tokens.typeLineHeightVp('bodyReading', this.env.fontScale, this.env.isCompactSlab))
        .fontColor(Colors.ink)
        .copyOption(CopyOptions.LocalDevice)
        .width('100%')

      if (group.root.resolution_note) {
        Text(group.root.resolution_note)
          .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .padding(Tokens.spaceS)
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
          .width('100%')
      }

      if (group.replies.length > 0) {
        Column({ space: Tokens.spaceS }) {
          ForEach(
            group.replies.slice(),
            (reply: ReviewExternalComment) => {
              Column({ space: Tokens.spaceXs }) {
                Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
                  Text(reply.author_name || tr('review_share_owner_badge'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontWeight(600)
                    .fontColor(Colors.ink)
                    .margin({ right: Tokens.spaceS })
                  if (reply.author_role === 'owner') {
                    Row() {
                      PersonaStatusPill({ tone: 'ai', label: tr('review_share_owner_badge') })
                    }.margin({ right: Tokens.spaceS })
                  }
                  if (reply.visibility === 'internal') {
                    Row() {
                      PersonaStatusPill({ tone: 'neutral', label: tr('review_share_internal_badge') })
                    }.margin({ right: Tokens.spaceS })
                  }
                  if (formatReviewTime(reply.created_at, this.nowMs, interfaceIntlLocale())) {
                    Text(formatReviewTime(reply.created_at, this.nowMs, interfaceIntlLocale()))
                      .fontSize(Tokens.typeSize('label', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('label'))
                      .maxFontScale(Tokens.typeMaxScale('label'))
                      .fontColor(Colors.secondary)
                  }
                }.width('100%')

                Text(reply.body)
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
                  .fontColor(Colors.ink)
                  .copyOption(CopyOptions.LocalDevice)
                  .width('100%')
              }
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
            },
            (reply: ReviewExternalComment) => reply.id + ':' + reply.updated_at + ':' + String(reply.body.length)
          )
        }.width('100%').padding({ left: Tokens.spaceM })
      }

      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        Button({ type: ButtonType.Capsule }) {
          Text(tr(isResolvedStatus(group.resolvedStatus) ? 'review_share_reopen_action' : 'review_share_resolve_action'))
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.link)
        }
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .backgroundColor(Colors.control)
        .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
        .enabled(!this.store.mutating)
        .accessibilityText(tr(isResolvedStatus(group.resolvedStatus) ? 'review_share_reopen_action' : 'review_share_resolve_action'))
        .onClick(() => {
          const targetStatus = nextToggleResolutionStatus(group.resolvedStatus);
          void this.applyResolution(bundle.review.id, group.root, targetStatus);
        })
        .id('review_center.thread.toggle.' + group.root.id)

        Button({ type: ButtonType.Capsule }) {
          Text(tr('review_share_reply_send'))
            .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.activeThreadId === group.root.id ? Colors.selectedFilterInk : Colors.link)
        }
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
        .backgroundColor(this.activeThreadId === group.root.id ? Colors.selectedFilterFill : Colors.control)
        .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
        .accessibilityText(tr('review_share_reply_send'))
        .onClick(() => {
          if (this.activeThreadId === group.root.id) {
            this.activeThreadId = '';
            this.replyDraft = '';
            this.noteDraft = '';
          } else {
            this.activeThreadId = group.root.id;
            this.replyDraft = '';
            this.noteDraft = group.root.resolution_note || '';
          }
        })
        .id('review_center.thread.reply_open.' + group.root.id)

        if (group.resolvedStatus !== 'in_progress') {
          Button({ type: ButtonType.Capsule }) {
            Text(tr('review_share_in_progress_action'))
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.secondary)
          }
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(Colors.control)
          .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
          .enabled(!this.store.mutating)
          .accessibilityText(tr('review_share_in_progress_action'))
          .onClick(() => { void this.applyResolution(bundle.review.id, group.root, 'in_progress'); })
          .id('review_center.thread.in_progress.' + group.root.id)
        }

        if (group.resolvedStatus !== 'wontfix') {
          Button({ type: ButtonType.Capsule }) {
            Text(tr('review_share_wontfix_action'))
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.secondary)
          }
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(Colors.control)
          .margin({ bottom: Tokens.spaceXs })
          .enabled(!this.store.mutating)
          .accessibilityText(tr('review_share_wontfix_action'))
          .onClick(() => { void this.applyResolution(bundle.review.id, group.root, 'wontfix'); })
          .id('review_center.thread.wontfix.' + group.root.id)
        }
      }.width('100%')

      if (this.activeThreadId === group.root.id) {
        Column({ space: Tokens.spaceS }) {
          TextInput({ text: this.noteDraft, placeholder: tr('review_share_fix_note_placeholder') })
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.ink)
            .backgroundColor(Colors.control)
            .borderRadius(Tokens.radiusControl)
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .onChange((val: string) => { this.noteDraft = val; })
            .id('review_center.thread.note.' + group.root.id)

          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
            Button({ type: ButtonType.Capsule }) {
              Text(tr('review_share_visibility_public'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(this.replyVisibility === 'public' ? Colors.selectedFilterInk : Colors.ink)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(this.replyVisibility === 'public' ? Colors.selectedFilterFill : Colors.control)
            .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
            .accessibilityText(tr('review_share_visibility_public'))
            .onClick(() => { this.replyVisibility = 'public'; })
            .id('review_center.thread.visibility.public.' + group.root.id)

            Button({ type: ButtonType.Capsule }) {
              Text(tr('review_share_visibility_internal'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(this.replyVisibility === 'internal' ? Colors.selectedFilterInk : Colors.ink)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(this.replyVisibility === 'internal' ? Colors.selectedFilterFill : Colors.control)
            .margin({ bottom: Tokens.spaceXs })
            .accessibilityText(tr('review_share_visibility_internal'))
            .onClick(() => { this.replyVisibility = 'internal'; })
            .id('review_center.thread.visibility.internal.' + group.root.id)
          }.width('100%')

          TextArea({ text: this.replyDraft, placeholder: tr('review_share_reply_placeholder') })
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink)
            .backgroundColor(Colors.control)
            .borderRadius(Tokens.radiusControl)
            .constraintSize({ minHeight: Tokens.input })
            .padding(Tokens.spaceM)
            .onChange((val: string) => { this.replyDraft = val; })
            .id('review_center.thread.reply_input.' + group.root.id)

          Button(tr('review_share_reply_send'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.primaryFor(this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonPrimary'))
            .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
            .width('100%')
            .accessibilityText(tr('review_share_reply_send'))
            .enabled(!!this.replyDraft.trim() && !this.store.mutating)
            .onClick(() => { void this.submitReply(bundle.review.id, group.root); })
            .id('review_center.thread.reply_send.' + group.root.id)
        }
        .width('100%')
        .padding({ top: Tokens.spaceS })
      }
    }
    .width('100%')
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(Tokens.radiusCard)
    .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })
    .id('review_center.thread.' + group.root.id)
  }

  @Builder invitesTabContent(bundle: ReviewDetailBundle) {
    Column({ space: Tokens.spaceM }) {
      Column({ space: Tokens.spaceS }) {
        TextInput({ text: this.inviteLabelDraft, placeholder: tr('review_share_invite_label_placeholder') })
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusControl)
          .constraintSize({ minHeight: Tokens.touch })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .onChange((val: string) => { this.inviteLabelDraft = val; })
          .id('review_center.invite.label')

        Row({ space: Tokens.spaceS }) {
          Checkbox({ name: 'review_invite_bypass' })
            .select(this.inviteBypassPasscode)
            .selectedColor(Colors.action)
            .onChange((checked: boolean) => { this.inviteBypassPasscode = checked; })
          Text(tr('review_share_invite_bypass'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.ink)
            .layoutWeight(1)
        }
        .width('100%')
        .constraintSize({ minHeight: Tokens.controlBar })
        .accessibilityText(tr('review_share_invite_bypass'))
        .onClick(() => { this.inviteBypassPasscode = !this.inviteBypassPasscode; })
        .id('review_center.invite.bypass')

        Button(tr('review_share_invite_create'), { type: ButtonType.Capsule })
          .attributeModifier(ButtonStyles.primaryFor(this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonPrimary'))
          .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
          .width('100%')
          .accessibilityText(tr('review_share_invite_create'))
          .enabled(!!this.inviteLabelDraft.trim() && !this.store.mutating && bundle.review.status !== 'revoked' && bundle.review.status !== 'expired')
          .onClick(() => { void this.submitCreateInvite(bundle.review.id); })
          .id('review_center.invite.create')
      }
      .width('100%')
      .padding(Tokens.spaceL)
      .backgroundColor(Colors.surface)
      .borderRadius(Tokens.radiusCard)

      if (bundle.invites.length === 0) {
        Text(tr('review_share_invite_empty'))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary)
          .width('100%')
      } else {
        ForEach(
          bundle.invites.slice(),
          (invite: ReviewInviteSummary) => {
            Column({ space: Tokens.spaceS }) {
              Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
                Text(invite.reviewer_label)
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontWeight(600)
                  .fontColor(Colors.ink)
                  .flexGrow(1)
                  .margin({ right: Tokens.spaceS })
                PersonaStatusPill({
                  tone: invite.status === 'active' ? 'unread' : invite.status === 'revoked' ? 'danger' : 'neutral',
                  label: tr(invite.status === 'active' ? 'review_share_status_active' : invite.status === 'revoked' ? 'review_share_status_revoked' : 'review_share_status_expired')
                })
              }.width('100%')

              if (formatReviewTime(invite.expires_at, this.nowMs, interfaceIntlLocale(), true) || formatReviewTime(invite.last_used_at, this.nowMs, interfaceIntlLocale())) {
                Text(
                  [
                    formatReviewTime(invite.last_used_at, this.nowMs, interfaceIntlLocale()),
                    formatReviewTime(invite.expires_at, this.nowMs, interfaceIntlLocale(), true)
                  ].filter((s: string) => s.length > 0).join(' · ')
                )
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .width('100%')
              }

              if (invite.status === 'active' && invite.signed_token) {
                Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
                  Button({ type: ButtonType.Capsule }) {
                    Text(tr(this.effectiveShareUrl(bundle.review.id) ? 'review_share_invite_copy_url' : 'review_share_invite_copy_token'))
                      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                      .fontColor(Colors.link)
                  }
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor(Colors.control)
                  .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
                  .accessibilityText(tr(this.effectiveShareUrl(bundle.review.id) ? 'review_share_invite_copy_url' : 'review_share_invite_copy_token'))
                  .onClick(() => {
                    const built = buildReviewInviteUrl(this.effectiveShareUrl(bundle.review.id), invite.signed_token);
                    this.copyPlainText(built, 'review_share_link_copied');
                  })
                  .id('review_center.invite.copy.' + invite.id)

                  Button({ type: ButtonType.Capsule }) {
                    Text(tr('review_share_invite_revoke'))
                      .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                      .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                      .fontColor(Colors.danger)
                  }
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor(Colors.dangerWash)
                  .margin({ bottom: Tokens.spaceXs })
                  .enabled(!this.store.mutating)
                  .accessibilityText(tr('review_share_invite_revoke'))
                  .onClick(() => { void this.store.revokeInvite(bundle.review.id, invite.id, this.model); })
                  .id('review_center.invite.revoke.' + invite.id)
                }.width('100%')
              }
            }
            .width('100%')
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.surface)
            .borderRadius(Tokens.radiusCard)
          },
          (invite: ReviewInviteSummary) =>
            invite.id + ':' + invite.status + ':' + invite.last_used_at + ':' + invite.revoked_at + ':' + invite.reviewer_label
        )
      }
    }.width('100%')
  }

  @Builder detailContent(bundle: ReviewDetailBundle) {
    Column({ space: Tokens.spaceM }) {
      Column({ space: Tokens.spaceS }) {
        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          Row() {
            PersonaStatusPill({
              tone: this.snapshotStatusTone(bundle.review.status),
              label: tr(this.snapshotStatusLabelKey(bundle.review.status))
            })
          }.margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })

          if (bundle.review.has_passcode) {
            Row() {
              PersonaStatusPill({
                tone: 'ai',
                label: tr('review_share_passcode_protected'),
                symbol: $r('sys.symbol.lock')
              })
            }.margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
          }
          if (formatReviewTime(bundle.review.created_at, this.nowMs, interfaceIntlLocale())) {
            Text(formatReviewTime(bundle.review.created_at, this.nowMs, interfaceIntlLocale()))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
          }
          if (formatReviewTime(bundle.review.expires_at, this.nowMs, interfaceIntlLocale(), true)) {
            Text(formatReviewTime(bundle.review.expires_at, this.nowMs, interfaceIntlLocale(), true))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .margin({ bottom: Tokens.spaceXs })
          }
        }.width('100%')

        if (this.effectiveShareUrl(bundle.review.id) && !this.editingBaseLink) {
          if (extractReviewTokenPath(this.effectiveShareUrl(bundle.review.id))) {
            Text(extractReviewTokenPath(this.effectiveShareUrl(bundle.review.id)))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontFamily('monospace')
              .fontColor(Colors.link)
              .width('100%')
          }
          Text(this.effectiveShareUrl(bundle.review.id))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontFamily('monospace')
            .fontColor(Colors.ink)
            .copyOption(CopyOptions.LocalDevice)
            .wordBreak(WordBreak.BREAK_ALL)
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.control)
            .borderRadius(Tokens.radiusControl)
        } else {
          Text(tr('review_share_link_unavailable_reopen'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .width('100%')
          Row({ space: Tokens.spaceS }) {
            TextInput({ text: this.baseLinkInput, placeholder: tr('review_share_base_link_placeholder') })
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.ink)
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .layoutWeight(1)
              .onChange((val: string) => {
                this.baseLinkInput = val;
              })
              .id('review_center.detail.base_link')

            Button({ type: ButtonType.Capsule }) {
              Text(tr('save'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontColor(Colors.onAction)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.action)
            .accessibilityText(tr('save'))
            .enabled(!!this.baseLinkInput.trim())
            .onClick(() => { this.saveBaseLink(bundle.review.id); })
            .id('review_center.detail.base_link.save')

            if (this.effectiveShareUrl(bundle.review.id)) {
              Button({ type: ButtonType.Capsule }) {
                Text(tr('cancel'))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontColor(Colors.ink)
              }
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .accessibilityText(tr('cancel'))
              .onClick(() => {
                this.baseLinkInput = this.effectiveShareUrl(bundle.review.id);
                this.editingBaseLink = false;
              })
              .id('review_center.detail.base_link.cancel')
            }
          }.width('100%').alignItems(VerticalAlign.Center)
        }

        if (this.store.lastCreatedPasscode && this.store.lastCreatedSnapshotId === bundle.review.id) {
          Row({ space: Tokens.spaceS }) {
            Text(this.revealPasscode ? this.store.lastCreatedPasscode : '••••••••')
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontFamily('monospace')
              .fontColor(Colors.ink)
              .layoutWeight(1)
            Button({ type: ButtonType.Capsule }) {
              Text(tr(this.revealPasscode ? 'review_share_passcode_hide' : 'review_share_passcode_reveal'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontColor(Colors.link)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .accessibilityText(tr(this.revealPasscode ? 'review_share_passcode_hide' : 'review_share_passcode_reveal'))
            .onClick(() => { this.revealPasscode = !this.revealPasscode; })
            .id('review_center.detail.passcode_reveal')

            Button({ type: ButtonType.Capsule }) {
              Text(tr('review_share_passcode_copy'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontColor(Colors.link)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .accessibilityText(tr('review_share_passcode_copy'))
            .onClick(() => this.copyPlainText(this.store.lastCreatedPasscode, 'review_share_passcode_copied'))
            .id('review_center.detail.passcode_copy')
          }.width('100%').alignItems(VerticalAlign.Center)
        }

        Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
          if (this.effectiveShareUrl(bundle.review.id)) {
            Button({ type: ButtonType.Capsule }) {
              Text(tr('review_share_copy_link'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontColor(Colors.link)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
            .accessibilityText(tr('review_share_copy_link'))
            .onClick(() => this.copyPlainText(this.effectiveShareUrl(bundle.review.id), 'review_share_link_copied'))
            .id('review_center.detail.copy_link')

            if (isSafeExternalReviewUrl(this.effectiveShareUrl(bundle.review.id))) {
              Button({ type: ButtonType.Capsule }) {
                Text(tr('review_share_open_link'))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontColor(Colors.link)
              }
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
              .accessibilityText(tr('review_share_open_link'))
              .onClick(() => this.openExternalUrl(this.effectiveShareUrl(bundle.review.id)))
              .id('review_center.detail.open_link')
            }

            if (!this.editingBaseLink) {
              Button({ type: ButtonType.Capsule }) {
                Text(tr('edit'))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontColor(Colors.secondary)
              }
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
              .accessibilityText(tr('edit'))
              .onClick(() => {
                this.baseLinkInput = this.effectiveShareUrl(bundle.review.id);
                this.editingBaseLink = true;
              })
              .id('review_center.detail.edit_link')
            }
          }

          if (bundle.review.status !== 'revoked' && bundle.review.status !== 'expired') {
            Button({ type: ButtonType.Capsule }) {
              Text(tr(bundle.review.locked ? 'review_share_unlock_action' : 'review_share_lock_action'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontColor(Colors.link)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
            .enabled(!this.store.mutating)
            .accessibilityText(tr(bundle.review.locked ? 'review_share_unlock_action' : 'review_share_lock_action'))
            .onClick(() => { void this.store.setShareLocked(bundle.review.id, !bundle.review.locked, this.model); })
            .id('review_center.detail.lock')

            Button({ type: ButtonType.Capsule }) {
              Text(tr('review_share_passcode_update'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontColor(Colors.link)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
            .accessibilityText(tr('review_share_passcode_update'))
            .onClick(() => { this.showPasscodeEditor = !this.showPasscodeEditor; })
            .id('review_center.detail.passcode_open')

            Button({ type: ButtonType.Capsule }) {
              Text(tr('review_share_digest_action'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontColor(Colors.link)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
            .enabled(!this.store.digestBusy)
            .accessibilityText(tr('review_share_digest_action'))
            .onClick(() => { void this.runDigest(bundle.review.id); })
            .id('review_center.detail.digest')

            Button({ type: ButtonType.Capsule }) {
              Text(tr('review_share_revoke_action'))
                .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .fontColor(Colors.danger)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.dangerWash)
            .margin({ bottom: Tokens.spaceXs })
            .enabled(!this.store.mutating)
            .accessibilityText(tr('review_share_revoke_action'))
            .onClick(() => this.confirmRevoke(bundle.review))
            .id('review_center.detail.revoke')
          }
        }.width('100%')

        if (this.showPasscodeEditor) {
          Column({ space: Tokens.spaceS }) {
            TextInput({ text: this.passcodeDraft, placeholder: tr('review_share_passcode_placeholder') })
              .type(InputType.Password)
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink)
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .constraintSize({ minHeight: Tokens.touch })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .onChange((val: string) => { this.passcodeDraft = val; })
              .id('review_center.detail.passcode_input')

            Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
              Button({ type: ButtonType.Capsule }) {
                Text(tr('review_share_passcode_update'))
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .fontColor(Colors.onAction)
              }
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.action)
              .margin({ right: Tokens.spaceS, bottom: Tokens.spaceXs })
              .accessibilityText(tr('review_share_passcode_update'))
              .enabled(!!this.passcodeDraft.trim() && validateReviewPasscode(this.passcodeDraft) && !this.store.mutating)
              .onClick(() => { void this.submitPasscodeUpdate(bundle.review.id); })
              .id('review_center.detail.passcode_save')

              if (bundle.review.has_passcode) {
                Button({ type: ButtonType.Capsule }) {
                  Text(tr('review_share_passcode_clear'))
                    .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                    .fontColor(Colors.danger)
                }
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.dangerWash)
                .margin({ bottom: Tokens.spaceXs })
                .accessibilityText(tr('review_share_passcode_clear'))
                .enabled(!this.store.mutating)
                .onClick(() => { void this.store.updateSharePasscode(bundle.review.id, '', true, this.model); })
                .id('review_center.detail.passcode_clear')
              }
            }.width('100%')
          }.width('100%').padding({ top: Tokens.spaceXs })
        }

        if (this.store.mutationError) {
          Text(tr(this.store.mutationError))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.danger)
            .width('100%')
        }
      }
      .width('100%')
      .padding(Tokens.spaceL)
      .backgroundColor(Colors.surface)
      .borderRadius(Tokens.radiusCard)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusCard })

      Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
        ForEach(REVIEW_DETAIL_TABS, (tab: ReviewDetailTab) => {
          Button({ type: ButtonType.Capsule }) {
            Text(tr(this.tabLabelKey(tab)))
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontWeight(FontWeight.Medium)
              .fontColor(this.detailTab === tab ? Colors.selectedFilterInk : Colors.ink)
          }
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(this.detailTab === tab ? Colors.selectedFilterFill : Colors.surface)
          .margin({ right: Tokens.spaceS, bottom: Tokens.spaceS })
          .accessibilityText(tr(this.tabLabelKey(tab)))
          .onClick(() => {
            Haptics.tap();
            this.detailTab = tab;
            if (tab === 'invites') void this.store.refreshInvites(bundle.review.id, this.model);
          })
          .id('review_center.tab.' + tab)
        }, (tab: ReviewDetailTab) => tab)
      }.width('100%')

      if (this.detailTab === 'open' || this.detailTab === 'all' || this.detailTab === 'resolved') {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.lock_shield')).fontSize('15vp').fontColor([Colors.needs]).accessibilityLevel('no')
          Text(tr('review_share_untrusted_warning'))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
            .fontColor(Colors.secondary)
            .layoutWeight(1)
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor(Colors.needsWash)
        .borderRadius(Tokens.radiusControl)

        if (this.sectionKeysFor(bundle).length > 0) {
          Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
            Button({ type: ButtonType.Capsule }) {
              Text(tr('review_center_section_all'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(!this.sectionFilter ? Colors.selectedFilterInk : Colors.ink)
            }
            .constraintSize({ minHeight: Tokens.controlBar })
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(!this.sectionFilter ? Colors.selectedFilterFill : Colors.surface)
            .margin({ right: Tokens.spaceS, bottom: Tokens.spaceS })
            .accessibilityText(tr('review_center_section_all'))
            .onClick(() => { this.sectionFilter = ''; })
            .id('review_center.section.all')

            ForEach(
              this.sectionKeysFor(bundle),
              (secKey: string) => {
                Button({ type: ButtonType.Capsule }) {
                  Text(this.sectionDisplayName(bundle, secKey))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(this.sectionFilter === secKey ? Colors.selectedFilterInk : Colors.ink)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                }
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(this.sectionFilter === secKey ? Colors.selectedFilterFill : Colors.surface)
                .margin({ right: Tokens.spaceS, bottom: Tokens.spaceS })
                .accessibilityText(this.sectionDisplayName(bundle, secKey))
                .onClick(() => { this.sectionFilter = secKey; })
                .id('review_center.section.' + secKey)
              },
              (secKey: string) => secKey + ':' + this.sectionDisplayName(bundle, secKey)
            )
          }.width('100%')
        }

        if (filterReviewThreadGroups(
          buildReviewThreadGroups(bundle.comments),
          this.detailTab as 'open' | 'all' | 'resolved',
          this.sectionFilter
        ).length === 0) {
          Text(tr('review_center_no_threads'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .padding(Tokens.spaceL)
            .width('100%')
        } else {
          ForEach(
            filterReviewThreadGroups(
              buildReviewThreadGroups(bundle.comments),
              this.detailTab as 'open' | 'all' | 'resolved',
              this.sectionFilter
            ),
            (group: ReviewThreadGroup) => {
              this.threadCard(bundle, group)
            },
            (group: ReviewThreadGroup) =>
              group.root.id +
              ':' + group.resolvedStatus +
              ':' + group.root.resolution_note +
              ':' + String(group.replies.length) +
              ':' + group.root.updated_at +
              ':' + String(this.activeThreadId === group.root.id)
          )
        }
      } else if (this.detailTab === 'invites') {
        this.invitesTabContent(bundle)
      } else if (this.detailTab === 'ledger') {
        if (bundle.events.length === 0) {
          Text(tr('review_center_no_ledger'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .width('100%')
        } else {
          ForEach(
            bundle.events.slice(),
            (ev: ReviewCommentEvent, idx: number) => {
              Column({ space: Tokens.spaceXs }) {
                Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
                  Text((ev.actor_name || ev.actor_role || 'owner') + ' · ' + ev.event_kind)
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .fontWeight(600)
                    .fontColor(Colors.ink)
                    .flexGrow(1)
                  if (formatReviewTime(ev.created_at, this.nowMs, interfaceIntlLocale())) {
                    Text(formatReviewTime(ev.created_at, this.nowMs, interfaceIntlLocale()))
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .fontColor(Colors.secondary)
                  }
                }.width('100%')
                if (ev.from_status || ev.to_status) {
                  Text((ev.from_status || 'open') + ' → ' + (ev.to_status || 'open'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.link)
                    .width('100%')
                }
                if (ev.note) {
                  Text(ev.note)
                    .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('secondary'))
                    .maxFontScale(Tokens.typeMaxScale('secondary'))
                    .fontColor(Colors.ink)
                    .width('100%')
                }
              }
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.surface)
              .borderRadius(Tokens.radiusCard)
            },
            (ev: ReviewCommentEvent, idx: number) => (ev.id || String(idx)) + ':' + ev.created_at + ':' + ev.to_status
          )
        }
      } else {
        Column() {
          MarkdownText({
            text: rewriteReviewMarkdownAssets(bundle.review.markdown, bundle.assets),
            chatReply: true,
            onLink: (url: string) => this.openExternalUrl(url)
          })
        }
        .width('100%')
        .padding(Tokens.spaceL)
        .backgroundColor(Colors.surface)
        .borderRadius(Tokens.radiusCard)
      }
    }.width('100%')
  }

  build() {
    Column({ space: 0 }) {
      if (this.store.selectedId) {
        PersonaSheetHeader({
          title: this.store.detail?.review.title || tr('review_center_title'),
          subtitle: tr('review_center_title'),
          leadingMark: 'navigationBack',
          closeLabel: tr('back'),
          closeIdentity: 'review_center.detail.back',
          trailingLabel: tr('refresh'),
          trailingIdentity: 'review_center.detail.refresh',
          onClose: (): void => this.backToList(),
          onTrailing: (): void => { void this.openSnapshot(this.store.selectedId); },
          showDivider: true
        })

        Scroll() {
          Column({ space: Tokens.spaceM }) {
            if (this.store.loadingDetail && !this.store.detail) {
              Row() {
                LoadingProgress().width(Tokens.touch).height(Tokens.touch)
              }.width('100%').justifyContent(FlexAlign.Center).padding(Tokens.spaceXl)
            } else if (this.store.detailError && !this.store.detail) {
              PersonaEmptyState({
                symbol: Symbols.document,
                title: tr(this.store.detailError),
                actionLabel: tr('retry'),
                onAction: () => { void this.openSnapshot(this.store.selectedId); }
              })
            } else if (this.store.detail) {
              this.detailContent(this.store.detail)
            }
          }
          .width('100%')
          .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceM, bottom: Tokens.spaceXl })
          .alignItems(HorizontalAlign.Start)
        }
        .layoutWeight(1)
        .width('100%')
        .scrollable(ScrollDirection.Vertical)
        .scrollBar(BarState.Auto)
      } else {
        PersonaSheetHeader({
          title: tr('review_center_title'),
          subtitle: this.store.unreadTotal > 0
            ? tr('review_center_unread_badge').replace('{count}', String(this.store.unreadTotal))
            : tr('review_center_subtitle'),
          closeIdentity: 'review_center.close',
          trailingLabel: tr('refresh'),
          trailingIdentity: 'review_center.refresh',
          onClose: (): void => this.onClose(),
          onTrailing: (): void => {
            this.nowMs = Date.now();
            void this.store.refreshList(this.model);
          },
          showDivider: true
        })

        Scroll() {
          Column({ space: Tokens.spaceM }) {
            TextInput({ text: this.store.query, placeholder: tr('review_center_search_placeholder') })
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink)
              .backgroundColor(Colors.surface)
              .borderRadius(Tokens.radiusControl)
              .constraintSize({ minHeight: Tokens.touch })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .onChange((val: string) => { this.store.query = val; })
              .id('review_center.search')

            Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center }) {
              ForEach(REVIEW_LIST_FILTERS, (filter: ReviewListFilter) => {
                Button({ type: ButtonType.Capsule }) {
                  Text(tr(this.filterLabelKey(filter)))
                    .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                    .fontWeight(FontWeight.Medium)
                    .fontColor(this.store.filter === filter ? Colors.selectedFilterInk : Colors.ink)
                }
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(this.store.filter === filter ? Colors.selectedFilterFill : Colors.surface)
                .margin({ right: Tokens.spaceS, bottom: Tokens.spaceS })
                .accessibilityText(tr(this.filterLabelKey(filter)))
                .onClick(() => {
                  Haptics.tap();
                  this.store.filter = filter;
                })
                .id('review_center.filter.' + filter)
              }, (filter: ReviewListFilter) => filter)
            }.width('100%')

            if (this.store.loadingList && this.store.reviews.length === 0) {
              Row() {
                LoadingProgress().width(Tokens.touch).height(Tokens.touch)
              }.width('100%').justifyContent(FlexAlign.Center).padding(Tokens.spaceXl)
            } else if (this.store.unsupported) {
              PersonaEmptyState({
                symbol: Symbols.document,
                title: tr('review_center_title'),
                message: tr('review_center_unsupported'),
                identity: 'review_center.unsupported'
              })
            } else if (this.store.listError && this.store.reviews.length === 0) {
              PersonaEmptyState({
                symbol: Symbols.document,
                title: tr(this.store.listError),
                actionLabel: tr('retry'),
                onAction: () => { void this.store.refreshList(this.model); },
                identity: 'review_center.error'
              })
            } else if (filterReviewSnapshots(this.store.reviews, this.store.filter, this.store.query).length === 0) {
              PersonaEmptyState({
                symbol: Symbols.document,
                title: tr('review_center_empty_title'),
                message: tr('review_center_empty_hint'),
                actionLabel: tr('refresh'),
                onAction: () => { void this.store.refreshList(this.model); },
                identity: 'review_center.empty'
              })
            } else {
              ForEach(
                filterReviewSnapshots(this.store.reviews, this.store.filter, this.store.query),
                (item: ReviewSnapshotSummary) => {
                  this.listCard(item)
                },
                (item: ReviewSnapshotSummary) =>
                  item.id +
                  ':' + item.status +
                  ':' + String(item.locked) +
                  ':' + String(item.has_passcode) +
                  ':' + item.title +
                  ':' + item.updated_at +
                  ':' + String(item.unread_comment_count) +
                  ':' + String(item.open_comment_count) +
                  ':' + String(item.resolved_comment_count) +
                  ':' + String(item.asset_count)
              )
            }
          }
          .width('100%')
          .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceM, bottom: Tokens.spaceXl })
          .alignItems(HorizontalAlign.Start)
        }
        .layoutWeight(1)
        .width('100%')
        .scrollable(ScrollDirection.Vertical)
        .scrollBar(BarState.Auto)
      }
    }
    .width('100%')
    .height('100%')
    .backgroundColor(Colors.sheetBackground)
    .id('page.review_center')
  }
}
