import PersonaKit
import PersonaModuleAPI
import PersonaWire
import PhotosUI
import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Concrete `ViewModifier` stages for `Composer.body`.
/// Splitting modifier chains across concrete `ViewModifier` structs keeps Swift type-checking fast (#2539)
/// and Debug stack frames (`MainPagesStackTests`) safely below budget without type erasure.
struct ComposerShellTasksModifier: ViewModifier {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let allowsSend: Bool
    let canPickPermissions: Bool
    let canLoop: Bool
    let contexts: Binding<[ContextRef]>
    let comments: Binding<[MessageComment]>
    @Binding var showPermissions: Bool
    let setDraftAndFocus: (String) -> Void
    let setDraftText: (String) -> Void
    let setFocused: (Bool) -> Void

    func body(content: Content) -> some View {
        content
            .disabled(!allowsSend)
            #if DEBUG
            .task { // `-showSampleQuotes YES`: a page's text and another session quoted over the box (#986, screenshots)
                guard UserDefaults.standard.bool(forKey: "showSampleQuotes") else { return }
                try? await Task.sleep(for: .seconds(3))
                let have = contexts.wrappedValue
                contexts.wrappedValue += ContextRef.samples.filter { s in !have.contains { $0.url == s.url } } // the task may run again
            }
            .task(id: key) { // `-showSampleBackgroundBlockerError YES`: preview an inline refusal on the background-blocker banner (#25101, screenshots)
                guard UserDefaults.standard.bool(forKey: "showSampleBackgroundBlockerError") else { return }
                for _ in 0..<40 where model.session(key)?.undelivered?.contains(where: \.isBackgroundBlocked) != true {
                    try? await Task.sleep(for: .milliseconds(250))
                }
                guard model.session(key)?.undelivered?.contains(where: \.isBackgroundBlocked) == true else { return }
                model.stopBackgroundUndeliveredErrors[key] = UndeliveredMessage.stopBackgroundTasksRefusalMessage(
                    for: APIError(status: 409, message: "unknown method assistant.stop_background_tasks", fields: ["code": "unknown_method"])
                )
            }
            #if os(iOS)
            .task { // `-showSampleComments YES`: a review's two code comments and a page's element over the box (#151, screenshots)
                guard UserDefaults.standard.bool(forKey: "showSampleComments") else { return }
                try? await Task.sleep(for: .seconds(3))
                if comments.wrappedValue.isEmpty { comments.wrappedValue = MessageComment.samples }
            }
            #endif
            .task { // `-openSlashMenu YES`: "/" in the box and its list open, for screenshots; `-openSlashMenu /re`: that draft
                guard let draft = UserDefaults.standard.string(forKey: "openSlashMenu") else { return }
                try? await Task.sleep(for: .seconds(4))
                setDraftAndFocus(draft.hasPrefix("/") ? draft : "/")
            }
            .task { // `-openPermissionModes YES`: the mode list `/permissions` opens (#6513), for screenshots
                guard UserDefaults.standard.bool(forKey: "openPermissionModes") else { return }
                try? await Task.sleep(for: .seconds(4))
                for _ in 0..<20 where !canPickPermissions { try? await Task.sleep(for: .seconds(1)) } // the session list loads
                if canPickPermissions { showPermissions = true }
            }
            .task { // `-openMentionMenu @Sources/`: that draft ("@" for any other value) with the keyboard up and its @ list open (#2319, screenshots)
                guard let draft = UserDefaults.standard.string(forKey: "openMentionMenu") else { return }
                try? await Task.sleep(for: .seconds(4))
                setDraftAndFocus(draft.hasPrefix("@") ? draft : "@")
            }
            .task { // `-showLoopDraft "/loop 10m check CI"`: that draft in the box, with its line (#2601, screenshots)
                guard let draft = UserDefaults.standard.string(forKey: "showLoopDraft") else { return }
                try? await Task.sleep(for: .seconds(4))
                for _ in 0..<20 where !canLoop { try? await Task.sleep(for: .seconds(1)) } // the session list loads
                if canLoop { setDraftText(draft) }
            }
            .task { // `-focusComposer YES`: the keyboard up, for screenshots of the chat while typing
                if UserDefaults.standard.bool(forKey: "focusComposer") {
                    try? await Task.sleep(for: .seconds(6))
                    setFocused(true)
                }
            }
            #endif
    }
}

