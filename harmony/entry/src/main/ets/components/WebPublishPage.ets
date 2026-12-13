import { common } from '@kit.AbilityKit';
import { pasteboard } from '@kit.BasicServicesKit';
import { fileIo, picker } from '@kit.CoreFileKit';
import { LengthMetrics } from '@kit.ArkUI';
import { util } from '@kit.ArkTS';
import type {
  WebPublishArtifact,
  WebPublishConfig,
  WebPublishDraft,
  WebPublishEffectiveStatus,
  WebPublishLifetime,
  WebPublishOrigin,
  WebPublishVersion,
  WebPublishWarning
} from '../core/WebPublish';
import {
  buildPermanentDeletePayload,
  canPermanentlyDeleteArtifact,
  filterWebPublishArtifacts,
  formatWebPublishBytes,
  mapWebPublishConflict,
  parseWebPublishArtifact,
  parseWebPublishConfig,
  parseWebPublishDraft,
  parseWebPublishVersion,
  permanentDeleteArtifactPath,
  validatedPreviewURL,
  validatedPublishedURL,
  webPublishLifetimeDays
} from '../core/WebPublish';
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

type FilterKind = 'all' | WebPublishEffectiveStatus;

/**
 * Native Web Publishing management, draft confirmation, bundle upload, origin-guarded
 * preview/open, version history/rollback, revoke/republish, and irreversible
 * permanent deletion for revoked sites (#25081 / #25174 / #25266 / #25333 / #6d9ba8e03b).
 */
@ComponentV2
export struct WebPublishPage {
  @Require @Param model: ClientModel;
  @Event onOpenLink: (address: string) => void = (_address: string): void => {};
  @Event onOpenAgentSession: (machineId: string, sessionId: string) => void = (_m: string, _s: string): void => {};
  @Event onClose: () => void = (): void => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private loading: boolean = false;
  @Local private busy: boolean = false;
  @Local private errorText: string = '';
  @Local private approvalRequired: boolean = false;
  @Local private config: WebPublishConfig | undefined = undefined;
  @Local private globallyPaused: boolean = false;
  @Local private artifacts: WebPublishArtifact[] = [];
  @Local private drafts: WebPublishDraft[] = [];
  @Local private filter: FilterKind = 'all';
  @Local private query: string = '';
  @Local private activeDraft: WebPublishDraft | undefined = undefined;
  @Local private draftLifetime: WebPublishLifetime = '7d';
  @Local private draftAutoUpdate: boolean = false;
  @Local private versionArtifact: WebPublishArtifact | undefined = undefined;
  @Local private versions: WebPublishVersion[] = [];
  @Local private uploadTitle: string = '';
  @Local private uploadSummary: string = '';
  @Local private uploadOpen: boolean = false;
  private mounted: boolean = false;
  private reqSeq: number = 0;
  private focusedInputCount: number = 0;

  private updateTextFocus(focused: boolean): void {
    if (focused) {
      this.focusedInputCount++;
      nativeEnvironment.enterTextInput();
    } else if (this.focusedInputCount > 0) {
      this.focusedInputCount--;
      nativeEnvironment.leaveTextInput();
    }
  }

  private releaseTextFocus(): void {
    while (this.focusedInputCount > 0) {
      this.focusedInputCount--;
      nativeEnvironment.leaveTextInput();
    }
  }

  aboutToAppear(): void {
    this.mounted = true;
    void this.loadAll();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.reqSeq++;
    this.releaseTextFocus();
  }

  private requestGuard(): () => boolean {
    const owner = this.model;
    const seq = this.reqSeq;
    const gen = owner.connectionGeneration();
    const scope = owner.scope();
    return (): boolean => this.mounted && seq === this.reqSeq && owner === this.model && owner.owns(gen, scope);
  }

  private canManage(): boolean {
    return this.mounted && !this.busy && !this.loading && !!this.config?.enabled && !this.approvalRequired;
  }

  private showApprovalIfRequired(error: Object): boolean {
    if (mapWebPublishConflict(error) !== 'web_publish_owner_enrollment') return false;
    // Invalidate pending detail reads before hiding the old owner's controls.
    this.reqSeq++;
    this.releaseTextFocus();
    this.config = undefined;
    this.globallyPaused = false;
    this.artifacts = [];
    this.drafts = [];
    this.activeDraft = undefined;
    this.versionArtifact = undefined;
    this.versions = [];
    this.errorText = '';
    this.loading = false;
    this.approvalRequired = true;
    return true;
  }

