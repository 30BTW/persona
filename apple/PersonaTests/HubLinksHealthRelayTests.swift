import Foundation
import Testing
@testable import Persona

@MainActor
struct HubLinksHealthRelayTests {
    @Test func repeatedStopWithoutASessionStillRevokesTheLastRoute() async {
        let suite = "persona.relay.stop.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        let config = ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t")
        let pins = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: defaults, suffix: "relay-stop"))
        let link = HubLink(group: "relay-stop", config: config, pins: pins)
        defer { link.live.disconnect() }

        let route = DeviceRelayRoute(accountID: "account-stop", hubID: "hub-stop",
                                     deviceID: "paired-device")
        let key = DeviceRelayConsentKey(route: route, managerID: "manager-a",
                                        installationID: relayTestInstallation, generation: 42,
                                        channel: DeviceRelayWire.channel)
        let consent = DeviceRelayConsent.shared
        await consent.revokeRoute(route)
        await consent.approve(key)

        link.healthRelayRoute = route
        link.stopHealthRelay(notifyHub: false, forgetConsent: false)
        #expect(link.activeHealthRelayRoute == nil)
        #expect(await consent.grants(for: route).count == 1)

        // The first stop removed the session and its active route; the later sign-out must still know which
        // route's approvals to revoke.
        link.stopHealthRelay(notifyHub: false, forgetConsent: true)
        var grants = await consent.grants(for: route)
        let deadline = Date().addingTimeInterval(5)
        while !grants.isEmpty && Date() < deadline {
            await Task.yield()
            grants = await consent.grants(for: route)
        }
        #expect(grants.isEmpty)
        await consent.revokeRoute(route)
    }
}
