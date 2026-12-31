import Foundation
import Observation
import PersonaWire
import PersonaExtensionWire

/// Precomputed Role Pipeline dock state derived off the main actor inside `ActionBarModel`.
nonisolated struct ActionBarPipelineSnapshot: Equatable, Sendable {
    struct StageSnapshot: Equatable, Sendable {
        var id: String
        var current: Int
        var kind: RolePipelineStageKind
    }

    var items: [RolePipelineDockItem] = []
    var activeCount: Int = 0
    var needsCount: Int = 0
    /// Completed pipelines eligible to linger briefly when previously observed active.
    var completedCandidates: [RolePipelineDockItem] = []
    /// Open pipeline stage indices and kinds for handoff transition tracking without scanning in `body`.
    var stageSnapshots: [StageSnapshot] = []

    static let empty = ActionBarPipelineSnapshot()
}

/// Everything the action bar's lists and counts are worked out from (`AssistantActionBar.inputs`), as values, so the work
/// can run off the main thread (#40471).
nonisolated struct ActionBarInputs: Equatable, Sendable {
    var conversation: String
    var main: String?
    var group: String
    var isMain: Bool
    var todos: [String: TodoItem]
    /// The agents of each to-do not done (or failed to start), as the store finds them.
    var sessions: [String: [Session]]
    var interactions: [Interaction]
    /// Sessions for currently pending interactions, used to resolve task-sourced dock card answerability off-main-thread.
    var interactionSessions: [SessionKey: Session] = [:]
    var plans: [String: TaskPlan]
    var feed: [FeedItem]
    var now: Date
    var restored: [String: Date]
    /// The agents going on (`AppModel.goingAgents`).
    var going: [DockAgent]
    var views: [String: TodoSummary]
    var superseded: Set<String>?
    /// The feed's messages still waiting for an answer (`TasksStore.messageState`, not put off till later).
    var waitingMessages: Set<String>
    /// The to-dos whose decision the person put off or dismissed.
    var hiddenDecisions: Set<String>
    var asks: [ActionTrayContent.Ask]
    var groupsNeedsYou: Bool
    /// Supervising conversations' headers, while Needs You is grouped.
    var titles: [String: String]
    var summary: ExtensionAssistantView?
    /// The manager the bar shows on a multi-manager hub; nil with one manager.
    var shown: AssistantLists.Shown? = nil
    /// Whether collaboration role pipelines are enabled for this hub/manager.
    var rolesEnabled: Bool = false
    /// Selected manager for role-pipeline scoping, when set.
    var pipelineManager: String? = nil
    /// Conversation task cards used to derive handed-out pipeline IDs when `rolesEnabled` is true.
    var taskCards: [FeedTaskCard] = []
    /// Role-pipeline to-dos whose decision was deferred/dismissed on this device (populated only when `rolesEnabled`).
    var pipelineDeferredDecisions: Set<String> = []
    /// Whether the main conversation currently has any open Inbox wrap-up handoffs.
    var hasWrapUp: Bool = false

    /// The same data, the clock apart: worked out again only on the minute's tick.
    func sameData(as other: ActionBarInputs) -> Bool {
        var mine = self
        mine.now = other.now
        return mine == other
    }
}

/// Owns ephemeral role-pipeline dock feedback state (stage-handoff flash and completion-linger expiry) outside the
/// `withObservationTracking` feed class (`ActionBarModel`), keeping the feed free of self-managed waits (`HoldSourceTests`).
@MainActor final class ActionBarPipelineTracker {
    private var lingerDeadlines: [String: Date] = [:]
    private var seenActive: Set<String> = []
    private var prevStages: [String: (index: Int, kind: RolePipelineStageKind)] = [:]
    private var activeFlashText: String?
    private var flashTask: Task<Void, Never>?
    private var lingerTask: Task<Void, Never>?
    var lingerDuration: TimeInterval = 3
    var flashDuration: Duration = .milliseconds(1500)

