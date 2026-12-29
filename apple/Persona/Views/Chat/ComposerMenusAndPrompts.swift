import BeautifulUI
import PersonaKit
import PersonaModuleAPI
import PersonaWire
import PhotosUI
import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Slash commands, `@` mention routing, model/effort resolution, attachment menus, and message delivery
/// helpers for `Composer`. Governed placement/visibility checks and control declarations remain in
/// `ChatComposerHost.swift`.
extension Composer {
    /// The terminal /clear command belongs to Claude Code panes.
    var canClear: Bool {
        guard let s = model.session(key) else { return false }
        return SessionModes.paneClaude(s)
    }

    var canAutoResumeStopped: Bool {
        #if os(iOS)
        guard let session = model.session(key), !session.canSend else { return false }
        return model.canAutoResumeStoppedAgent(session)
        #else
        return false
        #endif
    }

    var isResumingStopped: Bool {
        #if os(iOS)
        return model.isResumingStoppedAgent(key)
        #else
        return false
        #endif
    }

    var allowsSend: Bool {
        guard let session = model.session(key), offlineManager == nil,
              !session.isHealth || model.link(key.group)?.loadsHealth == true else { return false }
        if session.canSend {
            return model.offlineAgent(session)?.canHold != false
        }
        return canAutoResumeStopped
    }

    /// The manager whose conversation this is, while a hub with several has it offline: nothing goes to it until it is
    /// back; its history reads.
    var offlineManager: HubManager? {
        if let s = model.session(key) { return model.offlineManager(of: s) }
        // Not listed yet: the manager the Persona page opened it for (an inbox item's).
        return model.assistantItemManagers[key].flatMap { model.managerRosters[key.group]?.offlineManager(of: $0) }
    }

    /// A health conversation's files go to the health space's reports/ (docs/assistant/health.md「Checkup reports」), not the temp directory.
    var uploadDest: String? { model.session(key)?.isHealth == true ? Session.healthSpace : nil }

    /// /loop for Claude agents (`LoopCommand.offered`, as on the web): in the quick commands, with a line saying what
    /// a /loop draft will do.
    var canLoop: Bool {
        guard let s = model.session(key), s.canSend else { return false }
        return LoopCommand.offered(agent: s.agent, sourceKind: s.sourceKind, assistant: s.assistant)
    }

    /// Puts the command word before what is in the box, which becomes its task, and the caret right after the word for
    /// an interval (/loop needs a task before it goes). A draft that already is the command stays as it is.
    func startDraft(_ word: String) {
        let rest = text.trimmingCharacters(in: .whitespacesAndNewlines)
        if !LoopCommand.isDraft(rest) { text = word + rest }
        selection = TextSelection(insertionPoint: text.index(text.startIndex, offsetBy: min(word.count, text.count)))
        focused = true
    }

    var canSend: Bool {
        if directionClear != nil, draftState.isMainClearDraft && ridingAlong == 0 { return true }
        return allowsSend && !isResumingStopped && !held.busy && (draftState.hasText || !images.isEmpty || !held.ready.isEmpty
            || !(model.composerContexts[key] ?? []).isEmpty || !(model.composerComments[key] ?? []).isEmpty)
    }

    /// Something rides along besides the text (photos, videos, files, quotes): the bar opens and sends without text.
    var hasAttachments: Bool {
        !images.isEmpty || !videos.items.isEmpty || !files.items.isEmpty || !(model.composerContexts[key] ?? []).isEmpty || !(model.composerComments[key] ?? []).isEmpty
    }

    /// The launcher's list behind this session's model menus once read (#3754); nil: the fixed aliases.
    var runningModels: [AgentModel]? { RunningModelLists.shared.models(key, model.session(key)) }

    /// An explicit model capability governs the picker (#6294). A node that takes picks offers its launcher's list once
    /// read. Stopped resumable Claude sessions persist model picks for next start (#28681). Without that capability, only
    /// live Claude Code panes get the terminal picker. The "/" list uses `takesModelCommand`.
    var canPickModel: Bool {
        guard let s = model.session(key) else { return false }
        if !s.canSend {
            return model.canEditStoppedClaudeModel(s) && SessionModes.offersModels(s, list: runningModels)
        }
        if s.capabilities?.model != nil { return SessionModes.offersModels(s, list: runningModels) }
        return SessionModes.paneClaude(s)
    }

