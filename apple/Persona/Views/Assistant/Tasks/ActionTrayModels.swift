import PersonaKit
import PersonaWire
import PersonaExtensionWire
import SwiftUI

// The row above the assistant's composer on iPhone, iPad and Mac (#3393, docs/assistant/unified-entry.md "Needs you and In
// progress: each thing once"): two entries, Needs You and In Progress, each thing in exactly one of them, and Finished
// while the conversation has tasks that finished in the last 24 hours (#10922). The split is
// `AssistantEntries`, a port of the web's `assistantEntries` (web/src/lib/assistant-entries.ts, Android's
// AssistantEntries.kt, #3387) replaying the shared fixture spec/fixtures/entries/cases.json. Each entry opens a tray above
// the bar, one at a time; the entries are drawn as the old dock's capsules (`DockCapsule`), so the bar is as low. What
// Persona told you (silent and held notifications included) is the Inbox's History tab (#22964), not an entry here: the
// bar holds only what needs you or is under way.

/// One of the bar's entries, and the tray it opens. To Verify appears while there are `user_check` items to verify
/// (or its tray is open); Finished appears on the bar only while its tray is open (reachable from any open tray header);
/// Summary, last, while the conversation has a progress summary the hub pins (#25535, `SummaryCard`).
nonisolated enum ActionTray: String, CaseIterable, Identifiable, Sendable {
    case needsYou = "needs-you", running, verify, finished, summary, canWait = "can-wait"

    var id: String { rawValue }
}

/// A card's request to open a tray over a conversation's composer (`TaskNavigationRouter.trayRequest`): the Today card's
/// "N tasks in progress" opens In Progress, the one way to the list of running work (the card audit's S16).
nonisolated struct TrayRequest: Equatable, Sendable {
    var conversation: String
    var tray: ActionTray
    /// A second request for the same tray is a new one.
    var id = UUID()
}

