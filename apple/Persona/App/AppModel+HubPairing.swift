import Foundation
import PersonaKit
import PersonaWire
import SwiftUI
import UIKit
import UserNotifications

extension AppModel {
    /// Saves the registry, unless it could not be read: writing then would replace the real one (or delete it, empty).
    func saveRegistry(_ r: HubRegistry) {
        hubPairing.saveRegistry(r, syncExtensionSurfaces: { self.syncExtensionSurfaces() })
    }

    /// The keychain could not be read at launch: try again (the app came to the front, the phone was unlocked), and
    /// once it reads, start as a launch with it would have.
    func retryRegistry() {
        hubPairing.retryRegistry(in: self)
    }

    /// What `StreamingText` asks for, prepared off the main thread as events arrive.
    nonisolated static func prepare(_ event: ServerEvent) {
        HubPairingCoordinator.prepare(event)
    }

    /// Remember both an explicit pick and the fallback when a group's last pairing is removed. A later launch may
    /// need that choice before protected pairing data is readable.
    func rememberHubGroup(_ group: String) {
        hubPairing.rememberHubGroup(group)
    }

    /// One link per group of the registry, keeping the ones that are already there (their sockets stay open).
    func buildLinks() {
        hubPairing.buildLinks(in: self)
    }

    #if DEBUG
    func traceLink(_ group: String?, line: String? = nil) {
        hubPairing.traceLink(group, line: line, in: self)
    }
    #endif

    func makeLink(_ group: String, _ config: ServerConfig) -> HubLink {
        hubPairing.makeLink(group, config, in: self)
    }

    #if DEBUG
    func adopt(_ configs: [ServerConfig]) {
        hubPairing.adopt(configs, in: self)
    }
    #endif

    func start() {
        hubPairing.start(in: self)
    }

    func pairingClient(for config: ServerConfig, sameOriginOnly: Bool = false) -> APIClient {
        hubPairing.pairingClient(for: config, sameOriginOnly: sameOriginOnly)
    }

    func pair(_ new: ServerConfig, ssh: SSHRoute? = nil, deviceID: String? = nil) async throws {
        try await hubPairing.pair(new, ssh: ssh, deviceID: deviceID, in: self)
    }

    func pair(_ link: PairingLink, ssh: SSHRoute? = nil, deviceID: String? = nil) async throws {
        try await hubPairing.pair(link, ssh: ssh, deviceID: deviceID, in: self)
    }

    func pairLegacy(_ new: ServerConfig, ssh: SSHRoute? = nil, deviceID: String? = nil) async throws {
        try await hubPairing.pairLegacy(new, ssh: ssh, deviceID: deviceID, in: self)
    }

    func pairAcrossAddresses(_ link: PairingLink, ssh: SSHRoute?, deviceID: String?) async throws {
        try await hubPairing.pairAcrossAddresses(link, ssh: ssh, deviceID: deviceID, in: self)
    }

    func enterDemo() {
        hubPairing.enterDemo(in: self)
    }

    #if DEBUG
    func connectOnly(_ config: ServerConfig) {
        hubPairing.connectOnly(config, in: self)
    }
    #endif

    func leaveDemo() {
        hubPairing.leaveDemo(in: self)
    }

    func forgetDemoChats() {
        hubPairing.forgetDemoChats(in: self)
    }

    func unpair() {
        hubPairing.unpair(in: self)
    }

    func applyMachine(_ machine: Machine) {
        hubPairing.applyMachine(machine, in: self)
    }

    func relabelMachines() {
        hubPairing.relabelMachines(in: self)
    }

    func replaceMachines(_ group: String, _ list: [Machine]) {
        hubPairing.replaceMachines(group, list, in: self)
    }

    func stopLoop(_ key: SessionKey) {
        hubPairing.stopLoop(key, in: self)
    }

    func refresh() async {
        await hubPairing.refresh(in: self)
    }

    func loadFleets() async {
        await hubPairing.loadFleets(in: self)
    }

    func hydrateSessionListAfterHello(_ link: HubLink) {
        hubPairing.hydrateSessionListAfterHello(link, in: self)
    }

    func refresh(_ link: HubLink, afterCurrent: Bool = false) async {
        await hubPairing.refresh(link, afterCurrent: afterCurrent, in: self)
    }

    func readSnapshot(_ link: HubLink) async {
        await hubPairing.readSnapshot(link, in: self)
    }
}
