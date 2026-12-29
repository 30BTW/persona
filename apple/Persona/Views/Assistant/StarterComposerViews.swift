import BeautifulUI
#if os(iOS)
import PersonaModuleAPI
import PersonaWire
#endif
import PhotosUI
import SwiftUI

/// Cheap value-type picker/capture presentation state shared by `StarterComposer` and `BeautifulStarterComposer` (P3).
struct StarterPickerState {
    var picks: [PhotosPickerItem] = []
    var showPhotos = false
    var showFiles = false
    var showCamera = false
    var showScan = false
    var moduleSheet: ModuleComposerAction? = nil
}

/// Unified draft, machine, launcher, model-list, and attachment host shared by `StarterComposer` and
/// `BeautifulStarterComposer`, eliminating duplicated draft proxies, picker wiring, launcher resolution, and
/// image-add logic between both starter composers.
@MainActor struct StarterDraftHost {
    let model: AppModel
    let space: String?
    let uploadDest: String?

    var draftKey: String { StarterAttachmentHost.draftKey(space: space, uploadDest: uploadDest) }
    /// Health's and every space's new conversation are the default manager's, whichever the Persona page shows.
    var usesDefaultManager: Bool { StarterAttachmentHost.usesDefaultManager(space: space, uploadDest: uploadDest) }
    /// What it holds for the next message, kept by the app for the new conversation as a chat's draft is (#2626).
    var draft: StarterDraft { model.starterDraft(draftKey) }

    var text: String {
        get { draft.text }
        nonmutating set { draft.text = newValue }
    }

    var images: [(UIImage, ImagePayload)] {
        get { draft.held.images }
        nonmutating set { draft.held.images = newValue }
    }

    var quotes: [ContextRef] {
        get { draft.quotes }
        nonmutating set { draft.quotes = newValue }
    }

    var files: FileAttachments { draft.held.files }
    var videos: VideoAttachments { draft.held.videos }

    var textBinding: Binding<String> { Binding(get: { text }, set: { text = $0 }) }
    var imagesBinding: Binding<[(UIImage, ImagePayload)]> { Binding(get: { images }, set: { images = $0 }) }
    var quotesBinding: Binding<[ContextRef]> { Binding(get: { quotes }, set: { quotes = $0 }) }

    var hasAttachments: Bool {
        !images.isEmpty || !videos.items.isEmpty || !files.items.isEmpty || !quotes.isEmpty
    }

    /// Photos, files, videos and quotes riding along: `/clear` with any of them is a message.
    var attachedCount: Int {
        images.count + draft.held.ready.count + videos.items.count + quotes.count
    }

    var isEmpty: Bool {
        text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && images.isEmpty
            && draft.held.ready.isEmpty
            && quotes.isEmpty
    }

    /// The assistant's machine (the hub's unless set otherwise): files and videos go to its temp directory. Health's is
    /// the default manager's.
    var launcherMachine: String {
        usesDefaultManager ? model.healthMachineID : model.assistantConfig?.machineID ?? model.hubMachineID
    }

    var machine: MachineRef { model.hubRef(launcherMachine) }

    var starterManager: String? {
        usesDefaultManager ? nil : model.api(machine.group)?.currentAssistantSettings().managerID
    }

    /// The pictures a message here may carry (the hub's, #12973).
    var limits: ImageLimits { model.imageLimits(machine.group) }

    var offersRoleMentions: Bool {
        model.collaborationRolesEnabled(in: machine.group, manager: starterManager)
    }

    var dictationRequest: DictationRequest? {
        uploadDest == nil && space == nil ? model.dictationRequest : nil
    }

    func takeDictation(_ request: DictationRequest) -> Bool {
        model.takeDictationRequest(request, uploadDest: uploadDest)
    }

    /// The launcher a new conversation starts with (the user's pick, else the one in Persona settings), or nil while
    /// settings are not known (#4200): no name is made up, and requests omit the field so the hub picks its default.
    func currentLauncher(picked: String?) -> String? {
        picked ?? (usesDefaultManager ? model.healthLauncherSetting : model.starterLauncherSetting)
    }

    /// Maps the machine's launchers into `PromptModel` rows; falls back to the current launcher alone until loaded.
    nonisolated static func promptModels(launchers: [Launcher], currentLauncher: String?) -> [PromptModel] {
        let list = launchers.map {
            PromptModel(id: $0.name, name: $0.name, tag: SessionModes.gptModelName($0.model) ?? Fmt.model($0.model) ?? "")
        }
        guard list.isEmpty, let currentLauncher else { return list }
        return [PromptModel(id: currentLauncher, name: currentLauncher, tag: "")]
    }

    func resolvedPlaceholder(_ explicit: String?, ellipsis: Bool) -> String {
        if let explicit { return explicit }
        return ellipsis
            ? String(localized: "Ask \(model.assistantShownName)…")
            : String(localized: "Ask \(model.assistantShownName)")
    }

    func addImage(_ img: UIImage) {
        StarterAttachmentHost.addImage(img, draft: draft, machine: machine, limits: limits, uploadDest: uploadDest, model: model)
    }

    func attachmentHost(pickers: Binding<StarterPickerState>, focused: Binding<Bool>) -> StarterAttachmentHost {
        StarterAttachmentHost(
            draft: draft,
            machine: machine,
            uploadDest: uploadDest,
            space: space,
            showPhotos: pickers.showPhotos,
            showFiles: pickers.showFiles,
            showCamera: pickers.showCamera,
            showScan: pickers.showScan,
            moduleSheet: pickers.moduleSheet,
            picks: pickers.picks,
            focused: focused
        )
    }
}

/// Composer for a conversation that does not exist yet, sent through `send` (it starts the conversation). In the shell
/// it is a conversation's composer (#3805): `ShellComposerBar`, the iPhone's attach panel on a tap of + and its menu on
/// touch and hold (#3225), the iPad's + menu, and the same attachment rows (`AttachMenuSection.common`). What differs is what a
/// conversation that is not there yet cannot have: it keeps its text, quotes and attachments in `StarterDraft`, picks the
/// launcher, mode and effort to start with (`StarterModesMenu`), and its phone icon opens the conversation for the call
/// (`call`, docs/assistant/voice.md 6.14): Persona's own new conversation only, where the hub takes a call. Elsewhere
/// (Health, the Mac, visionOS) the chat's input line (`ComposerRow`).
struct StarterComposer: View {
    @Environment(AppModel.self) private var model
    var disabled: Bool
    /// The shell's composer (docs/apple/ios.md「New shell」): the launcher, mode and effort are in its gauge menu.
    var shell: ShellModes? = nil
    /// The field's hint; nil: Ask <Persona's name>… (Health has its own).
    var placeholder: String? = nil
    /// Where picked files land on the assistant's machine: "health" for Health's reports/ (docs/assistant/health.md「Checkup reports」).
    var uploadDest: String? = nil
    /// A domain space's new conversation (#13500): its own draft, and the default manager's machine and launcher, as
    /// Health's. nil: the assistant's own.
    var space: String? = nil
    /// The main conversation cannot answer yet (docs/assistant/onboarding.md 4.4): send goes to what is missing, the draft stays.
    var gate: SendGate? = nil
    /// The cleared main conversation (#5100): `/clear` is listed and does nothing. It never starts the new chat.
    var offersClear = false
    /// The phone icon's call (docs/assistant/voice.md 6.14): Persona's new conversation, and its main page before there
    /// is a main conversation, open the conversation for it. nil (Health, a space): no phone icon.
    var call: StarterCall? = nil
    var send: (String, [ImagePayload]) -> Void

