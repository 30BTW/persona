import Foundation
import Observation

/// Centralized UI navigation router for Assistant task sheets, pushed task/agent detail routes, task board transitions,
/// and conversation action-bar tray requests.
///
/// Extracted from `TasksStore` so UI navigation state changes never invalidate data/feed observers (P5), and views
/// consume one-shot route requests atomically without cross-store `.onChange` synchronization or manual double-clears.
@MainActor @Observable
final class TaskNavigationRouter {
    static let shared = TaskNavigationRouter()

    /// Backing storage for `detailTask` so direct assignments from conversation views route through `openTask(_:)`
    /// while internal/fallback writes and DEBUG switches (`-showTaskDetail`) can target the detail sheet directly.
    private var _detailTask: String?
    /// The task whose detail sheet or pushed detail page is open.
    /// Assigning a non-nil task ID from conversation views routes through `openTask(_:)` so iOS pushes the active
    /// Agent page directly when eligible; assigning `nil` dismisses the detail sheet.
    var detailTask: String? {
        get { _detailTask }
        set {
            if let id = newValue {
                openTask(id)
            } else {
                _detailTask = nil
                detailTaskAgent = nil
            }
        }
    }
    /// A dispatch's resolved Agent, carried into its task detail. Ordinary task opens clear this selection.
    private(set) var detailTaskAgent: SessionKey?
    /// Backing storage for `detailAgent` so direct assignments from conversation views route through `openAgent(_:)`.
    private var _detailAgent: SessionKey?
    /// The agent (not a task's, #1113) whose page the detail sheet shows instead.
    /// Assigning a non-nil key from conversation views routes through `openAgent(_:)` (direct full-screen push on iOS);
    /// assigning `nil` dismisses the detail sheet.
    var detailAgent: SessionKey? {
        get { _detailAgent }
        set {
            if let key = newValue {
                openAgent(key)
            } else {
                _detailAgent = nil
            }
        }
    }
    /// The agent whose page the assistant page pushes full screen (the sheet's Full Screen): consumed via `takeFullAgent()`.
    var fullAgent: SessionKey?
    /// Whether the conversation's All Tasks board sheet is presented.
    var showBoard = false
    /// A tray a card asked to open over a conversation's composer (for example Today card's "N tasks in progress").
    var trayRequest: TrayRequest?
    /// A task or an agent picked on the board, promoted to detail once the board sheet finishes dismissing.
    var openAfterBoard: String?
    var openAgentAfterBoard: SessionKey?

    /// Resolves the direct full-screen Agent `SessionKey` for a task ID when opening a conversation subtask on iOS.
    /// Defaults to `TasksStore.shared.directAgentKey(forTaskID:)`; tests inject their own closure to stay isolated.
    @ObservationIgnored private let resolveDirectAgent: @MainActor (String) -> SessionKey?
    /// Whether tapping a task or standalone Agent from a conversation pushes the full-screen Agent `ChatView` directly.
    /// True on iOS (matching web's full-page hand-off), false elsewhere.
    @ObservationIgnored private let pushesDirectAgent: Bool

    #if os(iOS)
    static let defaultPushesDirectAgent = true
    #else
    static let defaultPushesDirectAgent = false
    #endif

    init(
        pushesDirectAgent: Bool = TaskNavigationRouter.defaultPushesDirectAgent,
        resolveDirectAgent: (@MainActor (String) -> SessionKey?)? = nil
    ) {
        self.pushesDirectAgent = pushesDirectAgent
        self.resolveDirectAgent = resolveDirectAgent ?? { TasksStore.shared.directAgentKey(forTaskID: $0) }
    }

    /// Whether either a task or standalone agent detail route is pending.
    var hasPendingDetail: Bool {
        _detailTask != nil || _detailAgent != nil
    }

    /// Forces opening the task's detail sheet directly without direct-Agent promotion (used by DEBUG `-showTaskDetail`
    /// screenshot/UI-test launch arguments and non-iOS fallback paths).
    func openTaskDetailDirectly(_ id: String, agent: SessionKey? = nil) {
        fullAgent = nil
        _detailAgent = nil
        _detailTask = id
        detailTaskAgent = agent
    }

    /// Forces opening a standalone Agent's detail sheet directly without direct-Agent promotion.
    func openAgentDetailDirectly(_ key: SessionKey) {
        fullAgent = nil
        _detailTask = nil
        detailTaskAgent = nil
        _detailAgent = key
    }

    /// Opens a conversation subtask: on iOS, pushes its most pressing active Agent full-screen when eligible (not
    /// awaiting personal `user_check` verification and has an active Agent); otherwise opens the task detail fallback.
    func openTask(_ id: String) {
        if pushesDirectAgent, let key = resolveDirectAgent(id) {
            expand(key)
        } else {
            openTaskDetailDirectly(id, agent: nil)
        }
    }

