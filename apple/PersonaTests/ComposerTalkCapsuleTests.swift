import CoreGraphics
import Foundation
import SwiftUI
import Testing
@testable import Persona

/// Pure geometry and text joining tests for the WeChat-style hold-to-transcribe capsule (`ComposerTalkHold`).
struct ComposerTalkHoldTests {
    @Test func releaseOnOrNearTheBarSends() {
        #expect(ComposerTalkHold.zone(for: .zero) == .send)
        #expect(ComposerTalkHold.zone(for: CGSize(width: 80, height: -20)) == .send)
        #expect(ComposerTalkHold.zone(for: CGSize(width: -120, height: -(Theme.TalkCapsule.liftDistance - 1))) == .send)
        // Drifting downward stays in send.
        #expect(ComposerTalkHold.zone(for: CGSize(width: 0, height: 48)) == .send)
    }

    @Test func slidingStraightUpOrUpLeftCancels() {
        #expect(ComposerTalkHold.zone(for: CGSize(width: 0, height: -Theme.TalkCapsule.liftDistance)) == .cancel)
        #expect(ComposerTalkHold.zone(for: CGSize(width: -90, height: -110)) == .cancel)
        #expect(ComposerTalkHold.zone(for: CGSize(width: Theme.TalkCapsule.editOffset - 1, height: -80)) == .cancel)
    }

    @Test func slidingUpAndRightSelectsEdit() {
        #expect(ComposerTalkHold.zone(for: CGSize(width: Theme.TalkCapsule.editOffset, height: -Theme.TalkCapsule.liftDistance)) == .edit)
        #expect(ComposerTalkHold.zone(for: CGSize(width: 96, height: -120)) == .edit)
    }

    @Test func tapSlopBoundsStationaryTouch() {
        #expect(ComposerTalkHold.withinTapSlop(.zero))
        #expect(ComposerTalkHold.withinTapSlop(CGSize(width: 6, height: -6)))
        #expect(!ComposerTalkHold.withinTapSlop(CGSize(width: 24, height: 0)))
        #expect(!ComposerTalkHold.withinTapSlop(CGSize(width: 0, height: -24)))
    }

    @Test func fieldHoldDelayIsSnappierThanTheMicHold() {
        #expect(Theme.TalkCapsule.fieldHoldDelay == .milliseconds(220))
        #expect(Theme.TalkCapsule.fieldHoldDelay < Theme.Hold.delay)
        #expect(ComposerTalkHold.withinTapSlop(CGSize(width: Theme.TalkCapsule.tapSlop, height: 0)))
        #expect(!ComposerTalkHold.withinTapSlop(CGSize(width: Theme.TalkCapsule.tapSlop + 1, height: 0)))
    }

