import XCTest

/// A live card pinned to the top of its conversation (#23000), as the owner chose it (option B): the local mock serves
/// the shared progress card, then pins it with a status line and counts; the real app moves it from the transcript into
/// a count card under the top bar (the title, the status, the hub's counts), which opens in place: the card grows and the
/// conversation keeps its newest lines in view under it, never under the card; the open card ends between two rows and
/// scrolls inside under the count row, resting at its end with no line cut under the row; the count row folds it, and a
/// newer card arrives folded.
/// TEST_RUNNER_PERSONA_MOCK_HUB=http://127.0.0.1:<port> xcodebuild test … -only-testing:PersonaUITests/AssistantPinnedCardTests
/// For dark, `xcrun simctl ui <udid> appearance dark` first and `TEST_RUNNER_PERSONA_LOOK=dark`.
final class AssistantPinnedCardTests: XCTestCase {
    @MainActor private var app: XCUIApplication!
    /// The simulator's look (`TEST_RUNNER_PERSONA_LOOK`, set with `simctl ui <udid> appearance` before the run): the app
    /// follows it (`-ui.scheme system`), so it keeps its icon and the system's "You have changed the icon" alert never
    /// comes up over the screenshots.
    private let look = ProcessInfo.processInfo.environment["PERSONA_LOOK"] ?? "light"

    override func setUpWithError() throws { continueAfterFailure = false }

    private func mock() throws -> URL {
        guard let raw = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"],
              let url = URL(string: raw), url.scheme == "http", url.host == "127.0.0.1" else {
            throw XCTSkip("needs the dedicated loopback assistant_views_hub.py fixture")
        }
        return url
    }

