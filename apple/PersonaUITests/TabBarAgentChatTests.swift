import XCTest

/// The tab bar over an Agent's chat (#26673, the owner's pick on 2026-12-08): a chat pushed over the Agents list keeps
/// the bar, Agents chosen, with the composer standing above it. Agents chosen again goes back to the list; Assistant
/// goes to the Persona conversation and leaves the chat where it was, for Agents to bring back. The keyboard still takes
/// the bar away.
///
/// Against scripts/mock/mock_hub.py (PERSONA_MOCK_HUB); run with MOCK_QUEUE=1 too, for the chat with messages queued.
final class TabBarAgentChatTests: XCTestCase {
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

    @MainActor private func launch() {
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-dev.openChat", "", "-app.navigation", "tabs",
                               "-shell.tabs.noticeSeen", "YES", "-probes", "YES", "-tab", "dev", "-openAgentsFresh", "YES"]
        app.launchPinned(navigation: false)
    }

    @MainActor private func element(_ id: String) -> XCUIElement { app.descendants(matching: .any)[id].firstMatch }

    @MainActor private func shot(_ name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try? app.screenshot().pngRepresentation
            .write(to: URL(fileURLWithPath: dir).appendingPathComponent("agent-chat-\(name).png"))
    }

    @MainActor private func settle() { usleep(1_200_000) }

    /// The first row of the Agents list a finger can reach (`agents.row`).
    @MainActor private func agentsRow() -> XCUIElement? {
        let rows = app.buttons.matching(identifier: "agents.row")
        guard rows.firstMatch.waitForExistence(timeout: 20) else { return nil }
        return (0..<min(rows.count, 8)).map { rows.element(boundBy: $0) }.first { $0.isHittable }
    }

    @MainActor func testAnAgentsChatKeepsTheBarAndItsPlacesWork() throws {
        launch()
        XCTAssertTrue(element("shell-tab-bar").waitForExistence(timeout: 20), "no tab bar:\n\(app.debugDescription)")
        settle()
        guard let row = agentsRow() else { return XCTFail("no chat to open on the Agents page:\n\(app.debugDescription)") }
        row.tap()
        let composer = element("shell-composer-field")
        XCTAssertTrue(composer.waitForExistence(timeout: 15), "the chat never came up:\n\(app.shellTrace)")
        settle()
        // Photographed before it is asserted, so the before half of a before/after pair (no bar) takes it too.
        shot("1-bar")

        // The bar is over the chat, Agents chosen, and the composer stands above it.
        let bar = element("shell-tab-bar")
        XCTAssertTrue(bar.exists, "an Agent's chat has no bar:\n\(app.debugDescription)")
        XCTAssertEqual(app.shellShown?.workRoot, false, "the chat is not pushed over the list:\n\(app.shellTrace)")
        XCTAssertTrue(element("shell-tab-agents").isSelected, "Agents is not the chosen place over its chat")
        XCTAssertLessThanOrEqual(composer.frame.maxY, bar.frame.minY + 1,
                                 "the bar covers the composer: composer \(composer.frame), bar \(bar.frame)")
        XCTAssertTrue(element("shell-tab-assistant").isHittable, "the bar's places cannot be reached over the chat")

        // Assistant goes to the Persona conversation; Agents brings the chat back as it was.
        element("shell-tab-assistant").tap()
        settle()
        XCTAssertEqual(app.shellShown?.selected, "assistant", "Assistant did not come to the front:\n\(app.shellTrace)")
        element("shell-tab-agents").tap()
        settle()
        XCTAssertEqual(app.shellShown?.selected, "agents")
        XCTAssertEqual(app.shellShown?.workRoot, false, "the chat was not kept on the Agents page:\n\(app.shellTrace)")
        XCTAssertTrue(bar.exists, "the bar went when the chat came back")

        // The keyboard takes the bar away and gives its room to the composer.
        composer.tap()
        XCTAssertTrue(app.keyboards.firstMatch.waitForExistence(timeout: 10), "no keyboard")
        settle()
        // A freshly erased simulator shows the system's one-time swipe-typing tip over the keyboard; it is not ours.
        let tip = app.buttons.matching(NSPredicate(format: "label IN %@", ["Continue", "继续"])).firstMatch
        if tip.exists { tip.tap(); settle() }
        XCTAssertFalse(bar.exists, "the bar stayed over the keyboard")
        shot("2-keyboard")
        app.swipeDown(velocity: .slow)
        let dismiss = element("composer-page-dismiss-keyboard")
        if app.keyboards.firstMatch.exists, dismiss.exists { dismiss.tap() }
        settle()

        // Agents chosen again goes back to the list.
        XCTAssertTrue(bar.waitForExistence(timeout: 10), "the bar did not come back with the keyboard gone")
        element("shell-tab-agents").tap()
        settle()
        XCTAssertEqual(app.shellShown?.workRoot, true, "Agents chosen again did not go back to the list:\n\(app.shellTrace)")
        shot("3-list")
    }
}
