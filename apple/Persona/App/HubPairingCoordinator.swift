import Foundation
import Observation
import PersonaAppCore
import PersonaKit
import PersonaWire
import SwiftUI
import UIKit
import UserNotifications

// MARK: - AppModel & HubPairing PrefKey definitions

nonisolated extension PrefKey where Value == String? {
    static let appTab = PrefKey<String?>("app.tab")
    static let assistantCurrent = PrefKey<String?>("assistant.current")
    static let devOpenChat = PrefKey<String?>("dev.openChat")
    static let hubGroup = PrefKey<String?>("hub.group")
}

extension PrefKey where Value == Bool {
    static let agentHighlightsSelected = PrefKey<Bool>(AgentHighlightsTab.storedSelectionKey, default: false)
}

nonisolated extension PrefKey where Value == [String] {
    static let hubNoticeDismissed = PrefKey<[String]>("hubNotice.dismissed", default: [])
}

nonisolated extension PrefKey where Value == [String: Bool] {
    static let manualReadByGroup = PrefKey<[String: Bool]>(
        AppModel.manualReadKey,
        default: [:],
        read: { $0.dictionary(forKey: AppModel.manualReadKey) as? [String: Bool] ?? [:] },
        write: { $0.set($1, forKey: AppModel.manualReadKey) }
    )
}

/// Hub registry, multi-hub link lifecycle, pairing, demo mode, unpair, machine-list updates, and fleet/snapshot
/// refresh coordination extracted from `AppModel`.
@MainActor @Observable
final class HubPairingCoordinator {
    /// Every hub paired and the groups they form (HubStore, docs/protocol/multi-hub.md). Changed only through the group
    /// functions (HubLinks.swift), which save it (`saveRegistry`).
    var registry: HubRegistry
    /// The group hub-level pages show (`selectHub`); the first group when it is not one of them.
    var hubGroup: String {
        didSet { hubGroupNow = hubGroup }
    }
    /// Unobserved mirror of `hubGroup` for `AppModel.protectedSessionKeys()` (P5).
    @ObservationIgnored private(set) var hubGroupNow: String
    /// What a Settings disconnect is signing this device out of (HubSignOut.swift); nil when none runs.
    var hubSignOut: HubSignOutScope?
    /// One per group, in the registry's order; the demo's alone in Demo Mode.
    var links: [HubLink] = [] {
        didSet {
            linksNow = links
            onLinksDidChange?(oldValue, links)
        }
    }
    /// Unobserved mirror of `links` for `AppModel.protectedSessionKeys()` (P5).
    @ObservationIgnored private(set) var linksNow: [HubLink] = []

    /// Active hub group resolved without `@Observable` tracking (`hub?.group ?? ""`).
    var hubGroupForActiveLinkNow: String {
        linksNow.first(where: { $0.group == hubGroupNow })?.group ?? linksNow.first?.group ?? ""
    }
    /// The machine whose engine the pairing asks for (a newly paired group's hub machine).
    var pairingEngineMachine: MachineRef?

    /// The keychain could not be read at launch (before the first unlock after boot): `registry` is empty because it is
    /// unknown, not because nothing is paired. Nothing is written until it reads (`retryRegistry`).
    @ObservationIgnored var registryUnreadable = false
    @ObservationIgnored let readHubRegistry: () -> HubStore.Loaded
    @ObservationIgnored let hubSelectionDefaults: UserDefaults
    /// The credentials upgrade in flight (upgradeCredentials).
    @ObservationIgnored var credentialsUpgrade: Task<Void, Never>?
    /// Pairing tokens this launch traded for the device's own, to that token (DeviceCredentialTrade): a socket or a
    /// pairing link still on one goes on with the device's.
    @ObservationIgnored var tradedTokens: [String: String] = [:]
    /// A background wake can connect a socket without starting foreground route rechecks.
    @ObservationIgnored var routesInForeground = false
    /// When `suspendLinks()` ran and what network path generation was active, so short same-path foreground
    /// switches preserve `routeBackoff` instead of re-probing unreachable LAN candidates immediately.
    @ObservationIgnored var linksSuspendedAt: ContinuousClock.Instant?
    @ObservationIgnored var linksSuspendedPathGeneration: Int?
    /// Active background wake leases (silent push, HealthKit workout wake); suspending links while
    /// another lease is held would cut short an in-flight background tool call.
    @ObservationIgnored var backgroundWakeLeases: Set<UUID> = []

    /// Wired by `AppModel` to react to link list mutations (question read pairings & herdr tab-name groups).
    @ObservationIgnored var onLinksDidChange: ((_ oldValue: [HubLink], _ newValue: [HubLink]) -> Void)?

    #if DEBUG
    /// Unit tests: the socket and the requests of every link made from now on (`makeLink`) go to these, not to Demo
    /// Mode's hub, which is one for the whole process: several models side by side, each a device of its own (the
    /// shared sync scenarios with two devices, `SyncDevice`).
    @ObservationIgnored var linkHooksForTests: (transport: APIClient.Transport, socket: () -> LocalSocket)?
    /// Unit tests: every group's link counts as up (true) or down (false) without a socket (`isLive`, the outbox's sends).
    @ObservationIgnored var linksUpForTests: Bool?
    /// Unit tests: overrides for `pair(_ link:)` (health inspect, REST client, hello verification, registry persistence, #19592).
    @ObservationIgnored var pairingInspectForTests: HubRoute.Inspect?
    @ObservationIgnored var pairingClientForTests: ((ServerConfig) -> APIClient)?
    @ObservationIgnored var pairingHelloForTests: (@Sendable (ServerConfig) async throws -> HubHello)?
    @ObservationIgnored var saveRegistryForTests: ((HubRegistry) -> Void)?
    #endif

    init(
        registry: HubRegistry = HubRegistry(),
        hubGroup: String = "",
        registryUnreadable: Bool = false,
        readHubRegistry: @escaping () -> HubStore.Loaded = { HubStore.read() },
        hubSelectionDefaults: UserDefaults = .standard
    ) {
        self.registry = registry
        self.hubGroup = hubGroup
        self.hubGroupNow = hubGroup
        self.registryUnreadable = registryUnreadable
        self.readHubRegistry = readHubRegistry
        self.hubSelectionDefaults = hubSelectionDefaults
    }

    var isPaired: Bool { !links.isEmpty }
    var isDemo: Bool { links.first?.isDemo == true }