struct ComposerStateObserversModifier: ViewModifier {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let suggestion: String?
    let slashEmpty: Bool
    let mentionShown: Bool
    let slashSkillRequest: SkillSource?
    let skillPicks: SkillPicks
    let mentionTokenStart: Int?
    let mentionKeys: MentionMenuKeys
    let hasSlashPrefix: Bool
    let focused: Bool
    let isFocusedNow: () -> Bool
    let setFocused: (Bool) -> Void
    @Binding var slashDismissed: Bool
    let onFocus: ((Bool) -> Void)?
    let canClear: Bool
    @Binding var confirmClear: Bool
    #if os(iOS)
    let floatingController: CompactFloatingController?
    #endif

    func body(content: Content) -> some View {
        content
            .animation(Theme.Motion.standard, value: suggestion)
            .animation(Theme.Motion.standard, value: slashEmpty)
            .animation(Theme.Motion.standard, value: !mentionShown)
            .preference(key: MentionMenuOpen.self, value: mentionShown || !slashEmpty)
            // The chat's skills, read each time the "/" list opens (#6171); an answer after it closed changes nothing.
            .task(id: slashSkillRequest) {
                guard let request = slashSkillRequest else { return }
                await skillPicks.load(request, api: model.api(request.group), cache: model.link(request.group)?.skillCatalogs)
            }
            // Another @word, or none (deleted, sent, the keyboard gone): a list put away for the last one opens again.
            .onChange(of: mentionTokenStart) { _, start in
                // Marked text hides the list without ending its @word: a list put away stays away once the words are confirmed.
                if !TypedText.composingFocused { mentionKeys.follow(start) }
            }
            .onChange(of: hasSlashPrefix) { _, hasSlash in
                if !hasSlash, slashDismissed { slashDismissed = false }
            }
            .onChange(of: key) { _, _ in
                mentionKeys.follow(nil)
                if slashDismissed { slashDismissed = false }
            }
            .onChange(of: focused) { _, f in
                if !f, slashDismissed { slashDismissed = false }
                onFocus?(f)
            }
            .onDisappear { if isFocusedNow() { onFocus?(false) } } // gone with the keyboard (a subagent opened, another pane)
            .modifier(CompactionTracking(key: key))
            // A quote (#1058) or Message Persona (#17789) asks for the keyboard. Taken once this chat is in front and the app
            // is active: from a cold launch the field may be laid out before it can be first responder, so it tries briefly.
            .tabActiveTask(id: model.composerFocus == key) {
                guard model.composerFocus == key else { return }
                #if os(iOS)
                if let floatingController {
                    floatingController.expandAndFocus()
                    model.composerFocus = nil
                    return
                }
                #endif
                for _ in 0..<10 {
                    setFocused(true)
                    try? await Task.sleep(for: .milliseconds(150))
                    if isFocusedNow() || Task.isCancelled { break }
                }
                if model.composerFocus == key { model.composerFocus = nil }
            }
            #if DEBUG
            .task { // `-showClearConfirm YES`: the /clear confirmation, for screenshots
                guard UserDefaults.standard.bool(forKey: "showClearConfirm") else { return }
                try? await Task.sleep(for: .seconds(4))
                for _ in 0..<20 where !canClear { try? await Task.sleep(for: .seconds(1)) } // the session list loads
                confirmClear = canClear
            }
            #endif
    }
}

struct ComposerPickersModifier: ViewModifier {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    @Binding var showPhotos: Bool
    @Binding var picks: [PhotosPickerItem]
    @Binding var showFiles: Bool
    let files: FileAttachments
    let uploadDest: String?
    #if os(iOS)
    let attachHost: AttachSheetHost
    let attachPanel: AttachPanel
    let floatingController: CompactFloatingController?
    let attachOpener: ((CGRect) -> Void)?
    let mentionOpen: Bool
    @Binding var mentionFilter: MentionSource.Filter?
    @Binding var contextPick: ContextPickKind?
    let contexts: Binding<[ContextRef]>
    let setFocused: (Bool) -> Void
    #endif

