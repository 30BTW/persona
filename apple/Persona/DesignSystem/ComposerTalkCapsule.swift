#if os(iOS)
import BeautifulUI
import SwiftUI
import UIKit

nonisolated extension Theme {
    /// WeChat-style hold-to-transcribe composer capsule (`ComposerTalkCapsule`): release on the bar to send (or queue),
    /// slide up to cancel, or slide up-right to drop the words into the text field for editing.
    enum TalkCapsule {
        /// Upward drag distance in points before the finger enters the upper cancel / edit targets.
        static let liftDistance: CGFloat = 56
        /// Rightward offset while lifted that selects fill-and-edit instead of cancel.
        static let editOffset: CGFloat = 44
        /// Maximum finger drift while waiting for a field press to become a hold (or count as a tap).
        static let tapSlop: CGFloat = 16
        /// How long a press on the collapsed, unfocused field waits before it turns into a hold (`ComposerFieldPress`):
        /// shorter than the mic's `Theme.Hold.delay`, as the field's whole width is the target and a tap only focuses it.
        static let fieldHoldDelay: Duration = .milliseconds(220)
        /// Compact waveform width inside the active capsule bar.
        static let waveWidth: CGFloat = 72
        /// Maximum visible lines in the floating real-time speech-to-text preview bubble.
        static let previewMaxLines = 3
        /// The floating preview's anchor frame on the bar's top edge (`ComposerTalkHoldFloatingOverlay`): a zero-height
        /// frame the stack's bottom rests on, so the bubble and release targets rise above the bar.
        static let overlayAnchorHeight: CGFloat = 0
        /// Scale emphasis on the hovered cancel or edit pill above the bar.
        static let targetScale: CGFloat = 1.08
        /// Active capsule border strength in the current zone's ink.
        static let borderOpacity = 0.28
    }
}

nonisolated extension Theme.Motion {
    /// The composer's hold-to-transcribe capsule (`ComposerTalkCapsule`): snappy appear under the finger, quick exit.
    static let talkCapsuleIn = state
    static let talkCapsuleOut = holdLeave
}

/// Pure geometry and text rules for the WeChat-style hold-to-transcribe composer capsule (`ComposerTalkCapsuleModel`).
/// Releasing on the bar sends (or queues while the agent works); sliding upward cancels by default (straight up or
/// up-left) and switches to fill-and-edit when moved right onto the edit target (`Theme.TalkCapsule`).
nonisolated enum ComposerTalkHold {
    enum ReleaseAction: Equatable, Sendable {
        /// Commit transcribed words after the draft and send (or enqueue when the session is active).
        case send
        /// Discard transcribed words from this hold and leave the prior draft untouched.
        case cancel
        /// Commit transcribed words into the draft and focus the keyboard for editing without sending.
        case edit
    }

    /// Upward finger travel in points from where the hold started, clamped at zero.
    static func upward(_ translation: CGSize) -> CGFloat {
        max(0, -translation.height)
    }

    /// True once the finger has slid far enough above the composer bar to choose between cancel and edit.
    static func lifted(_ translation: CGSize) -> Bool {
        upward(translation) >= Theme.TalkCapsule.liftDistance
    }

    /// Which outcome releasing at `translation` selects. Straight up and up-left map to `.cancel` so classic
    /// "slide up to cancel" muscle memory always works; sliding up-right selects `.edit`.
    static func zone(for translation: CGSize) -> ReleaseAction {
        guard lifted(translation) else { return .send }
        return translation.width >= Theme.TalkCapsule.editOffset ? .edit : .cancel
    }

    /// True while a touch has stayed close enough to its down point to count as a tap or start a stationary hold.
    static func withinTapSlop(_ translation: CGSize) -> Bool {
        hypot(translation.width, translation.height) <= Theme.TalkCapsule.tapSlop
    }

    /// Joins `heard` onto `draft` with a single separating space when needed (`DictationHold.joined`).
    static func joined(_ draft: String, _ heard: String) -> String {
        DictationHold.joined(draft, heard)
    }
}