    /// The main Persona conversation is named by the hub's assistant snapshot; leaders and other Assistant chats
    /// carry the same assistant flag and can keep their own picks too (#9248).
    var isMainAssistantChat: Bool { model.assistantMain == key }

    /// The hub keeps a conversation's own model pick (#5033); an older hub keeps nothing and the row stays read-only.
    var assistantModelPickAvailable: Bool {
        model.session(key)?.unlisted != true && AssistantModelChoice.pickerAvailable(
            assistant: AssistantModelChoice.isAssistantSession(isMain: isMainAssistantChat,
                                                               sessionAssistant: model.session(key)?.assistant == true),
            keepsPick: model.keepsConversationModelPick(key.group))
    }

    @inline(never) func assistantDefaultRuleFor(_ s: Session?) -> AssistantModelChoice.DefaultRule {
        AssistantModelChoice.defaultRule(isMain: isMainAssistantChat,
                                         supervisor: model.isBackgroundSupervisor(key.sessionID),
                                         leader: model.assistantLeaders.contains(key.sessionID),
                                         origin: s?.origin)
    }

    var assistantDefaultRule: AssistantModelChoice.DefaultRule {
        assistantDefaultRuleFor(model.session(key))
    }

    /// What this conversation's next message runs on: its own pick, its inheritance rule, then the running process.
    @inline(never) func resolveAssistantEffective() -> (AssistantModelChoice.Effective, APIClient.LaunchersResponse?)? {
        let s = model.session(key)
        guard AssistantModelChoice.isAssistantSession(isMain: isMainAssistantChat,
                                                      sessionAssistant: s?.assistant == true) else { return nil }
        // The response cache is unobserved; this small revision is the redraw signal after a fresh hub answer.
        _ = model.assistantLauncherRevision
        let rule = assistantDefaultRuleFor(s)
        let machine = s?.executionMachineRef ?? key.machineRef
        let response = model.cachedAssistantLaunchers(machine, main: rule.usesMainPurpose)
        let effective = AssistantModelChoice.effective(
            session: s,
            response: response,
            rule: rule,
            superviseResponse: rule == .supervise
                ? model.cachedAssistantLaunchers(machine, purpose: "assistant.supervise") : nil)
        return (effective, response)
    }

    var assistantEffective: AssistantModelChoice.Effective? {
        resolveAssistantEffective()?.0
    }

    /// The model name the composer title and the modes menu row both show, from the one effective setup.
    @inline(never) var assistantEffectiveName: String? {
        guard let (effective, response) = resolveAssistantEffective() else { return nil }
        return AssistantModelChoice.displayName(effective, response: response)
    }

    @inline(never) func assistantModelTaskID() -> String {
        let s = model.session(key)
        let rule = assistantDefaultRuleFor(s)
        return "\(key.sessionID)-\(s?.assistant == true)-\(s?.effectiveMachineID ?? key.machineID)-\(rule)-\(model.assistantLauncherRequestRevision)"
    }

    @inline(never) func refreshAssistantModels() async {
        guard assistantModelPickAvailable else { return }
        let s = model.session(key)
        let machine = s?.executionMachineRef ?? key.machineRef
        let rule = assistantDefaultRuleFor(s)
        _ = try? await model.assistantLaunchers(machine, refresh: true, main: rule.usesMainPurpose)
        if rule == .supervise {
            _ = try? await model.assistantLaunchers(machine, refresh: true, purpose: "assistant.supervise")
        }
    }

    var promptCommands: [PromptCommand] {
        // The main conversation adds `/clear` (#5100). The quick messages, /loop, /permissions, saved prompts (#9436) and extension prompts stay.
        var commands = PromptItems.commands(clear: canClear && !offersMainClear && !status.isActive && !clearing, loop: canLoop,
                                            permissions: canPickPermissions, includeMaintenance: composerOffersMaintenance)
            + PromptItems.saved(visibleSavedPrompts)
            + declarations.prompts.map {
            PromptCommand(String(localized: "/extension/\($0.title)", comment: "Menu name of a prompt an extension adds"), detail: $0.ownerName, insert: $0.text)
        }
        if directionClear != nil, !commands.contains(where: { $0.id == MainClearCommand.word }) {
            commands.append(PromptCommand(MainClearCommand.word, detail: String(localized: "Start fresh in this direction")))
        }
        if offersMainClear, !commands.contains(where: { $0.id == MainClearCommand.word }) { // a saved "clear" leaves it (#11410)
            commands.append(PromptCommand(MainClearCommand.word, detail: String(localized: "Clear the chat and start over")))
        }
        return commands
    }

