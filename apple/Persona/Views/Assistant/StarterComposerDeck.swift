import PhotosUI
import SwiftUI

/// Shared starter-composer attachment strip (`FileAttachmentsBar`, `VideoAttachmentsBar`, `ComposerImages`).
struct StarterAttachmentsStrip: View {
    let draft: StarterDraft

    var body: some View {
        if !draft.held.files.items.isEmpty { FileAttachmentsBar(files: draft.held.files) }
        if !draft.held.videos.items.isEmpty { VideoAttachmentsBar(videos: draft.held.videos) }
        if !draft.held.images.isEmpty { ComposerImages.editable(draft.held) }
    }
}

/// Shared draft/media/capture/keyboard host for both `StarterComposer` and `BeautifulStarterComposer`, keeping photo
/// encoding, video picks, file uploads, camera capture, document scanning, and widget keyboard focus in one place.
struct StarterAttachmentHost: ViewModifier {
    @Environment(AppModel.self) private var model
    let draft: StarterDraft
    let machine: MachineRef
    let uploadDest: String?
    let space: String?
    @Binding var showPhotos: Bool
    @Binding var showFiles: Bool
    @Binding var showCamera: Bool
    @Binding var showScan: Bool
    @Binding var moduleSheet: ModuleComposerAction?
    @Binding var picks: [PhotosPickerItem]
    var focused: Binding<Bool>

    /// Canonical `StarterDraft` key shared by `StarterComposer` and `BeautifulStarterComposer`.
    nonisolated static func draftKey(space: String?, uploadDest: String?) -> String {
        space.map { "space:" + $0 } ?? uploadDest ?? ""
    }

    /// Health's and every space's starter conversations run on the default manager regardless of the Persona page's selection.
    nonisolated static func usesDefaultManager(space: String?, uploadDest: String?) -> Bool {
        uploadDest == Session.healthSpace || space != nil
    }

    static func addImage(
        _ image: UIImage,
        draft: StarterDraft,
        machine: MachineRef,
        limits: ImageLimits,
        uploadDest: String?,
        model: AppModel
    ) {
        let held = draft.held
        let targetFiles = held.files
        Task { @MainActor in
            guard let encoded = await MessagePhotos.encodeAsync(image, maxSide: CGFloat(limits.maxSide)) else { return }
            MessagePhotos.addPreencoded(
                encoded,
                original: image,
                to: &held.images,
                model: model,
                limits: limits,
                spill: MessagePhotos.spill(into: targetFiles, machine: machine, model: model, dest: uploadDest)
            )
        }
    }

    static func uploadFiles(
        _ urls: [URL],
        draft: StarterDraft,
        machine: MachineRef,
        uploadDest: String?,
        model: AppModel
    ) {
        draft.held.files.start(urls, machine: machine, model: model, dest: uploadDest)
    }

    static func addScan(
        _ pages: [UIImage],
        draft: StarterDraft,
        machine: MachineRef,
        limits: ImageLimits,
        uploadDest: String?,
        model: AppModel
    ) {
        #if os(iOS)
        DocumentScanner.deliver(
            pages,
            room: limits.roomLeft(holding: draft.held.images.count),
            model: model,
            add: { addImage($0, draft: draft, machine: machine, limits: limits, uploadDest: uploadDest, model: model) },
            upload: { uploadFiles($0, draft: draft, machine: machine, uploadDest: uploadDest, model: model) }
        )
        #endif
    }

    private var limits: ImageLimits { model.imageLimits(machine.group) }

    func body(content: Content) -> some View {
        content
            .mediaPicker(isPresented: $showPhotos, selection: $picks, limit: limits.perMessage + VideoAttachments.most)
            .fileUploadPicker(isPresented: $showFiles) { urls in
                Self.uploadFiles(urls, draft: draft, machine: machine, uploadDest: uploadDest, model: model)
            }
            #if os(iOS)
            .starterComposerKeyboard(
                model,
                request: uploadDest == nil && space == nil ? model.starterComposerFocus : nil,
                focused: focused
            )
            .modifier(ComposerCaptureSheets(
                camera: $showCamera,
                module: $moduleSheet,
                scan: $showScan,
                pages: { Self.addScan($0, draft: draft, machine: machine, limits: limits, uploadDest: uploadDest, model: model) }
            ) { image in
                Self.addImage(image, draft: draft, machine: machine, limits: limits, uploadDest: uploadDest, model: model)
            })
            #endif
            .onChange(of: picks) { _, items in
                guard !items.isEmpty else { return }
                let currentLimits = limits
                let currentMachine = machine
                let currentDest = uploadDest
                let held = draft.held
                let targetFiles = held.files
                let appModel = model
                Task {
                    let movies = items.filter(PickedMovie.isVideo) // sent as files (VideoAttach.swift)
                    if !movies.isEmpty { held.videos.start(movies, machine: currentMachine, model: appModel) }
                    await MessagePhotos.loadEncoded(
                        items.filter { !PickedMovie.isVideo($0) },
                        maxSide: CGFloat(currentLimits.maxSide),
                        model: appModel
                    ) { original, encoded in
                        MessagePhotos.addPreencoded(
                            encoded,
                            original: original,
                            to: &held.images,
                            model: appModel,
                            limits: currentLimits,
                            spill: MessagePhotos.spill(into: targetFiles, machine: currentMachine, model: appModel, dest: currentDest)
                        )
                    }
                    picks = []
                }
            }
    }
}