/// One touch on the unfocused field (`ComposerFieldHoldCatcher`), as pure rules: pressed on touch-down, a hold once
/// `Theme.TalkCapsule.fieldHoldDelay` passes inside the tap slop, a tap when it lifts sooner inside the slop, and
/// nothing once it drifted out of the slop first (or the hold was refused). Translations are from the touch-down point.
nonisolated struct ComposerFieldPress: Equatable, Sendable {
    enum Stage: Equatable, Sendable {
        case idle
        /// Down and still inside the slop: shown pressed, waiting for the hold delay.
        case pressed
        /// Past the delay: the capsule is listening and follows the finger.
        case holding
        /// Drifted out of the slop before the delay, or the hold was refused: lifting does nothing.
        case spent
    }

    /// What lifting (or losing) the finger does.
    enum Outcome: Equatable, Sendable {
        case none
        /// Focus the field: a short press that stayed put.
        case tap
        /// End the hold where the finger is, relative to where the hold began.
        case release(CGSize)
        /// The system took the touch mid-hold: keep what was heard, send nothing.
        case abandon
    }

    static let idle = ComposerFieldPress(stage: .idle, translation: .zero, origin: .zero)

    private(set) var stage: Stage
    private(set) var translation: CGSize
    /// Where the finger was when the hold began: the release zones count from there.
    private(set) var origin: CGSize

    /// Drawn pressed (the field's well darkens) from touch-down until the touch lifts, drifts or the hold ends.
    var isPressed: Bool { stage == .pressed || stage == .holding }
    /// A touch is down: the catcher keeps taking it even if the field's state changes under the finger.
    var isTracking: Bool { stage != .idle }

    mutating func down() {
        self = Self.idle
        stage = .pressed
    }

    /// The finger moved; returns the hold's translation while holding, for the capsule's release zones.
    mutating func move(_ to: CGSize) -> CGSize? {
        translation = to
        switch stage {
        case .pressed:
            if !ComposerTalkHold.withinTapSlop(to) { stage = .spent }
            return nil
        case .holding:
            return holdTranslation
        case .idle, .spent:
            return nil
        }
    }

    /// The hold delay passed: true when the press should start a hold now.
    mutating func holdDue() -> Bool {
        guard stage == .pressed, ComposerTalkHold.withinTapSlop(translation) else { return false }
        origin = translation
        return true
    }

    /// Whether the capsule took the hold (it refuses during a phone call, or while another take runs).
    mutating func began(_ ok: Bool) {
        guard stage == .pressed else { return }
        stage = ok ? .holding : .spent
    }

    mutating func up(_ at: CGSize) -> Outcome {
        translation = at
        let outcome: Outcome = switch stage {
        case .pressed: ComposerTalkHold.withinTapSlop(at) ? .tap : .none
        case .holding: .release(holdTranslation)
        case .idle, .spent: .none
        }
        self = Self.idle
        return outcome
    }

    mutating func cancel() -> Outcome {
        let outcome: Outcome = stage == .holding ? .abandon : .none
        self = Self.idle
        return outcome
    }

    private var holdTranslation: CGSize {
        CGSize(width: translation.width - origin.width, height: translation.height - origin.height)
    }
}

/// State machine for the WeChat-style "Hold to Transcribe" composer capsule (`ShellComposerBar`).
/// Supports both persistent capsule mode (`modeOn`, toggled from the leading mode button) and transient one-gesture
/// holds started by long-pressing the collapsed composer input field directly.
@MainActor @Observable
final class ComposerTalkCapsuleModel {
    enum Phase: Equatable {
        case idle
        case holding(transient: Bool)
        case transcribing(ComposerTalkHold.ReleaseAction, transient: Bool)
    }

    /// Persistent WeChat-style hold-to-talk capsule mode in place of the one-line text field.
    private(set) var modeOn = false
    private(set) var phase: Phase = .idle
    private(set) var translation: CGSize = .zero
    private(set) var activeZone: ComposerTalkHold.ReleaseAction = .send
    private(set) var heard = ""
    /// Final transcription has waited past `Theme.DictationBar.spinnerAfter`: show a progress spinner.
    private(set) var slow = false
    /// A finger is down on the unfocused field (`ComposerFieldHoldCatcher`): its well draws pressed (`ComposerHoldWell`).
    private(set) var fieldPressed = false

    @ObservationIgnored private(set) var draft = ""
    @ObservationIgnored private var wordsCommitted = false
    @ObservationIgnored private lazy var run = UUID()
    @ObservationIgnored private var haptic: UIImpactFeedbackGenerator?

    var isHolding: Bool {
        if case .holding = phase { return true }
        return false
    }

    var isTranscribing: Bool {
        if case .transcribing = phase { return true }
        return false
    }

    var isTransientHolding: Bool {
        if case .holding(let transient) = phase { return transient }
        return false
    }