    struct ShellModes {
        @Binding var launcher: String?
        /// The model picked under `launcher` (#11472); nil: its default entry, or nothing picked (Main chat's default).
        @Binding var launcherModel: String?
        @Binding var mode: String
        @Binding var effort: String
        /// Health's new conversation (#3825): with none picked, the launcher is Health's (the default manager's).
        var health = false
    }

    @State private var starterModels = AssistantStarterModels()
    @State private var pickers = StarterPickerState()
    #if os(iOS)
    /// Add as Context › (#3721): the kind whose picker is open.
    @State private var contextPick: ContextPickKind?
    #endif
    @State private var declarations = ExtensionTextContributions()
    #if os(iOS)
    /// The iPhone's 「+」 panel (`AttachSheet`), as in a conversation.
    @State private var attachPanel = AttachPanel()
    @State private var mentionFilter: MentionSource.Filter?
    #endif
    /// The @ list's hardware keys, and the @word it was put away for (Escape, a swipe down; `MentionMenuKeys`).
    @State private var mentionKeys = MentionMenuKeys()
    /// Escape dismissed the open "/" list while keeping focus in the box.
    @State private var slashDismissed = false
    /// The skills a conversation started here can use, for the "/" list (#6171), read while it is up.
    @State private var skillPicks = SkillPicks()
    @State private var selection: TextSelection?
    @FocusState private var fieldFocused: Bool
    #if os(iOS)
    @State private var shellFocused = false
    private var focused: Bool {
        get { shell != nil ? shellFocused : fieldFocused }
        nonmutating set {
            if shell != nil { shellFocused = newValue } else { fieldFocused = newValue }
        }
    }
    #else
    private var focused: Bool {
        get { fieldFocused }
        nonmutating set { fieldFocused = newValue }
    }
    #endif
    @Environment(\.scenePhase) private var phase

    private var host: StarterDraftHost { StarterDraftHost(model: model, space: space, uploadDest: uploadDest) }
    private var draft: StarterDraft { host.draft }
    private var defaultManager: Bool { host.usesDefaultManager }
    private var text: String {
        get { host.text }
        nonmutating set { host.text = newValue }
    }
    private var images: [(UIImage, ImagePayload)] {
        get { host.images }
        nonmutating set { host.images = newValue }
    }
    /// Sessions picked in the @ list (#2319), quoted at the top of the shell's composer.
    private var quotes: [ContextRef] {
        get { host.quotes }
        nonmutating set { host.quotes = newValue }
    }
    /// The draft as the field edits it; a hardware Return or Tab typed right after the open @ list's word picks its row
    /// (`MentionMenuKeys.takesTypedPick`).
    private var textBinding: Binding<String> {
        Binding(get: { text }, set: { new in
            if mentionKeys.takesTypedPick(from: text, to: new, hardware: MentionMenuKeys.hardwareKeyboard,
                                          composing: TypedText.composingFocused, keyHeld: MentionMenuKeys.lineBreakKeyHeld) {
                MentionTypedPick.restoreField(text, over: new)
                return
            }
            text = new
        })
    }
    private var quotesBinding: Binding<[ContextRef]> { host.quotesBinding }
    private var files: FileAttachments { host.files }
    private var videos: VideoAttachments { host.videos }

    private var canSend: Bool {
        !disabled && !draft.held.busy && !host.isEmpty
    }

    /// What a send from the composer does (its ↑, ⏎, dictation's ↑, the + panel's Send).
    nonisolated enum Submit: Equatable, Sendable {
        /// The page is held (a start under way, an offline assistant): nothing goes and the draft stays.
        case wait
        /// `/clear` on the cleared main conversation: the draft goes, nothing is sent.
        case clearCommand
        /// The main conversation cannot answer yet: Send goes to what is missing, the draft stays.
        case gate
        /// Nothing to send yet (an upload under way, an empty draft).
        case nothing
        case send
    }

    /// `disabled` first: dictation's ↑ and the + panel's Send reach here without the composer's own button, and a draft
    /// sent while the page is held was cleared and then dropped by the page's start (#31254 review).
    nonisolated static func submitting(disabled: Bool, clearCommand: Bool, gated: Bool, busy: Bool, empty: Bool) -> Submit {
        if disabled { return .wait }
        if clearCommand { return .clearCommand }
        if gated { return .gate }
        if busy || empty { return .nothing }
        return .send
    }

    private func submit() {
        let t = text.trimmingCharacters(in: .whitespacesAndNewlines)
        let ready = draft.held.ready
        // Nothing to send: a second ⏎ on the Mac before the field redraws (#785) would start an empty conversation.
        switch Self.submitting(disabled: disabled, clearCommand: offersClear && MainClearCommand.isCommand(t, attachments: host.attachedCount),
                               gated: gate != nil, busy: draft.held.busy,
                               empty: t.isEmpty && images.isEmpty && ready.isEmpty && quotes.isEmpty) {
        case .wait, .nothing:
            return
        case .clearCommand:
            selection = nil
            text = ""
            return
        case .gate:
            gate?.action() // nothing goes and nothing is queued: the draft stays
            return
        case .send:
            break
        }
        // The keyboard goes down with the send: the conversation that takes over has a field of its own, and the keyboard
        // coming back up and going down again on the way moved the first message up and down with it (#1911).
        focused = false
        if let shell { shell.effort = starterModels.retained(shell.effort, source: effortSource) }
        send(draft.message(t, files: ready), images.map(\.1))
        selection = nil
        draft.sent()
    }

    #if os(iOS)
    private var composerPlacement: UIPlacementProjection? {
        model.link(host.machine.group)?.composerShellPlacements.composer
    }

