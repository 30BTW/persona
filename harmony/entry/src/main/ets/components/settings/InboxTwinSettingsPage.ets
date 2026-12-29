import { hasExtensionManagerFeature } from '../../core/HubModules';
import {
  applyInboxTwinPatchOptimistically,
  buildInboxTwinPatch,
  classifyInboxTwinError,
  extractInboxTwinErrorCode,
  findMissingTwinMachine,
  formatTwinMachineLabel,
  INBOX_TWIN_MACHINES_PATH,
  INBOX_TWIN_SETTINGS_PATH,
  isInboxTwinWritable,
  parseInboxTwinMachinesResponse,
  parseInboxTwinSettings,
  withInboxTwinReadOnly
} from '../../core/InboxTwinSettings';
import type {
  InboxTwinMachineSummary,
  InboxTwinPatch,
  InboxTwinSettings
} from '../../core/InboxTwinSettings';
import { managerHeader } from '../../core/LabsSettings';
import { Colors } from '../../design/Colors';
import { PhoneSectionTitle, PhoneStyle } from '../../design/PhoneStyle';
import { tr } from '../../design/Strings';
import { Symbols } from '../../design/Symbols';
import { Tokens } from '../../design/Tokens';
import { ClientModel } from '../../models/ClientModel';
import { machineOnline } from '../../models/MachineDashboard';
import { ResourceRow, Wire } from '../../models/Wire';
import { Haptics } from '../../platform/Haptics';
import { HttpFailure } from '../../platform/HubTransport';
import { NativeEnvironment, nativeEnvironment } from '../../platform/NativeEnvironment';

/**
 * Native Settings leaf page for Inbox AI Twin (`GET/PUT /api/v1/settings/inbox-twin`).
 * Lives under `components/settings/` to align with Core UI Governance leaf-settings ownership
 * and Apple `Views/Settings/InboxTwinSettingsView.swift` (#46884).
 */
@ComponentV2
export struct InboxTwinSettingsPage {
  @Require @Param model: ClientModel;
  @Param manager: string = '';
  @Param active: boolean = true;
  @Param elevated: boolean = false;
  @Param allowed: boolean | undefined = undefined;

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private loading: boolean = false;
  @Local private saving: boolean = false;
  @Local private needsAuthoritativeReload: boolean = false;
  @Local private unsupported: boolean = false;
  @Local private loadError: string = '';
  @Local private saveError: string = '';
  @Local private settings: InboxTwinSettings | undefined = undefined;
  @Local private toggleRevision: number = 0;
  @Local private remoteMachines: InboxTwinMachineSummary[] = [];
  @Local private remoteMachinesLoaded: boolean = false;
  @Local private remoteMachinesManager: string = '';

  private mounted: boolean = false;
  private loadSequence: number = 0;
  private writeSequence: number = 0;
  private boundScopeKey: string = '';
  private boundGeneration: number = -1;

  private effectiveManager(owner: ClientModel = this.model): string {
    const override = (this.manager || '').trim();
    if (override) return override;
    return (owner.profile.manager || owner.rosterDefaultId || '').trim();
  }

  private scopeKeyOf(owner: ClientModel = this.model): string {
    return owner.scope() + '\u001f' + this.effectiveManager(owner) + '\u001f' + (owner.demo ? 'demo' : 'live');
  }

  private isAdmissionAllowed(owner: ClientModel = this.model): boolean {
    const modelAllowed = !owner.demo && !!owner.profile.id && hasExtensionManagerFeature(owner.features);
    return this.allowed === undefined ? modelAllowed : (this.allowed && modelAllowed);
  }

  private isDefinitelyUnsupported(owner: ClientModel = this.model): boolean {
    if (owner.demo || !owner.profile.id) return true;
    if (this.allowed === false) return true;
    if (owner.connected && !hasExtensionManagerFeature(owner.features)) return true;
    return false;
  }

  private resetScopeState(): void {
    this.loadSequence++;
    this.writeSequence++;
    this.loading = false;
    this.saving = false;
    this.needsAuthoritativeReload = false;
    this.unsupported = false;
    this.loadError = '';
    this.saveError = '';
    this.settings = undefined;
    this.remoteMachines = [];
    this.remoteMachinesLoaded = false;
    this.remoteMachinesManager = '';
    this.toggleRevision++;
  }