    /// Saves the registry, unless it could not be read: writing then would replace the real one (or delete it, empty).
    func saveRegistry(_ r: HubRegistry, syncExtensionSurfaces: () -> Void) {
        #if DEBUG
        if let save = saveRegistryForTests {
            save(r)
            return
        }
        #endif
        HubStore.save(r, known: !registryUnreadable)
        syncExtensionSurfaces()
    }

    /// The keychain could not be read at launch: try again (the app came to the front, the phone was unlocked), and
    /// once it reads, start as a launch with it would have.
    func retryRegistry(in model: AppModel) {
        guard registryUnreadable, case .registry(let r) = readHubRegistry() else { return }
        #if os(iOS)
        defer { model.resumeNavigationEntry() }
        #endif
        registryUnreadable = false
        registry = r
        buildLinks(in: model)
        if registry.hubs.isEmpty, UserDefaults.standard.pref(.demoMode) {
            links = [makeLink("", .demo, in: model)] // Demo Mode, as a launch that could read would have opened it
            model.applyPersonaPalette()
        }
        guard isPaired else { return }
        model.restoreSaved()
        start(in: model)
        PushRegistrar.shared.registerIfPossible()
    }

    /// What `StreamingText` asks for, prepared off the main thread as events arrive.
    nonisolated static func prepare(_ event: ServerEvent) {
        switch event {
        // The block being written (the finished ones are memoized as they finish).
        case .delta(_, let text): _ = StreamTail.content(StreamChunks.split(AssistantCardText.replacingCards(text)).tail)
        case .interaction(let interaction):
            if let plan = interaction.plan { _ = MarkdownMemo.content(plan) }
        default: break
        }
    }

    /// Remember both an explicit pick and the fallback when a group's last pairing is removed. A later launch may
    /// need that choice before protected pairing data is readable.
    func rememberHubGroup(_ group: String) {
        guard hubGroup != group else { return }
        hubGroup = group
        hubSelectionDefaults.setPref(group, for: .hubGroup)
    }

    /// Finds an existing paired hub matching `hubID` or any canonical address key in `urls`.
    nonisolated static func existingHubIndex(in registry: HubRegistry, hubID: String?, urls: [URL]) -> Int? {
        if let hubID, let match = registry.hubs.firstIndex(where: { $0.hubID == hubID }) { return match }
        let keys = Set(urls.compactMap(HubAddressInput.key))
        return registry.hubs.firstIndex { hub in
            if hubID != nil, hub.hubID?.isEmpty == false { return false }
            return hub.configs.contains { HubAddressInput.key($0.url).map(keys.contains) == true }
        }
    }

    /// One link per group of the registry, keeping the ones that are already there (their sockets stay open).
    func buildLinks(in model: AppModel) {
        let wanted = registry.groups
        var out: [HubLink] = []
        for g in wanted {
            guard let primary = registry.primary(g) else { continue }
            let link: HubLink
            if let had = links.first(where: { $0.group == g && !$0.isDemo }) {
                // A replacement pairing can reuse the group. A known device-token upgrade keeps the account.
                let previous = DeviceCredentialTrade.current(had.fallback, traded: tradedTokens)
                if previous.token != primary.config.token {
                    had.assistantModelPanels = AssistantModelPanelStore()
                    had.sidebarTotals = AssistantSidebarTotals()
                }
                had.fallback = primary.config
                link = had
            } else {
                link = makeLink(g, primary.config, in: model)
            }
            #if os(iOS)
            link.updateQuestionReadPairings(registry.members(g))
            #endif
            out.append(link)
        }
        for gone in links where !out.contains(where: { $0 === gone }) {
            gone.stopRouteRechecks()
            gone.live.disconnect()
        }
        links = out
        for link in links where !link.isDemo { link.live.route = model.routePicker(link.group) }
        model.arrangeAddresses()
        if model.link(hubGroup) == nil, let first = links.first { rememberHubGroup(first.group) }
        model.syncCountsPairings()
        model.applyPersonaPalette()
        relabelMachines(in: model)
        model.syncExtensionSurfaces()
        #if os(iOS)
        if model.usesPhoneChats, let old = model.phoneChats.scope, let next = model.phoneChatScope,
           old.group == next.group, old.account != next.account {
            model.phoneChats.changedPairing(from: old, to: next, in: model)
            model.phoneChats.resume(next, in: model)
        }
        model.pageVisibility.follow(model.hub?.group, link: model.hub.map(ObjectIdentifier.init))
        #if canImport(PersonaNavigationSchedules)
        model.syncNavigationBinding()
        #endif
        #endif
    }

    #if DEBUG
    /// The hub link as each open chat saw it, in DEBUG and UI test builds (`ChatTrace`, #25684): `group`'s socket state, or
    /// `line`, written into its subscribed chats (every group's for a nil group).
    func traceLink(_ group: String?, line: String? = nil, in model: AppModel) {
        let text: String
        if let line {
            text = line
        } else if let group, let live = model.link(group)?.live {
            text = "link \(ChatTrace.linkState(live.state)) stalled=\(live.stalled ? 1 : 0) grace=\(live.inGrace ? 1 : 0)"
        } else {
            return
        }
        for key in model.subscribers.keys where group == nil || key.group == group { ChatTrace.shared.note(key, text) }
    }
    #endif

