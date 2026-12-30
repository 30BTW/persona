import XCTest

/// Verifies scheduled run outcome phases, delayed completion, unknown future phases, legacy `runs` fallback,
/// and direct execution / explicitly labeled source chat navigation across Scheduled Tasks, Task Editor, and Run History.
final class ScheduledRunOutcomesUITests: XCTestCase {
    private var hub: String!

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)")
        }
        self.hub = hub
    }

    override func tearDownWithError() throws {
        if let hub {
            _ = try? Data(contentsOf: URL(string: hub + "/mock/schedule/reset")!)
        }
    }

    private func setMode(_ mode: String) throws {
        let url = try XCTUnwrap(URL(string: hub + "/mock/schedule/outcomes?mode=" + mode))
        _ = try Data(contentsOf: url)
    }

    @MainActor private func launch(_ extra: [String] = []) -> XCUIApplication {
        let app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-tab", "assistant", "-newAssistant", "YES"] + extra
        app.launchPinned()
        return app
    }

    @MainActor private func openRoutines(_ app: XCUIApplication) {
        let menu = app.buttons["assistant-sidebar-button"].firstMatch
        XCTAssertTrue(menu.waitForExistence(timeout: 15), "no sidebar button:\n\(app.debugDescription)")
        menu.tapCenter()
        let routines = app.buttons.matching(NSPredicate(format: "label == '定时任务'")).firstMatch
        XCTAssertTrue(routines.waitForExistence(timeout: 5), "no 定时任务 in sidebar:\n\(app.debugDescription)")
        routines.tap()
        let morning = app.descendants(matching: .any)["task-morning"].firstMatch
        XCTAssertTrue(morning.waitForExistence(timeout: 8), "Scheduled Tasks did not load:\n\(app.debugDescription)")
    }

    @MainActor private func reach(_ element: XCUIElement, in app: XCUIApplication, swipes: Int = 6) {
        for _ in 0..<swipes where !(element.exists && element.isHittable) {
            app.swipeUp()
        }
    }

    private struct Chat: Decodable { let key: String }
    private struct Rows: Decodable {
        let items: Int
        let newest: Bool
        let follows: Bool
    }
    private let main = "server/b2e4d6f8-0000-4000-8000-000000000001"
    private let execution = "server/b2e4d6f8-0000-4000-8000-000000000002"

    @MainActor private func expectChat(_ key: String, in app: XCUIApplication) {
        eventually("Assistant shows the expected conversation", within: 10) {
            let shown = app.probe("chat", as: Chat.self, page: "assistant")
            return shown?.key == key ? [] : ["Unexpected Assistant conversation"]
        }
    }

    @MainActor private func expectLiveMain(in app: XCUIApplication) {
        expectChat(main, in: app)
        eventually("Main Chat follows its latest message", within: 10) {
            guard let rows = app.probe("chat-rows", as: Rows.self, page: "assistant"),
                  rows.items > 0, rows.newest, rows.follows else { return ["Still reading history"] }
            return []
        }
    }

    @MainActor private func launchMain(layout: String, floating: Bool, chatsFirst: Bool, openHistory: Bool) throws -> XCUIApplication {
        try XCTSkipUnless(UIDevice.current.userInterfaceIdiom == .phone)
        try setMode("phases")
        let app = XCUIApplication()
        let encoded = try XCTUnwrap(hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics))
        app.launchArguments = ["-pairURL", "persona://pair?url=\(encoded)&token=mock", "-tab", "assistant",
                               "-openAssistant", main, "-probes", "YES",
                               "-app.navigation", layout, "-shell.tabs.noticeSeen", "YES", "-sidebar.conversationTree", "YES",
                               "-chat.compactFloatingChrome", floating ? "YES" : "NO", "-labs.phoneChats", chatsFirst ? "YES" : "NO"]
        if openHistory { app.launchArguments += ["-openAssistantPage", "runs"] }
        app.launchPinned()
        return app
    }

    @MainActor private func openRun(_ id: String, layout: String, floating: Bool, chatsFirst: Bool = false) throws -> XCUIApplication {
        let app = try launchMain(layout: layout, floating: floating, chatsFirst: chatsFirst, openHistory: true)
        let run = app.buttons["assistant-run-" + id].firstMatch
        XCTAssertTrue(run.waitForExistence(timeout: 15))
        reach(run, in: app)
        run.tap()
        XCTAssertTrue(app.buttons["assistant-run-back"].firstMatch.waitForExistence(timeout: 10))
        return app
    }

    @MainActor func testMainMenuNamesHistoryWithoutAPlacementAndOpensTheExistingTimeline() throws {
        for (floating, chatsFirst) in [(true, false), (false, false), (false, true)] {
            let app = try launchMain(layout: "tabs", floating: floating, chatsFirst: chatsFirst, openHistory: false)
            expectChat(main, in: app)
            let menu = app.buttons[chatsFirst ? "assistant-chat-more" : "assistant-top-more"].firstMatch
            XCTAssertTrue(menu.waitForExistence(timeout: 10))
            menu.tapCenter()
            // Native menus can drop the identifier when bridging to UIKit.
            let details = app.buttons.matching(NSPredicate(format: "identifier == %@ OR label == %@",
                "assistant-profile-menu", "运行记录与详细信息")).firstMatch
            let extras = app.buttons.matching(NSPredicate(format: "identifier == %@ OR label == %@",
                "assistant-chat-extras", "运行记录及更多")).firstMatch
            let first = chatsFirst ? extras : details
            XCTAssertTrue(first.waitForExistence(timeout: 5))
            XCTAssertTrue(first.label.contains("运行记录")) // i18n-ignore: zh-Hans menu label
            XCTAssertFalse(app.buttons["assistant-run-history"].exists)
            if chatsFirst { first.tap() }
            XCTAssertTrue(details.waitForExistence(timeout: 5))
            details.tap()
            let history = app.buttons["assistant-profile-run-history"].firstMatch
            XCTAssertTrue(history.waitForExistence(timeout: 10))
            reach(history, in: app)
            history.tap()
            // The recent timeline shows at most three runs per day. The full list includes earlier ones.
            let earlier = app.buttons["assistant-run-run_succeeded"].firstMatch
            XCTAssertTrue(earlier.waitForExistence(timeout: 10))
            reach(earlier, in: app)
            earlier.tap()
            expectChat(execution, in: app)
            let back = app.buttons["assistant-run-back"].firstMatch
            XCTAssertTrue(back.waitForExistence(timeout: 5))
            back.tapCenter()
            expectLiveMain(in: app)
            app.terminate()
        }
    }

    @MainActor func testTabDrawerSelectionTracksTheChatAndAcceptsRepeatedMainPicks() throws {
        let app = try openRun("run_acc", layout: "tabs", floating: true)
        expectChat(execution, in: app)
        let back = app.buttons["assistant-run-back"].firstMatch
        let drawer = app.buttons["assistant-sidebar-button"].firstMatch
        XCTAssertTrue(back.isHittable && drawer.isHittable)
        XCTAssertFalse(back.frame.intersects(drawer.frame))
        for selected in [false, true] {
            drawer.tapCenter()
            let row = app.buttons["sidebar-main"].firstMatch
            XCTAssertTrue(row.waitForExistence(timeout: 10))
            XCTAssertEqual(row.isSelected, selected)
            row.tapCenter()
            expectLiveMain(in: app)
            eventually("Drawer closes on every pick", within: 5) {
                drawer.isHittable && !row.isHittable && !back.exists ? [] : ["Main Chat is covered"]
            }
        }
    }

    @MainActor func testBackFromExecutionAndSameMainSourceAcrossHeaders() throws {
        for (layout, floating, chatsFirst, run, expected) in [
            ("tabs", true, false, "run_succeeded", execution),
            ("tabs", false, false, "run_succeeded", execution),
            ("sidebar", false, false, "run_acc", execution),
            ("sidebar", false, true, "run_acc", execution),
            ("separate", false, false, "run_unconfirmed", main)
        ] {
            let app = try openRun(run, layout: layout, floating: floating, chatsFirst: chatsFirst)
            expectChat(expected, in: app)
            let back = app.buttons["assistant-run-back"].firstMatch
            let drawer = app.buttons["assistant-sidebar-button"].firstMatch
            XCTAssertTrue(drawer.isHittable && back.isHittable)
            XCTAssertFalse(back.frame.intersects(drawer.frame))
            back.tapCenter()
            expectLiveMain(in: app)
            XCTAssertTrue(back.waitForNonExistence(timeout: 5))
            app.terminate()
        }
    }

    @MainActor func testPhasesDelayedCompletionLegacyFallbackAndChatNavigation() throws {
        try setMode("phases")
        let app = launch()
        openRoutines(app)

        // Task list distinguishes accepted (「已接收」), running (「运行中」), and unconfirmed ("Result unconfirmed").
        XCTAssertTrue(app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "已接收")).firstMatch.waitForExistence(timeout: 5),
                      "accepted phase not shown on Scheduled Tasks:\n\(app.debugDescription)")
        XCTAssertTrue(app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "运行中")).firstMatch.exists,
                      "running phase not shown on Scheduled Tasks:\n\(app.debugDescription)")

        // Open Run History (「全部运行记录」) and verify all phases: accepted, running, unconfirmed (with source chat label),
        // unknown future phase (unconfirmed), confirmed succeeded, failed, and owner-skipped.
        let allRuns = app.buttons.matching(NSPredicate(format: "label CONTAINS %@", "全部运行记录")).firstMatch
        reach(allRuns, in: app, swipes: 8)
        XCTAssertTrue(allRuns.exists, "no 全部运行记录 link:\n\(app.debugDescription)")
        allRuns.tap()

        let accRow = app.descendants(matching: .any)["assistant-run-run_acc"].firstMatch
        XCTAssertTrue(accRow.waitForExistence(timeout: 5), "run_acc missing from Run History:\n\(app.debugDescription)")
        XCTAssertTrue(app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", "已接收")).firstMatch.exists)
        XCTAssertTrue(app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", "运行中")).firstMatch.exists)

        let uncRow = app.descendants(matching: .any)["assistant-run-run_unconfirmed"].firstMatch
        reach(uncRow, in: app)
        XCTAssertTrue(uncRow.exists, "run_unconfirmed missing:\n\(app.debugDescription)")
        XCTAssertTrue(app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", "打开来源对话")).firstMatch.exists,
                      "source chat cue missing for delivery_unknown run:\n\(app.debugDescription)")

        let futRow = app.descendants(matching: .any)["assistant-run-run_future"].firstMatch
        reach(futRow, in: app)
        XCTAssertTrue(futRow.exists, "unknown future phase row missing:\n\(app.debugDescription)")

        let okRow = app.descendants(matching: .any)["assistant-run-run_succeeded"].firstMatch
        reach(okRow, in: app)
        XCTAssertTrue(okRow.exists, "confirmed succeeded row missing:\n\(app.debugDescription)")
        XCTAssertTrue(app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", "已完成")).firstMatch.exists)

        let failRow = app.descendants(matching: .any)["assistant-run-run_failed"].firstMatch
        reach(failRow, in: app)
        XCTAssertTrue(failRow.exists, "failed row missing:\n\(app.debugDescription)")

        let skipRow = app.descendants(matching: .any)["assistant-run-run_skipped"].firstMatch
        reach(skipRow, in: app)
        XCTAssertTrue(skipRow.exists, "skipped row missing:\n\(app.debugDescription)")
        XCTAssertTrue(app.descendants(matching: .any).matching(NSPredicate(format: "label CONTAINS %@", "已由你跳过")).firstMatch.exists)

        // Tapping the unconfirmed run opens its explicitly labeled source chat (ASK1).
        for _ in 0..<4 where !uncRow.isHittable { app.swipeDown() }
        uncRow.tap()
        XCTAssertTrue(app.buttons["shell-assistant"].waitForExistence(timeout: 8),
                      "tapping unconfirmed source-chat run did not open conversation:\n\(app.debugDescription)")

        // Open task editor for rt_patrol (unconfirmed + source chat) and verify honest footer and direct source chat button.
        openRoutines(app)
        let patrol = app.descendants(matching: .any)["task-rt_patrol"].firstMatch
        reach(patrol, in: app)
        XCTAssertTrue(patrol.exists, "rt_patrol row missing")
        patrol.tap()
        let lastRunChat = app.buttons["task.lastRunChat"].firstMatch
        reach(lastRunChat, in: app)
        XCTAssertTrue(lastRunChat.waitForExistence(timeout: 5), "task.lastRunChat missing in task editor:\n\(app.debugDescription)")
        XCTAssertTrue(app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "不会自动重发")).firstMatch.exists,
                      "unconfirmed no-auto-resend explanation missing in task editor:\n\(app.debugDescription)")
        lastRunChat.tap()
        XCTAssertTrue(app.buttons["shell-assistant"].waitForExistence(timeout: 8),
                      "tapping task.lastRunChat did not open conversation")

        // Delayed completion: settle run_acc from accepted -> succeeded and verify Run History updates cleanly.
        try setMode("settled")
        openRoutines(app)
        let settledMorning = app.descendants(matching: .any)["task-morning"].firstMatch
        XCTAssertTrue(settledMorning.waitForExistence(timeout: 5))
        XCTAssertTrue(app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", "已完成")).firstMatch.waitForExistence(timeout: 5),
                      "delayed completion did not update task summary to 已完成:\n\(app.debugDescription)")

        // Legacy hub fallback: omit run_states and verify legacy runs render as "Ran" without crashing or false completion.
        try setMode("legacy")
        app.terminate()
        let legacyApp = launch()
        openRoutines(legacyApp)
        let legacyAllRuns = legacyApp.buttons.matching(NSPredicate(format: "label CONTAINS %@", "全部运行记录")).firstMatch
        reach(legacyAllRuns, in: legacyApp, swipes: 8)
        XCTAssertTrue(legacyAllRuns.exists)
        legacyAllRuns.tap()
        let legacyRow = legacyApp.descendants(matching: .any)["assistant-run-run_leg_ok"].firstMatch
        XCTAssertTrue(legacyRow.waitForExistence(timeout: 5), "legacy runs fallback failed:\n\(legacyApp.debugDescription)")
        legacyRow.tap()
        XCTAssertTrue(legacyApp.buttons["shell-assistant"].waitForExistence(timeout: 8),
                      "legacy execution chat navigation failed")
    }
}