  aboutToAppear(): void {
    this.mounted = true;
    this.boundScopeKey = this.scopeKeyOf(this.model);
    this.boundGeneration = this.model.connectionGeneration();
    if (this.active) {
      void this.loadSettings();
    }
  }

  aboutToDisappear(): void {
    this.mounted = false;
    this.loadSequence++;
    this.writeSequence++;
    this.loading = false;
    this.saving = false;
  }

  @Monitor('active')
  onActiveChanged(): void {
    if (!this.mounted) return;
    if (!this.active) {
      if (this.saving) {
        this.needsAuthoritativeReload = true;
      }
      this.loadSequence++;
      this.writeSequence++;
      this.loading = false;
      this.saving = false;
      return;
    }
    const nextScope = this.scopeKeyOf(this.model);
    const nextGen = this.model.connectionGeneration();
    if (nextScope !== this.boundScopeKey) {
      this.boundScopeKey = nextScope;
      this.boundGeneration = nextGen;
      this.resetScopeState();
    } else if (nextGen !== this.boundGeneration) {
      this.boundGeneration = nextGen;
      this.loadSequence++;
      this.writeSequence++;
      this.loading = false;
      this.saving = false;
      this.remoteMachines = [];
      this.remoteMachinesLoaded = false;
      this.remoteMachinesManager = '';
      this.needsAuthoritativeReload = true;
    }
    void this.loadSettings();
  }

  @Monitor('model', 'model.profile', 'model.connected', 'model.demo', 'model.rosterDefaultId', 'model.features', 'manager', 'allowed')
  onScopeChanged(): void {
    const nextScope = this.scopeKeyOf(this.model);
    const nextGen = this.model.connectionGeneration();
    const scopeSwitched = nextScope !== this.boundScopeKey;
    const generationSwitched = nextGen !== this.boundGeneration;
    if (scopeSwitched) {
      this.boundScopeKey = nextScope;
      this.boundGeneration = nextGen;
      this.resetScopeState();
    } else if (generationSwitched) {
      this.boundGeneration = nextGen;
      this.loadSequence++;
      this.writeSequence++;
      this.loading = false;
      this.saving = false;
      this.remoteMachines = [];
      this.remoteMachinesLoaded = false;
      this.remoteMachinesManager = '';
      this.needsAuthoritativeReload = true;
    } else if (!this.model.connected && this.saving) {
      this.writeSequence++;
      this.saving = false;
      this.needsAuthoritativeReload = true;
    }
    if (!this.mounted || !this.active) return;
    if (this.isDefinitelyUnsupported(this.model)) {
      this.loadSequence++;
      this.writeSequence++;
      this.loading = false;
      this.saving = false;
      this.needsAuthoritativeReload = false;
      this.settings = undefined;
      this.loadError = '';
      this.saveError = '';
      this.remoteMachines = [];
      this.remoteMachinesLoaded = false;
      this.remoteMachinesManager = '';
      this.unsupported = true;
      return;
    }
    if (
      scopeSwitched ||
      (this.needsAuthoritativeReload && this.model.connected && this.isAdmissionAllowed(this.model)) ||
      (this.model.connected && this.isAdmissionAllowed(this.model) && !this.settings && !this.unsupported && !this.loading)
    ) {
      void this.loadSettings();
    }
  }

