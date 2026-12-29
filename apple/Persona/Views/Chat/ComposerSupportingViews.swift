import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif

struct RouteAttachmentPrompt: Equatable {
    var conversation: String
    var todoID: String
    var title: String
    var raw: String
}

/// Which composer the chat draws where it is not the shell's choice (`usesShellComposer`).
enum ChatComposerKind {
    /// iPad and an open iPhone Duo keep their regular-width tabs and split, with the iPhone's
    /// expanding composer card in every style. Its width follows the page's readable width.
    static var padCard: Bool {
        #if os(iOS)
        true
        #else
        false
        #endif
    }

    /// The shell's composer where there is no shell: the iPad's.
    static var card: Bool { padCard }
}

#if os(iOS)
nonisolated struct PhoneEffortSource: Hashable, Sendable {
    let key: SessionKey
    let scope: String
    let machine: MachineRef
    let manager: String?
    let revision: Int
    let launcher: String
    let model: String
    let selected: String
    let levels: [String]?

    /// The session can advertise its own ordered list. Otherwise use the same scoped catalog as the model sheet.
    /// Never use the generic effort menu's compatibility fallback to infer a particular model's capabilities.
    @MainActor func options(in app: AppModel) async -> [SessionModes.Option] {
        if let levels { return levels.compactMap { SessionModes.effort($0) } }
        guard !launcher.isEmpty, !Task.isCancelled, let api = app.api(key.group)?.manager(manager),
              let list = try? await api.launcherModels(machine: machine.id, launcher: launcher, refresh: false, purpose: "assistant"),
              !Task.isCancelled, list.effortRule != "none", list.locked == nil else { return [] }
        let aliases = AssistantModelChoice.selectionAliases(list)
        guard let row = aliases[model.lowercased()],
              let entry = list.models.first(where: { row.isEmpty ? $0.isDefault : $0.id == row }),
              !entry.custom, let choices = entry.selectableEfforts else { return [] }
        return choices.compactMap { SessionModes.effort($0) }
    }
}
#endif

/// Bridges `ComposerDraftState` and `ComposerSelectionBox` into `ShellComposerBar` inside a child body.
/// `SwiftUI.Binding.init(get:set:)` eagerly invokes `get()`, so creating the bindings here keeps outer
/// `Composer.body` (banners, readiness cards, menus, sheets) completely unsubscribed from per-keystroke
/// draft and selection updates (#32101).
struct ComposerShellHost<Attach: View, Modes: View & Equatable, Top: View>: View {
    let draft: ComposerDraftState
    let selectionBox: ComposerSelectionBox
    let writeDraft: (String) -> Void
    var placeholder: String
    var showsFieldHoldPrompt: Bool
    #if os(iOS)
    var focused: Binding<Bool>
    #else
    var focused: FocusState<Bool>.Binding
    #endif
    var canSend: Bool
    var hasAttachments: Bool
    var stop: (() -> Void)?
    var voice: (() -> Void)?
    var voiceLabel: String?
    var modesTitle: SessionModes.ComposerTitle?
    var modesDisclosure: Bool
    var quotes: Binding<[ContextRef]>?
    var gate: SendGate?
    var openAttach: ((CGRect) -> Void)?
    var glows: Bool
    var dictationHints: () -> [String]
    var dictationRequest: DictationRequest? = nil
    var takeDictation: ((DictationRequest) -> Bool)? = nil
    var onDictationActiveChange: ((Bool) -> Void)? = nil
    var pasteImage: ((UIImage) -> Void)?
    var send: () -> Void
    @ViewBuilder var attach: () -> Attach
    var modes: () -> Modes
    @ViewBuilder var top: () -> Top

