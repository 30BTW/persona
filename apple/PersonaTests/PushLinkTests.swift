import Foundation
import SwiftUI
import Testing
@testable import Persona

/// The page a push opens (#19126, `PushLink`): an app path the hub allows becomes `persona://app<path>` for the modules;
/// one no module claims opens the app's own page; anything else, or no link at all (an older hub), opens what a tap
/// opened before.
struct PushLinkTests {
    @Test func anAppPathOpensAsTheAppsURL() {
        #expect(PushLink.url(["link": "/reviews/2026-W49"])?.absoluteString == "persona://app/reviews/2026-W49")
    }

    @Test func anythingElseIsLeftAlone() {
        for bad in ["https://example.com/x", "//example.com/x", "/reviews/../settings", "/reviews?id=1", "reviews/1", "/",
                    "/" + String(repeating: "a", count: 200), "/写"] {
            #expect(PushLink.url(["link": bad]) == nil, "\(bad)")
        }
        #expect(PushLink.url([:]) == nil)
        #expect(PushLink.url(["link": 7]) == nil)
    }

    /// The links the hub's reminders carry: an extension that asks for more access (`extension_autoupgrade.go`), and
    /// Health to claim (`ClaimNoticeLink`), in its present and its older form (#44786).
    @Test @MainActor func aLinkNoModuleClaimsOpensTheAppsOwnPage() throws {
        let model = try pairedModel()
        let health: [SettingsPage] = [.integrations, .marketExtension(market: "4d009a497c", id: "health")]
        for (path, pages) in [("/settings/integrations", [SettingsPage.integrations]),
                              ("/settings/integrations/-market/4d009a497c/health", health),
                              ("/settings/extensions/-market/4d009a497c/health", health)] {
            model.settingsPath = NavigationPath()
            model.selectedTab = .chats
            #expect(model.openPushLink(try #require(PushLink.url(["link": path])), modules: { _ in false }), "\(path)")
            #expect(model.settingsPath == NavigationPath(pages), "\(path)")
            #expect(model.selectedTab == .settings, "\(path)")
        }
        #expect(model.openPushLink(try #require(PushLink.url(["link": "/machines/box1"])), modules: { _ in false }))
        #expect(model.linkSheet == .machine(MachineRef(group: try #require(model.hub?.group), id: "box1")))
    }

    @Test @MainActor func aModuleComesFirstAndAnUnknownPageOpensNothing() throws {
        let model = try pairedModel()
        var offered: [String] = []
        #expect(model.openPushLink(try #require(PushLink.url(["link": "/settings/integrations"])), modules: { offered.append($0.absoluteString); return true }))
        #expect(offered == ["persona://app/settings/integrations"])
        #expect(!model.openPushLink(try #require(PushLink.url(["link": "/meetings"])), modules: { _ in false }))
        #expect(model.settingsPath.isEmpty && model.linkSheet == nil)
    }

    @MainActor private func pairedModel() throws -> AppModel {
        let hub = FakeHub()
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "push-link-" + UUID().uuidString))
        model.linkHooksForTests = (transport: try #require(hub.client.transport), socket: { SyncSocket() })
        model.connectOnly(ServerConfig(url: hub.url, token: "sample"))
        return model
    }
}