    @Test func joinedAppendsTranscribedWordsCleanly() {
        #expect(ComposerTalkHold.joined("", "帮我总结会议") == "帮我总结会议")
        #expect(ComposerTalkHold.joined("补充：", "先跑单测") == "补充： 先跑单测")
        #expect(ComposerTalkHold.joined("补充： ", "先跑单测") == "补充： 先跑单测")
        #expect(ComposerTalkHold.joined("已有草稿", "") == "已有草稿")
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
        if case .release(let t) = outcome { #expect(ComposerTalkHold.zone(for: t) == .edit) }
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

    @Test func systemCancelAbandonsOnlyAHold() {
        var pressed = ComposerFieldPress.idle
        pressed.down()
        let r9 = pressed.cancel()
        #expect(r9 == .none)

        var holding = ComposerFieldPress.idle
        holding.down()
        let r10 = holding.holdDue()
        #expect(r10)
        holding.began(true)
        let r11 = holding.cancel()
        #expect(r11 == .abandon)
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

/// State-machine tests for `ComposerTalkCapsuleModel` using a deterministic `DictationStarting` stand-in (no microphone).
@MainActor @Suite(.serialized)
struct ComposerTalkCapsuleModelTests {
    @Test func releaseInSendZoneAppendsTranscriptAndCallsSendIncludingQueuedFlow() async {
        let dictation = StandInDictation(streamed: "补一条排队说明", settled: "补一条排队说明")
        let capsule = ComposerTalkCapsuleModel()
        var draft = ""
        var sentPayloads: [String] = []
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(capsule.begin(dictation, text: text, hints: ["上下文"], transient: true, reduceMotion: true))
        #expect(capsule.isHolding)
        #expect(capsule.isTransientHolding)
        #expect(capsule.heard == "补一条排队说明")
        #expect(dictation.lastHints == ["", "上下文"])

        capsule.release(dictation, text: text, reduceMotion: true, send: {
            sentPayloads.append(draft)
            draft = "" // Mirrors ChatView / StarterComposer clearing the draft once queued or sent.
            return true
        }, edit: {})

        await Self.waitUntil { !capsule.isActive }
        #expect(sentPayloads == ["补一条排队说明"])
        #expect(draft.isEmpty)
        #expect(!capsule.modeOn)
        #expect(dictation.finishes == [true])
    }

    @Test func releaseInCancelZoneDropsHeardWordsAndKeepsExistingDraft() {
        let dictation = StandInDictation(streamed: "误触语音", settled: "误触语音")
        let capsule = ComposerTalkCapsuleModel()
        var draft = "保留原草稿"
        var sendCount = 0
        var editCount = 0
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(capsule.begin(dictation, text: text, transient: false, reduceMotion: true))
        capsule.move(CGSize(width: 0, height: -(Theme.TalkCapsule.liftDistance + 20)))
        #expect(capsule.activeZone == .cancel)

        capsule.release(dictation, text: text, reduceMotion: true, send: {
            sendCount += 1
            return true
        }, edit: {
            editCount += 1
        })

        #expect(!capsule.isActive)
        #expect(draft == "保留原草稿")
        #expect(sendCount == 0)
        #expect(editCount == 0)
        #expect(dictation.stops == [true])
    }

    @Test func releaseInEditZoneFillsDraftExitsCapsuleModeAndFocusesEditor() async {
        let dictation = StandInDictation(streamed: "先改一下措辞", settled: "先改一下措辞")
        let capsule = ComposerTalkCapsuleModel()
        var draft = "前缀"
        var sendCount = 0
        var focused = false
        let text = Binding(get: { draft }, set: { draft = $0 })

        capsule.toggleMode(dictation, isListening: false, reduceMotion: true, commitAndBlur: {}, focusField: {})
        #expect(capsule.modeOn)

        #expect(capsule.begin(dictation, text: text, transient: false, reduceMotion: true))
        capsule.move(CGSize(width: Theme.TalkCapsule.editOffset + 16, height: -(Theme.TalkCapsule.liftDistance + 16)))
        #expect(capsule.activeZone == .edit)

        capsule.release(dictation, text: text, reduceMotion: true, send: {
            sendCount += 1
            return true
        }, edit: {
            focused = true
        })

        await Self.waitUntil { !capsule.isActive }
        #expect(draft == "前缀 先改一下措辞")
        #expect(!capsule.modeOn)
        #expect(focused)
        #expect(sendCount == 0)
    }

    @Test func persistentModeRemainsOnAfterSendingSoUserCanContinueHolding() async {
        let dictation = StandInDictation(streamed: "第一条语音", settled: "第一条语音")
        let capsule = ComposerTalkCapsuleModel()
        var draft = ""
        var sentCount = 0
        let text = Binding(get: { draft }, set: { draft = $0 })

        capsule.toggleMode(dictation, isListening: false, reduceMotion: true, commitAndBlur: {}, focusField: {})
        #expect(capsule.modeOn)

        #expect(capsule.begin(dictation, text: text, transient: false, reduceMotion: true))
        capsule.release(dictation, text: text, reduceMotion: true, send: {
            sentCount += 1
            draft = ""
            return true
        }, edit: {})

        await Self.waitUntil { !capsule.isActive }
        #expect(sentCount == 1)
        #expect(capsule.modeOn)
    }

    @Test func emptySpeechDoesNotTriggerBlankSend() async {
        let dictation = StandInDictation(streamed: "   ", settled: "   ")
        let capsule = ComposerTalkCapsuleModel()
        var draft = ""
        var sendCount = 0
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(capsule.begin(dictation, text: text, transient: true, reduceMotion: true))
        capsule.release(dictation, text: text, reduceMotion: true, send: {
            sendCount += 1
            return true
        }, edit: {})

        await Self.waitUntil { !capsule.isActive }
        #expect(sendCount == 0)
        #expect(draft.isEmpty)
    }

    @Test func gatedSendKeepsWordsInDraftAndRevealsTextMode() async {
        let dictation = StandInDictation(streamed: "先保存草稿", settled: "先保存草稿")
        let capsule = ComposerTalkCapsuleModel()
        var draft = ""
        let text = Binding(get: { draft }, set: { draft = $0 })

        capsule.toggleMode(dictation, isListening: false, reduceMotion: true, commitAndBlur: {}, focusField: {})
        #expect(capsule.begin(dictation, text: text, transient: false, reduceMotion: true))
        capsule.release(dictation, text: text, reduceMotion: true, send: { false }, edit: {})

        await Self.waitUntil { !capsule.isActive }
        #expect(draft == "先保存草稿")
        #expect(!capsule.modeOn)
    }

    @Test func liveCallRefusalBlocksHoldBeforeOpeningOverlay() {
        let dictation = StandInDictation(refusal: "通话中无法听写")
        let capsule = ComposerTalkCapsuleModel()
        var draft = ""
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(!capsule.begin(dictation, text: text, transient: false, reduceMotion: true))
        #expect(!capsule.isActive)
        #expect(dictation.starts == 0)
    }

    @Test func abandonAndResetPreserveUncommittedWordsOnceWithoutSending() {
        let dictation = StandInDictation(streamed: "半句语音", settled: "半句语音")
        let capsule = ComposerTalkCapsuleModel()
        var draft = "原本"
        let text = Binding(get: { draft }, set: { draft = $0 })

        capsule.toggleMode(dictation, isListening: false, reduceMotion: true, commitAndBlur: {}, focusField: {})
        #expect(capsule.begin(dictation, text: text, transient: false, reduceMotion: true))

        capsule.abandon(dictation, text: text, reduceMotion: true)
        #expect(draft == "原本 半句语音")
        #expect(!capsule.modeOn)
        #expect(!capsule.isActive)

        // Subsequent reset on disappear must not append a second time.
        capsule.reset(dictation, text: text)
        #expect(draft == "原本 半句语音")
    }

    @Test func beginWhileActiveIsIgnoredWithoutClobberingTake() {
        let dictation = StandInDictation(streamed: "正在说话", settled: "正在说话")
        let capsule = ComposerTalkCapsuleModel()
        var draft = "草稿"
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(capsule.begin(dictation, text: text, transient: false, reduceMotion: true))
        #expect(!capsule.begin(dictation, text: text, transient: true, reduceMotion: true))
        #expect(dictation.starts == 1)
        #expect(capsule.isHolding)
        #expect(!capsule.isTransientHolding)
    }

    @Test func dictationFailureClosesActiveHoldWithoutChangingDraft() {
        let dictation = StandInDictation(failure: "无法打开麦克风")
        let capsule = ComposerTalkCapsuleModel()
        var draft = "原有草稿"
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(capsule.begin(dictation, text: text, transient: false, reduceMotion: true))
        #expect(!capsule.isActive)
        #expect(draft == "原有草稿")
    }

    @Test func listeningEndedMidHoldPreservesWordsAndExitsCapsuleMode() {
        let dictation = StandInDictation(streamed: "超时前的语音", settled: "超时前的语音")
        let capsule = ComposerTalkCapsuleModel()
        var draft = "前文"
        let text = Binding(get: { draft }, set: { draft = $0 })

        capsule.toggleMode(dictation, isListening: false, reduceMotion: true, commitAndBlur: {}, focusField: {})
        #expect(capsule.begin(dictation, text: text, transient: false, reduceMotion: true))

        capsule.listeningEnded(dictation, text: text, reduceMotion: true)
        #expect(draft == "前文 超时前的语音")
        #expect(!capsule.modeOn)
        #expect(!capsule.isActive)
        #expect(dictation.stops == [true])
    }

    @Test func fieldPressedFollowsTheFingerAndResetClearsIt() {
        let dictation = StandInDictation()
        let capsule = ComposerTalkCapsuleModel()
        var draft = ""
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(!capsule.fieldPressed)
        capsule.setFieldPressed(true)
        #expect(capsule.fieldPressed)
        capsule.setFieldPressed(false)
        #expect(!capsule.fieldPressed)
        capsule.setFieldPressed(true)
        capsule.reset(dictation, text: text)
        #expect(!capsule.fieldPressed)
    }

    @Test func unfocusedDraftTransientHoldAppendsAndSends() async {
        let dictation = StandInDictation(streamed: "再补一句", settled: "再补一句")
        let capsule = ComposerTalkCapsuleModel()
        var draft = "已有草稿"
        var sent: [String] = []
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(capsule.begin(dictation, text: text, transient: true, reduceMotion: true))
        #expect(dictation.lastHints == ["已有草稿"])
        capsule.release(dictation, text: text, reduceMotion: true, send: {
            sent.append(draft)
            draft = ""
            return true
        }, edit: {})

        await Self.waitUntil { !capsule.isActive }
        #expect(sent == ["已有草稿 再补一句"])
        #expect(!capsule.modeOn)
    }

    @Test func unfocusedDraftTransientHoldCancelKeepsDraftAndAttachmentsUntouched() {
        let dictation = StandInDictation(streamed: "不要了", settled: "不要了")
        let capsule = ComposerTalkCapsuleModel()
        var draft = "原稿不动"
        var sends = 0
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(capsule.begin(dictation, text: text, transient: true, reduceMotion: true))
        capsule.move(CGSize(width: -10, height: -(Theme.TalkCapsule.liftDistance + 8)))
        capsule.release(dictation, text: text, reduceMotion: true, send: {
            sends += 1
            return true
        }, edit: {})

        #expect(draft == "原稿不动")
        #expect(sends == 0)
        #expect(!capsule.isActive)
    }

    @Test func transientHoldAbandonedBySystemKeepsHeardWordsAfterDraft() {
        let dictation = StandInDictation(streamed: "被来电打断", settled: "被来电打断")
        let capsule = ComposerTalkCapsuleModel()
        var draft = "草稿"
        let text = Binding(get: { draft }, set: { draft = $0 })

        #expect(capsule.begin(dictation, text: text, transient: true, reduceMotion: true))
        capsule.abandon(dictation, text: text, reduceMotion: true)
        #expect(draft == "草稿 被来电打断")
        #expect(!capsule.isActive)
        #expect(dictation.stops == [true])
    }

    private static func waitUntil(_ condition: () -> Bool) async {
        for _ in 0..<200 {
            if condition() { return }
            try? await Task.sleep(for: .milliseconds(10))
        }
        Issue.record("Timed out waiting for ComposerTalkCapsuleModel state")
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