  private cachedMachinesFor(owner: ClientModel, targetMgr: string): InboxTwinMachineSummary[] {
    const profile = owner.profile;
    const defaultMgr = (owner.rosterDefaultId || '').trim();
    const effectiveTarget = targetMgr || defaultMgr;
    const activeMgr = (profile.manager || defaultMgr).trim();
    const sameAssistant = !effectiveTarget || effectiveTarget === activeMgr;
    const directory = owner.directoryMachines || [];
    const roster = directory.filter((row: ResourceRow) => {
      if (profile.id && row.group !== profile.id) return false;
      const rowMgr = (row.manager || '').trim() || defaultMgr;
      return rowMgr === effectiveTarget;
    });
    const source: ResourceRow[] = roster.length > 0
      ? roster
      : sameAssistant
        ? (owner.machines || []).filter((row: ResourceRow) => {
            const rowMgr = (row.manager || '').trim() || defaultMgr;
            return rowMgr === effectiveTarget;
          })
        : [];
    const out: InboxTwinMachineSummary[] = [];
    const seen = new Set<string>();
    for (let i = 0; i < source.length; i++) {
      const row = source[i];
      if (!row.id || seen.has(row.id)) continue;
      seen.add(row.id);
      const name = (row.title || Wire.text(row.data(), 'name') || row.id).trim();
      out.push({
        id: row.id,
        name,
        online: machineOnline(row)
      });
    }
    return out;
  }

  private async loadSettings(): Promise<void> {
    if (!this.mounted || !this.active) return;
    const owner = this.model;
    const scopeKey = this.scopeKeyOf(owner);
    if (scopeKey !== this.boundScopeKey) {
      this.boundScopeKey = scopeKey;
      this.boundGeneration = owner.connectionGeneration();
      this.resetScopeState();
    }
    if (this.isDefinitelyUnsupported(owner)) {
      this.loadSequence++;
      this.loading = false;
      this.needsAuthoritativeReload = false;
      this.settings = undefined;
      this.loadError = '';
      this.saveError = '';
      this.unsupported = true;
      return;
    }
    if (this.saving) return;
    if (!owner.connected) {
      this.loadSequence++;
      this.loading = false;
      if (!this.settings && !this.unsupported) {
        this.loadError = 'inbox_twin_load_failed';
      }
      return;
    }
    if (!this.isAdmissionAllowed(owner)) {
      this.loadSequence++;
      this.loading = false;
      this.needsAuthoritativeReload = false;
      this.settings = undefined;
      this.loadError = '';
      this.saveError = '';
      this.unsupported = true;
      return;
    }

    const seq = ++this.loadSequence;
    const generation = owner.connectionGeneration();
    this.boundGeneration = generation;
    const scope = owner.scope();
    const targetManager = this.effectiveManager(owner);
    const defaultManager = (owner.rosterDefaultId || '').trim();
    const headers = managerHeader(targetManager);
    const isCurrent = (): boolean =>
      this.mounted &&
      this.active &&
      this.model === owner &&
      owner.owns(generation, scope) &&
      this.scopeKeyOf(owner) === scopeKey &&
      owner.connected &&
      this.isAdmissionAllowed(owner) &&
      seq === this.loadSequence;

    const explicitManagerOverride = (this.manager || '').trim().length > 0;
    const shouldFetchScopedMachines =
      explicitManagerOverride || this.cachedMachinesFor(owner, targetManager).length === 0;

    this.loading = true;
    this.loadError = '';
    this.saveError = '';
    this.unsupported = false;

    const machinesPromise: Promise<InboxTwinMachineSummary[] | null> = shouldFetchScopedMachines
      ? owner.repo().call(
          INBOX_TWIN_MACHINES_PATH,
          'GET',
          {},
          '',
          isCurrent,
          false,
          undefined,
          false,
          undefined,
          headers
        ).then((rawMachines: Record<string, Object>): InboxTwinMachineSummary[] =>
          parseInboxTwinMachinesResponse(rawMachines, targetManager, defaultManager)
        ).catch((): null => null)
      : Promise.resolve(null);

    try {
      const raw = await owner.repo().call(
        INBOX_TWIN_SETTINGS_PATH,
        'GET',
        {},
        '',
        isCurrent,
        false,
        undefined,
        false,
        undefined,
        headers
      );
      const fetchedMachines = await machinesPromise;
      if (!isCurrent()) return;
      if (fetchedMachines !== null) {
        this.remoteMachines = fetchedMachines;
        this.remoteMachinesLoaded = true;
        this.remoteMachinesManager = targetManager;
      }
      const parsed = parseInboxTwinSettings(raw);
      if (!parsed) {
        this.settings = undefined;
        this.loadError = 'inbox_twin_load_failed';
        return;
      }
      this.settings = parsed;
      this.loadError = '';
      this.needsAuthoritativeReload = false;
      this.toggleRevision++;
    } catch (failure) {
      if (
        !this.mounted ||
        !this.active ||
        this.model !== owner ||
        !owner.owns(generation, scope) ||
        this.scopeKeyOf(owner) !== scopeKey ||
        seq !== this.loadSequence
      ) {
        return;
      }
      const status = failure instanceof HttpFailure ? failure.status : 0;
      const code = failure instanceof HttpFailure
        ? extractInboxTwinErrorCode(failure.code, failure.rawBody)
        : '';
      const classified = classifyInboxTwinError('GET', status, code);
      if (classified.unsupported) {
        this.unsupported = true;
        this.settings = undefined;
        this.loadError = '';
        this.needsAuthoritativeReload = false;
      } else {
        this.unsupported = false;
        this.settings = undefined;
        this.loadError = classified.messageKey;
      }
    } finally {
      if (seq === this.loadSequence) {
        this.loading = false;
      }
    }
  }