    var hasPendingLingers: Bool { !lingerDeadlines.isEmpty }

    /// Reconciles active/completed pipeline transitions against `result`, merging any still-lingering completed pipelines.
    /// Returns a newly triggered stage-handoff flash string when `scheduleTimers` is false so callers running inside view
    /// `body` can defer observed writes and timer scheduling off the draw pass.
    @discardableResult
    func reconcile(
        on result: inout ActionTrayContent,
        scheduleTimers: Bool,
        onFlash: @escaping @MainActor (String?) -> Void,
        onLingerExpire: @escaping @MainActor (Set<String>) -> Void
    ) -> String? {
        let now = Date()
        let snapshot = result.pipeline
        var flashText: String?
        for stage in snapshot.stageSnapshots {
            seenActive.insert(stage.id)
            if let prev = prevStages[stage.id], prev.index != stage.current {
                flashText = String(localized: "\(prev.kind.displayName) → \(stage.kind.displayName)")
            }
            prevStages[stage.id] = (stage.current, stage.kind)
        }
        if !lingerDeadlines.isEmpty {
            lingerDeadlines = lingerDeadlines.filter { $0.value > now }
        }
        if !snapshot.completedCandidates.isEmpty {
            var existingIDs = Set(result.pipeline.items.map(\.id))
            var addedLingering = false
            for candidate in snapshot.completedCandidates {
                if seenActive.contains(candidate.id), lingerDeadlines[candidate.id] == nil {
                    seenActive.remove(candidate.id)
                    lingerDeadlines[candidate.id] = now.addingTimeInterval(lingerDuration)
                }
                if lingerDeadlines[candidate.id] != nil, !existingIDs.contains(candidate.id) {
                    result.pipeline.items.append(candidate)
                    existingIDs.insert(candidate.id)
                    addedLingering = true
                }
            }
            if addedLingering {
                result.pipeline.items.sort { lhs, rhs in
                    let lr = RolePipelineDockLogic.urgencyRank(todo: lhs.todo, stopped: lhs.stopped, canWait: lhs.canWait)
                    let rr = RolePipelineDockLogic.urgencyRank(todo: rhs.todo, stopped: rhs.stopped, canWait: rhs.canWait)
                    if lr != rr { return lr < rr }
                    if lhs.summary.updatedAt != rhs.summary.updatedAt {
                        return lhs.summary.updatedAt > rhs.summary.updatedAt
                    }
                    return lhs.id < rhs.id
                }
            }
        }
        if scheduleTimers {
            if let flashText { triggerFlash(flashText, onFlash: onFlash) }
            scheduleLingerCleanupIfNeeded(onLingerExpire: onLingerExpire)
        }
        return flashText
    }

    func triggerFlash(_ text: String, onFlash: @escaping @MainActor (String?) -> Void) {
        activeFlashText = text
        onFlash(text)
        flashTask?.cancel()
        let duration = flashDuration
        flashTask = Task { @MainActor [weak self] in
            do { try await Task.sleep(for: duration) } catch { return }
            guard let self, !Task.isCancelled, self.activeFlashText == text else { return }
            self.activeFlashText = nil
            onFlash(nil)
        }
    }

    func scheduleLingerCleanupIfNeeded(onLingerExpire: @escaping @MainActor (Set<String>) -> Void) {
        lingerTask?.cancel()
        lingerTask = nil
        guard let earliest = lingerDeadlines.values.min() else { return }
        lingerTask = Task { @MainActor [weak self] in
            let remaining = earliest.timeIntervalSinceNow
            if remaining > 0 {
                do { try await Task.sleep(for: .seconds(remaining)) } catch { return }
            }
            guard let self, !Task.isCancelled else { return }
            let now = Date()
            let expired = Set(self.lingerDeadlines.filter { $0.value <= now }.keys)
            guard !expired.isEmpty else {
                self.scheduleLingerCleanupIfNeeded(onLingerExpire: onLingerExpire)
                return
            }
            self.lingerDeadlines = self.lingerDeadlines.filter { $0.value > now }
            onLingerExpire(expired)
            self.scheduleLingerCleanupIfNeeded(onLingerExpire: onLingerExpire)
        }
    }

