import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Unit tests for `TaskNavigationRouter`, `TasksStore.directAgentKey`, and sidebar direction subtask routing.
@MainActor
struct TaskNavigationRouterTests {
    private func decodeTodo(_ json: String) throws -> TodoItem {
        try JSON.decoder.decode(TodoItem.self, from: Data(json.utf8))
    }

    private func decodeSession(machineID: String, sessionID: String, state: String, updated: TimeInterval) throws -> Session {
        var s = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: [
            "machine_id": machineID,
            "session_id": sessionID,
            "status": state == "working" ? "working" : "idle",
            "state": state,
        ]))
        s.updatedAt = Date(timeIntervalSince1970: updated)
        return s
    }

    @Test func openTaskAndAgentInDetailModeUpdateHasPendingDetailAndClearDetailResetsBoth() {
        let router = TaskNavigationRouter(pushesDirectAgent: false, resolveDirectAgent: { _ in nil })
        #expect(!router.hasPendingDetail)

        router.openTask("todo-1")
        #expect(router.detailTask == "todo-1")
        #expect(router.detailTaskAgent == nil)
        #expect(router.hasPendingDetail)

        let agent = SessionKey(group: "hub", machineID: "m1", sessionID: "s1")
        router.openAgent(agent)
        #expect(router.detailTask == nil)
        #expect(router.detailAgent == agent)
        #expect(router.hasPendingDetail)

        router.clearDetail()
        #expect(router.detailTask == nil)
        #expect(router.detailTaskAgent == nil)
        #expect(router.detailAgent == nil)
        #expect(!router.hasPendingDetail)
    }

    @Test func openTaskOnIOSPushesFullAgentWhenEligibleAndFallsBackWithoutAgent() {
        let agent = SessionKey(group: "hub", machineID: "m1", sessionID: "s-active")
        let router = TaskNavigationRouter(pushesDirectAgent: true) { id in
            id == "todo-active" ? agent : nil
        }

        // Subtask with active Agent pushes full-screen Agent page directly (no TaskDetailSheet wrapper).
        router.detailTask = "stale-task"
        router.openTask("todo-active")
        #expect(router.fullAgent == agent)
        #expect(router.detailTask == nil)
        #expect(router.detailAgent == nil)
        #expect(!router.hasPendingDetail)

        // Direct property assignment from conversation views (`detailTask = id`) also routes through `openTask`.
        router.detailTask = "todo-active"
        #expect(router.fullAgent == agent)
        #expect(router.detailTask == nil)
        #expect(!router.hasPendingDetail)

        // Direct property assignment (`detailAgent = key`) also routes through `openAgent` on iOS.
        let standalone = SessionKey(group: "hub", machineID: "m1", sessionID: "s-direct-prop")
        router.detailAgent = standalone
        #expect(router.fullAgent == standalone)
        #expect(router.detailAgent == nil)
        #expect(!router.hasPendingDetail)

        // Task without eligible Agent (user_check, starting, failed start, manual) falls back to detailTask.
        router.openTask("todo-fallback")
        #expect(router.fullAgent == nil)
        #expect(router.detailTask == "todo-fallback")
        #expect(router.detailAgent == nil)
        #expect(router.hasPendingDetail)

        // DEBUG `-showTaskDetail` bypasses direct-Agent promotion via `openTaskDetailDirectly`.
        router.openTaskDetailDirectly("todo-active")
        #expect(router.fullAgent == nil)
        #expect(router.detailTask == "todo-active")
        #expect(router.hasPendingDetail)
    }

    @Test func openStandaloneAgentOnIOSPushesFullAgentDirectly() {
        let agent = SessionKey(group: "hub", machineID: "m1", sessionID: "s-standalone")
        let router = TaskNavigationRouter(pushesDirectAgent: true, resolveDirectAgent: { _ in nil })
        router.detailTask = "stale"

        router.openAgent(agent)
        #expect(router.fullAgent == agent)
        #expect(router.detailTask == nil)
        #expect(router.detailAgent == nil)
        #expect(!router.hasPendingDetail)
    }

    @Test func clearTaskIfShowingOnlyClearsMatchingTaskID() {
        let router = TaskNavigationRouter(pushesDirectAgent: true, resolveDirectAgent: { _ in nil })
        router.openTask("todo-keep")
        router.clearTaskIfShowing("todo-other")
        #expect(router.detailTask == "todo-keep")

        router.clearTaskIfShowing("todo-keep")
        #expect(router.detailTask == nil)
    }

    @Test func deferAfterBoardIsMutuallyExclusiveAndPromotesDirectAgentOnIOS() {
        let agent = SessionKey(group: "hub", machineID: "m1", sessionID: "s2")
        let router = TaskNavigationRouter(pushesDirectAgent: true, resolveDirectAgent: { _ in nil })

        router.openBoard()
        #expect(router.showBoard)

        router.deferTaskAfterBoard("todo-board")
        #expect(!router.showBoard)
        #expect(router.openAfterBoard == "todo-board")
        #expect(router.openAgentAfterBoard == nil)

        router.deferAgentAfterBoard(agent)
        #expect(!router.showBoard)
        #expect(router.openAfterBoard == nil)
        #expect(router.openAgentAfterBoard == agent)

        router.promoteAfterBoardDismissal()
        #expect(router.openAfterBoard == nil)
        #expect(router.openAgentAfterBoard == nil)
        #expect(router.detailTask == nil)
        #expect(router.detailAgent == nil)
        #expect(router.fullAgent == agent)
    }

    @Test func deferTaskAfterBoardPromotesFullAgentWhenEligibleElseDetailTask() {
        let agent = SessionKey(group: "hub", machineID: "m1", sessionID: "s-board")
        let router = TaskNavigationRouter(pushesDirectAgent: true) { id in
            id == "todo-with-agent" ? agent : nil
        }

        router.openBoard()
        router.deferTaskAfterBoard("todo-with-agent")
        router.promoteAfterBoardDismissal()
        #expect(router.openAfterBoard == nil)
        #expect(router.fullAgent == agent)
        #expect(router.detailTask == nil)

        router.openBoard()
        router.deferTaskAfterBoard("todo-no-agent")
        router.promoteAfterBoardDismissal()
        #expect(router.openAfterBoard == nil)
        #expect(router.fullAgent == nil)
        #expect(router.detailTask == "todo-no-agent")
        #expect(router.detailTaskAgent == nil)
    }

    @Test func deferAfterBoardInDetailModePromotesDetailSlots() {
        let agent = SessionKey(group: "hub", machineID: "m1", sessionID: "s-mac")
        let router = TaskNavigationRouter(pushesDirectAgent: false, resolveDirectAgent: { _ in agent })

        router.openBoard()
        router.deferTaskAfterBoard("todo-mac")
        router.promoteAfterBoardDismissal()
        #expect(router.detailTask == "todo-mac")
        #expect(router.fullAgent == nil)

        router.openBoard()
        router.deferAgentAfterBoard(agent)
        router.promoteAfterBoardDismissal()
        #expect(router.detailAgent == agent)
        #expect(router.fullAgent == nil)
    }

    @Test func trayRequestConsumesOnlyMatchingConversationAtomically() {
        let router = TaskNavigationRouter(resolveDirectAgent: { _ in nil })
        router.requestTray(.running, conversation: "conv-a")

        #expect(router.takeTrayRequest(for: "conv-b") == nil)
        #expect(router.trayRequest?.conversation == "conv-a")
        #expect(router.trayRequest?.tray == .running)

        #expect(router.takeTrayRequest(for: "conv-a") == .running)
        #expect(router.trayRequest == nil)
        #expect(router.takeTrayRequest(for: "conv-a") == nil)
    }

    @Test func expandAndTakeFullAgentConsumeOneShotRouteAtomically() {
        let router = TaskNavigationRouter(resolveDirectAgent: { _ in nil })
        let agent = SessionKey(group: "hub", machineID: "m1", sessionID: "s3")
        router.openDispatchedTask("todo-dispatch", agent: agent, pushAgent: false)
        #expect(router.detailTask == "todo-dispatch")
        #expect(router.detailTaskAgent == agent)

        router.expand(agent)
        #expect(router.detailTask == nil)
        #expect(router.detailTaskAgent == nil)
        #expect(router.detailAgent == nil)
        #expect(router.fullAgent == agent)

        #expect(router.takeFullAgent() == agent)
        #expect(router.fullAgent == nil)
        #expect(router.takeFullAgent() == nil)
    }

    @Test func openDispatchedTaskAndTakeDetailPreserveSemantics() {
        let router = TaskNavigationRouter(resolveDirectAgent: { _ in nil })
        let key = SessionKey(group: "hub", machineID: "m1", sessionID: "s4")

        router.openDispatchedTask("todo-d", agent: key, pushAgent: false)
        #expect(router.takeDetail() == TaskDetailRoute(todo: "todo-d", taskAgent: key))
        #expect(!router.hasPendingDetail)
        #expect(router.takeDetail() == nil)

        router.openDispatchedTask("todo-d2", agent: key, pushAgent: true)
        #expect(router.fullAgent == key)
        #expect(!router.hasPendingDetail)

        router.openDispatchedTask("todo-no-agent", agent: nil, pushAgent: true)
        #expect(router.fullAgent == nil)
        #expect(router.detailTask == "todo-no-agent")
        #expect(router.detailTaskAgent == nil)
    }

    @Test func resetClearsEveryNavigationSlotIncludingTrayRequest() {
        let router = TaskNavigationRouter(pushesDirectAgent: false, resolveDirectAgent: { _ in nil })
        let key = SessionKey(group: "hub", machineID: "m1", sessionID: "s5")
        router.openDispatchedTask("todo-r", agent: key, pushAgent: false)
        router.openAgent(key)
        router.fullAgent = key
        router.showBoard = true
        router.openAfterBoard = "todo-b"
        router.openAgentAfterBoard = key
        router.requestTray(.summary, conversation: "conv-1")

        router.reset()

        #expect(router.detailTask == nil)
        #expect(router.detailTaskAgent == nil)
        #expect(router.detailAgent == nil)
        #expect(router.fullAgent == nil)
        #expect(!router.showBoard)
        #expect(router.openAfterBoard == nil)
        #expect(router.openAgentAfterBoard == nil)
        #expect(router.trayRequest == nil)
        #expect(!router.hasPendingDetail)
    }

    @Test func directAgentKeyPrefersMostUrgentLoadedSessionAndFallsBackToUnloadedActiveAgent() throws {
        let todoWithTwoLoaded = try decodeTodo("""
        {
          "id": "todo-loaded",
          "title": "Loaded multi-agent task",
          "agents": [
            {"machine_id": "m1", "session_id": "s-working", "linked_at": "2026-12-31T01:00:00Z"},
            {"machine_id": "m1", "session_id": "s-needs", "linked_at": "2026-12-31T02:00:00Z"}
          ]
        }
        """)
        let todoUnloaded = try decodeTodo("""
        {
          "id": "todo-unloaded",
          "title": "Unloaded active agent task",
          "agents": [
            {"machine_id": "m1", "session_id": "s-released", "released_at": "2026-12-31T01:00:00Z"},
            {"machine_id": "m1", "session_id": "s-dismissed", "dismissed_at": "2026-12-31T01:30:00Z"},
            {"machine_id": "m1", "session_id": "s-failed", "start_error": "launch failed"},
            {"machine_id": "m2", "session_id": "s-old", "linked_at": "2026-12-31T01:00:00Z"},
            {"machine_id": "m2", "session_id": "s-new", "linked_at": "2026-12-31T03:00:00Z"}
          ]
        }
        """)
        let todoUserCheck = try decodeTodo("""
        {
          "id": "todo-verify",
          "title": "Personal verification task",
          "agents": [
            {"machine_id": "m1", "session_id": "s-verify", "linked_at": "2026-12-31T02:00:00Z"}
          ],
          "supervision": {
            "state": "user_check",
            "supervisor": "main"
          }
        }
        """)
        let todoStarting = try decodeTodo("""
        {
          "id": "todo-starting",
          "title": "Starting task",
          "agents": []
        }
        """)
        let todoFailed = try decodeTodo("""
        {
          "id": "todo-failed",
          "title": "Failed start task",
          "start_error": "machine offline",
          "agents": [
            {"machine_id": "m1", "session_id": "s-err", "start_error": "machine offline"}
          ]
        }
        """)

        let sessions: [SessionKey: Session] = [
            SessionKey(group: "hub-a", machineID: "m1", sessionID: "s-working"): try decodeSession(
                machineID: "m1", sessionID: "s-working", state: "working", updated: 200
            ),
            SessionKey(group: "hub-a", machineID: "m1", sessionID: "s-needs"): try decodeSession(
                machineID: "m1", sessionID: "s-needs", state: "needs_you", updated: 100
            ),
        ].mapValues { s in
            var copy = s
            copy.group = "hub-a"
            return copy
        }

        let store = TasksStore(
            todoStore: TodoStore(
                cachedTodos: [todoWithTwoLoaded, todoUnloaded, todoUserCheck, todoStarting, todoFailed],
                cacheWriter: nil,
                hubListChanged: {}
            ),
            sessionLookup: { sessions[$0] }
        )

        // Most pressing loaded session wins (needs_you > working).
        #expect(store.directAgentKey(forTaskID: "todo-loaded", hubGroup: "hub-a")
                == SessionKey(group: "hub-a", machineID: "m1", sessionID: "s-needs"))

        // Unloaded activeAgents binding constructs a fallback SessionKey, skipping released/dismissed/start_error rows.
        #expect(store.directAgentKey(forTaskID: "todo-unloaded", hubGroup: "hub-a")
                == SessionKey(group: "hub-a", machineID: "m2", sessionID: "s-new"))

        // Personal verification (user_check) returns nil so the owner lands on task detail/verification.
        #expect(store.directAgentKey(forTaskID: "todo-verify", hubGroup: "hub-a") == nil)

        // Starting (no agents) and failed-start tasks return nil so detail sheet handles starting/retry.
        #expect(store.directAgentKey(forTaskID: "todo-starting", hubGroup: "hub-a") == nil)
        #expect(store.directAgentKey(forTaskID: "todo-failed", hubGroup: "hub-a") == nil)
        #expect(store.directAgentKey(forTaskID: "todo-missing", hubGroup: "hub-a") == nil)
    }

    @Test func sidebarDirectionDirectAgentKeyResolvesActiveAgentAndRespectsUserCheck() throws {
        let activeNode = DirectionTree.AgentNode(machineID: "m1", sessionID: "s-1", state: "working")
        let taskWithNode = DirectionTree.TaskNode(id: "t-1", title: "Subtask", state: .working, agents: [activeNode])
        let taskNoNode = DirectionTree.TaskNode(id: "t-2", title: "No tree node", state: .working, agents: [])

        let userCheckTodo = try decodeTodo("""
        {
          "id": "t-1",
          "title": "Subtask",
          "agents": [{"machine_id": "m1", "session_id": "s-1"}],
          "supervision": {"state": "user_check", "supervisor": "main"}
        }
        """)
        let fallbackTodo = try decodeTodo("""
        {
          "id": "t-2",
          "title": "No tree node",
          "agents": [{"machine_id": "m3", "session_id": "s-3"}]
        }
        """)

        // Active tree node resolves directly to its Agent SessionKey.
        #expect(SidebarConversationTaskPresentation.directAgentKey(
            for: taskWithNode, todo: nil, hubGroup: "hub-1"
        ) == SessionKey(group: "hub-1", machineID: "m1", sessionID: "s-1"))

        // user_check returns nil so tapping the row falls back to TodoDetailView.
        #expect(SidebarConversationTaskPresentation.directAgentKey(
            for: taskWithNode, todo: userCheckTodo, hubGroup: "hub-1"
        ) == nil)

        // When tree has no agent nodes yet, falls back to loaded todo's directAgentKey.
        let store = TasksStore(
            todoStore: TodoStore(cachedTodos: [fallbackTodo], cacheWriter: nil, hubListChanged: {}),
            sessionLookup: { _ in nil }
        )
        #expect(SidebarConversationTaskPresentation.directAgentKey(
            for: taskNoNode,
            todo: fallbackTodo,
            hubGroup: "hub-1",
            fallbackAgentKey: { store.directAgentKey(for: $0, hubGroup: "hub-1") }
        ) == SessionKey(group: "hub-1", machineID: "m3", sessionID: "s-3"))

        // Pure manual / no-agent task returns nil to keep TodoDetailView fallback.
        #expect(SidebarConversationTaskPresentation.directAgentKey(
            for: taskNoNode, todo: nil, hubGroup: "hub-1"
        ) == nil)
    }

    @Test func tasksStoreThinForwardingBridgeDelegatesToInjectedRouterAndIsolatesInstances() {
        let sharedRouter = TaskNavigationRouter(resolveDirectAgent: { _ in nil })
        let store = TasksStore(
            todoStore: TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {}),
            navigation: sharedRouter
        )
        let other = TasksStore(
            todoStore: TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {})
        )

        let key = SessionKey(group: "hub", machineID: "m1", sessionID: "s6")
        store.detailTask = "todo-compat"
        #expect(sharedRouter.detailTask == "todo-compat")
        #expect(other.detailTask == nil)

        sharedRouter.requestTray(.running, conversation: "conv-x")
        #expect(store.trayRequest == sharedRouter.trayRequest)
        #expect(store.trayRequest?.conversation == "conv-x")
        #expect(store.trayRequest?.tray == .running)
        #expect(other.trayRequest == nil)

        store.openDispatchedTask("todo-d", agent: key, pushAgent: false)
        #expect(sharedRouter.detailTask == "todo-d")
        #expect(sharedRouter.detailTaskAgent == key)

        store.forget()
        #expect(sharedRouter.detailTask == nil)
        #expect(sharedRouter.detailTaskAgent == nil)
        #expect(sharedRouter.trayRequest == nil)
        #expect(!sharedRouter.showBoard)
    }
}
