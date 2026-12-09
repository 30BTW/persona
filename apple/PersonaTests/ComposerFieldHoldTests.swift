import CoreGraphics
import Foundation
import SwiftUI
import Testing
@testable import Persona

/// The field's tap / hold split and its release rule (#26755): a press on the unfocused field is the mic's hold, so
/// letting go keeps the words, a slide left drops them, and only a quick still press is a tap.
struct ComposerFieldHoldRuleTests {
    @Test func tapSlopBoundsStationaryTouch() {
        #expect(ComposerFieldHold.withinTapSlop(.zero))
        #expect(ComposerFieldHold.withinTapSlop(CGSize(width: 6, height: -6)))
        #expect(ComposerFieldHold.withinTapSlop(CGSize(width: Theme.FieldHold.tapSlop, height: 0)))
        #expect(!ComposerFieldHold.withinTapSlop(CGSize(width: Theme.FieldHold.tapSlop + 1, height: 0)))
        #expect(!ComposerFieldHold.withinTapSlop(CGSize(width: 0, height: -24)))
    }

    @Test func fieldHoldDelayIsSnappierThanTheMicHold() {
        #expect(Theme.FieldHold.delay == .milliseconds(220))
        #expect(Theme.FieldHold.delay < Theme.Hold.delay)
    }

    @Test func releaseInsertsUnlessSlidLeftLikeTheMic() {
        #expect(ComposerFieldHold.outcome(releasedAt: .zero) == .keep)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: 0, height: -140)) == .keep)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: 120, height: 0)) == .keep)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: -(Theme.Hold.releaseCancelDistance + 1), height: 0)) == .cancel)
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: -10, height: 0), velocity: CGSize(width: -2000, height: 0)) == .cancel)
        for t in [CGSize.zero, CGSize(width: -60, height: 10), CGSize(width: -130, height: 0)] {
            #expect(ComposerFieldHold.outcome(releasedAt: t) == DictationHold.onRelease(t, velocity: .zero))
        }
    }
}

/// One touch on the unfocused field (`ComposerFieldPress`): pressed at once, tap, hold, drift and system cancel.
struct ComposerFieldPressTests {
    @Test func touchDownIsPressedAtOnceAndAQuickStillLiftIsATap() {
        var press = ComposerFieldPress.idle
        #expect(!press.isPressed && !press.isTracking)
        press.down()
        #expect(press.isPressed && press.isTracking)
        let r1 = press.move(CGSize(width: 5, height: -4))
        #expect(r1 == nil)
        #expect(press.isPressed)
        let r2 = press.up(CGSize(width: 6, height: -4))
        #expect(r2 == .tap)
        #expect(press == .idle)
    }

    @Test func driftingOutOfTheSlopBeforeTheDelayIsNeitherTapNorHold() {
        var press = ComposerFieldPress.idle
        press.down()
        _ = press.move(CGSize(width: 0, height: -24))
        #expect(!press.isPressed)
        #expect(press.isTracking)
        let r3 = press.holdDue()
        #expect(!r3)
        // Back inside the slop: still spent, lifting does not focus the field.
        _ = press.move(.zero)
        let r4 = press.up(.zero)
        #expect(r4 == .none)
    }