    func stopTimers(onFlash: @MainActor (String?) -> Void) {
        flashTask?.cancel()
        flashTask = nil
        if activeFlashText != nil {
            activeFlashText = nil
            onFlash(nil)
        }
        lingerTask?.cancel()
        lingerTask = nil
    }
}

/// The action bar's lists and counts for one conversation, worked out off the main thread (#40471). Its `body` used to
/// sort every to-do and split them on each draw, for the data changing and for the bar's own state alike.
///
/// - Only when the data changed: the inputs are read on the main thread under observation (`gather`); a change of any of
///   them schedules one more read, the ones in the same turn merged. Unchanged data (the clock apart) is not worked out
///   again; the minute's tick works it out for the clock.
/// - Worked out in the background, one at a time: a change while it runs asks for one more afterwards. Each result
///   replaces the whole content, so a count never disagrees with its own list, and an equal result does not redraw.
/// - The first draw, and the first draw after the data changed while the bar was away, work it out at once, as before.
///   An open tray works it out at each draw (`AssistantActionBar.content`), so what the person opens is the latest.
/// - One model per conversation, hub group and key's computer (`model(_:key:)`): a result is for the conversation it was
///   asked for, read with the key it is shown with.
@MainActor @Observable final class ActionBarModel {
    /// A conversation as the bar is shown for it: with its key's computer and shown manager too, since the main
    /// conversation's key moves with its main route, the model reads the conversation's own asks by that key, and
    /// switching managers on a multi-manager hub must never reuse another manager's cached bar content.
    nonisolated struct Scope: Hashable, Sendable {
        var conversation: String
        var group: String
        var machine: String?
        var manager: String? = nil
    }

    /// Bumped when a result differs from the last: the closed bar redraws for it, and for nothing else here.
    private(set) var revision = 0
    /// Bumped only when `content.taskDockCards` changes: `QuestionDock` observes only this so unrelated action-bar
    /// count updates never redraw the question pager.
    private(set) var taskDockRevision = 0
    /// Brief stage-handoff flash label for the pipeline dock capsule, managed outside view `body`.
    private(set) var pipelineHandoffFlash: String?
    @ObservationIgnored private(set) var content: ActionTrayContent?
    @ObservationIgnored private var publishedTaskDockCards: [DockCard]?
    @ObservationIgnored private let gather: @MainActor () -> ActionBarInputs
    @ObservationIgnored private let work: @Sendable (ActionBarInputs) async -> ActionTrayContent
    @ObservationIgnored private let syncWork: @Sendable (ActionBarInputs) -> ActionTrayContent
    @ObservationIgnored private var state = State.idle
    /// The data changed while a result was being worked out: one more afterwards.
    @ObservationIgnored private var again = false
    @ObservationIgnored private var lastInputs: ActionBarInputs?
    /// The minute's tick: worked out even when the data is the same.
    @ObservationIgnored private var clockMoved = false
    /// How many bars show it; none: a change only marks it, the next draw works it out at once.
    @ObservationIgnored private var shown = 0
    @ObservationIgnored private var changedWhileAway = false
    /// An observation of the inputs is waiting for their next change: a read for the clock or a return does not add one.
    @ObservationIgnored private var watching = false
    /// Bumped whenever the content is set from inputs: a background result applies only if nothing newer was set since
    /// its inputs were read (the first draw after a return, worked out at once, is newer than a late result).
    @ObservationIgnored private var stamp = 0
    /// The clock of the inputs the content was last worked out from: a tick within a second of it (the first draw, then
    /// its appearance and its loop starting) has nothing to work out for the clock.
    @ObservationIgnored private var contentClock: Date?
    /// Last minute tick observed while a tray is open, and cached verification batch keyed to `stamp`.
    @ObservationIgnored private var cachedOpenClockTick: Int?
    @ObservationIgnored private var cachedOpenVerificationStamp: Int?
    @ObservationIgnored private var cachedOpenVerificationBatch: AcceptAllVerifications.Request?
    @ObservationIgnored private var cachedOpenVerificationAPIConnected = false
    /// Pipeline transition tracking owned by a dedicated collaborator outside this observation feed (`HoldSourceTests`).
    @ObservationIgnored private let pipelineTracker = ActionBarPipelineTracker()
    var pipelineLingerDuration: TimeInterval {
        get { pipelineTracker.lingerDuration }
        set { pipelineTracker.lingerDuration = newValue }
    }
    var pipelineFlashDuration: Duration {
        get { pipelineTracker.flashDuration }
        set { pipelineTracker.flashDuration = newValue }
    }
    #if DEBUG
    /// Each result taken, with the inputs it was worked out from (tests).
    @ObservationIgnored var taken: ((ActionBarInputs, ActionTrayContent) -> Void)?
    /// How many times the work ran in the background (tests).
    @ObservationIgnored private(set) var worked = 0
    /// How many times an open-tray read missed cache and ran synchronous `work` (tests).
    @ObservationIgnored private(set) var openWorked = 0
    /// How many times the inputs were read again (tests).
    @ObservationIgnored private(set) var refreshed = 0
    /// How many background results came after a newer draw and were dropped (tests).
    @ObservationIgnored private(set) var dropped = 0
    /// Nothing queued or under way (tests).
    var idle: Bool { state == .idle }
    #endif

