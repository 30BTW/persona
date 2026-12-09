import {
  canAddCollaborationRole,
  canDeleteCollaborationRole,
  CollaborationRole,
  CollaborationRoleDraft,
  collaborationRoleDraft,
  collaborationRoleProblem,
  MAX_ROLE_CANDIDATES,
  modelRoleSummary,
  roleHandle
} from '../core/CollaborationRoles';
import { ModelProfileTierCandidate, ModelProviderInfo, profileEffortOptions, TIER_SPEEDS } from '../core/ModelProfiles';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { PersonaSectionLabel, PersonaSheetHeader } from '../design/NormalizedPrimitives';
import { PhoneSectionTitle, PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { Wire } from '../models/Wire';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ObservedV2
class RoleCandidateEditor {
  readonly key: number;
  private readonly original: ModelProfileTierCandidate;
  @Trace launcher: string;
  @Trace model: string;
  @Trace effort: string;
  @Trace speed: string;

  constructor(key: number, candidate: ModelProfileTierCandidate) {
    this.key = key;
    this.original = candidate;
    this.launcher = candidate.launcher;
    this.model = candidate.model || '';
    this.effort = candidate.effort || '';
    this.speed = candidate.speed || '';
  }

  changeLauncher(launcher: string): void {
    if (launcher === this.launcher) return;
    this.launcher = launcher;
    this.model = '';
    this.effort = '';
    this.speed = '';
  }

  toCandidate(): ModelProfileTierCandidate {
    const sameLauncher = this.launcher === this.original.launcher;
    return {
      launcher: this.launcher,
      model: this.model,
      effort: this.effort,
      speed: this.speed,
      permission_mode: sameLauncher ? this.original.permission_mode : undefined,
      runtime: sameLauncher ? this.original.runtime : undefined,
      channel: sameLauncher ? this.original.channel : undefined,
      orchestrator: sameLauncher && this.model === (this.original.model || '') ? this.original.orchestrator : undefined
    };
  }
}

@ComponentV2
export struct CollaborationRolesSection {
  @Require @Param model: ClientModel;
  @Param active: boolean = true;
  @Param providers: Record<string, Object>[] = [];
  @Event onChanged: () => void = () => {};

  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private editorOpen: boolean = false;
  @Local private role: CollaborationRole | undefined = undefined;
  @Local private revision: number = 0;
  @Local private handle: string = '';
  @Local private displayName: string = '';
  @Local private description: string = '';
  @Local private prompt: string = '';
  @Local private inherit: boolean = false;
  @Local private candidates: RoleCandidateEditor[] = [];
  @Local private fallbacksOpen: boolean = false;
  @Local private attemptedWrite: boolean = false;
  @Local private validation: string = '';
  private nextCandidateKey: number = 0;
  private editorScope: string = '';
  private editorGeneration: number = -1;

  aboutToAppear(): void {
    if (this.active) void this.model.loadCollaborationRoles();
  }

  @Monitor('active', 'model.profile', 'model.connected', 'model.collaborationRolesEnabled', 'model.viewerRole')
  stateChanged(): void {
    if (!this.active || !this.model.collaborationRolesEnabledFor('') || !this.model.owns(this.editorGeneration, this.editorScope)) {
      this.editorOpen = false;
    }
    if (this.active) void this.model.loadCollaborationRoles();
  }

  private currentEditor(): boolean {
    return this.active && this.editorOpen && this.model.collaborationRolesEnabledFor('') &&
      this.model.owns(this.editorGeneration, this.editorScope);
  }

  private open(role?: CollaborationRole): void {
    const catalog = this.model.collaborationRoleCatalog;
    if (!this.active || !this.model.collaborationRolesEnabledFor('') || this.model.collaborationRoleWriting ||
      !catalog || (!role && !canAddCollaborationRole(catalog))) return;
    const draft = collaborationRoleDraft(role);
    this.editorScope = this.model.scope();
    this.editorGeneration = this.model.connectionGeneration();
    this.role = role;
    this.revision = catalog.revision;
    this.handle = draft.handle;
    this.displayName = draft.displayName;
    this.description = draft.description;
    this.prompt = draft.prompt;
    this.inherit = draft.inherit;
    this.candidates = draft.candidates.map((candidate: ModelProfileTierCandidate): RoleCandidateEditor =>
      new RoleCandidateEditor(++this.nextCandidateKey, candidate));
    this.fallbacksOpen = false;
    this.validation = '';
    this.attemptedWrite = false;
    this.editorOpen = true;
    Haptics.tap();
  }

  private addFallback(): void {
    if (this.candidates.length >= MAX_ROLE_CANDIDATES) return;
    this.candidates = this.candidates.concat([new RoleCandidateEditor(++this.nextCandidateKey, { launcher: '' })]);
    this.fallbacksOpen = true;
  }

  private roleEditorDraft(): CollaborationRoleDraft {
    return {
      handle: this.handle,
      displayName: this.displayName,
      description: this.description,
      prompt: this.prompt,
      inherit: this.inherit,
      candidates: this.candidates.map((item: RoleCandidateEditor): ModelProfileTierCandidate => item.toCandidate())
    };
  }

  private async save(): Promise<void> {
    const catalog = this.model.collaborationRoleCatalog;
    if (!catalog || !this.currentEditor() || this.model.collaborationRoleWriting) return;
    const draft = this.roleEditorDraft();
    const previousId = this.role?.id || '';
    this.validation = collaborationRoleProblem(draft, catalog, previousId);
    if (this.validation) return;
    this.attemptedWrite = true;
    const saved = await this.model.saveCollaborationRole(roleHandle(draft.handle), {
      revision: this.revision, previousId: previousId, displayName: draft.displayName,
      description: draft.description, prompt: draft.prompt, inherit: draft.inherit, candidates: draft.candidates
    });
    this.finishWrite(saved, 'collaboration_role_saved');
  }

  private confirmDelete(): void {
    const role = this.role;
    if (!role || !canDeleteCollaborationRole(role) || !this.currentEditor() || this.model.collaborationRoleWriting) return;
    const revision = this.revision;
    const scope = this.editorScope;
    const generation = this.editorGeneration;
    this.getUIContext().showAlertDialog({
      title: tr('collaboration_role_delete_title'),
      message: tr('collaboration_role_delete_body').replace('{handle}', '@' + role.id),
      primaryButton: { value: tr('cancel'), action: () => {} },
      secondaryButton: { value: tr('delete'), fontColor: Colors.danger, action: () => {
        if (!this.currentEditor() || this.editorScope !== scope || this.editorGeneration !== generation ||
          this.role !== role || this.revision !== revision || this.model.collaborationRoleWriting) return;
        this.validation = '';
        this.attemptedWrite = true;
        this.model.deleteCollaborationRole(role.id, revision).then((deleted: boolean): void => {
          this.finishWrite(deleted, 'collaboration_role_deleted');
        });
      } }
    });
  }

  private finishWrite(done: boolean, message: string): void {
    if (!done || !this.currentEditor()) return;
    this.editorOpen = false;
    Haptics.success();
    toastCenter.success(tr(message));
    this.onChanged();
  }

  private providerOptions(): ModelProviderInfo[] {
    return this.providers.map((row: Record<string, Object>): ModelProviderInfo => ({
      id: Wire.text(row, 'id'), name: Wire.text(row, 'name', Wire.text(row, 'id')),
      kind: Wire.text(row, 'kind'), hidden: Wire.bool(row, 'hidden'), agent: Wire.text(row, 'agent') || undefined
    })).filter((item: ModelProviderInfo): boolean => item.kind === 'launcher' && item.id.startsWith('launcher.'));
  }

  private runtimeOptions(current: string): ModelProviderInfo[] {
    const selectedId = current ? 'launcher.' + current : '';
    const options = this.providerOptions().filter((item: ModelProviderInfo): boolean => !item.hidden || item.id === selectedId);
    if (selectedId && !options.some((item: ModelProviderInfo): boolean => item.id === selectedId)) {
      options.push({ id: selectedId, name: current });
    }
    const placeholder: ModelProviderInfo = { id: '', name: tr('collaboration_role_choose_runtime') };
    options.unshift(placeholder);
    return options;
  }

  private speedName(speed: string): string {
    return tr(speed === 'fast' ? 'mp_speed_fast' : speed === 'ultrafast' ? 'mp_speed_ultrafast' : 'mp_speed_standard');
  }

  private dismissEditor(): void {
    if (!this.model.collaborationRoleWriting) this.editorOpen = false;
  }

  @Builder input(label: string, value: string, editable: boolean, change: (value: string) => void) {
    TextInput({ text: value, placeholder: label })
      .accessibilityText(label)
      .width('100%')
      .enabled(editable && !this.model.collaborationRoleWriting)
      .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('bodyUi'))
      .maxFontScale(Tokens.typeMaxScale('bodyUi'))
      .fontColor(Colors.ink).placeholderColor(Colors.secondary).caretColor(Colors.action)
      .backgroundColor(Colors.control)
      .borderRadius(Tokens.radiusControl)
      .constraintSize({ minHeight: Tokens.controlTouch })
      .onChange(change)
  }

  @Builder candidateEditor(item: RoleCandidateEditor) {
    Select(this.runtimeOptions(item.launcher).map((provider: ModelProviderInfo): SelectOption => ({ value: provider.name })))
      .attributeModifier(SelectStyles.inline)
      .selected(Math.max(0, this.runtimeOptions(item.launcher).findIndex((entry: ModelProviderInfo): boolean =>
        entry.id === 'launcher.' + item.launcher)))
      .accessibilityText(tr('collaboration_role_runtime'))
      .enabled(!this.model.collaborationRoleWriting)
      .onSelect((index: number): void => {
        const id = this.runtimeOptions(item.launcher)[index]?.id || '';
        item.changeLauncher(id.slice('launcher.'.length));
      })
    this.input(tr('mp_tier_model'), item.model, true, (value: string): void => { item.model = value; })
    Select([tr('mp_follow_default')].concat(profileEffortOptions('launcher.' + item.launcher, this.providerOptions(), item.effort))
      .map((effort: string): SelectOption => ({ value: tr(effort) })))
      .attributeModifier(SelectStyles.inline)
      .value(item.effort ? tr(item.effort) : tr('mp_follow_default'))
      .accessibilityText(tr('mp_tier_effort'))
      .enabled(!this.model.collaborationRoleWriting)
      .onSelect((index: number): void => {
        item.effort = profileEffortOptions('launcher.' + item.launcher, this.providerOptions(), item.effort)[index - 1] || '';
      })
    Select(TIER_SPEEDS.map((speed: string): SelectOption => ({ value: this.speedName(speed) })))
      .attributeModifier(SelectStyles.inline)
      .value(this.speedName(item.speed))
      .accessibilityText(tr('mp_tier_speed'))
      .enabled(!this.model.collaborationRoleWriting)
      .onSelect((index: number): void => { item.speed = TIER_SPEEDS[index] || ''; })
  }

  @Builder execution() {
    PersonaSectionLabel({ text: tr('collaboration_role_execution') })
    if (this.role?.builtIn) {
      Row({ space: Tokens.spaceS }) {
        Text(tr('collaboration_role_inherit'))
          .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
          .layoutWeight(1)
        Toggle({ type: ToggleType.Switch, isOn: this.inherit })
          .accessibilityText(tr('collaboration_role_inherit'))
          .enabled(!this.model.collaborationRoleWriting)
          .onChange((on: boolean): void => { this.inherit = on; })
      }
      .width('100%').constraintSize({ minHeight: Tokens.controlTouch })
    }
    if (!this.inherit && this.candidates.length) {
      this.candidateEditor(this.candidates[0])
      if (this.candidates.length > 1) {
        Button(tr(this.fallbacksOpen ? 'collaboration_role_hide_fallbacks' : 'collaboration_role_show_fallbacks'),
          { buttonStyle: ButtonStyleMode.TEXTUAL })
          .attributeModifier(ButtonStyles.quiet)
          .onClick((): void => { this.fallbacksOpen = !this.fallbacksOpen; })
      }
      if (this.fallbacksOpen) {
        ForEach(this.candidates.slice(1), (item: RoleCandidateEditor, index: number) => {
          Column({ space: Tokens.spaceS }) {
            PersonaSectionLabel({ text: tr('collaboration_role_fallback').replace('{index}', String(index + 1)) })
            this.candidateEditor(item)
            Button(tr('remove'), { buttonStyle: ButtonStyleMode.TEXTUAL })
              .attributeModifier(ButtonStyles.quiet)
              .enabled(!this.model.collaborationRoleWriting)
              .onClick((): void => {
                this.candidates = this.candidates.filter((candidate: RoleCandidateEditor): boolean => candidate.key !== item.key);
              })
          }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.spaceS)
            .backgroundColor(Colors.card(false)).borderRadius(Tokens.radiusControl)
        }, (item: RoleCandidateEditor): string => String(item.key))
      }
      Button(tr('collaboration_role_add_fallback'), { buttonStyle: ButtonStyleMode.TEXTUAL })
        .attributeModifier(ButtonStyles.quiet)
        .enabled(!this.model.collaborationRoleWriting && this.candidates.length < MAX_ROLE_CANDIDATES)
        .onClick((): void => { this.addFallback(); })
    }
  }

  @Builder editor() {
    Column() {
      PersonaSheetHeader({
        title: tr(this.role ? 'collaboration_role_edit' : 'collaboration_role_add'),
        onClose: (): void => { this.dismissEditor(); }
      })
      Scroll() {
        Column({ space: Tokens.spaceS }) {
          PersonaSectionLabel({ text: tr('collaboration_role_identity') })
          this.input(tr('collaboration_role_handle'), this.handle, this.role?.builtIn !== true,
            (value: string): void => { this.handle = value; })
          this.input(tr('collaboration_role_display_name'), this.displayName, true,
            (value: string): void => { this.displayName = value; })

          PersonaSectionLabel({ text: tr('collaboration_role_description') })
          this.input(tr('collaboration_role_description'), this.description, true,
            (value: string): void => { this.description = value; })

          this.execution()

          PersonaSectionLabel({ text: tr('collaboration_role_prompt') })
          TextArea({ text: this.prompt, placeholder: tr('collaboration_role_prompt') })
            .accessibilityText(tr('collaboration_role_prompt'))
            .width('100%')
            .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('bodyUi'))
            .maxFontScale(Tokens.typeMaxScale('bodyUi'))
            .fontColor(Colors.ink).placeholderColor(Colors.secondary).caretColor(Colors.action)
            .backgroundColor(Colors.control)
            .borderRadius(Tokens.radiusControl)
            .constraintSize({ minHeight: Tokens.controlTouch })
            .enabled(!this.model.collaborationRoleWriting)
            .onChange((value: string): void => { this.prompt = value; })

          if (this.validation || (this.attemptedWrite && this.model.collaborationRoleError)) {
            this.error(trError(this.validation || this.model.collaborationRoleError))
          }
          if (this.model.collaborationRoleWriting) {
            LoadingProgress().width(Tokens.controlTouch).height(Tokens.controlTouch)
          }
          Button(tr('save'), { type: ButtonType.Capsule })
            .attributeModifier(ButtonStyles.primary)
            .width('100%')
            .enabled(!this.model.collaborationRoleWriting &&
              !(this.attemptedWrite && this.model.collaborationRoleError === 'collaboration_role_conflict'))
            .onClick((): void => { void this.save(); })
            .id('collaboration-role-save')
          if (this.role && canDeleteCollaborationRole(this.role)) {
            Button(tr('delete'), { buttonStyle: ButtonStyleMode.TEXTUAL })
              .attributeModifier(ButtonStyles.quiet)
              .fontColor(Colors.danger)
              .enabled(!this.model.collaborationRoleWriting &&
                !(this.attemptedWrite && this.model.collaborationRoleError === 'collaboration_role_conflict'))
              .onClick((): void => { this.confirmDelete(); })
              .id('collaboration-role-delete')
          }
        }.width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.spaceL)
      }.layoutWeight(1).width('100%')
    }.width('100%').backgroundColor(Colors.surface).id('collaboration-role-editor')
  }

  @Builder error(message: string) {
    Text(message)
      .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
      .minFontScale(Tokens.typeMinScale('secondary'))
      .maxFontScale(Tokens.typeMaxScale('secondary'))
      .fontColor(Colors.danger)
  }

  @Builder roleRow(role: CollaborationRole) {
    Button({ type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL }) {
      Column({ space: Tokens.spaceXs }) {
        Text('@' + role.id + (role.displayName && role.displayName !== role.id ? ' · ' + role.displayName : ''))
          .fontSize(Tokens.typeSize('cardTitle', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('cardTitle'))
          .maxFontScale(Tokens.typeMaxScale('cardTitle'))
          .fontColor(Colors.link)
          .fontWeight(FontWeight.Medium)
        if (role.description) {
          Text(role.description)
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .maxLines(2)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
        if (modelRoleSummary(role)) {
          Text(modelRoleSummary(role))
            .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontColor(Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
        }
      }.alignItems(HorizontalAlign.Start).width('100%').padding(Tokens.spaceS)
    }
    .width('100%').constraintSize({ minHeight: Tokens.controlTouch })
    .backgroundColor(Color.Transparent)
    .onClick((): void => { this.open(role); })
    .id('collaboration-role-' + role.id)
  }

  build() {
    Column({ space: Tokens.spaceS }) {
      PhoneSectionTitle({ text: tr('collaboration_roles_title') })
      Column({ space: Tokens.spaceXs }) {
        ForEach(this.model.collaborationRoleCatalog?.roles || [], (role: CollaborationRole) => {
          this.roleRow(role)
        }, (role: CollaborationRole): string => role.id + ':' + String(this.model.collaborationRoleCatalog?.revision || 0))
        if (this.model.collaborationRoleCatalog) {
          Button(tr('collaboration_role_add'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .attributeModifier(ButtonStyles.quiet)
            .enabled(canAddCollaborationRole(this.model.collaborationRoleCatalog) && !this.model.collaborationRoleWriting)
            .onClick((): void => { this.open(); })
            .id('collaboration-role-add')
          if (!canAddCollaborationRole(this.model.collaborationRoleCatalog)) {
            Text(tr('collaboration_role_limit'))
              .fontSize(Tokens.typeSize('caption', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }
        }
        if (this.model.collaborationRoleLoading) {
          LoadingProgress().width(Tokens.controlTouch).height(Tokens.controlTouch)
        }
        if (!this.editorOpen && this.model.collaborationRoleError && !this.model.collaborationRoleCatalog) {
          this.error(trError(this.model.collaborationRoleError))
          Button(tr('retry'), { buttonStyle: ButtonStyleMode.TEXTUAL })
            .attributeModifier(ButtonStyles.quiet)
            .onClick((): void => { void this.model.loadCollaborationRoles(true); })
        }
      }
      .width('100%').alignItems(HorizontalAlign.Start).padding(Tokens.spaceS)
      .backgroundColor(Colors.card(false)).borderRadius(PhoneStyle.cardRadius)
    }
    .width('100%').alignItems(HorizontalAlign.Start)
    .id('collaboration-roles-card')
    .bindSheet($$this.editorOpen, this.editor(), {
      height: SheetSize.LARGE,
      showClose: false,
      onWillDismiss: (dismiss: DismissSheetAction): void => {
        if (!this.model.collaborationRoleWriting) dismiss.dismiss();
      }
    })
  }
}