    /// The attachment menu on iPhone (touch and hold) and on iPad (tap).
    private var attachMenuSections: [AttachMenuSection] {
        var sections = AttachMenuSection.common(camera: CameraPicker.isAvailable ? { pickers.showCamera = true } : nil,
                                                scan: DocumentScanner.isAvailable ? { pickers.showScan = true } : nil,
                                                modules: Modules.registry.composerActions, open: { pickers.moduleSheet = $0 }, placement: composerPlacement, mention: reference,
                                                context: { contextPick = $0 })
        if let prompts = AttachMenuSection.prompts(declarations.prompts, placement: composerPlacement, fill: { prompt in
            text = ExtensionTextContributions.filling(prompt)
            selection = TextSelection(insertionPoint: text.endIndex)
            focused = true
        }) {
            sections.append(prompts)
        }
        return sections
    }
    #endif

    /// The iPhone's tap on + in the shell's composer; nil on the iPad (its + is the menu) and for the input line.
    private var attachOpener: ((CGRect) -> Void)? {
        #if os(iOS)
        shell == nil ? nil : attachPanel.opener(focused: Binding(get: { focused }, set: { focused = $0 }))
        #else
        nil
        #endif
    }

    #if os(iOS)
    private var attachHost: AttachSheetHost {
        let host = self.host
        // past the hub's pictures a pick goes as a file (`add`), so the panel takes as many as the files have room for too
        return AttachSheetHost(panel: attachPanel, caption: textBinding,
                               photoRoom: host.limits.roomLeft(holding: images.count) + max(0, FileAttachments.most - files.items.count),
                               videoRoom: max(0, VideoAttachments.most - videos.items.count),
                               camera: CameraPicker.isAvailable ? { pickers.showCamera = true } : nil,
                               scan: DocumentScanner.isAvailable ? { pickers.showScan = true } : nil,
                               files: { pickers.showFiles = true }, placement: composerPlacement, allPhotos: { pickers.showPhotos = true },
                               reference: { action in
                                   switch action {
                                   case .pick(let kind): contextPick = kind
                                   default: reference(action)
                                   }
                               }) { outcome in
            switch outcome {
            case .then(let picks, let action):
                Task { await draft.held.addPicked(picks, machine: host.machine, model: model, limits: host.limits, dest: uploadDest) }
                action()
            case .closed(let picks):
                Task { await draft.held.addPicked(picks, machine: host.machine, model: model, limits: host.limits, dest: uploadDest) }
            case .send(let picks):
                Task {
                    await draft.held.addPicked(picks, machine: host.machine, model: model, limits: host.limits, dest: uploadDest)
                    submit() // the gate first, as the box's Send
                }
            }
        }
    }
    #endif

    /// The `@word` before the caret, for the @ list (#2319), while the composer has the keyboard.
    private var mentionToken: MentionToken? {
        guard focused, !disabled, shell != nil || host.offersRoleMentions else { return nil }
        if TypedText.composingFocused { return nil } // Pinyin still marked: the list waits for the confirmed words
        return MentionToken.at(text, selection: selection)
    }

    /// The @word whose list is up, unless Escape or a swipe down put it away (`MentionMenuKeys`).
    private var mentionShown: MentionToken? {
        mentionToken.flatMap { mentionKeys.shows($0) ? $0 : nil }
    }

    /// The field's ↑ ↓ Return and Escape while the @ list is up, or Escape while the "/" list is up.
    private var mentionListKeys: ComposerListKeys? {
        mentionShown.map { ComposerListKeys(keys: mentionKeys, token: $0) }
    }

    /// The "/" list: the cleared main conversation's `/clear` (#5100), the saved prompts, then the skills a conversation
    /// started here can use, for "/" alone too (#6171). Nothing here runs unless the draft starts with "/"; while the
    /// keyboard still composes (Pinyin's letters) the list follows the confirmed word.
    private var slashList: SlashList {
        guard focused, !slashDismissed, text.first == "/" else { return .closed }
        let draft = TypedText.confirmedFocused ?? text
        guard let query = SlashMenuRow.query(draft) else { return .closed }
        let base = SlashMenuRow.matching(draft, in: (offersClear ? [SlashMenuRow.clear] : []) + savedPromptRows)
        let skills = skillSource != nil
            ? SlashList.Skills(phase: skillPicks.phase, matching: skillPicks.ranked(query), bare: true, complete: skillPicks.complete)
            : nil
        return SlashList.make(base: base, query: query, skills: skills)
    }

    /// The catalog to read while the "/" list is up: once each time it opens, never per keystroke.
    private var slashSkillRequest: SkillSource? {
        guard focused, !slashDismissed, text.first == "/" else { return nil }
        return skillSource
    }

    /// A "/" row picked: `/clear` does nothing here (the box empties), a saved prompt's text goes in the box, a skill
    /// over it (#6171).
    private func pickSlash(_ row: SlashMenuRow) {
        if let skill = row.skill {
            if let updated = ContextRef.addingMention(.skill(skill), to: quotes) { quotes = updated }
            text = ""
        } else if row.savedID != nil {
            text = row.text
            // A saved prompt that is itself one "/word" would open the list on it again.
            if SlashMenuRow.query(text) != nil { slashDismissed = true }
        } else {
            text = ""
        }
        selection = TextSelection(insertionPoint: text.endIndex)
    }

    private var activeListKeys: ComposerListKeys? {
        if let mentionListKeys { return mentionListKeys }
        guard !slashList.isEmpty else { return nil }
        return ComposerListKeys(dismissID: "slash") {
            withAnimation(Theme.Motion.standard) { slashDismissed = true }
        }
    }

    /// A new conversation has no files or folder yet: Persona's workspaces, the other sessions, and what a typed
    /// absolute or ~ path lists on the assistant's machine. Health and the frozen Mac/visionOS starters keep theirs.
    private var mentionSource: MentionSource {
        #if os(iOS)
        let filter = mentionFilter
        #else
        let filter: MentionSource.Filter? = nil
        #endif
        return MentionSource(machine: host.machine, workspaces: filter == nil && offersWorkspaceMentions,
                             roles: filter == nil && host.offersRoleMentions, rolesOnly: shell == nil,
                             directions: filter == nil && shell != nil && offersWorkspaceMentions ? .init(manager: host.starterManager) : nil,
                             filter: filter, skills: filter == nil && shell != nil ? skillSource : nil)
    }

    /// Where a new conversation's skills come from (#6171): the assistant's computer on the launcher picked here (none:
    /// the one the hub would start with), as `GET /api/v1/assistant/skills` resolves them for a start. Persona's own new
    /// conversation on the iPhone and iPad; Health's and a space's start elsewhere and list none.
    private var skillSource: SkillSource? {
        #if os(iOS)
        guard !defaultManager, shell != nil else { return nil }
        return SkillSource(route: .assistant(machine: host.machine, session: nil, launcher: shell?.launcher), manager: host.starterManager)
        #else
        return nil
        #endif
    }

