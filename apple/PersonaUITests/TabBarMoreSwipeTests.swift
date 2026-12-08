import XCTest

/// The places page sideways in the bar's own order, More included (#25697): the bar reads Assistant · Agents · More
/// (the owner's order since 2026-12-08, #25980), so a drag across the middle from right to left goes from the Persona
/// conversation to Agents and from Agents on to More, and one the other way comes back. More is still drawn over the
/// strip rather than in it (`ShellView.moreOverlay`), because as a page of the stack it drew under the Agents list and
/// the list's rows took the cards' taps (#24480).
///
/// Against scripts/mock/mock_hub.py (PERSONA_MOCK_HUB), on an iPhone simulator.
final class TabBarMoreSwipeTests: XCTestCase {
    private var app: XCUIApplication!
    private var hub = ""

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard UIDevice.current.userInterfaceIdiom == .phone else { throw XCTSkip("iPhone only") }
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)")
        }
        self.hub = hub
    }

    @MainActor private func launch(_ extra: [String] = []) {
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-dev.openChat", "", "-app.navigation", "tabs",
                               "-shell.tabs.noticeSeen", "YES", "-probes", "YES"] + extra
        app.launchPinned(navigation: false)
    }

    @MainActor private func element(_ id: String) -> XCUIElement { app.descendants(matching: .any)[id].firstMatch }

    /// Waits for the strip to come to rest and gives what it rests on.
    @MainActor @discardableResult private func settled() -> ShellShown? {
        for _ in 0..<80 {
            if let s = app.shellShown, !s.moving, !s.lingering { return s }
            usleep(100_000)
        }
        return app.shellShown
    }

    /// A drag across the middle of the page, `dx` normalized: negative goes right to left.
    @MainActor private func dragMiddle(by dx: CGFloat) {
        let from = app.coordinate(withNormalizedOffset: CGVector(dx: dx < 0 ? 0.70 : 0.30, dy: 0.45))
        let to = app.coordinate(withNormalizedOffset: CGVector(dx: dx < 0 ? 0.03 : 0.97, dy: 0.45))
        from.press(forDuration: 0.05, thenDragTo: to)
    }

    @MainActor private func openTabBar() {
        XCTAssertTrue(element("shell-tab-bar").waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        settled()
    }

    /// One numbered picture, where the run asks for them (`PERSONA_SHOTS`).
    @MainActor private func shot(_ name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try? app.screenshot().pngRepresentation
            .write(to: URL(fileURLWithPath: dir).appendingPathComponent("\(name).png"))
    }

    /// Frames of a move, as fast as they can be taken: nothing is looked up here, since four element queries take a
    /// whole frame and the slide is over in about a third of a second (#25538).
    @MainActor private func burst(_ name: String, frames: Int = 6) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        for i in 0..<frames {
            try? app.screenshot().pngRepresentation
                .write(to: URL(fileURLWithPath: dir).appendingPathComponent(String(format: "%@-%02d.png", name, i)))
        }
    }

    /// Agents from the bar, and the strip resting there.
    @MainActor private func openAgents() {
        element("shell-tab-agents").tap()
        XCTAssertEqual(settled()?.selected, "agents", "the bar did not open Agents:\n\(app.shellTrace)")
    }

    /// The direction, as the bar reads, both ways: left off the conversation to Agents and on to More, right back.
    /// Every frame is photographed before what it shows is asserted, so a run against an older build (the before half
    /// of a before/after pair) still writes the frames it is there for.
    @MainActor func testTheStripPagesInTheBarsOrder() throws {
        launch(["-tab", "assistant"])
        openTabBar()
        shot("order-1-assistant")
        XCTAssertEqual(app.shellShown?.selected, "assistant", "it did not start on the conversation:\n\(app.shellTrace)")

        dragMiddle(by: -1)
        // The move itself, before it comes to rest (#25980): the conversation going out to the left with Agents coming
        // in from the right, as the bar puts it.
        burst("order-2-moving")
        let onAgents = settled()
        XCTAssertEqual(onAgents?.drawerOpen, false, "a drag across the middle opened the drawer:\n\(app.shellTrace)")
        XCTAssertEqual(onAgents?.isMore, false, "the conversation paged past Agents:\n\(app.shellTrace)")
        XCTAssertEqual(onAgents?.selected, "agents",
                       "a drag to the left off the conversation did not reach Agents, which the bar puts to its "
                       + "right:\n\(app.shellTrace)")
        shot("order-3-agents")

        dragMiddle(by: -1)
        burst("order-4-moving")
        let onMore = settled()
        XCTAssertEqual(onMore?.isMore, true,
                       "a drag to the left off Agents did not reach More, which the bar puts to its right:\n"
                       + "\(app.shellTrace)")
        XCTAssertEqual(onMore?.strip, "more", "the strip does not rest on More:\n\(app.shellTrace)")
        shot("order-5-more")

        dragMiddle(by: 1)
        let back = settled()
        XCTAssertEqual(back?.isMore, false, "a drag to the right on More did not come back:\n\(app.shellTrace)")
        XCTAssertEqual(back?.selected, "agents", "More came back to the wrong place:\n\(app.shellTrace)")
        dragMiddle(by: 1)
        XCTAssertEqual(settled()?.selected, "assistant", "Agents did not come back to the conversation:\n\(app.shellTrace)")
    }

    /// More is the far end of the bar: a drag to the left on it has nowhere to go.
    @MainActor func testMoreIsTheFarEndOfTheStrip() throws {
        launch(["-tab", "assistant"])
        openTabBar()
        element("shell-tab-more").tap()
        XCTAssertEqual(settled()?.isMore, true, "the bar did not open More:\n\(app.shellTrace)")
        dragMiddle(by: -1)
        let still = settled()
        XCTAssertEqual(still?.isMore, true, "a drag to the left took the last place somewhere:\n\(app.shellTrace)")
        XCTAssertEqual(still?.drawerOpen, false, "it opened the drawer instead:\n\(app.shellTrace)")
    }

    /// The cards are reachable at rest: the pages under them must not take the taps (#24480, the reason More is an
    /// overlay). The drag that brings it in must not leave them taking taps either.
    @MainActor func testMoresCardsTakeTheirOwnTapsAfterASwipe() throws {
        launch(["-tab", "assistant"])
        openTabBar()
        openAgents()
        dragMiddle(by: -1)
        XCTAssertEqual(settled()?.isMore, true, "the swipe did not reach More:\n\(app.shellTrace)")
        let inbox = element("more-card-inbox")
        XCTAssertTrue(inbox.waitForExistence(timeout: 10), "no cards on More:\n\(app.debugDescription)")
        XCTAssertTrue(inbox.isHittable, "the cards are not reachable after the swipe:\n\(app.debugDescription)")
    }

    /// A page opened from the cards keeps the system's own back edge, and does not page: the bar stays on More while
    /// its stack is deep (`ShellState.moreDepth`).
    @MainActor func testAPageOpenedFromMoreDoesNotPageSideways() throws {
        launch(["-tab", "assistant"])
        openTabBar()
        openAgents()
        dragMiddle(by: -1)
        XCTAssertEqual(settled()?.isMore, true, "the swipe did not reach More:\n\(app.shellTrace)")
        let inbox = element("more-card-inbox")
        guard inbox.waitForExistence(timeout: 10) else { return XCTFail("no cards:\n\(app.debugDescription)") }
        inbox.tap()
        settled()
        dragMiddle(by: 1)
        let after = settled()
        XCTAssertEqual(after?.isMore, true,
                       "a drag across a page opened from More paged off it instead of leaving the back gesture "
                       + "alone:\n\(app.shellTrace)")
        XCTAssertEqual(after?.drawerOpen, false, "it opened the drawer:\n\(app.shellTrace)")
    }
}
