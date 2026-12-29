import Foundation
import Testing
@testable import Persona
import PersonaWire
import TasksKernel

#if os(iOS)

/// Issue #42652: the hub's assistant roster and the assistant picked in the switcher are persisted as soon as they are
/// read or changed, not only in the minute-throttled snapshot or when the app leaves the foreground. A cold start with
/// no network then names the same assistant, so the assistant-scoped Personal To-dos cache matches again.
@MainActor
struct AssistantRosterPersistTests {
    private static let roster = #"""
    {"default":"assistant","managers":[
      {"id":"assistant","name":"Assistant","online":true,"default":true,"builtin":true},
      {"id":"m-1","name":"Work","online":true},
      {"id":"m-2","name":"Home","online":false}]}
    """#

    private static let oneManager = #"""
    {"default":"assistant","managers":[
      {"id":"assistant","name":"Assistant","online":true,"default":true,"builtin":true}]}
    """#

    private static let personalTodos = #"""
    {"items":[
      {"id":"pt_1","title":"Buy coffee beans","created_at":"2026-12-05T08:00:00Z",
       "updated_at":"2026-12-05T08:30:00Z","due_date":"2026-12-06","priority":"high"}]}
    """#

    private let folder: URL = {
        FileManager.default.temporaryDirectory.appending(path: "assistant-persist-" + UUID().uuidString)
    }()

    private var rosterFile: URL { folder.appending(path: "assistant-roster.json") }

    private func storedRosters() -> [String: StoredRoster]? {
        StateCache.load("assistant-roster", as: [String: StoredRoster].self, in: folder)
    }

    private func makeModel(_ hub: FakeHub) throws -> AppModel {
        let transport = try #require(hub.client.transport)
        let model = AppModel(stateFolder: folder)
        model.linkHooksForTests = (transport: transport, socket: { SyncSocket() })
        model.connectOnly(.demo)
        return model
    }

    /// The next launch on the same state folder, paired but never started: no roster request is made, so the hub is
    /// effectively offline. The paired config is the same `.demo` one the first launch used, keeping the to-dos owner.
    private func restartOffline() throws -> AppModel {
        let registry = HubRegistry(hubs: [PairedHub(config: ServerConfig.demo)])
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        model.saveRegistryForTests = { _ in }
        return model
    }

    private func scope(manager: String, group: String = "") -> TasksKernelScopeKey {
        TasksKernelScopeKey(group: group, config: ServerConfig.demo, scope: .manager(TaskManagerID(manager)))
    }

    private func keepTodos(_ model: AppModel, manager: String) async throws {
        let key = scope(manager: manager)
        let opened = model.keptTodos.open(key)
        let ticket = try #require(model.keptTodos.confirm(TaskManagerID(manager), for: opened))
        model.keptTodos.keep(Data(Self.personalTodos.utf8), with: ticket)
        for _ in 0..<400 where model.keptTodos.page(for: key) == nil {
            try? await Task.sleep(for: .milliseconds(5))
        }
        #expect(model.keptTodos.page(for: key) != nil, "the list was not kept for the picked assistant")
        await CacheWrites.drain()
    }

    private func waitFor(_ condition: @MainActor () -> Bool) async {
        for _ in 0..<400 where !condition() { try? await Task.sleep(for: .milliseconds(5)) }
    }

    private func roster(_ json: String = Self.roster) throws -> ManagerRoster {
        ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(json.utf8)))
    }

    struct StoredRoster: Codable, Equatable {
        var managers: [HubManager]
        var defaultID: String?
    }

    @Test func rosterAndPickAreOnDiskBeforeTheSnapshotThrottleOrBackground() async throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        let hub = FakeHub()
        hub.on("GET", "/api/v1/managers", json: Self.roster)
        let first = try makeModel(hub)
        await first.refreshManagerRoster("")
        first.selectAssistantManager("m-1")

        // The dedicated roster file is written synchronously with the read and the pick, with no flushSnapshot.
        #expect(FileManager.default.fileExists(atPath: rosterFile.path), "the roster was not persisted on read")
        let stored = try #require(storedRosters())
        #expect(stored[""]?.defaultID == "assistant")
        #expect(stored[""]?.managers.map(\.id) == ["assistant", "m-1", "m-2"])
        #expect(AssistantPickStore.load(folder: folder) == ["": "m-1"])

        // The minute-throttled full snapshot has not run yet: killing the app two seconds in leaves it without managers.
        let snapshot = StateCache.load(AppModel.snapshotName(""), as: AppModel.DevSnapshot.self, in: folder)
        #expect(snapshot?.managers == nil, "the roster only reached the throttled snapshot")

        try await keepTodos(first, manager: "m-1")

        // Killed within two seconds: a fresh process on the same folder, offline (no roster request is made).
        let next = try restartOffline()
        await next.waitForSnapshotRestore()
        #expect(next.managerRosters[""]?.defaultID == "assistant", "the roster did not survive the quick kill")
        #expect(next.assistantManagerID == "m-1")
        #expect(next.currentAssistant?.id == "m-1", "the shown assistant could not be resolved offline")

        next.keptTodos.warm()
        await next.keptTodos.warmed()
        let key = scope(manager: "m-1")
        let page = try #require(next.keptTodos.page(for: key), "the Personal To-dos list was not restored offline")
        #expect(page.manager == TaskManagerID("m-1"))
        #expect(page.page.items.map(\.title) == ["Buy coffee beans"])
    }

    @Test func switchingAssistantPersistsThePickImmediatelyAndRosterStays() async throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        let hub = FakeHub()
        hub.on("GET", "/api/v1/managers", json: Self.roster)
        let model = try makeModel(hub)
        await model.refreshManagerRoster("")
        model.selectAssistantManager("m-1")
        #expect(AssistantPickStore.load(folder: folder) == ["": "m-1"])

        model.selectAssistantManager("m-2")
        #expect(AssistantPickStore.load(folder: folder) == ["": "m-2"], "the switch was not saved at once")
        let next = try restartOffline()
        await next.waitForSnapshotRestore()
        #expect(next.assistantManagerID == "m-2" && next.currentAssistant?.id == "m-2")
    }

    @Test func rostersAreIsolatedPerHubGroup() async throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = try makeModel(FakeHub())
        model.managerRosters[""] = try roster()
        model.managerRosters["g1"] = try roster(Self.oneManager)

        let stored = try #require(storedRosters())
        #expect(Set(stored.keys) == ["", "g1"])
        #expect(stored[""]?.managers.count == 3)
        #expect(stored["g1"]?.defaultID == "assistant")

        // Removing one group rewrites the file without it, leaving the other hub's roster untouched.
        model.managerRosters["g1"] = nil
        let after = try #require(storedRosters())
        #expect(Set(after.keys) == [""])
        #expect(after[""]?.managers.map(\.id) == ["assistant", "m-1", "m-2"])
    }

    @Test func anIdenticalRosterDoesNotWriteAgain() async throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = try makeModel(FakeHub())
        let roster = try roster()

        model.managerRosters[""] = roster
        let writes = model.rosterPersistWritesForTests
        #expect(writes == 1, "the first read persists once")

        // The same roster read or pushed again must not rewrite the file.
        model.managerRosters[""] = roster
        model.managerRosters[""] = roster
        #expect(model.rosterPersistWritesForTests == writes, "an identical roster was written again")
        #expect(storedRosters()?[""]?.managers.count == 3)
    }

    private func pairedModel(groups: [String] = [""]) throws -> AppModel {
        let hubs = groups.map { group -> PairedHub in
            let config = ServerConfig(
                url: URL(string: "https://hub-\(group.isEmpty ? "default" : group).example.com")!,
                token: "token-\(group.isEmpty ? "default" : group)")
            return group.isEmpty ? PairedHub(config: config) : PairedHub(config: config, group: group)
        }
        let registry = HubRegistry(hubs: hubs)
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        model.saveRegistryForTests = { _ in }
        return model
    }

    @Test func aSnapshotWrittenBeforeTheDedicatedStoreIsCompatibleAndDoesNotOverrideIt() async throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        // An older launch only ever wrote the roster inside its full snapshot.
        let legacy = AppModel.DevSnapshot(
            machines: [], sessions: [], interactions: [], assistant: nil,
            managers: try roster().managers, defaultManager: "assistant")
        let snapshotName = AppModel.snapshotName("")
        await Task.detached { StateCache.saveNow(snapshotName, legacy, in: folder) }.value

        let model = try pairedModel()
        await model.waitForSnapshotRestore()
        #expect(model.managerRosters[""]?.managers.map(\.id) == ["assistant", "m-1", "m-2"],
                "the legacy snapshot roster is restored")
        #expect(storedRosters()?[""]?.managers.count == 3, "the restored roster joins the immediate store")

        // A newer dedicated store wins over a stale snapshot that names the full old list again.
        model.managerRosters[""] = try roster(Self.oneManager)
        let staleSnapshot = AppModel.DevSnapshot(
            machines: [], sessions: [], interactions: [], assistant: nil,
            managers: try roster().managers, defaultManager: "assistant")
        await Task.detached { StateCache.saveNow(snapshotName, staleSnapshot, in: folder) }.value

        let next = try pairedModel()
        await next.waitForSnapshotRestore()
        #expect(next.managerRosters[""]?.managers.count == 1,
                "the stale snapshot must not overwrite the immediate store")
    }

    @Test func unpairClearsThePersistedRosterAndPickForEveryGroup() async throws {
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = try pairedModel(groups: ["", "second"])
        model.managerRosters[""] = try roster()
        model.managerRosters["second"] = try roster(Self.oneManager)
        model.selectAssistantManager("m-1")
        #expect(storedRosters()?.keys.contains("second") == true, "the roster was not saved before unpair")

        model.unpair()
        await CacheWrites.drain()

        #expect(model.managerRosters.isEmpty)
        #expect(model.assistantPicks.isEmpty)
        let stored = storedRosters() ?? [:]
        #expect(stored.isEmpty, "the roster outlived Disconnect and Forget Hub")
        #expect(AssistantPickStore.load(folder: folder).isEmpty, "the picked assistant outlived unpair")
        for name in ["", "second"].map(AppModel.snapshotName) {
            #expect(StateCache.load(name, as: AppModel.DevSnapshot.self, in: folder) == nil)
        }
    }
}

#endif