    /// The current assistant's saved prompts (#9436) for the "/" list, as a conversation of its lists them.
    private var savedPromptRows: [SlashMenuRow] {
        #if os(iOS)
        guard skillSource != nil else { return [] }
        let store = SavedPromptStore.shared
        if store.placementManager != nil, store.placementManager != model.promptPlacementManager { return [] }
        let projection = store.placements.projection
        return store.prompts.filter { SavedPromptPlacement.visibility($0.id, in: projection) != .hidden }.map(SlashMenuRow.saved)
        #else
        return []
        #endif
    }

    private var offersWorkspaceMentions: Bool {
        #if os(iOS)
        return uploadDest == nil && space == nil
        #else
        return false
        #endif
    }

    #if os(iOS)
    private func reference(_ action: AttachContextAction) {
        typeMention()
        mentionFilter = action.filter
    }
    #endif

    private func typeMention() {
        #if os(iOS)
        mentionFilter = nil
        #endif
        let caret = focused ? PathInsert.range(selection, in: text)?.lowerBound : nil // an unfocused field's is stale
        let r = MentionToken.typing(in: text, caret: caret ?? text.utf16.count)
        text = r.text
        selection = .cursor(utf16: r.caret, in: text)
        focused = true
    }

    private var effortSource: String {
        AssistantStarterModels.source(host.machine, launcher: shell?.launcher, model: shell?.launcherModel,
                                      fallback: shell.flatMap { model.launcherSetting($0) },
                                      manager: host.starterManager, revision: model.assistantLauncherRequestRevision)
    }

    /// The phone icon (docs/assistant/voice.md 6.14): where the page opens the conversation for a call and the hub
    /// takes one (the voice module's `offersStarterCall`), and nothing holds the page (`offersCall`). Its tap shows
    /// "Calling…" at once; the keyboard goes down.
    private var voiceEntry: (() -> Void)? {
        #if os(iOS)
        guard ComposerActionPlacement.voiceCall.shows(in: composerPlacement) || PersonaCalls.shared.ownerInProgress else { return nil }
        #endif
        guard let call, let voice = model.voice,
              Self.offersCall(call: true, disabled: disabled, gated: gate != nil, hubTakesCall: voice.offersStarterCall(group: call.group))
        else { return nil }
        return {
            focused = false
            voice.startFromStarter(call)
        }
    }

    /// Whether the new conversation's composer shows the phone icon: the page passes a call (Persona's own new
    /// conversation, not Health's or a space's), nothing holds the page (a start under way, an offline assistant:
    /// `disabled`), the main conversation can answer (no setup gate: its Send goes to what is missing first, and so
    /// would a call), and the hub takes a call.
    nonisolated static func offersCall(call: Bool, disabled: Bool, gated: Bool, hubTakesCall: Bool) -> Bool {
        call && !disabled && !gated && hubTakesCall
    }

    /// A PhotosPicker inside a Menu never presents (the menu dismisses first): the buttons present it from here.
    @ViewBuilder private var attachments: some View {
        Button { pickers.showPhotos = true } label: { Label("Photos", systemImage: Theme.Icon.photos) }
        Button { pickers.showFiles = true } label: { Label("Files", systemImage: Theme.Icon.file) }
        if shell != nil { // the @ list is the shell composer's (#2319)
            Button { typeMention() } label: { Label("Mention a File or Session", systemImage: Theme.Icon.mention).lineLimit(1) }
                .accessibilityIdentifier("composer-menu-mention")
        }
    }

    private var pickersModifier: StarterComposerPickersModifier {
        #if os(iOS)
        StarterComposerPickersModifier(
            host: host,
            pickers: $pickers,
            focused: Binding(get: { focused }, set: { focused = $0 }),
            hasShell: shell != nil,
            phase: phase,
            declarations: declarations,
            attachHost: attachHost,
            attachOpenerPresent: attachOpener != nil,
            mentionTokenPresent: mentionToken != nil,
            mentionFilter: $mentionFilter,
            contextPick: $contextPick,
            quotes: quotesBinding
        )
        #else
        StarterComposerPickersModifier(
            host: host,
            pickers: $pickers,
            focused: Binding(get: { focused }, set: { focused = $0 }),
            hasShell: shell != nil,
            phase: phase,
            declarations: declarations
        )
        #endif
    }

    var body: some View {
        composerStack
            .modifier(pickersModifier)
            .modifier(StarterComposerObserversModifier(
                hasShell: shell != nil,
                shellLauncher: shell?.launcher,
                slashListEmpty: slashList.isEmpty,
                mentionShownNil: mentionShown == nil,
                mentionTokenStart: mentionToken?.start,
                slashSkillRequest: slashSkillRequest,
                skillPicks: skillPicks,
                mentionKeys: mentionKeys,
                quotes: quotesBinding,
                text: Binding(get: { text }, set: { text = $0 }),
                selection: $selection,
                focused: Binding(get: { focused }, set: { focused = $0 }),
                slashDismissed: $slashDismissed,
                call: call,
                phase: phase
            ))
    }