    private enum State { case idle, queued, working }

    init(gather: @escaping @MainActor () -> ActionBarInputs,
         work: @escaping @Sendable (ActionBarInputs) async -> ActionTrayContent = { AssistantActionBar.work($0) },
         syncWork: @escaping @Sendable (ActionBarInputs) -> ActionTrayContent = { AssistantActionBar.work($0) }) {
        self.gather = gather
        self.work = work
        self.syncWork = syncWork
    }

    /// What the closed bar draws: the last result, newer ones following. Nothing worked out yet, or the data changed while
    /// no bar showed it: worked out here at once.
    func current() -> ActionTrayContent {
        _ = revision
        return ensureCurrent()
    }

    /// Precomputed task-sourced dock cards for `QuestionDock`, observing only `taskDockRevision` so unrelated tray
    /// count updates do not invalidate `QuestionDock.body`.
    func currentTaskDockCards() -> [DockCard] {
        _ = taskDockRevision
        return ensureCurrent().taskDockCards
    }

    private func ensureCurrent() -> ActionTrayContent {
        if let content, !changedWhileAway { return content }
        let inputs = gather()
        var made = syncWork(inputs)
        let pendingFlash = reconcilePipelineTransitions(on: &made, scheduleTimers: false)
        content = made
        publishedTaskDockCards = made.taskDockCards
        contentClock = inputs.now
        lastInputs = inputs
        stamp &+= 1
        cachedOpenVerificationStamp = nil
        cachedOpenVerificationBatch = nil
        changedWhileAway = false
        // Watched from the next turn, not from inside a draw: the bar's body would follow every input itself.
        Task { @MainActor [weak self] in
            guard let self else { return }
            if let pendingFlash { self.triggerPipelineFlash(pendingFlash) }
            self.schedulePipelineLingerCleanupIfNeeded()
            self.schedule()
        }
        return made
    }