    var isActive: Bool { phase != .idle }

    /// Prepares the light impact generator off the press frame (`docs/apple/performance.md` P1/P3).
    func warm() {
        if haptic == nil { haptic = UIImpactFeedbackGenerator(style: .light) }
        haptic?.prepare()
    }

    /// The field's pressed look follows the finger; written only when it changes, so a move redraws nothing.
    func setFieldPressed(_ pressed: Bool) {
        if fieldPressed != pressed { fieldPressed = pressed }
    }

    private func feel() {
        if haptic == nil { warm() }
        haptic?.impactOccurred()
        haptic?.prepare()
    }

    /// Switches between persistent Hold-to-Transcribe capsule mode and keyboard typing mode.
    func toggleMode(
        _ dictation: any DictationStarting,
        isListening: Bool,
        reduceMotion: Bool,
        commitAndBlur: () -> Void,
        focusField: () -> Void
    ) {
        feel()
        if modeOn {
            cancelActive(dictation, reduceMotion: reduceMotion)
            withAnimation(reduceMotion ? nil : Theme.Motion.state) { modeOn = false }
            focusField()
        } else {
            if isListening { dictation.stop(settling: false) }
            commitAndBlur()
            withAnimation(reduceMotion ? nil : Theme.Motion.state) { modeOn = true }
        }
    }

    /// Leaves persistent capsule mode when something external focuses the text field (such as a hardware shortcut).
    func exitMode(reduceMotion: Bool) {
        guard modeOn, phase == .idle else { return }
        withAnimation(reduceMotion ? nil : Theme.Motion.state) { modeOn = false }
    }

    /// Begins a hold-to-transcribe take; returns `false` when refused immediately (such as during a live phone call).
    @discardableResult
    func begin(
        _ dictation: any DictationStarting,
        text: Binding<String>,
        hints: [String] = [],
        transient: Bool,
        reduceMotion: Bool
    ) -> Bool {
        guard phase == .idle else { return false }
        if let refusal = dictation.callRefusal {
            AppModel.shared.toast = Toast(refusal)
            return false
        }
        draft = text.wrappedValue
        heard = ""
        translation = .zero
        activeZone = .send
        slow = false
        wordsCommitted = false
        run = UUID()
        let mine = run
        feel()
        withAnimation(reduceMotion ? nil : Theme.Motion.talkCapsuleIn) {
            phase = .holding(transient: transient)
        }
        dictation.start(hints: [draft] + hints, update: { [weak self] words in
            guard let self, self.run == mine else { return }
            self.heard = words
        }, failed: { [weak self] problem in
            AppModel.shared.toast = Toast(problem, style: .error)
            guard let self, self.run == mine else { return }
            self.close(reduceMotion: reduceMotion)
        })
        return true
    }

    /// Tracks finger movement during an active hold and fires a subtle haptic whenever the release zone changes.
    func move(_ nextTranslation: CGSize) {
        guard case .holding = phase else { return }
        translation = nextTranslation
        let nextZone = ComposerTalkHold.zone(for: nextTranslation)
        if nextZone != activeZone {
            activeZone = nextZone
            feel()
        }
    }

