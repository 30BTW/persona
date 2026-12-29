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
}