    /// What an open tray draws: reads live store inputs so SwiftUI observes updates while the tray is open, while
    /// reusing the last computed `ActionTrayContent` whenever the inputs (ignoring sub-second `now` drift) and minute
    /// tick are unchanged. Eliminates repeated O(T log T) sorting on row expand, height measurement, and typing redraws.
    func openContent(
        includeVerificationBatch: Bool,
        clockTick: Int,
        apiConnected: Bool? = nil
    ) -> ActionTrayContent {
        let inputs = gather()
        let tickMoved = cachedOpenClockTick != nil && cachedOpenClockTick != clockTick
        let clockMovedEnough = contentClock.map { abs(inputs.now.timeIntervalSince($0)) >= 1 } ?? true
        let cacheHit = content != nil
            && !changedWhileAway
            && (lastInputs.map { inputs.sameData(as: $0) } ?? false)
            && !(tickMoved && clockMovedEnough)
            && !(clockMoved && clockMovedEnough)

        var result: ActionTrayContent
        if cacheHit, let existing = content {
            result = existing
        } else {
            var made = syncWork(inputs)
            let pendingFlash = reconcilePipelineTransitions(on: &made, scheduleTimers: false)
            let dockChanged = publishedTaskDockCards != made.taskDockCards
            content = made
            publishedTaskDockCards = made.taskDockCards
            contentClock = inputs.now
            lastInputs = inputs
            clockMoved = false
            changedWhileAway = false
            stamp &+= 1
            cachedOpenVerificationStamp = nil
            cachedOpenVerificationBatch = nil
            #if DEBUG
            openWorked += 1
            #endif
            if dockChanged || pendingFlash != nil || pipelineTracker.hasPendingLingers {
                Task { @MainActor [weak self] in
                    guard let self else { return }
                    if dockChanged { self.taskDockRevision &+= 1 }
                    if let pendingFlash { self.triggerPipelineFlash(pendingFlash) }
                    self.schedulePipelineLingerCleanupIfNeeded()
                }
            }
            result = made
        }
        cachedOpenClockTick = clockTick

        let hasAPI = apiConnected ?? (AppModel.shared.api != nil)
        if includeVerificationBatch, hasAPI {
            if cachedOpenVerificationStamp != stamp || cachedOpenVerificationAPIConnected != hasAPI {
                cachedOpenVerificationBatch = AcceptAllVerifications.request(
                    conversation: inputs.conversation,
                    main: inputs.main,
                    group: inputs.group,
                    rows: result.verify,
                    todos: inputs.todos,
                    interactions: inputs.interactions,
                    shown: inputs.shown
                )
                cachedOpenVerificationStamp = stamp
                cachedOpenVerificationAPIConnected = hasAPI
            }
            result.verificationBatch = cachedOpenVerificationBatch
        } else {
            result.verificationBatch = nil
        }
        return result
    }

    func appeared() {
        shown += 1
        guard shown == 1, content != nil else { return }
        // Changed while away: the next draw works it out at once, so ask for that draw. Otherwise only the clock may have
        // moved meanwhile (a review turned overdue): worked out again in the background, as at the minute's tick.
        if changedWhileAway {
            revision &+= 1
            taskDockRevision &+= 1
        } else {
            tick()
        }
    }

    func disappeared() {
        let wasShown = shown
        shown = max(0, shown - 1)
        if wasShown > 0, shown == 0 {
            pipelineTracker.stopTimers { [weak self] in self?.pipelineHandoffFlash = $0 }
        }
    }

    /// The minute's tick: states that turn with the clock (a review overdue at the hour).
    func tick() {
        clockMoved = true
        schedule()
    }

    private func changed() {
        guard shown > 0 else { changedWhileAway = true; return }
        schedule()
    }

    private func schedule() {
        switch state {
        case .queued: return
        case .working: again = true
        case .idle:
            state = .queued
            Task { @MainActor [weak self] in await self?.refresh() }
        }
    }