    /// Completes an active hold according to the current release zone (`.send`, `.cancel`, or `.edit`).
    func release(
        _ dictation: any DictationStarting,
        text: Binding<String>,
        reduceMotion: Bool,
        send: @escaping () -> Bool,
        edit: @escaping () -> Void
    ) {
        guard case .holding(let transient) = phase else { return }
        let action = ComposerTalkHold.zone(for: translation)
        feel()
        if action == .cancel {
            run = UUID()
            close(reduceMotion: reduceMotion)
            dictation.stop(settling: true)
            return
        }
        run = UUID()
        let mine = run
        withAnimation(reduceMotion ? nil : Theme.Motion.state) {
            phase = .transcribing(action, transient: transient)
        }
        Task {
            try? await Task.sleep(for: Theme.DictationBar.spinnerAfter)
            if run == mine, isTranscribing {
                withAnimation(Theme.Motion.state) { slow = true }
            }
        }
        Task {
            let settled = await dictation.finish(settling: true)
            guard run == mine else { return }
            let spoken = settled.isEmpty ? heard : settled
            if spoken.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                if action == .send, draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    AppModel.shared.toast = Toast(String(localized: "Hold to speak"))
                }
                close(reduceMotion: reduceMotion)
                return
            }
            text.wrappedValue = ComposerTalkHold.joined(draft, spoken)
            wordsCommitted = true
            if action == .edit {
                modeOn = false
                close(reduceMotion: reduceMotion)
                edit()
                return
            }
            if send() {
                let deadline = ContinuousClock.now + Theme.DictationBar.sendWait
                while !text.wrappedValue.isEmpty, ContinuousClock.now < deadline {
                    try? await Task.sleep(for: .milliseconds(8))
                }
            } else {
                // Sending was gated or deferred: reveal the text box so the spoken draft stays visible.
                modeOn = false
            }
            guard run == mine else { return }
            close(reduceMotion: reduceMotion)
        }
    }

    /// Touch stolen by the system (an incoming call, a system sheet) or speech recognition ended mid-hold:
    /// preserve any recognized words in the draft rather than sending an unfinished sentence or losing it.
    func abandon(_ dictation: any DictationStarting, text: Binding<String>, reduceMotion: Bool) {
        guard case .holding = phase else { return }
        run = UUID()
        let spoken = dictation.heard.isEmpty ? heard : dictation.heard
        if !wordsCommitted, !spoken.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            text.wrappedValue = ComposerTalkHold.joined(draft, spoken)
            wordsCommitted = true
            modeOn = false
        }
        close(reduceMotion: reduceMotion)
        dictation.stop(settling: true)
    }

    /// Called when `dictation.isListening` drops while the user is still holding (for example at the recognizer's limit).
    func listeningEnded(_ dictation: any DictationStarting, text: Binding<String>, reduceMotion: Bool) {
        guard case .holding = phase else { return }
        abandon(dictation, text: text, reduceMotion: reduceMotion)
    }

    /// Cancels any active hold immediately when another composer control (such as Voice Chat or Interrupt) is tapped.
    func cancelActive(_ dictation: any DictationStarting, reduceMotion: Bool) {
        guard phase != .idle else { return }
        run = UUID()
        close(reduceMotion: reduceMotion)
        dictation.stop(settling: false)
    }

    /// Composer disappeared: keep uncommitted spoken words in the draft once and tear down state without animation.
    func reset(_ dictation: any DictationStarting, text: Binding<String>) {
        run = UUID()
        if phase != .idle, !wordsCommitted {
            let spoken = dictation.heard.isEmpty ? heard : dictation.heard
            if !spoken.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                text.wrappedValue = ComposerTalkHold.joined(draft, spoken)
                wordsCommitted = true
            }
        }
        phase = .idle
        translation = .zero
        activeZone = .send
        slow = false
        fieldPressed = false
    }

    private func close(reduceMotion: Bool) {
        withAnimation(reduceMotion ? nil : Theme.Motion.talkCapsuleOut) {
            phase = .idle
            translation = .zero
            activeZone = .send
            slow = false
        }
    }

    #if DEBUG
    /// `-showTalkCapsuleHold send|cancel|edit` for simulator light/dark visual verification.
    func showSample(heard words: String, zone: String) {
        heard = words
        switch zone {
        case "cancel":
            translation = CGSize(width: 0, height: -(Theme.TalkCapsule.liftDistance + Theme.Space.l))
            activeZone = .cancel
        case "edit":
            translation = CGSize(width: Theme.TalkCapsule.editOffset + Theme.Space.l,
                                 height: -(Theme.TalkCapsule.liftDistance + Theme.Space.l))
            activeZone = .edit
        default:
            translation = .zero
            activeZone = .send
        }
        phase = .holding(transient: false)
    }
    #endif
}

/// Leading button beside `+` in the one-line composer bar: switches between keyboard input and the persistent
/// WeChat-style "Hold to Transcribe" capsule (`shell-composer-talk-mode`).
struct ComposerTalkModeButton: View {
    var modeOn: Bool
    var action: () -> Void
    @Environment(\.buiTheme) private var theme

    var body: some View {
        Button(action: action) {
            ThemedIcon(modeOn ? Theme.Icon.keyboard : Theme.Icon.voiceMessage)
                .font(Theme.Font.heading)
                .foregroundStyle(ComposerInk.icon(theme))
                .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.tapTarget)
                .contentShape(.circle)
        }
        .buttonStyle(.plain)
        .accessibilityLabel(modeOn ? String(localized: "Switch to Keyboard") : String(localized: "Switch to Hold to Talk"))
        .accessibilityIdentifier("shell-composer-talk-mode")
        .transition(.opacity)
    }
}