  private async loadAll(): Promise<void> {
    const owner = this.model;
    const seq = ++this.reqSeq;
    const fresh = this.requestGuard();
    this.approvalRequired = false;
    if (!owner.connected && !owner.demo) {
      this.loading = false;
      this.errorText = tr('offline');
      return;
    }
    this.loading = true;
    this.errorText = '';
    try {
      const cfgRaw = await owner.repo().call('/api/v1/artifacts/config');
      if (!fresh()) return;
      const cfg = parseWebPublishConfig(cfgRaw);
      if (!cfg.enabled) {
        this.config = cfg;
        this.artifacts = [];
        this.drafts = [];
        return;
      }
      const listRaw = await owner.repo().call('/api/v1/artifacts');
      if (!fresh()) return;
      let drafts: WebPublishDraft[] = [];
      try {
        const draftsRaw = await owner.repo().call('/api/v1/artifact-drafts');
        if (!fresh()) return;
        drafts = Wire.rows(draftsRaw, 'drafts')
          .map((row: Record<string, Object>) => parseWebPublishDraft(row as Object))
          .filter((d: WebPublishDraft) => !!d.id && d.status === 'pending');
      } catch (err) {
        // Older servers may lack the optional draft list. An approval refusal covers the whole page.
        if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      }
      this.config = cfg;
      this.globallyPaused = Wire.bool(listRaw, 'globally_paused');
      this.artifacts = Wire.rows(listRaw, 'artifacts')
        .map((row: Record<string, Object>) => parseWebPublishArtifact(row as Object))
        .filter((item: WebPublishArtifact) => !!item.id);
      this.drafts = drafts;
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      const msgKey = mapWebPublishConflict(err as Object);
      if (msgKey === 'web_publish_not_found' || msgKey === 'web_publish_disabled') {
        this.config = parseWebPublishConfig(Wire.payload(['enabled'], [false]));
      } else {
        if (!this.config?.enabled) this.config = undefined;
        this.errorText = tr(msgKey);
      }
    } finally {
      if (this.mounted && seq === this.reqSeq) {
        this.loading = false;
        if (!fresh() && !this.config) this.errorText = tr('offline');
      }
    }
  }

  private async openDraftReview(draft: WebPublishDraft): Promise<void> {
    if (!this.mounted || this.loading || !this.config?.enabled) return;
    const fresh = this.requestGuard();
    this.activeDraft = draft;
    this.draftLifetime = '7d';
    this.draftAutoUpdate = false;
    try {
      const raw = await this.model.repo().call('/api/v1/artifact-drafts/' + encodeURIComponent(draft.id));
      if (!fresh() || this.activeDraft?.id !== draft.id) return;
      const next = parseWebPublishDraft(Wire.object(raw, 'draft'), Wire.text(raw, 'preview_url'));
      if (next.id) {
        this.activeDraft = next;
        if (!next.allowAutoUpdateOptIn) this.draftAutoUpdate = false;
      }
    } catch (err) {
      // A missing detail can fall back to the summary, but a denied owner cannot publish it.
      if (fresh()) this.showApprovalIfRequired(err as Object);
    }
  }

  private async publishActiveDraft(): Promise<void> {
    const draft = this.activeDraft;
    if (!draft || !this.canManage()) return;
    const fresh = this.requestGuard();
    this.busy = true;
    this.errorText = '';
    try {
      const body = Wire.payload(
        ['expected_revision', 'content_sha256', 'confirmed', 'expires_in_days', 'auto_update'],
        [draft.revision, draft.contentSha256, true, webPublishLifetimeDays(this.draftLifetime), draft.allowAutoUpdateOptIn && this.draftAutoUpdate]
      );
      await this.model.repo().call(
        '/api/v1/artifact-drafts/' + encodeURIComponent(draft.id) + '/publish',
        'POST',
        body,
        util.generateRandomUUID()
      );
      if (!fresh()) return;
      Haptics.success();
      toastCenter.success(tr('web_publish_published_toast'));
      this.activeDraft = undefined;
      await this.loadAll();
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      Haptics.error();
      const key = mapWebPublishConflict(err as Object);
      this.errorText = tr(key);
      if (key === 'web_publish_draft_changed') {
        await this.openDraftReview(draft);
        if (!fresh()) return;
      }
      toastCenter.error(this.errorText);
    } finally {
      this.busy = false;
    }
  }

  private async declineActiveDraft(): Promise<void> {
    const draft = this.activeDraft;
    if (!draft || !this.canManage()) return;
    const fresh = this.requestGuard();
    this.busy = true;
    try {
      await this.model.repo().call(
        '/api/v1/artifact-drafts/' + encodeURIComponent(draft.id) + '/decline',
        'POST',
        Wire.payload(['expected_revision'], [draft.revision]),
        util.generateRandomUUID()
      );
      if (!fresh()) return;
      Haptics.selection();
      this.activeDraft = undefined;
      await this.loadAll();
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      Haptics.error();
      toastCenter.error(tr(mapWebPublishConflict(err as Object)));
    } finally {
      this.busy = false;
    }
  }

