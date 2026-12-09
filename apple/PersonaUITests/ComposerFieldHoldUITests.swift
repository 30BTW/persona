import XCTest

/// End-to-end UI tests for the composer's one voice entry (#26755): a single mic beside Voice Chat, and a hold on the
/// unfocused field that runs the mic's own hold (`ComposerFieldHold`): anywhere across it, padding included, with or
/// without a draft, letting go puts the words into the draft without sending, sliding left drops them, and a short
/// tap still raises the keyboard. The mic's own tap / hold split is in `DictationBarTests`. Runs against
/// `scripts/mock/mock_hub.py` (`TEST_RUNNER_PERSONA_MOCK_HUB`).
final class ComposerFieldHoldUITests: XCTestCase {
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

    private var mic: XCUIElement { app.buttons["shell-composer-mic"].firstMatch }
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

    @MainActor func testOneMicBesideVoiceChatAndNoSeparateTalkModeButton() {
        openMain()
        XCTAssertFalse(app.buttons["shell-composer-talk-mode"].exists, "the separate hold-to-talk mode button must be gone")
        XCTAssertTrue(mic.exists && mic.isHittable, "the composer's mic is missing")
        XCTAssertEqual(app.buttons.matching(identifier: "shell-composer-mic").count, 1, "the composer must show one mic")
        XCTAssertTrue(plus.exists && plus.isHittable, "+ must stay reachable")
        if voice.exists {
            XCTAssertTrue(voice.isHittable, "Voice Chat must stay its own button")
            XCTAssertFalse(mic.frame.intersects(voice.frame), "the mic overlapped Voice Chat")
        }
    }

    /// A point of the field in the app's coordinates: `dx`, `dy` as fractions of its frame, then `ox`, `oy` points
    /// further (outside the text view, into the field's own padding).
    @MainActor private func fieldPoint(_ dx: CGFloat, _ dy: CGFloat, ox: CGFloat = 0, oy: CGFloat = 0) -> XCUICoordinate {
        let frame = field.frame
        return app.coordinate(withNormalizedOffset: .zero)
            .withOffset(CGVector(dx: frame.minX + frame.width * dx + ox, dy: frame.minY + frame.height * dy + oy))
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

    @MainActor func testHoldAnywhereAcrossTheUnfocusedFieldInsertsWithoutSending() throws {
        // Leading padding, the middle, and trailing padding (just outside the text view, inside the field's box).
        let points: [(CGFloat, CGFloat, CGFloat, String)] = [(0, 0.5, -2, "leading"), (0.5, 0.5, 0, "center"), (1, 0.5, 2, "trailing")]
        for (dx, dy, ox, name) in points {
            openMain()
            let before = try sentMessages().count
            fieldPoint(dx, dy, ox: ox).press(forDuration: 3)
            XCTAssertTrue(waitForDraft(sampleWords), "a hold at the field's \(name) did not put the words in the draft: \(draft)")
            XCTAssertEqual(try sentMessages().count, before, "letting go of a hold at the \(name) must not send")
            XCTAssertFalse(app.keyboards.firstMatch.exists, "the lift ending a hold must not raise the keyboard (\(name))")
            app.terminate()
        }
    }

    @MainActor func testHoldOnUnfocusedDraftAppendsWithoutSending() throws {
        openMain()
        leaveUnfocusedDraft("draft note")
        let before = try sentMessages().count
        fieldPoint(0.5, 0.5).press(forDuration: 3)
        XCTAssertTrue(waitForDraft("draft note " + sampleWords), "the words were not appended: \(draft)")
        XCTAssertEqual(try sentMessages().count, before, "a hold must not send")
        clearDraftIfNeeded()
    }

    @MainActor func testHoldOnUnfocusedDraftSlideLeftCancelsAndKeepsTheDraft() throws {
        openMain()
        leaveUnfocusedDraft("keep me")
        let before = try sentMessages().count
        let start = fieldPoint(0.6, 0.5)
        start.press(forDuration: 1.6, thenDragTo: start.withOffset(CGVector(dx: -220, dy: 0)))
        sleep(2)
        XCTAssertEqual(try sentMessages().count, before, "sliding left must cancel without sending")
        XCTAssertEqual(draft, "keep me", "cancel must leave the draft as it was")
        XCTAssertFalse(app.keyboards.firstMatch.exists, "cancel must not raise the keyboard")
        clearDraftIfNeeded()
    }

    @MainActor private func waitForDraft(_ words: String, timeout: TimeInterval = 6) -> Bool {
        let deadline = Date.now.addingTimeInterval(timeout)
        while draft != words, Date.now < deadline { usleep(200_000) }
        return draft == words
    }
}