    #if os(iOS)
    func fillSavedPrompt(_ id: String, epoch: Int, pinned: Bool) {
        guard (model.assistantCurrent == key || activePromptDraft == key), !covered,
              savedPrompts.matchesDraft(key, model: model),
              let replacement = savedPrompts.draftText(id, epoch: epoch, pinned: pinned) else { return }
        text = replacement
        slashPicked = replacement
        selection = TextSelection(insertionPoint: replacement.endIndex)
        focused = true
    }
    #endif

    var composerOffersMaintenance: Bool {
        #if os(iOS)
        !assistantChrome
        #else
        true
        #endif
    }

    /// `/permissions` where the page can switch this session's mode (#6513): a picked mode goes through `pickMode`.
    var canPickPermissions: Bool {
        guard pickMode != nil, let s = model.session(key), SessionModes.offersPermissionsCommand(s) else { return false }
        return s.canSend || model.canEditStoppedClaudePermissionOrEffort(s)
    }

    /// The "/" list for the draft (`SlashMenu`): an agent's chat in the composers without the prompt bar's own menu,
    /// and the main conversation's, which adds `/clear` to those rows (#5100).
    /// `/model` only where typing it switches the model (`Session.takesModelCommand`): a runtime's session that takes a
    /// model through its menus would get the words as a message (#8144). `/permissions` where the mode can be switched
    /// here (#6513); another Persona conversation lists it alone, never an Agent's quick messages (#7996 review).
    /// The chat's skills follow (#6171): in Persona's conversations for "/" alone, in an Agent's once a word is typed
    /// (`SlashList.make`). Nothing here runs unless the draft starts with "/"; while the keyboard still composes
    /// (Pinyin's letters) the list follows the confirmed word.
    var slashList: SlashList {
        guard focused, !slashDismissed, draftState.hasSlashPrefix else { return .closed }
        let draft = TypedText.confirmedFocused ?? text
        guard let query = SlashMenuRow.query(draft, picked: slashPicked) else { return .closed }
        let plain = usesShellComposer || StyleSpec.current.components != .beautiful
        let assistant = model.session(key)?.assistant == true
        let agentList = !shellChat && !assistant && plain
        // The prompt bar has its own "/" menu; this list is the shell's and the plain input line's.
        let mainList = isMainAssistantChat && plain
        let saved = plain ? visibleSavedPrompts : []
        let base: [SlashMenuRow]
        if assistant, !mainList {
            var rows = (!shellChat && plain && canPickPermissions) ? [SlashMenuRow.permissions] : []
            if plain, directionClear != nil { rows.append(.directionClear) }
            base = SlashMenuRow.matching(draft, in: rows + saved.map(SlashMenuRow.saved))
        } else {
            base = SlashMenuRow.slashRows(draft: draft, picked: slashPicked, showsList: agentList || mainList,
                                          model: model.session(key)?.takesModelCommand == true, permissions: canPickPermissions,
                                          loop: canLoop, agentClear: canClear && !status.isActive && !clearing, mainClear: offersMainClear,
                                          saved: saved, includeMaintenance: composerOffersMaintenance)
        }
        let skills = plain && skillSource != nil
            ? SlashList.Skills(phase: skillPicks.phase, matching: assistant || !query.isEmpty ? skillPicks.ranked(query) : [], bare: assistant,
                               complete: skillPicks.complete)
            : nil
        return SlashList.make(base: base, query: query, skills: skills)
    }

    /// Where this chat's skills come from (#6171): an Agent's session, or Persona's conversation on the launcher picked
    /// for its next message (`assistantLaunchers`, what the send names). The iPhone and iPad list them; the frozen Mac
    /// and visionOS composers do not.
    var skillSource: SkillSource? {
        #if os(iOS)
        guard let session = model.session(key) else { return nil }
        if session.assistant {
            return SkillSource(route: .assistant(machine: key.machineRef, session: key.sessionID, launcher: model.assistantLaunchers[key]),
                               manager: session.manager ?? model.assistantItemManagers[key])
        }
        return SkillSource(route: .session(key), manager: session.manager)
        #else
        return nil
        #endif
    }

    /// The catalog to read while the "/" list is up: once each time it opens, never per keystroke.
    var slashSkillRequest: SkillSource? {
        guard focused, !slashDismissed, draftState.hasSlashPrefix else { return nil }
        return skillSource
    }