  private async uploadLocalBundle(): Promise<void> {
    if (!this.canManage()) return;
    const host = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
    if (!host) return;
    const fresh = this.requestGuard();
    this.busy = true;
    try {
      const options = new picker.DocumentSelectOptions();
      options.maxSelectNumber = 1;
      options.fileSuffixFilters = ['HTML (.html)|.html', 'ZIP (.zip)|.zip'];
      const uris = await new picker.DocumentViewPicker(host).select(options);
      if (!fresh() || !uris.length) return;
      const uri = uris[0];
      const lower = uri.toLowerCase();
      const contentType = lower.endsWith('.html') ? 'text/html' : lower.endsWith('.zip') ? 'application/zip' : '';
      if (!contentType) {
        toastCenter.error(tr('web_publish_unsupported_bundle'));
        return;
      }
      const file = fileIo.openSync(uri, fileIo.OpenMode.READ_ONLY);
      let bytes: ArrayBuffer;
      try {
        const stat = fileIo.statSync(file.fd);
        const buf = new ArrayBuffer(Math.max(1, stat.size));
        const readLen = fileIo.readSync(file.fd, buf);
        bytes = buf.slice(0, readLen);
      } finally {
        fileIo.closeSync(file);
      }
      const queryParams: string[] = [];
      if (this.uploadTitle.trim()) queryParams.push('title=' + encodeURIComponent(this.uploadTitle.trim()));
      if (this.uploadSummary.trim()) queryParams.push('summary=' + encodeURIComponent(this.uploadSummary.trim()));
      const path = '/api/v1/artifact-drafts' + (queryParams.length ? '?' + queryParams.join('&') : '');
      const res = await this.model.repo().uploadArtifactDraft(path, bytes, contentType);
      if (!fresh()) return;
      const parsed = parseWebPublishDraft(Wire.object(res, 'draft'), Wire.text(res, 'preview_url'));
      this.releaseTextFocus();
      this.uploadOpen = false;
      this.uploadTitle = '';
      this.uploadSummary = '';
      if (parsed.id) {
        await this.openDraftReview(parsed);
        if (!fresh()) return;
      }
      await this.loadAll();
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      Haptics.error();
      toastCenter.error(tr(mapWebPublishConflict(err as Object)));
    } finally {
      this.busy = false;
    }
  }

  private openSafeUrl(rawUrl: string, kind: 'preview' | 'published'): void {
    const cfg = this.config;
    if (!cfg) {
      toastCenter.error(tr('web_publish_origin_rejected'));
      return;
    }
    const appOrigin = this.model.profile.baseUrl || '';
    const safe = kind === 'preview'
      ? validatedPreviewURL(rawUrl, cfg, appOrigin)
      : validatedPublishedURL(rawUrl, cfg, appOrigin);
    if (!safe) {
      toastCenter.error(tr('web_publish_origin_rejected'));
      return;
    }
    this.onOpenLink(safe);
  }