  private async savePatch(patch: InboxTwinPatch): Promise<void> {
    if (!this.mounted || !this.active || this.saving || this.needsAuthoritativeReload) return;
    const owner = this.model;
    if (!owner.connected || !this.isAdmissionAllowed(owner)) return;
    const before = this.settings;
    const optimistic = applyInboxTwinPatchOptimistically(before, patch);
    if (!before || !optimistic) return;

    const seq = ++this.writeSequence;
    this.loadSequence++;
    this.loading = false;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    const scopeKey = this.scopeKeyOf(owner);
    const targetManager = this.effectiveManager(owner);
    const headers = managerHeader(targetManager);
    const payload = buildInboxTwinPatch(patch);
    const isCurrent = (): boolean =>
      this.mounted &&
      this.active &&
      this.model === owner &&
      owner.owns(generation, scope) &&
      this.scopeKeyOf(owner) === scopeKey &&
      owner.connected &&
      this.isAdmissionAllowed(owner) &&
      seq === this.writeSequence;

    this.settings = optimistic;
    this.saving = true;
    this.saveError = '';

    try {
      const raw = await owner.repo().call(
        INBOX_TWIN_SETTINGS_PATH,
        'PUT',
        payload,
        '',
        isCurrent,
        false,
        undefined,
        false,
        undefined,
        headers
      );
      if (!isCurrent()) return;
      this.loadSequence++;
      const parsed = parseInboxTwinSettings(raw);
      if (parsed) {
        this.settings = parsed;
      } else {
        this.settings = before;
        this.saveError = 'inbox_twin_save_failed';
      }
      this.toggleRevision++;
    } catch (failure) {
      if (
        !this.mounted ||
        !this.active ||
        this.model !== owner ||
        !owner.owns(generation, scope) ||
        this.scopeKeyOf(owner) !== scopeKey ||
        seq !== this.writeSequence
      ) {
        return;
      }
      const status = failure instanceof HttpFailure ? failure.status : 0;
      const code = failure instanceof HttpFailure
        ? extractInboxTwinErrorCode(failure.code, failure.rawBody)
        : '';
      const classified = classifyInboxTwinError('PUT', status, code);
      this.settings = classified.markReadOnly ? withInboxTwinReadOnly(before) : before;
      this.saveError = classified.messageKey;
      this.toggleRevision++;
    } finally {
      if (seq === this.writeSequence) {
        this.saving = false;
      }
    }
  }

  private controlsWritable(): boolean {
    return (
      this.isAdmissionAllowed(this.model) &&
      isInboxTwinWritable(this.settings) &&
      !this.saving &&
      !this.needsAuthoritativeReload &&
      this.model.connected
    );
  }

  @Computed get effectiveMachines(): InboxTwinMachineSummary[] {
    const targetMgr = this.effectiveManager(this.model);
    if (this.remoteMachinesLoaded && this.remoteMachinesManager === targetMgr) {
      return this.remoteMachines;
    }
    return this.cachedMachinesFor(this.model, targetMgr);
  }

  @Computed get missingMachineId(): string | null {
    return findMissingTwinMachine(this.settings?.machine, this.effectiveMachines);
  }