    var body: some View {
        let textBinding = Binding(get: { draft.text }, set: writeDraft)
        let selectionBinding = Binding(get: { selectionBox.selection }, set: { selectionBox.selection = $0 })
        ShellComposerBar(
            placeholder: placeholder,
            showsFieldHoldPrompt: showsFieldHoldPrompt,
            text: textBinding,
            selection: selectionBinding,
            focused: focused,
            canSend: canSend,
            hasAttachments: hasAttachments,
            stop: stop,
            voice: voice,
            voiceLabel: voiceLabel,
            modesTitle: modesTitle,
            modesDisclosure: modesDisclosure,
            quotes: quotes,
            gate: gate,
            openAttach: openAttach,
            glows: glows,
            dictationHints: dictationHints,
            dictationRequest: dictationRequest,
            takeDictation: takeDictation,
            onDictationActiveChange: onDictationActiveChange,
            pasteImage: pasteImage,
            send: send,
            attach: attach,
            modes: modes,
            top: top
        )
    }
}

/// Keeps live cursor selection outside `Composer`'s view state so keystroke caret updates do not
/// re-evaluate outer composer chrome unless `@` mention detection is active (#32101).
@MainActor @Observable final class ComposerSelectionBox {
    var selection: TextSelection?
}

/// Reads the live draft text for `/loop` hints only while `ComposerDraftState.isLoopDraft` is true (#32101).
struct ComposerLoopDraftHint: View {
    let draft: ComposerDraftState

    var body: some View {
        if let hint = LoopCommand.hint(draft.text) {
            LoopDraftNote(hint: hint)
                .transition(.opacity)
        }
    }
}

/// Observes only empty <-> non-empty draft transitions for a single conversation (#32101).
struct DraftEmptyWatcher: View {
    let key: SessionKey
    var onChange: (Bool) -> Void
    @Environment(AppModel.self) private var model

    var body: some View {
        let empty = model.draftState(key).isEmpty
        Color.clear.onChange(of: empty) { _, isEmpty in onChange(isEmpty) }
    }
}

/// The composer's draft, read in a body of its own: the footer around it (cards, dock, the composer's own view) is not
/// drawn again for every keystroke. Uses the per-conversation `ComposerDraftState` cell so typing in another chat
/// never invalidates this reader (#32101).
struct DraftReader<Content: View>: View {
    let key: SessionKey
    @ViewBuilder var content: (String) -> Content
    @Environment(AppModel.self) private var model

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("DraftReader")
        #endif
        content(model.draftState(key).text)
    }
}

/// Isolates `@Environment(\.scenePhase)` observation from `Composer.body` so scene-phase transitions (Notification
/// Center, Control Center, backgrounding) never redraw the entire composer tree (P5, #48751).
struct ComposerScenePhaseDriver: View {
    @Environment(AppModel.self) private var model
    @Environment(\.scenePhase) private var phase
    let key: SessionKey
    let declarations: ExtensionTextContributions
    let ultracodeOffered: Bool
    let voiceOffered: () -> Bool
    let startVoice: () -> Void

    var body: some View {
        let isActive = phase == .active
        Color.clear
            .frame(width: Theme.Space.flush, height: Theme.Space.flush)
            .allowsHitTesting(false)
            .accessibilityHidden(true)
            // The Claude quota beside ultracode's switch (#1307): kept no older than two minutes while the chat offers the
            // switch and is in front, so a menu opened after a long stay in the chat says where the quota is now.
            .tabActiveTask(id: ultracodeOffered && isActive) {
                guard ultracodeOffered, isActive else { return }
                await UsageWindowsStore.shared.keepFresh(model)
            }
            .tabActiveTask(id: ExtensionTextSource(
                group: key.group,
                features: model.features(key.group),
                hub: model.api(key.group)?.config.url.absoluteString,
                active: isActive
            )) {
                guard isActive else { return }
                await declarations.refreshWhileActive(api: model.api(key.group))
            }
            // Voice (docs/assistant/voice.md 6.1): asks the hub about it, says why there is none, and the DEBUG switches (6.8).
            .background {
                model.voice?.composerSupport(
                    key: key,
                    active: isActive,
                    offered: voiceOffered,
                    start: startVoice
                )
            }
    }
}
