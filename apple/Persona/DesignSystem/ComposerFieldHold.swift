#if os(iOS)
import BeautifulUI
import SwiftUI
import UIKit
import UIKit.UIGestureRecognizerSubclass

nonisolated extension Theme {
    /// A press on the unfocused composer field (`ComposerFieldHoldCatcher`): a tap focuses it, a hold dictates through
    /// the mic's own hold (`ComposerHold`, #26755), so the field and the mic are one voice entry.
    enum FieldHold {
        /// Maximum finger drift while waiting for a field press to become a hold (or count as a tap).
        static let tapSlop: CGFloat = 16
        /// How long a press on the unfocused field waits before it turns into a hold (`ComposerFieldPress`): shorter
        /// than the mic's `Theme.Hold.delay`, as the field's whole width is the target and a tap only focuses it.
        static let delay: Duration = .milliseconds(220)
    }
}

/// Pure rules for a press on the unfocused field.
nonisolated enum ComposerFieldHold {
    /// True while a touch has stayed close enough to its down point to count as a tap or start a stationary hold.
    static func withinTapSlop(_ translation: CGSize) -> Bool {
        hypot(translation.width, translation.height) <= Theme.FieldHold.tapSlop
    }

    /// What lifting a field hold at `translation` (from where the hold began) does: the mic's rule, so a slide left
    /// drops what was heard and any other release puts it into the draft (`DictationHold.onRelease`).
    static func outcome(releasedAt translation: CGSize, velocity: CGSize = .zero) -> DictationHold.Outcome {
        DictationHold.onRelease(translation, velocity: velocity)
    }
}

/// One touch on the unfocused field (`ComposerFieldHoldCatcher`), as pure rules: pressed on touch-down, a hold once
/// `Theme.FieldHold.delay` passes inside the tap slop, a tap when it lifts sooner inside the slop, and
/// nothing once it drifted out of the slop first (or the hold was refused). Translations are from the touch-down point.
nonisolated struct ComposerFieldPress: Equatable, Sendable {
    enum Stage: Equatable, Sendable {
        case idle
        /// Down and still inside the slop: shown pressed, waiting for the hold delay.
        case pressed
        /// Past the delay: the mic's hold is listening and follows the finger.
        case holding
        /// Drifted out of the slop before the delay, or the hold was refused: lifting does nothing.
        case spent
    }

    /// What lifting (or losing) the finger does.
    enum Outcome: Equatable, Sendable {
        case none
        /// Focus the field: a short press that stayed put.
        case tap
        /// End the hold where the finger is, relative to where the hold began. A touch the system takes mid-hold ends
        /// here too, where the finger last was: a slide left already past the cancel distance still drops the words.
        case release(CGSize)
    }

    static let idle = ComposerFieldPress(stage: .idle, translation: .zero, origin: .zero)

    private(set) var stage: Stage
    private(set) var translation: CGSize
    /// Where the finger was when the hold began: the slide counts from there.
    private(set) var origin: CGSize

    /// Drawn pressed (the field's well darkens) from touch-down until the touch lifts, drifts or the hold ends.
    var isPressed: Bool { stage == .pressed || stage == .holding }
    /// A touch is down: the catcher keeps taking it even if the field's state changes under the finger.
    var isTracking: Bool { stage != .idle }

    mutating func down() {
        self = Self.idle
        stage = .pressed
    }

    /// The finger moved; returns the hold's translation while holding, for the slide-to-cancel rule.
    mutating func move(_ to: CGSize) -> CGSize? {
        translation = to
        switch stage {
        case .pressed:
            if !ComposerFieldHold.withinTapSlop(to) { stage = .spent }
            return nil
        case .holding:
            return holdTranslation
        case .idle, .spent:
            return nil
        }
    }

    /// The hold delay passed: true when the press should start a hold now.
    mutating func holdDue() -> Bool {
        guard stage == .pressed, ComposerFieldHold.withinTapSlop(translation) else { return false }
        origin = translation
        return true
    }

    /// Whether the hold started (it refuses during a phone call, or while another take runs).
    mutating func began(_ ok: Bool) {
        guard stage == .pressed else { return }
        stage = ok ? .holding : .spent
    }

    mutating func up(_ at: CGSize) -> Outcome {
        translation = at
        let outcome: Outcome = switch stage {
        case .pressed: ComposerFieldHold.withinTapSlop(at) ? .tap : .none
        case .holding: .release(holdTranslation)
        case .idle, .spent: .none
        }
        self = Self.idle
        return outcome
    }

    mutating func cancel() -> Outcome {
        let outcome: Outcome = stage == .holding ? .release(holdTranslation) : .none
        self = Self.idle
        return outcome
    }

    private var holdTranslation: CGSize {
        CGSize(width: translation.width - origin.width, height: translation.height - origin.height)
    }
}

