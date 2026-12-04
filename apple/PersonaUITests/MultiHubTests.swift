import XCTest

/// Several groups of hubs on one phone (docs/protocol/multi-hub.md), against three scripts/mock_hub.py: A alone (Home), B and C one
/// group (Work and Work 2, each lists the other in its hello's mesh; C owns the MacBook). Both groups have a MacBook with the same
/// machine and session ids and the same interaction ids, so a request sent to the wrong group's hub shows. Start them
/// as docs/operations/testing.md「Multiple hubs」 says and pass TEST_RUNNER_PERSONA_HUB_A / _B / _C (http://127.0.0.1:<port>).
final class MultiHubTests: XCTestCase {
    private struct Hubs { var a: String; var b: String; var c: String }

    private func hubs() throws -> Hubs {
        let env = ProcessInfo.processInfo.environment
        guard let a = env["PERSONA_HUB_A"], let b = env["PERSONA_HUB_B"], let c = env["PERSONA_HUB_C"] else {
            throw XCTSkip("needs three scripts/mock_hub.py (PERSONA_HUB_A, PERSONA_HUB_B, PERSONA_HUB_C)")
        }
        return Hubs(a: a, b: b, c: c)
    }

    private func pair(_ hub: String) -> String {
        "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
    }

    private func launch(_ h: Hubs, _ args: [String]) -> XCUIApplication {
        let app = XCUIApplication()
        app.launchArguments = ["--", "-pairURL", pair(h.a), "-pairURL2", pair(h.b), "-pairURL3", pair(h.c),
                               "-openAgentsFresh", "YES", "-openChatsFresh", "YES", "-dev.openChat", ""] + args
        app.launchPinned()
        dismissNotificationPrompt()
        return app
    }

    /// A launch without -pairURL before this one (the unit tests' host app) asked for notifications: the system's
    /// alert can still be up, over the app (and the app inactive under it).
    private func dismissNotificationPrompt() {
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        for label in ["不允许", "Don’t Allow", "Don't Allow"] where springboard.alerts.buttons[label].waitForExistence(timeout: 1) {
            springboard.alerts.buttons[label].tap()
            return
        }
    }