    private var composerStack: some View {
        VStack(spacing: Theme.Space.s) {
            StarterAttachmentsStrip(draft: draft)
            if let token = mentionShown {
                ComposerMentionMenu(token: token, text: textBinding, selection: $selection, source: mentionSource, keys: mentionKeys) { ref in
                    if let updated = ContextRef.addingMention(ref, to: quotes) { quotes = updated }
                }
                .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            let slash = slashList
            if !slash.isEmpty {
                SlashMenu(rows: slash.rows, status: slash.status, dismiss: { withAnimation(Theme.Motion.standard) { slashDismissed = true } }) {
                    pickSlash($0)
                }
                .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            if shell != nil, let call, let dialing = model.voice?.starterDialing(page: call.page) {
                // The iPad's call from here: "Calling…" in the composer's place while the conversation opens.
                dialing
                    .transition(.opacity)
            } else if let shell {
                ShellComposerBar(placeholder: host.resolvedPlaceholder(placeholder, ellipsis: false),
                                 showsFieldHoldPrompt: placeholder == nil, text: textBinding, selection: $selection,
                                 focused: {
                                     #if os(iOS)
                                     $shellFocused
                                     #else
                                     $fieldFocused
                                     #endif
                                 }(),
                                 canSend: canSend, hasAttachments: host.hasAttachments,
                                 voice: voiceEntry, voiceLabel: call.flatMap { model.voice?.starterIconLabel(group: $0.group) }, sendPaused: disabled,
                                 modesTitle: StarterModesMenu.title(modes: shell, launchers: starterModels.launchers, mainDefault: starterModels.mainDefault, model: model),
                                 quotes: quotesBinding, gate: gate, openAttach: attachOpener,
                                 dictationRequest: host.dictationRequest,
                                 takeDictation: host.takeDictation,
                                 pasteImage: host.addImage, send: submit) {
                    #if os(iOS)
                    // As a conversation's + (#3225): the iPhone's touch and hold, the iPad's tap with Photos and Files first.
                    let filesPlacement = composerPlacement?.deviceVisibility(of: ComposerActionPlacement.attachLocal.id)
                    if attachOpener == nil || filesPlacement == .more {
                        Section {
                            if attachOpener == nil {
                                Button { pickers.showPhotos = true } label: { Label("Photos", systemImage: Theme.Icon.photos) }
                            }
                            if filesPlacement == nil || filesPlacement == .more {
                                Button { pickers.showFiles = true } label: { Label("Files", systemImage: Theme.Icon.file) }
                                    .accessibilityIdentifier("composer-menu-files")
                            }
                        }
                    }
                    AttachMenuItems(sections: attachMenuSections)
                    #else
                    attachments
                    #endif
                } modes: {
                    StarterModesMenu(modes: shell, starter: starterModels, efforts: starterModels.options(for: effortSource),
                                     listsSource: effortSource) {
                        Task { await starterModels.loadLists(host.machine, manager: host.starterManager, revision: model.assistantLauncherRequestRevision) }
                    }
                } top: {
                    #if os(iOS)
                    ComposerAttachmentShortcuts(placement: composerPlacement, files: { pickers.showFiles = true }, mention: reference)
                    #endif
                }
                #if os(iOS)
                .modifier(StarterPhoneEffort(modes: shell, starter: starterModels, disabled: disabled, gated: gate != nil,
                                             source: { effortSource }))
                .environment(\.composerPlacement, composerPlacement)
                #endif
                .environment(\.composerListKeys, activeListKeys)
                .task(id: effortSource) {
                    if await starterModels.load(host.machine, launcher: shell.launcher, model: shell.launcherModel, fallback: model.launcherSetting(shell),
                                                manager: host.starterManager, revision: model.assistantLauncherRequestRevision) {
                        shell.effort = starterModels.retained(shell.effort, source: effortSource)
                    }
                    // The menu's model rows under each launcher (#11472); sending never waits for them.
                    await starterModels.loadLists(host.machine, manager: host.starterManager, revision: model.assistantLauncherRequestRevision)
                }
            } else {
                ComposerRow(placeholder: host.resolvedPlaceholder(placeholder, ellipsis: true), text: textBinding, selection: $selection, focused: $fieldFocused, canSend: canSend,
                            send: submit, gate: gate, pasteImage: host.addImage) {
                    attachments
                }
            }
        }
    }
}

/// Concrete `ViewModifier` hosting `StarterComposer`'s pickers, capture sheets, and extension prompt declarations,
/// isolating its SwiftUI body stack frame without `AnyView`.
private struct StarterComposerPickersModifier: ViewModifier {
    @Environment(AppModel.self) private var model
    let host: StarterDraftHost
    @Binding var pickers: StarterPickerState
    var focused: Binding<Bool>
    let hasShell: Bool
    let phase: ScenePhase
    let declarations: ExtensionTextContributions
    #if os(iOS)
    let attachHost: AttachSheetHost
    let attachOpenerPresent: Bool
    let mentionTokenPresent: Bool
    @Binding var mentionFilter: MentionSource.Filter?
    @Binding var contextPick: ContextPickKind?
    var quotes: Binding<[ContextRef]>
    #endif

    func body(content: Content) -> some View {
        content
            .modifier(host.attachmentHost(pickers: $pickers, focused: focused))
            #if os(iOS)
            .modifier(attachHost)
            .onChange(of: mentionTokenPresent) { _, open in
                if !open { mentionFilter = nil }
            }
            // The Photos library warmed off the main thread, as a conversation's composer does (#4250).
            .task { if attachOpenerPresent { AttachLibrary.prewarm() } }
            .sheet(item: $contextPick) { kind in
                ContextPickerSheet(kind: kind) { ref in
                    if !quotes.wrappedValue.contains(where: { $0.title == ref.title && $0.text == ref.text }) {
                        quotes.wrappedValue.append(ref)
                    }
                }
            }
            // The hub's extensions' prompts for the shell's + list, as a conversation's composer reads them.
            .tabActiveTask(id: ExtensionTextSource(group: model.hubGroup, features: model.features(model.hubGroup),
                                                   hub: model.api(model.hubGroup)?.config.url.absoluteString, active: phase == .active && hasShell)) {
                guard phase == .active, hasShell else { return }
                await declarations.refreshWhileActive(api: model.api(model.hubGroup))
            }
            #endif
    }
}

/// Concrete `ViewModifier` hosting `StarterComposer`'s slash/mention/voice observers without `AnyView`.
private struct StarterComposerObserversModifier: ViewModifier {
    @Environment(AppModel.self) private var model
    let hasShell: Bool
    let shellLauncher: String?
    let slashListEmpty: Bool
    let mentionShownNil: Bool
    let mentionTokenStart: Int?
    let slashSkillRequest: SkillSource?
    let skillPicks: SkillPicks
    let mentionKeys: MentionMenuKeys
    var quotes: Binding<[ContextRef]>
    var text: Binding<String>
    @Binding var selection: TextSelection?
    var focused: Binding<Bool>
    @Binding var slashDismissed: Bool
    let call: StarterCall?
    let phase: ScenePhase

    func body(content: Content) -> some View {
        content
            .animation(Theme.Motion.standard, value: slashListEmpty)
            .animation(Theme.Motion.standard, value: mentionShownNil)
            // The skills, read each time the "/" list opens (#6171); an answer after it closed changes nothing.
            .task(id: slashSkillRequest) {
                guard let request = slashSkillRequest else { return }
                await skillPicks.load(request, api: model.api(request.group), cache: model.link(request.group)?.skillCatalogs)
            }
            // Skills picked for one launcher are another's no longer (the hub would refuse them on send): another launcher
            // takes them off, and says so.
            .onChange(of: shellLauncher) { _, _ in
                guard quotes.wrappedValue.contains(where: { $0.kind == ContextRef.skillKind }) else { return }
                withAnimation(Theme.Motion.state) { quotes.wrappedValue.removeAll { $0.kind == ContextRef.skillKind } }
                model.toast = Toast(String(localized: "Switched models, so the picked skills were removed",
                                           comment: "New conversation: another model was picked, and the skills picked for the old one came off the message"))
            }
            .onChange(of: mentionTokenStart) { _, start in
                if !TypedText.composingFocused { mentionKeys.follow(start) } // marked text keeps a list put away, away
            }
            .onChange(of: text.wrappedValue.hasPrefix("/")) { _, hasSlash in
                if !hasSlash, slashDismissed { slashDismissed = false }
            }
            .onChange(of: focused.wrappedValue) { _, isFocused in
                if !isFocused, slashDismissed { slashDismissed = false }
            }
            .preference(key: MentionMenuOpen.self, value: !mentionShownNil || !slashListEmpty)
            // The phone icon's side: the hub asked about voice while the page is in front, and why a call from here did not
            // start (docs/assistant/voice.md 6.14).
            .background { if let call { model.voice?.starterSupport(call, active: phase == .active) } }
            #if DEBUG
            .task { // `-openMentionMenu YES`: "@" with the keyboard up and its list open (#2319, screenshots)
                guard hasShell, let draft = UserDefaults.standard.string(forKey: "openMentionMenu") else { return }
                try? await Task.sleep(for: .seconds(4))
                let value = draft.hasPrefix("@") ? draft : "@"
                text.wrappedValue = value
                selection = .cursor(utf16: value.utf16.count, in: value)
                focused.wrappedValue = true
            }
            .task { // `-openSlashMenu YES`: "/" with the keyboard up and its list open (#6171, screenshots); `/re`: that draft
                guard hasShell, let draft = UserDefaults.standard.string(forKey: "openSlashMenu") else { return }
                try? await Task.sleep(for: .seconds(4))
                let value = draft.hasPrefix("/") ? draft : "/"
                text.wrappedValue = value
                selection = .cursor(utf16: value.utf16.count, in: value)
                focused.wrappedValue = true
            }
            #endif
    }
}

/// The BeautifulUI style's composer for a conversation that does not exist yet: the prompt bar (`PromptComposer`) with its own text,
/// sent through `send` (it starts the conversation). Its model menu is the launcher the conversation starts with.
struct BeautifulStarterComposer: View {
    @Environment(AppModel.self) private var model
    var disabled: Bool
    @Binding var launcher: String?
    /// The field's hint; nil: Ask <Persona's name>… (Health has its own).
    var placeholder: String? = nil
    /// Where picked files land on the assistant's machine: "health" for Health's reports/ (docs/assistant/health.md「Checkup reports」).
    var uploadDest: String? = nil
    /// A domain space's new conversation (#13500): its own draft, and the default manager's machine and launcher, as
    /// Health's. nil: the assistant's own.
    var space: String? = nil
    /// The main conversation cannot answer yet: send goes to what is missing, the draft stays (the card says what).
    var gate: SendGate? = nil
    /// The cleared main conversation (#5100): `/clear` is listed and does nothing.
    var offersClear = false
    var send: (String, [ImagePayload]) -> Void
    @State private var pickers = StarterPickerState()
    @State private var launchers: [Launcher] = []
    @State private var selection: TextSelection?
    @FocusState private var focused: Bool

    private var host: StarterDraftHost { StarterDraftHost(model: model, space: space, uploadDest: uploadDest) }
    private var currentLauncher: String? { host.currentLauncher(picked: launcher) }

    private var attachSources: [PromptSource] {
        #if os(iOS)
        let canScan = DocumentScanner.isAvailable
        #else
        let canScan = false
        #endif
        return PromptItems.attachments(
            camera: CameraPicker.isAvailable,
            scan: canScan,
            modules: Modules.registry.composerActions
        )
    }

    var body: some View {
        let host = self.host
        let draft = host.draft
        let activeLauncher = currentLauncher
        return VStack(spacing: Theme.Space.s) {
            if activeLauncher == nil { StarterLauncherStatus() }
            StarterAttachmentsStrip(draft: draft)
            PromptComposer(placeholder: host.resolvedPlaceholder(placeholder, ellipsis: true), text: host.textBinding, selection: $selection, focused: $focused,
                           hasAttachments: host.hasAttachments, disabled: disabled,
                           attach: attachSources,
                           offersRoles: host.offersRoleMentions,
                           mentions: { PromptItems.sessions(model.sessionsNow, except: nil) },
                           commands: offersClear ? [PromptCommand("/clear", detail: String(localized: "Clear the chat and start over"))] : [],
                           models: StarterDraftHost.promptModels(launchers: launchers, currentLauncher: activeLauncher),
                           modelID: activeLauncher ?? "",
                           pickModel: { id in
                               launcher = id
                               Haptics.tap()
                           },
                           onAttach: { source in
                               if let action = Modules.registry.composerAction(id: source.id) { pickers.moduleSheet = action; return }
                               switch source.id {
                               case "photo": pickers.showPhotos = true
                               case "camera": pickers.showCamera = true
                               case "scan": pickers.showScan = true
                               default: pickers.showFiles = true
                               }
                           },
                           onMention: { source in
                               guard let ref = PromptItems.quote(source, in: model.sessionsNow) else { return false }
                               host.quotes.append(ref)
                               return true
                           },
                           onCommand: { command in
                               guard offersClear, command.name == MainClearCommand.word else { return false }
                               host.text = ""
                               return true
                           },
                           quotes: host.quotesBinding,
                           dictationRequest: host.dictationRequest,
                           takeDictation: host.takeDictation,
                           pasteImage: host.addImage,
                           send: {
                               let typed = host.text
                               let t = typed.trimmingCharacters(in: .whitespacesAndNewlines)
                               if offersClear, MainClearCommand.isCommand(t, attachments: host.attachedCount) {
                                   selection = nil
                                   host.text = ""
                                   return
                               }
                               if let gate { // the bar clears the box right after this: put the draft back
                                   gate.action()
                                   Task { host.text = typed }
                                   return
                               }
                               if draft.held.busy { // nothing goes; the bar clears the box right after this, so it is put back
                                   model.toast = Toast(draft.held.waitNote)
                                   Task { host.text = typed }
                                   return
                               }
                               send(draft.message(t, files: draft.held.ready), host.images.map(\.1))
                               selection = nil
                               draft.sent()
                           })
        }
        // Again once the hub is paired: on a fresh launch the first try runs before there is one.
        .task(id: "\(host.machine.path)|\(model.assistantLauncherRequestRevision)") {
            let api = model.api(host.machine.group)
            let scoped = host.usesDefaultManager ? api?.manager(nil) : api
            if let answer = try? await model.assistantLaunchers(host.machine, using: scoped), !Task.isCancelled {
                launchers = answer.launchers.filter(\.runsAssistant)
            }
        }
        .modifier(host.attachmentHost(pickers: $pickers, focused: Binding(get: { focused }, set: { focused = $0 })))
    }
}

/// Model chip on the assistant home page: which launcher the next new conversation starts with. While the Persona
/// settings are not read it shows Reading, and when they cannot be read Couldn't Load Settings with a retry — never a name (#4200).
struct StarterModelChip: View {
    @Environment(AppModel.self) private var model
    @Binding var launcher: String?
    @State private var launchers: [Launcher] = []

    private var current: String? { launcher ?? model.starterLauncherSetting }

    var body: some View {
        if let current {
            Menu {
                ForEach(launchers) { l in
                    Button {
                        launcher = l.name
                        Haptics.tap()
                    } label: {
                        if l.name == current { Label(l.name, systemImage: Theme.Icon.done) } else { Text("\(l.name)  \(SessionModes.gptModelName(l.model) ?? Fmt.model(l.model) ?? "")") }
                    }
                }
            } label: {
                ModeChip(symbol: Theme.Icon.model, text: current, tint: .secondary) // neutral, like the mode and effort chips beside it
            }
            .labelOnlyMenu()
            .task(id: "\(model.assistantConfig?.machineID ?? model.hubMachineID)|\(model.assistantLauncherRequestRevision)") {
                if let answer = try? await model.assistantLaunchers(model.hubRef(model.assistantConfig?.machineID ?? model.hubMachineID)), !Task.isCancelled {
                    launchers = answer.launchers.filter(\.runsAssistant)
                }
            }
        } else {
            StarterLauncherStatus()
        }
    }
}

/// The new-conversation page's model capsule while Persona settings are not known yet (#4200): a spinner with
/// Reading, or Couldn't Load Settings as a button that retries. It never shows a launcher name, and uses the `ModeChip` metrics.
struct StarterLauncherStatus: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        if model.assistantConfigLoadFailed {
            Button {
                Haptics.tap()
                model.retryAssistantLoad()
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    ThemedIcon(Theme.Icon.error)
                    Text(String(localized: "Couldn't Load Settings")).lineLimit(1).minimumScaleFactor(0.8)
                    Text(String(localized: "Retry [Components b8784c]")).lineLimit(1).foregroundStyle(Theme.accent)
                }
                .statusCapsule()
            }
            .buttonStyle(.plain)
            .accessibilityLabel(Text("Couldn't Load Settings"))
            .accessibilityHint(Text("Retry [Components b8784c]"))
        } else {
            HStack(spacing: Theme.Space.xs) {
                ProgressView().controlSize(.mini)
                Text(String(localized: "Reading")).lineLimit(1)
            }
            .statusCapsule()
            .accessibilityLabel(Text("Reading"))
        }
    }
}