  private async copyPublishedLink(artifact: WebPublishArtifact): Promise<void> {
    if (!this.canManage()) return;
    const fresh = this.requestGuard();
    this.busy = true;
    try {
      let url = artifact.url;
      if (!url) {
        const res = await this.model.repo().call('/api/v1/artifacts/' + encodeURIComponent(artifact.id) + '/link');
        if (!fresh()) return;
        url = Wire.text(res, 'url');
      }
      const safe = this.config ? validatedPublishedURL(url, this.config, this.model.profile.baseUrl || '') : undefined;
      if (!safe) {
        toastCenter.error(tr('web_publish_origin_rejected'));
        return;
      }
      await pasteboard.getSystemPasteboard().setData(pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, safe));
      Haptics.success();
      toastCenter.success(tr('share_link_copied'));
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      Haptics.error();
      toastCenter.error(tr(mapWebPublishConflict(err as Object)));
    } finally {
      this.busy = false;
    }
  }

  private async openVersions(artifact: WebPublishArtifact): Promise<void> {
    if (!this.canManage()) return;
    this.versionArtifact = artifact;
    this.versions = [];
    const fresh = this.requestGuard();
    this.busy = true;
    try {
      const res = await this.model.repo().call('/api/v1/artifacts/' + encodeURIComponent(artifact.id) + '/versions');
      if (!fresh() || this.versionArtifact?.id !== artifact.id) return;
      this.versions = Wire.rows(res, 'versions').map((v: Record<string, Object>) => parseWebPublishVersion(v as Object));
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      toastCenter.error(tr(mapWebPublishConflict(err as Object)));
    } finally {
      this.busy = false;
    }
  }

  private async restoreVersion(artifact: WebPublishArtifact, ver: WebPublishVersion): Promise<void> {
    if (!this.canManage()) return;
    const fresh = this.requestGuard();
    this.busy = true;
    try {
      await this.model.repo().call(
        '/api/v1/artifacts/' + encodeURIComponent(artifact.id) + '/restore',
        'POST',
        Wire.payload(['version', 'expected_revision'], [ver.version, artifact.revision]),
        util.generateRandomUUID()
      );
      if (!fresh()) return;
      Haptics.success();
      toastCenter.success(tr('web_publish_restored_toast'));
      this.versionArtifact = undefined;
      await this.loadAll();
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      Haptics.error();
      toastCenter.error(tr(mapWebPublishConflict(err as Object)));
    } finally {
      this.busy = false;
    }
  }

  private async toggleAutoUpdate(artifact: WebPublishArtifact, nextVal: boolean): Promise<void> {
    if (!this.canManage()) return;
    const fresh = this.requestGuard();
    this.busy = true;
    try {
      await this.model.repo().call(
        '/api/v1/artifacts/' + encodeURIComponent(artifact.id),
        'PATCH',
        Wire.payload(['expected_revision', 'auto_update_enabled'], [artifact.revision, nextVal]),
        util.generateRandomUUID()
      );
      if (!fresh()) return;
      Haptics.selection();
      await this.loadAll();
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      Haptics.error();
      toastCenter.error(tr(mapWebPublishConflict(err as Object)));
    } finally {
      this.busy = false;
    }
  }

  private confirmRevokeArtifact(artifact: WebPublishArtifact): void {
    const fresh = this.requestGuard();
    this.getUIContext().showAlertDialog({
      title: tr('web_publish_revoke_title'),
      message: tr('web_publish_revoke_body').replace('{name}', artifact.title || artifact.id),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('web_publish_revoke_action'),
        fontColor: Colors.danger,
        action: () => { if (fresh()) void this.revokeArtifact(artifact); }
      }
    });
  }

  private async revokeArtifact(artifact: WebPublishArtifact): Promise<void> {
    if (!this.canManage()) return;
    const fresh = this.requestGuard();
    this.busy = true;
    try {
      await this.model.repo().call(
        '/api/v1/artifacts/' + encodeURIComponent(artifact.id),
        'DELETE',
        Wire.payload(['expected_revision'], [artifact.revision]),
        util.generateRandomUUID()
      );
      if (!fresh()) return;
      Haptics.success();
      toastCenter.success(tr('web_publish_revoked_toast'));
      await this.loadAll();
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      Haptics.error();
      toastCenter.error(tr(mapWebPublishConflict(err as Object)));
    } finally {
      this.busy = false;
    }
  }

  private async republishArtifact(artifact: WebPublishArtifact): Promise<void> {
    if (!this.canManage()) return;
    const fresh = this.requestGuard();
    this.busy = true;
    try {
      await this.model.repo().call(
        '/api/v1/artifacts/' + encodeURIComponent(artifact.id) + '/republish',
        'POST',
        Wire.payload(['expected_revision', 'expires_in_days'], [artifact.revision, 7]),
        util.generateRandomUUID()
      );
      if (!fresh()) return;
      Haptics.success();
      toastCenter.success(tr('web_publish_published_toast'));
      await this.loadAll();
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      Haptics.error();
      toastCenter.error(tr(mapWebPublishConflict(err as Object)));
    } finally {
      this.busy = false;
    }
  }

  private confirmPermanentDelete(artifact: WebPublishArtifact): void {
    if (!canPermanentlyDeleteArtifact(artifact)) return;
    const fresh = this.requestGuard();
    this.getUIContext().showAlertDialog({
      title: tr('web_publish_perm_delete_title'),
      message: tr('web_publish_perm_delete_body').replace('{name}', artifact.title || artifact.id),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: {
        value: tr('web_publish_perm_delete_action'),
        fontColor: Colors.danger,
        action: () => {
          if (!fresh()) return;
          this.getUIContext().showAlertDialog({
            title: tr('web_publish_perm_delete_second_title'),
            message: tr('web_publish_perm_delete_second_body').replace('{name}', artifact.title || artifact.id),
            primaryButton: { value: tr('cancel'), action: () => {} },
            secondaryButton: {
              value: tr('web_publish_perm_delete_confirm_verb'),
              fontColor: Colors.danger,
              action: () => { if (fresh()) void this.executePermanentDelete(artifact); }
            }
          });
        }
      }
    });
  }

  private async executePermanentDelete(artifact: WebPublishArtifact): Promise<void> {
    if (!this.canManage() || !canPermanentlyDeleteArtifact(artifact)) return;
    const fresh = this.requestGuard();
    this.busy = true;
    try {
      await this.model.repo().call(
        permanentDeleteArtifactPath(artifact.id),
        'POST',
        buildPermanentDeletePayload(artifact.revision),
        util.generateRandomUUID()
      );
      if (!fresh()) return;
      this.artifacts = this.artifacts.filter((item: WebPublishArtifact) => item.id !== artifact.id);
      if (this.versionArtifact?.id === artifact.id) {
        this.versionArtifact = undefined;
        this.versions = [];
      }
      Haptics.success();
      toastCenter.success(tr('web_publish_perm_deleted_toast'));
      await this.loadAll();
    } catch (err) {
      if (!fresh() || this.showApprovalIfRequired(err as Object)) return;
      Haptics.error();
      toastCenter.error(tr(mapWebPublishConflict(err as Object)));
      await this.loadAll();
    } finally {
      this.busy = false;
    }
  }

  private statusTone(artifact: WebPublishArtifact): PersonaStatusTone {
    if (artifact.effectiveStatus === 'active') return 'unread';
    if (artifact.effectiveStatus === 'expired') return 'working';
    return 'danger';
  }

  @Builder originBanner(origin: WebPublishOrigin, drafted: boolean) {
    if (origin.isAgentSession) {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.spaceXs }) {
          SymbolGlyph(Symbols.agents).fontSize('13vp').fontColor([Colors.link]).accessibilityLevel('no')
          Text(tr(drafted ? 'web_publish_origin_drafted' : 'web_publish_origin_published')
            .replace('{session}', origin.sourceSessionTitle || tr('agents'))
            .replace('{computer}', origin.sourceMachineName || tr('machines')))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.link)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
        }
        .width('100%')
        .constraintSize({ minHeight: Tokens.controlBar })
        .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: 4, bottom: 4 })
      }
      .width('100%')
      .backgroundColor(Colors.control)
      .borderRadius(Tokens.radiusControl)
      .enabled(!!origin.sourceMachineId && !!origin.sourceSessionId)
      .onClick(() => {
        if (origin.sourceMachineId && origin.sourceSessionId) {
          this.onClose();
          this.onOpenAgentSession(origin.sourceMachineId, origin.sourceSessionId);
        }
      })
    }
  }

  build() {
    Column({ space: Tokens.spaceM }) {
      PersonaSheetHeader({
        title: tr('web_publish_title'),
        closeIdentity: 'web_publish.close',
        onClose: () => this.onClose()
      })

      Scroll() {
        Column({ space: Tokens.spaceM }) {
          if (this.loading && !this.config?.enabled) {
            Row() { LoadingProgress().width(28).height(28) }.width('100%').justifyContent(FlexAlign.Center).padding(Tokens.spaceXl)
          } else if (this.approvalRequired) {
            PersonaEmptyState({
              symbol: Symbols.device,
              title: tr('web_publish_owner_enrollment_title'),
              message: tr('web_publish_owner_enrollment'),
              identity: 'web_publish.approval',
              actionLabel: tr('retry'),
              onAction: () => { void this.loadAll(); }
            })
          } else if (!this.config && this.errorText) {
            PersonaEmptyState({
              symbol: Symbols.refresh,
              title: this.errorText,
              identity: 'web_publish.error',
              actionLabel: tr('retry'),
              onAction: () => { void this.loadAll(); }
            })
          } else if (this.config && !this.config.enabled) {
            PersonaEmptyState({
              symbol: $r('sys.symbol.globe_badge_heart'),
              title: tr('web_publish_disabled_title'),
              message: tr('web_publish_disabled_body'),
              identity: 'web_publish.disabled',
              actionLabel: tr('retry'),
              onAction: () => { void this.loadAll(); }
            })
          } else if (this.activeDraft) {
            Column({ space: Tokens.spaceM }) {
              PersonaSectionLabel({ text: tr('web_publish_draft_review') })
              Text(this.activeDraft.title || tr('web_publish_untitled'))
                .fontSize(Tokens.typeSize('pageTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('pageTitle'))
                .maxFontScale(Tokens.typeMaxScale('pageTitle'))
                .fontWeight(FontWeight.Bold)
                .fontColor(Colors.ink)
              if (this.activeDraft.summary) {
                Text(this.activeDraft.summary)
                  .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('secondary'))
                  .maxFontScale(Tokens.typeMaxScale('secondary'))
                  .fontColor(Colors.secondary)
              }
              Text(tr('web_publish_files_meta')
                .replace('{count}', String(this.activeDraft.fileCount))
                .replace('{size}', formatWebPublishBytes(this.activeDraft.totalBytes)) + ' · ' + tr('web_publish_net_' + this.activeDraft.networkLevel))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
              this.originBanner(this.activeDraft.origin, true)
              ForEach(this.activeDraft.warnings.slice(), (w: WebPublishWarning, idx: number) => {
                Text((w.file ? w.file + ': ' : '') + (w.message || tr('web_publish_warning_secret')))
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.danger)
                  .padding(Tokens.spaceS)
                  .backgroundColor(Colors.dangerWash)
                  .borderRadius(Tokens.radiusControl)
                  .width('100%')
              }, (w: WebPublishWarning, idx: number) => w.kind + ':' + w.file + ':' + String(idx))
              ForEach(this.activeDraft.fallbackReasons.slice(), (reason: string, idx: number) => {
                Text(reason)
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.working)
                  .padding(Tokens.spaceS)
                  .backgroundColor(Colors.workingWash)
                  .borderRadius(Tokens.radiusControl)
                  .width('100%')
              }, (reason: string, idx: number) => reason + ':' + String(idx))
              Flex({ wrap: FlexWrap.Wrap, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                ForEach(['1d', '7d', '30d', 'long_term'], (lt: string) => {
                  Button(tr('web_publish_life_' + lt), { type: ButtonType.Capsule })
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                    .backgroundColor(this.draftLifetime === lt ? Colors.action : Colors.control)
                    .fontColor(this.draftLifetime === lt ? Colors.onAction : Colors.ink)
                    .onClick(() => {
                      this.draftLifetime = lt === '1d' ? '1d' : (lt === '30d' ? '30d' : (lt === 'long_term' ? 'long_term' : '7d'));
                    })
                    .id('web_publish.draft.life.' + lt)
                }, (lt: string) => lt)
              }.width('100%')
              if (this.activeDraft.allowAutoUpdateOptIn) {
                Row({ space: Tokens.spaceS }) {
                  Text(tr('web_publish_auto_update_optin')).layoutWeight(1).fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink)
                  Toggle({ type: ToggleType.Switch, isOn: this.draftAutoUpdate })
                    .onChange((v: boolean) => { this.draftAutoUpdate = v; })
                    .id('web_publish.draft.auto_update')
                }.width('100%').constraintSize({ minHeight: Tokens.touch })
              }
              Row({ space: Tokens.spaceS }) {
                if (this.activeDraft.previewUrl) {
                  Button(tr('preview'), { type: ButtonType.Capsule })
                    .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                    .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                    .constraintSize({ minHeight: Tokens.touch })
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                    .backgroundColor(Colors.control)
                    .fontColor(Colors.link)
                    .onClick(() => { if (this.activeDraft) this.openSafeUrl(this.activeDraft.previewUrl, 'preview'); })
                    .id('web_publish.draft.preview')
                }
                Button(tr('web_publish_decline_action'), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                  .constraintSize({ minHeight: Tokens.touch })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.danger)
                  .enabled(!this.busy)
                  .onClick(() => { void this.declineActiveDraft(); })
                  .id('web_publish.draft.decline')
                Button(tr('web_publish_confirm_action'), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                  .constraintSize({ minHeight: Tokens.touch })
                  .layoutWeight(1)
                  .backgroundColor(Colors.action)
                  .fontColor(Colors.onAction)
                  .enabled(!this.busy)
                  .onClick(() => { void this.publishActiveDraft(); })
                  .id('web_publish.draft.publish')
              }.width('100%')
              Button(tr('back'), { type: ButtonType.Capsule })
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .constraintSize({ minHeight: Tokens.controlBar })
                .backgroundColor(Color.Transparent)
                .fontColor(Colors.secondary)
                .onClick(() => { this.activeDraft = undefined; })
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
          } else {
            if (this.errorText) {
              Text(this.errorText).fontSize(Tokens.typeSize('caption', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.danger).width('100%')
            }
            if (this.globallyPaused) {
              Text(tr('web_publish_paused_notice'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.working)
                .padding(Tokens.spaceM)
                .backgroundColor(Colors.workingWash)
                .borderRadius(Tokens.radiusControl)
                .width('100%')
            }

            Row({ space: Tokens.spaceS }) {
              TextInput({ text: this.query, placeholder: tr('web_publish_search_placeholder') })
                .layoutWeight(1)
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.control)
                .borderRadius(Tokens.radiusCapsule)
                .onChange((v: string) => { this.query = v; })
                .onFocus(() => { this.updateTextFocus(true); })
                .onBlur(() => { this.updateTextFocus(false); })
                .id('web_publish.search')
              Button(tr('web_publish_upload_action'), { type: ButtonType.Capsule })
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                .backgroundColor(Colors.action)
                .fontColor(Colors.onAction)
                .onClick(() => {
                  if (this.uploadOpen) this.releaseTextFocus();
                  this.uploadOpen = !this.uploadOpen;
                })
                .id('web_publish.upload_toggle')
            }.width('100%')

            if (this.uploadOpen) {
              Column({ space: Tokens.spaceXs }) {
                TextInput({ text: this.uploadTitle, placeholder: tr('title') })
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .backgroundColor(Colors.control)
                  .borderRadius(Tokens.radiusControl)
                  .onChange((v: string) => { this.uploadTitle = v; })
                  .onFocus(() => { this.updateTextFocus(true); })
                  .onBlur(() => { this.updateTextFocus(false); })
                TextInput({ text: this.uploadSummary, placeholder: tr('web_publish_summary_hint') })
                  .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .backgroundColor(Colors.control)
                  .borderRadius(Tokens.radiusControl)
                  .onChange((v: string) => { this.uploadSummary = v; })
                  .onFocus(() => { this.updateTextFocus(true); })
                  .onBlur(() => { this.updateTextFocus(false); })
                Button(tr('web_publish_choose_bundle'), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('buttonPrimary', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('buttonPrimary'))
                  .maxFontScale(Tokens.typeMaxScale('buttonPrimary'))
                  .constraintSize({ minHeight: Tokens.touch })
                  .width('100%')
                  .backgroundColor(Colors.action)
                  .fontColor(Colors.onAction)
                  .enabled(!this.busy)
                  .onClick(() => { void this.uploadLocalBundle(); })
                  .id('web_publish.upload.pick')
              }
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
            }

            Flex({ wrap: FlexWrap.Wrap, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
              ForEach(['all', 'active', 'expired', 'revoked'], (fk: string) => {
                Button(tr('web_publish_filter_' + fk), { type: ButtonType.Capsule })
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor(this.filter === fk ? Colors.action : Colors.control)
                  .fontColor(this.filter === fk ? Colors.onAction : Colors.ink)
                  .onClick(() => {
                    this.filter = fk === 'active' ? 'active' : (fk === 'expired' ? 'expired' : (fk === 'revoked' ? 'revoked' : 'all'));
                  })
                  .id('web_publish.filter.' + fk)
              }, (fk: string) => fk)
            }.width('100%')

            if (this.drafts.length > 0) {
              PersonaSectionLabel({ text: tr('web_publish_pending_drafts') })
              ForEach(this.drafts, (d: WebPublishDraft) => {
                Column({ space: Tokens.spaceXs }) {
                  Row({ space: Tokens.spaceS }) {
                    Text(d.title || tr('web_publish_untitled')).fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('cardTitle')).maxFontScale(Tokens.typeMaxScale('cardTitle')).fontWeight(FontWeight.Medium).fontColor(Colors.ink).layoutWeight(1)
                    Button(tr('review'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .constraintSize({ minHeight: Tokens.controlBar })
                      .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                      .backgroundColor(Colors.action)
                      .fontColor(Colors.onAction)
                      .onClick(() => { void this.openDraftReview(d); })
                      .id('web_publish.draft.open.' + d.id)
                  }.width('100%')
                  this.originBanner(d.origin, true)
                }
                .width('100%')
                .padding(Tokens.spaceM)
                .backgroundColor(Colors.surface)
                .borderRadius(PhoneStyle.cardRadius)
              }, (d: WebPublishDraft) => d.id + ':' + String(d.revision))
            }

            if (this.versionArtifact) {
              Column({ space: Tokens.spaceS }) {
                Row({ space: Tokens.spaceS }) {
                  PersonaSectionLabel({ text: tr('web_publish_versions_heading') + ' · ' + (this.versionArtifact.title || this.versionArtifact.id) }).layoutWeight(1)
                  Button(tr('close'), { type: ButtonType.Capsule })
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                    .backgroundColor(Colors.control)
                    .fontColor(Colors.ink)
                    .onClick(() => { this.versionArtifact = undefined; this.versions = []; })
                }.width('100%')
                ForEach(this.versions, (ver: WebPublishVersion) => {
                  Row({ space: Tokens.spaceS }) {
                    Column({ space: 2 }) {
                      Text('v' + String(ver.version) + ' · ' + (ver.title || tr('web_publish_untitled')))
                        .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi')).fontColor(Colors.ink)
                      Text(ver.createdAt + ' · ' + formatWebPublishBytes(ver.totalBytes))
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary)
                    }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                    Button(tr('web_publish_restore_action'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .constraintSize({ minHeight: Tokens.controlBar })
                      .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                      .backgroundColor(Colors.control)
                      .fontColor(Colors.link)
                      .onClick(() => { if (this.versionArtifact) void this.restoreVersion(this.versionArtifact, ver); })
                      .id('web_publish.version.restore.' + String(ver.version))
                  }.width('100%')
                }, (ver: WebPublishVersion) => String(ver.version))
              }
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.surface)
              .borderRadius(PhoneStyle.cardRadius)
            }

            if (filterWebPublishArtifacts(this.artifacts, this.filter, this.query).length === 0) {
              PersonaEmptyState({
                symbol: $r('sys.symbol.globe_badge_heart'),
                title: tr('web_publish_empty_title'),
                message: tr('web_publish_empty_body'),
                identity: 'web_publish.empty'
              })
            } else {
              ForEach(filterWebPublishArtifacts(this.artifacts, this.filter, this.query), (item: WebPublishArtifact) => {
                Column({ space: Tokens.spaceS }) {
                  Row({ space: Tokens.spaceS }) {
                    Text(item.title || tr('web_publish_untitled'))
                      .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('cardTitle'))
                      .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.ink)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                      .layoutWeight(1)
                    PersonaStatusPill({
                      label: tr('web_publish_status_' + item.effectiveStatus),
                      tone: this.statusTone(item)
                    })
                  }.width('100%')
                  if (item.summary) {
                    Text(item.summary).fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary')).fontColor(Colors.secondary).maxLines(2)
                  }
                  Text(tr('web_publish_files_meta')
                    .replace('{count}', String(item.fileCount))
                    .replace('{size}', formatWebPublishBytes(item.totalBytes)) + ' · ' + tr('web_publish_views_count').replace('{count}', String(item.views)))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                  this.originBanner(item.origin, false)

                  if (item.autoUpdate && item.effectiveStatus !== 'revoked') {
                    Row({ space: Tokens.spaceS }) {
                      Text(tr('web_publish_auto_update_on')).layoutWeight(1).fontSize(Tokens.typeSize('caption', this.env.isCompactSlab)).minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption')).fontColor(Colors.secondary)
                      Button(tr('web_publish_turn_off_auto'), { type: ButtonType.Capsule })
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .constraintSize({ minHeight: Tokens.controlBar })
                        .padding({ left: Tokens.spaceS, right: Tokens.spaceS })
                        .backgroundColor(Colors.control)
                        .fontColor(Colors.ink)
                        .onClick(() => { void this.toggleAutoUpdate(item, false); })
                        .id('web_publish.auto_off.' + item.id)
                    }.width('100%')
                  }

                  Flex({ wrap: FlexWrap.Wrap, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                    if (item.effectiveStatus === 'active' && item.url) {
                      Button(tr('open'), { type: ButtonType.Capsule })
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .constraintSize({ minHeight: Tokens.controlBar })
                        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                        .backgroundColor(Colors.control)
                        .fontColor(Colors.link)
                        .onClick(() => this.openSafeUrl(item.url, 'published'))
                        .id('web_publish.open.' + item.id)
                      Button(tr('share_copy_link'), { type: ButtonType.Capsule })
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .constraintSize({ minHeight: Tokens.controlBar })
                        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                        .backgroundColor(Colors.control)
                        .fontColor(Colors.ink)
                        .onClick(() => { void this.copyPublishedLink(item); })
                        .id('web_publish.copy.' + item.id)
                    }
                    Button(tr('web_publish_versions_action'), { type: ButtonType.Capsule })
                      .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('caption'))
                      .maxFontScale(Tokens.typeMaxScale('caption'))
                      .constraintSize({ minHeight: Tokens.controlBar })
                      .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                      .backgroundColor(Colors.control)
                      .fontColor(Colors.ink)
                      .onClick(() => { void this.openVersions(item); })
                      .id('web_publish.versions.' + item.id)

                    if (item.effectiveStatus !== 'revoked') {
                      Button(tr('web_publish_revoke_action'), { type: ButtonType.Capsule })
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .constraintSize({ minHeight: Tokens.controlBar })
                        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                        .backgroundColor(Colors.dangerWash)
                        .fontColor(Colors.danger)
                        .onClick(() => this.confirmRevokeArtifact(item))
                        .id('web_publish.revoke.' + item.id)
                    } else {
                      Button(tr('web_publish_republish_action'), { type: ButtonType.Capsule })
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .constraintSize({ minHeight: Tokens.controlBar })
                        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                        .backgroundColor(Colors.control)
                        .fontColor(Colors.link)
                        .onClick(() => { void this.republishArtifact(item); })
                        .id('web_publish.republish.' + item.id)
                    }

                    if (canPermanentlyDeleteArtifact(item)) {
                      Button(tr('web_publish_perm_delete_action'), { type: ButtonType.Capsule })
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .constraintSize({ minHeight: Tokens.controlBar })
                        .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                        .backgroundColor(Colors.dangerWash)
                        .fontColor(Colors.danger)
                        .onClick(() => this.confirmPermanentDelete(item))
                        .id('web_publish.perm_delete.' + item.id)
                    }
                  }.width('100%')
                }
                .width('100%')
                .alignItems(HorizontalAlign.Start)
                .padding(Tokens.spaceL)
                .backgroundColor(Colors.surface)
                .borderRadius(PhoneStyle.cardRadius)
                .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
                .id('web_publish.row.' + item.id)
              }, (item: WebPublishArtifact) => item.id + ':' + String(item.revision) + ':' + item.effectiveStatus + ':' + (item.autoUpdate ? '1' : '0'))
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
    .id('web_publish.page')
  }
}