  private isNotLastMachine(machineId: string): boolean {
    const list = this.effectiveMachines;
    return list.length > 0 && list[list.length - 1].id !== machineId;
  }

  @Builder
  private machineCheckRow(
    machineId: string,
    label: string,
    rowDisabled: boolean,
    identity: string,
    hasDividerAfter: boolean
  ) {
    Column() {
      Button({ type: ButtonType.Normal }) {
        Row({ space: Tokens.spaceM }) {
          Text(label)
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .lineHeight(Tokens.typeLineHeightVp('bodyUi', this.env.fontScale, this.env.isCompactSlab))
            .fontColor((!rowDisabled && this.controlsWritable()) ? Colors.ink : Colors.secondary)
            .wordBreak(WordBreak.BREAK_WORD)
            .textAlign(TextAlign.Start)
            .layoutWeight(1)

          if ((this.settings?.machine || '') === machineId) {
            SymbolGlyph(Symbols.check)
              .fontSize('16vp')
              .fontColor([(!rowDisabled && this.controlsWritable()) ? Colors.link : Colors.secondary])
              .accessibilityLevel('no')
              .flexShrink(0)
          }
        }
        .width('100%')
        .constraintSize({ minHeight: PhoneStyle.groupedRowHeight(this.env.fontScale) })
        .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
      }
      .buttonStyle(ButtonStyleMode.TEXTUAL)
      .backgroundColor(Color.Transparent)
      .width('100%')
      .padding(0)
      .enabled(!rowDisabled && this.controlsWritable())
      .accessibilityText(label)
      .accessibilitySelected((this.settings?.machine || '') === machineId)
      .onClick(() => {
        if (rowDisabled || !this.controlsWritable() || (this.settings?.machine || '') === machineId) return;
        Haptics.selection();
        void this.savePatch({ kind: 'machine', value: machineId });
      })
      .id(identity)

      if (hasDividerAfter) {
        Divider()
          .strokeWidth(Tokens.divider)
          .color(Colors.divider)
          .margin({ left: Tokens.page })
      }
    }
    .width('100%')
  }