private extension View {
    /// The same capsule metrics and ink as a neutral `ModeChip`, for the starter's loading / error states.
    func statusCapsule() -> some View {
        font(Theme.Font.labelMedium)
            .foregroundStyle(Color.primary)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.sm)
            .background(Color.primary.opacity(0.06), in: .capsule)
            .contentShape(.capsule)
    }
}

/// The launcher a new conversation starts with per Persona settings; nil when settings are not known or the hub
/// names none (#4200).
extension AppModel {
    var starterLauncherSetting: String? {
        guard let name = assistantConfig?.launcher, !name.isEmpty else { return nil }
        return name
    }

    /// Health's: the default manager's, whose space it is.
    var healthLauncherSetting: String? {
        guard let name = defaultAssistant?.launcher, !name.isEmpty else { return nil }
        return name
    }

    /// The launcher a new conversation starts with when none is picked: Health's on its page (#3825), else Persona's.
    func launcherSetting(_ modes: StarterComposer.ShellModes) -> String? {
        modes.health ? healthLauncherSetting : starterLauncherSetting
    }
}

/// The shell composer's model menu for a conversation not started yet (#1091): the launcher and, under it, the model it
/// starts with (#11472, the running chat's model sheet and the web's model panel: launchers first, each one's models a
/// level down), the effort and, a level down, the permission mode ("" keeps the launcher's own). With nothing picked the
/// conversation follows Main chat's default and the start names neither launcher nor model.
struct StarterModesMenu: View, Equatable {
    @Environment(AppModel.self) private var model
    var modes: StarterComposer.ShellModes
    var starter: AssistantStarterModels
    var efforts: [SessionModes.Option]
    /// Reads the launchers' model lists that failed again.
    var retryLists: () -> Void = {}
    /// Whose lists `retryLists` reads (`AssistantStarterModels.source`: the computer, manager and settings revision):
    /// an open menu keeps the closure it was made with, so other lists make another menu.
    var listsSource = ""
    /// The picks as they were when this menu was made, for `==`: `modes` reads them through bindings, which always say
    /// what they are now, so an open menu compared through them would never be replaced by one with a new pick. The
    /// composer draws the menu apart and replaces it only when it differs (`ComposerModesMenu`, #29052); what it reads
    /// from the app and `starter` it follows itself.
    private let picks: [String?]

