import { Tokens } from '../design/Tokens';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';
import { Colors } from '../design/Colors';
import { SelectStyles } from '../design/Controls';
import { PhoneSectionTitle, PhoneStyle } from '../design/PhoneStyle';
import { tr, trError } from '../design/Strings';
import { ClientModel } from '../models/ClientModel';
import { PhoneAgentSettings, AgentSettingTextDraft, agentSettingValue, cleanAgentFolder, FOLLOW_FIELDS } from '../models/PhoneAgentSettings';
import { ResourceRow, Wire } from '../models/Wire';

@ComponentV2
export struct PhoneAgentSettingsPage {
  @Require @Param model:ClientModel;
  @Require @Param page:string;
  @Local private environment:NativeEnvironment = nativeEnvironment;
  @Local form:PhoneAgentSettings = new PhoneAgentSettings();
  @Local textDraft:AgentSettingTextDraft = new AgentSettingTextDraft();
  private ownerContext:string = '';
  @Local draft:string = '';
  @Local folderAction:string = 'block';

  aboutToAppear():void { this.open(); }
  aboutToDisappear():void { this.textDraft.close(); this.form.close(); }
  @Monitor('page','model.profile','model.connected') reset():void { this.open(); }
  private textTarget():string { return JSON.stringify([this.model.scope(),this.page,this.form.machine]); }
  private open(machine:string=''):void {
    const current=JSON.stringify([this.model.scope(),this.page]), sameOwner=this.ownerContext===current;
    if (!sameOwner || (machine && machine!==this.form.machine)) this.textDraft.close();
    this.ownerContext=current; this.draft=''; this.folderAction='block';
    if (!this.model.connected) { this.form.close(); this.form.error='offline'; return; }
    this.form.open(this.model,this.page,machine || (sameOwner ? this.form.machine : '')).catch(() => undefined);
  }
  @Computed get machines():ResourceRow[] { return this.form.machines(this.model); }
  @Computed get options():Record<string,Object>[] { return Wire.rows(this.form.data,'settings'); }
  @Computed get rules():Record<string,Object>[] { return Wire.rows(this.form.data,'rules'); }
  @Computed get follow():string[] { return Object.keys(FOLLOW_FIELDS).filter((key:string) => typeof this.form.data[key] === 'boolean'); }
  private canEdit():boolean { return this.model.connected && !this.form.saving && !this.form.loading && !this.form.error && (this.page!=='phone_agent_folders' || Wire.bool(this.form.data,'supports_expected_rules')); }
  private save(key:string,value:Object):void { this.form.setOption(key,value).catch(() => undefined); }

