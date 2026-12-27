import XCTest

/// Settings › General & Features › Health › Choose Medications to Share (#70), against scripts/mock/mock_hub.py started with
/// MOCK_HUB_MODULES=module.health. TEST_RUNNER_PERSONA_SHOTS=<dir> saves screenshots; TEST_RUNNER_PERSONA_UI_LANGUAGE=en|ja
/// runs it in that language.
final class MedicationSharingUITests: XCTestCase {
    private var env: [String: String] { ProcessInfo.processInfo.environment }
    private let buttonID = "settings.health.medications"

    /// 「你已更改“Persona”的图标」 (the icon follows Light & Dark) is SpringBoard's and covers the page.
    @MainActor private func dismissSystemAlerts(wait: TimeInterval) {
        let springboard = XCUIApplication(bundleIdentifier: "com.apple.springboard")
        var deadline = Date.now.addingTimeInterval(wait)
        while Date.now < deadline {
            let alert = springboard.alerts.firstMatch
            if alert.waitForExistence(timeout: 0.5) {
                for label in ["好", "OK", "允许", "Allow"] where alert.buttons[label].exists { alert.buttons[label].tap(); break }
                deadline = Date.now.addingTimeInterval(1.5) // another may follow
            }
        }
    }

    /// Opens the Health page. `asked` stands in for the Health permission the Apple Health switch asks for, `on` is the switch.
    @MainActor private func open(asked: Bool = true, on: Bool = true, scheme: String = "light", textSize: String? = nil) throws -> XCUIApplication {
        guard let hub = env["PERSONA_MOCK_HUB"] else { throw XCTSkip("needs scripts/mock/mock_hub.py (PERSONA_MOCK_HUB)") }
        let pair = "persona://pair?url=" + hub.addingPercentEncoding(withAllowedCharacters: .alphanumerics)! + "&token=mock"
        let app = XCUIApplication()
        app.launchArguments = ["-pairURL", pair, "-tab", "settings", "-dev.openChat", "", "-openWorkoutReports", "YES", "-ui.scheme", scheme,
                               "-phoneAuth.health.asked", asked ? "YES" : "NO",
                               "-phoneSource.health", on ? "<true/>" : "<false/>"] // read as a Bool object, which the string "NO" is not
        if let textSize { app.launchArguments += ["-UIPreferredContentSizeCategoryName", textSize] }
        if let language = env["PERSONA_UI_LANGUAGE"] { app.launchArguments += ["-AppleLanguages", "(\(language))"] }
        app.launchPinned()
        dismissSystemAlerts(wait: 4)
        // The stand-in says Health was asked for, but iOS was never asked: the first launch may bring up its Health sheet,
        // which covers the page until it is answered.
        let refuse = app.buttons["UIA.Health.DoNotAllow.Button"].firstMatch
        if asked, refuse.waitForExistence(timeout: 10) {
            Thread.sleep(forTimeInterval: 3) // the sheet redraws its rows while it slides in
            for _ in 0..<12 where !refuse.isHittable { app.tables.firstMatch.swipeUp() } // below the list of types
            refuse.tap()
            let later = app.alerts.buttons.firstMatch // "You can turn on health data categories later in the Health app."
            if later.waitForExistence(timeout: 5) { later.tap() }
            XCTAssertTrue(refuse.waitForNonExistence(timeout: 10), "iOS's Health sheet did not close")
        }
        XCTAssertTrue(app.switches["health-offline-cache-toggle"].waitForExistence(timeout: 20) || !isPhone, "no Health page:\n\(app.debugDescription)")
        return app
    }

    private var isPhone: Bool { MainActor.assumeIsolated { UIDevice.current.userInterfaceIdiom == .phone } }

    @MainActor private func shot(_ app: XCUIApplication, _ name: String) {
        dismissSystemAlerts(wait: 1)
        let png = app.screenshot()
        let name = "\(name)-\(env["PERSONA_UI_LANGUAGE"] ?? "zh-Hans")"
        let attachment = XCTAttachment(screenshot: png)
        attachment.name = name
        attachment.lifetime = .keepAlways
        add(attachment)
        if let dir = env["PERSONA_SHOTS"] {
            try? png.pngRepresentation.write(to: URL(fileURLWithPath: dir).appendingPathComponent(name + ".png"))
        }
    }

    /// With Apple Health on, an iPhone shows the button, in light, dark and with the system at its largest text size (the
    /// interface itself stops at xxxLarge, docs/design/DESIGN_SYSTEM.md "Dynamic Type").
    @MainActor func testTheButtonShowsOnAnIPhoneWithAppleHealthOn() throws {
        try XCTSkipUnless(isPhone, "an iPad has no button: testAnIPadHasNoButton")
        for (name, scheme, size) in [("on-light", "light", nil), ("on-dark", "dark", nil),
                                     ("on-largest-text", "light", "UICTContentSizeCategoryAccessibilityXXXL")] as [(String, String, String?)] {
            let app = try open(scheme: scheme, textSize: size)
            let button = app.buttons[buttonID].firstMatch
            let screen = app.windows.firstMatch.frame
            for _ in 0..<8 where !(button.exists && button.isHittable && screen.contains(button.frame)) { app.swipeUp(velocity: .slow) }
            XCTAssertTrue(button.exists && button.isHittable, "\(name): the button cannot be reached:\n\(app.debugDescription)")
            XCTAssertGreaterThanOrEqual(button.frame.height, 44, name)
            XCTAssertTrue(screen.contains(button.frame), "\(name): the button runs off the screen")
            shot(app, name)
            app.terminate()
        }
    }

    /// Without the Health permission, or with the Apple Health switch off, the page has no button: the tool is not offered either.
    @MainActor func testNoButtonWhileAppleHealthIsOff() throws {
        for (name, asked, on) in [("off-not-asked", false, true), ("off-switch", true, false)] {
            let app = try open(asked: asked, on: on)
            for _ in 0..<3 { app.swipeUp(velocity: .slow) }
            XCTAssertFalse(app.buttons[buttonID].exists, "\(name): Apple Health is off, yet the button shows")
            for _ in 0..<3 { app.swipeDown(velocity: .slow) }
            shot(app, name)
            app.terminate()
        }
    }

    /// The hub never sends a Health call to an iPad, so there is nothing to share from one.
    @MainActor func testAnIPadHasNoButton() throws {
        try XCTSkipIf(isPhone, "for an iPad")
        let app = try open()
        let reports = app.switches.matching(NSPredicate(format: "label IN %@", ["运动后自动生成报告", "Automatic workout reports"])).firstMatch
        XCTAssertTrue(reports.waitForExistence(timeout: 20), "no Health page:\n\(app.debugDescription)")
        XCTAssertFalse(app.buttons[buttonID].exists, "the medications button shows on an iPad")
        shot(app, "ipad")
    }
}