    @Test func holdBeginsAfterTheDelayAndReleaseCountsFromWhereItBegan() {
        var press = ComposerFieldPress.idle
        press.down()
        _ = press.move(CGSize(width: 4, height: 3))
        let r5 = press.holdDue()
        #expect(r5)
        press.began(true)
        #expect(press.stage == .holding)
        #expect(press.isPressed)
        // Translations during the hold are from the hold's start, not the touch-down.
        let r6 = press.move(CGSize(width: 4 + 90, height: 3 - 120))
        #expect(r6 == CGSize(width: 90, height: -120))
        let outcome = press.up(CGSize(width: 4 + 90, height: 3 - 120))
        #expect(outcome == .release(CGSize(width: 90, height: -120)))
        // Up and right is no gesture of its own any more: letting go there keeps the words, as on the mic.
        if case .release(let t) = outcome { #expect(ComposerFieldHold.outcome(releasedAt: t) == .keep) }
        #expect(press == .idle)
    }

    @Test func refusedHoldLiftsToNothing() {
        var press = ComposerFieldPress.idle
        press.down()
        let r7 = press.holdDue()
        #expect(r7)
        press.began(false)
        #expect(press.stage == .spent)
        #expect(!press.isPressed)
        let r8 = press.up(.zero)
        #expect(r8 == .none)
    }

    @Test func systemCancelEndsAHoldWhereTheFingerLastWas() {
        var pressed = ComposerFieldPress.idle
        pressed.down()
        let r9 = pressed.cancel()
        #expect(r9 == .none)

        var holding = ComposerFieldPress.idle
        holding.down()
        let r10 = holding.holdDue()
        #expect(r10)
        holding.began(true)
        _ = holding.move(CGSize(width: -120, height: 0))
        let r11 = holding.cancel()
        #expect(r11 == .release(CGSize(width: -120, height: 0)))
        #expect(ComposerFieldHold.outcome(releasedAt: CGSize(width: -120, height: 0)) == .cancel)
        #expect(holding == .idle)
    }

    @Test func holdDueOnlyFromAPressInsideTheSlop() {
        var idle = ComposerFieldPress.idle
        let r12 = idle.holdDue()
        #expect(!r12)
        var holding = ComposerFieldPress.idle
        holding.down()
        let r13 = holding.holdDue()
        #expect(r13)
        holding.began(true)
        let again = holding.holdDue() // the timer firing again starts nothing new
        #expect(!again)
    }
}

/// `ComposerHold`, the one hold the mic and the field share, with a stand-in recognizer (no microphone).
@MainActor @Suite(.serialized)
struct ComposerHoldTests {
    @Test func keepAppendsWhatWasHeardAfterTheDraftWithoutSending() {
        let dictation = StandInDictation(streamed: "先跑单测")
        let hold = ComposerHold()
        var draft = "补充："
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(hold.begin(dictation, text: text, hints: ["上下文"], reduceMotion: true))
        #expect(hold.holding)
        #expect(hold.heard == "先跑单测")
        #expect(dictation.lastHints == ["补充：", "上下文"])
        #expect(draft == "补充：", "nothing reaches the draft while the finger is down")

        hold.finish(.keep, dictation, text: text, reduceMotion: true)
        #expect(draft == "补充： 先跑单测")
        #expect(!hold.holding)
        #expect(dictation.stops == [false])
    }

    @Test func cancelLeavesTheDraftAsItWas() {
        let dictation = StandInDictation(streamed: "误触语音")
        let hold = ComposerHold()
        var draft = "草稿"
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(hold.begin(dictation, text: text, reduceMotion: true))
        hold.finish(.cancel, dictation, text: text, reduceMotion: true)
        #expect(draft == "草稿")
        #expect(!hold.holding)
    }

    @Test func aSecondBeginWhileHoldingIsRefused() {
        let dictation = StandInDictation(streamed: "第一句")
        let hold = ComposerHold()
        var draft = ""
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(hold.begin(dictation, text: text, reduceMotion: true))
        #expect(!hold.begin(dictation, text: text, reduceMotion: true))
        #expect(dictation.starts == 1)
        hold.finish(.keep, dictation, text: text, reduceMotion: true)
        #expect(draft == "第一句")
        // Finished: a late release (the field's touch ending after a slide already dropped it) does nothing.
        hold.finish(.keep, dictation, text: text, reduceMotion: true)
        #expect(dictation.stops == [false])
    }

    @Test func liveCallRefusesTheHold() {
        let dictation = StandInDictation(refusal: "On a call")
        let hold = ComposerHold()
        var draft = ""
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(!hold.begin(dictation, text: text, reduceMotion: true))
        #expect(!hold.holding)
        #expect(dictation.starts == 0)
    }

    @Test func recognizerFailureEndsTheHoldWithoutTouchingTheDraft() {
        let dictation = StandInDictation(failure: "No speech")
        let hold = ComposerHold()
        var draft = "草稿"
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(hold.begin(dictation, text: text, reduceMotion: true))
        #expect(!hold.holding)
        #expect(draft == "草稿")
    }

    @Test func fieldPressedFollowsTheFinger() {
        let hold = ComposerHold()
        #expect(!hold.fieldPressed)
        hold.setFieldPressed(true)
        #expect(hold.fieldPressed)
        hold.setFieldPressed(false)
        #expect(!hold.fieldPressed)
    }
}

@MainActor
private final class StandInDictation: DictationStarting {
    var heard: String
    private let streamed: String
    private let settled: String
    private let failure: String?
    private let refusal: String?
    private(set) var starts = 0
    private(set) var lastHints: [String] = []
    private(set) var stops: [Bool] = []
    private(set) var finishes: [Bool] = []

    var callRefusal: String? { refusal }

    init(streamed: String = "", settled: String = "", failure: String? = nil, refusal: String? = nil) {
        self.heard = streamed
        self.streamed = streamed
        self.settled = settled
        self.failure = failure
        self.refusal = refusal
    }

    func start(hints: [String], update: @escaping (String) -> Void, failed: @escaping (String) -> Void) {
        starts += 1
        lastHints = hints
        if let failure {
            failed(failure)
            return
        }
        heard = streamed
        if !streamed.isEmpty { update(streamed) }
    }

    func finish(settling: Bool) async -> String {
        finishes.append(settling)
        heard = settled
        return settled
    }

    func stop(settling: Bool) {
        stops.append(settling)
    }
}