  @Builder separator() { Divider().strokeWidth(0.5).color(Colors.divider).margin({left:15}) }
  private inputHeight():number { return Math.max(40,Math.ceil(24*Math.min(this.environment.fontScale,Tokens.interfaceScaleFor(17)))+10); }
  @Builder machinePicker() {
    Select(this.machines.map((r:ResourceRow) => ({value:r.title || r.id} as SelectOption)))
      .attributeModifier(SelectStyles.inline)
      .value(this.machines.find((r:ResourceRow) => r.id===this.form.machine)?.title || this.form.machine)
      .constraintSize({maxWidth:'100%',minHeight:this.inputHeight()}).enabled(!this.form.saving && this.machines.length>0)
      .onSelect((index:number) => { if(this.machines[index]) this.open(this.machines[index].id); }).id('settings.agent.machine')
  }
  @Builder machineSelector() {
    if (this.environment.fontScale >= 1.35) Column({space:5}) {
      Text(tr('machines'))
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink)
      this.machinePicker()
    }.width('100%').alignItems(HorizontalAlign.Start).padding({left:15,right:12,top:8,bottom:8}).backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
    else Row({space:10}) {
      Text(tr('machines'))
        .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .fontColor(Colors.ink).layoutWeight(1)
      this.machinePicker()
    }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:5,bottom:5})
      .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
  }
  @Builder optionAction(row:Record<string,Object>) {
    if (Wire.text(row,'type')==='bool') Toggle({type:ToggleType.Switch,isOn:agentSettingValue(row)===true})
      .selectedColor(Colors.action).enabled(this.canEdit())
      .onChange((v:boolean) => this.save(Wire.text(row,'key'),v)).id('settings.agent.option.'+Wire.text(row,'key'))
    else if (Wire.text(row,'type')==='enum') Select(Wire.strings(row,'options').map((v:string) => ({value:v} as SelectOption)))
      .attributeModifier(SelectStyles.inline)
      .constraintSize({maxWidth:'100%',minHeight:this.inputHeight()}).value(String(agentSettingValue(row)??'')).enabled(this.canEdit())
      .onSelect((_index:number,v:string) => this.save(Wire.text(row,'key'),v)).id('settings.agent.option.'+Wire.text(row,'key'))
    else if (Wire.text(row,'type')==='string' && !this.textDraft.isEditing(this.textTarget(),Wire.text(row,'key')))
      Button(String(agentSettingValue(row)??'') || tr('edit'),{buttonStyle:ButtonStyleMode.TEXTUAL})
        .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('buttonSecondary'))
        .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
        .constraintSize({maxWidth:'100%',minHeight:this.inputHeight()})
        .fontColor(Colors.link).enabled(this.canEdit()).onClick(() => { this.textDraft.begin(this.textTarget(),Wire.text(row,'key'),String(agentSettingValue(row)??'')); })
        .id('settings.agent.option.'+Wire.text(row,'key'))
  }
  @Builder option(row:Record<string,Object>) {
    Column({space:5}) {
      if (this.environment.fontScale >= 1.35 && Wire.text(row,'type')!=='bool') Column({space:5}) {
        Text(Wire.text(row,'title') || Wire.text(row,'key'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink)
        this.optionAction(row)
      }.width('100%').alignItems(HorizontalAlign.Start)
      else Row({space:8}) {
        Text(Wire.text(row,'title') || Wire.text(row,'key'))
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .fontColor(Colors.ink).layoutWeight(1)
        this.optionAction(row)
      }.width('100%')
      if (this.textDraft.isEditing(this.textTarget(),Wire.text(row,'key'))) Row({space:6}) {
        TextInput({text:this.textDraft.text})
          .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('bodyUi'))
          .maxFontScale(Tokens.typeMaxScale('bodyUi'))
          .placeholderFont({size:Tokens.cappedFontVp('bodyUi', this.environment.fontScale, this.environment.isCompactSlab)})
          .constraintSize({minHeight:this.inputHeight()}).layoutWeight(1).onChange((value:string) => this.textDraft.edit(value))
          .id('settings.agent.option.editor')
        Button(tr('save'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .constraintSize({minHeight:this.inputHeight()}).enabled(this.canEdit())
          .onClick(() => this.textDraft.save(this.form,this.textTarget())).id('settings.agent.option.save')
      }.width('100%')
      if (Wire.text(row,'detail')) Text(Wire.text(row,'detail'))
        .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontColor(Colors.secondary).width('100%')
    }.width('100%').alignItems(HorizontalAlign.Start).padding({left:15,right:12,top:8,bottom:8})
  }

  private folderChange(rule:Record<string,Object>,enabled:boolean,action:string):void {
    const next=Wire.parse(JSON.stringify(rule));next['enabled']=enabled;next['action']=action;
    this.form.changeFolder(Wire.text(rule,'pattern'),next).catch(() => undefined);
  }
  @Builder actionPicker(value:string,action:(s:string)=>void) {
    Select([{value:tr('phone_folder_block')},{value:tr('phone_folder_hide')}]).attributeModifier(SelectStyles.inline)
      .value(tr(value==='block'?'phone_folder_block':'phone_folder_hide'))
      .enabled(this.canEdit()).onSelect((i:number) => action(i===0?'block':'hide'))
  }
  @Builder folderRules() {
    Column() {
      ForEach(this.rules,(rule:Record<string,Object>) => {
        Column() {
          Row({space:8}) {
            Text(Wire.text(rule,'pattern')).fontFamily('monospace')
              .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .layoutWeight(1).fontColor(Colors.ink)
            Toggle({type:ToggleType.Switch,isOn:Wire.bool(rule,'enabled')}).selectedColor(Colors.action).enabled(this.canEdit())
              .onChange((v:boolean) => this.folderChange(rule,v,Wire.text(rule,'action','hide')))
          }.width('100%')
          Row() {
            this.actionPicker(Wire.text(rule,'action','hide'),(s:string) => this.folderChange(rule,Wire.bool(rule,'enabled'),s))
            Blank()
            Button(tr('delete'),{buttonStyle:ButtonStyleMode.TEXTUAL})
              .constraintSize({minHeight:Tokens.controlBar})
              .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.danger).enabled(this.canEdit())
              .onClick(() => this.form.changeFolder(Wire.text(rule,'pattern'),undefined))
          }.width('100%')
        }.padding({left:15,right:12,top:7,bottom:7}).width('100%')
        this.separator()
      },(r:Record<string,Object>) => JSON.stringify(r))
      TextInput({text:this.draft,placeholder:tr('phone_folder_pattern')})
        .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .placeholderFont({size:Tokens.cappedFontVp('secondary', this.environment.fontScale, this.environment.isCompactSlab)})
        .constraintSize({minHeight:this.inputHeight()}).fontFamily('monospace').onChange((s:string) => this.draft=s)
        .enabled(this.canEdit()).id('settings.agent.folder.pattern')
      Row() {
        this.actionPicker(this.folderAction,(s:string) => this.folderAction=s)
        Blank()
        Button(tr('add'),{buttonStyle:ButtonStyleMode.TEXTUAL})
          .constraintSize({minHeight:Tokens.controlBar})
          .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('buttonSecondary'))
          .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
          .enabled(this.canEdit() && !!cleanAgentFolder(this.draft) &&
          !this.rules.some((r:Record<string,Object>) => Wire.text(r,'pattern')===cleanAgentFolder(this.draft)))
          .onClick(() => {
            const pattern=cleanAgentFolder(this.draft);
            this.form.changeFolder(pattern,Wire.payload(['pattern','action','enabled'],[pattern,this.folderAction,true]),true)
              .then((saved:boolean) => { if (saved && cleanAgentFolder(this.draft)===pattern) this.draft=''; });
          }).id('settings.agent.folder.add')
      }.width('100%').padding({left:15,right:12,top:4,bottom:6})
    }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius).clip(true)
  }

  build() {
    Scroll() {
      Column({space:12}) {
        if (this.page!=='phone_agent_followup') this.machineSelector()
        if (this.form.loading || this.form.saving) LoadingProgress().height(23).width(23)
        if (this.page==='phone_agent_folders' && !this.form.loading && Array.isArray(this.form.data['rules']) && !Wire.bool(this.form.data,'supports_expected_rules'))
          Text(tr('phone_conditional_read_only'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary).width('100%').id('settings.agent.folder.read_only')
        if (this.form.notice) Text(tr(this.form.notice))
          .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.needs).width('100%').id('settings.agent.folder.notice')
        if (this.form.error) Row({space:8}) {
          Text(tr(this.form.error))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .layoutWeight(1).fontColor(Colors.secondary)
          Button(tr('retry'),{buttonStyle:ButtonStyleMode.TEXTUAL})
            .constraintSize({minHeight:Tokens.controlBar})
            .fontSize(Tokens.typeSize('buttonSecondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .onClick(() => this.form.read()).id('settings.agent.retry')
        }.width('100%')
        if (this.page==='phone_agent_folders' && Array.isArray(this.form.data['rules'])) this.folderRules()
        else if (this.page==='phone_agent_followup') Column() {
          ForEach(this.follow,(key:string,index:number) => {
            Row({space:8}) {
              Text(tr(FOLLOW_FIELDS[key])).layoutWeight(1)
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Toggle({type:ToggleType.Switch,isOn:Wire.bool(this.form.data,key)}).enabled(this.canEdit()).selectedColor(Colors.action)
                .onChange((v:boolean) => this.save(key,v)).id('settings.agent.option.'+key)
            }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:5,bottom:5})
            if (index<this.follow.length-1) this.separator()
          },(key:string) => key + ':' + String(this.form.data[key]))
        }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        else if (this.options.length) Column() {
          ForEach(this.options,(row:Record<string,Object>,index:number) => {
            this.option(row)
            if(index<this.options.length-1) this.separator()
          },(row:Record<string,Object>) => Wire.text(row,'key') + ':' + Wire.text(row,'title') + ':' + Wire.text(row,'type') + ':' + String(row['value']))
        }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        if (this.page==='phone_agent_followup' && this.model.keepSeenUnreadSupported) Row({space:8}) {
          Column({space:2}) {
            Text(tr('agents_keep_seen_unread'))
              .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('bodyUi'))
              .maxFontScale(Tokens.typeMaxScale('bodyUi'))
              .fontColor(Colors.ink)
            Text(tr('agents_keep_seen_unread_hint'))
              .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
          }.layoutWeight(1).alignItems(HorizontalAlign.Start)
          Toggle({type:ToggleType.Switch,isOn:this.model.keepSeenUnread})
            .enabled(!this.model.agentsDisplaySaving && (this.model.connected || this.model.demo))
            .selectedColor(Colors.action)
            .onChange((v:boolean) => {
              if (v !== this.model.keepSeenUnread) {
                this.model.setKeepSeenUnread(v).catch(() => undefined);
              }
            }).id('settings.agent.option.keep_seen_unread')
        }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
          .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        if (this.page==='phone_agent_followup' && !this.model.demo &&
            (this.model.connected || this.model.turnChangesShown !== null || this.model.turnChangesUnsupported)) Column({space:6}) {
          Row({space:8}) {
            Column({space:2}) {
              Text(tr('agents_turn_changes_card'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Text(tr(this.model.turnChangesUnsupported ? 'agents_turn_changes_unsupported' : 'agents_turn_changes_hint'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            Toggle({type:ToggleType.Switch,isOn:this.model.turnChangesShown === true})
              .enabled(!this.model.turnChangesUnsupported && !this.model.turnChangesSaving && this.model.connected &&
                this.model.turnChangesCanWrite)
              .selectedColor(Colors.action)
              .accessibilityText(tr('agents_turn_changes_card'))
              .onChange((v:boolean) => {
                if (this.model.turnChangesShown === null && !v) return;
                if (v !== (this.model.turnChangesShown === true)) {
                  this.form.setTurnChangesShown(this.model, v).catch(() => undefined);
                }
              }).id('settings.agent.option.turn_changes')
          }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
            .backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
          if (this.model.turnChangesSaving) {
            Row({space:6}) {
              LoadingProgress().width(14).height(14)
              Text(tr('agents_turn_changes_saving'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.padding({left:6}).id('settings.agent.option.turn_changes.saving')
          }
          if (this.model.turnChangesError) {
            Row({space:8}) {
              Text(trError(this.model.turnChangesError))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.danger).layoutWeight(1)
              Button(tr('retry'), {type:ButtonType.Normal})
                .buttonStyle(ButtonStyleMode.TEXTUAL)
                .constraintSize({minHeight:Tokens.controlBar})
                .padding({left:Tokens.spaceM,right:Tokens.spaceM})
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.link)
                .enabled(!this.model.turnChangesSaving)
                .onClick(() => { this.form.retryTurnChanges(this.model).catch(() => undefined); })
                .id('settings.agent.option.turn_changes.retry')
            }.width('100%').padding({left:6,right:6})
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
        if (this.page==='phone_agent_followup' && this.model.showBotmuxSupported && !this.model.demo) Column() {
          Row({space:8}) {
            Column({space:2}) {
              Text(tr('agents_show_botmux'))
                .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink)
              Text(tr('agents_show_botmux_hint'))
                .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.secondary)
            }.layoutWeight(1).alignItems(HorizontalAlign.Start)
            Toggle({type:ToggleType.Switch,isOn:this.model.showBotmux})
              .enabled(!this.model.agentsDisplaySaving && this.model.connected)
              .selectedColor(Colors.action)
              .accessibilityText(tr('agents_show_botmux'))
              .onChange((v:boolean) => {
                if (v !== this.model.showBotmux) {
                  this.form.setShowBotmux(this.model, v).catch(() => undefined);
                }
              }).id('settings.agent.option.show_botmux')
          }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
          if (this.model.showBotmux) {
            this.separator()
            Row({space:8}) {
              Column({space:2}) {
                Text(tr('agents_show_raw_botmux'))
                  .fontSize(Tokens.typeSize('bodyUi', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('bodyUi'))
                  .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                  .fontColor(Colors.ink)
                Text(tr('agents_show_raw_botmux_hint'))
                  .fontSize(Tokens.typeSize('caption', this.environment.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }.layoutWeight(1).alignItems(HorizontalAlign.Start)
              Toggle({type:ToggleType.Switch,isOn:this.model.botmuxDisplayMode === 'all'})
                .selectedColor(Colors.action)
                .accessibilityText(tr('agents_show_raw_botmux'))
                .onChange((v:boolean) => {
                  const next = v ? 'all' : 'decode';
                  if (next !== this.model.botmuxDisplayMode) {
                    this.form.setBotmuxDisplayMode(this.model, next).catch(() => undefined);
                  }
                }).id('settings.agent.option.botmux_mode')
            }.width('100%').constraintSize({minHeight:48}).padding({left:15,right:12,top:8,bottom:8})
          }
        }.width('100%').backgroundColor(Colors.surface).borderRadius(PhoneStyle.cardRadius)
        if (this.canEdit() && !this.options.length && !this.follow.length && this.page!=='phone_agent_folders' &&
            this.page!=='phone_agent_followup')
          Text(tr('empty'))
            .fontSize(Tokens.typeSize('secondary', this.environment.isCompactSlab))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary).width('100%')
      }.width('100%').alignItems(HorizontalAlign.Start).padding(PhoneStyle.page)
    }.width('100%').height('100%').align(Alignment.TopStart).backgroundColor(Colors.grouped).id('settings.agent.configuration')
  }
}