    init(modes: StarterComposer.ShellModes, starter: AssistantStarterModels, efforts: [SessionModes.Option],
         listsSource: String = "", retryLists: @escaping () -> Void = {}) {
        self.modes = modes
        self.starter = starter
        self.efforts = efforts
        self.listsSource = listsSource
        self.retryLists = retryLists
        picks = [modes.launcher, modes.launcherModel, modes.mode, modes.effort, modes.health ? "health" : nil]
    }

    nonisolated static func == (a: Self, b: Self) -> Bool {
        a.starter === b.starter && a.efforts == b.efforts && a.picks == b.picks && a.listsSource == b.listsSource
    }

    /// The button's title: the model the new conversation starts on (Main chat's default with nothing picked, #11472;
    /// the launcher's name when it names none) and the effort picked. While the launcher is not known (#4200) the title
    /// is the status text, not nil — the shell bar draws the button so the menu's Reading / Couldn't Load Settings section
    /// is reachable on the iPhone path.
    @MainActor static func title(modes: StarterComposer.ShellModes, launchers: [Launcher], mainDefault: LauncherDefault? = nil,
                                 model: AppModel) -> SessionModes.ComposerTitle? {
        let effort = SessionModes.effort(modes.effort)?.title
        guard let current = effective(modes: modes, mainDefault: mainDefault, model: model) else {
            return SessionModes.ComposerTitle(model: model.assistantConfigLoadFailed ? String(localized: "Couldn't Load Settings") : String(localized: "Reading"), effort: effort)
        }
        let response = APIClient.LaunchersResponse(launchers: launchers, default: mainDefault, unavailable: nil)
        return SessionModes.composerTitle(model: AssistantModelChoice.displayName(current, response: response), effort: effort)
    }

    /// What the new conversation starts on (`AssistantStarterChoice.effective`); nil while Persona settings are not read.
    @MainActor static func effective(modes: StarterComposer.ShellModes, mainDefault: LauncherDefault?,
                                     model: AppModel) -> AssistantModelChoice.Effective? {
        guard let fallback = modes.launcher ?? model.launcherSetting(modes) else { return nil }
        return AssistantStarterChoice.effective(launcher: modes.launcher, model: modes.launcherModel, fallback: fallback,
                                                mainDefault: mainDefault)
    }

    private var current: AssistantModelChoice.Effective? {
        Self.effective(modes: modes, mainDefault: starter.mainDefault, model: model)
    }