/// Which entry each task, Agent, plan and message card goes to (#3387). A port of the web's `assistantEntries`; a change
/// to the rule changes all three platforms and the shared fixture.
nonisolated enum AssistantEntries {
    /// A task's status as the web's `todoStatus` reads it (first that holds wins).
    enum Status: String, Sendable {
        case done, needsYou = "needs_you", interrupted, usageLimit = "usage_limit", unread, working, waiting
        case followUp = "follow_up", notStarted = "not_started", failed

        /// Where it sorts (the web's `TODO_STATUS_RANK`): what the user must act on first.
        var rank: Double {
            switch self {
            case .needsYou: 0
            case .interrupted: 1
            case .usageLimit: 1.5
            case .failed: 3
            case .working: 4
            case .waiting: 4.5
            case .notStarted: 5
            case .unread: 6
            case .followUp: 7
            case .done: 8
            }
        }

        /// The app's task state for the row's mark and words.
        var taskState: TaskState {
            switch self {
            case .done: .done
            case .needsYou: .needsYou
            case .interrupted, .usageLimit, .followUp: .followup
            case .unread: .unread
            case .working: .working
            case .waiting: .waiting
            case .notStarted: .notStarted
            case .failed: .failed
            }
        }
    }

    enum Row: Equatable, Sendable, Identifiable {
        /// A task: its status and how many agents its row carries (they are never rows of their own).
        case task(id: String, status: Status, agents: Int)
        /// An Agent that belongs to no task (the main conversation's only).
        case agent(DockAgent)
        /// A plan waiting for Start, one row whatever its task count.
        case plan(id: String)
        /// A message card waiting for Send: its feed item, and the inbox item the reply goes to.
        case message(feedID: String, itemID: String)

        /// The fixture's row key.
        var id: String {
            switch self {
            case .task(let id, _, _): "task:" + id
            case .agent(let a): "agent:\(a.key.machineID)/\(a.key.sessionID)"
            case .plan(let id): "plan:" + id
            case .message(let feedID, _): "message:" + feedID
            }
        }
    }

    /// A task the conversation handed out that finished in the last 24 hours (Finished, #10922): `fresh` while the
    /// owner has not opened it since it finished (the To-dos page's Just Finished), so it is drawn as new; seeing it
    /// changes only that. `at`: when it finished (`TodoTriageLogic.finishedAt`).
    struct Finished: Equatable, Sendable, Identifiable {
        var row: Row
        var fresh: Bool
        var at: Date

        var id: String { row.id }
    }

    struct Result: Equatable, Sendable {
        var needsYou: [Row] = []
        /// Completed tasks accepted by their supervisor awaiting optional owner verification (`user_check`): shown in
        /// their own calm To Verify bucket instead of inflating urgent blue Needs You (#23511, parity with Web).
        var verify: [Row] = []
        /// Briefing-held owner decisions (Can wait), listed low-emphasis and never counted in `needsYou` (U8).
        var canWait: [Row] = []
        var running: [Row] = []
        /// Open tasks with no progress for 48 hours and nothing running: folded under In Progress, not counted.
        var shelved: [Row] = []
        /// Handed-out tasks that finished in the last 24 hours (`TodoTriageLogic.justDone`, the To-dos page's Just
        /// Finished window), seen or not, newest finished first: the Finished entry (#10922). How a task ended is told
        /// here, not by a card in the chat (#8237). Not open work: its count is its rows. Until #10922 only the unseen
        /// ones were listed, as a group under In Progress that went as soon as one was opened.
        var finished: [Finished] = []
        /// To-do IDs with no Agent up whose dispatch is still in flight (#7552). Their status and open rank stay notStarted.
        var starting: Set<String> = []
        var placementWaits: [String: String] = [:]
    }

    /// A task's status, failed too when only its plan says the start failed (a hub from before #1077): the web's
    /// `entryStatus` over `todoStatus`.
    static func status(_ todo: TodoItem, lookup: TodosLogic.SessionLookup?, plans: [String: TaskPlan], view: TodoSummary? = nil) -> Status {
        let st = todoStatus(todo, lookup: lookup, view: view)
        guard st == .notStarted, todo.agents.isEmpty, let plan = todo.planID.flatMap({ plans[$0] }),
              let task = plan.tasks.first(where: { $0.todoID == todo.id }), !task.isCoveredOrSkipped,
              let error = task.error, !error.isEmpty else { return st }
        return .failed
    }

    /// Whether an Agent is being started for a to-do with none up yet (#7552): the web's `startInFlight`.
    static func startInFlight(_ todo: TodoItem, plans: [String: TaskPlan]) -> Bool {
        if todo.effectiveDoneAt != nil || todo.hasStartFailureDiagnostic || todo.failedToStart { return false }
        if todo.agents.isEmpty, let plan = todo.planID.flatMap({ plans[$0] }),
           let task = plan.tasks.first(where: { $0.todoID == todo.id }),
           task.isCoveredOrSkipped || !(task.error ?? "").isEmpty { return false }
        if todo.planID != nil { return true }
        return plans.values.contains { plan in
            plan.state != .dismissed && plan.tasks.contains { $0.todoID == todo.id && ($0.error ?? "").isEmpty && !$0.isCoveredOrSkipped }
        }
    }

    static func todoStatus(_ todo: TodoItem, lookup: TodosLogic.SessionLookup?, view: TodoSummary? = nil) -> Status {
        if todo.isSuperseded(view: view) { return .done }
        if todo.failedToStart(view: view, lookup: lookup) { return .failed }
        if todo.effectiveDoneAt(view: view, lookup: lookup) != nil { return .done }
        let active = todo.activeAgents
        if active.isEmpty {
            if !todo.isCancelled, let step = view?.activeStepTaskState {
                return step == .working ? .working : .waiting
            }
            return .notStarted
        }
        var interrupted = false, limit = false, unread = false, working = false, waiting = false
        for a in active {
            if let e = a.startError, !e.isEmpty { continue } // a failed start counts as stopped
            // Where each Agent stands is its five-phase view (`Session.agentView`): an error stops the task, a usage
            // limit says so, a finished turn nobody saw is unread.
            guard let s = lookup?(a.machineID, a.sessionID) else { continue }
            let view = s.agentView
            switch view.phase {
            case .needsYou: return .needsYou
            case .error:
                // A usage limit says so; an invalid turn stops the task; a replacement of several that will be woken
                // again only waits (a transient error).
                if case .usageLimit = view.reason { limit = true }
                else if TurnErrorReason.invalid(s) { interrupted = true }
                else if active.count > 1, s.waitsToBeWoken { waiting = true }
                else { interrupted = true }
            case .working:
                if s.waitsToBeWoken { waiting = true } else { working = true }
            case .done:
                if active.count > 1, s.waitsToBeWoken { waiting = true }
                else if view.isUnseen { unread = true }
                else if s.waitsToBeWoken { waiting = true }
            case .idle, .unknown:
                if s.waitsToBeWoken { waiting = true } else if s.starting == true { working = true }
            }
        }
        if interrupted, !working, !waiting, todo.supervision?.state != "parked" { return .interrupted }
        if limit { return .usageLimit }
        if unread { return .unread }
        if working { return .working }
        if waiting { return .waiting }
        return .followUp
    }

    /// A task's status when some of its Agents ask under another task (`own`: its status from its own Agents alone): it
    /// does not wait on the user for them, so a Needs You that only those bring is the task at work instead (the web's
    /// `withNeeds`).
    static func withNeeds(_ all: Status, own: Status) -> Status {
        all == .needsYou && own != .needsYou ? (own == .notStarted ? .working : own) : all
    }

    /// The open ask, as the web reads it (`openAsk`): one with a verdict and a time.
    static func openAsk(_ todo: TodoItem) -> TodoAsk? {
        guard let a = todo.ask, !(a.verdict ?? "").isEmpty, !a.askedAt.isEmpty else { return nil }
        return a
    }

    /// A decision held for the next briefing (`ask.for_briefing`): listed in To-dos and the briefing, not a conversation
    /// Needs You row (the web's `heldForBriefing`). The hub's view is authoritative once present: `owner_decides`
    /// means the hold ended (for example at the Can wait SLA).
    static func heldForBriefing(_ todo: TodoItem, view: TodoSummary? = nil) -> Bool {
        guard todo.effectiveDoneAt == nil, !todo.isCancelled, let a = openAsk(todo) else { return false }
        guard a.outcome == "decide", a.isForBriefing else { return false }
        return view?.reason != .ownerDecides
    }

    /// It waits for the user's review while nothing of it runs or asks (the web's `awaitsReview`): rank 2.
    static func rank(_ todo: TodoItem, _ status: Status) -> Double {
        // TaskState has no interrupted / usage-limit cases: keep the raw status's rest semantics instead of letting
        // their display-only follow-up mapping reclassify an active error as accepted or awaiting review (#5732).
        let resting = status == .followUp || status == .unread || status == .notStarted
        if resting || status == .usageLimit, todo.acceptedAtRest(status.taskState) { return 8 }
        if todo.waitsForOwner { return 0 }
        if resting, todo.deliveredAwaitingReview(status.taskState) { return 2 }
        return status.rank
    }

    /// Whether a Finished row is new. Seen clears that marker without filing a delivery that still awaits review (#5732).
    static func showsJustFinished(_ todo: TodoItem, _ triage: TodoTriage, now: Date) -> Bool {
        let completedAt: Date?
        switch triage.rule {
        case .closed: completedAt = todo.doneAt
        case .accepted: completedAt = todo.supervision?.latestReview?.at
        case .finishedUnseen: completedAt = TodoTriageLogic.finishedAt(todo, triage)
        default: completedAt = nil
        }
        guard let completedAt else { return false }
        return now.timeIntervalSince(completedAt) < 24 * 3600 && (todo.seenAt.map { $0 < completedAt } ?? true)
    }

    /// How long a task's review is its supervisor's alone (docs/assistant/unified-entry.md "Needs you and In progress"):
    /// past it the review is overdue and the task is the owner's, under Needs You. The web's `REVIEW_OVERDUE_MS`.
    static let reviewOverdueAfter: TimeInterval = 60 * 60

    /// The task waits for its supervisor's review, which is not the owner's to do yet (the web's `supervisorReviewing`):
    /// open, in `pending_review` for less than `reviewOverdueAfter`. False past that, and when the hub does not say since
    /// when (an older hub): the review is then the owner's, as it was. An open ask or an asking Agent is the owner's
    /// whatever this says. An owner hold its Agent reported that the supervisor has not read yet (#13191) is the
    /// supervisor's however old.
    static func supervisorReviewing(_ todo: TodoItem, now: Date) -> Bool {
        if todo.effectiveDoneAt == nil, todo.delivery?.heldForSupervisor == true { return true }
        guard todo.effectiveDoneAt == nil, todo.supervision?.state == "pending_review", let since = todo.supervision?.pendingSince else { return false }
        return now.timeIntervalSince(since) < reviewOverdueAfter
    }

    /// Whether an open `user_check` task carries an urgent owner decision or question rather than a calm verification.
    static func userCheckEscalates(_ todo: TodoItem) -> Bool {
        guard let ask = openAsk(todo) else { return false }
        let hasQuestions = !(ask.question ?? "").isEmpty || !(ask.options ?? []).isEmpty
        return hasQuestions || ask.outcome == "decide" || ask.outcome == "cannot"
    }

    /// Whether an open task awaits optional owner verification (`user_check`) with no urgent owner decision.
    static func isCalmUserCheck(_ todo: TodoItem) -> Bool {
        guard todo.effectiveDoneAt == nil, !userCheckEscalates(todo) else { return false }
        if todo.reviewState == .userCheck { return true }
        // Cold Core list or failed detail read: `pending_review` already files the row in the calm verify bucket
        // (`CoreTaskViewBuilder`), before supervision/ask load. Loaded supervision of another state keeps its own route.
        return todo.reviewState == nil && todo.corePhase == "pending_review"
    }

    /// The task waits for the user's decision or review (the web's `taskAwaitsDecision`): an open task's ask, or its
    /// supervisor's `needs_user` on an open task, or a `pending_review` that is the owner's: one waiting an hour or more,
    /// or one the hub gives no start for. A younger review is its supervisor's. Plain `user_check` tasks route to the
    /// calm `verify` bucket unless they carry an urgent owner decision (`userCheckEscalates`). A finished task never waits,
    /// whatever ask it still carries: the hub's To-dos triage files it with the finished ones, and its row here has
    /// nothing to answer (`TodoItem.openAsk` is nil once it is done), so it would keep the badge up for good (#12974).
    static func awaitsDecision(_ todo: TodoItem, now: Date, view: TodoSummary? = nil) -> Bool {
        guard todo.effectiveDoneAt == nil else { return false }
        if todo.reviewState == .userCheck { return userCheckEscalates(todo) }
        if openAsk(todo) != nil { return true }
        let state = todo.supervision?.state
        if state == "needs_user" || (state == "pending_review" && !supervisorReviewing(todo, now: now)) { return true }
        // #42750: the Core summary's waiting scalars (or its derived view) carry the decision before detail catches up.
        return coreAwaitsDecision(todo, view: view)
    }

    /// The narrow Core summary itself says the task waits on its owner, before the rich detail (`ask`, `supervision`)
    /// has arrived. The list can keep `updated_at` frozen while `phase`/`ask_pending`/`needs` advance on a supervisor
    /// review (#42750), and the derived Needs-You view carries the same placement once the list is merged.
    static func coreAwaitsDecision(_ todo: TodoItem, view: TodoSummary? = nil) -> Bool {
        guard todo.effectiveDoneAt == nil, !todo.isCancelled else { return false }
        if todo.corePhase == "needs_you" { return true }
        // `pending_review` is the calm verify/supervisor-review placement. The narrow `ask_pending` scalar can be set
        // before the authoritative ask/supervision detail arrives, so honour the phase before that scalar (#43128).
        // A derived Needs-You view (a live runtime card) still wins; the verify placement is not Needs You.
        if todo.corePhase == "pending_review" {
            return view?.section == .needsYou
        }
        if todo.askPending == true { return true }
        return view?.section == .needsYou
    }

    /// The main conversation names only a current owner question or acceptance, never a supervisor's pending review
    /// or a calm `user_check` verification (which lives in the calm `verify` bucket, #23511).
    /// Other conversations keep the legacy `awaitsDecision` rule above; Agents and To-dos are separate surfaces.
    static func directUserDecision(_ todo: TodoItem) -> Bool {
        guard todo.effectiveDoneAt == nil else { return false }
        if todo.reviewState == .userCheck { return userCheckEscalates(todo) }
        if let ask = openAsk(todo) {
            let hasQuestions = !(ask.question ?? "").isEmpty || !(ask.options ?? []).isEmpty
            if hasQuestions || ask.outcome == "decide" || (ask.outcome ?? "").isEmpty || !(ask.whyOwner ?? "").isEmpty { return true }
        }
        // #42750: a supervisor-raised decision is visible in the narrow Core summary before its ask detail lands.
        return todo.reviewState == .needsUser || coreAwaitsDecision(todo)
    }

    /// The task's row among the tasks in progress says its supervisor is reviewing it: nothing of it runs or asks, and
    /// the review is not the owner's (the web's `supervisorReview`).
    static func saysSupervisorReview(_ todo: TodoItem, status: Status, now: Date) -> Bool {
        let resting = status == .followUp || status == .unread || status == .notStarted
        return resting && !awaitsDecision(todo, now: now) && supervisorReviewing(todo, now: now)
    }

    /// The message card still waits for Send by the hub's fields alone: not sent, not filed (the web's `messageWaits`).
    static func messageWaits(_ item: FeedItem) -> Bool {
        item.kind == .message && item.ref != nil && item.sentAt == nil && item.filedAt == nil
    }

    /// Whether a task belongs in this conversation's tray: its origin, its current supervisor in any state (#28499),
    /// or its direction (`effectiveDirectionID` / `directionID`).
    static func belongsToConversation(_ todo: TodoItem, conversation: String, everyTodo: Bool = false) -> Bool {
        if everyTodo { return true }
        guard !conversation.isEmpty else { return false }
        return todo.origin == conversation
            || todo.supervision?.supervisor == conversation
            || todo.effectiveDirectionID == conversation
            || todo.directionID == conversation
    }

    /// Splits a conversation's things into the two entries (the web's `assistantEntries`). `main`: the main
    /// conversation's id (it watches every task and the Agents opened by hand); `messageWaits`: whether a message card
    /// still waits for Send (the app adds the inbox's word and Later); `decisionHidden`: a decision put off with Later or
    /// taken out with Don't handle (the web's `deferred` and `dismissal_id`); `restored`: tasks brought back from shelved;
    /// `going`: the agents going on (`AppModel.goingAgents`), else read from `sessions`, which then must be every session.
    /// `entries` with the agents going on worked out from `sessions` when none are given (`DockAgent.going`, main actor).
    @MainActor static func split(conversation: String, main: String?, group: String = "", todos: [TodoItem], sessions: [Session],
                                 interactions: [Interaction], plans: [String: TaskPlan], feed: [FeedItem], now: Date = .now,
                                 restored: [String: Date] = [:], going: [DockAgent]? = nil,
                                 views: [String: TodoSummary] = [:], superseded: Set<String>? = nil,
                                 messageWaits: (FeedItem) -> Bool = AssistantEntries.messageWaits,
                                 decisionHidden: (TodoItem) -> Bool = { _ in false }, directUserOnly: Bool = false,
                                 shown: AssistantLists.Shown? = nil) -> Result {
        let resolvedGoing = going ?? DockAgent.going(shown.map { s in sessions.filter { $0.group != group || s.owns($0.manager) } } ?? sessions)
        return entries(conversation: conversation, main: main, group: group, todos: todos, sessions: sessions, interactions: interactions,
                       plans: plans, feed: feed, now: now, restored: restored, going: resolvedGoing, views: views,
                       superseded: superseded, messageWaits: messageWaits, decisionHidden: decisionHidden, directUserOnly: directUserOnly,
                       shown: shown)
    }

    /// The bar's rows from values alone, off the main actor too (`AssistantActionBar.work`, #40471).
    static func entries(conversation: String, main: String?, group: String, todos: [TodoItem], sessions: [Session],
                        interactions: [Interaction], plans: [String: TaskPlan], feed: [FeedItem], now: Date,
                        restored: [String: Date], going: [DockAgent], views: [String: TodoSummary], superseded: Set<String>?,
                        messageWaits: (FeedItem) -> Bool, decisionHidden: (TodoItem) -> Bool, directUserOnly: Bool,
                        shown: AssistantLists.Shown? = nil) -> Result {
        // A function, not a closure value: Swift 6.2.4 (Xcode 26.3) rejects capturing a closure value in the `listed`
        // closure below ("sending 'pair' risks causing data races").
        func pair(_ m: String, _ s: String) -> String { m + "/" + s }
        let rawTodos = todos, rawSessions = sessions, rawInteractions = interactions, rawPlans = plans, rawGoing = going
        let todos: [TodoItem]
        let sessions: [Session]
        let interactions: [Interaction]
        let plans: [String: TaskPlan]
        let going: [DockAgent]
        if let shown {
            var rawSessionManager: [String: String] = [:]
            if rawInteractions.contains(where: { $0.group == group && ($0.manager ?? "").isEmpty }) {
                for s in rawSessions where s.group == group {
                    if let m = s.manager, !m.isEmpty { rawSessionManager[pair(s.machineID, s.sessionID)] = m }
                }
            }
            todos = rawTodos.filter { shown.owns($0.manager) }
            sessions = rawSessions.filter { $0.group != group || shown.owns($0.manager) }
            interactions = rawInteractions.filter { ix in
                guard ix.group == group else { return true }
                let owner = ix.manager.flatMap { $0.isEmpty ? nil : $0 } ?? rawSessionManager[pair(ix.machineID, ix.sessionID)]
                return shown.owns(owner)
            }
            plans = rawPlans.filter { shown.owns($0.value.manager) }
            going = rawGoing.filter { $0.key.group != group || shown.owns($0.manager) }
        } else {
            todos = rawTodos
            sessions = rawSessions
            interactions = rawInteractions
            plans = rawPlans
            going = rawGoing
        }
        let lookup = TodosLogic.makeSessionLookup(sessions)
        let isMain = !(main ?? "").isEmpty && main == conversation
        let directAttention = directUserOnly && isMain
        var asksOf: [String: [Interaction]] = [:]
        for ix in interactions.sorted(by: { ($0.createdAt ?? .distantPast, $0.id) < ($1.createdAt ?? .distantPast, $1.id) }) {
            if directAttention && !Supervision.directUserRequest(ix) { continue }
            asksOf[pair(ix.machineID, ix.sessionID), default: []].append(ix)
        }

        // The conversation's tasks (the web's `taskCardSlots`): the main conversation's every to-do, another's the ones it
        // dispatched, plus those its plans and feed name. `at` is when its card came: its plan's, else the to-do's; `slot`
        // is the web's slot id, `plan:<plan>:<index>` for a plan's task (its place in the plan), else `task:<to-do>`.
        var at: [String: Date] = [:], slot: [String: String] = [:]
        for plan in plans.values.sorted(by: { $0.id < $1.id }) where plan.conversation == conversation {
            for (index, t) in plan.tasks.enumerated() {
                if let id = t.todoID, at[id] == nil { at[id] = plan.createdAt ?? .distantPast; slot[id] = "plan:\(plan.id):\(index)" }
            }
        }
        let byID = Dictionary(todos.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
        for item in feed where [.task, .receipt, .review, .report].contains(item.kind) {
            if let id = item.ref, at[id] == nil { at[id] = byID[id]?.createdAt ?? item.at }
        }
        // #28499 / #40070: a task handed to this conversation for supervision or owned by this direction belongs to its
        // tray in every state; the origin keeps it too, as does the main conversation for every task.
        for todo in todos where belongsToConversation(todo, conversation: conversation, everyTodo: isMain) && at[todo.id] == nil {
            at[todo.id] = todo.createdAt ?? .distantPast
        }

        // One home per request (docs/design/DESIGN_SYSTEM.md 4.8, the web's #7490): an Agent several of these tasks list
        // asks under one of them, the task the hub ties its session to (`Session.todo`) when it lists it, else the first
        // that lists it in the web's slot order (oldest card first, then slot id: one plan's tasks in the plan's order).
        // The others neither repeat its cards nor wait on the user for them.
        var home: [String: String] = [:]
        let slotOrder = todos.compactMap { t in at[t.id].map { (todo: t, at: $0, slot: slot[t.id] ?? "task:" + t.id) } }
            .sorted { ($0.at, $0.slot) < ($1.at, $1.slot) }
        for (todo, _, _) in slotOrder where todo.effectiveDoneAt == nil {
            for a in todo.activeAgents {
                let k = pair(a.machineID, a.sessionID)
                if home[k] == nil || lookup(a.machineID, a.sessionID)?.todo?.id == todo.id { home[k] = todo.id }
            }
        }

        var placementWaits: [String: String] = [:]
        for plan in plans.values where plan.state == .started {
            for task in plan.tasks {
                guard let id = task.todoID, let todo = byID[id], todo.effectiveDoneAt == nil, todo.planID == nil || todo.planID == plan.id,
                      let reason = task.placementWait, !reason.isEmpty else { continue }
                placementWaits[id] = reason
            }
        }
        typealias Ranked = (row: Row, rank: Double, at: Date)
        /// The agents of the tasks listed as rows: folded into them, never rows of their own, whoever made the to-do.
        var folded = Set<String>()
        var asking: [(row: Row, first: Date?)] = []
        var deciding: [Ranked] = [], verifying: [Ranked] = [], open: [Ranked] = [], shelved: [Ranked] = [], finished: [Finished] = []
        var deferred: [Ranked] = []
        var starting: Set<String> = []
        // failed starts whose work is covered by a related active or finished to-do: closed, as the To-dos page has them (#3713, #21809)
        let superseded = superseded ?? TodoTriageLogic.supersededFailedStarts(todos, now: now, views: views)
        let activeSubtasks = TodosLogic.activeSubtaskStatuses(in: todos, lookup: lookup, views: views)
        for todo in todos {
            guard let when = at[todo.id] else { continue }
            let isSuperseded = superseded.contains(todo.id) || todo.isSuperseded(view: views[todo.id])
            let active = (todo.effectiveDoneAt != nil || isSuperseded) ? [] : todo.activeAgents
            let own = active.filter { home[pair($0.machineID, $0.sessionID)] == todo.id }
            let all = isSuperseded ? .done : Self.status(todo, lookup: lookup, plans: plans, view: views[todo.id])
            // what the task waits on the user for is its own Agents' (an Agent another task holds asks there)
            var mine = todo
            mine.agents = own
            let liveStatus = isSuperseded ? .done : (own.count < active.count ? withNeeds(all, own: todoStatus(mine, lookup: lookup, view: views[todo.id])) : all)
            var status: Status = liveStatus == .notStarted && placementWaits[todo.id] != nil ? .waiting : liveStatus
            if status == .notStarted, !todo.isDone, !todo.isCancelled, !isSuperseded, let rolled = activeSubtasks[todo.id] {
                status = rolled == .working ? .working : .waiting
            }
            if !isSuperseded, status == .notStarted && Self.startInFlight(todo, plans: plans) { starting.insert(todo.id) }
            // a card the task's supervising conversation holds (delegating) is that conversation's until it passes it up
            let routed = own.flatMap { asksOf[pair($0.machineID, $0.sessionID)] ?? [] }
            let asks = routed.filter { $0.delegating != true }
            // a supervised task's failed start is its supervisor's to retry or remedy, and an Agent whose every card its
            // supervisor holds waits on that conversation, not on the user (the web's `assistantEntries`)
            let supervised = !(todo.supervision?.supervisor ?? "").isEmpty
            let held = supervised && !routed.isEmpty && asks.isEmpty
            let row = Row.task(id: todo.id, status: status, agents: active.count)
            let listed = { folded.formUnion(active.map { pair($0.machineID, $0.sessionID) }) }
            let triage = TodoTriageLogic.triage(todo, lookup: lookup, now: now, restoredAt: restored[todo.id],
                                                superseded: isSuperseded, view: views[todo.id])
            let bucket = TodoTriageLogic.bucket(todo, triage)
            // First keep the legacy slot. Direct-user filtering removes rows from Needs You only; it never moves an
            // excluded permission, retry, failed start or supervisor review into In Progress.
            let legacyDelivery = !isSuperseded && todo.effectiveDoneAt == nil && todo.delivery?.waitsForOwner == true
            let briefingHeld = heldForBriefing(todo, view: views[todo.id]) && asks.isEmpty && !legacyDelivery
            // U8: only an open, non-superseded task can be deferred; a stale Can wait view never resurrects a
            // finished, cancelled or superseded task into the deferred tray.
            let canWaitHeld = !isSuperseded && !todo.isCancelled && todo.effectiveDoneAt == nil
                && (briefingHeld || views[todo.id]?.section == .canWait || views[todo.id]?.canWait == true)
            if canWaitHeld, status != .working, status != .waiting, asks.isEmpty, !legacyDelivery {
                // U8-SUPPRESSED-ZERO: Later and Don't handle suppress the deferred row; it is never counted or listed
                // again. The task still folds its Agents (`listed`) so nothing comes back as a row of its own.
                if !decisionHidden(todo) {
                    deferred.append((row, rank(todo, status), when))
                }
                listed()
                continue
            }
            if briefingHeld, status != .working, status != .waiting { listed(); continue }
            let legacyWaits = briefingHeld ? false : status == .failed ? bucket == .open && !supervised
                : !isSuperseded && todo.effectiveDoneAt == nil && (status == .needsYou || status == .interrupted) && !held
            let legacyDecision = !briefingHeld && !isSuperseded && awaitsDecision(todo, now: now, view: views[todo.id])
            let userCheck = isCalmUserCheck(todo)
            let waits = !directAttention && legacyWaits
            let decision = briefingHeld ? false : directAttention ? (status != .failed && !isSuperseded && directUserDecision(todo)) : legacyDecision
            let deliveryApproval = (!directAttention || status != .failed) && legacyDelivery
            if !asks.isEmpty, !directAttention || status != .failed { asking.append((row, asks.map { $0.createdAt ?? .distantPast }.min())); listed() }
            else if legacyWaits || legacyDecision || legacyDelivery {
                if waits || decision || deliveryApproval {
                    // Delivery acceptance is its own gate. A dismissed direct decision leaves; a live direct question stays.
                    let hidden = directAttention ? decisionHidden(todo) : (status != .needsYou && decision && decisionHidden(todo))
                    if deliveryApproval || !hidden {
                        let needsStatus: Status = deliveryApproval && status != .interrupted ? .needsYou : status
                        deciding.append((.task(id: todo.id, status: needsStatus, agents: active.count), rank(todo, status), when))
                    }
                }
                listed()
            }
            // Completed tasks awaiting optional owner verification (`user_check`) sit in their own calm To Verify bucket (#23511).
            else if userCheck {
                if !decisionHidden(todo) {
                    verifying.append((row, rank(todo, status), when))
                }
                listed()
            }
            // its supervisor's review is under way (not the owner's yet): in progress, whatever the To-dos page files it under
            else if !isSuperseded, bucket == .open || supervisorReviewing(todo, now: now) || (!todo.isDone && !todo.isCancelled && activeSubtasks[todo.id] != nil) { open.append((row, rank(todo, status), when)); listed() }
            else if !isSuperseded, bucket == .shelved { shelved.append((row, rank(todo, status), when)); listed() }
            // finished work handed out by a conversation, for a day after it finished, seen or not (#10922); a failed start
            // that a related to-do covered is history, not news
            else if !isSuperseded, triage.section == .justDone || triage.section == .done, triage.rule != .superseded, status != .failed, !(todo.origin ?? "").isEmpty {
                let ended = TodoTriageLogic.finishedAt(todo, triage)
                if ended > .distantPast, now.timeIntervalSince(ended) < TodoTriageLogic.justDone {
                    finished.append(Finished(row: row, fresh: showsJustFinished(todo, triage, now: now), at: ended))
                }
            }
        }

        // Agents that belong to no task, the main conversation's only: asking ones wait on the user, working ones run. The
        // web's `dockAgents` leaves out the agents of conversations' tasks; an agent linked to a to-do made by hand is that
        // to-do's row here too (the main conversation lists every to-do), so it is left out as well: one thing, one row.
        let taskAgents = Set(todos.filter { !($0.origin ?? "").isEmpty && $0.doneAt == nil }.flatMap { t in
            t.activeAgents.map { SessionKey(group: group, machineID: $0.machineID, sessionID: $0.sessionID) }
        })
        let manual = Set(todos.filter { ($0.origin ?? "").isEmpty }.map(\.id))
        let dock = DockAgent.shown(going, conversation: conversation, main: main, group: group,
                                   taskAgents: taskAgents, manualTodos: manual)
        var running: [Row] = []
        for agent in dock where !folded.contains(pair(agent.key.machineID, agent.key.sessionID)) {
            if agent.isWaiting {
                let first = asksOf[pair(agent.key.machineID, agent.key.sessionID)]?.first?.createdAt
                if !directAttention || first != nil { asking.append((.agent(agent), first)) }
            } else {
                running.append(.agent(agent))
            }
        }

        // a plan waiting for Start is the owner's own decision: Main lists every open one but Health's (as the web's
        // assistant-entries), another conversation its own
        let waitingPlans = plans.values.filter { ($0.conversation == conversation || isMain && $0.space != "health") && $0.isPendingStart }
            .sorted { ($0.createdAt ?? .distantPast, $0.id) < ($1.createdAt ?? .distantPast, $1.id) }
            .map { Row.plan(id: $0.id) }
        let messages = feed.filter(messageWaits).compactMap { item in item.ref.map { Row.message(feedID: item.id, itemID: $0) } }
        // stable sorts, as the web's: equal rows keep the order they came in; no time is the earliest (`byTime`)
        func stable<T>(_ xs: [T], _ before: (T, T) -> Bool?) -> [T] {
            xs.enumerated().sorted { a, b in before(a.element, b.element) ?? (a.offset < b.offset) }.map(\.element)
        }
        let newest = { (a: Ranked, b: Ranked) -> Bool? in a.rank != b.rank ? a.rank < b.rank : (a.at != b.at ? a.at > b.at : nil) }
        let epoch = Date(timeIntervalSince1970: 0)
        let byAsk = stable(asking) { a, b in
            let x = a.first ?? epoch, y = b.first ?? epoch
            return x != y ? x < y : nil
        }.map(\.row)
        return Result(needsYou: byAsk + waitingPlans + stable(deciding, newest).map(\.row) + messages,
                      verify: stable(verifying, newest).map(\.row),
                      canWait: stable(deferred, newest).map(\.row),
                      running: stable(open, newest).map(\.row) + running,
                      shelved: stable(shelved, newest).map(\.row),
                      // newest finished first; the same moment by id, so every client lists them in one order (the web's)
                      finished: finished.sorted { a, b in a.at != b.at ? a.at > b.at : a.row.id < b.row.id },
                      starting: starting, placementWaits: placementWaits)
    }
}

/// What the trays list: the split, and in front of Needs You the conversation's own cards (Persona asking, an
/// approval), which the screen adds as the web does.
nonisolated struct ActionTrayContent: Equatable, Sendable {
    /// A card the conversation itself shows, answered below the bar.
    struct Ask: Equatable, Sendable, Identifiable {
        var id: String
        var title: String
    }

    enum Row: Equatable, Sendable, Identifiable {
        case ask(Ask)
        case entry(AssistantEntries.Row)

        var id: String {
            switch self {
            case .ask(let a): "ask:" + a.id
            case .entry(let r): r.id
            }
        }
    }

    /// Needs You's rows from one supervising conversation (docs/apple/ios.md "Background rounds").
    struct NeedsYouGroup: Equatable, Sendable, Identifiable {
        /// The supervising conversation's id; "" for the conversation's own group.
        var id: String
        /// Its header; nil for the conversation's own group, which comes first.
        var title: String?
        var rows: [Row]
    }

    var needsYou: [Row] = []
    /// Calm To Verify (`user_check`) rows, separated from urgent Needs You (#23511).
    var verify: [Row] = []
    /// Briefing-held owner decisions (Can wait), listed low-emphasis and never counted in `needsYou` (U8).
    var canWait: [Row] = []
    var verificationBatch: AcceptAllVerifications.Request?
    var running: [Row] = []
    /// The not-started to-dos whose dispatch is still in flight; computed with the split, not again in each row's body.
    var starting: Set<String> = []
    var placementWaits: [String: String] = [:]
    /// Folded under In Progress, not counted.
    var shelved: [AssistantEntries.Row] = []
    /// The Finished tray's rows, newest finished first (`AssistantEntries.Result.finished`).
    var finished: [AssistantEntries.Finished] = []
    /// Needs You's rows grouped by supervising conversation (`grouped`); empty when the tray is one list, as it always
    /// was. Grouping never changes the rows or the count.
    var needsYouGroups: [NeedsYouGroup] = []
    /// The progress summary the hub pins in this conversation (#25535): the Summary entry's card; nil without one.
    var summary: ExtensionAssistantView?
    /// In Progress rows folded into their parent's row (`foldRunning`): still counted.
    var runningFolded = 0
    /// Precomputed Role Pipeline dock items and counts, derived off the main thread in `ActionBarModel`.
    var pipeline: ActionBarPipelineSnapshot = .empty
    /// Precomputed task-sourced pager cards, derived off the main thread in `ActionBarModel`.
    var taskDockCards: [DockCard] = []
    /// Whether the main conversation currently has any open Inbox wrap-up handoffs.
    var hasWrapUp = false

    init() {}

    init(_ entries: AssistantEntries.Result, asks: [Ask] = []) {
        needsYou = asks.map(Row.ask) + entries.needsYou.map(Row.entry)
        verify = entries.verify.map(Row.entry)
        canWait = entries.canWait.map(Row.entry)
        running = entries.running.map(Row.entry)
        starting = entries.starting
        placementWaits = entries.placementWaits
        shelved = entries.shelved
        finished = entries.finished
    }

    func rows(_ tray: ActionTray) -> [Row] {
        switch tray {
        case .needsYou: needsYou
        case .verify: verify
        case .canWait: canWait
        case .running: running
        case .finished: finished.map { .entry($0.row) }
        case .summary: []
        }
    }

    /// The number its entry shows: its rows (shelved ones are not counted). Finished's is its rows nobody has opened yet
    /// (fresh: the hub's `seen_at` before it finished), as the web's (#25668): finished work, never open work;
    /// Summary's the hub's `entry_count` (0, no number, from a hub without it).
    func count(_ tray: ActionTray) -> Int {
        switch tray {
        case .summary: SummaryCard.count(summary)
        case .running: running.count + runningFolded
        case .finished: finished.filter(\.fresh).count
        default: rows(tray).count
        }
    }

    /// The entries the bar shows: hide empty 0-count summary entries (`needsYou`, `running`, `verify`) unless their
    /// tray is currently open so the collapsed bar never wastes vertical/horizontal space on empty zero chips;
    /// `finished` appears only while its tray is open; `summary` appears when a summary card exists (or is open).
    func entries(open: ActionTray?, reading: Bool = false) -> [ActionTray] {
        ActionTray.allCases.filter {
            switch $0 {
            case .needsYou: !needsYou.isEmpty || open == .needsYou
            case .running:
                // In the phone trial this tray is also the way back to finished or shelved work.
                count(.running) > 0 || open == .running || (reading && (!finished.isEmpty || !shelved.isEmpty))
            case .verify: !verify.isEmpty || open == .verify
            case .canWait: !canWait.isEmpty || open == .canWait
            case .finished: open == .finished
            case .summary: summary != nil || open == .summary
            }
        }
    }

    /// Whether the open tray header offers a one-tap link into the 24-hour Finished list (never the summary's).
    func offersFinishedLink(for tray: ActionTray) -> Bool {
        tray != .finished && tray != .summary && !finished.isEmpty
    }

    /// In Progress lists one row per group of related tasks (#25668, the web's since #25173): a subtask whose ancestor is
    /// also an In Progress row folds into that row, which opens onto it (`RowSteps`). Only the rows fold: the entry's
    /// count stays every In Progress task's (`runningFolded`), until the hub says how many groups there are (the web
    /// counts them itself; a count is the hub's to give). `parent`: a to-do's `part_of`. Needs You keeps each task's own row.
    mutating func foldRunning(parent: (String) -> String?) {
        let roots = Self.taskRoots(running.compactMap { if case .entry(.task(let id, _, _)) = $0 { id } else { nil } }, parent: parent)
        let before = running.count
        running = running.filter { row in
            guard case .entry(.task(let id, _, _)) = row else { return true }
            return roots[id, default: id] == id
        }
        runningFolded = before - running.count
    }

    /// Each task's highest ancestor among `ids`, through ancestors not among them (the web's `trayTaskRoots`): itself when
    /// none is. Members of a cycle stay their own; a tail reaching a cycle joins its first listed member.
    static func taskRoots(_ ids: [String], parent: (String) -> String?) -> [String: String] {
        var roots = Dictionary(ids.map { ($0, $0) }, uniquingKeysWith: { a, _ in a })
        guard roots.count > 1 else { return roots }
        func up(_ id: String) -> String? {
            let p = parent(id)?.trimmingCharacters(in: .whitespaces) ?? ""
            return p.isEmpty ? nil : p
        }
        for id in roots.keys {
            var path = [id]
            var root = id
            var next = up(id)
            while let p = next {
                if let cycle = path.firstIndex(of: p) {
                    root = cycle == 0 ? id : path[cycle...].first { roots[$0] != nil } ?? root
                    break
                }
                path.append(p)
                if roots[p] != nil { root = p }
                next = up(p)
            }
            roots[id] = root
        }
        return roots
    }

    /// Groups Needs You (`grouped`) when `enabled` (the main conversation folding background rounds); otherwise one list.
    mutating func groupNeedsYou(_ enabled: Bool, conversation: String, origin: (String) -> String?, title: (String) -> String?) {
        needsYouGroups = enabled ? Self.grouped(needsYou, conversation: conversation, origin: origin, title: title) : []
    }

    /// Needs You's rows by the conversation that supervises each task (its `origin`), the conversation's own group first
    /// and the others in the order their first row comes. Rows that are not tasks (asks, agents, plans, messages) and
    /// tasks without another origin are the conversation's own. Within a group rows keep their order. Empty with only
    /// one group: the tray then looks as it always did. `title` names another conversation; "Another conversation"
    /// when it has no name.
    static func grouped(_ rows: [Row], conversation: String, origin: (String) -> String?,
                        title: (String) -> String?) -> [NeedsYouGroup] {
        var order: [String] = [""]
        var byGroup: [String: [Row]] = [:]
        for row in rows {
            var group = ""
            if case .entry(.task(let id, _, _)) = row, let o = origin(id), !o.isEmpty, o != conversation { group = o }
            if byGroup[group] == nil, !group.isEmpty { order.append(group) }
            byGroup[group, default: []].append(row)
        }
        let ids = order.filter { byGroup[$0]?.isEmpty == false }
        guard ids.count > 1 else { return [] }
        return ids.map { id -> NeedsYouGroup in
            guard !id.isEmpty else { return NeedsYouGroup(id: id, title: nil, rows: byGroup[id] ?? []) }
            let name = title(id)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            return NeedsYouGroup(id: id, title: name.isEmpty ? String(localized: "Another conversation") : name, rows: byGroup[id] ?? [])
        }
    }
}

extension ActionTray {
    var title: String {
        switch self {
        case .needsYou: String(localized: "Needs You [Action Bar]")
        case .running: String(localized: "In Progress [Action Bar]")
        case .verify: String(localized: "To Verify [Action Bar]")
        case .canWait: String(localized: "Deferred [Action Bar]")
        case .finished: String(localized: "Finished [Action Bar]")
        case .summary: String(localized: "Summary [Action Bar]")
        }
    }

    var empty: String {
        switch self {
        case .needsYou: String(localized: "All Caught Up")
        case .running: String(localized: "Nothing in progress right now")
        case .verify: String(localized: "Nothing waiting for your verification [Action Bar]")
        case .canWait: String(localized: "Nothing deferred for the briefing [Action Bar]")
        case .finished: String(localized: "Nothing finished in the last 24 hours")
        case .summary: String(localized: "No summary yet. [Action Bar]")
        }
    }
}