    private func refresh() async {
        state = .working
        let inputs: ActionBarInputs
        if watching {
            inputs = gather()
        } else {
            watching = true
            inputs = withObservationTracking { gather() } onChange: { [weak self] in
                Task { @MainActor [weak self] in
                    guard let self else { return }
                    self.watching = false
                    self.changed()
                }
            }
        }
        #if DEBUG
        refreshed += 1
        #endif
        let previous = lastInputs, clock = clockMoved
        clockMoved = false
        lastInputs = inputs
        stamp &+= 1
        let mine = stamp
        let clockWork = clock && !(contentClock.map { abs(inputs.now.timeIntervalSince($0)) < 1 } ?? false)
        if clockWork || !(previous.map { inputs.sameData(as: $0) } ?? false) {
            let work = work
            var result = await Task.detached(priority: .userInitiated) { await work(inputs) }.value
            #if DEBUG
            worked += 1
            #endif
            if mine == stamp {
                _ = reconcilePipelineTransitions(on: &result, scheduleTimers: true)
                contentClock = inputs.now
                let dockChanged = publishedTaskDockCards != result.taskDockCards
                if result != content {
                    content = result
                    publishedTaskDockCards = result.taskDockCards
                    cachedOpenVerificationStamp = nil
                    cachedOpenVerificationBatch = nil
                    revision &+= 1
                    if dockChanged { taskDockRevision &+= 1 }
                } else if dockChanged {
                    publishedTaskDockCards = result.taskDockCards
                    taskDockRevision &+= 1
                }
            }
            #if DEBUG
            if mine != stamp { dropped += 1 }
            taken?(inputs, result)
            #endif
        }
        state = .idle
        if again {
            again = false
            schedule()
        }
    }

    /// Updates active/completed stage transition tracking and merges any still-lingering completed pipelines into `result`.
    /// Returns a newly triggered stage-handoff flash string when `scheduleTimers` is false (so `current()` defers writing
    /// observed state off the `body` pass).
    @discardableResult
    private func reconcilePipelineTransitions(
        on result: inout ActionTrayContent,
        scheduleTimers: Bool
    ) -> String? {
        pipelineTracker.reconcile(
            on: &result,
            scheduleTimers: scheduleTimers,
            onFlash: { [weak self] in self?.pipelineHandoffFlash = $0 },
            onLingerExpire: { [weak self] in self?.removeExpiredLingerPipelines($0) }
        )
    }

    private func triggerPipelineFlash(_ text: String) {
        pipelineTracker.triggerFlash(text) { [weak self] in
            self?.pipelineHandoffFlash = $0
        }
    }

    private func schedulePipelineLingerCleanupIfNeeded() {
        pipelineTracker.scheduleLingerCleanupIfNeeded { [weak self] in
            self?.removeExpiredLingerPipelines($0)
        }
    }

    private func removeExpiredLingerPipelines(_ expired: Set<String>) {
        guard var current = content else { return }
        let before = current.pipeline.items.count
        current.pipeline.items.removeAll { item in
            expired.contains(item.id) && RolePipelineDockLogic.effectiveState(item.summary) == .completed
        }
        if current.pipeline.items.count != before {
            content = current
            revision &+= 1
        }
    }

    // MARK: One per scope

    /// Whose bar it is: the conversation, its hub group, its key's computer and shown manager. Any of them changing
    /// in place (a switch to the same conversation on another computer or manager) is another bar.
    static func scope(_ conversation: String, key: SessionKey?, manager: String? = nil, itemManager: String? = nil) -> Scope {
        ActionBarModels.shared.scope(conversation, key: key, manager: manager, itemManager: itemManager)
    }

    static func model(_ conversation: String, key: SessionKey?, manager: String? = nil, itemManager: String? = nil) -> ActionBarModel {
        ActionBarModels.shared.model(conversation, key: key, manager: manager, itemManager: itemManager)
    }

    static func model(for scope: Scope, key: SessionKey?, itemManager: String? = nil) -> ActionBarModel {
        ActionBarModels.shared.model(for: scope, key: key, itemManager: itemManager)
    }

    static func existing(for scope: Scope) -> ActionBarModel? {
        ActionBarModels.shared.existing(scope)
    }