    /// Opens a standalone Agent from a conversation: on iOS pushes its full-screen Agent page directly onto the
    /// Assistant stack; elsewhere opens the detail sheet / pushed detail page.
    func openAgent(_ key: SessionKey) {
        if pushesDirectAgent {
            expand(key)
        } else {
            fullAgent = nil
            _detailTask = nil
            detailTaskAgent = nil
            _detailAgent = key
        }
    }

    /// Dismisses any active task or standalone Agent detail selection.
    func clearDetail() {
        _detailTask = nil
        detailTaskAgent = nil
        _detailAgent = nil
    }

    /// Dismisses the task detail only if it currently displays `id`.
    func clearTaskIfShowing(_ id: String) {
        if _detailTask == id {
            _detailTask = nil
            detailTaskAgent = nil
        }
    }

    /// Opens the conversation's All Tasks board sheet.
    func openBoard() {
        showBoard = true
    }

    /// Closes the conversation's All Tasks board sheet.
    func closeBoard() {
        showBoard = false
    }

    /// Defers opening a task until the board sheet finishes dismissing (one sheet at a time).
    func deferTaskAfterBoard(_ id: String) {
        openAgentAfterBoard = nil
        openAfterBoard = id
        showBoard = false
    }

    /// Defers opening a standalone Agent until the board sheet finishes dismissing (one sheet at a time).
    func deferAgentAfterBoard(_ key: SessionKey) {
        openAfterBoard = nil
        openAgentAfterBoard = key
        showBoard = false
    }

    /// Promotes any board-picked task or Agent once the board dismisses, following the same direct-Agent routing rules
    /// as `openTask(_:)` and `openAgent(_:)`.
    func promoteAfterBoardDismissal() {
        if let id = openAfterBoard {
            openAfterBoard = nil
            openTask(id)
        }
        if let key = openAgentAfterBoard {
            openAgentAfterBoard = nil
            openAgent(key)
        }
    }

    /// Requests an action-bar tray to open for `conversation`.
    func requestTray(_ tray: ActionTray, conversation: String) {
        trayRequest = TrayRequest(conversation: conversation, tray: tray)
    }

    /// Atomically consumes a pending tray request matching `conversation`; returns `nil` when none matches.
    func takeTrayRequest(for conversation: String) -> ActionTray? {
        guard let request = trayRequest, request.conversation == conversation else { return nil }
        trayRequest = nil
        return request.tray
    }

    /// Full Screen in the detail sheet: the sheet goes down and the agent's page is pushed onto the assistant page, the
    /// page an agent opened from the Agents tab is. Its back comes to the conversation, not to the sheet.
    func expand(_ key: SessionKey) {
        _detailTask = nil
        detailTaskAgent = nil
        _detailAgent = nil
        fullAgent = key
    }

    /// Atomically consumes a pending full-screen agent push request.
    func takeFullAgent() -> SessionKey? {
        guard let key = fullAgent else { return nil }
        fullAgent = nil
        return key
    }

    /// A dispatch link opens only its task. On iPhone its Agent is pushed on the Assistant stack; elsewhere, or
    /// before an Agent is available, the task's own detail hosts the chat/starting state. Never open In Progress.
    func openDispatchedTask(_ id: String, agent: SessionKey?, pushAgent: Bool) {
        if pushAgent, let agent {
            expand(agent)
        } else {
            openTaskDetailDirectly(id, agent: agent)
        }
    }

    /// The detail asked for (`detailTask` with its dispatch's Agent, or `detailAgent`) as a value for a stack's path, the
    /// request taken (#13156): the Sidebar layout's page pushes it on its path, so it stays with the root it was opened
    /// on (`SidebarPageRoots`) instead of being pushed by view over whatever the sidebar picks next. Nil when none is asked.
    func takeDetail() -> TaskDetailRoute? {
        let route: TaskDetailRoute
        if let id = _detailTask {
            route = TaskDetailRoute(todo: id, taskAgent: detailTaskAgent)
        } else if let key = _detailAgent {
            route = TaskDetailRoute(agent: key)
        } else {
            return nil
        }
        _detailTask = nil
        detailTaskAgent = nil
        _detailAgent = nil
        return route
    }

    /// Clears every transient UI navigation route (hub switch, Demo Mode toggle, or sign-out).
    func reset() {
        _detailTask = nil
        detailTaskAgent = nil
        _detailAgent = nil
        fullAgent = nil
        openAfterBoard = nil
        openAgentAfterBoard = nil
        trayRequest = nil
        showBoard = false
    }
}

/// A task's detail page (or an Agent's no task stands for) pushed by value (`TaskNavigationRouter.takeDetail`, #13156).
nonisolated struct TaskDetailRoute: Hashable, Sendable {
    var todo: String?
    var agent: SessionKey?
    /// A dispatch's resolved Agent, shown first on the task's page.
    var taskAgent: SessionKey?
}