    func body(content: Content) -> some View {
        content
            // the hub's pictures without the session's agent: reading the session here would redraw the box on every row
            // update (P5); past them a pick goes as a file anyway
            .mediaPicker(isPresented: $showPhotos, selection: $picks, limit: model.imageLimits(key.group).perMessage + VideoAttachments.most)
            #if os(iOS)
            .modifier(attachHost)
            .onChange(of: attachPanel.shown) { _, shown in
                floatingController?.isAttachPresented = shown
            }
            .modifier(CompactFloatingFocus(controller: floatingController) { setFocused(true) })
            .task(id: floatingController?.pendingAttachRequest) {
                guard let floatingController, let id = floatingController.pendingAttachRequest else { return }
                try? await Task.sleep(for: .milliseconds(60))
                guard !Task.isCancelled, floatingController.takeAttach(id) else { return }
                if let opener = attachOpener {
                    opener(.zero)
                } else {
                    showPhotos = true
                }
            }
            .onChange(of: mentionOpen) { _, open in
                if !open { mentionFilter = nil }
            }
            .task { if attachOpener != nil { AttachLibrary.prewarm() } }
            .sheet(item: $contextPick) { kind in
                ContextPickerSheet(kind: kind) { ref in
                    if !contexts.wrappedValue.contains(where: { $0.title == ref.title && $0.text == ref.text }) { contexts.wrappedValue.append(ref) }
                }
            }
            #endif
            .fileUploadPicker(isPresented: $showFiles) { urls in
                files.start(urls, machine: key.machineRef, model: model, dest: uploadDest)
            }
    }
}

struct ComposerSheetsAndSyncModifier: ViewModifier {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    let files: FileAttachments
    let uploadDest: String?
    @Binding var showCamera: Bool
    @Binding var moduleSheet: ModuleComposerAction?
    @Binding var showScan: Bool
    @Binding var typingModel: Bool
    #if canImport(PersonaAgentSwitch)
    @Binding var showSwitchAgent: Bool
    #endif
    @Binding var showPermissions: Bool
    @Binding var permissionsPick: String?
    let pickMode: ((String) -> Void)?
    let assistantModelTaskID: String
    let refreshAssistantModels: () async -> Void
    let picks: [PhotosPickerItem]
    let loadPicks: ([PhotosPickerItem]) async -> Void
    let covered: Bool
    let addImage: (UIImage) -> Void
    let addScan: ([UIImage]) -> Void
    let setFocused: (Bool) -> Void

    func body(content: Content) -> some View {
        content
            #if DEBUG
            .task { // `-openUploadDemo <name>[,<name>…]`: made-up files uploading (24 MB, then other sizes), for screenshots
                if let list = UserDefaults.standard.string(forKey: "openUploadDemo") {
                    try? await Task.sleep(for: .seconds(3))
                    let megabytes = [24, 2, 9, 1, 18, 5, 3, 40]
                    let urls = list.split(separator: ",").enumerated().compactMap { pair -> URL? in
                        let (i, name) = pair
                        let dir = FileManager.default.temporaryDirectory.appending(path: "upload-demo/" + UUID().uuidString)
                        let url = dir.appending(path: String(name))
                        guard (try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)) != nil,
                              (try? Data(count: megabytes[i % megabytes.count] << 20).write(to: url)) != nil else { return nil }
                        return url
                    }
                    files.start(urls, machine: key.machineRef, model: model, dest: uploadDest, owned: true)
                }
            }
            #endif
            .modifier(ComposerCaptureSheets(camera: $showCamera, module: $moduleSheet, scan: $showScan, pages: addScan, add: addImage))
            .sheet(isPresented: $typingModel) { SessionTypedModelSheet(key: key, session: model.session(key)) }
            #if canImport(PersonaAgentSwitch)
            .sheet(isPresented: $showSwitchAgent) { AgentEngineSwitchSheet(key: key) }
            #endif
            // `/permissions` (#6513): the pick goes through the page once the sheet is gone, where its confirmation can show.
            .sheet(isPresented: $showPermissions, onDismiss: {
                guard let mode = permissionsPick else { return }
                permissionsPick = nil
                pickMode?(mode)
            }) {
                PermissionModeSheet(key: key) { permissionsPick = $0 }
            }
            // Keep the effective conversation model fresh so the composer title matches what the next message runs (#6542):
            // re-read when the conversation changes or Model/Assistant settings change. A transcript rev would cancel this
            // request every streaming tick, so the AppModel invalidates the cache from assistant snapshots instead.
            .task(id: assistantModelTaskID) {
                await refreshAssistantModels()
            }
            .onChange(of: picks) { _, items in
                guard !items.isEmpty else { return }
                Task { await loadPicks(items) }
            }
            .onChange(of: model.composerInbox[key]?.count ?? 0, initial: true) { _, n in
                guard n > 0, let incoming = model.composerInbox[key] else { return }
                model.composerInbox[key] = nil
                for img in incoming { addImage(img) }
                if !covered { setFocused(true) }
            }
    }
}
