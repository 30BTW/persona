import { i18n } from '@kit.LocalizationKit';
import { LengthMetrics } from '@kit.ArkUI';
import { supportedInterfaceLocale } from '../core/ClientLocale';
import type { ExtensionClientSupportPresentation } from '../core/ExtensionSchedulesClients';
import {
  DEFAULT_HARMONY_EXTENSION_PLATFORM,
  presentExtensionClientSupport,
  readExtensionClientsField
} from '../core/ExtensionSchedulesClients';
import type {
  HarmonyIntegrationCapability,
  HarmonyIntegrationCatalog,
  HarmonyIntegrationDetail,
  HarmonyIntegrationFilterKey,
  HarmonyIntegrationItem,
  HarmonyIntegrationSection,
  HarmonyIntegrationSourceStatus,
  LegacyHubConnector
} from '../core/IntegrationsV2';
import {
  connectorsHostedByExtension,
  countDeduplicatedIntegrations,
  countForIntegrationFilter,
  deduplicateCatalogWithHostedConnectors,
  degradedHarmonyIntegrationSources,
  filterHarmonyIntegrationItems,
  HARMONY_INTEGRATION_FILTERS,
  INTEGRATIONS_MANAGER_HEADER,
  integrationsCatalogPath,
  integrationsDetailPath,
  integrationLegacyTargetForRef,
  integrationSectionLabelKey,
  integrationStateLabelKey,
  parseHarmonyIntegrationCatalog,
  parseHarmonyIntegrationDetail,
  parseHubConnectorsResponse
} from '../core/IntegrationsV2';
import type { HarmonyCodeIntelProviderMeta } from '../core/CodeIntelligence';
import { extractCodeIntelligenceProviders } from '../core/CodeIntelligence';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaStatusPill, PersonaStatusTone } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Symbols } from '../design/Symbols';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { PersonaEmptyState } from './PersonaEmptyState';

@ComponentV2
export struct IntegrationsV2Page {
  @Require @Param model: ClientModel;
  @Param active: boolean = true;
  @Event onOpenLegacyTarget: (page: string, id: string, title: string) => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private loading: boolean = false;
  @Local private loadError: string = '';
  @Local private catalog: HarmonyIntegrationCatalog | undefined = undefined;
  @Local private filter: HarmonyIntegrationFilterKey = 'all';
  @Local private query: string = '';
  @Local private codeIntelProviders: HarmonyCodeIntelProviderMeta[] = [];
  @Local private extensionClientsById: Record<string, string[]> = {};
  @Local private extensionDeclaredConnectors: Record<string, string[]> = {};
  @Local private installedExtensionIds: string[] = [];
  @Local private hubConnectors: LegacyHubConnector[] = [];

  @Local private selectedItem: HarmonyIntegrationItem | undefined = undefined;
  @Local private detailLoading: boolean = false;
  @Local private detailError: string = '';
  @Local private detail: HarmonyIntegrationDetail | undefined = undefined;