    /// The bar moved in place from `old` to another scope (`ActionBarModels.moved`).
    static func moved(from old: Scope, to new: Scope, key: SessionKey?, itemManager: String? = nil) {
        ActionBarModels.shared.moved(from: old, to: new, key: key, itemManager: itemManager)
    }
}

/// The bars' models, one per scope, the most recent `kept` of them.
@MainActor final class ActionBarModels {
    static let shared = ActionBarModels()

    private let kept: Int
    private let currentGroup: @MainActor () -> String
    private let resolveManager: @MainActor (SessionKey?, String?) -> String?
    private let make: @MainActor (ActionBarModel.Scope, SessionKey?, String?) -> ActionBarModel
    private var models: [ActionBarModel.Scope: ActionBarModel] = [:]
    private var order: [ActionBarModel.Scope] = []

    init(kept: Int = 16,
         currentGroup: @escaping @MainActor () -> String = { AppModel.shared.hub?.group ?? "" },
         resolveManager: @escaping @MainActor (SessionKey?, String?) -> String? = { key, itemManager in
             AppModel.shared.assistantShown(for: key, itemManager: itemManager)?.manager
         },
         make: @escaping @MainActor (ActionBarModel.Scope, SessionKey?, String?) -> ActionBarModel = { scope, key, itemManager in
             ActionBarModel { AssistantActionBar.inputs(scope.conversation, key: key, itemManager: itemManager) }
         }) {
        self.kept = kept
        self.currentGroup = currentGroup
        self.resolveManager = resolveManager
        self.make = make
    }

    convenience init(kept: Int = 16,
                     currentGroup: @escaping @MainActor () -> String = { AppModel.shared.hub?.group ?? "" },
                     make: @escaping @MainActor (String, SessionKey?) -> ActionBarModel) {
        self.init(kept: kept, currentGroup: currentGroup, resolveManager: { _, _ in nil }, make: { scope, key, _ in
            make(scope.conversation, key)
        })
    }

    func scope(_ conversation: String, key: SessionKey?, manager: String? = nil, itemManager: String? = nil) -> ActionBarModel.Scope {
        let resolvedManager = manager ?? resolveManager(key, itemManager)
        return ActionBarModel.Scope(conversation: conversation, group: key?.group ?? currentGroup(),
                                    machine: key?.machineID, manager: resolvedManager)
    }

    /// The model kept for `scope`, if any, without making one.
    func existing(_ scope: ActionBarModel.Scope) -> ActionBarModel? { models[scope] }

    func model(_ conversation: String, key: SessionKey?, manager: String? = nil, itemManager: String? = nil) -> ActionBarModel {
        let scope = self.scope(conversation, key: key, manager: manager, itemManager: itemManager)
        return model(for: scope, key: key, itemManager: itemManager)
    }

    func model(for scope: ActionBarModel.Scope, key: SessionKey?, itemManager: String? = nil) -> ActionBarModel {
        if let model = models[scope] {
            if order.last != scope { order.removeAll { $0 == scope }; order.append(scope) }
            return model
        }
        let model = make(scope, key, itemManager)
        models[scope] = model
        order.append(scope)
        if order.count > kept { models[order.removeFirst()] = nil }
        return model
    }

    /// The bar moved in place from `old` to `new` (another conversation, or the same one on another computer, hub group
    /// or manager; #41247 review): the model it left stops counting it shown, the one it shows now starts. Nothing
    /// changes when the scope is the same.
    func moved(from old: ActionBarModel.Scope, to new: ActionBarModel.Scope, key: SessionKey?, itemManager: String? = nil) {
        guard new != old else { return }
        existing(old)?.disappeared()
        model(for: new, key: key, itemManager: itemManager).appeared()
    }

    func moved(from old: ActionBarModel.Scope, to conversation: String, key: SessionKey?, manager: String? = nil, itemManager: String? = nil) {
        moved(from: old, to: scope(conversation, key: key, manager: manager, itemManager: itemManager), key: key, itemManager: itemManager)
    }
}