    func makeLink(_ group: String, _ config: ServerConfig, in model: AppModel) -> HubLink {
        let pins = PinsStore(deps: .init(api: { [weak model] in model?.api(group) }, report: { [weak model] in model?.show($0) },
                                         suffix: group))
        let folder = model.stateFolder
        let cacheKey = AgentsDisplayStore.cacheName(group)
        let agentsDisplay: AgentsDisplayStore
        if config.isDemo {
            agentsDisplay = AgentsDisplayStore(deps: .init(api: { nil }))
        } else {
            agentsDisplay = AgentsDisplayStore(deps: .init(
                api: { [weak model] in model?.api(group) },
                loadCache: { StateCache.load(cacheKey, as: AgentsDisplayStore.Cached.self, in: folder) },
                saveCache: { value in
                    if let value {
                        StateCache.save(cacheKey, value, in: folder)
                    } else {
                        StateCache.remove(cacheKey, in: folder)
                    }
                }
            ))
        }
        agentsDisplay.onChange = { [weak model] in model?.syncHerdrTabNameGroups() }
        let link = HubLink(group: group, config: config, pins: pins, agentsDisplay: agentsDisplay)
        // Task/module route gating uses each Manager's own roster capability once this group's roster is read; a kept
        // roster from the last launch does not name requests yet, and another hub's freshness never stands in for it.
        link.managerRoster = { [weak model] in
            guard let model, model.rosterAnswered(for: group), let roster = model.managerRosters[group] else { return nil }
            return roster
        }
        link.healthRelayDeviceID = { [weak self, weak link] in
            guard let self, let link else { return nil }
            let peers = self.registry.hubs.filter { $0.group == group }
            let on = link.config
            return (peers.first { $0.config == on }
                ?? peers.first { !($0.hubID?.isEmpty ?? true) && $0.hubID == link.hello.hubID }
                ?? self.registry.primary(group))?.deviceID
        }
        link.live.onEvent = { [weak model, weak link] ev in
            guard let model, let link, model.link(group) === link else { return }
            model.handle(ev.stamped(group), group: group)
        }
        #if os(iOS)
        link.live.usesCountsView = true
        if config.isDemo {
            model.navigationCounts.forgetDemo()
        } else {
            link.live.prepareConnection = { [weak model] config in
                await model?.prepareNavigationCounts(config, group: group)
            }
        }
        #endif
        link.live.prepareEvent = { Self.prepare($0) }
        link.live.onConnected = { [weak model] in model?.didConnect(group) }
        link.live.onChange = { [weak model, weak link] in
            if let link, link.live.state != .connected,
               link.live.state != .connecting || link.refreshSidebarOnConnect {
                link.sidebarTotals = AssistantSidebarTotals()
                link.refreshSidebarOnConnect = true
            }
            model?.connection.update()
            model?.socketChanged(group)
            model?.link(group)?.refreshHealthRelay()
            #if DEBUG
            model?.traceLink(group)
            #endif
        }
        link.live.onAttempt = { [weak model] config, outcome, since in model?.socketTried(group, config, outcome, since: since) }
        link.live.onRetry = { [weak link] in link?.routeBackoff.clear() } // the person's Retry: no address waits (#41143)
        link.live.credential = { [weak self] config in DeviceCredentialTrade.current(config, traded: self?.tradedTokens ?? [:]) }
        #if DEBUG
        if let hooks = linkHooksForTests {
            link.transportForTests = hooks.transport
            link.live.makeLocalForTests = hooks.socket
        }
        #endif
        return link
    }

    #if DEBUG
    /// `-pairURL` (and `-pairURL2`, `-pairURL3`: more hubs, for the multi-hub screenshots and tests): the hubs the
    /// simulator runs with. Hubs already paired with the same address and credential keep their group and ids.
    func adopt(_ configs: [ServerConfig], in model: AppModel) {
        var r = HubRegistry()
        for cfg in configs {
            if let had = registry.hubs.first(where: { $0.config.url == cfg.url && $0.config.token == cfg.token }) {
                r.hubs.append(had)
            } else {
                var hub = PairedHub(config: cfg)
                hub.group = r.newGroupID()
                r.hubs.append(hub)
            }
        }
        r.groupNames = registry.groupNames
        // `-seedSSHTunnel <base64 of the SSHRoute JSON>`: the first hub's SSH tunnel (end-to-end runs, screenshots;
        // docs/operations/network.md). Base64: a launch argument that looks like a dictionary is read as a property list.
        if let s = UserDefaults.standard.string(forKey: "seedSSHTunnel"), !r.hubs.isEmpty, let json = Data(base64Encoded: s),
           let route = try? JSONDecoder().decode(SSHRoute.self, from: json) { r.hubs[0].ssh = route }
        // `-seedLocalProxy <base64 of the LocalProxyRoute JSON>`: the first hub's local proxy, the same way.
        if let s = UserDefaults.standard.string(forKey: "seedLocalProxy"), !r.hubs.isEmpty, let json = Data(base64Encoded: s),
           let route = try? JSONDecoder().decode(LocalProxyRoute.self, from: json) { r.hubs[0].localProxy = route }
        // `-seedCloudflareAccess <client id>:<client secret>`: the first hub's Cloudflare Access token (MOCK_CF_ACCESS,
        // docs/operations/testing.md); "-" clears it.
        if let s = UserDefaults.standard.string(forKey: "seedCloudflareAccess"), !r.hubs.isEmpty {
            let parts = s.split(separator: ":", maxSplits: 1).map(String.init)
            r.hubs[0].config.access = parts.count == 2 ? HubAccess(clientID: parts[0], clientSecret: parts[1]) : nil
        }
        // `-seedHubAddresses <base64 of a [HubAddress] JSON>`: the first hub's added addresses (screenshots, #4670).
        if let s = UserDefaults.standard.string(forKey: "seedHubAddresses"), !r.hubs.isEmpty, let json = Data(base64Encoded: s),
           let list = try? JSONDecoder().decode([HubAddress].self, from: json) { r.hubs[0].addresses = list.isEmpty ? nil : list }
        registry = HubGrouping.regroup(r)
        model.saveRegistry(registry)
        buildLinks(in: model)
        if model.machines.isEmpty { model.restoreSnapshot() }
    }
    #endif

    func start(in model: AppModel) {
        guard isPaired else { return }
        #if os(iOS)
        if model.usesPhoneChats { model.phoneChats.resume(model.phoneChatScope, in: model) }
        #endif
        for link in links {
            // Launched in the background (a push, a file from the watch): the socket waits for the app to open.
            link.live.suspended = UIApplication.shared.applicationState == .background
            link.live.connect(link.fallback)
        }
        if isDemo { return } // no watch, no device credentials: nothing to talk to
        model.pushWatchConfigs()
        Task { await model.upgradeCredentials() }
    }

    func pairingClient(for config: ServerConfig, sameOriginOnly: Bool = false) -> APIClient {
        #if DEBUG
        if let make = pairingClientForTests { return make(config) }
        #endif
        return APIClient(config: config, pairing: sameOriginOnly)
    }

    /// Adds a hub (scanned / pasted pairing link).
    func pair(_ new: ServerConfig, ssh: SSHRoute? = nil, deviceID: String? = nil, in model: AppModel) async throws {
        try await pairLegacy(new, ssh: ssh, deviceID: deviceID, in: model)
    }

    /// Probes links with alternates or relays before using the pairing token. A supplied hub id must match
    /// both the route's health identity and the authenticated hello.
    func pair(_ link: PairingLink, ssh: SSHRoute? = nil, deviceID: String? = nil, in model: AppModel) async throws {
        guard link.usesMultiAddressPairing else {
            try await pairLegacy(link.pairingPrimary, ssh: ssh, deviceID: deviceID, in: model)
            return
        }
        try await pairAcrossAddresses(link, ssh: ssh, deviceID: deviceID, in: model)
    }