/// Full-width center capsule shown when `ComposerTalkCapsuleModel.modeOn` is active (`shell-composer-talk-capsule`).
/// Pressing anywhere on the capsule starts live speech-to-text immediately; VoiceOver double-tap falls back to the
/// accessible `DictationBar` controls.
struct ComposerTalkCapsuleButton: View {
    let model: ComposerTalkCapsuleModel
    let dictation: Dictation
    @Binding var text: String
    /// True while the agent is actively working (`stop != nil`), so releasing queues the note automatically.
    var queued: Bool
    var hints: () -> [String]
    var send: () -> Bool
    var edit: () -> Void
    var voiceOverDictate: () -> Void
    var switchToKeyboard: () -> Void

    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.buiTheme) private var theme
    @GestureState private var touching = false
    @State private var activeTouch = false

    private var labelText: String {
        queued ? String(localized: "Hold to Add Note") : String(localized: "Hold to Transcribe")
    }

    private var ink: Color {
        AppStyle.current.usesBeautifulUI ? theme.colors.ink : Color.primary
    }

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(Theme.Icon.dictate)
                .font(Theme.Font.bodyStrong)
            Text(labelText)
                .font(Theme.Font.bodyStrong)
                .lineLimit(1)
                .minimumScaleFactor(0.75)
        }
        .foregroundStyle(ink)
        .padding(.horizontal, Theme.Space.m)
        .frame(maxWidth: .infinity)
        .scaledFrame(minHeight: Theme.Size.wellL)
        .background(Theme.Fill.well, in: .capsule)
        .padding(.vertical, Theme.Space.xs)
        .scaledFrame(minHeight: Theme.Size.tapTarget)
        .contentShape(.capsule)
        .gesture(press)
        .onChange(of: touching) { _, down in
            if !down, activeTouch {
                activeTouch = false
                model.abandon(dictation, text: $text, reduceMotion: reduceMotion)
            }
        }
        .onDisappear {
            if activeTouch {
                activeTouch = false
                model.abandon(dictation, text: $text, reduceMotion: reduceMotion)
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityAddTraits(.isButton)
        .accessibilityLabel(labelText)
        .accessibilityHint(String(localized: "Double-tap to dictate, or switch back to the keyboard."))
        .accessibilityAction { voiceOverDictate() }
        .accessibilityAction(named: Text("Switch to Keyboard")) { switchToKeyboard() }
        .accessibilityIdentifier("shell-composer-talk-capsule")
    }

    private var press: some Gesture {
        DragGesture(minimumDistance: 0, coordinateSpace: .global)
            .updating($touching) { _, down, _ in down = true }
            .onChanged { value in
                if !activeTouch {
                    guard model.phase == .idle else { return }
                    if model.begin(dictation, text: $text, hints: hints(), transient: false, reduceMotion: reduceMotion) {
                        activeTouch = true
                    }
                    return
                }
                model.move(value.translation)
            }
            .onEnded { value in
                guard activeTouch else { return }
                activeTouch = false
                model.move(value.translation)
                model.release(dictation, text: $text, reduceMotion: reduceMotion, send: send, edit: edit)
            }
    }
}

/// The touch layer over the unfocused field (`!focused && !barOn && !talkMode`, a draft or attachments too): a tap
/// focuses the field and raises the keyboard; a press held `Theme.TalkCapsule.fieldHoldDelay` turns the bar into the
/// hold-to-transcribe capsule for that touch (release sends or queues, up cancels, up-right edits). A UIKit view
/// (`ComposerFieldTouchView`) takes the touch, not a SwiftUI drag over the text view: the vertical `TextField`'s
/// `UITextView` and the recognizers around it took the press from a `DragGesture` now and then. While the field has
/// the keyboard it lets every touch through, so selection, the caret and the paste menu are the text view's alone.
struct ComposerFieldHoldCatcher: View {
    var enabled: Bool
    let model: ComposerTalkCapsuleModel
    let dictation: Dictation
    @Binding var text: String
    var hints: () -> [String]
    var tap: () -> Void
    var send: () -> Bool
    var edit: () -> Void

    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        ComposerFieldTouchLayer(enabled: enabled, events: events)
            .accessibilityHidden(true)
            #if DEBUG
            .task {
                guard let zone = UserDefaults.standard.string(forKey: "showTalkCapsuleHold"), !zone.isEmpty else { return }
                try? await Task.sleep(for: .seconds(1))
                model.showSample(heard: UserDefaults.standard.string(forKey: "showDictationSample") ?? "", zone: zone)
            }
            #endif
    }

    /// What the touch view reports, bound to this composer's capsule and draft.
    private var events: ComposerFieldTouchView.Events {
        let model = model, dictation = dictation, text = $text, hints = hints, reduceMotion = reduceMotion
        let send = send, edit = edit, tap = tap
        return ComposerFieldTouchView.Events(
            pressed: { model.setFieldPressed($0) },
            begin: { model.begin(dictation, text: text, hints: hints(), transient: true, reduceMotion: reduceMotion) },
            move: { model.move($0) },
            release: { translation in
                model.move(translation)
                model.release(dictation, text: text, reduceMotion: reduceMotion, send: send, edit: edit)
            },
            abandon: { model.abandon(dictation, text: text, reduceMotion: reduceMotion) },
            tap: tap
        )
    }
}

