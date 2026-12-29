import Foundation
import Testing
@testable import Persona
import PersonaWire
import PersonaExtensionWire

/// Extension routes and response keys are the only supported generation (#1844, #1859); the hello capability still gates
/// extension UI features.
@MainActor
struct ExtensionRenameTests {
    private func newHub(_ hub: FakeHub) -> APIClient {
        var c = hub.client
        c.extensionsAPI = true
        return c
    }

    @Test func pathsUseExtensionsRegardlessOfCachedCapability() {
        let hub = FakeHub()
        #expect(hub.client.extensionPath("") == "/api/v1/extensions")
        #expect(hub.client.extensionPath("/-/markets") == "/api/v1/extensions/-/markets")
        #expect(newHub(hub).extensionPath("") == "/api/v1/extensions")
        #expect(newHub(hub).extensionPath("/p/-/ui/u") == "/api/v1/extensions/p/-/ui/u")
    }

    /// Before this launch's hello, the cached `extensions` capability keeps extension UI state stable.
    @Test func theLastHelloDecidesTheUICapabilityUntilTheNextOne() {
        let group = "test-ext-" + UUID().uuidString
        defer { UserDefaults.standard.removeObject(forKey: "hubExtensionsAPI." + group) }
        let config = ServerConfig(url: URL(string: "https://fake.invalid")!, token: "t")
        func link() -> HubLink {
            HubLink(group: group, config: config, pins: PinsStore(deps: .init(api: { nil }, report: { _ in }, suffix: group)))
        }
        let first = link()
        #expect(!first.api.extensionsAPI, "no hello yet: use the last known capability")
        first.received(HubHello(features: ["plugins", "extensions"]))
        #expect(first.api.extensionsAPI)
        let next = link()
        #expect(next.api.extensionsAPI, "the next launch, before its hello")
        next.received(HubHello(features: ["plugins"]))
        #expect(!next.api.extensionsAPI && !link().api.extensionsAPI, "a hub rolled back")
    }

    @Test func aNewHubsListAndDetail() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions", json: #"{"extensions":[{"id":"voice","name":"语音","kind":"voice","status":"running"}],"can_install":true,"markets":true}"#)
        hub.on("GET", "/api/v1/extensions/voice/-/", json: #"""
        {"id":"voice","name":"语音","kind":"voice","status":"running","enabled":true,
         "ui":[{"extension":"voice","extension_name":"语音","id":"stats","title":"统计","placement":"plugin_page"}]}
        """#)
        let c = newHub(hub)
        let page = ExtensionsModel(deps: .init(api: { c }))
        await page.load()
        #expect(page.error == nil && page.plugins?.map(\.id) == ["voice"])
        let d = try await c.plugin("voice")
        #expect(d.ui.map(\.owner) == ["voice"] && d.ui.first?.ownerName == "语音")
        #expect(hub.sent("GET", "/api/v1/extensions").count == 1)
    }

    @Test func uiPlacesUseExtensionKeys() throws {
        let place = try JSON.decoder.decode(ExtensionUIPlace.self, from: Data(
            #"{"extension":"gw","extension_name":"网关","id":"usage","title":"用量","placement":"nav_page","badge":{"text":"3"}}"#.utf8))
        #expect(place.owner == "gw" && place.ownerName == "网关" && place.badge == ExtensionBadge(text: "3"))
    }

    @Test func marketsAndCatalogUseExtensionKeys() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions/-/catalog", json: #"""
        {"markets":[{"id":"m1","spec":"github:example/extensions","name":"Example","has_token":false,"extensions":4}],
         "extensions":[{"market":"m1","id":"example-calendar","name":"Example 日历","version":"1.0.0"}]}
        """#)
        hub.on("POST", "/api/v1/extensions/-/catalog/preview") { req in
            let body = try JSONSerialization.jsonObject(with: req.body ?? Data()) as? [String: String]
            #expect(body == ["market": "m1", "extension": "example-calendar"], "the new hub's request body")
            return Data(#"{"preview_id":"pv","manifest":{"id":"example-calendar"},"permissions":[],"permissions_digest":"d"}"#.utf8)
        }
        let c = newHub(hub)
        let catalog = try await c.pluginCatalog()
        #expect(catalog.markets.first?.plugins == 4 && catalog.plugins.map(\.pluginID) == ["example-calendar"])
        _ = try await c.previewCatalogExtension(market: "m1", plugin: "example-calendar")
    }

    @Test func featuresUnderEitherName() {
        #expect(Set(["extension_ui_slots"]).hasExtensionFeature("ui_slots"))
        #expect(Set(["plugin_ui_slots"]).hasExtensionFeature("ui_slots"))
        #expect(Set(["plugin_manager"]).hasExtensionFeature("manager"))
        #expect(!Set(["extensions"]).hasExtensionFeature("manager"))
    }

    @Test func aChannelsSettingsLink() {
        #expect(ChannelText.page("settings/extensions/wechat") == .plugin("wechat"))
        #expect(ChannelText.page("settings/plugins/wechat") == .plugin("wechat"))
        #expect(ChannelText.page("settings/extensions/a/b") == nil)
    }
}