    func pairLegacy(_ new: ServerConfig, ssh: SSHRoute? = nil, deviceID: String? = nil, in model: AppModel) async throws {
        try model.refusePairingWhileSigningOut()
        retryRegistry(in: model)
        // Unknown pairings would be written over (the keychain is not readable before the first unlock).
        guard !registryUnreadable else { throw APIError(status: 0, message: String(localized: "Can't read your saved pairings right now. Unlock your phone and try again.")) }
        let tunnels = SSHTunnels.shared
        // Paired again: the tunnel it has, unless the pairing page set one.
        let ssh = ssh ?? registry.hubs.first { $0.config.url == new.url }?.ssh
        // And its Cloudflare Access token, unless the pairing page set one (a link opened from the camera has none).
        var new = new
        let previous = registry.hubs.lazy.flatMap(\.configs).first { HubAddressInput.key($0.url) == HubAddressInput.key(new.url) }
        new.access = new.access ?? previous?.access
        if let pin = new.spkiPin {
            new.spkiPinNext = new.spkiPinNext ?? (pin == previous?.spkiPin ? previous?.spkiPinNext : nil)
        } else {
            new.spkiPin = previous?.spkiPin
            new.spkiPinNext = previous?.spkiPinNext
        }
        if let ssh, ssh.isUsable {
            let direct = ssh.always ? false : await HubRoute.healthProbe(.init(config: new))
            if !direct {
                try await tunnels.open(SSHTunnels.pairingID, route: ssh, hub: new.url)
                new = new.scoped(to: SSHTunnels.pairingID)
            }
        }
        let client = pairingClient(for: new)
        let pairedMachines: [Machine]
        do {
            pairedMachines = try await client.machines()
        } catch {
            tunnels.close(SSHTunnels.pairingID)
            throw error
        }
        let identity = try? await client.identity()
        do {
            try model.refusePairingWhileSigningOut() // one may have started while the hub answered
        } catch {
            tunnels.close(SSHTunnels.pairingID)
            throw error
        }
        if isDemo { leaveDemo(in: model) } // a real hub ends Demo Mode
        var r = registry
        let group: String
        let same = r.hubs.firstIndex { h in
            if let id = identity?.hubID, !id.isEmpty, let had = h.hubID { return had == id }
            return h.configs.contains { HubAddressInput.key($0.url) == HubAddressInput.key(new.url) }
        }
        var replacedPrevious: (device: String?, watch: String?, hubID: String?, url: URL)?
        if let i = same, DeviceCredentialTrade.keepsDevice(r.hubs[i], pairing: new, traded: tradedTokens) {
            if let ssh { r.hubs[i].ssh = ssh }
            if HubAddressInput.key(r.hubs[i].config.url) == HubAddressInput.key(new.url) {
                r.hubs[i].config.access = new.access
                r.hubs[i].config.spkiPin = new.spkiPin
                r.hubs[i].config.spkiPinNext = new.spkiPinNext
            }
            group = r.hubs[i].group
            tunnels.adopt(SSHTunnels.pairingID, as: r.hubs[i].id)
        } else if let i = same {
            replacedPrevious = (r.hubs[i].deviceID, r.hubs[i].watchDeviceID, r.hubs[i].hubID ?? identity?.hubID, r.hubs[i].config.url)
            r.hubs[i].config = new
            if r.hubs[i].addresses != nil { r.hubs[i].mergePairingAddresses([]) }
            r.hubs[i].deviceID = deviceID
            r.hubs[i].tradedPairing = nil
            r.hubs[i].watch = nil
            r.hubs[i].watchDeviceID = nil
            if let ssh { r.hubs[i].ssh = ssh }
            group = r.hubs[i].group
            tunnels.adopt(SSHTunnels.pairingID, as: r.hubs[i].id)
        } else {
            var hub = PairedHub(config: new, hubID: identity?.hubID, hubName: identity?.hubName)
            hub.deviceID = deviceID
            hub.ssh = ssh
            tunnels.adopt(SSHTunnels.pairingID, as: hub.id)
            // Listed in a group's mesh already: it joins that group (shown once, not as a group of its own).
            hub.group = identity?.hubID.flatMap { r.group(hubID: $0) } ?? r.newGroupID()
            r.hubs.append(hub)
            group = hub.group
        }
        let fresh = model.link(group) == nil
        registry = r
        model.saveRegistry(r)
        buildLinks(in: model)
        if fresh {
            replaceMachines(group, pairedMachines.map { var m = $0; m.group = group; return m }, in: model)
            // The engine step only when the hub reports engines (an older hub cannot save one; the step must not trap).
            pairingEngineMachine = EngineSelectionModel.pairingMachine(pairedMachines).flatMap { $0.engines.isEmpty ? nil : MachineRef(group: group, id: $0.id) }
            model.checklistPending = !isDemo
        }
        if links.count == 1 { hubGroup = group }
        guard let link = model.link(group) else { return }
        link.live.disconnect()
        #if os(iOS)
        if group == model.hub?.group {
            model.refreshStarred(reset: true)
            model.refreshAssistantNotifications(reset: true)
        }
        #endif
        link.live.connect(registry.primary(group)?.config ?? new)
        model.pushWatchConfigs()
        PushRegistrar.shared.registerIfPossible()
        #if DEBUG
        if saveRegistryForTests != nil { return }
        #endif
        Task {
            if let prev = replacedPrevious {
                await Task.detached {
                    if let d = prev.device { PreviousDeviceCredentials.record(d, slot: .device, hubID: prev.hubID, url: prev.url) }
                    if let w = prev.watch { PreviousDeviceCredentials.record(w, slot: .watch, hubID: prev.hubID, url: prev.url) }
                }.value
            }
            await model.upgradeCredentials()
        }
    }

