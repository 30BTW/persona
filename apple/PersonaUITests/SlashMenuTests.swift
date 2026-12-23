import XCTest

/// Typing "/" in an agent's composer opens the list of commands over it, as on the web (#2747): it filters as more is
/// typed, and a tap on a row puts the row's text in the box without sending it. The default style's Shell composer.
/// Against scripts/mock/mock_hub.py
/// (PERSONA_MOCK_HUB).
final class SlashMenuTests: XCTestCase {
    private var hub: String!

    override func setUpWithError() throws {
        continueAfterFailure = false
        guard let hub = ProcessInfo.processInfo.environment["PERSONA_MOCK_HUB"] else {
            throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)")
        }
        self.hub = hub
    }

    @MainActor private func launch() -> XCUIApplication {
        let app = XCUIApplication()
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        app.launchArguments = ["-pairURL", pair, "-ui.style", "glass", "-tab", "dev",
                               "-openSession", "studio/a1f3c2d4-0000-4000-8000-000000000003"]
        app.launchPersona()
        return app
    }

    @MainActor func testSlashOpensTheListAndATapFillsTheBox() {
        let app = launch()
        let field = composer(app)
        XCTAssertTrue(field.waitForExistence(timeout: 20), "no composer:\n\(app.debugDescription)")
        field.tap()
        clear(field) // drafts are kept across runs: a "/" after old text opens no list
        field.typeText("/")
        let menu = app.descendants(matching: .any)["slash-menu"].firstMatch
        XCTAssertTrue(menu.waitForExistence(timeout: 5), "no / list:\n\(app.debugDescription)")
        let compact = app.buttons["slash-menu./compact"]
        XCTAssertTrue(compact.exists)
        XCTAssertLessThanOrEqual(menu.frame.maxY, field.frame.minY + 1, "slash menu must stay above the editor")
        XCTAssertTrue(compact.isHittable, "slash menu item above the editor must be reachable")
        shot(app, "open")

        field.typeText("co") // filters: /compact and /context, not the quick messages
        let deadline = Date.now.addingTimeInterval(3)
        while app.buttons["slash-menu./继续"].exists, Date.now < deadline { usleep(200_000) }
        XCTAssertFalse(app.buttons["slash-menu./继续"].exists, "the list did not filter")
        XCTAssertTrue(app.buttons["slash-menu./context"].exists)

        field.typeText(XCUIKeyboardKey.delete.rawValue + XCUIKeyboardKey.delete.rawValue)
        let row = app.buttons["slash-menu./汇报"]
        XCTAssertTrue(row.waitForExistence(timeout: 5))
        row.tap()
        let picked = "简要汇报一下目前的进展、还剩什么"
        let until = Date.now.addingTimeInterval(5)
        while (field.value as? String) != picked, Date.now < until { usleep(200_000) }
        XCTAssertEqual(field.value as? String, picked, "the tap on /汇报 did not fill the box")
        XCTAssertFalse(menu.exists, "the list stayed open after a pick")
        shot(app, "picked")
        clear(field)
    }

    /// The mock's skills (MOCK_SKILL_CATALOG=1), or nil when it has none.
    @MainActor private func mockSkills() async throws -> [String]? {
        var request = URLRequest(url: try XCTUnwrap(URL(string: hub + "/api/v1/sessions/studio/a1f3c2d4-0000-4000-8000-000000000003/skills")))
        request.setValue("Bearer mock", forHTTPHeaderField: "Authorization")
        let (data, response) = try await URLSession.shared.data(for: request)
        guard (response as? HTTPURLResponse)?.statusCode == 200 else { return nil }
        let body = try JSONSerialization.jsonObject(with: data) as? [String: Any]
        return (body?["skills"] as? [[String: Any]] ?? []).compactMap { $0["name"] as? String }
    }

    /// An Agent's skills follow its commands once a word is typed (#6171), and a pick puts the skill over the box,
    /// typing nothing.
    @MainActor func testASkillFollowsTheCommandsAndAPickPutsItOverTheBox() async throws {
        guard try await mockSkills()?.contains("code-review") == true else {
            throw XCTSkip("this mock hub has no skills: start it with MOCK_SKILL_CATALOG=1")
        }
        let app = launch()
        let field = composer(app)
        XCTAssertTrue(field.waitForExistence(timeout: 20), "no composer:\n\(app.debugDescription)")
        field.tap()
        clear(field)
        field.typeText("/")
        XCTAssertTrue(app.buttons["slash-menu./compact"].waitForExistence(timeout: 5), "no / list:\n\(app.debugDescription)")
        // "/" alone: the Agent's own commands, no skills.
        XCTAssertFalse(app.buttons["slash-menu.skill.code-review"].exists, "an Agent's / alone listed its skills")
        field.typeText("co")
        let skill = app.buttons["slash-menu.skill.code-review"]
        XCTAssertTrue(skill.waitForExistence(timeout: 10), "no skill row:\n\(app.debugDescription)")
        XCTAssertGreaterThan(skill.frame.minY, app.buttons["slash-menu./context"].frame.minY, "the skill must follow the commands")
        shot(app, "skills")
        skill.tap()
        let quotes = app.descendants(matching: .any)["composer.quotes"].firstMatch
        XCTAssertTrue(quotes.waitForExistence(timeout: 5), "the skill did not go over the box:\n\(app.debugDescription)")
        let emptied = Date.now.addingTimeInterval(5)
        while let v = field.value as? String, !v.isEmpty, v != field.placeholderValue, Date.now < emptied { usleep(200_000) }
        let left = field.value as? String
        XCTAssertTrue(left == nil || left == "" || left == field.placeholderValue, "the /word stayed in the box: \(left ?? "")")
        XCTAssertFalse(app.descendants(matching: .any)["slash-menu"].firstMatch.exists, "the list stayed open after a pick")
        shot(app, "skill-picked")
        // Its ×: a picked skill stays with the draft across launches, and a taller box would move the next test's list.
        let remove = quotes.buttons.firstMatch
        XCTAssertTrue(remove.waitForExistence(timeout: 2), "no × on the picked skill:\n\(app.debugDescription)")
        remove.tap()
        XCTAssertTrue(quotes.waitForNonExistence(timeout: 5), "the × did not take the skill off:\n\(app.debugDescription)")
    }

    @MainActor func testACommandPickedStaysInTheBoxWithTheListClosed() {
        let app = launch()
        let field = composer(app)
        XCTAssertTrue(field.waitForExistence(timeout: 20), "no composer:\n\(app.debugDescription)")
        field.tap()
        clear(field)
        field.typeText("/con")
        let row = app.buttons["slash-menu./context"]
        XCTAssertTrue(row.waitForExistence(timeout: 5), "no / list:\n\(app.debugDescription)")
        row.tap()
        let until = Date.now.addingTimeInterval(5)
        while (field.value as? String) != "/context", Date.now < until { usleep(200_000) }
        XCTAssertEqual(field.value as? String, "/context")
        // "/context" is still a lone "/" word: the list must not open again for the draft it was picked into.
        XCTAssertFalse(app.descendants(matching: .any)["slash-menu"].firstMatch.exists, "the list opened again on the picked command")
        clear(field)
    }

    @MainActor func testTappingTranscriptOutsideSlashMenuDismissesCleanly() {
        let app = launch()
        let field = composer(app)
        XCTAssertTrue(field.waitForExistence(timeout: 20), "no composer:\n\(app.debugDescription)")
        field.tap()
        clear(field)
        field.typeText("/")
        let menu = app.descendants(matching: .any)["slash-menu"].firstMatch
        XCTAssertTrue(menu.waitForExistence(timeout: 5), "no / list:\n\(app.debugDescription)")
        XCTAssertTrue(app.buttons["slash-menu./compact"].isHittable)

        // Tap transcript area above the nonmodal menu: dismisses menu cleanly while preserving draft.
        app.coordinate(withNormalizedOffset: CGVector(dx: 0.5, dy: 0.2)).tap()
        XCTAssertTrue(menu.waitForNonExistence(timeout: 5), "tapping transcript did not dismiss slash menu")
        XCTAssertEqual(field.value as? String, "/", "dismissing slash menu must preserve draft text")
        clear(field)
    }

    @MainActor private func composer(_ app: XCUIApplication) -> XCUIElement {
        let shell = app.descendants(matching: .any)["shell-composer-field"].firstMatch
        if shell.waitForExistence(timeout: 10) { return shell }
        return app.textViews.firstMatch.exists ? app.textViews.firstMatch : app.textFields.firstMatch
    }

    /// Empties the draft: a tap at the field's end puts the caret there (a pick leaves it elsewhere), then deletes.
    @MainActor private func clear(_ field: XCUIElement) {
        field.coordinate(withNormalizedOffset: CGVector(dx: 0.97, dy: 0.5)).tap()
        guard let v = field.value as? String, !v.isEmpty, v != field.placeholderValue else { return }
        field.typeText(String(repeating: XCUIKeyboardKey.delete.rawValue, count: v.count + 2))
    }

    /// `TEST_RUNNER_PERSONA_SHOTS=<dir>` keeps a screenshot of each step.
    @MainActor private func shot(_ app: XCUIApplication, _ name: String) {
        guard let dir = ProcessInfo.processInfo.environment["PERSONA_SHOTS"] else { return }
        try? app.screenshot().pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent("slash-glass-\(name).png"))
    }
}