  @Builder
  private computerPickerSection() {
    Column({ space: Tokens.spaceXs }) {
      PhoneSectionTitle({ text: tr('inbox_twin_computer_section') })
        .id('settings.inbox_twin.computer_section')

      Column() {
        this.machineCheckRow(
          '',
          tr('inbox_twin_computer_default'),
          false,
          'settings.inbox_twin.machine.default',
          this.missingMachineId !== null || this.effectiveMachines.length > 0
        )

        if (this.missingMachineId !== null) {
          this.machineCheckRow(
            this.missingMachineId,
            this.missingMachineId,
            true,
            'settings.inbox_twin.machine.missing.' + this.missingMachineId,
            this.effectiveMachines.length > 0
          )
        }

        ForEach(
          this.effectiveMachines,
          (machine: InboxTwinMachineSummary) => {
            this.machineCheckRow(
              machine.id,
              formatTwinMachineLabel(machine, tr('online'), tr('offline')),
              false,
              'settings.inbox_twin.machine.item.' + machine.id,
              this.isNotLastMachine(machine.id)
            )
          },
          (machine: InboxTwinMachineSummary) =>
            machine.id + ':' + machine.name + ':' + (machine.online ? '1' : '0')
        )
      }
      .width('100%')
      .clip(true)
      .backgroundColor(Colors.card(this.elevated))
      .borderRadius(PhoneStyle.cardRadius)
      .border({
        width: PhoneStyle.surfaceEdgeWidth(0.5),
        color: PhoneStyle.cardBorder(this.env.dark),
        radius: PhoneStyle.cardRadius
      })
      .shadow(PhoneStyle.cardElevation(this.env.dark))
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
  }

  build() {
    List({ space: Tokens.section }) {
      if (this.unsupported || this.isDefinitelyUnsupported(this.model)) {
        ListItem() {
          Column({ space: Tokens.spaceS }) {
            Text(tr('inbox_twin_unsupported'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.secondary)
              .width('100%')
          }
          .width('100%')
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.card(this.elevated))
          .borderRadius(PhoneStyle.cardRadius)
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: PhoneStyle.cardBorder(this.env.dark),
            radius: PhoneStyle.cardRadius
          })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
          .id('settings.inbox_twin.unsupported')
        }
      } else if (this.loading && !this.settings) {
        ListItem() {
          Row() {
            LoadingProgress()
              .width(Tokens.touch)
              .height(Tokens.touch)
              .color(Colors.link)
              .accessibilityText(tr('loading'))
          }
          .width('100%')
          .justifyContent(FlexAlign.Center)
          .padding(Tokens.page)
          .id('settings.inbox_twin.loading')
        }
      } else if (this.loadError && !this.settings) {
        ListItem() {
          Column({ space: Tokens.spaceM }) {
            Text(tr(this.loadError))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .lineHeight(Tokens.typeLineHeightVp('secondary', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.danger)
              .width('100%')
            Button(tr('retry'), { buttonStyle: ButtonStyleMode.TEXTUAL })
              .constraintSize({ minHeight: Tokens.controlBar, minWidth: Tokens.controlBar })
              .fontSize(Tokens.typeSize('buttonSecondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.link)
              .accessibilityText(tr('retry'))
              .onClick(() => {
                Haptics.tap();
                void this.loadSettings();
              })
              .id('settings.inbox_twin.retry')
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
          .padding(Tokens.spaceL)
          .backgroundColor(Colors.card(this.elevated))
          .borderRadius(PhoneStyle.cardRadius)
          .border({
            width: PhoneStyle.surfaceEdgeWidth(0.5),
            color: PhoneStyle.cardBorder(this.env.dark),
            radius: PhoneStyle.cardRadius
          })
          .shadow(PhoneStyle.cardElevation(this.env.dark))
          .id('settings.inbox_twin.load_error')
        }
      } else if (this.settings) {
        if (this.saveError) {
          ListItem() {
            Text(tr(this.saveError))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.danger)
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.dangerWash)
              .borderRadius(Tokens.radiusControl)
              .id('settings.inbox_twin.save_error')
          }
        }

        // Section 1: AI twin master switch + footer
        ListItem() {
          Column({ space: Tokens.spaceS }) {
            Column() {
              Row({ space: Tokens.spaceM }) {
                SymbolGlyph(Symbols.inbox)
                  .fontSize('20vp')
                  .fontColor([Colors.working])
                  .accessibilityLevel('no')
                  .flexShrink(0)
                Text(tr('inbox_twin_switch_title'))
                  .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('cardTitle'))
                  .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                  .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.env.isCompactSlab))
                  .fontColor(Colors.ink)
                  .layoutWeight(1)
                Column() {
                  ForEach([this.toggleRevision], (_rev: number) => {
                    Toggle({ type: ToggleType.Switch, isOn: this.settings?.enabled === true })
                      .selectedColor(Colors.positive)
                      .enabled(this.controlsWritable())
                      .accessibilityText(tr('inbox_twin_switch_title'))
                      .onChange((value: boolean) => {
                        const current = this.settings;
                        if (current && this.controlsWritable() && value !== current.enabled) {
                          Haptics.selection();
                          void this.savePatch({ kind: 'enabled', value });
                        }
                      })
                      .id('settings.inbox_twin.enabled')
                  }, (rev: number) => 'enabled:' + (this.settings?.enabled ? '1' : '0') + ':' + String(rev))
                }
              }
              .width('100%')
              .constraintSize({ minHeight: PhoneStyle.groupedRowHeight(this.env.fontScale) })
              .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
            }
            .width('100%')
            .backgroundColor(Colors.card(this.elevated))
            .borderRadius(PhoneStyle.cardRadius)
            .border({
              width: PhoneStyle.surfaceEdgeWidth(0.5),
              color: PhoneStyle.cardBorder(this.env.dark),
              radius: PhoneStyle.cardRadius
            })
            .shadow(PhoneStyle.cardElevation(this.env.dark))

            Text(tr('inbox_twin_switch_footer'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.secondary)
              .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
              .width('100%')
              .id('settings.inbox_twin.enabled_footer')
          }
          .width('100%')
          .alignItems(HorizontalAlign.Start)
        }

        // Section 2: Conditional Auto-start Agent switch + conditional footer
        if (this.settings.hasAutoStartAgent) {
          ListItem() {
            Column({ space: Tokens.spaceS }) {
              Column() {
                Row({ space: Tokens.spaceM }) {
                  SymbolGlyph(Symbols.agent)
                    .fontSize('20vp')
                    .fontColor([this.settings.enabled ? Colors.ai : Colors.secondary])
                    .accessibilityLevel('no')
                    .flexShrink(0)
                  Text(tr('inbox_twin_auto_start_title'))
                    .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('cardTitle'))
                    .maxFontScale(Tokens.typeMaxScale('cardTitle'))
                    .lineHeight(Tokens.typeLineHeightVp('cardTitle', this.env.fontScale, this.env.isCompactSlab))
                    .fontColor(this.settings.enabled ? Colors.ink : Colors.secondary)
                    .layoutWeight(1)
                  Column() {
                    ForEach([this.toggleRevision], (_rev: number) => {
                      Toggle({ type: ToggleType.Switch, isOn: this.settings?.auto_start_agent === true })
                        .selectedColor(Colors.positive)
                        .enabled(this.controlsWritable() && this.settings?.enabled === true)
                        .accessibilityText(tr('inbox_twin_auto_start_title'))
                        .onChange((value: boolean) => {
                          const current = this.settings;
                          if (
                            current &&
                            current.enabled &&
                            current.hasAutoStartAgent &&
                            this.controlsWritable() &&
                            value !== current.auto_start_agent
                          ) {
                            Haptics.selection();
                            void this.savePatch({ kind: 'auto_start_agent', value });
                          }
                        })
                        .id('settings.inbox_twin.auto_start')
                    }, (rev: number) =>
                      'auto_start:' +
                      (this.settings?.enabled ? '1' : '0') +
                      ':' +
                      (this.settings?.auto_start_agent ? '1' : '0') +
                      ':' +
                      String(rev))
                  }
                }
                .width('100%')
                .constraintSize({ minHeight: PhoneStyle.groupedRowHeight(this.env.fontScale) })
                .padding({ left: Tokens.page, right: Tokens.page, top: Tokens.spaceS, bottom: Tokens.spaceS })
              }
              .width('100%')
              .backgroundColor(Colors.card(this.elevated))
              .borderRadius(PhoneStyle.cardRadius)
              .border({
                width: PhoneStyle.surfaceEdgeWidth(0.5),
                color: PhoneStyle.cardBorder(this.env.dark),
                radius: PhoneStyle.cardRadius
              })
              .shadow(PhoneStyle.cardElevation(this.env.dark))

              Text(tr(this.settings.enabled ? 'inbox_twin_auto_start_footer' : 'inbox_twin_auto_start_off_footer'))
                .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
                .fontColor(Colors.secondary)
                .padding({ left: Tokens.spaceXs, right: Tokens.spaceXs })
                .width('100%')
                .id('settings.inbox_twin.auto_start_footer')
            }
            .width('100%')
            .alignItems(HorizontalAlign.Start)
          }
        }

        // Section 3: Conditional AI twin computer picker
        if (this.settings.hasMachine) {
          ListItem() {
            this.computerPickerSection()
          }
        }

        // Read-only notice when server cannot write the setting
        if (!isInboxTwinWritable(this.settings)) {
          ListItem() {
            Text(tr('inbox_twin_read_only'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .lineHeight(Tokens.typeLineHeightVp('caption', this.env.fontScale, this.env.isCompactSlab))
              .fontColor(Colors.working)
              .width('100%')
              .padding(Tokens.spaceM)
              .backgroundColor(Colors.workingWash)
              .borderRadius(Tokens.radiusControl)
              .id('settings.inbox_twin.read_only')
          }
        }
      }
    }
    .width('100%')
    .height('100%')
    .scrollBar(BarState.Off)
    .padding({ left: PhoneStyle.page, right: PhoneStyle.page, top: Tokens.spaceM, bottom: Tokens.spaceXl })
    .backgroundColor(Colors.listGroup(this.elevated))
    .id('settings.inbox_twin.page')
  }
}