    func pairAcrossAddresses(_ link: PairingLink, ssh: SSHRoute?, deviceID: String?, in model: AppModel) async throws {
        try model.refusePairingWhileSigningOut()
        retryRegistry(in: model)
        guard !registryUnreadable else { throw APIError(status: 0, message: String(localized: "Can't read your saved pairings right now. Unlock your phone and try again.")) }
        let tunnels = SSHTunnels.shared
        let knownHub = Self.existingHubIndex(in: registry, hubID: link.hubID, urls: [link.config.url]).map { registry.hubs[$0] }
        let ssh = ssh ?? knownHub?.ssh
        let knownConfigs = knownHub?.configs ?? []
        let candidates = link.pairingCandidates().map { candidate in
            var candidate = candidate
            let saved = knownConfigs.first { HubAddressInput.key($0.url) == HubAddressInput.key(candidate.url) }
            candidate.config.access = candidate.config.access ?? saved?.access
            if let pin = candidate.config.spkiPin {
                candidate.config.spkiPinNext = candidate.config.spkiPinNext ?? (pin == saved?.spkiPin ? saved?.spkiPinNext : nil)
            } else {
                candidate.config.spkiPin = saved?.spkiPin
                candidate.config.spkiPinNext = saved?.spkiPinNext
            }
            return candidate
        }
        let primaryConfig = candidates[0].config

        let inspectOverride: HubRoute.Inspect?
        let fetchHello: @Sendable (ServerConfig) async throws -> HubHello
        let isolatedKeychain: Bool
        #if DEBUG
        inspectOverride = pairingInspectForTests
        fetchHello = pairingHelloForTests ?? { try await LiveConnection.fetchHello($0) }
        isolatedKeychain = saveRegistryForTests != nil
        #else
        inspectOverride = nil
        fetchHello = { try await LiveConnection.fetchHello($0) }
        isolatedKeychain = false
        #endif
        let inspectDirect: HubRoute.Inspect = inspectOverride ?? { await HubRoute.healthInspect($0, direct: true) }
        let inspectTunneled: HubRoute.Inspect = inspectOverride ?? { await HubRoute.healthInspect($0, direct: false) }

        var winner: HubRoute.Candidate?
        var winnerIdentity: HubRoute.HealthIdentity?
        var tried: [HubRoute.Tried] = []
        if let ssh, ssh.isUsable, ssh.always {
            try await tunnels.open(SSHTunnels.pairingID, route: ssh, hub: primaryConfig.url)
            var first = candidates[0]
            first.config = first.config.scoped(to: SSHTunnels.pairingID)
            let res = await inspectTunneled(first)
            tried = [.init(candidate: first, outcome: res.outcome, at: Date())]
            if res.outcome == .answers {
                winner = first
                winnerIdentity = res.identity
            }
        } else {
            let probe = await HubRoute.probePairing(candidates, inspect: inspectDirect)
            winner = probe.winner
            winnerIdentity = probe.identity
            tried = probe.tried
            if winner == nil, let ssh, ssh.isUsable {
                try await tunnels.open(SSHTunnels.pairingID, route: ssh, hub: primaryConfig.url)
                var first = candidates[0]
                first.config = first.config.scoped(to: SSHTunnels.pairingID)
                let res = await inspectTunneled(first)
                tried.append(.init(candidate: first, outcome: res.outcome, at: Date()))
                if res.outcome == .answers {
                    winner = first
                    winnerIdentity = res.identity
                }
            }
        }
        guard let winner else {
            tunnels.close(SSHTunnels.pairingID)
            let worst = HubOutcome.worst(tried.map(\.outcome))
            throw PairProbeError(outcome: worst == .unknown ? .unreachable : worst)
        }

        let expectedHubID = link.hubID ?? winnerIdentity?.hubID
        let viaMember = link.usesViaPairing && (winnerIdentity.map {
            $0.hubID != expectedHubID && $0.centerHubID == expectedHubID
        } ?? !winner.center)
        let directURLs = viaMember ? [primaryConfig.url] : [primaryConfig.url, winner.url]
        let existingHub = Self.existingHubIndex(in: registry, hubID: expectedHubID, urls: directURLs).map { registry.hubs[$0] }
        let keepsExistingDevice = existingHub.map {
            DeviceCredentialTrade.keepsDevice($0, pairing: primaryConfig, traded: tradedTokens)
        } ?? false

        var activeToken: String
        var resolvedDeviceID = deviceID
        var tradedPairingHash: String?
        var didTradeToken = false
        if keepsExistingDevice, let existingHub {
            activeToken = existingHub.config.token
            resolvedDeviceID = existingHub.deviceID
            tradedPairingHash = existingHub.tradedPairing
        } else if deviceID != nil {
            activeToken = primaryConfig.token
        } else {
            let priorFromRegistry = existingHub?.deviceID
            let primaryURL = primaryConfig.url
            let priorStored: String? = isolatedKeychain ? nil : await Task.detached {
                PreviousDeviceCredentials.lookup(.device, hubID: expectedHubID, url: primaryURL)
            }.value
            let replaces = priorFromRegistry ?? priorStored
            do {
                let t = try await pairingClient(for: winner.config, sameOriginOnly: true).createToken(
                    name: UIDevice.current.name,
                    kind: AppModel.credentialKind,
                    replaces: replaces
                )
                guard t.role == "full", !t.id.isEmpty, !t.token.isEmpty else {
                    tunnels.close(SSHTunnels.pairingID)
                    throw URLError(.cannotParseResponse)
                }
                activeToken = t.token
                resolvedDeviceID = t.id
                tradedPairingHash = DeviceCredentialTrade.fingerprint(primaryConfig.token)
                didTradeToken = true
            } catch let apiError as APIError where apiError.status == 404 {
                activeToken = primaryConfig.token
            } catch {
                tunnels.close(SSHTunnels.pairingID)
                throw error
            }
        }

        var activeConfig = winner.config
        activeConfig.token = activeToken
        let hello: HubHello
        do {
            hello = try await fetchHello(activeConfig)
        } catch {
            tunnels.close(SSHTunnels.pairingID)
            throw error
        }
        if let expectedHubID, hello.hubID != expectedHubID {
            tunnels.close(SSHTunnels.pairingID)
            throw PairProbeError(outcome: .notYourHub)
        }

        let pairedMachines: [Machine]
        do {
            pairedMachines = try await pairingClient(for: activeConfig, sameOriginOnly: true).machines()
        } catch {
            tunnels.close(SSHTunnels.pairingID)
            throw error
        }
        do {
            try model.refusePairingWhileSigningOut()
        } catch {
            tunnels.close(SSHTunnels.pairingID)
            throw error
        }

        if isDemo { leaveDemo(in: model) }
        let savedHubID = expectedHubID ?? hello.hubID
        var savedConfig = viaMember ? primaryConfig : activeConfig
        savedConfig.token = activeToken
        let savedURL = savedConfig.url
        let trimmedHelloName = hello.hubName?.trimmingCharacters(in: .whitespacesAndNewlines)
        let savedHubName = (trimmedHelloName?.isEmpty == false ? trimmedHelloName : nil)
            ?? (!viaMember ? winnerIdentity?.hubName : nil)
        let savedMesh: [MeshHub]? = if viaMember, let expectedHubID {
            HubRoute.meshWithMember(
                hello.mesh,
                centerID: expectedHubID,
                centerName: savedHubName,
                memberID: winnerIdentity?.hubID,
                memberName: winnerIdentity?.hubName,
                memberURL: winner.config.url,
                memberTLSPort: winner.config.spkiPin != nil ? winner.config.url.port : nil,
                memberFP: winner.config.spkiPin?.base64URL,
                memberFPNext: winner.config.spkiPinNext?.base64URL
            )
        } else {
            hello.mesh
        }
        if didTradeToken {
            tradedTokens[primaryConfig.token] = activeToken
        }

        var r = registry
        let group: String
        let same = Self.existingHubIndex(in: r, hubID: savedHubID, urls: directURLs)
        let pairedIndex: Int
        var replacedPrevious: (device: String?, watch: String?, hubID: String?, url: URL)?
        if let i = same, keepsExistingDevice {
            pairedIndex = i
            if let ssh { r.hubs[i].ssh = ssh }
            if let direct = candidates.first(where: {
                $0.center && HubAddressInput.key($0.url) == HubAddressInput.key(r.hubs[i].config.url)
            }) {
                r.hubs[i].config.access = direct.config.access ?? r.hubs[i].config.access
                if let pin = direct.config.spkiPin {
                    r.hubs[i].config.spkiPin = pin
                    r.hubs[i].config.spkiPinNext = direct.config.spkiPinNext
                }
            }
            r.hubs[i].hubID = savedHubID
            if let savedHubName { r.hubs[i].hubName = savedHubName }
            if let savedMesh { r.hubs[i].mesh = savedMesh }
            group = r.hubs[i].group
            tunnels.adopt(SSHTunnels.pairingID, as: r.hubs[i].id)
        } else if let i = same {
            pairedIndex = i
            replacedPrevious = (didTradeToken ? nil : r.hubs[i].deviceID, r.hubs[i].watchDeviceID, r.hubs[i].hubID ?? savedHubID, r.hubs[i].config.url)
            r.hubs[i].config = savedConfig
            r.hubs[i].hubID = savedHubID
            if let savedHubName { r.hubs[i].hubName = savedHubName }
            r.hubs[i].deviceID = resolvedDeviceID
            r.hubs[i].tradedPairing = tradedPairingHash
            r.hubs[i].watch = nil
            r.hubs[i].watchDeviceID = nil
            if let savedMesh { r.hubs[i].mesh = savedMesh }
            if let ssh { r.hubs[i].ssh = ssh }
            group = r.hubs[i].group
            tunnels.adopt(SSHTunnels.pairingID, as: r.hubs[i].id)
        } else {
            pairedIndex = r.hubs.count
            var hub = PairedHub(config: savedConfig, hubID: savedHubID, hubName: savedHubName,
                                deviceID: resolvedDeviceID, mesh: savedMesh)
            hub.tradedPairing = tradedPairingHash
            hub.ssh = ssh
            tunnels.adopt(SSHTunnels.pairingID, as: hub.id)
            hub.group = savedHubID.flatMap { r.group(hubID: $0) } ?? r.newGroupID()
            r.hubs.append(hub)
            group = hub.group
        }

        r.hubs[pairedIndex].mergePairingAddresses(candidates.filter(\.center).map(\.config))
        let fresh = model.link(group) == nil
        registry = r
        model.saveRegistry(r)
        buildLinks(in: model)
        if fresh {
            replaceMachines(group, pairedMachines.map { var m = $0; m.group = group; return m }, in: model)
            pairingEngineMachine = EngineSelectionModel.pairingMachine(pairedMachines).flatMap { $0.engines.isEmpty ? nil : MachineRef(group: group, id: $0.id) }
            model.checklistPending = !isDemo
        }
        if links.count == 1 { hubGroup = group }
        guard let hubLink = model.link(group) else { return }
        hubLink.live.disconnect()
        #if os(iOS)
        if group == model.hub?.group {
            model.refreshStarred(reset: true)
            model.refreshAssistantNotifications(reset: true)
        }
        #endif
        hubLink.live.connect(registry.primary(group)?.config ?? savedConfig)
        model.pushWatchConfigs()
        PushRegistrar.shared.registerIfPossible()
        let recordedDeviceID = didTradeToken ? resolvedDeviceID : nil
        if !isolatedKeychain {
            Task {
                if let recordedDeviceID {
                    await Task.detached {
                        PreviousDeviceCredentials.record(recordedDeviceID, slot: .device, hubID: savedHubID, url: savedURL)
                    }.value
                }
                if let prev = replacedPrevious {
                    await Task.detached {
                        if let d = prev.device { PreviousDeviceCredentials.record(d, slot: .device, hubID: prev.hubID, url: prev.url) }
                        if let w = prev.watch { PreviousDeviceCredentials.record(w, slot: .watch, hubID: prev.hubID, url: prev.url) }
                    }.value
                }
                await model.upgradeCredentials()
            }
        }
    }

