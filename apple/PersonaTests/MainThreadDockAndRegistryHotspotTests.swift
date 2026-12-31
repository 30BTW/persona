import Foundation
import Observation
import Testing
@testable import Persona
import PersonaWire

/// Regression tests for iOS main-thread hotspots in `TasksStore.interactions(_:)`,
/// `ActionBarModel` / `AssistantActionBar` / `QuestionDock` dock-card caching, and
/// `SessionRegistry` high/low-watermark batch eviction.
@MainActor @Suite(.serialized)
struct MainThreadDockAndRegistryHotspotTests {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)

    private func iso(_ minutesAgo: Double) -> String {
        (now - minutesAgo * 60).formatted(.iso8601)
    }

    private func decode<T: Decodable>(_ json: [String: Any]) throws -> T {
        try JSON.decoder.decode(T.self, from: JSONSerialization.data(withJSONObject: json))
    }

    private func makeSession(
        group: String = "",
        machineID: String = "mac",
        sessionID: String,
        state: String = "working",
        lastText: String = "step 1",
        manager: String? = nil,
        canApprove: Bool = true,
        canAttach: Bool = false
    ) throws -> Session {
        var payload: [String: Any] = [
            "machine_id": machineID,
            "session_id": sessionID,
            "title": "Agent \(sessionID)",
            "cwd": "/work",
            "status": state == "working" ? "working" : (state == "needs_you" ? "blocked" : "idle"),
            "state": state,
            "last_text": lastText,
            "updated_at": iso(1),
            "capabilities": [
                "read": true,
                "send": true,
                "approve": canApprove,
                "attach": canAttach,
            ],
        ]
        if canAttach {
            payload["source_kind"] = "codex_app_server"
            payload["agent"] = "codex"
        }
        if let manager { payload["manager"] = manager }
        var session: Session = try decode(payload)
        session.group = group
        return session
    }

    private func makeTodo(
        id: String,
        title: String? = nil,
        origin: String = "main",
        agentSessionID: String? = nil,
        machineID: String = "mac",
        manager: String? = nil,
        done: Bool = false,
        at minutesAgo: Double = 10
    ) throws -> TodoItem {
        var payload: [String: Any] = [
            "id": id,
            "title": title ?? "Task \(id)",
            "origin": origin,
            "created_at": iso(minutesAgo),
            "updated_at": iso(minutesAgo),
        ]
        if let agentSessionID {
            payload["agents"] = [[
                "machine_id": machineID,
                "session_id": agentSessionID,
                "linked_at": iso(minutesAgo),
            ]]
        }
        if let manager { payload["manager"] = manager }
        if done { payload["done_at"] = iso(1) }
        return try decode(payload)
    }

    private func makeInteraction(
        id: String,
        group: String = "",
        machineID: String = "mac",
        sessionID: String,
        kind: String = "question",
        manager: String? = nil,
        delegating: Bool = false,
        terminalOnly: Bool = false,
        at minutesAgo: Double = 2
    ) throws -> Interaction {
        var payload: [String: Any] = [
            "id": id,
            "machine_id": machineID,
            "session_id": sessionID,
            "kind": kind,
            "created_at": iso(minutesAgo),
            "delegating": delegating,
            "terminal_only": terminalOnly,
        ]
        if let manager { payload["manager"] = manager }
        if kind == "question" {
            payload["questions"] = [[
                "question": "Continue?",
                "options": [["label": "Yes"], ["label": "No"]],
            ]]
        } else if kind == "screen" {
            payload["agent"] = "codex"
            payload["screen"] = "Review hooks"
            payload["dialog"] = [
                "question": "Review hooks",
                "options": [["key": "1", "label": "Review", "keys": ["1"]]],
                "rev": "rev1",
            ]
        }
        var interaction: Interaction = try decode(payload)
        interaction.group = group
        return interaction
    }

    private func makeModel(_ name: String) -> (AppModel, URL) {
        let dir = FileManager.default.temporaryDirectory.appending(path: "hotspot-\(name)-\(UUID().uuidString)")
        let model = AppModel(stateFolder: dir)
        model.forgetRestoredForTests()
        return (model, dir)
    }

    private func settle(_ model: ActionBarModel) async throws {
        for _ in 0..<400 {
            for _ in 0..<20 { await Task.yield() }
            if model.idle { return }
            try await Task.sleep(for: .milliseconds(5))
        }
        Issue.record("ActionBarModel did not settle")
    }

    // MARK: 1. TasksStore.interactions(_:)

    @Test func tasksStoreInteractionsEarlyReturnsWithoutAllocatingOrObservingSessionLineCells() throws {
        let (model, dir) = makeModel("tasks-interactions-empty")
        defer { try? FileManager.default.removeItem(at: dir) }

        let ref = MachineRef(group: "", id: "mac")
        let sessions = try (0..<12).map { try makeSession(sessionID: "s\($0)") }
        model.applySessions([ref: sessions])

        let todos = try (0..<12).map { try makeTodo(id: "t\($0)", agentSessionID: "s\($0)", done: $0 >= 6) }
        let todoStore = TodoStore(cachedTodos: todos, cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore, toast: { _ in })

        var invalidated = 0
        withObservationTracking {
            for todo in todos {
                #expect(store.interactions(todo, model: model).isEmpty)
            }
        } onChange: {
            MainActor.assumeIsolated { invalidated += 1 }
        }

        // Calling interactions(_:) across all tasks must not allocate sessionLineCells or sessionCells.
        let counts = model.cellCacheCountsForTests
        #expect(counts.sessionLine == 0)
        #expect(counts.session == 0)

        // Mutating a session's last line must not invalidate observers of interactions(_:).
        var updated = sessions[0]
        updated.lastText = "step 2"
        updated.rev = 2
        model.applySessions([ref: [updated] + sessions.dropFirst()])
        #expect(invalidated == 0)
    }

    @Test func tasksStoreInteractionsMatchesActiveAgentsWithoutTouchingSessionLineCells() throws {
        let (model, dir) = makeModel("tasks-interactions-match")
        defer { try? FileManager.default.removeItem(at: dir) }

        let ref = MachineRef(group: "", id: "mac")
        let s1 = try makeSession(sessionID: "agent-1", manager: "assistant")
        let s2 = try makeSession(sessionID: "agent-2", manager: "m-second")
        model.applySessions([ref: [s1, s2]])

        let rosterJSON = #"""
        {"default":"assistant","managers":[
          {"id":"assistant","name":"Primary","online":true,"default":true,"builtin":true},
          {"id":"m-second","name":"Secondary","online":true}]}
        """#
        model.managerRosters[""] = ManagerRoster(try JSON.decoder.decode(APIClient.ManagerList.self, from: Data(rosterJSON.utf8)))

        let ix1 = try makeInteraction(id: "ix-1", sessionID: "agent-1", manager: nil)
        let ix2 = try makeInteraction(id: "ix-2", sessionID: "agent-2", manager: "m-second")
        model.interactionStore.interactions[ix1.uid] = ix1
        model.interactionStore.interactions[ix2.uid] = ix2

        let t1 = try makeTodo(id: "t1", agentSessionID: "agent-1", manager: "assistant")
        let tWrongManager = try makeTodo(id: "t2", agentSessionID: "agent-2", manager: "assistant")
        let tNoAgents = try makeTodo(id: "t3", agentSessionID: nil, manager: "assistant")
        let todoStore = TodoStore(cachedTodos: [t1, tWrongManager, tNoAgents], cacheWriter: nil, hubListChanged: {})
        let store = TasksStore(todoStore: todoStore, toast: { _ in })

        var invalidated = 0
        let matched = withObservationTracking {
            let m1 = store.interactions(t1, model: model)
            #expect(store.interactions(tWrongManager, model: model).isEmpty)
            #expect(store.interactions(tNoAgents, model: model).isEmpty)
            return m1
        } onChange: {
            MainActor.assumeIsolated { invalidated += 1 }
        }

        #expect(matched.map(\.id) == ["ix-1"])
        #expect(model.cellCacheCountsForTests.sessionLine == 0)
        #expect(model.cellCacheCountsForTests.session == 0)

        // Updating session line text on agent-1 must not invalidate interactions(_:).
        var stepped = s1
        stepped.lastText = "step 9"
        stepped.rev = 9
        model.applySessions([ref: [stepped, s2]])
        #expect(invalidated == 0)
    }

    // MARK: 2. ActionBarModel / QuestionDock / AssistantActionBar isolation & sync

    @MainActor @Observable final class DockSource {
        var todos: [TodoItem] = []
        var sessions: [String: [Session]] = [:]
        var interactions: [Interaction] = []
        var interactionSessions: [SessionKey: Session] = [:]
    }

    @Test func actionBarModelCachesTaskDockCardsAndIsolatesUnrelatedUpdates() async throws {
        let source = DockSource()
        let taskA = try makeTodo(id: "t-a", title: "Deploy service", origin: "main", agentSessionID: "w-a", at: 20)
        let taskB = try makeTodo(id: "t-b", title: "Run audit", origin: "main", agentSessionID: "w-b", at: 10)
        let otherConvTask = try makeTodo(id: "t-other", title: "Other chat", origin: "other", agentSessionID: "w-other", at: 5)
        source.todos = [taskA, taskB, otherConvTask]

        var gatherCount = 0
        let model = ActionBarModel { [self] in
            gatherCount += 1
            return ActionBarInputs(
                conversation: "main",
                main: "main",
                group: "",
                isMain: true,
                todos: Dictionary(uniqueKeysWithValues: source.todos.map { ($0.id, $0) }),
                sessions: source.sessions,
                interactions: source.interactions,
                interactionSessions: source.interactionSessions,
                plans: [:],
                feed: [],
                now: now,
                restored: [:],
                going: [],
                views: [:],
                superseded: nil,
                waitingMessages: [],
                hiddenDecisions: [],
                asks: [],
                groupsNeedsYou: false,
                titles: [:],
                summary: nil
            )
        }

        // First draw: QuestionDock and AssistantActionBar share one computed ActionTrayContent.
        model.appeared()
        let initialDockCards = model.currentTaskDockCards()
        let initialContent = model.current()
        #expect(initialDockCards.isEmpty)
        #expect(initialContent.taskDockCards.isEmpty)
        #expect(gatherCount == 1, "QuestionDock and AssistantActionBar must share the first computation")
        try await settle(model)

        // Unrelated todo updates (changing Running/Finished counts, not dock cards) must NOT invalidate QuestionDock.
        var dockInvalidations = 0
        withObservationTracking {
            _ = model.currentTaskDockCards()
        } onChange: {
            MainActor.assumeIsolated { dockInvalidations += 1 }
        }
        let revisionBefore = model.revision
        let dockRevisionBefore = model.taskDockRevision

        source.todos[1] = try makeTodo(id: "t-b", title: "Run audit", origin: "main", agentSessionID: "w-b", done: true, at: 10)
        try await settle(model)
        #expect(model.revision > revisionBefore, "action bar counts updated")
        #expect(model.taskDockRevision == dockRevisionBefore, "taskDockRevision stays stable when dock cards are unchanged")
        #expect(dockInvalidations == 0, "QuestionDock must not redraw on unrelated todo updates")

        // Adding a task interaction updates both action bar and QuestionDock, preserving answerability and ordering.
        let unjoined = try makeSession(sessionID: "w-a", state: "needs_you", canApprove: false, canAttach: true)
        let ixTask = try makeInteraction(id: "ix-task", sessionID: "w-a", kind: "permission", at: 3)
        let ixHeld = try makeInteraction(id: "ix-held", sessionID: "w-a", kind: "permission", delegating: true, at: 4)
        let ixOtherConv = try makeInteraction(id: "ix-other", sessionID: "w-other", kind: "question", at: 1)

        source.interactionSessions = [unjoined.key: unjoined]
        source.interactions = [ixTask, ixHeld, ixOtherConv]
        try await settle(model)

        #expect(model.taskDockRevision == dockRevisionBefore + 1)
        let taskCards = model.currentTaskDockCards()
        #expect(taskCards.map(\.id) == ["ix-task"])
        #expect(taskCards[0].task)
        #expect(taskCards[0].from == "Deploy service")
        #expect(!taskCards[0].enabled)
        #expect(taskCards[0].blocked == .attach)

        // Verify QuestionDockState sync, own-card precedence, and badge counts stay identical across bar and dock.
        let ownIx = try makeInteraction(id: "ix-own", sessionID: "main", kind: "question", at: 1)
        let ownCard = DockCard.resolve(interaction: ownIx, session: nil, from: nil, task: false)
        let mergedCards = QuestionDock.mergeCards(own: [ownCard], taskCards: taskCards)
        let mergedIDs = QuestionDock.mergedIDs(own: [ownCard], taskCards: taskCards)
        #expect(mergedIDs == ["ix-own", "ix-task"])
        #expect(mergedCards.map(\.id) == mergedIDs)

        let dockState = QuestionDockState()
        dockState.syncCards(mergedIDs, conversation: "main")
        #expect(dockState.showing(mergedIDs))
        dockState.fold(mergedIDs)
        #expect(QuestionDockLogic.arrived(mergedIDs, seen: dockState.seen) == 0)

        // Clearing interactions removes task dock cards and bumps taskDockRevision.
        source.interactions = []
        source.interactionSessions = [:]
        try await settle(model)
        #expect(model.currentTaskDockCards().isEmpty)
        #expect(QuestionDock.mergedIDs(own: [ownCard], taskCards: model.currentTaskDockCards()) == ["ix-own"])
    }

    @Test func questionDockCardsEarlyReturnsWithoutObservingTodoStoreWhenNoPendingInteractions() throws {
        let (model, dir) = makeModel("question-dock-empty-pending")
        defer { try? FileManager.default.removeItem(at: dir) }

        let todo = try makeTodo(id: "t1", origin: "main", agentSessionID: "w1")
        let todoStore = TodoStore(cachedTodos: [todo], cacheWriter: nil, hubListChanged: {})
        let tasksStore = TasksStore(todoStore: todoStore, toast: { _ in })

        var invalidated = 0
        let cards = withObservationTracking {
            QuestionDock.cards(own: [], conversation: "main", store: tasksStore, model: model)
        } onChange: {
            MainActor.assumeIsolated { invalidated += 1 }
        }
        #expect(cards.isEmpty)

        // Mutating TodoStore when no pending interactions exist must not invalidate the empty fast path.
        let added = try makeTodo(id: "t2", origin: "main", agentSessionID: "w2")
        todoStore.apply([todo, added])
        #expect(invalidated == 0)
    }

    @Test func actionBarAndQuestionDockBodiesDoNotCallQuestionDockCardsDirectly() throws {
        let appleRoot = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let actionBarSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Assistant/Tasks/AssistantActionBar.swift"),
            encoding: .utf8
        )
        let questionDockSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Chat/QuestionDock.swift"),
            encoding: .utf8
        )
        #expect(!actionBarSource.contains("QuestionDock.cards("))
        #expect(!questionDockSource.contains("Self.cards(own:"))
    }

    // MARK: 3. SessionRegistry high/low-water hysteresis eviction

    @Test func sessionRegistryHysteresisTrimsInBatchesAndPreservesEvictionOrder() throws {
        let registry = SessionRegistry()
        registry.cellCacheLimit = 64

        let protectedKey = SessionKey(group: "g1", machineID: "mac", sessionID: "protected")
        let liveKeys = (0..<30).map { SessionKey(group: "g1", machineID: "mac", sessionID: "live-\($0)") }
        let deadKeys = (0..<50).map { SessionKey(group: "g1", machineID: "mac", sessionID: "dead-\($0)") }

        registry.index[protectedKey] = try makeSession(group: "g1", sessionID: "protected")
        for key in liveKeys {
            registry.index[key] = try makeSession(group: "g1", sessionID: key.sessionID)
        }

        // Fill up to high-water mark (64): 1 protected + 30 live + 33 dead = 64 cells, 0 trims.
        _ = registry.session(protectedKey, protected: { [protectedKey] })
        for key in liveKeys {
            _ = registry.session(key, protected: { [protectedKey] })
        }
        for key in deadKeys.prefix(33) {
            _ = registry.session(key, protected: { [protectedKey] })
        }
        #expect(registry.cellCountsForTests.session == 64)
        #expect(registry.trimRunsForTests == 0)
        #expect(registry.trimSortRunsForTests == 0)

        // 65th distinct insert breaches high-water (64) and evicts a batch down to low-water (48 = 64 - 16).
        // Dead keys (oldest uses first) must be evicted before any live or protected keys.
        _ = registry.session(deadKeys[33], protected: { [protectedKey] })
        #expect(registry.cellCountsForTests.session == 48)
        #expect(registry.trimRunsForTests == 1)
        #expect(registry.trimSortRunsForTests == 1)

        // Next 16 distinct inserts (49...64) must NOT trigger any trim or sort!
        let trimsAfterFirstBatch = registry.trimRunsForTests
        let sortsAfterFirstBatch = registry.trimSortRunsForTests
        for key in deadKeys[34..<50] {
            _ = registry.session(key, protected: { [protectedKey] })
        }
        #expect(registry.cellCountsForTests.session == 64)
        #expect(registry.trimRunsForTests == trimsAfterFirstBatch)
        #expect(registry.trimSortRunsForTests == sortsAfterFirstBatch)

        // Burst of 128 more distinct inserts triggers at most 8 batch trims (128 / 16), never 128 per-insert sorts.
        for i in 0..<128 {
            let key = SessionKey(group: "g1", machineID: "mac", sessionID: "burst-\(i)")
            _ = registry.session(key, protected: { [protectedKey] })
            #expect(registry.cellCountsForTests.session <= 64)
        }
        #expect(registry.trimRunsForTests <= 9)
        #expect(registry.trimSortRunsForTests <= 9)

        // Protected key survived the entire burst; pruneInactive clears all non-protected keys without sorting.
        let sortsBeforePrune = registry.trimSortRunsForTests
        registry.pruneInactive(protected: [protectedKey])
        #expect(registry.cellCountsForTests.session == 1)
        #expect(registry.trimSortRunsForTests == sortsBeforePrune)
    }

    @Test func sessionRegistryEvictsDeadBeforeLiveAndOldestLiveFirst() throws {
        let registry = SessionRegistry()
        registry.cellCacheLimit = 4 // low-water = 3

        let protectedKey = SessionKey(group: "g1", machineID: "mac", sessionID: "prot")
        let liveOld = SessionKey(group: "g1", machineID: "mac", sessionID: "live-old")
        let liveNew = SessionKey(group: "g1", machineID: "mac", sessionID: "live-new")
        let deadOld = SessionKey(group: "g1", machineID: "mac", sessionID: "dead-old")
        let newest = SessionKey(group: "g1", machineID: "mac", sessionID: "newest")

        for key in [protectedKey, liveOld, liveNew, newest] {
            registry.index[key] = try makeSession(group: "g1", sessionID: key.sessionID)
        }

        // Insert order establishes LRU ticks: prot (1), liveOld (2), liveNew (3), deadOld (4).
        _ = registry.session(protectedKey, protected: { [protectedKey] })
        _ = registry.session(liveOld, protected: { [protectedKey] })
        _ = registry.session(liveNew, protected: { [protectedKey] })
        _ = registry.session(deadOld, protected: { [protectedKey] })
        #expect(registry.cellCountsForTests.session == 4)

        // Inserting `newest` (5th) breaches limit=4 and evicts 2 entries down to low-water=3:
        // must evict `deadOld` (non-live) AND `liveOld` (oldest live), keeping `prot`, `liveNew`, `newest`.
        _ = registry.session(newest, protected: { [protectedKey] })
        #expect(registry.cellCountsForTests.session == 3)

        // Accessing `liveNew` and `protectedKey` hits cache (count stays 3); accessing evicted `liveOld` misses (count becomes 4).
        _ = registry.session(protectedKey, protected: { [protectedKey] })
        _ = registry.session(liveNew, protected: { [protectedKey] })
        #expect(registry.cellCountsForTests.session == 3)
        _ = registry.session(liveOld, protected: { [protectedKey] })
        #expect(registry.cellCountsForTests.session == 4)
    }
}
