import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Verifies cold-start decoupling between `AppModel.countBadges()` / `watchMutes()` and `TodoStore.shared`,
/// as well as off-main-actor `TodoStore` disk hydration for `todo-items` and `todo-view`.
@MainActor struct TodoStoreAsyncHydrationTests {
    @Test func diskCacheHydratesAsynchronouslyWithTodosQuietAndViews() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("todo-async-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }

        let quietTodo = TodoItem(
            id: "t-quiet",
            title: "Quiet task",
            agents: [.init(machineID: "box", sessionID: "s1")],
            quiet: true
        )
        let normalTodo = TodoItem(id: "t-normal", title: "Normal task")
        StateCache.saveNow("todo-items", [quietTodo, normalTodo], in: folder)

        let summary = TodoSummary(phase: TodoPhase.working, section: TodoListSection.working, reason: TodoReason.agentRunning, rank: 0)
        let counts = TodoCounts(open: 2, needsYou: 0, inProgress: 1, sections: TodoCountsSections(working: 1))
        let viewCache = TodoViewCache(views: ["t-normal": summary], counts: counts)
        StateCache.saveNow(TodoStore.viewStateName, viewCache, in: folder)

        var v1 = TodoStore.V1.on(cache: nil)
        v1.loadCacheAsync = { dir in StateCache.load(TodoStore.viewStateName, as: TodoViewCache.self, in: dir) }

        let store = TodoStore(cachedTodos: nil, cacheFolder: folder, cacheWriter: nil, hubListChanged: {}, v1: v1)
        defer { store.forget() }

        #expect(!store.isDiskCacheLoaded)
        #expect(store.todos.isEmpty)

        await store.waitForDiskCacheLoad()

        #expect(store.isDiskCacheLoaded)
        #expect(store.todos.map(\.id) == ["t-quiet", "t-normal"])
        #expect(store.byID["t-quiet"]?.title == "Quiet task")
        #expect(store.quiet.todos == ["t-quiet"])
        #expect(store.quiet.covers(machine: "box", session: "s1"))
        #expect(store.viewsRead)
        #expect(store.views["t-normal"] == summary)
        #expect(store.counts == counts)
    }

    @Test func lateDiskHydrationDoesNotOverwriteNewerLiveRefreshOrForget() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("todo-race-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }

        StateCache.saveNow("todo-items", [TodoItem(id: "stale", title: "Stale disk")], in: folder)

        // 1. Live hub refresh wins over disk cache.
        let liveStore = TodoStore(cachedTodos: nil, cacheFolder: folder, cacheWriter: nil, hubListChanged: {}, v1: .on(cache: nil))
        defer { liveStore.forget() }
        let hub = FakeHub()
        hub.on("GET", "/api/v1/todos", json: #"{"todos":[{"id":"live","title":"Live"}]}"#)
        await liveStore.refresh(api: hub.client)
        await liveStore.waitForDiskCacheLoad()
        #expect(liveStore.todos.map(\.id) == ["live"])

        // 2. Forget wins over disk cache.
        let forgotten = TodoStore(cachedTodos: nil, cacheFolder: folder, cacheWriter: nil, hubListChanged: {}, v1: .on(cache: nil))
        forgotten.forget()
        await forgotten.waitForDiskCacheLoad()
        #expect(forgotten.todos.isEmpty)
    }

    @Test func appModelCountBadgesAndWatchMutesDoNotInstantiateTodoStoreShared() async throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("appmodel-todo-decouple-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }

        let alreadyInstantiated = TodoStore.hasSharedInstance
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.countBadges()
        _ = model.isQuiet(SessionKey(group: "", machineID: "box", sessionID: "s1"))

        if !alreadyInstantiated {
            #expect(!TodoStore.hasSharedInstance, "countBadges()/watchMutes()/isQuiet() must not force TodoStore.shared init")
        }
    }
}