    private func post(_ path: String, at hub: URL) async throws {
        var request = URLRequest(url: hub.appendingPathComponent(path))
        request.httpMethod = "POST"
        let (_, response) = try await URLSession.shared.data(for: request)
        XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 200)
    }

    private func waitForSocket(at hub: URL) async throws {
        for _ in 0..<50 {
            let (data, _) = try await URLSession.shared.data(from: hub.appendingPathComponent("mock/views/status"))
            if let response = try JSONSerialization.jsonObject(with: data) as? [String: Int], (response["connected"] ?? 0) > 0 { return }
            try await Task.sleep(for: .milliseconds(200))
        }
        throw NSError(domain: "AssistantPinnedCardTests", code: 1, userInfo: [NSLocalizedDescriptionKey: "the local app never completed its WebSocket handshake"])
    }

    @MainActor private func shot(_ name: String, _ scheme: String) {
        let attachment = XCTAttachment(screenshot: app.screenshot())
        attachment.name = "pinned card \(name) \(scheme) \(UITestStyle.name)"
        attachment.lifetime = .keepAlways
        add(attachment)
    }

    @MainActor private func launch(_ hub: URL) {
        app = XCUIApplication()
        let paired = "persona://pair?url=" + hub.absoluteString.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", paired, "-openAssistant", "server/b2e4d6f8-0000-4000-8000-000000000001", "-app.tab", "assistant",
                               "-ui.scheme", "system"]
        app.launchPinned()
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        let allow = springboard.buttons.matching(NSPredicate(format: "label IN %@", ["Allow", "允许"])).firstMatch
        if allow.waitForExistence(timeout: 3) { allow.tap() }
    }

    @MainActor func testAPinnedCardIsACountCardThatOpensInPlace() async throws {
        let scheme = look
        let hub = try mock()
        try await post("mock/views/reset", at: hub)
        launch(hub)
        defer { app.terminate() }

        // Before: the card in the transcript, where it was shown, and no pinned card.
        XCTAssertTrue(app.otherElements["assistant-view-card"].waitForExistence(timeout: 30), "the live card was not shown")
        XCTAssertFalse(app.buttons["pinned-card-toggle"].exists)
        try await waitForSocket(at: hub)
        shot("before (in the transcript)", scheme)

        // Pinned: a count card under the top bar, folded, with the hub's counts; the card leaves the transcript.
        try await post("mock/views/pin", at: hub)
        let toggle = app.buttons["pinned-card-toggle"]
        XCTAssertTrue(toggle.waitForExistence(timeout: 10), "the pinned card did not appear")
        XCTAssertEqual(app.otherElements.matching(identifier: "assistant-view-card").count, 0, "the pinned card stayed in the transcript")
        XCTAssertLessThan(toggle.frame.minY, app.windows.firstMatch.frame.height / 3, "the pinned card is not at the top")
        // It says the hub's own status and counts, as the mock serves them (the sample's, or a recorded card's).
        let expected = try await pinnedWords(at: hub)
        XCTAssertFalse(expected.isEmpty, "the mock's pinned card has no status or counts: nothing to check")
        let value = toggle.value as? String ?? ""
        for words in expected {
            XCTAssertTrue(value.contains(words), "the folded card does not say \(words): \(value)")
        }
        XCTAssertFalse(app.descendants(matching: .any)["pinned-card-panel"].exists, "the pinned card arrived open")
        let conversation = conversationLines()
        let newest = try XCTUnwrap(conversation.max { $0.frame.maxY < $1.frame.maxY }, "no conversation on screen")
        shot("folded", scheme)

        // Open: the card grows in place under its count row, at most about 60% of the page, and ends between two rows;
        // the conversation leaves it the room: its newest line stays in view below the card (moved down if anything),
        // never under it.
        toggle.tap()
        let panel = app.descendants(matching: .any)["pinned-card-panel"]
        XCTAssertTrue(panel.waitForExistence(timeout: 10), "the count card did not open")
        // Right as it opens: its scroll indicator flashes when there is more below.
        shot("open (as it opens)", scheme)
        let frame = settled(panel)
        let window = app.windows.firstMatch.frame
        XCTAssertGreaterThanOrEqual(frame.minY, toggle.frame.maxY - 1, "the count row is not on top of the open card")
        XCTAssertLessThanOrEqual(frame.maxY - toggle.frame.minY, window.height * 0.62, "the open card takes more than about 60% of the page")
        XCTAssertEqual(panel.staticTexts.matching(NSPredicate(format: "label == %@", toggle.label)).count, 0, "the open card repeats the title")
        assertNoRowCut(panel, frame, "open (top)")
        let after = app.staticTexts.matching(NSPredicate(format: "label == %@", newest.label)).allElementsBoundByIndex
            .first { abs($0.frame.midX - newest.frame.midX) < 2 }
        let moved = try XCTUnwrap(after, "the conversation's newest line (\(newest.label)) left the page when the card opened")
        XCTAssertGreaterThanOrEqual(moved.frame.midY, newest.frame.midY - 2, "the conversation's newest line moved up when the card opened")
        XCTAssertGreaterThan(moved.frame.minY, frame.maxY, "the open card covers the conversation's newest line")
        XCTAssertTrue(moved.isHittable, "the conversation's newest line does not answer a tap with the card open")
        shot("open (top)", scheme)

        // Its own scroll reaches the card's end under the count row, which stays, and rests with a whole line under it.
        let row = toggle.frame
        for _ in 0..<4 {
            rested(panel)
            if !moreBelow(panel) { break }
            panel.swipeUp()
        }
        rested(panel)
        XCTAssertFalse(moreBelow(panel), "the card's last line cannot be scrolled into the open card")
        assertNoLineCutAtTop(panel, "open (bottom)")
        XCTAssertEqual(toggle.frame.minY, row.minY, accuracy: 1, "the count row moved with the card's scroll")
        XCTAssertTrue(toggle.isHittable, "the count row is hidden at the card's end")
        shot("open (bottom)", scheme)

        // The count row folds it.
        toggle.tap()
        let folded = expectation(for: NSPredicate(format: "exists == false"), evaluatedWith: panel)
        await fulfillment(of: [folded], timeout: 5)
    }

    /// A card longer than its share of the page (the mock's long card): open, it ends between two rows, scrolls inside,
    /// and its last line can be scrolled into it; a newer card (a newer run's) arrives folded.
    @MainActor func testALongPinnedCardEndsBetweenRowsAndANewerOneArrivesFolded() async throws {
        let hub = try mock()
        try await post("mock/views/reset", at: hub)
        launch(hub)
        defer { app.terminate() }

        XCTAssertTrue(app.otherElements["assistant-view-card"].waitForExistence(timeout: 30), "the live card was not shown")
        try await waitForSocket(at: hub)
        try await post("mock/views/pin-long", at: hub)
        let toggle = app.buttons["pinned-card-toggle"]
        XCTAssertTrue(toggle.waitForExistence(timeout: 10), "the pinned card did not appear")
        toggle.tap()
        let panel = app.descendants(matching: .any)["pinned-card-panel"]
        XCTAssertTrue(panel.waitForExistence(timeout: 10), "the count card did not open")
        let frame = settled(panel)
        let window = app.windows.firstMatch.frame
        XCTAssertLessThanOrEqual(frame.maxY - toggle.frame.minY, window.height * 0.62, "the open card takes more than about 60% of the page")
        XCTAssertTrue(moreBelow(panel), "the long card fits: nothing here scrolls")
        assertNoRowCut(panel, frame, "long, open (top)")
        shot("long, open (top)", look)

        for _ in 0..<6 {
            rested(panel)
            if !moreBelow(panel) { break }
            panel.swipeUp()
        }
        rested(panel)
        XCTAssertFalse(moreBelow(panel), "the long card's last line cannot be scrolled into the open card")
        assertNoLineCutAtTop(panel, "long, open (bottom)")

        try await post("mock/views/pin-new", at: hub)
        let gone = expectation(for: NSPredicate(format: "exists == false"), evaluatedWith: panel)
        await fulfillment(of: [gone], timeout: 10)
        XCTAssertTrue(toggle.waitForExistence(timeout: 5), "the newer card is not pinned")
        XCTAssertEqual(app.buttons.matching(identifier: "pinned-card-toggle").count, 1, "more than one pinned card")
    }

    /// What the mock's pinned card says folded, read from its feed as the app reads it: the text of its leading `status`
    /// section and each count as "<count> <label>".
    private func pinnedWords(at hub: URL) async throws -> [String] {
        let url = hub.appendingPathComponent("api/v1/assistant/conversations/b2e4d6f8-0000-4000-8000-000000000001/feed")
        let (data, _) = try await URLSession.shared.data(from: url)
        let feed = try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
        let views = try XCTUnwrap(feed["views"] as? [String: [String: Any]], "the feed has no views")
        let card = try XCTUnwrap(views.values.first { $0["pin"] as? String == "top" }, "the feed has no pinned card")
        let view = try XCTUnwrap(card["view"] as? [String: Any])
        var words: [String] = []
        if let first = (view["sections"] as? [[String: Any]])?.first, first["key"] as? String == "status",
           let text = (first["items"] as? [[String: Any]])?.first?["text"] as? String {
            words.append(text)
        }
        for count in view["counts"] as? [[String: Any]] ?? [] {
            if let n = count["count"] as? Int, let label = count["label"] as? String { words.append("\(n) \(label)") }
        }
        return words
    }

    /// The conversation's lines on screen, outside the pinned card.
    @MainActor private func conversationLines() -> [(label: String, frame: CGRect)] {
        guard let root = try? app.windows.firstMatch.snapshot() else { return [] }
        var lines: [(label: String, frame: CGRect)] = []
        func walk(_ e: XCUIElementSnapshot) {
            if e.identifier == "pinned-card" { return }
            if e.elementType == .staticText, !e.label.isEmpty, e.frame.width > 1, e.frame.height > 1 { lines.append((e.label, e.frame)) }
            e.children.forEach(walk)
        }
        walk(root)
        return lines
    }

    /// The open card's frame once it stops moving (it opens with an animation).
    @MainActor private func settled(_ panel: XCUIElement) -> CGRect {
        var frame = panel.frame
        for _ in 0..<20 {
            Thread.sleep(forTimeInterval: 0.1)
            let now = panel.frame
            if now == frame { break }
            frame = now
        }
        return frame
    }

    /// Whether a line of the open card is past its lower edge: more of it to scroll to.
    @MainActor private func moreBelow(_ panel: XCUIElement) -> Bool {
        let edge = panel.frame.maxY
        return panel.staticTexts.allElementsBoundByIndex.contains { $0.frame.maxY > edge + 1 }
    }

    /// The open card's lines once its scroll comes to rest (after a swipe it settles on a stop).
    @MainActor private func rested(_ panel: XCUIElement) {
        var last: [CGRect] = []
        for _ in 0..<20 {
            let now = panel.staticTexts.allElementsBoundByIndex.prefix(3).map(\.frame)
            if now == last { return }
            last = now
            Thread.sleep(forTimeInterval: 0.15)
        }
    }

    /// The open card's top, under its count row, runs between two lines once its scroll rests: none is cut there.
    @MainActor private func assertNoLineCutAtTop(_ panel: XCUIElement, _ step: String) {
        let top = panel.frame.minY
        let cut = panel.staticTexts.allElementsBoundByIndex
            .filter { $0.frame.minY < top - 1 && $0.frame.maxY > top + 1 }
            .map(\.label)
        XCTAssertEqual(cut, [], "a line of the open card is cut in half under its count row (\(step))")
    }

    /// The open card's lower edge runs between two rows: no line of it is cut there (part inside, part past it).
    @MainActor private func assertNoRowCut(_ panel: XCUIElement, _ frame: CGRect, _ step: String) {
        let cut = panel.staticTexts.allElementsBoundByIndex
            .filter { $0.frame.minY < frame.maxY - 1 && $0.frame.maxY > frame.maxY + 1 }
            .map(\.label)
        XCTAssertEqual(cut, [], "the open card's lower edge cuts a line in half (\(step))")
    }
}