/// `ComposerFieldTouchView` in SwiftUI: on only while the field is unfocused, or while its touch is still down.
private struct ComposerFieldTouchLayer: UIViewRepresentable {
    var enabled: Bool
    var events: ComposerFieldTouchView.Events

    func makeUIView(context: Context) -> ComposerFieldTouchView {
        ComposerFieldTouchView(frame: .zero)
    }

    func updateUIView(_ view: ComposerFieldTouchView, context: Context) {
        view.events = events
        view.enabled = enabled
    }

    static func dismantleUIView(_ view: ComposerFieldTouchView, coordinator: ()) {
        view.cancelTouch()
    }
}

/// A clear view that takes one touch at a time (`ComposerFieldPress`) and reports a tap, the pressed look, and a hold
/// that begins, moves, ends or is lost. Touches it takes go nowhere else, so nothing under it (the text view, the
/// card's focus tap) answers the same press.
final class ComposerFieldTouchView: UIView {
    struct Events {
        var pressed: (Bool) -> Void = { _ in }
        /// Start the take; false when the capsule refused it.
        var begin: () -> Bool = { false }
        var move: (CGSize) -> Void = { _ in }
        var release: (CGSize) -> Void = { _ in }
        var abandon: () -> Void = {}
        var tap: () -> Void = {}
    }

    var events = Events()
    /// The field is unfocused and nothing else holds the bar: new touches are taken. Turned off mid-touch (the hold's
    /// own state changes under it), the touch already down still runs to its end.
    var enabled = false {
        didSet { syncInteraction() }
    }

    private var press = ComposerFieldPress.idle
    private weak var touch: UITouch?
    private var start: CGPoint = .zero
    private var timer: Task<Void, Never>?

    override init(frame: CGRect) {
        super.init(frame: frame)
        backgroundColor = .clear
        isOpaque = false
        isMultipleTouchEnabled = false
        isAccessibilityElement = false
        syncInteraction()
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("init(coder:) is not used") }

    override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent?) {
        guard touch == nil, let first = touches.first else { return }
        touch = first
        start = first.location(in: nil)
        press.down()
        events.pressed(true)
        syncInteraction()
        let delay = Theme.TalkCapsule.fieldHoldDelay
        timer?.cancel()
        timer = Task { @MainActor [weak self] in
            guard (try? await Task.sleep(for: delay)) != nil else { return }
            self?.holdDue()
        }
    }

    override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent?) {
        guard let touch, touches.contains(touch) else { return }
        let wasPressed = press.isPressed
        if let hold = press.move(translation(of: touch)) { events.move(hold) }
        if wasPressed, !press.isPressed {
            timer?.cancel()
            events.pressed(false)
        }
    }

    override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent?) {
        guard let touch, touches.contains(touch) else { return }
        finish(press.up(translation(of: touch)))
    }

    override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent?) {
        guard let touch, touches.contains(touch) else { return }
        finish(press.cancel())
    }

    override func didMoveToWindow() {
        super.didMoveToWindow()
        if window == nil { cancelTouch() }
    }

    /// The view is going away under a touch: a hold keeps what it heard, nothing is sent.
    func cancelTouch() {
        guard touch != nil else { return }
        finish(press.cancel())
    }

    private func holdDue() {
        guard touch != nil, press.holdDue() else { return }
        press.began(events.begin())
        if !press.isPressed { events.pressed(false) }
    }

    private func finish(_ outcome: ComposerFieldPress.Outcome) {
        timer?.cancel()
        timer = nil
        touch = nil
        events.pressed(false)
        syncInteraction()
        switch outcome {
        case .none: break
        case .tap: events.tap()
        case .release(let translation): events.release(translation)
        case .abandon: events.abandon()
        }
    }

    private func translation(of touch: UITouch) -> CGSize {
        let at = touch.location(in: nil)
        return CGSize(width: at.x - start.x, height: at.y - start.y)
    }

    private func syncInteraction() {
        isUserInteractionEnabled = enabled || press.isTracking
    }
}

