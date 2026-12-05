import Foundation
import SwiftUI
import XCTest
@testable import Persona
import PersonaWire

@MainActor final class ExtensionComposeHandoffTests: XCTestCase {
    private let text = "Plan the next step."
    private let pagePath = "/api/v1/plugins/example/-/ui/dashboard"
    private let roster = #"{"default":"assistant","managers":[{"id":"assistant","name":"Default","online":true,"default":true},{"id":"work","name":"Work","online":true}]}"#

    func testComposeIsAllowedOnAnyExtensionPageIncludingTheLegacyScheme() throws {
        for scheme in ["persona", LegacyNames.urlScheme] {
            let url = try XCTUnwrap(URL(string: "\(scheme)://compose?prompt=plan&text=Plan+the+next+step."))
            XCTAssertTrue(ExtensionViewModel.opens(url, item: nil, owner: "example"))
            XCTAssertTrue(ExtensionViewModel.opens(url, item: "item-1", owner: "another-extension"))
            XCTAssertFalse(ExtensionViewModel.opens(url, item: nil))
        }
    }

    func testActionHandoffClosesExtensionAndSettingsAndUpdatesOwnersMainDraftWithoutSending() async throws {
        let hub = FakeHub()
        let link = "\(LegacyNames.urlScheme)://compose?text=Plan+the+next+step.&prompt=plan"
        hub.on("POST", pagePath) { request in
            XCTAssertEqual(request.query["manager"], "work")
            return Data(#"{"open_url":"\#(link)"}"#.utf8)
        }
        hub.on("GET", "/api/v1/assistant") { request in
            XCTAssertEqual(request.headers[APIClient.managerHeader], "work")
            return Data(#"{"machine_id":"new-node","launcher":"codex","cwd":"/work","main":"work-main","main_machine_id":"main-node","conversations":[]}"#.utf8)
        }
        let app = try makeApp(hub)
        let defaultKey = SessionKey(group: "", machineID: "main-node", sessionID: "default-main")
        let workKey = SessionKey(group: "", machineID: "main-node", sessionID: "work-main")
        app.drafts[defaultKey] = "Default draft"
        app.drafts[workKey] = "Old work draft"
        app.assistantCurrent = defaultKey
        app.shellSettings = true
        app.extensionOpen = ExtensionSystemOpen(link: .init(owner: "example", ui: "dashboard", group: ""))

        let page = ExtensionViewModel(plugin: "example", ui: "dashboard", deps: .init(api: { hub.client }), manager: "work")
        let outcome = await page.perform(ExtensionAction(id: "compose"))
        XCTAssertEqual(outcome.url?.absoluteString, link)
        XCTAssertEqual(outcome.settingsOwner, .page("work"))
        var shownLink: LinkTarget?
        let binding = Binding(get: { shownLink }, set: { shownLink = $0 })
        ExtensionOutcome.show(outcome, app: app, link: binding)
        for _ in 0..<100 where app.assistantReveal == 0 { try await Task.sleep(for: .milliseconds(10)) }

        XCTAssertNil(shownLink)
        XCTAssertNil(app.extensionOpen)
        XCTAssertFalse(app.shellSettings)
        XCTAssertEqual(app.selectedTab, .assistant)
        XCTAssertEqual(app.assistantCurrent, workKey)
        XCTAssertNil(app.assistantManagerID)
        XCTAssertEqual(app.assistantItemManagers[workKey], "work")
        XCTAssertEqual(app.drafts[workKey], text)
        XCTAssertEqual(app.drafts[defaultKey], "Default draft")
        XCTAssertEqual(hub.sent("GET", "/api/v1/assistant").count, 1)
        XCTAssertEqual(hub.requests.filter { $0.method == "POST" }.map(\.path), [pagePath])
    }

    func testOwnerWithNoMainGetsSeparateStarterDraftWithoutCreatingOrSending() async throws {
        let hub = FakeHub()
        let zone = TimeZone.current.identifier
        hub.on("GET", "/api/v1/assistant") { request in
            let main = request.headers[APIClient.managerHeader] == "work" ? "" : #", "main":"default-main""#
            return Data(#"{"machine_id":"node","launcher":"codex","cwd":"/work","timezone":"\#(zone)","conversations":[]\#(main)}"#.utf8)
        }
        let app = try makeApp(hub)
        let defaultKey = SessionKey(group: "", machineID: "node", sessionID: "default-main")
        app.assistantCurrent = defaultKey
        app.starterDraft("").text = "Default starter"
        app.shellSettings = true
        app.extensionOpen = ExtensionSystemOpen(link: .init(owner: "example", ui: "dashboard", group: ""))
        let router = Router()
        app.tabRouter = router

        await app.openExtensionCompose(text, manager: "work", group: "")

        XCTAssertNil(app.extensionOpen)
        XCTAssertFalse(app.shellSettings)
        XCTAssertEqual(app.selectedTab, .assistant)
        XCTAssertEqual(router.shown, [.newConversation])
        XCTAssertNil(app.assistantCurrent)
        XCTAssertEqual(app.assistantManagerID, "work")
        XCTAssertEqual(app.starterDraft("").text, text)
        XCTAssertNil(app.drafts[defaultKey])
        XCTAssertEqual(hub.sent("GET", "/api/v1/assistant").first?.headers[APIClient.managerHeader], "work")
        XCTAssertTrue(hub.requests.filter { $0.method == "POST" }.isEmpty)

        app.assistantPicks[""] = nil
        XCTAssertEqual(app.starterDraft("").text, "Default starter")
        app.assistantPicks[""] = "work"
        XCTAssertEqual(app.starterDraft("").text, text)
    }

    func testDefaultPageDoesNotUseTheCurrentlySelectedManagersMain() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant") { request in
            XCTAssertNil(request.headers[APIClient.managerHeader])
            return Data(#"{"machine_id":"node","launcher":"codex","cwd":"/work","main":"default-main","conversations":[]}"#.utf8)
        }
        let app = try makeApp(hub)
        app.assistantPicks[""] = "work"

        for owner: String? in [nil, ""] {
            await app.openExtensionCompose(text, manager: owner, group: "")
        }

        let key = SessionKey(group: "", machineID: "node", sessionID: "default-main")
        XCTAssertEqual(app.assistantManagerID, "work")
        XCTAssertEqual(app.assistantCurrent, key)
        XCTAssertEqual(app.assistantItemManagers[key], "assistant")
        XCTAssertEqual(app.drafts[key], text)
        XCTAssertEqual(hub.requests.map(\.method), ["GET", "GET"])
    }

    func testDefaultStreamOwnerCanOpenTheStarterBeforeTheRosterIsLoaded() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/managers", json: roster)
        hub.on("GET", "/api/v1/assistant",
               json: #"{"machine_id":"node","launcher":"codex","cwd":"/work","conversations":[]}"#)
        let app = try makeApp(hub)
        app.managerRosters[""] = nil
        app.shellSettings = true

        await app.openExtensionCompose(text, manager: "assistant", group: "")

        XCTAssertNil(app.assistantManagerID)
        XCTAssertNil(app.assistantCurrent)
        XCTAssertFalse(app.shellSettings)
        XCTAssertEqual(app.starterDraft("").text, text)
        XCTAssertEqual(hub.sent("GET", "/api/v1/managers").count, 1)
        XCTAssertTrue(hub.requests.allSatisfy { $0.method == "GET" })
    }

    func testMalformedWireLinkCannotBecomeValidThroughURLRepair() async {
        let hub = FakeHub()
        hub.on("POST", pagePath, json: #"{"open_url":"persona://compose?prompt=plan&text=bad%escape"}"#)
        let page = ExtensionViewModel(plugin: "example", ui: "dashboard", deps: .init(api: { hub.client }))

        let outcome = await page.perform(ExtensionAction(id: "compose"))

        XCTAssertNil(outcome.url)
        XCTAssertNil(outcome.error)
    }

    private func makeApp(_ hub: FakeHub) throws -> AppModel {
        let folder = FileManager.default.temporaryDirectory.appending(path: "extension-compose-" + UUID().uuidString)
        let savedCurrent = UserDefaults.standard.string(forKey: "assistant.current")
        addTeardownBlock {
            UserDefaults.standard.set(savedCurrent, forKey: "assistant.current")
            try? FileManager.default.removeItem(at: folder)
        }
        let app = AppModel(stateFolder: folder)
        app.linkHooksForTests = (transport: try XCTUnwrap(hub.client.transport), socket: { SyncSocket() })
        app.connectOnly(.demo)
        app.managerRosters[""] = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(roster.utf8)))
        let draftKeys = ["default-main", "work-main"].flatMap { id in
            ["node", "main-node"].map { SessionKey(group: "", machineID: $0, sessionID: id) }
        }
        for key in draftKeys { app.drafts[key] = nil }
        return app
    }

    private final class Router: TabRouter {
        var shown: [ShellPage] = []
        func route(_ tab: AppTab, in model: AppModel) {}
        func show(_ page: ShellPage) { shown.append(page) }
    }
}