    private func mock(_ hub: String, _ path: String) -> [String: Any] {
        guard let data = try? Data(contentsOf: URL(string: hub + path)!),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return [:] }
        return obj
    }

    private func resolved(_ hub: String) -> [String] {
        (mock(hub, "/mock/resolved")["resolved"] as? [[String: Any]] ?? []).compactMap { $0["id"] as? String }
    }

    private func shot(_ name: String) {
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        for label in ["好", "OK"] where springboard.alerts.buttons[label].waitForExistence(timeout: 1) {
            springboard.alerts.buttons[label].tap()
            _ = springboard.alerts.firstMatch.waitForNonExistence(timeout: 2)
            break
        }
        let s = XCTAttachment(screenshot: XCUIScreen.main.screenshot())
        s.name = name
        s.lifetime = .keepAlways
        add(s)
    }

    private func text(_ app: XCUIApplication, containing s: String) -> XCUIElement {
        app.staticTexts.matching(NSPredicate(format: "label CONTAINS %@", s)).firstMatch
    }

    private func port(_ hub: String) -> String { URL(string: hub)?.port.map(String.init) ?? hub }

    /// Settings › Hub Connection, by the page's identifier: its title was renamed and is translated (#22907).
    @MainActor private func hubsPage(_ app: XCUIApplication) -> XCUIElement {
        app.descendants(matching: .any)["hubs.page"].firstMatch
    }

    /// Settings › Hub Connection's row for the paired hub at this address.
    @MainActor private func hubRow(_ app: XCUIApplication, _ hub: String) -> XCUIElement {
        app.descendants(matching: .any)
            .matching(NSPredicate(format: "identifier BEGINSWITH 'hubs.hub.' AND label CONTAINS %@", ":" + port(hub))).firstMatch
    }

    /// Settings › Hub Connection's Disconnect This Group buttons, one per group, in the page's order. The list makes a row
    /// only near the screen and the second group's button is below it, so this scrolls to the end collecting them, then
    /// back up until `top` can be tapped.
    @MainActor private func groupDisconnects(_ app: XCUIApplication, top: XCUIElement) -> [String] {
        let page = hubsPage(app)
        let removes = app.buttons.matching(NSPredicate(format: "identifier BEGINSWITH 'hubs.remove.'"))
        var ids: [String] = []
        for _ in 0..<10 {
            for id in removes.allElementsBoundByIndex.map { $0.identifier } where !ids.contains(id) { ids.append(id) }
            let add = app.buttons["hubs.add"]
            if add.exists && add.isHittable { break }
            page.swipeUp()
        }
        for _ in 0..<10 where !(top.exists && top.isHittable) { page.swipeDown() }
        return ids
    }

    /// Waits until the groups listed are `count` (B and C merge once their hellos are in).
    @MainActor private func waitForGroups(_ app: XCUIApplication, _ count: Int, top: XCUIElement) -> [String] {
        var groups = groupDisconnects(app, top: top)
        let deadline = Date.now.addingTimeInterval(20)
        while groups.count != count, Date.now < deadline {
            usleep(500_000)
            groups = groupDisconnects(app, top: top)
        }
        return groups
    }

    /// The Agents list's ⋯ menu: show one group only (All Hubs: every group).
    private func showOnly(_ app: XCUIApplication, _ group: String) {
        let menu = app.buttons.matching(NSPredicate(format: "label BEGINSWITH '分组' OR label BEGINSWITH '当前'")).firstMatch
        XCTAssertTrue(menu.waitForExistence(timeout: 5), "no ⋯ menu:\n\(app.debugDescription)")
        menu.tap()
        let item = app.buttons[group].firstMatch
        XCTAssertTrue(item.waitForExistence(timeout: 5), "no \(group) in the menu:\n\(app.debugDescription)")
        item.tap()
    }

    /// A chat's pictures come from its own group's hub while another group is the current one (#1555: they were asked
    /// of the current group's hub, which did not have them, and stayed on Retry). Home (A) runs with
    /// `MOCK_TURN_IMAGES=many` (the blog chat on its studio machine, whose last turn looked at five pictures; Work keeps
    /// no studio), said with TEST_RUNNER_PERSONA_HUB_A_TURN_IMAGES=1.
    @MainActor func testAChatsPicturesComeFromItsOwnHub() throws {
        let h = try hubs()
        guard ProcessInfo.processInfo.environment["PERSONA_HUB_A_TURN_IMAGES"] == "1" else {
            throw XCTSkip("hub A with MOCK_TURN_IMAGES=many (PERSONA_HUB_A_TURN_IMAGES=1)")
        }
        let app = launch(h, ["-tab", "dev", "-openHub", "2", "-openSession", "studio/a1f3c2d4-0000-4000-8000-000000000003",
                             "-openImagesFresh", "YES"])
        let tile = app.buttons["viewed-image-0"]
        XCTAssertTrue(tile.waitForExistence(timeout: 30), "no viewed images in Home's blog chat:\n\(app.debugDescription)")
        let notLoaded = "图片没载入，点按重试"
        let tiles = (0..<5).map { app.buttons["viewed-image-\($0)"] }
        // Loaded: every tile there has its picture's caption, none says it did not load.
        let deadline = Date.now.addingTimeInterval(20)
        while Date.now < deadline, tiles.contains(where: { $0.exists && $0.label == notLoaded }) || tile.label.isEmpty {
            usleep(500_000)
        }
        shot("pictures from their own hub")
        XCTAssertFalse(tiles.contains { $0.exists && $0.label == notLoaded }, "a picture did not load: \(tiles.map(\.label))")
        tile.tap()
        XCTAssertTrue(app.descendants(matching: .any)["viewer-page-0"].waitForExistence(timeout: 10), "the viewer has no picture")
        // And none was asked of Work's hubs, which do not have them.
        for (name, hub) in [("B", h.b), ("C", h.c)] {
            XCTAssertEqual(mock(hub, "/mock/images?asked=1")["asked"] as? Int, 0, "a picture was asked of hub \(name)")
        }
    }

    /// The Agents list shows both groups' requests, each saying its group, and can show one group only; Allow on each
    /// goes to that group's hub only (both groups have the same interaction id on the same machine and session ids).
    @MainActor func testMergedListAndAnswersGoToTheirOwnHub() throws {
        let h = try hubs()
        let app = launch(h, ["-tab", "dev"])
        // The cards that need you; not by their section's title, 「需要你」, which the filter chip says too.
        let needs = app.descendants(matching: .any).matching(identifier: "agents.interaction").firstMatch
        XCTAssertTrue(needs.waitForExistence(timeout: 20), "no cards that need you")
        let home = text(app, containing: "MacBook · 家里")
        XCTAssertTrue(home.waitForExistence(timeout: 10), "the first group's MacBook does not say its group:\n\(app.debugDescription)")
        shot("merged")

        // Only the second group: its request shows, the first group's do not.
        showOnly(app, "公司")
        let work = text(app, containing: "工作 MacBook · 公司")
        XCTAssertTrue(work.waitForExistence(timeout: 10), "no request from the second group:\n\(app.debugDescription)")
        XCTAssertFalse(text(app, containing: "· 家里").exists, "the hub filter left the first group's rows")
        shot("second group only")

        let beforeA = resolved(h.a), beforeWork = resolved(h.b) + resolved(h.c)
        let workCard = app.cells.containing(NSPredicate(format: "label CONTAINS %@", "工作 MacBook · 公司")).firstMatch
        XCTAssertTrue(workCard.buttons["允许"].waitForExistence(timeout: 5), "no 允许 on the second group's card")
        workCard.buttons["允许"].tap()
        let deadline = Date.now.addingTimeInterval(10)
        while Date.now < deadline, resolved(h.b).count + resolved(h.c).count == beforeWork.count { usleep(200_000) }
        let work2 = resolved(h.b) + resolved(h.c)
        XCTAssertEqual(work2.count, beforeWork.count + 1, "the second group's hubs did not get the answer")
        XCTAssertEqual(resolved(h.a), beforeA, "the first group's hub got the second group's answer")

        // Every group again, and the first group's own (the same interaction id, at the other hub).
        showOnly(app, "全部 hub")
        let homeCard = app.cells.containing(NSPredicate(format: "label CONTAINS %@", "MacBook · 家里")).firstMatch
        XCTAssertTrue(homeCard.buttons["允许"].waitForExistence(timeout: 10), "no 允许 on the first group's card")
        homeCard.buttons["允许"].tap()
        let d2 = Date.now.addingTimeInterval(10)
        while Date.now < d2, resolved(h.a).count == beforeA.count { usleep(200_000) }
        XCTAssertEqual(resolved(h.a).count, beforeA.count + 1, "the first group's hub did not get its answer")
        XCTAssertEqual((resolved(h.b) + resolved(h.c)).count, work2.count, "the second group got the first group's answer")
        shot("answered")
    }

    /// Settings › Hub Connection lists the two groups (B and C one group); disconnecting Work leaves Home and its agents as they were.
    @MainActor func testDisconnectingOneGroupLeavesTheOther() throws {
        let h = try hubs()
        let app = launch(h, ["-tab", "settings", "-openHubs", "YES"])
        XCTAssertTrue(hubsPage(app).waitForExistence(timeout: 20), "no Hub Connection page:\n\(app.debugDescription)")
        // Two groups: the second one has both its hubs.
        let home = hubRow(app, h.a)
        XCTAssertTrue(home.waitForExistence(timeout: 10) && hubRow(app, h.b).waitForExistence(timeout: 10) && hubRow(app, h.c).exists,
                      "not every hub is listed:\n\(app.debugDescription)")
        let groups = waitForGroups(app, 2, top: home)
        XCTAssertEqual(groups.count, 2, "B and C did not become one group: \(groups)\n\(app.debugDescription)")
        shot("hubs")
        // The second group's Disconnect This Group (the default group is first), and the dialog's, which says the same.
        let second = app.buttons[groups[groups.count - 1]]
        for _ in 0..<10 where !(second.exists && second.isHittable) { hubsPage(app).swipeUp() }
        second.tap()
        let confirm = app.buttons.matching(NSPredicate(format: "label == '断开这一组' AND NOT (identifier BEGINSWITH 'hubs.remove.')")).firstMatch
        XCTAssertTrue(confirm.waitForExistence(timeout: 5), "no confirmation:\n\(app.debugDescription)")
        confirm.tap()
        XCTAssertTrue(second.waitForNonExistence(timeout: 10), "the disconnected group is still listed")
        XCTAssertEqual(groupDisconnects(app, top: home), Array(groups.prefix(1)), "not only the first group is left")
        shot("one group left")

        // Back to one group: a cold launch with what this device kept (no -pairURL, which would pair the first hub afresh)
        // shows Agents as with one hub (no group names), the first hub's agents all there.
        app.terminate()
        let relaunch = XCUIApplication()
        relaunch.launchArguments = ["--", "-openAgentsFresh", "YES", "-dev.openChat", "", "-tab", "dev"]
        relaunch.launchPinned()
        // The current assistant's agents: the mock's MacBook, and its 「补齐网络层的单元测试」, belong to another assistant.
        XCTAssertTrue(relaunch.buttons["agents.filter.all"].waitForExistence(timeout: 20), "no Agents list:\n\(relaunch.debugDescription)")
        for title in ["排查 /orders 接口变慢", "博客迁移到 Astro"] {
            let row = text(relaunch, containing: title)
            for _ in 0..<5 where !row.waitForExistence(timeout: 3) { relaunch.swipeUp(velocity: .slow) }
            XCTAssertTrue(row.exists, "no \(title): the first hub's agents are not all there:\n\(relaunch.debugDescription)")
        }
        XCTAssertFalse(text(relaunch, containing: "· Home").exists, "one group but rows still name it")
        for work in ["· Work", "Work MacBook", "Work server"] {
            XCTAssertFalse(text(relaunch, containing: work).exists, "the disconnected group's rows are still there (\(work))")
        }
    }

    /// New Chat, switching to the other group's MacBook: the first MacBook's directories go as soon as it is picked, not
    /// when the other hub answers, and a hub that does not answer says so (they stayed under the second card, and the
    /// directory browser showed only "Can't open" with an empty path).
    @MainActor func testNewChatOnTheOtherGroupsMachine() throws {
        let h = try hubs()
        // No -newChat.machine: a launch argument outranks what the sheet saves, so the picked card would never change.
        let app = launch(h, ["-tab", "dev"])
        defer { for hub in [h.b, h.c] { _ = mock(hub, "/mock/delay?s=0"); _ = mock(hub, "/mock/down?s=0") } }
        let newChat = app.buttons["新建会话"]
        XCTAssertTrue(newChat.waitForExistence(timeout: 20), "no 新建会话:\n\(app.debugDescription)")
        newChat.tap()
        // The machine cards (labelled name, then group), not the Agents rows under the sheet that name the machine too.
        let home = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "MacBook")).firstMatch
        let work = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "工作 MacBook")).firstMatch
        let recent = app.buttons.matching(NSPredicate(format: "label BEGINSWITH %@", "weather")).firstMatch
        XCTAssertTrue(home.waitForExistence(timeout: 15), "no MacBook card:\n\(app.debugDescription)")
        home.tap()
        XCTAssertTrue(recent.waitForExistence(timeout: 15), "the first group's MacBook lists no recent directory:\n\(app.debugDescription)")
        XCTAssertTrue(work.exists, "no MacBook from the second group")
        shot("first group")

        // The second group's hubs answer slowly: picking its MacBook empties the list at once, then fills it with its own.
        for hub in [h.b, h.c] { _ = mock(hub, "/mock/delay?s=6") }
        work.tap()
        let gone = NSPredicate(format: "exists == false")
        expectation(for: gone, evaluatedWith: recent)
        waitForExpectations(timeout: 2)
        XCTAssertTrue(app.buttons["newChat.directory"].label.contains("选择目录"), app.buttons["newChat.directory"].label)
        XCTAssertFalse(app.buttons["开始对话"].isEnabled, "Start Chat with the other machine's directory")
        shot("second group loading")
        XCTAssertTrue(recent.waitForExistence(timeout: 30), "the second group's MacBook never listed its own directories")
        for hub in [h.b, h.c] { _ = mock(hub, "/mock/delay?s=0") }

        // Back to the first, then the second while its hubs are gone: nothing of the first stays, and it says why.
        home.tap()
        XCTAssertTrue(recent.waitForExistence(timeout: 15))
        for hub in [h.b, h.c] { _ = mock(hub, "/mock/down?s=120") }
        work.tap()
        expectation(for: gone, evaluatedWith: recent)
        waitForExpectations(timeout: 2)
        let error = app.descendants(matching: .any).matching(identifier: "newChat.error").firstMatch
        XCTAssertTrue(error.waitForExistence(timeout: 45), "no word on the hub out of reach:\n\(app.debugDescription)")
        XCTAssertTrue(error.label.contains("连不上这台电脑所在的 hub"), error.label)
        XCTAssertFalse(app.buttons["开始对话"].isEnabled)
        shot("second group out of reach")

        app.buttons["newChat.directory"].tap()
        let retry = app.buttons["dirBrowser.retry"]
        XCTAssertTrue(retry.waitForExistence(timeout: 45), "the directory browser did not offer Retry:\n\(app.debugDescription)")
        XCTAssertTrue(text(app, containing: "连不上这台电脑所在的 hub").exists, "the directory browser does not say the hub is out of reach")
        shot("directory browser out of reach")
    }

    /// The hub the second group is on goes away: the group goes on through its other hub.
    @MainActor func testGroupMovesToItsOtherHub() throws {
        let h = try hubs()
        let app = launch(h, ["-tab", "settings", "-openHubs", "YES"])
        XCTAssertTrue(hubsPage(app).waitForExistence(timeout: 20), "no Hub Connection page:\n\(app.debugDescription)")
        let b = hubRow(app, h.b), c = hubRow(app, h.c)
        XCTAssertTrue(b.waitForExistence(timeout: 10) && c.exists)
        let deadline = Date.now.addingTimeInterval(15)
        while Date.now < deadline, !b.label.contains("在用"), !c.label.contains("在用") { usleep(300_000) }
        let onB = b.label.contains("在用")
        XCTAssertTrue(onB || c.label.contains("在用"), "neither of the second group's hubs is in use: \(b.label) / \(c.label)")
        let (down, other) = onB ? (h.b, c) : (h.c, b)
        _ = mock(down, "/mock/down?s=40")
        let moved = NSPredicate(format: "label CONTAINS '在用'")
        expectation(for: moved, evaluatedWith: other)
        waitForExpectations(timeout: 30)
        shot("moved")
        _ = mock(down, "/mock/down?s=0")
    }

    /// A rejected credential belongs to one group, not to the merged title while another group remains online (#1872).
    /// Both hubs of the work group refuse the device so its route cannot recover through the other member.
    @MainActor func testRevokedGroupSaysPairingExpiredAndOffersPairAgain() throws {
        let h = try hubs()
        let scheme = ProcessInfo.processInfo.environment["PERSONA_SCHEME"] ?? "light"
        let app = launch(h, ["-tab", "settings", "-openHubs", "YES", "-ui.scheme", scheme])
        defer { for hub in [h.b, h.c] { _ = mock(hub, "/mock/reject?s=0") } }
        XCTAssertTrue(hubsPage(app).waitForExistence(timeout: 20), "no Hub Connection page:\n\(app.debugDescription)")
        let home = hubRow(app, h.a), work = [hubRow(app, h.b), hubRow(app, h.c)]
        XCTAssertTrue(home.waitForExistence(timeout: 15) && work[0].waitForExistence(timeout: 15) && work[1].exists,
                      "not every hub is listed:\n\(app.debugDescription)")
        let groups = waitForGroups(app, 2, top: home)
        XCTAssertEqual(groups.count, 2, "B and C did not become one group: \(groups)\n\(app.debugDescription)")
        // Both groups in use before: what follows checks that only one of them stops.
        func inUse(_ row: XCUIElement) -> Bool { row.label.contains("在用") }
        let ready = Date.now.addingTimeInterval(15)
        while Date.now < ready, !(inUse(home) && work.contains(where: inUse)) { usleep(300_000) }
        XCTAssertTrue(inUse(home) && work.contains(where: inUse), "not both groups in use: \(home.label) / \(work.map { $0.label })")

        for hub in [h.b, h.c] { _ = mock(hub, "/mock/reject?s=30") }
        let stopped = Date.now.addingTimeInterval(10)
        while Date.now < stopped, work.contains(where: inUse) { usleep(300_000) }
        XCTAssertFalse(work.contains(where: inUse), "the rejected group stayed in use: \(work.map { $0.label })")
        XCTAssertTrue(inUse(home), "the other group was rejected too: \(home.label)")
        shot("revoked group header \(scheme)")
        let expired = text(app, containing: "配对已失效")
        let deadline = Date.now.addingTimeInterval(15)
        while Date.now < deadline, !expired.exists {
            app.swipeUp()
            _ = expired.waitForExistence(timeout: 1)
        }
        XCTAssertTrue(expired.exists, "the revoked group looks merely offline:\n\(app.debugDescription)")
        let repair = app.buttons.matching(NSPredicate(format: "identifier BEGINSWITH 'hubs.repair.'")).firstMatch
        XCTAssertTrue(repair.waitForExistence(timeout: 5), "no Pair Again for the revoked group:\n\(app.debugDescription)")
        shot("revoked group \(scheme)")
        repair.tap()
        XCTAssertTrue(app.navigationBars["连接 hub"].waitForExistence(timeout: 5), "Pair Again did not open the pairing sheet")
    }

    /// A new device whose network can only reach a member hub pairs through `via`, reads center data, survives a cold
    /// relaunch through the saved member candidate, and switches back to the center once the center recovers (#19592).
    /// Start two fresh `scripts/mock/mock_hub.py` instances for every run, as docs/operations/testing.md says (center
    /// with `MOCK_HUB_ID=hub-center MOCK_PAIR_TOKEN=jp_mockpair MOCK_MESH_CENTER=hub-center` and `MOCK_MACHINE_NAMES`
    /// naming its `server` machine 「中心服务器」, the name this test looks for, and member with
    /// `MOCK_HUB_ID=hub-member MOCK_MESH_CENTER=hub-center MOCK_MESH_FORWARD=<center>`) and pass
    /// TEST_RUNNER_PERSONA_PAIR_CENTER / TEST_RUNNER_PERSONA_PAIR_MEMBER.
    @MainActor func testPairThroughMemberOnlyRoute() throws {
        let env = ProcessInfo.processInfo.environment
        guard let center = env["PERSONA_PAIR_CENTER"], let member = env["PERSONA_PAIR_MEMBER"] else {
            throw XCTSkip("needs center + forwarding member mock_hub.py (PERSONA_PAIR_CENTER, PERSONA_PAIR_MEMBER)")
        }
        let centerPort = try XCTUnwrap(URL(string: center)?.port).description
        let memberPort = try XCTUnwrap(URL(string: member)?.port).description
        let token = env["PERSONA_PAIR_TOKEN"] ?? "jp_mockpair"
        func encode(_ s: String) -> String { s.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! }
        let pairLink = "persona://pair?url=\(encode(center))&token=\(encode(token))&hub=hub-center&via=\(encode(member))"

        _ = mock(center, "/mock/down?s=180")
        defer { _ = mock(center, "/mock/down?s=0") }

        let app = XCUIApplication()
        app.launchArguments = ["--", "-openWelcome", "YES", "-openPairLink", pairLink,
                               "-openAgentsFresh", "YES", "-openChatsFresh", "YES", "-dev.openChat", "", "-tab", "dev"]
        app.launchPinned()
        dismissNotificationPrompt()

        // Pairing succeeded through the member and loaded the center's machines even while direct center access is down:
        // a scanned link ends on the engine step for the hub machine, under the name only the center gives it.
        let save = app.buttons["engine.save"]
        XCTAssertTrue(save.waitForExistence(timeout: 30),
                      "member-only pairing did not reach the engine step:\n\(app.debugDescription)")
        XCTAssertTrue(text(app, containing: "中心服务器").waitForExistence(timeout: 5),
                      "the engine step does not show the center's machine:\n\(app.debugDescription)")
        // It has no skip (EngineChoiceTests): confirm the preselected engine. It saves with PUT, so a write to the center
        // goes through the member as well.
        for _ in 0..<4 where !save.isHittable { app.collectionViews.firstMatch.swipeUp(velocity: .slow) }
        save.tap()
        XCTAssertTrue(save.waitForNonExistence(timeout: 15), "the engine step did not finish:\n\(app.debugDescription)")
        XCTAssertTrue(text(app, containing: "中心服务器").waitForExistence(timeout: 30),
                      "center data did not load after member-only pairing:\n\(app.debugDescription)")
        let hits = mock(member, "/mock/hits")["hits"] as? [String: Int] ?? [:]
        XCTAssertGreaterThanOrEqual(hits["POST /api/v1/auth/tokens"] ?? 0, 1,
                                    "pairing token exchange did not go through member hub: \(hits)")
        XCTAssertGreaterThanOrEqual(hits["GET /api/v1/ws"] ?? 0, 1, "the live connection did not go through member hub: \(hits)")
        XCTAssertTrue(hits.keys.contains { $0.hasPrefix("PUT /api/v1/machines/") && $0.hasSuffix("/engine") },
                      "the engine step's save did not go through member hub: \(hits)")
        shot("paired via member")

        // Cold relaunch without -openPairLink while center is still down: the saved mesh route reconnects via member.
        app.terminate()
        let relaunch = XCUIApplication()
        relaunch.launchArguments = ["--", "-tab", "settings", "-openHubs", "YES"]
        relaunch.launchPinned()
        dismissNotificationPrompt()
        XCTAssertTrue(hubsPage(relaunch).waitForExistence(timeout: 20),
                      "no Hub Connection page on cold relaunch:\n\(relaunch.debugDescription)")
        let centerRow = relaunch.descendants(matching: .any)
            .matching(NSPredicate(format: "identifier BEGINSWITH 'hubs.hub.' AND label CONTAINS %@", centerPort)).firstMatch
        let memberRow = relaunch.descendants(matching: .any)
            .matching(NSPredicate(format: "identifier == 'hubs.mesh.hub-member' AND label CONTAINS %@", memberPort)).firstMatch
        XCTAssertTrue(centerRow.waitForExistence(timeout: 15), "paired center row missing:\n\(relaunch.debugDescription)")
        XCTAssertTrue(memberRow.waitForExistence(timeout: 15), "linked member row missing:\n\(relaunch.debugDescription)")
        let inUse = NSPredicate(format: "label CONTAINS '在用'")
        expectation(for: inUse, evaluatedWith: memberRow)
        waitForExpectations(timeout: 20)
        shot("cold start via member")

        // Center recovers while member stays up: foregrounding picks center over member again.
        _ = mock(center, "/mock/down?s=0")
        XCUIDevice.shared.press(.home)
        sleep(2)
        relaunch.activate()
        expectation(for: inUse, evaluatedWith: centerRow)
        waitForExpectations(timeout: 30)
        shot("recovered to center")
    }
}