    /// A "/" row picked: its text in the box to send or edit, as on the web; an agent's /clear asks first, as the + menu's.
    /// The main conversation's /clear runs at once; /permissions opens the mode list (#6513).
    func pickSlash(_ row: SlashMenuRow, promptEpoch: Int) {
        if let skill = row.skill {
            // A skill goes over the box, as the web's pick (#6171): the "/word" typed for it leaves.
            quoteMention(.skill(skill))
            text = ""
            selection = TextSelection(insertionPoint: text.endIndex)
            focused = true
            return
        }
        #if os(iOS)
        if let id = row.savedID {
            fillSavedPrompt(id, epoch: promptEpoch, pinned: false)
            return
        }
        #endif
        if row == .directionClear, let action = directionClear {
            text = ""
            action.start()
            return
        }
        if row == .permissions {
            text = ""
            showPermissions = true
            return
        }
        if row == .clear {
            text = ""
            if offersMainClear { Task { await runMainClear() } } else { confirmClear = true }
            return
        }
        text = row.text
        slashPicked = row.text
        selection = TextSelection(insertionPoint: row.text.endIndex)
        focused = true
    }

    /// The `@word` before the caret, for the @ list (`ComposerMentionMenu`, #2319): in the shell's composer while it has
    /// the keyboard, an agent's chat and Persona's alike, as on the web.
    var mentionToken: MentionToken? {
        guard focused, draftState.hasMentionTrigger,
              usesShellComposer || (StyleSpec.current.components != .beautiful && offersRoleMentions) else { return nil }
        if TypedText.composingFocused { return nil } // Pinyin still marked: the list waits for the confirmed words
        return MentionToken.at(text, selection: selection)
    }

    /// The field's ↑ ↓ Return and Escape while the @ list is up (`MentionMenuKeys`), or Escape while the "/" list is up.
    var mentionListKeys: ComposerListKeys? {
        mentionShown.map { ComposerListKeys(keys: mentionKeys, token: $0) }
    }

    var activeListKeys: ComposerListKeys? {
        if let mentionListKeys { return mentionListKeys }
        guard !slashList.isEmpty else { return nil }
        return ComposerListKeys(dismissID: "slash") {
            withAnimation(Theme.Motion.standard) { slashDismissed = true }
        }
    }

    /// What the @ list offers here: this chat's files and its session's folder, then Persona's workspaces and the other
    /// sessions. The frozen Mac and visionOS composers keep their existing resources.
    var mentionSource: MentionSource {
        let session = model.session(key)
        #if os(iOS)
        let filter = mentionFilter
        #else
        let filter: MentionSource.Filter? = nil
        #endif
        let directions: MentionSource.Directions?
        if filter == nil, usesShellComposer, offersWorkspaceMentions, session?.inSpace == false {
            directions = .init(manager: session?.manager ?? model.assistantItemManagers[key] ?? model.namedMachine(key.machineRef)?.manager)
        } else {
            directions = nil
        }
        return MentionSource(machine: key.machineRef, cwd: session?.cwd,
                             files: { MentionRows.usedPaths(model.chat(key).items) }, except: key,
                             workspaces: filter == nil && offersWorkspaceMentions, roles: filter == nil && offersRoleMentions,
                             rolesOnly: !usesShellComposer, directions: directions, filter: filter,
                             // Persona's conversation: its tasks lead the list (they had a panel of their own above it).
                             tasks: filter == nil && assistantChrome && usesShellComposer ? key.sessionID : nil,
                             itemManager: itemManager,
                             skills: filter == nil && usesShellComposer ? skillSource : nil)
    }

    var offersRoleMentions: Bool { model.collaborationRolesEnabled(for: key) }

    var offersWorkspaceMentions: Bool {
        #if os(iOS)
        return uploadDest == nil && model.session(key)?.assistant == true
        #else
        return false
        #endif
    }

    #if os(iOS)
    func reference(_ action: AttachContextAction) {
        typeMention()
        mentionFilter = action.filter
    }
    #endif

    func typeMention() {
        #if os(iOS)
        mentionFilter = nil
        #endif
        // An unfocused field's selection is stale (a restored draft's): then at the end.
        let caret = focused ? PathInsert.range(selection, in: text)?.lowerBound : nil
        let r = MentionToken.typing(in: text, caret: caret ?? text.utf16.count)
        text = r.text
        selection = .cursor(utf16: r.caret, in: text)
        focused = true
    }

