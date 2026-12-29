import XCTest

/// The owner's Pass closes a task at once (#25811; the hub's #25875, the web's #25895): no "Mark it done and stop?"
/// first, and when its Agent still runs something the toast says what, with View (that Agent's background tasks) and
/// Undo. Against scripts/mock/mock_hub.py with MOCK_STILL_RUNNING=1: the main chat's facts card on
/// MOCK_TASKS=1 MOCK_MANAGERS=0 MOCK_TASKS_NO_ASKS=1 (PERSONA_STILL_RUNNING_HUB), whose release notes Agent keeps a
/// monitor and a wake (the legacy V1 To-dos list tick test was retired with TodosV1 in #48641).
/// `testShots` asserts nothing, so it also takes the "before" pictures on a build from before #25811; each look in
/// PERSONA_LOOKS (`light,dark` by default) is shot, and PERSONA_SHOTS=<dir> keeps `still-running-<shot>-<look>.png`.
final class StillRunningUITests: XCTestCase {
    private var app: XCUIApplication!
    private let env = ProcessInfo.processInfo.environment
    private let main = "server/b2e4d6f8-0000-4000-8000-000000000001"

    override func setUpWithError() throws {
        guard UIDevice.current.userInterfaceIdiom == .phone else { throw XCTSkip("iPhone only") }
    }

    override func tearDown() {
        app?.terminate()
        XCUIDevice.shared.appearance = .light
        super.tearDown()
    }

    /// A Pass on the main chat's facts card whose Agent still runs something.
    @MainActor func testShots() throws {
        continueAfterFailure = true
        let looks = env["PERSONA_LOOKS"] ?? "light,dark"
        for look in looks.split(separator: ",").map(String.init) {
            if let hub = env["PERSONA_STILL_RUNNING_HUB"] {
                reset(hub)
                launchMain(hub, look)
                let pass = passButton()
                if pass.exists {
                    pass.tap()
                    _ = notice("整理发布说明").waitForExistence(timeout: 20)
                    sleep(2)
                    shot("pass-\(look)")
                }
            }
        }
    }

    /// Passing a finished task whose Agent still runs something says so, as passed; Undo opens it again.
    @MainActor func testAPassSaysWhatStillRunsAndUndoReopens() throws {
        let hub = try UITestHub.url("PERSONA_STILL_RUNNING_HUB",
                                    flags: "MOCK_TASKS=1 MOCK_MANAGERS=0 MOCK_TASKS_NO_ASKS=1 MOCK_STILL_RUNNING=1")
        continueAfterFailure = false
        reset(hub)
        defer { reset(hub) }
        launchMain(hub, "light")
        let pass = passButton()
        XCTAssertTrue(pass.exists, "no Pass on the release notes:\n\(app.debugDescription)")
        pass.tap()
        let said = notice("整理发布说明")
        XCTAssertTrue(said.waitForExistence(timeout: 20), "nothing said of what still runs:\n\(app.debugDescription)")
        XCTAssertTrue(said.label.hasPrefix("已通过") && said.label.contains("它的 Agent"), said.label)
        let undo = app.buttons["toast-action"]
        XCTAssertTrue(undo.exists, "no Undo")
        undo.tap()
        XCTAssertTrue(app.staticTexts["任务已重新打开"].waitForExistence(timeout: 10), "Undo did not reopen it:\n\(app.debugDescription)")
    }

    // MARK: -

    @MainActor private func element(_ id: String) -> XCUIElement { app.descendants(matching: .any)[id].firstMatch }

    /// The toast's words, found by a part of them.
    @MainActor private func notice(_ words: String) -> XCUIElement {
        app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@ AND label CONTAINS %@", words, "还在")).firstMatch
    }

    private func reset(_ hub: String) {
        guard let url = URL(string: hub + "/mock/reset") else { return }
        let done = expectation(description: "reset")
        URLSession.shared.dataTask(with: url) { _, _, _ in done.fulfill() }.resume()
        wait(for: [done], timeout: 20)
    }

    @MainActor private func launch(_ hub: String, _ look: String, _ extra: [String]) {
        app?.terminate()
        XCUIDevice.shared.appearance = look == "dark" ? .dark : .light
        app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        // `-ui.scheme system`: the app follows the simulator's look and keeps its icon, so no icon notice comes over it.
        app.launchArguments = ["-pairURL", pair, "-tab", "assistant", "-app.tab", "assistant", "-ui.scheme", "system",
                               "-AppleLanguages", "(zh-Hans)", "-AppleLocale", "zh_CN"] + extra
        app.launchPinned()
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        let deny = springboard.buttons.matching(NSPredicate(format: "label IN %@", ["Don’t Allow", "Don't Allow", "不允许"])).firstMatch
        if deny.waitForExistence(timeout: 3) { deny.tap() }
    }

    @MainActor private func launchMain(_ hub: String, _ look: String) {
        launch(hub, look, ["-openAssistant", main])
    }

    /// The list moved up until `element` sits clear of the bars, in the upper half, where its toast leaves it in sight.
    @MainActor private func bringUp(_ element: XCUIElement) {
        let window = app.windows.firstMatch.frame
        let band = (window.minY + window.height * 0.2)...(window.minY + window.height * 0.6)
        let middle = app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.6))
        for _ in 0..<10 where !(element.exists && band.contains(element.frame.midY) && element.isHittable) {
            let up = !element.exists || element.frame.midY > band.upperBound
            middle.press(forDuration: 0.05, thenDragTo: middle.withOffset(CGVector(dx: 0, dy: up ? -140 : 140)), withVelocity: .slow,
                         thenHoldForDuration: 0.3)
            sleep(1)
        }
    }

    /// The facts card's Pass on the release notes, its past rows unfolded and the button brought into sight.
    @MainActor private func passButton() -> XCUIElement {
        let card = element("brief.card")
        _ = card.waitForExistence(timeout: 30)
        let past = app.buttons["brief.past"]
        if past.waitForExistence(timeout: 10), past.value as? String == "已收起" {
            bringUp(past)
            past.tap()
        }
        let pass = app.buttons["brief.accept.todo_task_release"]
        _ = pass.waitForExistence(timeout: 10)
        bringUp(pass)
        return pass
    }

    @MainActor private func shot(_ name: String) {
        let s = app.screenshot()
        let a = XCTAttachment(screenshot: s)
        a.name = name
        a.lifetime = .keepAlways
        add(a)
        if let dir = env["PERSONA_SHOTS"] {
            try? s.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent("still-running-\(name).png"))
        }
    }
}
