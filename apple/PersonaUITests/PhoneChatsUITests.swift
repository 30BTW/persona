import XCTest

/// A paired, isolated iPhone. Every interaction uses the actual shell, including touches that cross stacks.
@MainActor final class PhoneChatsUITests: XCTestCase {
    private let app = XCUIApplication()
    private let longChat = "server/b2e4d6f8-0000-4000-8000-000000000004"
    private let main = "server/b2e4d6f8-0000-4000-8000-000000000001"
    private let agent = "macbook/a1f3c2d4-0000-4000-8000-000000000001"

    private func launch(_ extra: [String] = []) throws {
        continueAfterFailure = false
        let hub = try XCTUnwrap(ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"])
        guard let url = URL(string: hub), ["localhost", "127.0.0.1"].contains(url.host) else { throw XCTSkip("Use the loopback fixture") }
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-AppleLanguages", "(zh-Hans)", "-labs.phoneChats", "YES",
                               "-app.navigation", "sidebar", "-showScrollState", "YES", "-dev.openChat", ""] + extra
        app.launchPinned(navigation: false)
    }

    private func item(_ id: String) -> XCUIElement {
        let label: String
        switch id {
        case "assistant-new": label = "新对话"
        case "assistant-session-copy-id": label = "拷贝会话 ID"
        case "conversation-menu-new-group": label = "新建分组…"
        case "conversation-menu-move-to-group": label = "移到分组"
        case "conversation-menu-remove-from-group": label = "移出分组"
        case "conversation-menu-pin": label = "置顶"
        case "conversation-menu-unpin": label = "取消置顶"
        default: return app.descendants(matching: .any)[id].firstMatch
        }
        let row = NSPredicate(format: "identifier == %@ OR (identifier == '' AND label == %@)", id, label)
        return app.buttons.matching(row).element
    }

    private func tap(_ id: String) {
        let target = item(id)
        XCTAssertTrue(target.waitForExistence(timeout: 12), "Missing \(id)")
        target.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
    }

