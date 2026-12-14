import XCTest

/// A real WebKit click must reach the native destructive alert. An approved
/// action returns to its own page and switching views discards that browser.
final class WebBundlePageTests: XCTestCase {
    @MainActor func testConsentActionAndStandardView() {
        continueAfterFailure = false
        let app = XCUIApplication()
        app.launchArguments = ["-webBundleSample", "consent"]
        app.launchPinned()
        let allow = app.buttons["web-bundle-allow"]
        XCTAssertTrue(allow.waitForExistence(timeout: 15), app.debugDescription)
        XCTAssertFalse(app.webViews.firstMatch.exists)
        allow.tap()
        let remove = app.webViews.buttons["Remove"]
        XCTAssertTrue(remove.waitForExistence(timeout: 10), app.debugDescription)
        remove.tap()
        let confirm = app.alerts.buttons.matching(identifier: "web-bundle-confirm").firstMatch
        XCTAssertTrue(confirm.waitForExistence(timeout: 5), app.debugDescription)
        let alert = XCTAttachment(screenshot: app.screenshot())
        alert.name = "Native destructive confirmation"
        alert.lifetime = .keepAlways
        add(alert)
        app.alerts.buttons.matching(identifier: "web-bundle-cancel").firstMatch.tap()
        XCTAssertTrue(app.alerts.firstMatch.waitForNonExistence(timeout: 5))
        XCTAssertTrue(remove.exists)
        remove.tap()
        XCTAssertTrue(confirm.waitForExistence(timeout: 5))
        confirm.tap()
        XCTAssertTrue(app.webViews.buttons["Removed"].waitForExistence(timeout: 5), app.debugDescription)
        app.buttons["web-bundle-standard"].tap()
        XCTAssertTrue(app.staticTexts["Notes from the coast"].waitForExistence(timeout: 5), app.debugDescription)
        XCTAssertFalse(app.webViews.firstMatch.exists)
        let standard = XCTAttachment(screenshot: app.screenshot())
        standard.name = "Standard view"
        standard.lifetime = .keepAlways
        add(standard)
    }
}