/// The touch layer over the unfocused field (`!focused && !barOn`, a draft or attachments too): a tap focuses the field
/// and raises the keyboard; a press held `Theme.FieldHold.delay` dictates through the mic's hold (`ComposerHold`,
/// #26755): the same strip and circle as holding the mic, letting go puts the words into the draft, sliding left drops
/// them. A UIKit view (`ComposerFieldTouchView`) takes the touch, not a SwiftUI drag over the text view: the vertical
/// `TextField`'s `UITextView` and the recognizers around it took the press from a `DragGesture` now and then. While the
/// field has the keyboard it lets every touch through, so selection, the caret and the paste menu are the text view's.
struct ComposerFieldHoldCatcher: View {
    var enabled: Bool
    let hold: ComposerHold
    let dictation: Dictation
    @Binding var text: String
    var hints: () -> [String]
    var tap: () -> Void

    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        ComposerFieldTouchLayer(enabled: enabled, events: events)
            .accessibilityHidden(true)
    }

    /// What the touch view reports, bound to this composer's hold and draft.
    private var events: ComposerFieldTouchView.Events {
        let hold = hold, dictation = dictation, text = $text, hints = hints, reduceMotion = reduceMotion, tap = tap
        return ComposerFieldTouchView.Events(
            pressed: { hold.setFieldPressed($0) },
            begin: { hold.begin(dictation, text: text, hints: hints(), reduceMotion: reduceMotion) },
            move: { translation in
                guard hold.holding else { return }
                hold.translation = translation
                if let outcome = DictationHold.whileHeld(translation) {
                    hold.finish(outcome, dictation, text: text, reduceMotion: reduceMotion)
                }
            },
            release: { translation in
                hold.finish(ComposerFieldHold.outcome(releasedAt: translation), dictation, text: text, reduceMotion: reduceMotion)
            },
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
        /// Start the hold; false when it was refused (a live call).
        var begin: () -> Bool = { false }
        var move: (CGSize) -> Void = { _ in }
        var release: (CGSize) -> Void = { _ in }
        var tap: () -> Void = {}
    }

    var events = Events()
    /// The field is unfocused and nothing else holds the bar: new touches are taken. Turned off mid-touch (the hold's
    /// own state changes under it), the touch already down still runs to its end.
    var enabled = false {
        didSet { syncInteraction() }
    }

    private var press = ComposerFieldPress.idle
    /// Holds the touch against the recognizers around the field (the chat's scroll, the card's tap): they wait while a
    /// press may still become a hold, give way once it does, and go on as usual after a tap or a drift.
    private let claim = ComposerFieldClaim()
    private weak var touch: UITouch?
    private var start: CGPoint = .zero
    private var timer: Task<Void, Never>?

    override init(frame: CGRect) {
        super.init(frame: frame)
        backgroundColor = .clear
        isOpaque = false
        isMultipleTouchEnabled = false
        isAccessibilityElement = false
        addGestureRecognizer(claim)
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
        let delay = Theme.FieldHold.delay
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
            claim.yield()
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

    /// The view is going away under a touch: a hold ends where the finger last was, nothing is sent.
    func cancelTouch() {
        guard touch != nil else { return }
        finish(press.cancel())
    }

    private func holdDue() {
        guard touch != nil, press.holdDue() else { return }
        press.began(events.begin())
        if press.isPressed { claim.take() } else {
            claim.yield()
            events.pressed(false)
        }
    }

    private func finish(_ outcome: ComposerFieldPress.Outcome) {
        timer?.cancel()
        timer = nil
        touch = nil
        claim.done()
        events.pressed(false)
        syncInteraction()
        switch outcome {
        case .none: break
        case .tap: events.tap()
        case .release(let translation): events.release(translation)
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

/// `ComposerFieldTouchView`'s stake in its touch: every other recognizer that sees the touch waits for this one to fail.
/// It fails on a tap or a drift (`yield`), so a scroll or a tap there goes on as usual, and begins once a hold starts
/// (`take`), so nothing else ends the hold mid-slide. It never takes the touch from the view (`cancelsTouchesInView`).
final class ComposerFieldClaim: UIGestureRecognizer {
    override init(target: Any?, action: Selector?) {
        super.init(target: target, action: action)
        cancelsTouchesInView = false
        delaysTouchesBegan = false
        delaysTouchesEnded = false
    }

    convenience init() { self.init(target: nil, action: nil) }

    func take() { if state == .possible { state = .began } }
    func yield() { if state == .possible { state = .failed } }
    func done() {
        switch state {
        case .began, .changed: state = .ended
        case .possible: state = .failed
        default: break
        }
    }

    override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent) {
        if state == .began || state == .changed { state = .changed }
    }

    override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent) { done() }

    override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent) {
        state = (state == .began || state == .changed) ? .cancelled : .failed
    }

    override func shouldBeRequiredToFail(by other: UIGestureRecognizer) -> Bool { true }
    override func canBePrevented(by other: UIGestureRecognizer) -> Bool { false }
}

/// The unfocused, empty field's look (`ShellComposerBar`): a soft well with "Hold to transcribe" centered in it,
/// WeChat's 「按住 说话」 strip. It darkens under the finger (`ComposerHold.fieldPressed`) the moment it is touched.
/// Drawn only: the field and its catcher take the touches, VoiceOver reads the field's own label and hint.
struct ComposerHoldHint: View {
    let hold: ComposerHold
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        Text("Hold to transcribe")
            .font(Theme.Font.body)
            .foregroundStyle(.secondary)
            .lineLimit(1)
            .minimumScaleFactor(0.75)
            .padding(.horizontal, Theme.Space.m)
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background {
                Capsule()
                    .fill(hold.fieldPressed ? Theme.Fill.pressed : Theme.Fill.well)
                    .scaledFrame(minHeight: Theme.Size.wellL)
                    .padding(.vertical, Theme.Space.xs)
                    .animation(reduceMotion ? nil : Theme.Motion.state, value: hold.fieldPressed)
            }
            .allowsHitTesting(false)
            .accessibilityHidden(true)
    }
}
#endif