    private func drag(_ source: String, to target: XCUICoordinate) {
        let start = item(source)
        XCTAssertTrue(start.waitForExistence(timeout: 8))
        start.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5))
            .press(forDuration: 0.65, thenDragTo: target, withVelocity: .slow, thenHoldForDuration: 0.25)
    }

    private func position(_ id: String, _ x: CGFloat = 0.5) -> XCUICoordinate {
        item(id).coordinate(withNormalizedOffset: .init(dx: x, dy: 0.5))
    }

    func testDragEditCancelAndEmptyResults() throws {
        try launch(["-openAssistant", main])
        let key = NSPredicate(format: "label CONTAINS %@", "key=" + main)
        let state = item("chat.scrollState")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: key, object: state)], timeout: 15), .completed)
        let composer = item("shell-composer-field")
        XCTAssertTrue(composer.waitForExistence(timeout: 10))
        let before = composer.frame.midY
        tap("phone-tab-more")
        XCTAssertTrue(item("more-card-agents").waitForExistence(timeout: 12))
        let search = item("more-search")
        let baseline = search.frame.midY
        XCTAssertEqual(before, baseline, accuracy: 5, "Compare the two resting fields before editing as well as after")
        drag("more-card-agents", to: position("phone-bar"))
        XCTAssertTrue(item("phone-bar-done").waitForExistence(timeout: 5))
        XCTAssertTrue(item("phone-tab-agents").exists)
        tap("more-card-inbox")
        XCTAssertTrue(item("phone-tab-inbox").waitForExistence(timeout: 5))
        drag("phone-tab-inbox", to: position("phone-bar", 0.26))
        XCTAssertLessThan(item("phone-tab-inbox").frame.midX, item("phone-tab-agents").frame.midX)
        drag("phone-tab-inbox", to: app.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.45)))
        XCTAssertTrue(item("more-card-inbox").waitForExistence(timeout: 4))
        tap("phone-bar-cancel")
        XCTAssertTrue(item("more-card-agents").waitForExistence(timeout: 4))
        XCTAssertFalse(item("phone-tab-inbox").exists)
        tap("more-search")
        search.typeText("zzzzzzzz")
        XCTAssertTrue(item("more-card-inbox").waitForNonExistence(timeout: 5))
        tap("phone-bar-edit")
        tap("more-card-agents")
        drag("phone-tab-agents", to: app.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.4)))
        XCTAssertTrue(item("more-card-agents").waitForExistence(timeout: 4))
        tap("phone-bar-done")
        XCTAssertTrue(search.waitForExistence(timeout: 4))
        XCTAssertEqual(search.frame.midY, baseline, accuracy: 3)
        tap("phone-tab-assistant")
        XCTAssertTrue(composer.waitForExistence(timeout: 10))
        XCTAssertTrue(key.evaluate(with: state))
        XCTAssertEqual(composer.frame.midY, baseline, accuracy: 5)
    }

    func testSearchNewDraftAndAgentCard() throws {
        try launch(["-openAssistant", main])
        tap("assistant-sidebar-button")
        let rows = app.buttons.matching(identifier: "sidebar-conversation")
        XCTAssertTrue(rows.firstMatch.waitForExistence(timeout: 8))
        tap("assistant-sidebar-search")
        let search = item("assistant-sidebar-search")
        search.typeText("zzzzzzzz")
        XCTAssertTrue(rows.firstMatch.waitForNonExistence(timeout: 8))
        XCTAssertTrue(item("sidebar-main").exists)
        XCTAssertTrue(app.drawerNewChatButton.exists)
        tap("sidebar-new")
        let welcome = item("assistant-welcome")
        XCTAssertTrue(welcome.waitForExistence(timeout: 8))
        tap("shell-composer-field")
        let field = item("shell-composer-field")
        field.typeText("starter")
        let draft = try XCTUnwrap(field.value as? String)
        XCTAssertTrue(draft.hasSuffix("starter"))
        XCUIDevice.shared.press(.home)
        XCTAssertTrue(app.wait(for: .runningBackground, timeout: 5) || app.state == .runningBackgroundSuspended)
        app.terminate()
        try launch()
        XCTAssertTrue(welcome.waitForExistence(timeout: 15))
        let restored = NSPredicate(format: "value == %@", draft)
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: restored, object: field)], timeout: 8), .completed)
        tap("shell-composer-field")
        app.typeKey("a", modifierFlags: .command)
        app.typeText(XCUIKeyboardKey.delete.rawValue)
        tap("assistant-sidebar-button")
        tap("sidebar-main")
        XCTAssertTrue(welcome.waitForNonExistence(timeout: 8))
        tap("phone-tab-more")
        tap("more-card-agents")
        XCTAssertTrue(item("agents-new").waitForExistence(timeout: 10))
        tap("phone-tab-assistant")
        tap("assistant-chat-more")
        XCTAssertTrue(item("assistant-new").waitForExistence(timeout: 8))
        tap("assistant-new")
        XCTAssertTrue(welcome.waitForExistence(timeout: 8))
    }

    func testDraftAndReadingAnchorSurviveBackgroundAndRelaunch() throws {
        try launch(["-openAssistant", longChat, "-composerBaseline", "YES", "-probes", "NO"])
        let state = item("chat.scrollState")
        XCTAssertTrue(state.waitForExistence(timeout: 20))
        let target = NSPredicate(format: "label CONTAINS %@", "key=" + longChat)
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: target, object: state)], timeout: 12), .completed)
        let field = item("shell-composer-field")
        tap("shell-composer-field")
        field.typeText("draft")
        let top = app.coordinate(withNormalizedOffset: .init(dx: 0.4, dy: 0.2))
        let bottom = app.coordinate(withNormalizedOffset: .init(dx: 0.4, dy: 0.63))
        for _ in 0..<3 { top.press(forDuration: 0.04, thenDragTo: bottom) }
        XCTAssertTrue(item("phone-tab-more").waitForExistence(timeout: 5), "dragging dismissed the keyboard")
        let read = NSPredicate(format: "label CONTAINS 'bottom=0' AND NOT label CONTAINS 'top=-' AND label CONTAINS 'mode=reading'")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: read, object: state)], timeout: 10), .completed)
        let anchor = try XCTUnwrap(state.label.split(separator: " ").first { $0.hasPrefix("top=") }).dropFirst(4)
        let draft = try XCTUnwrap(field.value as? String)
        XCTAssertTrue(draft.hasSuffix("draft"))
        XCUIDevice.shared.press(.home)
        XCTAssertTrue(app.wait(for: .runningBackground, timeout: 5) || app.state == .runningBackgroundSuspended)
        app.terminate()
        XCTAssertTrue(app.wait(for: .notRunning, timeout: 8))
        try launch(["-composerBaseline", "YES", "-probes", "NO"])
        let resumed = NSPredicate(format: "label CONTAINS %@ AND label CONTAINS 'restoredVisible=1' AND label CONTAINS 'bottom=0'", "restored=" + anchor)
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: resumed, object: state)], timeout: 20), .completed)
        XCTAssertTrue(target.evaluate(with: state), "A checkpoint from another chat is not a restoration")
        XCTAssertEqual(field.value as? String, draft)
        let jump = app.buttons["回到最新"].firstMatch
        XCTAssertTrue(jump.waitForExistence(timeout: 8))
        jump.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
        let latest = NSPredicate(format: "label CONTAINS 'bottom=1' AND label CONTAINS 'arrow=0' AND label CONTAINS 'newestShown=1'")
        XCTAssertEqual(XCTWaiter.wait(for: [XCTNSPredicateExpectation(predicate: latest, object: state)], timeout: 10), .completed)
        XCTAssertTrue(jump.waitForNonExistence(timeout: 3))
        tap("shell-composer-field")
        app.typeKey("a", modifierFlags: .command)
        app.typeText(XCUIKeyboardKey.delete.rawValue)
        XCTAssertFalse((field.value as? String)?.hasSuffix("draft") == true)
        XCUIDevice.shared.press(.home)
        XCTAssertTrue(app.wait(for: .runningBackground, timeout: 5) || app.state == .runningBackgroundSuspended)
    }

    func testSelectionSurvivesARelaunchAndTargetedOpensWin() throws {
        try launch(["-openAssistant", main])
        XCTAssertTrue(item("assistant-sidebar-button").waitForExistence(timeout: 15))
        let edge = app.coordinate(withNormalizedOffset: .init(dx: 0.015, dy: 0.49))
        edge.press(forDuration: 0.06, thenDragTo: app.coordinate(withNormalizedOffset: .init(dx: 0.83, dy: 0.5)))
        let mainRow = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "主对话")).firstMatch
        XCTAssertTrue(mainRow.waitForExistence(timeout: 8))
        XCTAssertFalse(item("shell-tab-agents").exists)
        let rows = app.buttons.matching(identifier: "sidebar-conversation")
        XCTAssertTrue(rows.firstMatch.waitForExistence(timeout: 8))
        let row = rows.firstMatch
        let name = row.label.components(separatedBy: CharacterSet(charactersIn: ",，")).first!
        row.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
        XCTAssertTrue(mainRow.waitForNonExistence(timeout: 5))
        let title = item("persona-avatar")
        XCTAssertTrue(title.waitForExistence(timeout: 8))
        XCTAssertTrue(title.label.contains(name))
        tap("phone-tab-more")
        tap("phone-tab-assistant")
        XCTAssertTrue(title.label.contains(name))
        app.terminate()
        try launch()
        XCTAssertTrue(title.waitForExistence(timeout: 15))
        XCTAssertTrue(title.label.contains(name))
        app.terminate()
        try launch(["-openAssistant", longChat, "-simulateTap", agent, "-probes", "YES"])
        let exact = app.staticTexts.matching(identifier: "chat.scrollState").matching(NSPredicate(format: "label CONTAINS %@", agent)).firstMatch
        XCTAssertTrue(exact.waitForExistence(timeout: 20), "The exact Agent must open even without a pinned tab")
    }

    func testTitleAndMoreMenuInOrdinaryAndMainChats() throws {
        let ordinary = "server/b2e4d6f8-0000-4000-8000-000000000002"
        try launch(["-openAssistant", ordinary])
        checkNewChatFromMenu(ordinary, title: "早报 · 周三")
        tap("assistant-sidebar-button")
        tap("sidebar-main")
        checkNewChatFromMenu(main, title: "助手")
        checkStaticTitleAndDismissMenu("助手", hasChat: false)
        XCTAssertTrue(item("assistant-welcome").exists)
    }

    private func checkNewChatFromMenu(_ key: String, title: String) {
        let selected = app.staticTexts.matching(identifier: "chat.scrollState")
            .matching(NSPredicate(format: "label CONTAINS %@", "key=" + key)).firstMatch
        XCTAssertTrue(selected.waitForExistence(timeout: 15))
        let welcome = item("assistant-welcome")
        XCTAssertFalse(welcome.exists)
        let field = item("shell-composer-field")
        XCTAssertTrue(field.waitForExistence(timeout: 10))
        let original = field.value as? String ?? ""
        let insertDraft = key != main && original.isEmpty
        let draft = insertDraft ? "2468" : original
        if insertDraft {
            tap("shell-composer-field")
            field.typeText(draft)
            XCTAssertEqual(field.value as? String, draft)
            app.tapChatMargin(above: field)
        }

        checkStaticTitleAndDismissMenu(title, hasChat: true)
        XCTAssertTrue(selected.exists)
        XCTAssertFalse(welcome.exists)
        XCTAssertTrue(field.exists)
        XCTAssertEqual(field.value as? String ?? "", draft)
        if insertDraft {
            tap("shell-composer-field")
            app.typeKey("a", modifierFlags: .command)
            app.typeText(XCUIKeyboardKey.delete.rawValue)
            XCTAssertEqual(field.value as? String ?? "", original)
        }
        tap("assistant-chat-more")
        tap("assistant-new")
        XCTAssertTrue(welcome.waitForExistence(timeout: 8))
    }

    private func checkStaticTitleAndDismissMenu(_ name: String, hasChat: Bool) {
        let titles = app.descendants(matching: .any).matching(identifier: "persona-avatar")
        XCTAssertTrue(titles.matching(NSPredicate(format: "label == %@", name)).firstMatch.waitForExistence(timeout: 8))
        XCTAssertEqual(titles.count, 1)
        XCTAssertNotEqual(titles.firstMatch.elementType, .button)
        let newChat = item("assistant-new")
        XCTAssertFalse(newChat.exists)
        tap("persona-avatar")
        XCTAssertFalse(newChat.exists)
        let more = item("assistant-chat-more")
        XCTAssertTrue(more.isHittable)
        XCTAssertGreaterThan(more.frame.midX, titles.firstMatch.frame.maxX)
        tap("assistant-chat-more")
        XCTAssertTrue(newChat.waitForExistence(timeout: 5))
        let row = newChat.frame, screen = app.frame
        guard let root = try? app.snapshot() else { return XCTFail("Missing menu snapshot") }
        var menu = CGRect.null
        func collectRows(_ node: XCUIElementSnapshot) {
            let frame = node.frame
            if node.elementType == .button, !frame.isEmpty, frame.intersects(screen),
               abs(frame.minX - row.minX) < 1, abs(frame.maxX - row.maxX) < 1 {
                menu = menu.union(frame)
            }
            for child in node.children { collectRows(child) }
        }
        collectRows(root)
        XCTAssertEqual(menu.minY, row.minY, "New Chat must be the topmost button in the menu column")
        XCTAssertGreaterThan(menu.maxY, row.maxY, "Expected another menu row below New Chat")
        XCTAssertEqual(newChat.isEnabled, hasChat)
        XCTAssertEqual(item("assistant-session-copy-id").exists, hasChat)
        let gutter = menu.minX - screen.minX
        XCTAssertGreaterThan(gutter, 0)
        let outside = app.coordinate(withNormalizedOffset: .zero)
            .withOffset(.init(dx: gutter / 2, dy: menu.midY - screen.minY))
        XCTAssertFalse(menu.contains(outside.screenPoint))
        outside.tap()
        XCTAssertTrue(newChat.waitForNonExistence(timeout: 5))
        XCTAssertEqual(titles.firstMatch.label, name)
    }

    /// Runs against scripts/mock/mock_hub.py with MOCK_CONVERSATION_GROUPS=1 (PERSONA_GROUPS_HUB).
    /// Covers Pinned -> collapsible colored custom groups -> Chats, creating a group from the top-bar
    /// More menu and history long-press, moving between groups, Pin <-> Group round-trips, collapse/search,
    /// single-slot uniqueness, and persistence across a relaunch under the standard phone top bar
    /// (`-chat.compactFloatingChrome NO`).
    func testConversationGroupsCreateMovePinCollapseSearchAndReload() async throws {
        try await runConversationGroupsFlow(compactFloatingChrome: false)
    }

    /// Runs the same strict conversation groups regression flow with Compact Floating Capsules explicitly enabled
    /// (`-chat.compactFloatingChrome YES`) so the floating top-left capsule's `.phone` More menu, alerts, and
    /// accessibility container are verified independently of the default preference.
    func testConversationGroupsCreateMovePinCollapseSearchAndReloadWithCompactFloatingChrome() async throws {
        try await runConversationGroupsFlow(compactFloatingChrome: true)
    }

    private func runConversationGroupsFlow(compactFloatingChrome: Bool) async throws {
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_GROUPS_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py with MOCK_CONVERSATION_GROUPS=1 (PERSONA_GROUPS_HUB)")
        }
        guard let url = URL(string: hub), ["localhost", "127.0.0.1"].contains(url.host) else {
            throw XCTSkip("Use the loopback fixture")
        }
        continueAfterFailure = false
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        let trip = "server/groups-trip"
        let garden = "server/groups-garden"
        let floatingArg = compactFloatingChrome ? "YES" : "NO"
        let launchArgs: ([String]) -> [String] = { extra in
            ["-pairURL", pair, "-AppleLanguages", "(zh-Hans)", "-labs.phoneChats", "YES",
             "-chat.compactFloatingChrome", floatingArg,
             "-app.navigation", "sidebar", "-showScrollState", "YES", "-dev.openChat", ""] + extra
        }

        func assertTopBarChromeMode(
            file: StaticString = #filePath,
            line: UInt = #line
        ) {
            let capsule = item("compact-floating-top-capsule")
            let title = item("persona-avatar")
            let sidebar = item("assistant-sidebar-button")
            let more = item("assistant-chat-more")
            XCTAssertTrue(sidebar.waitForExistence(timeout: 12), "Missing assistant-sidebar-button", file: file, line: line)
            XCTAssertTrue(more.waitForExistence(timeout: 12), "Missing assistant-chat-more", file: file, line: line)
            if compactFloatingChrome {
                XCTAssertTrue(capsule.waitForExistence(timeout: 12),
                              "Expected compact-floating-top-capsule when -chat.compactFloatingChrome YES",
                              file: file, line: line)
                XCTAssertFalse(title.exists,
                               "Standard phone header persona-avatar should not appear when compact floating chrome is enabled",
                               file: file, line: line)
            } else {
                XCTAssertTrue(title.waitForExistence(timeout: 12),
                              "Expected standard phone header persona-avatar when -chat.compactFloatingChrome NO",
                              file: file, line: line)
                XCTAssertFalse(capsule.exists,
                               "compact-floating-top-capsule should not appear when -chat.compactFloatingChrome NO",
                               file: file, line: line)
            }
        }

        func resetGroupsMockHub() async throws {
            let resetURL = try XCTUnwrap(URL(string: hub + "/mock/reset"))
            var request = URLRequest(url: resetURL)
            request.timeoutInterval = 5
            let (_, response) = try await URLSession.shared.data(for: request)
            XCTAssertEqual((response as? HTTPURLResponse)?.statusCode, 200, "Mock hub /mock/reset returned unexpected status")
        }

        func conversationRows(titled title: String) -> XCUIElementQuery {
            app.buttons.matching(NSPredicate(format: "identifier == 'sidebar-conversation' AND label CONTAINS %@", title))
        }

        func historyList() -> XCUIElement {
            let collection = app.collectionViews.firstMatch
            if collection.exists { return collection }
            return app.tables.firstMatch
        }

        func scrollHistoryToTop() {
            let list = historyList()
            let topHeading = item("sidebar-history-pinned")
            for _ in 0..<4 {
                if topHeading.exists && topHeading.isHittable { break }
                list.swipeDown()
            }
        }

        func nudge(_ list: XCUIElement, towardUp: Bool) {
            let start = list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: towardUp ? 0.65 : 0.35))
            let end = list.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: towardUp ? 0.35 : 0.65))
            start.press(forDuration: 0.05, thenDragTo: end)
        }

        func ensureVisible(_ element: XCUIElement, maxSwipes: Int = 5) -> Bool {
            if element.exists && element.isHittable { return true }
            let list = historyList()
            for _ in 0..<maxSwipes {
                nudge(list, towardUp: true)
                if element.exists && element.isHittable { return true }
            }
            for _ in 0..<maxSwipes {
                nudge(list, towardUp: false)
                if element.exists && element.isHittable { return true }
            }
            return element.exists && element.isHittable
        }

        func assertRowBetween(
            _ title: String,
            after upper: XCUIElement,
            before lower: XCUIElement?,
            scroll: Bool = false,
            timeout: TimeInterval = 10,
            file: StaticString = #filePath,
            line: UInt = #line
        ) async throws {
            let matches = conversationRows(titled: title)
            let row = matches.firstMatch
            if scroll {
                _ = ensureVisible(row)
            }
            let list = historyList()
            var scrollSteps = 0
            let deadline = ContinuousClock.now + .seconds(timeout)
            while ContinuousClock.now < deadline {
                let rowExists = row.exists
                let upperExists = upper.exists
                let lowerExists = lower?.exists ?? true
                if matches.count == 1, rowExists, upperExists, lowerExists {
                    let y = row.frame.midY
                    if y > upper.frame.maxY {
                        if let lower {
                            if y < lower.frame.minY { return }
                        } else {
                            return
                        }
                    }
                }
                if scroll, scrollSteps < 8 {
                    scrollSteps += 1
                    if !upperExists {
                        nudge(list, towardUp: false)
                    } else if !rowExists || !lowerExists {
                        nudge(list, towardUp: true)
                    } else if row.frame.midY <= upper.frame.maxY {
                        nudge(list, towardUp: false)
                    } else if let lower, row.frame.midY >= lower.frame.minY {
                        nudge(list, towardUp: true)
                    }
                }
                try await Task.sleep(for: .milliseconds(100))
            }
            XCTFail("Expected '\(title)' exactly once between \(upper.identifier) and \(lower?.identifier ?? "end")",
                    file: file, line: line)
        }

        try await resetGroupsMockHub()

        app.launchArguments = launchArgs(["-openAssistant", garden])
        app.launchPinned(navigation: false)
        assertTopBarChromeMode()

        // 1. Open history and check Pinned -> custom groups -> Chats order, collapse & search.
        tap("assistant-sidebar-button")
        let pinnedHeading = item("sidebar-history-pinned")
        let chatsHeading = item("sidebar-history-chats")
        let travelHeader = item("sidebar-tag-group-旅行")
        let decorHeader = item("sidebar-tag-group-装修")
        let bookHeader = item("sidebar-tag-group-读书会")
        XCTAssertTrue(pinnedHeading.waitForExistence(timeout: 12))
        XCTAssertTrue(travelHeader.waitForExistence(timeout: 12))
        XCTAssertTrue(decorHeader.exists)
        XCTAssertTrue(bookHeader.exists)
        XCTAssertTrue(chatsHeading.waitForExistence(timeout: 8))
        XCTAssertLessThan(pinnedHeading.frame.minY, travelHeader.frame.minY)
        XCTAssertLessThan(travelHeader.frame.minY, decorHeader.frame.minY)
        XCTAssertLessThan(decorHeader.frame.minY, bookHeader.frame.minY)
        XCTAssertLessThan(bookHeader.frame.minY, chatsHeading.frame.minY)

        try await assertRowBetween("每周健身计划", after: pinnedHeading, before: travelHeader)
        try await assertRowBetween("京都五天行程", after: travelHeader, before: decorHeader)
        try await assertRowBetween("阳台种什么好养", after: chatsHeading, before: nil, scroll: true)
        scrollHistoryToTop()

        let tripRow = conversationRows(titled: "京都五天行程").firstMatch

        // Collapse the travel group: its row hides while the header stays.
        XCTAssertTrue(ensureVisible(travelHeader))
        travelHeader.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
        XCTAssertTrue(tripRow.waitForNonExistence(timeout: 5))

        // Search still finds the chat inside the collapsed group.
        tap("assistant-sidebar-search")
        let search = item("assistant-sidebar-search")
        search.typeText("京都")
        XCTAssertTrue(tripRow.waitForExistence(timeout: 8))

        // Clear search, dismiss keyboard so lower section headers are not clipped, and expand the travel group again.
        let clearSearch = app.buttons["清除搜索"].firstMatch
        if clearSearch.waitForExistence(timeout: 3) {
            clearSearch.tap()
        } else {
            app.typeKey("a", modifierFlags: .command)
            app.typeText(XCUIKeyboardKey.delete.rawValue)
        }
        if app.keyboards.firstMatch.exists {
            app.typeText(XCUIKeyboardKey.return.rawValue)
        }
        XCTAssertTrue(travelHeader.waitForExistence(timeout: 8))
        travelHeader.coordinate(withNormalizedOffset: .init(dx: 0.5, dy: 0.5)).tap()
        try await assertRowBetween("京都五天行程", after: travelHeader, before: decorHeader, scroll: true)

        // 2. Close history and create a new weekend group from the active chat's top-right More menu.
        tap("assistant-drawer-close")
        XCTAssertTrue(travelHeader.waitForNonExistence(timeout: 5))
        tap("assistant-chat-more")
        tap("conversation-menu-new-group")
        let alert = app.alerts["新建分组"]
        XCTAssertTrue(alert.waitForExistence(timeout: 8))
        let nameField = alert.textFields.firstMatch
        XCTAssertTrue(nameField.waitForExistence(timeout: 5))
        nameField.tap()
        nameField.typeText("周末")
        alert.buttons["创建"].tap()
        XCTAssertTrue(alert.waitForNonExistence(timeout: 5))

        // Verify the new weekend group appears before Chats with the active chat strictly inside it (not in Chats).
        tap("assistant-sidebar-button")
        let weekendHeader = item("sidebar-tag-group-周末")
        XCTAssertTrue(ensureVisible(weekendHeader))
        XCTAssertTrue(ensureVisible(chatsHeading))
        XCTAssertLessThan(bookHeader.frame.minY, weekendHeader.frame.minY)
        XCTAssertLessThan(weekendHeader.frame.minY, chatsHeading.frame.minY)
        try await assertRowBetween("阳台种什么好养", after: weekendHeader, before: chatsHeading, scroll: true)

        // 3. Long-press the grouped chat in history -> Pin (Group -> Pinned atomic switch).
        let gardenRow = conversationRows(titled: "阳台种什么好养").firstMatch
        XCTAssertTrue(ensureVisible(gardenRow))
        gardenRow.press(forDuration: 0.8)
        tap("conversation-menu-pin")
        scrollHistoryToTop()
        try await assertRowBetween("阳台种什么好养", after: pinnedHeading, before: travelHeader)

        // 4. Long-press the pinned chat -> Move to Group -> decor group (Pinned -> Group atomic switch).
        XCTAssertTrue(ensureVisible(gardenRow))
        gardenRow.press(forDuration: 0.8)
        tap("conversation-menu-move-to-group")
        let moveDecorByID = app.buttons["conversation-menu-move-group-装修"].firstMatch
        let moveDecorFallback = app.buttons.matching(
            NSPredicate(format: "identifier == '' AND label == '装修'")
        ).firstMatch
        let moveDecor = moveDecorByID.waitForExistence(timeout: 3) ? moveDecorByID : moveDecorFallback
        XCTAssertTrue(moveDecor.waitForExistence(timeout: 8), "Missing move-to-group menu item for 装修")
        moveDecor.tap()
        try await assertRowBetween("阳台种什么好养", after: decorHeader, before: bookHeader, scroll: true)

        // 5. Long-press an ungrouped chat in history -> New Group… (idea group), verifying history long-press create entry.
        let notesRow = conversationRows(titled: "整理这个季度的读书笔记").firstMatch
        XCTAssertTrue(ensureVisible(notesRow))
        notesRow.press(forDuration: 0.8)
        tap("conversation-menu-new-group")
        XCTAssertTrue(alert.waitForExistence(timeout: 8))
        let historyNameField = alert.textFields.firstMatch
        XCTAssertTrue(historyNameField.waitForExistence(timeout: 5))
        historyNameField.tap()
        historyNameField.typeText("灵感")
        alert.buttons["创建"].tap()
        XCTAssertTrue(alert.waitForNonExistence(timeout: 5))
        let ideaHeader = item("sidebar-tag-group-灵感")
        XCTAssertTrue(ensureVisible(ideaHeader))
        XCTAssertTrue(ensureVisible(chatsHeading))
        XCTAssertLessThan(weekendHeader.frame.minY, ideaHeader.frame.minY)
        XCTAssertLessThan(ideaHeader.frame.minY, chatsHeading.frame.minY)
        try await assertRowBetween("整理这个季度的读书笔记", after: ideaHeader, before: chatsHeading, scroll: true)

        // 6. Relaunch to confirm groups, moves, and both entries persist after refresh.
        app.terminate()
        XCTAssertTrue(app.wait(for: .notRunning, timeout: 8))
        app.launchArguments = launchArgs(["-openAssistant", trip])
        app.launchPinned(navigation: false)
        assertTopBarChromeMode()
        tap("assistant-sidebar-button")
        XCTAssertTrue(ensureVisible(decorHeader))
        try await assertRowBetween("阳台种什么好养", after: decorHeader, before: bookHeader, scroll: true)
        XCTAssertTrue(ensureVisible(weekendHeader))
        XCTAssertTrue(ensureVisible(ideaHeader))
        XCTAssertTrue(ensureVisible(chatsHeading))
        try await assertRowBetween("整理这个季度的读书笔记", after: ideaHeader, before: chatsHeading, scroll: true)

        // 7. Move to existing decor group via top-bar More menu on trip (currently in travel group), then remove from group.
        tap("assistant-drawer-close")
        tap("assistant-chat-more")
        tap("conversation-menu-move-to-group")
        let topBarMoveDecorByID = app.buttons["conversation-menu-move-group-装修"].firstMatch
        let topBarMoveDecorFallback = app.buttons.matching(
            NSPredicate(format: "identifier == '' AND label == '装修'")
        ).firstMatch
        let topBarMoveDecor = topBarMoveDecorByID.waitForExistence(timeout: 3) ? topBarMoveDecorByID : topBarMoveDecorFallback
        XCTAssertTrue(topBarMoveDecor.waitForExistence(timeout: 8), "Missing top-bar move-to-group menu item for 装修")
        topBarMoveDecor.tap()
        tap("assistant-sidebar-button")
        XCTAssertTrue(ensureVisible(decorHeader))
        try await assertRowBetween("京都五天行程", after: decorHeader, before: bookHeader, scroll: true)

        // 8. Remove from group via top-bar More menu on trip (now in decor group) -> lands strictly under Chats.
        tap("assistant-drawer-close")
        tap("assistant-chat-more")
        tap("conversation-menu-remove-from-group")
        tap("assistant-sidebar-button")
        XCTAssertTrue(ensureVisible(chatsHeading))
        try await assertRowBetween("京都五天行程", after: chatsHeading, before: nil, scroll: true)

        // 9. Remove from group via history long-press on notes (currently in idea group) -> lands strictly under Chats.
        let reloadedNotesRow = conversationRows(titled: "整理这个季度的读书笔记").firstMatch
        XCTAssertTrue(ensureVisible(reloadedNotesRow))
        reloadedNotesRow.press(forDuration: 0.8)
        tap("conversation-menu-remove-from-group")
        try await assertRowBetween("整理这个季度的读书笔记", after: chatsHeading, before: nil, scroll: true)
    }
}