/// Unified starter-composer dispatcher across Assistant, Spaces, and Health.
///
/// On iOS, `ChatComposerKind.padCard` is unconditionally `true`, so iOS compiles directly to the shell-mode
/// `StarterComposer` without carrying unreachable fallback branches; macOS and visionOS select `BeautifulStarterComposer`
/// or plain `StarterComposer` according to `StyleSpec.current.components`.
struct StarterComposerDeck: View {
    var disabled: Bool
    @Binding var launcher: String?
    @Binding var launcherModel: String?
    @Binding var mode: String
    @Binding var effort: String
    var health: Bool = false
    var placeholder: String? = nil
    var uploadDest: String? = nil
    var space: String? = nil
    var gate: SendGate? = nil
    var offersClear: Bool = false
    var call: StarterCall? = nil
    var send: (String, [ImagePayload]) -> Void

    /// Determines which starter composer variant is active for a given platform/style combination.
    nonisolated enum Variant: Equatable, Sendable {
        case shellCard
        case beautifulFallback
        case classicFallback
    }

    nonisolated static func variant(padCard: Bool, usesBeautifulUI: Bool) -> Variant {
        if padCard { return .shellCard }
        return usesBeautifulUI ? .beautifulFallback : .classicFallback
    }

    var body: some View {
        #if os(iOS)
        StarterComposer(
            disabled: disabled,
            shell: StarterComposer.ShellModes(
                launcher: $launcher,
                launcherModel: $launcherModel,
                mode: $mode,
                effort: $effort,
                health: health
            ),
            placeholder: placeholder,
            uploadDest: uploadDest,
            space: space,
            gate: gate,
            offersClear: offersClear,
            call: call,
            send: send
        )
        #else
        if ChatComposerKind.padCard {
            StarterComposer(
                disabled: disabled,
                shell: StarterComposer.ShellModes(
                    launcher: $launcher,
                    launcherModel: $launcherModel,
                    mode: $mode,
                    effort: $effort,
                    health: health
                ),
                placeholder: placeholder,
                uploadDest: uploadDest,
                space: space,
                gate: gate,
                offersClear: offersClear,
                call: call,
                send: send
            )
        } else if StyleSpec.current.components == .beautiful {
            BeautifulStarterComposer(
                disabled: disabled,
                launcher: $launcher,
                placeholder: placeholder,
                uploadDest: uploadDest,
                space: space,
                gate: gate,
                offersClear: offersClear,
                send: send
            )
        } else {
            StarterComposer(
                disabled: disabled,
                placeholder: placeholder,
                uploadDest: uploadDest,
                space: space,
                gate: gate,
                offersClear: offersClear,
                call: call,
                send: send
            )
        }
        #endif
    }

    /// Fallback composer used on non-iOS platforms inside `NewConversationHome`'s fallback slot.
    @ViewBuilder
    static func fallback(
        disabled: Bool,
        launcher: Binding<String?>,
        gate: SendGate?,
        offersClear: Bool,
        send: @escaping (String, [ImagePayload]) -> Void
    ) -> some View {
        if StyleSpec.current.components == .beautiful {
            BeautifulStarterComposer(
                disabled: disabled,
                launcher: launcher,
                gate: gate,
                offersClear: offersClear,
                send: send
            )
        } else {
            StarterComposer(
                disabled: disabled,
                gate: gate,
                offersClear: offersClear,
                send: send
            )
        }
    }
}

#if os(iOS)
extension View {
    /// A widget may open the app before the field can become first responder. Keep the request through a tree swap.
    func starterComposerKeyboard(_ model: AppModel, request: UUID?, focused: FocusState<Bool>.Binding) -> some View {
        starterComposerKeyboard(model, request: request, focused: Binding(get: { focused.wrappedValue }, set: { focused.wrappedValue = $0 }))
    }

    func starterComposerKeyboard(_ model: AppModel, request: UUID?, focused: Binding<Bool>) -> some View {
        tabActiveTask(id: request) {
            guard let request, model.assistantCurrent == nil, model.starterComposerFocus == request else { return }
            for _ in 0..<10 {
                focused.wrappedValue = true
                do { try await Task.sleep(for: .milliseconds(150)) } catch { return }
                if focused.wrappedValue { break }
            }
            if model.starterComposerFocus == request { model.starterComposerFocus = nil }
        }
    }
}
#endif