    /// A reference picked in the @ list: its context sits in the composer, once.
    func quoteMention(_ ref: ContextRef) {
        guard let updated = ContextRef.addingMention(ref, to: contexts.wrappedValue) else { return }
        contexts.wrappedValue = updated
    }

    /// Effort and permission mode can change: Claude Code, the assistant, and stopped resumable Claude sessions (#28681).
    var setsModes: Bool {
        guard let s = model.session(key) else { return false }
        return s.canSend ? s.canChangeModes : model.canEditStoppedClaudePermissionOrEffort(s)
    }

    /// Only the effort can change: a Codex thread on its app-server (`Session.setsEffortOnly`).
    var setsEffortOnly: Bool { model.session(key)?.setsEffortOnly == true }

    /// Running terminal Agent can switch between Claude Code and Codex (`SwitchAccess`, #23393).
    var canSwitchEngine: Bool {
        #if canImport(PersonaAgentSwitch)
        !assistantChrome && AgentSwitchAdapter.isEligible(model.session(key), hubFeatures: model.features(key.group))
        #else
        false
        #endif
    }

    /// The model button's title; with nothing to show or pick, no button. The main conversation names its *effective*
    /// model (pick > Main chat default > running), so a hub-side change shows after the picker refreshes (#6542).
    var modesTitle: SessionModes.ComposerTitle? {
        let effort = setsModes || setsEffortOnly
        if let name = assistantEffectiveName {
            return SessionModes.composerTitle(model: name, effort: effort ? SessionModes.effortLabel(SessionModes.explicitEffort(model.session(key)?.effort)) : nil)
        }
        return SessionModesMenu.title(model.session(key), setsModes: effort)
            ?? (effort || canPickModel || canSwitchEngine ? .init(model: model.session(key)?.agentLabel ?? String(localized: "Model [Assistant View c98e11]")) : nil)
    }

    #if os(iOS)
    /// The quick control is a different presentation of the effort rows, never a second set of levels.
    @inline(never) var phoneEffortSource: PhoneEffortSource? {
        guard phoneComposer, !covered, allowsSend, gate == nil, setsModes,
              let s = model.session(key), s.assistant, s.canSend, !s.unlisted, !s.inSpace,
              s.pendingEffort == nil, s.pendingModel == nil, model.offlineAgent(s) == nil,
              let (effective, response) = resolveAssistantEffective(), !effective.launcher.isEmpty,
              s.launcher == effective.launcher || s.modelPick?.launcher == effective.launcher || response?.default?.launcher == effective.launcher,
              let id = effective.model ?? response?.launchers.first(where: { $0.name == effective.launcher })?.model, !id.isEmpty,
              let current = SessionModes.explicitEffort(s.effort),
              model.assistantCurrent == key, let scope = model.phoneChats.scope else { return nil }
        // A pick for the next turn must not borrow a different running model's levels.
        let launcher = effective.launcher
        let same = launcher == s.launcher && id == s.shownModel
        return PhoneEffortSource(key: key, scope: scope.suffix, machine: s.executionMachineRef, manager: s.manager,
                                 revision: model.assistantLauncherRequestRevision, launcher: launcher, model: id,
                                 selected: current, levels: same ? s.efforts : nil)
    }

    @inline(never) func applyPhoneEffort(_ source: PhoneEffortSource, _ level: String) {
        guard source == phoneEffortSource, level != source.selected,
              let s = model.latest(key), s.canSend, s.canChangeModes, s.pendingEffort == nil,
              s.pendingModel == nil, s.effort == source.selected, model.effortRequests[key] == nil else { return }
        if let queued = SessionModes.queuedEffortPick(s, effort: level, list: runningModels) {
            Task { await model.applyQueuedPick(key, queued) }
        } else {
            Task { await model.setModes(key, effort: level) }
        }
    }
    #endif

    /// The @ menu: files this chat's tools touched, then other agents' sessions.
    func mentions() -> [PromptSource] {
        PromptItems.files(model.chat(key).items, cwd: model.session(key)?.cwd ?? "")
            + PromptItems.sessions(model.sessionsNow, except: key)
    }

    /// Claude's suggested next message, while the box is empty and the agent waits.
    var suggestion: String? {
        guard !status.isActive, draftState.isEmpty, images.isEmpty, videos.items.isEmpty, let s = model.session(key)?.suggestion, !s.isEmpty else { return nil }
        return s
    }