/// The unfocused, empty field's look (`ShellComposerBar`): a soft well with the hint centered in it, WeChat's
/// 「按住 说话」 strip. It darkens under the finger (`ComposerTalkCapsuleModel.fieldPressed`) the moment it is touched.
/// Drawn only: the field and its catcher take the touches, VoiceOver reads the field's own label and hint.
struct ComposerHoldHint: View {
    let model: ComposerTalkCapsuleModel
    /// The agent works: a hold adds a note to the queue.
    var queued: Bool
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        Text(queued ? String(localized: "Hold to add note") : String(localized: "Hold to transcribe"))
            .font(Theme.Font.body)
            .foregroundStyle(.secondary)
            .lineLimit(1)
            .minimumScaleFactor(0.75)
            .padding(.horizontal, Theme.Space.m)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background {
                Capsule()
                    .fill(model.fieldPressed ? Theme.Fill.pressed : Theme.Fill.well)
                    .scaledFrame(minHeight: Theme.Size.wellL)
                    .padding(.vertical, Theme.Space.xs)
                    .animation(reduceMotion ? nil : Theme.Motion.state, value: model.fieldPressed)
            }
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }
}

/// Active capsule surface drawn over the `input` row of `ShellComposerBar` while holding or transcribing, keeping any
/// fused top accessory (`ComposerTopSlot` queued-messages strip or task routing banner) visible above it.
struct ComposerTalkHoldBarOverlay: View {
    let model: ComposerTalkCapsuleModel
    let meter: DictationMeter
    var queued: Bool

    @Environment(\.buiTheme) private var theme

    private var surfaceFill: Color {
        AppStyle.current.usesBeautifulUI ? theme.colors.surface : Theme.Shell.composer
    }

    private var capsuleTint: Color {
        switch model.activeZone {
        case .cancel: Theme.Diff.delFill
        case .edit: Theme.aiTint
        case .send: Theme.accentTint
        }
    }

    private var capsuleInk: Color {
        switch model.activeZone {
        case .cancel: Theme.danger
        case .edit: Theme.ai
        case .send: AppStyle.current.usesBeautifulUI ? theme.colors.ink : Theme.Shell.ink
        }
    }

    private var statusTitle: String {
        if model.isTranscribing {
            return String(localized: "Transcribing…")
        }
        switch model.activeZone {
        case .cancel:
            return String(localized: "Release to Cancel")
        case .edit:
            return String(localized: "Release to Edit")
        case .send:
            return queued ? String(localized: "Release to Queue") : String(localized: "Release to Send")
        }
    }

    private var statusSymbol: String {
        switch model.activeZone {
        case .cancel: Theme.Icon.close
        case .edit: Theme.Icon.edit
        case .send: Theme.Icon.dictating
        }
    }

