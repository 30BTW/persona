import { SHARING_SITE_PATH, mapShareHttpCode, parseSharingSite, shareSiteError, sharingSiteHeaders } from '../core/AgentSharing';
import type { SharingSite } from '../core/AgentSharing';
import { Colors } from '../design/Colors';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import { toastCenter } from '../models/ToastCenter';
import { Wire } from '../models/Wire';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

@ComponentV2
export struct SharingAddress {
  @Require @Param model: ClientModel;
  @Param initial: SharingSite | undefined = undefined;
  @Param active: boolean = true;
  @Param disabled: boolean = false;
  @Event onSaved: () => void = () => {};
  @Event onSaving: (busy: boolean) => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private site?: SharingSite;
  @Local private address: string = '';
  @Local private busy: boolean = false;
  @Local private error: string = '';
  private epoch: number = 0;
  private live: boolean = false;

  aboutToAppear(): void { this.live = true; void this.open(); }
  aboutToDisappear(): void { this.live = false; this.epoch++; }
  @Monitor('active', 'model', 'model.profile', 'model.connected', 'model.viewerRole', 'initial')
  contextChanged(): void { if (this.live) void this.open(); }

  private allowed(): boolean {
    return this.live && this.active && this.model.connected && !this.model.demo && this.model.viewerRole === 'full';
  }

  private guard(): () => boolean {
    const model = this.model, epoch = this.epoch, gen = model.connectionGeneration(), scope = model.scope();
    return (): boolean => this.allowed() && this.epoch === epoch && this.model === model && model.owns(gen, scope);
  }

  private async open(): Promise<void> {
    this.epoch++;
    this.site = undefined;
    this.address = '';
    this.error = '';
    this.busy = false;
    if (!this.allowed()) {
      this.error = this.model.connected ? 'sharing_address_admin' : 'offline';
      return;
    }
    const current = this.guard();
    this.busy = true;
    try {
      const site = this.initial || parseSharingSite(await this.model.repo().call(SHARING_SITE_PATH,
        'GET', {}, '', current, false, undefined, false, undefined, sharingSiteHeaders()));
      if (!current()) return;
      this.site = site;
      this.address = site?.origin || '';
      if (!site) this.error = 'sharing_need_site_read';
    } catch (_) {
      if (current()) this.error = 'sharing_need_site_read';
    } finally {
      if (current()) this.busy = false;
    }
  }

  private async save(): Promise<void> {
    const value = this.address.trim();
    if (!this.allowed() || this.disabled || this.busy || !this.site?.canEdit || !value || value === this.site.origin) return;
    const current = this.guard();
    this.busy = true;
    this.error = '';
    this.onSaving(true);
    try {
      // A Hub setting, independent of the selected manager. A lost response can be checked with GET.
      const result = await this.model.repo().requestDirect(SHARING_SITE_PATH, 'PUT',
        Wire.payload(['origin'], [value]), undefined, sharingSiteHeaders());
      if (!current()) return;
      const next = parseSharingSite(result);
      if (!next) { this.error = 'sharing_address_failed'; return; }
      this.site = next;
      this.address = next.origin;
      toastCenter.success(tr('sharing_address_saved'));
      this.onSaved();
    } catch (error) {
      if (current()) this.error = shareSiteError(mapShareHttpCode(error as Object, false));
    } finally {
      if (current()) { this.busy = false; this.onSaving(false); }
    }
  }

  build() {
    Column({ space: Tokens.spaceS }) {
      if (!this.initial) {
        Text(tr('sharing_address_intro'))
          .minFontScale(Tokens.typeMinScale('bodyUi')).maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontSize(Tokens.typeSize('bodyUi',this.env.isCompactSlab)).fontColor(Colors.ink)
      }
      if (this.site?.canEdit) {
        TextInput({ text: this.address, placeholder: tr('sharing_address_example') })
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .type(InputType.Normal).maxLength(2048).enabled(!this.busy && !this.disabled)
          .onChange((value: string) => { this.address = value; this.error = ''; })
          .accessibilityText(tr('sharing_address')).id('sharing.address.input')
        Row({ space: Tokens.spaceS }) {
          Text(tr(!this.address.trim() ? 'sharing_address_hint' : this.address.trim() === this.site.origin ?
            'sharing_address_current' : 'sharing_address_save_hint'))
            .minFontScale(Tokens.typeMinScale('caption')).maxFontScale(Tokens.typeMaxScale('caption'))
            .fontSize(Tokens.typeSize('caption',this.env.isCompactSlab)).fontColor(Colors.secondary).layoutWeight(1)
          Button(tr(this.busy ? 'share_saving_action' : 'save'))
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
            .constraintSize({ minHeight: Tokens.touch })
            .enabled(!this.busy && !this.disabled && !!this.address.trim() && this.address.trim() !== this.site.origin)
            .onClick(() => { void this.save(); }).id('sharing.address.save')
        }.width('100%')
      } else if (this.site) {
        if (this.site.origin) {
          Text(this.site.origin).fontColor(Colors.ink).copyOption(CopyOptions.LocalDevice)
            .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
        }
        Text(tr(shareSiteError(this.site.reason || 'needs_admin')))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontSize(Tokens.typeSize('secondary',this.env.isCompactSlab)).fontColor(Colors.secondary).id('sharing.address.locked')
      } else if (this.busy) {
        LoadingProgress().width(Tokens.touch).height(Tokens.touch)
      }
      if (this.error) {
        Text(tr(this.error)).fontSize(Tokens.typeSize('secondary',this.env.isCompactSlab)).fontColor(Colors.danger)
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .id('sharing.address.error')
      }
      if (!this.initial && !this.busy) {
        Button(tr('sharing_check_again')).constraintSize({ minHeight: Tokens.touch })
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary')).maxFontScale(Tokens.typeMaxScale('secondary'))
          .onClick(() => { void this.open(); }).id('sharing.address.refresh')
      }
    }
    .width('100%').alignItems(HorizontalAlign.Start).id('sharing.address')
  }
}

@ComponentV2
export struct SharingAddressSettings {
  @Require @Param model: ClientModel;
  @Param active: boolean = true;
  build() {
    Scroll() {
      Column({ space: Tokens.spaceM }) {
        SharingAddress({ model: this.model, active: this.active })
      }.width('100%').padding(Tokens.spaceM)
    }.width('100%').height('100%').align(Alignment.Top).id('settings.sharing_links')
  }
}
