import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Verifies off-main-actor cold-start hydration, delta cursor continuity, and live-data precedence for
/// `InboxStore` and `SnapshotStore`.
@MainActor struct InboxAndSnapshotAsyncHydrationTests {
    private func inboxItem(_ id: String, title: String) throws -> InboxItem {
        let json = """
        {"id":"\(id)","source":"mail","kind":"mail","account":"a","account_name":"A","title":"\(title)","preview":"",
         "count":1,"updated_at":"2026-12-29T10:00:00Z","manager":"assistant"}
        """
        return try JSON.decoder.decode(InboxItem.self, from: Data(json.utf8))
    }

    @Test func inboxStoreHydratesLaunchCacheAsynchronouslyAndPreservesDeltaCursor() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "inbox-async-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }

        let hub = FakeHub(url: "https://hub-async.example.com")
        let pairing = PairedHub(id: "p-async", config: hub.client.config, group: "")
        let registry = HubRegistry(hubs: [pairing])
        let cached = try inboxItem("cached-1", title: "Cached Mail")
        let saved = InboxStore.Saved(
            items: [cached],
            cursor: "m1.cached",
            hub: hub.url,
            owner: InboxStore.Saved.owner(of: pairing)
        )
        StateCache.saveNow("inbox-items", saved, in: folder)

        let store = InboxStore(saved: .init(items: [], cursor: nil, hub: nil), cacheFolder: folder)
        store.restoreLaunchCacheAsync(group: "", registry: registry, demo: false, folder: folder)

        #expect(!store.isLaunchCacheLoaded)
        #expect(store.items.isEmpty)

        // Even if a reload kicks off before disk hydration finishes, it waits for the cached cursor so it asks for a delta.
        hub.on("GET", "/api/v1/inbox") { _ in
            Data(#"{"items":[],"removed":[],"delta":true,"cursor":"m1.next"}"#.utf8)
        }
        await store.reload(from: hub.client).value

        #expect(store.isLaunchCacheLoaded)
        #expect(store.items.map(\.id) == ["cached-1"])
        #expect(hub.sent("GET", "/api/v1/inbox").first?.query["since"] == "m1.cached")
    }

    @Test func inboxStoreForgetCancelsInFlightLaunchCacheHydration() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "inbox-forget-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }

        let hub = FakeHub(url: "https://hub-forget.example.com")
        let pairing = PairedHub(id: "p-forget", config: hub.client.config, group: "")
        let registry = HubRegistry(hubs: [pairing])
        let saved = InboxStore.Saved(
            items: [try inboxItem("stale-1", title: "Stale")],
            cursor: "m1.stale",
            hub: hub.url,
            owner: InboxStore.Saved.owner(of: pairing)
        )
        StateCache.saveNow("inbox-items", saved, in: folder)

        let store = InboxStore(saved: .init(items: [], cursor: nil, hub: nil), cacheFolder: folder)
        store.restoreLaunchCacheAsync(group: "", registry: registry, demo: false, folder: folder)
        store.forget()
        await store.waitForLaunchCacheLoad()