    /// Demo Mode from the pairing page: every tab runs on DemoHub's made-up data, nothing is sent anywhere.
    func enterDemo(in model: AppModel) {
        guard !isPaired else { return }
        DemoHub.shared.reset()
        InboxStore.shared.forget()
        TodoStore.shared.forget()
        TasksStore.shared.forget()
        ConversationTopicsStore.shared.forget()
        WebPublishingAvailability.shared.reset()
        OutboundSendersCache.shared.reset()
        model.cancelAllItemsAutoRetries()
        forgetDemoChats(in: model)
        model.chats = [:]
        model.echoed = [:]
        model.assistantCurrent = DemoHub.shared.mainConversation // Persona opens on a conversation, not a blank new one
        UserDefaults.standard.setPref(true, for: .demoMode)
        let demo = makeLink("", .demo, in: model)
        links = [demo]
        hubGroup = ""
        model.applyPersonaPalette()
        model.machines = []
        model.sessionsByMachine = [:]
        model.sessionLists.forget()
        model.pendingSessions = [:] // a burst from the hub left before this
        model.interactionStore.interactions = [:]
        model.muteWhileDesktop = false
        model.selectedTab = .chats
        demo.live.connect(.demo)
        model.toast = Toast(String(localized: "Demo mode is on. All data is made up."))
    }

