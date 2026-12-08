import XCTest

/// End-to-end UI tests for the WeChat-style "Hold to Transcribe" composer capsule (`ComposerTalkCapsule`):
/// toggling between keyboard and capsule modes, keeping Voice Chat (`shell-composer-voice`) distinct on the right,
/// holding the capsule to send, sliding up to cancel, sliding up-right to edit in the field, and long-pressing the
/// unfocused field directly (#25775): anywhere across it, padding included, with or without a draft, while a short tap
/// still raises the keyboard. Runs against `scripts/mock/mock_hub.py` (`TEST_RUNNER_PERSONA_MOCK_HUB`).
final class ComposerTalkCapsuleUITests: XCTestCase {
    private let main = "server/b2e4d6f8-0000-4000-8000-000000000001"
    private let sampleWords = "voice capsule transcript"
    private var app: XCUIApplication!
    private var hub = ""

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard let mockHub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)")
        }
        hub = mockHub
    }

    override func tearDown() {
        app?.terminate()
        super.tearDown()
    }

    private var modeToggle: XCUIElement { app.buttons["shell-composer-talk-mode"].firstMatch }
    private var capsule: XCUIElement { app.buttons["shell-composer-talk-capsule"].firstMatch }
    private var field: XCUIElement { app.descendants(matching: .any)["shell-composer-field"].firstMatch }
    private var voice: XCUIElement { app.buttons["shell-composer-voice"].firstMatch }
    private var plus: XCUIElement { app.buttons["shell-composer-add"].firstMatch }

    @MainActor private var draft: String {
        let value = field.value as? String ?? ""
        return value == field.placeholderValue ? "" : value
    }

    @MainActor private func openMain(_ extra: [String] = []) {
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app = XCUIApplication()
        app.launchArguments = [
            "-pairURL", pair,
            "-app.tab", "assistant",
            "-tab", "assistant",
            "-openAssistant", main,
            "-showDictationSample", sampleWords,
        ] + extra
        app.launchPinned()
        XCTAssertTrue(field.waitForExistence(timeout: 30), "composer field missing")
        clearDraftIfNeeded()
    }

    @MainActor private func clearDraftIfNeeded() {
        guard !draft.isEmpty else { return }
        let hide = app.buttons["shell-composer-dismiss-keyboard"].firstMatch
        field.tap()
        _ = hide.waitForExistence(timeout: 5)
        field.coordinate(withNormalizedOffset: CGVector(dx: 0.95, dy: 0.9)).tap()
        field.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: draft.count + 2))
        if hide.exists { hide.tap() }
        sleep(2)
    }

    private func sentMessages() throws -> [String] {
        let data = try Data(contentsOf: URL(string: hub + "/mock/sent")!)
        let json = try JSONSerialization.jsonObject(with: data) as? [String: Any]
        return ((json?["sent"] as? [Any]) ?? []).map { "\($0)" }
    }

    @MainActor private func centerCoordinate(of element: XCUIElement) -> XCUICoordinate {
        let frame = element.frame
        return app.coordinate(withNormalizedOffset: .zero).withOffset(CGVector(dx: frame.midX, dy: frame.midY))
    }

    @MainActor func testModeToggleSwitchesCapsuleAndKeepsVoiceCallButtonDistinct() {
        openMain()
        XCTAssertTrue(modeToggle.exists && modeToggle.isHittable, "talk mode toggle missing")
        let hadVoice = voice.exists

        modeToggle.tap()
        XCTAssertTrue(capsule.waitForExistence(timeout: 5) && capsule.isHittable, "hold-to-talk capsule did not appear")
        XCTAssertTrue(plus.exists && plus.isHittable, "+ button must stay reachable")
        if hadVoice {
            XCTAssertTrue(voice.exists && voice.isHittable, "right-side Voice Chat handset must stay separate and hittable")
            XCTAssertLessThanOrEqual(capsule.frame.maxX, voice.frame.minX + 2, "capsule overlapped Voice Chat button")
        }

        modeToggle.tap()
        XCTAssertTrue(field.waitForExistence(timeout: 5), "field did not return when switching back to keyboard")
        XCTAssertTrue(app.keyboards.firstMatch.waitForExistence(timeout: 5), "switching back to keyboard should focus field")
    }

    @MainActor func testHoldCapsuleAndReleaseSendsTranscript() throws {
        openMain()
        let before = try sentMessages().count
        modeToggle.tap()
        XCTAssertTrue(capsule.waitForExistence(timeout: 5))

        capsule.press(forDuration: 2.2)

        let deadline = Date.now.addingTimeInterval(5)
        while try sentMessages().count == before, Date.now < deadline { usleep(200_000) }
        let all = try sentMessages()
        XCTAssertEqual(all.count, before + 1, "releasing on the capsule did not send")
        XCTAssertTrue(all.last?.contains(sampleWords) == true, "unexpected sent payload: \(all.last ?? "")")
        XCTAssertTrue(capsule.exists, "persistent capsule mode should remain active for consecutive holds")
    }

    @MainActor func testHoldCapsuleAndSlideUpCancelsWithoutSending() throws {
        openMain()
        let before = try sentMessages().count
        modeToggle.tap()
        XCTAssertTrue(capsule.waitForExistence(timeout: 5))

        let start = centerCoordinate(of: capsule)
        start.press(forDuration: 2.0, thenDragTo: start.withOffset(CGVector(dx: 0, dy: -110)))
        sleep(1)

        XCTAssertEqual(try sentMessages().count, before, "sliding up should cancel without sending")
    }

    @MainActor func testHoldCapsuleAndSlideUpRightFillsDraftForEditing() throws {
        openMain()
        let before = try sentMessages().count
        modeToggle.tap()
        XCTAssertTrue(capsule.waitForExistence(timeout: 5))

        let start = centerCoordinate(of: capsule)
        start.press(forDuration: 2.2, thenDragTo: start.withOffset(CGVector(dx: 84, dy: -110)))

        XCTAssertTrue(field.waitForExistence(timeout: 5), "edit release should return to text field")
        XCTAssertEqual(draft, sampleWords, "edit release did not populate draft")
        XCTAssertEqual(try sentMessages().count, before, "edit release must not send immediately")
        clearDraftIfNeeded()
    }

    /// A point of the field in the app's coordinates: `dx`, `dy` as fractions of its frame, then `ox`, `oy` points
    /// further (outside the text view, into the field's own padding).
    @MainActor private func fieldPoint(_ dx: CGFloat, _ dy: CGFloat, ox: CGFloat = 0, oy: CGFloat = 0) -> XCUICoordinate {
        let frame = field.frame
        return app.coordinate(withNormalizedOffset: .zero)
            .withOffset(CGVector(dx: frame.minX + frame.width * dx + ox, dy: frame.minY + frame.height * dy + oy))
    }

    @MainActor private func waitForSend(after before: Int, timeout: TimeInterval = 6) throws -> [String] {
        let deadline = Date.now.addingTimeInterval(timeout)
        while try sentMessages().count == before, Date.now < deadline { usleep(200_000) }
        return try sentMessages()
    }

    /// Types `words` into the focused field, then hides the keyboard: the card stays open around an unfocused draft.
    @MainActor private func leaveUnfocusedDraft(_ words: String) {
        field.tap()
        XCTAssertTrue(app.keyboards.firstMatch.waitForExistence(timeout: 5), "tap did not raise the keyboard")
        field.typeText(words)
        let hide = app.buttons["shell-composer-dismiss-keyboard"].firstMatch
        XCTAssertTrue(hide.waitForExistence(timeout: 5))
        hide.tap()
        XCTAssertTrue(app.keyboards.firstMatch.waitForNonExistence(timeout: 5), "keyboard stayed up")
        XCTAssertEqual(draft, words)
    }

    @MainActor func testShortTapOnUnfocusedFieldRaisesKeyboardWithoutDictating() throws {
        openMain()
        let before = try sentMessages().count
        XCTAssertFalse(app.keyboards.firstMatch.exists)
        fieldPoint(0.5, 0.5).tap()
        XCTAssertTrue(app.keyboards.firstMatch.waitForExistence(timeout: 5), "a short tap must focus the field")
        XCTAssertTrue(app.buttons["shell-composer-dismiss-keyboard"].firstMatch.waitForExistence(timeout: 3))
        // Focused, the text view takes touches again: typing goes in where the caret is.
        field.typeText("abc")
        XCTAssertEqual(draft, "abc")
        XCTAssertEqual(try sentMessages().count, before, "a tap must not send")
        clearDraftIfNeeded()
    }

    @MainActor func testHoldAnywhereAcrossTheUnfocusedFieldSends() throws {
        // Leading padding, the middle, and trailing padding (just outside the text view, inside the field's box).
        let points: [(CGFloat, CGFloat, CGFloat, String)] = [(0, 0.5, -2, "leading"), (0.5, 0.5, 0, "center"), (1, 0.5, 2, "trailing")]
        for (dx, dy, ox, name) in points {
            openMain()
            let before = try sentMessages().count
            fieldPoint(dx, dy, ox: ox).press(forDuration: 2.2)
            let all = try waitForSend(after: before)
            XCTAssertEqual(all.count, before + 1, "a hold at the field's \(name) did not send")
            XCTAssertTrue(all.last?.contains(sampleWords) == true, "unexpected payload from the \(name) hold: \(all.last ?? "")")
            XCTAssertFalse(app.keyboards.firstMatch.exists, "the lift ending a hold must not raise the keyboard (\(name))")
            app.terminate()
        }
    }

    @MainActor func testHoldOnUnfocusedDraftAppendsAndSends() throws {
        openMain()
        leaveUnfocusedDraft("draft note")
        let before = try sentMessages().count
        fieldPoint(0.5, 0.5).press(forDuration: 2.2)
        let all = try waitForSend(after: before)
        XCTAssertEqual(all.count, before + 1, "a hold on an unfocused draft did not send")
        XCTAssertTrue(all.last?.contains("draft note " + sampleWords) == true, "the words were not appended: \(all.last ?? "")")
    }

    @MainActor func testHoldOnUnfocusedDraftSlideUpCancelsAndKeepsTheDraft() throws {
        openMain()
        leaveUnfocusedDraft("keep me")
        let before = try sentMessages().count
        let start = fieldPoint(0.5, 0.5)
        start.press(forDuration: 1.6, thenDragTo: start.withOffset(CGVector(dx: 0, dy: -120)))
        sleep(2)
        XCTAssertEqual(try sentMessages().count, before, "sliding up must cancel without sending")
        XCTAssertEqual(draft, "keep me", "cancel must leave the draft as it was")
        XCTAssertFalse(app.keyboards.firstMatch.exists, "cancel must not raise the keyboard")
        clearDraftIfNeeded()
    }

    @MainActor func testHoldOnUnfocusedFieldSlideUpRightFillsDraftForEditing() throws {
        openMain()
        let before = try sentMessages().count
        let start = fieldPoint(0.5, 0.5)
        start.press(forDuration: 2.2, thenDragTo: start.withOffset(CGVector(dx: 84, dy: -120)))
        XCTAssertTrue(app.keyboards.firstMatch.waitForExistence(timeout: 6), "edit release should focus the field")
        XCTAssertEqual(draft, sampleWords, "edit release did not put the words in the draft")
        XCTAssertEqual(try sentMessages().count, before, "edit release must not send")
        clearDraftIfNeeded()
    }

    @MainActor func testDirectLongPressOnCollapsedFieldTranscribesAndSends() throws {
        openMain()
        let before = try sentMessages().count
        let start = centerCoordinate(of: field)

        start.press(forDuration: 2.4)

        let deadline = Date.now.addingTimeInterval(5)
        while try sentMessages().count == before, Date.now < deadline { usleep(200_000) }
        let all = try sentMessages()
        XCTAssertEqual(all.count, before + 1, "direct long-press on collapsed field did not send")
        XCTAssertTrue(all.last?.contains(sampleWords) == true, "unexpected sent payload: \(all.last ?? "")")
        XCTAssertFalse(capsule.exists, "transient field hold should return to text mode after release")
    }
}