    var body: some View {
        if modes.mode == "bypassPermissions" { // said first, as in a running conversation's menu (SessionModesMenu)
            Section { BypassWarning() }
        }
        if let current {
            if !starter.launchers.isEmpty {
                Section("Model [Assistant View c98e11]") { // the launchers, each one's models a level down (#11472)
                    if current.picked {
                        Button {
                            Haptics.tap()
                            choose(launcher: nil, model: nil)
                        } label: {
                            Label(String(localized: "Follow Main Chat default"), systemImage: Theme.Icon.clearContext)
                        }
                        .accessibilityIdentifier("starterModel.followDefault")
                    }
                    ForEach(starter.launchers) { l in
                        launcherMenu(l, current: current)
                    }
                }
            }
            if !starter.unavailable.isEmpty {
                // What cannot run here, with the hub's reason, as the running chat's model sheet lists them: a menu draws a
                // row that is not a control gray and unselectable, and reads only its first Text, so one carries both lines.
                Section(String(localized: "Unavailable here")) {
                    ForEach(starter.unavailable) { item in
                        Label { Text(verbatim: "\(item.title)\n\(item.reason)") } icon: { ThemedIcon(Theme.Icon.locked) }
                            .accessibilityIdentifier("starterModel.unavailable.\(item.name)")
                    }
                }
            }
        } else {
            // Settings are not read yet: the menu says so (and offers a retry) instead of a launcher name (#4200).
            Section("Model [Assistant View c98e11]") {
                if model.assistantConfigLoadFailed {
                    Button {} label: { Label(String(localized: "Couldn't Load Settings"), systemImage: Theme.Icon.error) }.disabled(true)
                    Button {
                        Haptics.tap()
                        model.retryAssistantLoad()
                    } label: {
                        Label(String(localized: "Retry [Components b8784c]"), systemImage: Theme.Icon.retry)
                    }
                } else {
                    Button {} label: {
                        HStack {
                            Text(String(localized: "Reading"))
                            Spacer()
                            ProgressView()
                        }
                    }
                    .disabled(true)
                }
            }
        }
        Section("Thinking Effort") { // switches, so the title is drawn (#4322, `MenuChoice`)
            MenuChoice(id: "", selected: modes.effort, pick: { modes.effort = $0 }) { Text("Use Launcher's") }
            ForEach(efforts) { o in
                MenuChoice(id: o.id, selected: modes.effort, pick: { modes.effort = $0 }) {
                    Label { Text(o.title); Text(o.detail) } icon: { ThemedIcon(o.symbol) }
                }
            }
        }
        Picker(selection: modes.$mode) {
            Text("Use Launcher's").tag("")
            ForEach(SessionModes.assistantModes) { o in Label { Text(o.title); Text(o.detail) } icon: { ThemedIcon(o.symbol) }.tag(o.id) }
        } label: {
            Label("Permission Mode: \(SessionModes.mode(modes.mode)?.title ?? String(localized: "Use Launcher's"))", systemImage: SessionModes.mode(modes.mode)?.symbol ?? Theme.Icon.askFirst)
        }
        .pickerStyle(.menu)
    }

    /// One launcher: its name and, for the one the conversation starts on, its model; a level down its models as the
    /// running chat's model sheet lists them (`AssistantModelSheet.section`): the catalog's rows with its Default entry,
    /// else the configured model, a lock's reason, Reading models… or Retry.
    private func launcherMenu(_ l: Launcher, current: AssistantModelChoice.Effective) -> some View {
        let list = starter.lists[l.name]
        let models = starter.visibleModels[l.name] ?? []
        let configured = list == nil ? nil : AssistantModelChoice.configuredFallback(l, models: models, locked: list?.locked)
        let aliases = starter.aliases[l.name] ?? [:]
        let selected = AssistantModelChoice.selectedModel(current, launcher: l.name, aliases: aliases, configuredModel: configured?.id)
        let pick = { (row: String) in
            guard let p = AssistantStarterChoice.pick(launcher: l.name, model: row, current: current, aliases: aliases,
                                                      configuredModel: configured?.id,
                                                      configuredIsDefault: configured?.sendsDefault == true) else { return }
            choose(launcher: p.launcher, model: p.model)
        }
        let title = l.displayName.flatMap { $0.isEmpty ? nil : $0 } ?? l.name
        return Menu {
            Group {
                if let configured {
                    // No catalog (a direct API, an older node): its configured model is still a concrete choice; a locked
                    // launcher sends its Default (no model), never an overriding model ID.
                    MenuChoice(id: configured.sendsDefault ? "" : configured.id, selected: selected, pick: pick) {
                        Text(SessionModes.modelName(configured.id) ?? configured.id)
                    }
                } else {
                    if !models.contains(where: \.isDefault) {
                        // The launcher's own default, when its catalog has no Default row (or is not read yet).
                        MenuChoice(id: "", selected: selected, pick: pick) {
                            Text(String(localized: "Default [Prompt Composer 844b8c]"))
                            if let own = l.model.flatMap({ $0.isEmpty || $0 == "默认" ? nil : $0 }) { Text(own) } // i18n-ignore: legacy wire value, never displayed
                        }
                    }
                    ForEach(models) { m in
                        MenuChoice(id: m.isDefault ? "" : m.id, selected: selected, pick: pick) {
                            Text(m.displayName)
                            if let detail = m.detail { Text(detail) }
                        }
                        .accessibilityIdentifier("starterModel.\(l.name).\(m.isDefault ? "default" : m.id)")
                    }
                }
                if let locked = list?.locked {
                    Button {} label: { Label(locked, systemImage: Theme.Icon.locked) }.disabled(true)
                }
                if list == nil {
                    if starter.listFailures.contains(l.name) {
                        Button {
                            Haptics.tap()
                            retryLists()
                        } label: {
                            Label(String(localized: "Retry"), systemImage: Theme.Icon.retry)
                        }
                    } else {
                        Button {} label: { Text(String(localized: "Reading models…")) }.disabled(true)
                    }
                }
            }
        } label: {
            // A submenu's row draws no second line and tints an icon with the accent, unlike the switches' checks: the one
            // the conversation starts on says its model after its name instead.
            if current.launcher == l.name,
               let name = AssistantModelChoice.displayName(current, response: .init(launchers: starter.launchers, default: starter.mainDefault, unavailable: nil)),
               name != title {
                Text(verbatim: "\(title) · \(name)")
            } else {
                Text(title)
            }
        }
        .accessibilityIdentifier("starterModel.\(l.name)")
    }

    /// Keeps the pick for the new conversation (nil, nil: follow Main chat's default again). Another launcher clears the
    /// effort, as before (its levels differ); another model of the same one keeps it while its levels have it (`retained`).
    private func choose(launcher: String?, model picked: String?) {
        let next = launcher ?? starter.mainDefault?.launcher ?? model.launcherSetting(modes)
        if next != current?.launcher { modes.effort = "" }
        modes.launcher = launcher
        modes.launcherModel = picked
    }
}