    /// This chat offers Claude Code's ultracode switch (#1307).
    var ultracodeOffered: Bool { Ultracode.offered(model.session(key), features: model.features(key.group)) }

    /// Persona's main conversation: it carries the readiness card and the send gate (as the web, `useReadinessGate`).
    var isMain: Bool { model.assistantMain == key && model.session(key)?.assistant == true }

    /// Clear context (#5100): the main conversation's only command, when the hub can. A turn does not hide it.
    var offersMainClear: Bool { model.canClearMain(key) }

    var directionClear: DirectionClearAction? {
        #if os(iOS)
        guard assistantChrome, model.assistantLeaders.contains(key.sessionID),
              model.features(key.group).contains(DirectionClearAction.feature),
              let action = model.existingChat(key)?.directionClear, action.offered else { return nil }
        return action
        #else
        return nil
        #endif
    }

    func startDirectionClear(_ raw: String) -> Bool {
        guard let action = directionClear, MainClearCommand.isCommand(raw, attachments: ridingAlong) else { return false }
        if action.canRetry { action.retry() } else { action.start() }
        clearSentDraft(ifMatching: raw)
        return true
    }

    /// Photos, files, videos, quotes and comments: `/clear` with any of them is a message.
    var ridingAlong: Int {
        images.count + held.ready.count + videos.items.count + (model.composerContexts[key]?.count ?? 0) + (model.composerComments[key]?.count ?? 0)
    }

    /// Clears the main conversation. On a failure, `/clear` is back in the box.
    func runMainClear() async {
        if model.mainClearNeedsConfirmation() {
            confirmMainClear = true
            return
        }
        await performMainClear()
    }

    func performMainClear() async {
        selection = nil
        text = ""
        let ok = await model.clearMainContext()
        if !ok { text = MainClearCommand.word }
    }

    /// The main conversation cannot answer yet: send goes to what is missing, the draft stays.
    var gate: SendGate? { isMain && !status.isActive ? model.readinessGate(route: $failureRoute, pickModel: openAssistantModel) : nil }

    /// The iPhone's 「+」 opens the panel (iPad and Vision Pro keep the menu); the keyboard goes down as the sheet comes up.
    var attachOpener: ((CGRect) -> Void)? {
        #if os(iOS)
        attachPanel.opener(focused: Binding(get: { focused }, set: { focused = $0 }))
        #else
        nil
        #endif
    }

    #if os(iOS)
    var attachHost: AttachSheetHost {
        // past the hub's pictures a pick goes as a file (`add`), so the panel takes as many as the files have room for too
        AttachSheetHost(panel: attachPanel, makeCaption: { textBinding },
                        photoRoom: model.imageLimits(key.group).roomLeft(holding: images.count) + max(0, FileAttachments.most - files.items.count),
                        videoRoom: max(0, VideoAttachments.most - videos.items.count),
                        camera: CameraPicker.isAvailable ? { showCamera = true } : nil,
                        scan: DocumentScanner.isAvailable ? { showScan = true } : nil,
                        files: { showFiles = true }, placement: composerPlacement, allPhotos: { showPhotos = true },
                        reference: { action in
                            switch action {
                            case .pick(let kind): contextPick = kind
                            default: reference(action)
                            }
                        },
                        finish: attachFinished)
    }

    /// The attachment menu on iPhone (touch and hold) and on iPad (tap).
    var attachMenuSections: [AttachMenuSection] {
        var sections = AttachMenuSection.common(camera: CameraPicker.isAvailable ? { showCamera = true } : nil,
                                                scan: DocumentScanner.isAvailable ? { showScan = true } : nil,
                                                modules: Modules.registry.composerActions, open: { moduleSheet = $0 },
                                                placement: composerPlacement, mention: reference, context: { contextPick = $0 })
        if let prompts = AttachMenuSection.prompts(declarations.prompts, placement: composerPlacement, fill: { prompt in
            text = ExtensionTextContributions.filling(prompt)
            selection = TextSelection(insertionPoint: text.endIndex)
            focused = true
        }) {
            sections.append(prompts)
        }
        return sections
    }

