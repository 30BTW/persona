import XCTest

/// Verifies unified conversation pinning, 2-section sidebar, disclosure-only-when-tasks-exist,
/// instant Pin/Unpin without confirmation dialogs, and retirement of Direction membership / Move To / Directions filter (#44826).
/// When `TEST_RUNNER_PERSONA_SHOTS_DIR` is set, also captures Light/Dark review screenshots.
final class OrthogonalPinsUITests: XCTestCase {
    private var app: XCUIApplication!

    override func setUp() {
        continueAfterFailure = false
    }

    @MainActor
    private func launchDemoOrthogonalAndOpenSidebar() {
        app = XCUIApplication()
        app.launchArguments = [
            "-demo.on", "YES",
            "-showSampleOrthogonalPins", "YES",
            "-newAssistant", "YES",
            "-assistant.sidebar.recent.folded", "NO",
            "-assistant.direction.open.b2e4d6f8-0000-4000-8000-000000000004", "NO",
            "-assistant.direction.open.b2e4d6f8-0000-4000-8000-000000000005", "NO",
            "-app.tab", "assistant",
            "-dev.openChat", "",
            "-AppleLanguages", "(zh-Hans)",
            "-AppleLocale", "zh_Hans_CN",
        ]
        app.launchPinned()
        let menu = app.buttons["assistant-sidebar-button"].firstMatch
        XCTAssertTrue(menu.waitForExistence(timeout: 15), "sidebar button missing:\n\(app.debugDescription)")
        sleep(1)
        menu.tapCenter()
    }

    @MainActor
    private func conversation(_ prefix: String) -> XCUIElement {
        app.buttons.matching(identifier: "sidebar-conversation")
            .matching(NSPredicate(format: "label BEGINSWITH %@", prefix)).firstMatch
    }

    @MainActor
    private func saveShot(_ name: String) {
        let shot = app.screenshot()
        let attachment = XCTAttachment(screenshot: shot)
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS_DIR"], !dir.isEmpty else { return }
        try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        let suffix = ProcessInfo.processInfo.environment["PERSONA_SHOTS_SUFFIX"] ?? ""
        try? shot.pngRepresentation.write(
            to: URL(fileURLWithPath: "\(dir)/\(name)\(suffix).png")
        )
    }