    #if DEBUG
    /// The sync scenarios (PersonaTests/Sync): this model talks to one made-up hub through the demo config's socket and
    /// requests, as Demo Mode does, whatever the simulator has paired.
    func connectOnly(_ config: ServerConfig, in model: AppModel) {
        for link in links { link.live.disconnect() }
        let link = makeLink("", config, in: model)
        links = [link]
        hubGroup = ""
        model.machines = []
        model.sessionsByMachine = [:]
        model.sessionLists.forget()
        model.pendingSessions = [:]
        model.interactionStore.interactions = [:]
        link.live.connect(config)
    }
    #endif

    /// Out of Demo Mode (Sign Out or pairing): what it showed goes with it.
    func leaveDemo(in model: AppModel) {
        UserDefaults.standard.setPref(false, for: .demoMode)
        for link in links { link.live.disconnect() }
        links = []
        model.applyPersonaPalette()
        InboxStore.shared.forget()
        TodoStore.shared.forget()
        TasksStore.shared.forget()
        ConversationTopicsStore.shared.forget()
        WebPublishingAvailability.shared.reset()
        OutboundSendersCache.shared.reset()
        model.cancelAllItemsAutoRetries()
        forgetDemoChats(in: model)
        model.chats = [:]
        model.echoed = [:]
        model.subscribers = [:]
        model.shown = []
        model.machines = []
        model.sessionsByMachine = [:]
        model.sessionLists.forget()
        model.pendingSessions = [:]
        model.interactionStore.interactions = [:]
        model.clearAllCells()
        model.terminalStreams.clearAll()
        // Pairing a real hub after Demo Mode must not reuse a same-scoped demo signature.
        model.lastAssistantLauncherSignature = nil
        model.lastAssistantLauncherInvalidation = nil
    }

    /// What the demo's conversations left behind: drafts, and cached chats (a new demo starts over).
    func forgetDemoChats(in model: AppModel) {
        #if DEBUG && os(iOS)
        ProductionContinuityShadow.shared.closeAll()
        #endif
        let demo = DemoHub.shared.sessionKeys
        model.drafts = model.drafts.filter { !demo.contains($0.key) }
        model.heldAttachments = model.heldAttachments.filter { !demo.contains($0.key) }
        model.starterDrafts = [:] // the demo's group is the empty one, as a hub's may be
        model.healthReports = [:]
        if let k = model.assistantCurrent, demo.contains(k) { model.assistantCurrent = nil }
        if let k = model.openChat, demo.contains(k) { model.openChat = nil }
        for key in demo {
            model.chats[key]?.stopCaching()
            AgentSync.stopDiskPull(key)
            ChatCache.queueRemoval(group: key.group, key: key, in: model.stateFolder)
        }
    }

    /// Sign Out of everything: every group, every hub (Settings › Disconnect with one group, a revoked credential of this device).
    func unpair(in model: AppModel) {
        model.assistantPageGeneration += 1
        model.directionsReadFor = []
        model.directionNames = [:]
        model.forgetSeen()
        model.updateHeldRetryReceipts { _ in [] }
        LarkChatOutbox.forget()
        TodoOutbox.forgetHubs(nil)
        // No hub left to answer: the open questions are denied, their results have nowhere to go.
        model.phoneConfirmations.denyAll()
        model.toolResults.forget(groups: Set(links.map(\.group)))
        // Where Hand to AI sent each source's items: ids on a hub that is gone (#2121).
        for group in Set(links.map(\.group)).union([hubGroup]) {
            InboxHandOffMemory.forget(group: group)
            ForwardMemory.forget(group: group) // and where forwards went (#3807)
            AgentsDisplayStore.forget(group: group, in: model.stateFolder)
            StateCache.removeInWriteOrder(AppModel.snapshotName(group), in: model.stateFolder)
        }
        LarkDrafts.shared.forget()
        pairingEngineMachine = nil
        model.checklistPending = false
        model.readiness.forget()
        if isDemo { leaveDemo(in: model) }
        TasksStore.shared.forget()
        ChatTimelineU7Store.shared.resetAll()
        #if DEBUG && os(iOS)
        ProductionContinuityShadow.shared.closeAll()
        #endif
        for link in links {
            link.stopHealthRelay(notifyHub: false, forgetConsent: true)
            link.live.disconnect()
        }
        model.closeAllTunnels() // no hub left to route through a tunnel (also drops HubTransport's routes)
        PortForwarder.shared.closeAll() // no hub left for a forwarded port to reach
        LoopbackCertificateTrustStore.shared.reset()
        LiveActivityController.shared.endAll() // its buttons would talk to a hub we no longer know
        // No key may open a push any more: the notification extension tries every key left (PushCrypto.allKeys).
        for g in Set(registry.groups).union(PushCrypto.allKeys().map(\.group)) { PushCrypto.removeKey(group: g) }
        links = []
        registry = HubRegistry()
        model.syncCountsPairings()
        model.managerRosters = [:]
        model.rostersKept.removeAll()
        model.managerRosterUnsupported.removeAll()
        model.assistantPicks = [:]
        ManagerRosterStore.removeAll(folder: model.stateFolder)
        #if os(iOS)
        HealthBackgroundEligibility.shared.forgetAll()
        HealthOfflineCacheSync.shared.forgetAll()
        HealthSummaryObserver.shared.stop()
        HealthSampleWatcher.shared.start()
        Task { await HealthPendingRefreshStore.shared.clearAll() }
        model.workoutReports.forgetAll()
        model.keptTodos.forget()
        model.refreshStarred(reset: true)
        model.refreshAssistantNotifications(reset: true)
        #endif
        // A later pairing's first snapshot must invalidate even when it has the same assistant scope.
        model.lastAssistantLauncherSignature = nil
        model.lastAssistantLauncherInvalidation = nil
        model.saveRegistry(registry)
        // The watch drops the credential it holds only when told (#1870): an empty push, as `removeGroup` sends for one group.
        model.pushWatchConfigs()
        model.applyPersonaPalette()
        model.forgetDeviceCredentials()
        model.machines = []
        model.sessionsByMachine = [:]
        model.sessionLists.forget()
        model.pendingSessions = [:] // a burst from the hub left before this
        model.interactionStore.interactions = [:]
        model.muteWhileDesktop = false
        for chat in model.chats.values { chat.stopCaching() }
        model.cancelAllItemsAutoRetries()
        OutboundSendersCache.shared.reset()
        model.chats = [:]
        model.echoed = [:]
        model.subscribers = [:]
        model.shown = []
        model.clearAllCells()
        model.terminalStreams.clearAll()
        // What was picked for a next message goes with the hubs it was for (#2626), Health's reports too (#2836).
        model.heldAttachments = [:]
        model.starterDrafts = [:]
        model.healthReports = [:]
        model.saveOutbox()
    }