    /// What the panel handed back: picked photos and videos into the composer (and sent, from its Send), or a row's action.
    func attachFinished(_ outcome: AttachOutcome) {
        switch outcome {
        case .then(let picks, let action):
            Task { await addPicked(picks) }
            action()
        case .closed(let picks):
            Task { await addPicked(picks) }
        case .send(let picks):
            Task {
                await addPicked(picks)
                if startDirectionClear(text) { return }
                // As the box's Send: /clear first, then the gate; videos still on their way hold the message and say so (sendText).
                if offersMainClear, MainClearCommand.isCommand(text, attachments: ridingAlong) {
                    await runMainClear()
                } else if let gate { gate.action() } else if allowsSend { await sendText(text) }
            }
        }
    }

    func addPicked(_ picks: AttachPicks) async {
        await held.addPicked(picks, machine: key.machineRef, model: model, limits: limits, dest: uploadDest)
    }
    #endif

    /// Send, unless the draft is the main conversation's `/clear`, which clears even while a turn runs and past a send gate.
    func deliverOrGate() {
        if startDirectionClear(text) { return }
        if offersMainClear, MainClearCommand.isCommand(text, attachments: ridingAlong) {
            Task { await runMainClear() }
            return
        }
        if let gate { gate.action() } else {
            let raw = text
            Task { await sendText(raw) }
        }
    }

    func clearSentDraft(ifMatching raw: String) {
        guard text == raw else { return }
        selection = nil
        text = ""
    }

    @discardableResult
    func sendText(_ raw: String, draftClearedByBar: Bool = false) async -> Bool {
        if startDirectionClear(raw) { return true }
        // `/permissions` typed and sent opens the mode list, as picking it does; nothing goes to the agent (#6513). With
        // anything attached it is a message (#7996 review).
        if SessionModes.opensPermissions(raw, offered: canPickPermissions, attached: hasAttachments) {
            if !draftClearedByBar { clearSentDraft(ifMatching: raw) }
            showPermissions = true
            return true
        }
        if offersMainClear, MainClearCommand.isCommand(raw, attachments: ridingAlong) {
            if model.mainClearNeedsConfirmation() {
                confirmMainClear = true
                return false
            }
            let restoring = raw
            selection = nil
            text = ""
            let ok = await model.clearMainContext()
            if !ok, model.restoreUnsentDraft(restoring, for: key) { selection = nil }
            return ok
        }
        #if os(iOS)
        guard model.allowSendOrAutoResume(key) else { return false }
        #else
        guard model.allowSend(key) else { return false }
        #endif
        if held.busy { holdForUploads(); return false }
        let snapshot = model.captureComposerSendSnapshot(for: key, rawText: raw, draftClearedBeforeSend: draftClearedByBar)
        let t = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        let ctx = snapshot.contexts
        let comments = snapshot.comments
        let files = snapshot.attachedFiles
        let images = snapshot.images
        guard !t.isEmpty || !images.isEmpty || !files.isEmpty || !ctx.isEmpty || !comments.isEmpty else { return false }
        // Picked page excerpts ride along as <persona-context> tags before what was typed, comments as `> ` blocks
        // after them (the web's order), videos and files as <persona-file> after the text, which stays as typed (#8361).
        // Comments alone need no words.
        let alone = t.isEmpty && images.isEmpty && files.isEmpty && !comments.isEmpty
        // A forward with no note (#3807) says so, rather than pointing at "the context".
        let forwards = ctx.filter(\.isForward).count
        let lone = forwards > 1 ? String(localized: "Please look at the forwarded messages above.")
            : forwards == 1 ? String(localized: "Please look at the forwarded message above.") : String(localized: "See the context above.")
        let typed = alone ? "" : t.isEmpty ? (images.isEmpty ? (files.isEmpty ? lone : AttachedFile.standIn(files)) : String(localized: "Please look at the image [Assistant View 5ad878]")) : t
        let body = MessageComments.message(comments, text: AttachedFile.message(typed, files: files))
        let message = ContextRef.message(ctx, body: body)
        if let todoID = TasksStore.shared.routes[key.sessionID],
           let todo = TasksStore.shared.todos[todoID],
           RouteAttachmentGuard.needsChoice(hasRoute: true, attachments: images.count + files.count) {
            routeAttachment = RouteAttachmentPrompt(conversation: key.sessionID, todoID: todoID, title: todo.title, raw: raw)
            return false
        }
        // A skill picked for Persona (#6171) never goes straight to a task: the task's Agent would not take it, and the
        // words and picks would be gone with the send (the web's `skills_route`). Nothing goes; Send says why.
        if images.isEmpty, files.isEmpty, key.group == (model.hub?.group ?? ""), let todoID = TasksStore.shared.routes[key.sessionID],
           ContextRef.carriesSkill(message) {
            if let todo = TasksStore.shared.todos[todoID] {
                model.toast = Toast(ContextRef.skillRouteNotice(task: todo.title), style: .error)
                return false
            }
            // A route whose task is gone draws no chip to take it back: the message goes to Persona, as the box shows.
            TasksStore.shared.routes[key.sessionID] = nil
        }
        // Routed to a task ("Tell “xx”"): straight to its agent, not to Persona (docs/assistant/unified-entry.md「Routing」).
        // Not with videos: they are on this conversation's machine, the task's agent may be on another.
        if model.session(key)?.canSend == true, images.isEmpty, files.isEmpty, key.group == (model.hub?.group ?? ""), TasksStore.shared.sendRouted(key.sessionID, text: message) {
            if model.consumeSentComposerSnapshot(snapshot, for: key) { selection = nil }
            return true
        }
        // On screen at once; the request runs in the background (a failure turns the bubble into "Resend").
        // For an eligible stopped Agent on iOS, transparently resume it first and preserve the draft on failure (#40706).
        #if os(iOS)
        let targetKey: SessionKey
        switch await model.sendWithAutoResumeIfNeeded(key, text: message, images: snapshot.imagePayloads, isOwnerComposer: true) {
        case .sent(let destination):
            targetKey = destination
        case .resumeInFlight, .failed:
            return false
        }
        #else
        guard model.sendNow(key, text: message, images: snapshot.imagePayloads, isOwnerComposer: true) else { return false }
        let targetKey = key
        #endif
        if model.consumeSentComposerSnapshot(snapshot, for: key) { selection = nil }
        #if os(iOS)
        if text.isEmpty, key == model.assistantMain { replySpeechContext?.sentDraft() }
        #endif
        if targetKey != key { onOpenSession?(targetKey) }
        return true
    }