    var body: some View {
        ZStack {
            if model.isActive {
                HStack(spacing: Theme.Space.s) {
                    if model.isTranscribing, model.slow {
                        ProgressView().tint(capsuleInk)
                    } else {
                        ThemedIcon(statusSymbol)
                            .font(Theme.Font.bodyHeavy)
                    }
                    if model.activeZone == .send {
                        DictationWaveView(meter: meter, listening: model.isHolding, id: "shell-composer-talk-wave")
                            .scaledFrame(width: Theme.TalkCapsule.waveWidth, height: Theme.Size.wellL)
                    }
                    Text(statusTitle)
                        .font(Theme.Font.bodyStrong)
                        .lineLimit(1)
                        .minimumScaleFactor(0.75)
                }
                .foregroundStyle(capsuleInk)
                .padding(.horizontal, Theme.Space.l)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .background(surfaceFill, in: .rect(cornerRadius: Theme.Shell.composerRadius, style: .continuous))
                .overlay {
                    RoundedRectangle(cornerRadius: Theme.Shell.composerRadius, style: .continuous)
                        .fill(capsuleTint)
                }
                .overlay {
                    RoundedRectangle(cornerRadius: Theme.Shell.composerRadius, style: .continuous)
                        .strokeBorder(capsuleInk.opacity(Theme.TalkCapsule.borderOpacity), lineWidth: Theme.Size.line)
                }
                .transition(.opacity)
            }
        }
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

/// Floating real-time speech-to-text preview bubble and dual release targets (`Cancel` / `Edit`) anchored above the top
/// edge of `ShellComposerBar` (including above `ComposerTopSlot` when queued messages are shown) without altering
/// `LayoutIsland`'s layout height.
struct ComposerTalkHoldFloatingOverlay: View {
    let model: ComposerTalkCapsuleModel

    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.buiTheme) private var theme

    private var surfaceFill: Color {
        AppStyle.current.usesBeautifulUI ? theme.colors.surface : Theme.Shell.composer
    }

    var body: some View {
        Color.clear
            .overlay(alignment: .top) {
                if model.isActive {
                    VStack(spacing: Theme.Space.s) {
                        transcriptBubble
                        if model.isHolding {
                            actionTargetsRow
                        }
                    }
                    .fixedSize(horizontal: false, vertical: true)
                    // A zero-height frame on the bar's top edge with the stack's bottom on it, so the stack rises above
                    // the bar. An alignment guide on the stack (`d[.bottom]`) was not honored here: the bubble and the
                    // targets were drawn over the bar, hiding its wave and status.
                    .frame(height: Theme.TalkCapsule.overlayAnchorHeight, alignment: .bottom)
                    .offset(y: -Theme.Space.m)
                    .transition(.opacity)
                }
            }
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }

    private var transcriptBubble: some View {
        let preview = model.heard.trimmingCharacters(in: .whitespacesAndNewlines)
        return HStack(spacing: Theme.Space.s) {
            if preview.isEmpty {
                Text(model.isTranscribing ? String(localized: "Transcribing…") : String(localized: "Speak now…"))
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            } else {
                Text(verbatim: preview)
                    .font(Theme.Font.body)
                    .foregroundStyle(.primary)
                    .lineLimit(Theme.TalkCapsule.previewMaxLines)
                    .truncationMode(.head)
            }
            Spacer(minLength: Theme.Space.flush)
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.m)
        .frame(maxWidth: .infinity, alignment: .leading)
        .modifier(ComposerSurface())
    }

    private var actionTargetsRow: some View {
        HStack(spacing: Theme.Space.m) {
            releaseTargetPill(
                symbol: Theme.Icon.close,
                title: model.activeZone == .cancel ? String(localized: "Release to Cancel") : String(localized: "Slide up to cancel"),
                selected: model.activeZone == .cancel,
                activeColor: Theme.danger,
                activeFill: Theme.Diff.delFill
            )
            Spacer(minLength: Theme.Space.s)
            releaseTargetPill(
                symbol: Theme.Icon.edit,
                title: model.activeZone == .edit ? String(localized: "Release to Edit") : String(localized: "Slide right to edit"),
                selected: model.activeZone == .edit,
                activeColor: Theme.ai,
                activeFill: Theme.aiTint
            )
        }
        .padding(.horizontal, Theme.Space.xs)
    }

    private func releaseTargetPill(
        symbol: String,
        title: String,
        selected: Bool,
        activeColor: Color,
        activeFill: Color
    ) -> some View {
        HStack(spacing: Theme.Space.xs) {
            ThemedIcon(symbol)
                .font(Theme.Font.captionStrong)
            Text(title)
                .font(Theme.Font.captionStrong)
                .lineLimit(1)
                .minimumScaleFactor(0.8)
        }
        .foregroundStyle(selected ? activeColor : .secondary)
        .padding(.horizontal, Theme.Space.m)
        .scaledFrame(minHeight: Theme.Size.well)
        .background(surfaceFill, in: .capsule)
        .overlay {
            Capsule()
                .fill(selected ? activeFill : Theme.Fill.well)
        }
        .overlay {
            Capsule()
                .strokeBorder(selected ? activeColor : Theme.Shell.composerStroke, lineWidth: Theme.Size.hairline)
        }
        .scaleEffect(selected && !reduceMotion ? Theme.TalkCapsule.targetScale : 1)
        .animation(reduceMotion ? nil : Theme.Motion.state, value: selected)
    }
}
#endif