        #expect(store.items.isEmpty)
        #expect(store.isLaunchCacheLoaded)
    }

    @Test func snapshotStoreHydratesAsynchronouslyWithoutOverwritingLiveHubData() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "snapshot-async-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }

        let diskMachine = Machine(id: "disk-box", name: "Disk Box", kind: "agent", online: true)
        let liveMachine = Machine(id: "live-box", name: "Live Box", kind: "agent", online: true)
        let snapshot = AppModel.DevSnapshot(machines: [diskMachine], sessions: [], interactions: [], assistant: nil)
        StateCache.saveNow(AppModel.snapshotName(""), snapshot, in: folder)

        let hub = FakeHub(url: "https://snapshot.example.com")
        let registry = HubRegistry(hubs: [PairedHub(config: hub.client.config)])
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))

        // 1. Normal cold start hydrates asynchronously.
        let coldModel = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        coldModel.saveRegistryForTests = { _ in }
        #expect(coldModel.machines.isEmpty, "init must not synchronously block @MainActor on dev.json")
        await coldModel.waitForSnapshotRestore()
        #expect(coldModel.machines.map(\.id) == ["disk-box"])

        // 2. Live hub machines arriving before disk snapshot hydration completes must not be overwritten.
        let liveModel = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        liveModel.saveRegistryForTests = { _ in }
        liveModel.replaceMachines("", [liveMachine])
        await liveModel.waitForSnapshotRestore()
        #expect(liveModel.machines.map(\.id) == ["live-box"])
    }

    @Test func applyRestoredSnapshotBatchesSessionsInteractionsAndRostersIntoSingleDidSet() throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "snapshot-batch-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }

        let hubA = FakeHub(url: "https://snapshot-a.example.com")
        let hubB = FakeHub(url: "https://snapshot-b.example.com")
        let registry = HubRegistry(hubs: [
            PairedHub(id: "p-a", config: hubA.client.config, group: ""),
            PairedHub(id: "p-b", config: hubB.client.config, group: "work"),
        ])
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        defer { defaults.removePersistentDomain(forName: folder.lastPathComponent) }

        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        model.saveRegistryForTests = { _ in }
        model.forgetRestoredForTests()

        func makeSession(group: String, machineID: String, sessionID: String) throws -> Session {
            let json = """
            {"machine_id":"\(machineID)","session_id":"\(sessionID)","title":"\(sessionID)",
             "cwd":"/tmp","status":"idle","state":"idle","updated_at":"2027-01-15T08:00:00Z"}
            """
            var s = try JSON.decoder.decode(Session.self, from: Data(json.utf8))
            s.group = group
            return s
        }

        func makeInteraction(group: String, machineID: String, id: String, sessionID: String, sec: Int) throws -> Interaction {
            let json = """
            {"id":"\(id)","machine_id":"\(machineID)","session_id":"\(sessionID)",
             "kind":"permission","tool_name":"Bash",
             "created_at":"2027-01-15T08:00:\(String(format: "%02d", sec))Z"}
            """
            var ix = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
            ix.group = group
            return ix
        }

        // Seed live data in group "work" that must NOT be overwritten by the restored snapshot.
        let liveWorkSession = try makeSession(group: "work", machineID: "m-work", sessionID: "live-s")
        let liveWorkIx = try makeInteraction(group: "work", machineID: "m-work", id: "live-ix", sessionID: "live-s", sec: 1)
        model.sessionsByMachine = [liveWorkSession.machineRef: [liveWorkSession]]
        model.interactionStore.interactions = [liveWorkIx.uid: liveWorkIx]

        let sessionsBefore = model.sessionsChangedCallsForTests
        let interactionsBefore = model.interactionStore.interactionsDidSetCountForTests
        let rostersBefore = model.rosterPersistWritesForTests

        // Build a multi-machine, multi-interaction, multi-roster snapshot for default group "" (plus stale work entries).
        var restored = SnapshotStore.Restored()
        restored.restoredAny = true
        for m in 1...5 {
            restored.sessions.append(try makeSession(group: "", machineID: "box-\(m)", sessionID: "s-\(m)-a"))
            restored.sessions.append(try makeSession(group: "", machineID: "box-\(m)", sessionID: "s-\(m)-b"))
        }
        restored.sessions.append(try makeSession(group: "work", machineID: "m-work", sessionID: "stale-work-s"))

        for k in 1...12 {
            restored.interactions.append(
                try makeInteraction(group: "", machineID: "box-\((k % 5) + 1)", id: "ix-\(k)", sessionID: "s-1-a", sec: k + 10)
            )
        }
        restored.interactions.append(
            try makeInteraction(group: "work", machineID: "m-work", id: "stale-work-ix", sessionID: "stale-work-s", sec: 50)
        )

        let mgrA = HubManager(id: "assistant", name: "Persona", online: true, isDefault: true, builtin: true)
        let mgrB = HubManager(id: "work-mgr", name: "Work", online: true, isDefault: true, builtin: true)
        restored.managerRosters = [
            "": ManagerRoster(managers: [mgrA], defaultID: "assistant"),
            "work": ManagerRoster(managers: [mgrB], defaultID: "work-mgr"),
        ]
        restored.rostersKept = ["", "work"]

        model.applyRestoredSnapshot(restored)

        // Batch assignment triggers exactly one didSet each despite 5 machines, 12 interactions, and 2 rosters.
        #expect(model.sessionsChangedCallsForTests - sessionsBefore == 1)
        #expect(model.interactionStore.interactionsDidSetCountForTests - interactionsBefore == 1)
        #expect(model.rosterPersistWritesForTests - rostersBefore == 1)

        // All 5 restored machines + preserved live "work" machine are present without overwriting live entries.
        #expect(model.sessionsByMachine.count == 6)
        #expect(model.sessionsByMachine[liveWorkSession.machineRef]?.map(\.sessionID) == ["live-s"])
        for m in 1...5 {
            let ref = MachineRef(group: "", id: "box-\(m)")
            #expect(model.sessionsByMachine[ref]?.map(\.sessionID) == ["s-\(m)-a", "s-\(m)-b"])
        }

        // All 12 restored interactions + preserved live "work" interaction are present without stale work override.
        #expect(model.interactionStore.interactions.count == 13)
        #expect(model.interactionStore.interactions[liveWorkIx.uid] != nil)
        #expect(model.interactionStore.interactions.values.contains(where: { $0.id == "stale-work-ix" }) == false)
    }
}