    /// A send while a video or a file is still on its way: nothing goes; what was typed goes back in the box (the
    /// prompt bar clears it right after asking to send).
    func holdForUploads(restoring raw: String? = nil) {
        model.toast = Toast(held.waitNote)
        if let raw { Task { if model.restoreUnsentDraft(raw, for: key) { selection = nil } } }
    }

    func load(_ items: [PhotosPickerItem]) async {
        let movies = items.filter(PickedMovie.isVideo) // sent as files (VideoAttach.swift)
        if !movies.isEmpty { videos.start(movies, machine: key.machineRef, model: model) }
        let currentLimits = limits
        await MessagePhotos.loadEncoded(items.filter { !PickedMovie.isVideo($0) }, maxSide: CGFloat(currentLimits.maxSide), model: model) { original, encoded in
            MessagePhotos.addPreencoded(encoded, original: original, to: &images, model: model, limits: currentLimits,
                                        spill: MessagePhotos.spill(into: files, machine: key.machineRef, model: model, dest: uploadDest))
        }
        picks = []
    }

    /// The pictures a message to this session may carry (the hub's, by its agent, #12973). Read in actions only: in `body`
    /// the session's row would redraw the box on every update (P5), so the panel and the picker take the hub's by group.
    var limits: ImageLimits { model.imageLimits(key) }

    func add(_ img: UIImage) {
        let currentLimits = limits
        let targetHeld = held
        let targetFiles = files
        let machineRef = key.machineRef
        let currentDest = uploadDest
        let appModel = model
        Task { @MainActor in
            guard let encoded = await MessagePhotos.encodeAsync(img, maxSide: CGFloat(currentLimits.maxSide)) else { return }
            MessagePhotos.addPreencoded(encoded, original: img, to: &targetHeld.images, model: appModel, limits: currentLimits,
                                        spill: MessagePhotos.spill(into: targetFiles, machine: machineRef, model: appModel, dest: currentDest))
        }
    }

    /// A scan's pages: the next message's photos while they fit, else one PDF uploaded as a picked file is (#3720).
    func addScan(_ pages: [UIImage]) {
        #if os(iOS)
        // A PDF goes as the panel's Files do: a card above the box (the app's own copy, deleted once it is there).
        DocumentScanner.deliver(pages, room: limits.roomLeft(holding: images.count), model: model, add: { add($0) }) { urls in
            files.start(urls, machine: key.machineRef, model: model, dest: uploadDest, owned: true)
        }
        #endif
    }
}