    /// The PUT response updates immediately; subsequent machines pushes remain authoritative.
    func applyMachine(_ machine: Machine, in model: AppModel) {
        guard let index = model.machines.firstIndex(where: { $0.ref == machine.ref }) else { return }
        var machine = machine
        machine.groupLabel = model.machines[index].groupLabel
        model.machines[index] = machine
    }

    /// With several groups every machine says which group it is in (`Machine.title`); with one, none does.
    func relabelMachines(in model: AppModel) {
        let multi = model.isMultiHub
        let relabeled = model.machines.map { m in
            var m = m
            m.groupLabel = multi ? model.groupName(m.group) : nil
            return m
        }
        if relabeled != model.machines { model.machines = relabeled }
    }

    /// One group's machines in the merged list (the other groups' stay where they are).
    func replaceMachines(_ group: String, _ list: [Machine], in model: AppModel) {
        let label = model.isMultiHub ? model.groupName(group) : nil
        let list = list.map { m in
            var m = m
            m.group = group
            m.groupLabel = label
            return m
        }
        var merged: [Machine] = []
        for g in model.groupIDs {
            merged += g == group ? list : model.machines.filter { $0.group == g }
        }
        if !model.groupIDs.contains(group) { merged += list }
        if merged != model.machines { model.machines = merged }
    }

    // MARK: Loops & Refresh

    /// Asks the agent to end its /loop: nothing outside claude can cancel a scheduled wakeup or its cron job,
    /// so the agent is told to (it wakes up for the message and stops scheduling).
    func stopLoop(_ key: SessionKey, in model: AppModel) {
        model.sendNow(key, text: "停止当前的 /loop：调用 ScheduleWakeup(stop: true) 结束循环（如果用 CronCreate 建过定时任务，用 CronDelete 删掉），" // i18n-ignore
            + "不要再安排下一次唤醒，回复一句「循环已停止」即可。") // i18n-ignore
    }

    /// Everything again from every group's hub (pull to refresh, coming back to the app).
    func refresh(in model: AppModel) async {
        guard let api = model.api else { return }
        Task { await model.loadPins() }
        Task { await model.loadAgentsDisplay() }
        // The assistant's settings too, once read: one changed on another device (Show Scheduled Task Chats, #8324)
        // shows here when the user comes back.
        if model.assistantConfig != nil { Task { await model.refreshAssistant() } }
        for link in links { model.scheduleManagerRosterRefresh(link.group) }
        for link in links { if let api = model.api(link.group) { Task { await TranslationSwitch.shared.read(api) } } }
        Task {
            let writes = model.muteWrites, saves = model.notifyPrefsWrites
            if let p = try? await api.notifyPrefs(device: PushRegistrar.deviceID) {
                if writes == model.muteWrites { model.muteWhileDesktop = p.muteWhileDesktop } // not over a switch made meanwhile
                #if DEBUG
                if AppModel.desktopSample != nil { model.muteWhileDesktop = true } // the demo hub's prefs say off
                #endif
                Translator.shared.syncPrefs(hubHas: p.translate)
                if saves == model.notifyPrefsWrites { LiveActivityController.shared.settings(p) }
            }
        }
        // Not after the prefs above: a hub-level hub out of reach held every group's fleet back by its timeout (#4705).
        Task { await loadFleets(in: model) }
        await withTaskGroup(of: Void.self) { tasks in
            for link in links { tasks.addTask { await self.refresh(link, in: model) } }
        }
    }

    /// Every group's fleet for the Live Activity (docs/protocol/multi-hub.md「Live Activities」), all at once.
    func loadFleets(in model: AppModel) async {
        let byGroup = Dictionary(links.map { ($0.group, $0) }, uniquingKeysWith: { a, _ in a })
        let apis = byGroup.mapValues(\.api)
        await HubFanOut.run(links.map(\.group), fetch: { g in try await apis[g]!.fleet() }) { g, result in
            guard case .success(let fleet) = result, let link = byGroup[g], model.link(g) === link else { return }
            link.fleet = fleet
            LiveActivityController.shared.apply(model.mergedFleet())
        }
    }

    /// Pairing and launch both reach hello. With list negotiation, the socket sends a hint in place of rows.
    func hydrateSessionListAfterHello(_ link: HubLink, in model: AppModel) {
        let page = model.sessionLists.lists[link.group]
        let paged = link.features.contains("sessions_list")
        if let page, page.loaded, !page.query.legacy, page.paged != paged {
            page.cancel()
            Task { await self.refresh(link, afterCurrent: true, in: model) }
        } else if paged, page == nil || (page?.loaded == false && page?.error != nil) {
            // Register the list before the first hint or the manager rescope can arrive.
            _ = model.sessionLists.list(link, model: model)
            Task { await self.refresh(link, in: model) }
        }
    }

    /// Hello and a foreground refresh share the same read of a group's snapshot.
    func refresh(_ link: HubLink, afterCurrent: Bool = false, in model: AppModel) async {
        await link.snapshotRefresh.refresh(afterCurrent: afterCurrent) {
            guard model.link(link.group) === link else { return }
            await self.readSnapshot(link, in: model)
        }
    }

    /// One group's machines, sessions and interactions.
    func readSnapshot(_ link: HubLink, in model: AppModel) async {
        let api = link.api, group = link.group
        let asked = Date.now
        let removalRevision = model.machineRemovalRevision[group]
        do {
            async let m = api.machines()
            let page = model.sessionLists.list(link, model: model)
            async let s: Void = page.refresh()
            async let i = api.interactions()
            let (machines, _, ixs) = try await (m, s, i)
            guard model.link(group) === link else { return } // removed meanwhile
            if removalRevision == model.machineRemovalRevision[group] { replaceMachines(group, machines, in: model) }
            // refresh() already reconciles the loaded paging window and its counts.
            model.replaceInteractions(group, ixs, askedAt: asked)
            link.live.ensureConnected()
        } catch {
            // The title says Waiting for Network / Connecting…; with several groups one unreachable is not an error to show.
            if !error.isOffline, !model.isMultiHub { model.show(error) }
        }
    }
}