    @MainActor
    func testUnifiedPinSidebarInstantToggleAndRetiredDirectionUI() {
        launchDemoOrthogonalAndOpenSidebar()

        // 1. Sidebar opens with 2 sections (Pinned + Recent), NO standalone Directions heading, and NO inline direction badges.
        let sidebarList = app.collectionViews["assistant-sidebar"].firstMatch
        XCTAssertTrue(sidebarList.waitForExistence(timeout: 10), "sidebar list missing:\n\(app.debugDescription)")
        sidebarList.swipeUp()

        let pinnedWithTasks = conversation("整理这个季度的读书笔记") // i18n-ignore
        XCTAssertTrue(pinnedWithTasks.waitForExistence(timeout: 10), "pinned chat with tasks missing:\n\(app.debugDescription)")
        let pinnedTaskless = conversation("帮我约周五") // i18n-ignore
        XCTAssertTrue(pinnedTaskless.exists, "pinned taskless chat missing:\n\(app.debugDescription)")
        let recentWithTasks = conversation("发布节奏规划") // i18n-ignore
        XCTAssertTrue(recentWithTasks.exists, "recent chat with tasks missing:\n\(app.debugDescription)")
        let recentOrdinary = conversation("周末旅行准备清单") // i18n-ignore
        XCTAssertTrue(recentOrdinary.exists, "ordinary recent chat missing:\n\(app.debugDescription)")

        XCTAssertFalse(app.staticTexts["方向"].exists, "legacy standalone Directions header should be hidden") // i18n-ignore
        XCTAssertTrue(app.staticTexts["置顶"].exists, "Pinned header should be visible") // i18n-ignore
        XCTAssertFalse(app.images["sidebar-direction-indicator"].exists, "inline direction row indicator must be removed")

        // Only conversations with open tasks expose disclosure chevrons (2 total: pinnedWithTasks and recentWithTasks).
        let directionToggles = app.buttons.matching(identifier: "sidebar-direction-toggle")
        XCTAssertEqual(directionToggles.count, 2, "only conversations with tasks should show disclosure chevrons")
        let taskRow = app.buttons["sidebar-direction-task"].firstMatch
        if !taskRow.exists {
            directionToggles.element(boundBy: 0).tap()
        }
        XCTAssertTrue(taskRow.waitForExistence(timeout: 5), "task row should expand under pinned conversation with tasks")
        saveShot("unified-pins-sidebar")

        // 2. Context menu on a pinned chat offers ONLY instant Unpin (no Direction…, Move To…, Set/End Direction, Convert to Pinned).
        pinnedTaskless.press(forDuration: 1.2)
        let unpinMenuItem = app.buttons.matching(
            NSPredicate(format: "label IN %@ OR identifier == %@", ["取消置顶", "Unpin", "ピン留めを外す"], "conversation-menu-unpin")
        ).firstMatch // i18n-ignore
        XCTAssertTrue(unpinMenuItem.waitForExistence(timeout: 5), "Unpin menu item missing:\n\(app.debugDescription)")
        XCTAssertFalse(app.buttons["conversation-menu-direction"].exists, "Direction… menu item must be retired")
        XCTAssertFalse(app.buttons["conversation-menu-make-direction"].exists, "Set as Direction… menu item must be retired")
        XCTAssertFalse(app.buttons["move-to"].exists, "Move To… submenu must be retired")
        XCTAssertFalse(app.buttons["方向归属…"].exists, "Direction… label must be retired") // i18n-ignore
        XCTAssertFalse(app.buttons["移到…"].exists, "Move To… label must be retired") // i18n-ignore
        XCTAssertFalse(app.buttons["设为方向…"].exists, "Set as Direction… label must be retired") // i18n-ignore
        XCTAssertFalse(app.buttons["结束方向…"].exists, "End Direction… label must be retired") // i18n-ignore
        XCTAssertFalse(app.buttons["转为普通置顶…"].exists, "Convert to Pinned… label must be retired") // i18n-ignore
        saveShot("unified-pins-menu")

        // 3. Tapping Unpin is instant with NO confirmation dialog; then re-pinning is instant too.
        unpinMenuItem.tap()
        XCTAssertFalse(app.sheets.firstMatch.waitForExistence(timeout: 1), "Unpin must not open a confirmation sheet")
        XCTAssertFalse(app.alerts.firstMatch.exists, "Unpin must not open a confirmation alert")

        XCTAssertTrue(pinnedTaskless.waitForExistence(timeout: 5))
        pinnedTaskless.press(forDuration: 1.2)
        let pinMenuItem = app.buttons.matching(
            NSPredicate(format: "label IN %@ OR identifier == %@", ["置顶", "Pin", "ピン留め"], "conversation-menu-pin")
        ).firstMatch // i18n-ignore
        XCTAssertTrue(pinMenuItem.waitForExistence(timeout: 5), "Pin menu item should appear immediately after instant Unpin:\n\(app.debugDescription)")
        pinMenuItem.tap()
        XCTAssertFalse(app.sheets.firstMatch.waitForExistence(timeout: 1), "Pin must not open a confirmation sheet")

        // 4. Open All Chats and verify the standalone Directions filter chip is gone.
        let allChats = app.buttons["sidebar-all-chats"].firstMatch
        if !allChats.waitForExistence(timeout: 3) {
            sidebarList.swipeUp()
        }
        XCTAssertTrue(allChats.waitForExistence(timeout: 5), "All Chats row missing:\n\(app.debugDescription)")
        allChats.tap()
        XCTAssertTrue(app.buttons["auto-filter-all"].waitForExistence(timeout: 5), "All Chats filters missing:\n\(app.debugDescription)")
        XCTAssertFalse(app.buttons["auto-filter-directions"].exists, "Directions filter chip must be removed from All Chats")
        XCTAssertFalse(app.images["sidebar-direction-indicator"].exists, "inline direction row indicator must not appear in All Chats")
        saveShot("unified-pins-all-chats")
    }
}