  private mounted: boolean = false;
  private listSeq: number = 0;
  private detailSeq: number = 0;
  private loadedScope: string = '';
  private loadedGeneration: number = -1;
  private loadedManager: string = '';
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
    void this.loadCatalog();
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.listSeq++;
    this.detailSeq++;
    this.releaseTextFocus();
  }

  private effectiveManager(owner: ClientModel): string {
    return (owner.profile.manager || owner.rosterDefaultId || '').trim();
  }

  private resetForOwnerChange(): void {
    this.releaseTextFocus();
    this.listSeq++;
    this.detailSeq++;
    this.catalog = undefined;
    this.codeIntelProviders = [];
    this.extensionClientsById = {};
    this.extensionDeclaredConnectors = {};
    this.installedExtensionIds = [];
    this.hubConnectors = [];
    this.selectedItem = undefined;
    this.detail = undefined;
    this.detailError = '';
    this.detailLoading = false;
    this.loadError = '';
    this.loading = false;
    this.filter = 'all';
    this.query = '';
  }

  @Monitor('active', 'model.connected', 'model.profile', 'model.assistantSettingsRevision')
  onScopeChanged(): void {
    const scope = this.model.scope();
    const generation = this.model.connectionGeneration();
    const manager = this.effectiveManager(this.model);
    const ownerChanged = scope !== this.loadedScope || generation !== this.loadedGeneration || manager !== this.loadedManager;
    if (ownerChanged) {
      this.resetForOwnerChange();
    }
    if (!this.mounted || !this.active) return;
    if (!ownerChanged) {
      this.selectedItem = undefined;
      this.detail = undefined;
      this.detailError = '';
      this.detailLoading = false;
    }
    void this.loadCatalog();
  }

  private integrationUiLocaleTag(): string {
    if (this.model.language && this.model.language !== 'default') return this.model.language;
    try {
      return i18n.System.getSystemLanguage() || 'en';
    } catch (_) {
      return 'en';
    }
  }

  private managerHeaders(owner: ClientModel): Record<string, string> | undefined {
    const manager = this.effectiveManager(owner);
    const language = (owner.language || '').trim();
    if (!manager && (!language || language === 'default')) return undefined;
    const headers: Record<string, string> = {};
    if (manager) headers[INTEGRATIONS_MANAGER_HEADER] = manager;
    if (language && language !== 'default') {
      headers['Accept-Language'] = supportedInterfaceLocale(language);
    }
    return headers;
  }

  private integrationClientSupport(item: HarmonyIntegrationItem | undefined): ExtensionClientSupportPresentation {
    if (!item || item.ref.kind !== 'extension') {
      return { platforms: [], isSupported: true, badgeText: '', unsupportedNotice: '', hasContent: false };
    }
    const clients = this.extensionClientsById[item.ref.id] || [];
    return presentExtensionClientSupport(
      clients,
      tr,
      DEFAULT_HARMONY_EXTENSION_PLATFORM,
      this.integrationUiLocaleTag()
    );
  }

  private async loadCatalog(): Promise<void> {
    const owner = this.model;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const manager = this.effectiveManager(owner);
    const ownerChanged = scope !== this.loadedScope || generation !== this.loadedGeneration || manager !== this.loadedManager;
    if (ownerChanged) {
      this.catalog = undefined;
      this.codeIntelProviders = [];
    }
    this.loadedScope = scope;
    this.loadedGeneration = generation;
    this.loadedManager = manager;
    const seq = ++this.listSeq;
    if (!owner.connected && !owner.demo) {
      this.loading = false;
      this.loadError = tr('offline');
      return;
    }
    const fresh = (): boolean => this.mounted && seq === this.listSeq && owner === this.model && owner.owns(generation, scope);
    this.loading = true;
    this.loadError = '';
    try {
      const raw = await owner.repo().call(
        integrationsCatalogPath(),
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.managerHeaders(owner)
      );
      if (!fresh()) return;
      const parsed = parseHarmonyIntegrationCatalog(raw, manager);
      if (!parsed) {
        this.catalog = undefined;
        this.codeIntelProviders = [];
        this.loadError = tr('failed');
        return;
      }
      this.catalog = parsed;
      this.loadError = '';
      void this.loadCodeIntelExtensionMetadata(owner, generation, scope, seq);
    } catch (err) {
      if (!fresh()) return;
      this.codeIntelProviders = [];
      this.loadError = trError(err instanceof Error ? err.message : 'failed');
    } finally {
      if (fresh()) this.loading = false;
    }
  }

  private async loadCodeIntelExtensionMetadata(
    owner: ClientModel,
    generation: number,
    scope: string,
    seq: number
  ): Promise<void> {
    try {
      const raw = await owner.repo().call(
        '/api/v1/extensions',
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.managerHeaders(owner)
      );
      if (!this.mounted || seq !== this.listSeq || owner !== this.model || !owner.owns(generation, scope)) return;
      const rows = Wire.rows(raw, 'extensions');
      const fallback = rows.length > 0 ? rows : Wire.rows(raw, 'plugins');
      this.codeIntelProviders = extractCodeIntelligenceProviders(fallback);
      const clientMap: Record<string, string[]> = {};
      const declaredMap: Record<string, string[]> = {};
      const installedIds: string[] = [];
      for (const row of fallback) {
        const id = Wire.text(row, 'id');
        if (!id) continue;
        installedIds.push(id);
        const clients = readExtensionClientsField(row);
        if (clients.length > 0) clientMap[id] = clients;
        const contributes = Wire.object(row, 'contributes');
        const declared = Wire.strings(contributes, 'connectors');
        if (declared.length > 0) declaredMap[id] = declared;
      }
      this.extensionClientsById = clientMap;
      this.extensionDeclaredConnectors = declaredMap;
      this.installedExtensionIds = installedIds;
      try {
        const connectorsRaw = await owner.repo().call(
          '/api/v1/connectors?all=1',
          'GET',
          {},
          '',
          undefined,
          false,
          undefined,
          false,
          undefined,
          this.managerHeaders(owner)
        );
        if (!this.mounted || seq !== this.listSeq || owner !== this.model || !owner.owns(generation, scope)) return;
        this.hubConnectors = parseHubConnectorsResponse(connectorsRaw, this.effectiveManager(owner));
      } catch (_) {
        // Optional connectors enrichment; /api/v1/assistant/integrations remains primary.
      }
    } catch (_) {
      // Optional extension metadata enrichment; catalog stays authoritative.
    }
  }

  private async openDetail(item: HarmonyIntegrationItem): Promise<void> {
    this.releaseTextFocus();
    Haptics.selection();
    this.selectedItem = item;
    this.detail = undefined;
    this.detailError = '';
    const owner = this.model;
    const seq = ++this.detailSeq;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const manager = this.effectiveManager(owner);
    const fresh = (): boolean => this.mounted && seq === this.detailSeq && owner === this.model && owner.owns(generation, scope);
    this.detailLoading = true;
    try {
      const raw = await owner.repo().call(
        integrationsDetailPath(item.ref.kind, item.ref.id),
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        this.managerHeaders(owner)
      );
      if (!fresh()) return;
      const parsed = parseHarmonyIntegrationDetail(raw, manager, item.ref.kind, item.ref.id);
      if (!parsed) {
        this.detailError = tr('failed');
        return;
      }
      this.detail = parsed;
    } catch (err) {
      if (!fresh()) return;
      this.detailError = trError(err instanceof Error ? err.message : 'failed');
    } finally {
      if (fresh()) this.detailLoading = false;
    }
  }

  private closeDetail(): void {
    Haptics.selection();
    this.detailSeq++;
    this.selectedItem = undefined;
    this.detail = undefined;
    this.detailError = '';
    this.detailLoading = false;
  }

  private isCodeIntelExtension(item: HarmonyIntegrationItem): boolean {
    if (item.ref.kind !== 'extension') return false;
    return this.codeIntelProviders.some((p: HarmonyCodeIntelProviderMeta) => p.extensionId === item.ref.id);
  }

  private stateTone(state: string): PersonaStatusTone {
    if (state === 'available') return 'unread';
    if (state === 'needs_setup' || state === 'module_off') return 'working';
    if (state === 'unavailable') return 'danger';
    return 'neutral';
  }

  private filterLabel(key: HarmonyIntegrationFilterKey): string {
    const base = tr('integrations_v2_filter_' + key);
    if (!this.catalog) return base;
    const deduped = deduplicateCatalogWithHostedConnectors(this.catalog.items, this.installedExtensionIds);
    const count = this.installedExtensionIds.length > 0 || deduped.length !== this.catalog.items.length
      ? countDeduplicatedIntegrations(deduped, key)
      : countForIntegrationFilter(this.catalog.counts, key);
    return base + ' (' + String(count) + ')';
  }

  @Computed get visibleItems(): HarmonyIntegrationItem[] {
    if (!this.catalog) return [];
    const deduped = deduplicateCatalogWithHostedConnectors(this.catalog.items, this.installedExtensionIds);
    return filterHarmonyIntegrationItems(deduped, this.filter, this.query);
  }

  private hostedConnectorsForItem(item: HarmonyIntegrationItem | undefined): LegacyHubConnector[] {
    if (!item || item.ref.kind !== 'extension') return [];
    const declaredIds = this.extensionDeclaredConnectors[item.ref.id] || [];
    return connectorsHostedByExtension(this.hubConnectors, item.ref.id, declaredIds);
  }

  @Computed get degradedSources(): HarmonyIntegrationSourceStatus[] {
    if (!this.catalog) return [];
    return degradedHarmonyIntegrationSources(this.catalog.availability);
  }

  @Builder availabilityBanner(entries: HarmonyIntegrationSourceStatus[]) {
    Column({ space: Tokens.spaceXs }) {
      ForEach(entries, (entry: HarmonyIntegrationSourceStatus) => {
        Row({ space: Tokens.spaceS }) {
          SymbolGlyph($r('sys.symbol.exclamationmark_triangle_fill'))
            .fontSize('16vp')
            .fontColor([Colors.working])
            .accessibilityLevel('no')
          Text(
            tr('integrations_v2_source_degraded')
              .replace('{source}', entry.source)
              .replace('{state}', tr(integrationStateLabelKey(entry.availability.state)))
          )
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.ink)
            .layoutWeight(1)
        }
        .width('100%')
        .padding(Tokens.spaceM)
        .backgroundColor($r('app.color.todo_review_caution_fill'))
        .borderRadius(Tokens.radiusControl)
        .id('integrations.v2.degraded.' + entry.source)
      }, (entry: HarmonyIntegrationSourceStatus) => entry.source + ':' + entry.availability.state + ':' + entry.availability.reason)
    }
    .width('100%')
  }

  @Builder detailView() {
    List({ space: Tokens.spaceM }) {
      ListItem() {
        Row({ space: Tokens.spaceS }) {
          Button({ type: ButtonType.Capsule }) {
            Row({ space: Tokens.spaceXs }) {
              SymbolGlyph($r('sys.symbol.chevron_left')).fontSize('14vp').fontColor([Colors.link]).accessibilityLevel('no')
              Text(tr('integrations_v2_back_to_list'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
            }
          }
          .constraintSize({ minHeight: Tokens.controlBar })
          .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
          .backgroundColor(Colors.control)
          .onClick(() => this.closeDetail())
          .id('integrations.v2.detail.back')

          Blank()

          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(Symbols.refresh).fontSize('16vp').fontColor([Colors.ink]).accessibilityLevel('no')
          }
          .attributeModifier(ButtonStyles.icon)
          .width(Tokens.touch)
          .height(Tokens.touch)
          .accessibilityText(tr('retry'))
          .enabled(!this.detailLoading)
          .onClick(() => {
            if (this.selectedItem) void this.openDetail(this.selectedItem);
          })
          .id('integrations.v2.detail.refresh')
        }
        .width('100%')
      }

      if (this.selectedItem) {
        ListItem() {
          Column({ space: Tokens.spaceS }) {
            Row({ space: Tokens.spaceS }) {
              Text(this.detail?.item.name || this.selectedItem.name)
                .fontSize(Tokens.typeSize('pageTitle', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('pageTitle'))
                .maxFontScale(Tokens.typeMaxScale('pageTitle'))
                .fontWeight(FontWeight.Bold)
                .fontColor(Colors.ink)
                .layoutWeight(1)
              PersonaStatusPill({
                label: tr(integrationStateLabelKey((this.detail?.item || this.selectedItem).availability.state)),
                tone: this.stateTone((this.detail?.item || this.selectedItem).availability.state)
              })
            }
            .width('100%')

            Flex({ wrap: FlexWrap.Wrap, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
              ForEach((this.detail?.item || this.selectedItem).capabilities, (cap: HarmonyIntegrationCapability) => {
                PersonaStatusPill({
                  label: tr('integrations_v2_filter_' + cap),
                  tone: 'neutral'
                })
              }, (cap: HarmonyIntegrationCapability) => cap)
              if (this.isCodeIntelExtension(this.detail?.item || this.selectedItem)) {
                PersonaStatusPill({
                  label: tr('code_intel_badge'),
                  tone: 'ai'
                })
              }
              if (this.integrationClientSupport(this.detail?.item || this.selectedItem).badgeText) {
                PersonaStatusPill({
                  label: this.integrationClientSupport(this.detail?.item || this.selectedItem).badgeText,
                  tone: 'neutral'
                })
              }
            }
            if (this.integrationClientSupport(this.detail?.item || this.selectedItem).unsupportedNotice) {
              Text(this.integrationClientSupport(this.detail?.item || this.selectedItem).unsupportedNotice)
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .width('100%')
                .id('integrations.v2.detail.clients_notice')
            }

            if (integrationLegacyTargetForRef((this.detail?.item || this.selectedItem).ref).page) {
              Button(tr('integrations_v2_open_settings'), { type: ButtonType.Capsule })
                .constraintSize({ minHeight: Tokens.controlBar })
                .padding({ left: Tokens.spaceL, right: Tokens.spaceL })
                .backgroundColor(Colors.action)
                .fontColor(Colors.onAction)
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .onClick(() => {
                  const targetItem = this.detail?.item || this.selectedItem;
                  if (!targetItem) return;
                  const target = integrationLegacyTargetForRef(targetItem.ref);
                  if (target.page) {
                    Haptics.tap();
                    this.onOpenLegacyTarget(target.page, target.id, targetItem.name);
                  }
                })
                .id('integrations.v2.detail.open_settings')
            }
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        }
      }

      if (this.detailLoading) {
        ListItem() {
          Row() { LoadingProgress().width(28).height(28) }.width('100%').justifyContent(FlexAlign.Center).padding(Tokens.spaceL)
        }
      } else if (this.detailError) {
        ListItem() {
          Row({ space: Tokens.spaceS }) {
            Text(this.detailError)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.danger)
              .layoutWeight(1)
            Button(tr('retry'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .fontColor(Colors.link)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .onClick(() => {
                if (this.selectedItem) void this.openDetail(this.selectedItem);
              })
          }
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
        }
      } else if (this.detail) {
        if (degradedHarmonyIntegrationSources(this.detail.availability).length > 0) {
          ListItem() {
            this.availabilityBanner(degradedHarmonyIntegrationSources(this.detail!.availability))
          }
        }
        ForEach(this.detail.sections, (section: HarmonyIntegrationSection, index: number) => {
          ListItem() {
            Column({ space: Tokens.spaceS }) {
              Row({ space: Tokens.spaceS }) {
                Text(tr(integrationSectionLabelKey(section.kind)))
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .fontWeight(600)
                  .fontColor(Colors.ink)
                  .layoutWeight(1)
                PersonaStatusPill({
                  label: tr(section.edit === 'settings' ? 'integrations_v2_edit_settings' : 'integrations_v2_edit_read_only'),
                  tone: section.edit === 'settings' ? 'needs' : 'neutral'
                })
                PersonaStatusPill({
                  label: tr(integrationStateLabelKey(section.availability.state)),
                  tone: this.stateTone(section.availability.state)
                })
              }
              .width('100%')

              if (section.configuration_groups.length > 0) {
                Flex({ wrap: FlexWrap.Wrap, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                  ForEach(section.configuration_groups, (group: string) => {
                    Text(group)
                      .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('badge'))
                      .maxFontScale(Tokens.typeMaxScale('badge'))
                      .fontColor(Colors.secondary)
                      .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: 3, bottom: 3 })
                      .backgroundColor(Colors.control)
                      .borderRadius(Tokens.radiusCapsule)
                  }, (group: string) => group)
                }
              }

              if (section.credentials_read_only) {
                Row({ space: Tokens.spaceXs }) {
                  SymbolGlyph($r('sys.symbol.lock')).fontSize('14vp').fontColor([Colors.secondary]).accessibilityLevel('no')
                  Text(tr('integrations_v2_credentials_read_only'))
                    .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontColor(Colors.secondary)
                    .layoutWeight(1)
                }
                .width('100%')
              }

              if (section.edit === 'settings' && integrationLegacyTargetForRef(section.ref).page) {
                Button(tr('integrations_v2_open_settings'), { type: ButtonType.Capsule })
                  .constraintSize({ minHeight: Tokens.controlBar })
                  .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
                  .backgroundColor(Colors.control)
                  .fontColor(Colors.link)
                  .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .onClick(() => {
                    const target = integrationLegacyTargetForRef(section.ref);
                    if (target.page) {
                      Haptics.tap();
                      this.onOpenLegacyTarget(target.page, target.id, this.detail?.item.name || section.ref.id);
                    }
                  })
                  .id('integrations.v2.section.open.' + section.kind + '.' + String(index))
              }
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
            .padding(Tokens.spaceL)
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
          }
          .id('integrations.v2.section.' + section.kind + '.' + String(index))
        }, (section: HarmonyIntegrationSection, index: number) => section.kind + ':' + section.ref.kind + ':' + section.ref.id + ':' + String(index))
      }
      if (this.hostedConnectorsForItem(this.detail?.item || this.selectedItem).length > 0) {
        ListItem() {
          Column({ space: Tokens.spaceS }) {
            PersonaSectionLabel({ text: tr('integrations_hosted_connectors') })
            ForEach(this.hostedConnectorsForItem(this.detail?.item || this.selectedItem), (conn: LegacyHubConnector) => {
              Button({ type: ButtonType.Normal }) {
                Row({ space: Tokens.spaceS }) {
                  Column({ space: 2 }) {
                    Text(conn.name || conn.id)
                      .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('bodyUi'))
                      .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.ink)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                    if (conn.description) {
                      Text(conn.description)
                        .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontColor(Colors.secondary)
                        .maxLines(2)
                        .textOverflow({ overflow: TextOverflow.Ellipsis })
                    }
                  }.layoutWeight(1).alignItems(HorizontalAlign.Start)
                  PersonaStatusPill({
                    label: tr(conn.connected ? 'integrations_v2_state_available' : 'offline'),
                    tone: conn.connected ? 'unread' : 'neutral'
                  })
                }
                .width('100%')
                .constraintSize({ minHeight: Tokens.touch })
                .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
              }
              .width('100%')
              .padding(0)
              .backgroundColor(Color.Transparent)
              .onClick(() => {
                Haptics.tap();
                this.onOpenLegacyTarget('connector_detail', conn.id, conn.name || conn.id);
              })
              .id('integrations.v2.hosted_connector.' + conn.id)
            }, (conn: LegacyHubConnector) => conn.id + ':' + (conn.connected ? '1' : '0'))
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
          .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
        }
      }
    }
    .width('100%')
    .height('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.spaceXl })
    .backgroundColor(Colors.grouped)
    .id('integrations.v2.detail')
  }

  @Builder catalogView() {
    List({ space: Tokens.spaceM }) {
      ListItem() {
        Row({ space: Tokens.spaceS }) {
          Row({ space: Tokens.spaceXs }) {
            SymbolGlyph($r('sys.symbol.magnifyingglass')).fontSize('16vp').fontColor([Colors.secondary]).accessibilityLevel('no')
            TextInput({ text: this.query, placeholder: tr('integrations_v2_search_placeholder') })
              .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .constraintSize({ minHeight: Tokens.controlBar })
              .backgroundColor(Color.Transparent)
              .layoutWeight(1)
              .onChange((val: string) => { this.query = val; })
              .onFocus(() => { this.updateTextFocus(true); })
              .onBlur(() => { this.updateTextFocus(false); })
              .id('integrations.v2.search')
          }
          .layoutWeight(1)
          .padding({ left: Tokens.spaceM, right: Tokens.spaceS })
          .backgroundColor(Colors.control)
          .borderRadius(Tokens.radiusCapsule)

          Button({ type: ButtonType.Circle }) {
            SymbolGlyph(Symbols.refresh).fontSize('16vp').fontColor([Colors.ink]).accessibilityLevel('no')
          }
          .attributeModifier(ButtonStyles.icon)
          .width(Tokens.touch)
          .height(Tokens.touch)
          .accessibilityText(tr('retry'))
          .enabled(!this.loading)
          .onClick(() => {
            Haptics.tap();
            void this.loadCatalog();
          })
          .id('integrations.v2.refresh')
        }
        .width('100%')
      }

      ListItem() {
        Flex({ wrap: FlexWrap.Wrap, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceS), cross: LengthMetrics.vp(Tokens.spaceS) } }) {
          ForEach(HARMONY_INTEGRATION_FILTERS.slice(), (key: HarmonyIntegrationFilterKey) => {
            Button(this.filterLabel(key), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(this.filter === key ? Colors.action : Colors.control)
              .fontColor(this.filter === key ? Colors.onAction : Colors.ink)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .onClick(() => {
                Haptics.selection();
                this.filter = key;
              })
              .id('integrations.v2.filter.' + key)
          }, (key: HarmonyIntegrationFilterKey) => key + ':' + this.filterLabel(key))
        }
        .width('100%')
      }

      if (this.degradedSources.length > 0) {
        ListItem() {
          this.availabilityBanner(this.degradedSources)
        }
      }

      if (this.loading && !this.catalog) {
        ListItem() {
          Row() { LoadingProgress().width(28).height(28) }.width('100%').justifyContent(FlexAlign.Center).padding(Tokens.spaceXl)
        }
      } else if (this.loadError && !this.catalog) {
        ListItem() {
          Row({ space: Tokens.spaceS }) {
            Text(this.loadError)
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.danger)
              .layoutWeight(1)
            Button(tr('retry'), { type: ButtonType.Capsule })
              .constraintSize({ minHeight: Tokens.controlBar })
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .fontColor(Colors.link)
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .onClick(() => { void this.loadCatalog(); })
              .id('integrations.v2.retry')
          }
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.surface)
          .borderRadius(PhoneStyle.cardRadius)
        }
      } else if (this.visibleItems.length === 0) {
        ListItem() {
          PersonaEmptyState({
            symbol: Symbols.apps,
            title: tr('integrations_v2_empty_title'),
            message: tr('integrations_v2_empty_message'),
            identity: 'integrations.v2.empty',
            actionLabel: tr('retry'),
            onAction: () => { void this.loadCatalog(); }
          })
        }
      } else {
        ListItem() {
          Column({ space: 0 }) {
            PersonaSectionLabel({ text: tr('integrations_v2_title') })
            Column({ space: 0 }) {
              ForEach(this.visibleItems, (item: HarmonyIntegrationItem, idx: number) => {
                Column({ space: 0 }) {
                  Button({ type: ButtonType.Normal }) {
                    Row({ space: Tokens.spaceM }) {
                      Column({ space: Tokens.spaceXxs }) {
                        Row({ space: Tokens.spaceXs }) {
                          Text(item.name)
                            .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                            .minFontScale(Tokens.typeMinScale('cardTitle'))
                            .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                            .fontWeight(600)
                            .fontColor(Colors.ink)
                            .maxLines(1)
                            .textOverflow({ overflow: TextOverflow.Ellipsis })
                            .layoutWeight(1)
                          PersonaStatusPill({
                            label: tr(integrationStateLabelKey(item.availability.state)),
                            tone: this.stateTone(item.availability.state)
                          })
                        }
                        .width('100%')

                        Flex({ wrap: FlexWrap.Wrap, alignContent: FlexAlign.Center, space: { main: LengthMetrics.vp(Tokens.spaceXs), cross: LengthMetrics.vp(Tokens.spaceXs) } }) {
                          ForEach(item.capabilities, (cap: HarmonyIntegrationCapability) => {
                            Text(tr('integrations_v2_filter_' + cap))
                              .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                              .minFontScale(Tokens.typeMinScale('badge'))
                              .maxFontScale(Tokens.typeMaxScale('badge'))
                              .fontColor(Colors.secondary)
                              .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 2, bottom: 2 })
                              .backgroundColor(Colors.control)
                              .borderRadius(Tokens.radiusCapsule)
                          }, (cap: HarmonyIntegrationCapability) => cap)
                          if (this.isCodeIntelExtension(item)) {
                            Text(tr('code_intel_badge'))
                              .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                              .minFontScale(Tokens.typeMinScale('badge'))
                              .maxFontScale(Tokens.typeMaxScale('badge'))
                              .fontColor(Colors.ai)
                              .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 2, bottom: 2 })
                              .backgroundColor(Colors.aiWash)
                              .borderRadius(Tokens.radiusCapsule)
                          }
                          if (this.integrationClientSupport(item).badgeText) {
                            Text(this.integrationClientSupport(item).badgeText)
                              .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                              .minFontScale(Tokens.typeMinScale('badge'))
                              .maxFontScale(Tokens.typeMaxScale('badge'))
                              .fontColor(Colors.secondary)
                              .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 2, bottom: 2 })
                              .backgroundColor(Colors.control)
                              .borderRadius(Tokens.radiusCapsule)
                          }
                          if (item.subscription_alert) {
                            Text(tr('integrations_v2_alert_badge').replace('{count}', String(item.subscription_alert.count)))
                              .fontSize(Tokens.typeSize('badge', this.env.isCompactSlab))
                              .minFontScale(Tokens.typeMinScale('badge'))
                              .maxFontScale(Tokens.typeMaxScale('badge'))
                              .fontColor(Colors.danger)
                              .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: 2, bottom: 2 })
                              .backgroundColor(Colors.control)
                              .borderRadius(Tokens.radiusCapsule)
                          }
                        }
                      }
                      .layoutWeight(1)
                      .alignItems(HorizontalAlign.Start)

                      SymbolGlyph($r('sys.symbol.chevron_right')).fontSize('14vp').fontColor([Colors.secondary]).accessibilityLevel('no')
                    }
                    .width('100%')
                    .constraintSize({ minHeight: Tokens.controlBar })
                    .padding(Tokens.spaceL)
                  }
                  .width('100%')
                  .padding(0)
                  .backgroundColor(Color.Transparent)
                  .onClick(() => { void this.openDetail(item); })
                  .id('integrations.v2.item.' + item.ref.kind + '.' + item.ref.id)

                  if (idx + 1 < this.visibleItems.length) {
                    Divider().strokeWidth(Tokens.divider).color(Colors.divider).margin({ left: Tokens.spaceL })
                  }
                }
                .width('100%')
              }, (item: HarmonyIntegrationItem) => item.ref.manager + ':' + item.ref.kind + ':' + item.ref.id + ':' + item.availability.state)
            }
            .width('100%')
            .backgroundColor(Colors.surface)
            .borderRadius(PhoneStyle.cardRadius)
            .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: PhoneStyle.cardRadius })
            .shadow(PhoneStyle.cardElevation(this.env.dark))
          }
          .width('100%')
        }
      }
    }
    .cachedCount(5)
    .width('100%')
    .height('100%')
    .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.inset, bottom: Tokens.spaceXl })
    .backgroundColor(Colors.grouped)
    .id('integrations.v2.list')
  }

  build() {
    if (this.selectedItem) {
      this.detailView()
    } else {
      this.catalogView()
    }
  }
}
