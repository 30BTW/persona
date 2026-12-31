import Foundation
import Observation
import PersonaAppCore
import PersonaWire
import UIKit

/// Hub-wide todo list management (docs/assistant/todos.md, issue #401):
/// The hub's todos, cached locally in StateCache, refreshed on {"type":"todos"} WS event and (re)connect.
/// Supports 404 gracefully (older hubs without todos support: hides entrance, no error).
@MainActor @Observable
final class TodoStore {
    static let shared = TodoStore(managers: .live, pushes: .live, openReads: .live, followsScene: true)
    /// The app's own store once made, told when the tab in front changes (`frontChanged`) without being made for it.
    static weak var sceneStore: TodoStore?

    /// Lightweight observable carrier for the shared store's `quiet` set so `AppModel.countBadges()`, `watchMutes()`,
    /// and `isQuiet(_:)` can read and observe quiet tasks without forcing synchronous `TodoStore.shared`
    /// initialization during cold launch (P1 / P10).
    @MainActor @Observable
    final class QuietObserver {
        var quiet = QuietTasks()
    }

    static let quietObserver = QuietObserver()

    /// Whether `TodoStore.shared` has been instantiated yet (used by cold-start decoupling tests).
    static var hasSharedInstance: Bool { sceneStore != nil }

    var todos: [TodoItem] = [] {
        didSet {
            todosRevision &+= 1
            guard !applyingPreparedDiskCache, !applyingPreparedLanding else { return }
            adoptDerived(index: Self.index(todos), quiet: QuietTasks(todos), taskFollowers: Self.taskFollowers(todos))
        }
    }

    /// Sets what is derived from `todos`, each only when it changed; worked out here on a change of `todos`, or off the
    /// main actor before a read lands (`landPrepared`).
    func adoptDerived(index: [String: TodoItem], quiet q: QuietTasks, taskFollowers f: Set<String>) {
        byID = index
        listsEachTodoOnce = index.count == todos.count
        if q != quiet {
            quiet = q // read by the badges and the Mac's menu bar: told only when it changes
            if Self.sceneStore === self, Self.quietObserver.quiet != q {
                Self.quietObserver.quiet = q
            }
        }
        if f != taskFollowers { taskFollowers = f } // read by Move To…: told only when it changes (P5)
    }
    /// The Agents that follow their task (#11391, rule 1 of the placement): the active Agents of the open to-dos a
    /// conversation supervises (a direction's leader or the main conversation), as "machine/session". Move To… is not
    /// offered for them or the sub-agent sessions under them; the hub's 409 `direction_supervised_task` covers a lag.
    var taskFollowers: Set<String> = []
    var byID: [String: TodoItem] = [:]
    /// The quiet tasks and their agents (#1731), which stay off the island, notifications and badges.
    var quiet = QuietTasks()
    var loading = false
    /// false when GET /api/v1/todos returned 404 (old hub without todos)
    var isSupported = true
    var spacesSupported = false
    var changingSpaces = false
    var error: String?

    // MARK: The V1 list's data (#10465, docs/apple/ios.md "To-dos (V1, #10465)")

    /// Each row's view by to-do id, as the last read of the list had them; none from an older manager. Kept apart from
    /// `todos`: a change to a view alone (a run's latest line) redraws nothing that reads the facts, and tells the watch
    /// and the widgets nothing (`hubListChanged`).
    var views: [String: TodoSummary] = [:] {
        didSet { viewsRevision &+= 1 }
    }
    /// Bumped on every change of `todos` and of `views`: what `supersededFailedStarts(now:)` keeps its last result by.
    @ObservationIgnored private(set) var todosRevision: UInt64 = 0
    @ObservationIgnored private(set) var viewsRevision: UInt64 = 0
    @ObservationIgnored private var supersededMemo: SupersededMemo?
    #if DEBUG
    /// How many times `supersededFailedStarts(now:)` worked its set out rather than reusing it (tests).
    @ObservationIgnored private(set) var supersededWorkedOut = 0
    #endif
    /// The list's counts as the hub sent them; nil from a hub without them. Pages read `countsSource`.
    var counts: TodoCounts?
    /// The board's due buckets as the last read had them (#19376, the list's By Due Date): nil from a hub that sends
    /// none, and until the first read. Not kept across launches: the buckets move at midnight.
    var due: TodoBoardDue?
    /// The places (`GET /api/v1/todos/places`), read with the list while V1 is on and the hub lists `todo_places`.
    var places: TodoPlaces?
    /// When the hub last answered a read of the list (kept with the views): the list says it while the hub is out of reach.
    var readAt: Date?
    /// How many reads of the list have begun: a write the hub answered is let go once a read begun after it has landed
    /// (`TodoOutbox`).
    @ObservationIgnored var readsBegun = 0
    /// The `readAt` the views' cache entry was last written with.
    @ObservationIgnored var readAtKept: Date?
    /// Whether the views are known: kept from the last run, or a read of the list ended (answered or failed). Until
    /// then the V1 list draws nothing rather than filing its rows by the app's rules first and by the views a moment
    /// later.
    var viewsRead = false
    /// Every To-dos number the pages show (docs/apple/ios.md "Filing and counts"), counted while V1 is on.
    let countsSource: TodoCountsSource

    @ObservationIgnored let reads = CoalescedRefresh()
    /// How a push is answered (`pushed`): the app's store waits between them, asks the revision first, and waits for the
    /// pages while they are not in front; a test's own store reads at once unless it says otherwise.
    @ObservationIgnored let pushes: Pushes
    @ObservationIgnored let openReads: OpenReads
    /// The last read the hub answered (the list, or 304 for the tag sent): when, on which connection of the event socket,
    /// after which return to the front, from which hub and account. A conversation opening within `OpenReads.fresh` of it
    /// reads nothing (`conversationOpened`).
    @ObservationIgnored var lastAnswered: (at: ContinuousClock.Instant, scope: OpenScope, hub: ServerConfig)?
    /// The last read failed: the next opening reads.
    @ObservationIgnored var lastReadFailed = false
    /// The connection and return to the front the last opening read on: the first opening on a new one reads.
    @ObservationIgnored var openedOn: OpenScope?
    /// When a notification, a widget or the lock screen last brought the person in (`openedFromOutside`).
    @ObservationIgnored var outsideOpenAt: ContinuousClock.Instant?
    /// Counts the app's returns to the front (`cameToFront`).
    @ObservationIgnored var frontReturns = 0
    /// A push came after the pushed reads' loop last looked: it reads once more.
    @ObservationIgnored var pushDirty = false
    @ObservationIgnored var pushAPI: APIClient?
    @ObservationIgnored var pushLoop: (id: Int, task: Task<Void, Never>)?
    @ObservationIgnored var pushLoops = 0
    /// The wait for the pages while they are not in front: cancelled when one comes back.
    @ObservationIgnored var hiddenWait: Task<Void, Never>?
    /// When the last pushed read (of the list, or of its revision) ended, on `pushes.now`'s clock: a pushed read waits
    /// until `pushes.cooldown` after it. The owner's own reads (a write's confirmation, a pull, a page coming up) do not
    /// move it.
    @ObservationIgnored var listReadEnded: ContinuousClock.Instant?
    /// When the owner last read the list themselves (`ownerRead`): within `pushes.cooldown` of it, pushed reads wait only
    /// `pushes.ownerFloor` after the last one, so the hub's echo of their write and an Agent starting on it show soon.
    @ObservationIgnored var ownerReadAt: ContinuousClock.Instant?
    /// An owner read took over a push that waited for the cooldown (`ownerRead`) when `readsBegun` was this: the push stays
    /// owed until a read begun after it succeeds; if that read fails, the push is put back (`fetch`).
    @ObservationIgnored var pushCoveredAfter: Int?
    /// The pushed read's wait for the cooldown to pass: cancelled by a push that cannot wait (`pushed(now:)`).
    @ObservationIgnored var cooldownWait: Task<Void, Never>?
    /// A push that cannot wait came while the pushed reads' loop was waiting: the next read goes at once.
    @ObservationIgnored var pushUrgent = false
    /// The hub-wide to-do revision the rows held are current at (#13804): from the list's own header, or a revision
    /// read made before the list read that landed. nil: not known, and the next push reads the list.
    @ObservationIgnored var revision: String?
    /// The to-do write high-water mark of the last list answer; 0 from an older hub.
    var syncedWriteSeq: UInt64 = 0
    /// Unknown ids for which an explicit full refetch completed: the legacy-hub grace path may call them gone.
    var legacyRefetchDone: Set<String> = []
    /// Changes on every confirmation, including a second read whose set membership did not change.
    var legacyRefetchVersion = 0
    @ObservationIgnored var missingFirstSeen: [String: Date] = [:]
    @ObservationIgnored var missingEnsures: [String: Task<Void, Never>] = [:]
    /// Core Task ids whose detail row was fetched for the waiting-state version (`coreDetailVersion`): a list refresh
    /// merges the new summary onto the rich row and skips the detail read while `updatedAt` and the waiting state stay put.
    @ObservationIgnored var coreDetailVersions: [String: CoreDetailVersion] = [:]
    /// The current run cards used in the last Core view derivation. They are not persisted: AppModel restores and updates them.
    @ObservationIgnored var runtimeInteractions: [Interaction] = []
    /// The revision a pushed read was told before it read the list, and how many reads had begun then: a read begun
    /// after that is at least as new, when its answer names none of its own.
    @ObservationIgnored var revisionAsked: (tag: String, readsBefore: Int)?
    @ObservationIgnored var mutationRevision = 0
    /// The last read whose answer was thrown away for a change made here while it was out, and the last read that landed
    /// (their `readsBegun` numbers): `pushedRead` reads its push again only when a read begun for it or after it was
    /// thrown away and no read begun after the push landed.
    @ObservationIgnored var lastThrownByChange = 0
    @ObservationIgnored var lastLanded = 0
    @ObservationIgnored var activeReadRevision: Int?
    @ObservationIgnored var generation = 0
    @ObservationIgnored var lastPushed: [String: TodoItem]
    @ObservationIgnored let cacheWriter: (@MainActor ([TodoItem]) -> Void)?
    @ObservationIgnored let hubListChanged: @MainActor () -> Void
    @ObservationIgnored let managers: Managers
    /// Match the snapshot and Inbox cache cadence. The list still updates as soon as the hub answers.
    @ObservationIgnored let saver = Throttle(gap: .seconds(60))
    @ObservationIgnored let v1: V1
    /// The views' cache entry is rewritten as a run's line moves: at most once per `Timing.saveGap`, and at once when the
    /// scene leaves the front.
    @ObservationIgnored let viewSaver: Throttle
    /// The moments the rows' views change by time alone (their `next_change_at`), soonest first, parsed once per
    /// change of the views while V1 is on (P4): only those of the views the hub filed (`timedMoments`).
    @ObservationIgnored var changes: [Date] = []
    /// The rows whose views the hub filed itself in the last read that landed (a legacy list's, not a Core Task's,
    /// whose view is derived here); nil until one lands, when every row that is not a Core Task counts.
    @ObservationIgnored var filedViews: Set<String>?
    @ObservationIgnored var changeTimer: Task<Void, Never>?
    @ObservationIgnored var timedFor: Date?
    /// The last moment the timer gave up on: its reads still said it (the hub's clock behind this one), so a push files it.
    @ObservationIgnored var firedFor = Date.distantPast
    /// The moment the timer last read for, and how many times: a read that still says it is tried again later.
    @ObservationIgnored var timerReads: (moment: Date, count: Int)?
    @ObservationIgnored var lastTimerRead = Date.distantPast
    /// Ends the first V1 launch's wait for the views (`viewsRead`) when the first read is slow.
    @ObservationIgnored var holdTimer: Task<Void, Never>?
    /// The hub listed `todo_places` in this run: its places are read on when a later hello leaves it out (a manager
    /// reconnecting, as `TodosV1` keeps the view), so the place the owner picked never widens under them; only a 404 or
    /// 405, or another hub, takes them away (plan S2-1).
    @ObservationIgnored var placesListed = false
    /// The client the places route answered "not there" (404, 405): asked again only once the hello lists `todo_places`
    /// anew, or for another hub or assistant, not on every read of the list (a 304 included).
    @ObservationIgnored var placesRefused: APIClient?
    /// Whether the last hello read listed `todo_places`: one that lists it again asks the route again.
    @ObservationIgnored var placesFeature = false
    /// Counts again each `Timing.rulesTick` while a row is filed by the app's own rules, which read the clock.
    @ObservationIgnored var rulesClock: Task<Void, Never>?
    /// The scene is in front: the timer runs only then (P9).
    @ObservationIgnored var active = true
    @ObservationIgnored private var sceneObservers: [NSObjectProtocol] = []
    /// True once initial disk cache hydration has completed (immediately true when `cachedTodos` was supplied in memory).
    var isDiskCacheLoaded = false
    @ObservationIgnored var diskLoadTask: Task<Void, Never>?
    @ObservationIgnored var applyingPreparedDiskCache = false
    /// A read's list lands with its index and sets worked out off the main actor (`landPrepared`): `todos`' didSet
    /// works out nothing again.
    @ObservationIgnored var applyingPreparedLanding = false
    nonisolated static let stateName = "todo-items"
    nonisolated static let viewStateName = "todo-view"

    /// What the V1 list needs besides the rows (#10465): whether V1 is on, the hub's to-do features, the sessions to
    /// file a row without a view, the views' own cache entry (written only while V1 is on), the client the
    /// `next_change_at` timer reads through (nil: the app's hub, as every automatic read), and how long things wait.
    struct V1 {
        var isOn: @MainActor () -> Bool
        var features: @MainActor () -> TodoFeatures
        /// The sessions of the given rows' Agents, each read through its own cell (`AppModel.session(_:)`), so the
        /// counts watch only theirs.
        var lookup: @MainActor ([TodoItem]) -> TodosLogic.SessionLookup?
        var loadCache: @MainActor () -> TodoViewCache?
        /// Off-main-actor view cache reader used during async cold-start disk hydration when `cachedTodos == nil`.
        var loadCacheAsync: (@Sendable (URL?) -> TodoViewCache?)? = nil
        /// nil: take the entry away.
        var saveCache: (@MainActor (TodoViewCache?) -> Void)?
        /// The client the store's own reads go through (the timer's, V1 coming on); nil: the app's hub.
        var api: @MainActor () -> APIClient? = { nil }
        /// The time the rows are filed at: the app's own rules read it (tests move it).
        var now: @MainActor () -> Date = { Date() }
        /// The list's writes still on this device (`TodoOutbox.pending`): the rows and the numbers show them at once.
        var pending: @MainActor () -> [String: TodoCountsSource.Pending] = { [:] }
        /// The answers still on this device (`TodoOutbox.answering`): their asks count as answered at once.
        var answering: @MainActor () -> [String: Set<String>] = { [:] }
        /// The hub's current pending run cards, used to restore runtime asks absent from the narrow Core list/detail.
        var interactions: @MainActor () -> [Interaction] = { [] }
        /// The hub answered read `n` of the list (`readsBegun`), which has landed: the list's writes it shows are let go,
        /// those that could not reach it go again. Only while V1 is on: no write is made without it.
        var answered: @MainActor (_ read: Int) -> Void = { _ in }
        var timing = Timing()

        /// How long the store waits (tests make these short).
        struct Timing {
            /// How long after a row's `next_change_at` it is read again: the hub's clock may be a little behind this one.
            var slack: TimeInterval = 1
            /// A moment the timer's read still showed is read again after each of these, then left to the next push.
            var retries: [TimeInterval] = [5, 30]
            /// The timer never reads sooner than this after its last read, whatever moments the hub sends.
            var floor: TimeInterval = 5
            /// How long the first V1 launch without kept views waits for the first read before the rows are drawn by
            /// the app's own rules.
            var hold: TimeInterval = 1
            /// The views' cache entry: written this long after a quiet spell, then at most once per `saveGap`.
            var saveFirst: Duration = .seconds(2)
            var saveGap: Duration = .seconds(15)
            /// How often rows filed by the app's own rules are counted again, as today's list files them again.
            var rulesTick: TimeInterval = 60
        }

        static var live: V1 {
            .init(isOn: { TodosV1.shared.isOn }, features: { AppModel.shared.todoFeatures },
                  lookup: { rows in
                      let app = AppModel.shared
                      return TodosLogic.makeSessionLookup(TodosLogic.linkedSessions(of: rows, hubGroup: app.hub?.group ?? "",
                                                                                    session: { app.session($0) }))
                  },
                  loadCache: { nil },
                  loadCacheAsync: { folder in StateCache.load(TodoStore.viewStateName, as: TodoViewCache.self, in: folder) },
                  saveCache: { cache in
                      if let cache { StateCache.save(TodoStore.viewStateName, cache) } else { StateCache.remove(TodoStore.viewStateName) }
                  },
                  pending: { TodoOutbox.shared.pending },
                  answering: { TodoOutbox.shared.answering },
                  interactions: {
                      let app = AppModel.shared
                      let group = app.hub?.group ?? ""
                      return app.aggregatePendingInteractions.filter { $0.group == group }
                  },
                  answered: { TodoOutbox.shared.hubAnswered(read: $0) })
        }
    }

    /// Whose a to-do is on a hub with several managers (docs/assistant/managers.md "Pages"): the list is the hub's merged
    /// one, each to-do stamped with its `manager`; the pages list the current assistant's, a new one is made for it, and
    /// a change to one goes to its own manager.
    struct Managers {
        /// The current assistant's scope; nil with one manager (nothing is filtered or named).
        var scope: @MainActor () -> AssistantScope?
        /// The manager a request about a thing stamped with one names (`AppModel.itemManager`): none for the default's.
        var naming: @MainActor (String?) -> String?
        /// Whether the hub answered its roster in this run (`AppModel.rosterAsked`): before it has, a new to-do names
        /// no manager (`AppModel.namedAssistant`).
        var known: @MainActor () -> Bool = { true }
        /// The app's, asked each time: the store is first made while `AppModel.shared` restores what it saved.
        static var live: Managers {
            .init(scope: { AppModel.shared.assistantScope }, naming: { AppModel.shared.itemManager($0) },
                  known: { AppModel.shared.rosterAsked })
        }
        /// As `model` has them (the app's; a test's own model).
        static func of(_ model: AppModel) -> Managers {
            .init(scope: { [weak model] in model?.assistantScope }, naming: { [weak model] in model?.itemManager($0) },
                  known: { [weak model] in model?.rosterAsked == true })
        }
        /// One manager: a store of a test's own, which goes by no app's roster.
        static var one: Managers { .init(scope: { nil }, naming: { _ in nil }) }
    }

    /// Whose a new to-do is: the current assistant's, or the assistant's whose thing (an agent, a project's computer)
    /// it is made for, by that thing's `manager` stamp.
    enum Owner {
        case current
        case of(String?)
    }

    /// The manager a new to-do of `owner` is made for and stamped with; nil with one manager, and before the roster is
    /// read.
    func manager(of owner: Owner) -> String? {
        guard managers.known(), let scope = managers.scope() else { return nil }
        switch owner {
        case .current: return scope.current
        case .of(let stamp): return scope.owner(stamp)
        }
    }

    /// The open to-dos a thing stamped `manager` (an agent, a project's computer) can be linked to: its own
    /// assistant's, whichever is current (docs/assistant/managers.md "Pages"). All of them with one manager.
    func openTodos(of manager: String?) -> [TodoItem] {
        guard let scope = managers.scope() else { return todos.filter { !$0.isDone } }
        let owner = scope.owner(manager)
        return todos.filter { !$0.isDone && scope.owner($0.manager) == owner }
    }

    /// Reads the list unless it is still the one tagged (`APIClient.todos(etag:)`); tests answer it themselves.
    typealias Read = @MainActor (APIClient, String?) async throws -> TodosPage
    let read: Read
    /// The last list read, its views and counts, and its tag: when the hub says it did not change (304), they are
    /// applied again, as a full read of them would have been, without reading them (#9590).
    var lastRead: (etag: String, page: TodosPage)?

    /// `followsScene`: the app's own store, whose `next_change_at` timer stops while the scene is not in front.
    init(cachedTodos: [TodoItem]? = nil,
         cacheFolder: URL? = nil,
         cacheWriter: (@MainActor ([TodoItem]) -> Void)? = { StateCache.saveIfChanged(TodoStore.stateName, $0) },
         hubListChanged: @escaping @MainActor () -> Void = {
        AppModel.shared.summariesChanged() // its questions name their tasks
    }, managers: Managers = .one, read: @escaping Read = { try await $0.todos(etag: $1) }, v1: V1 = .live,
         pushes: Pushes = .immediate, openReads: OpenReads = OpenReads(), followsScene: Bool = false) {
        self.read = read
        self.pushes = pushes
        self.openReads = openReads
        self.managers = managers
        self.v1 = v1
        viewSaver = Throttle(first: v1.timing.saveFirst, gap: v1.timing.saveGap)
        countsSource = TodoCountsSource(scope: managers.scope, lookup: v1.lookup, now: v1.now, pending: v1.pending,
                                        answering: v1.answering)
        let initial = cachedTodos ?? []
        let initialIndex = Self.index(initial)
        todos = initial
        byID = initialIndex
        listsEachTodoOnce = initialIndex.count == initial.count
        quiet = QuietTasks(initial)
        taskFollowers = Self.taskFollowers(initial) // as `todos`' didSet would, which a stored initial value skips
        lastPushed = initialIndex
        self.cacheWriter = cacheWriter
        self.hubListChanged = hubListChanged
        isDiskCacheLoaded = cachedTodos != nil
        if cachedTodos != nil, v1.isOn(), let kept = v1.loadCache() {
            applyKeptViewCache(kept, matching: initialIndex, isEmptyList: initial.isEmpty)
        }
        if followsScene {
            Self.sceneStore = self
            if Self.quietObserver.quiet != quiet { Self.quietObserver.quiet = quiet }
            active = UIApplication.shared.applicationState == .active
            let center = NotificationCenter.default
            sceneObservers.append(center.addObserver(forName: UIApplication.didBecomeActiveNotification, object: nil, queue: .main) {
                @Sendable [weak self] _ in MainActor.assumeIsolated { self?.sceneActive(true) }
            })
            sceneObservers.append(center.addObserver(forName: UIApplication.willResignActiveNotification, object: nil, queue: .main) {
                @Sendable [weak self] _ in MainActor.assumeIsolated { self?.sceneActive(false) }
            })
        }
        if cachedTodos == nil {
            startAsyncDiskLoad(folder: cacheFolder)
        }
        boundHold()
        // Switching assistants counts again inside the source: the clock follows whatever moved `byRules`.
        countsSource.byRulesChanged = { [weak self] in self?.armRulesClock() }
        // Counted once the app is made: the current assistant is the app model's, which may be making this store now.
        Task { @MainActor [weak self] in self?.recount() }
    }

    /// The current assistant's scope for this store; nil with one manager.
    var scope: AssistantScope? { managers.scope() }

    /// The to-dos the pages list: the current assistant's, on a hub with several. `todos` stays whole: an agent's to-do
    /// and a quiet task are found whichever assistant's they are, and another assistant's opens from a link as itself.
    var scopedTodos: [TodoItem] {
        guard let scope = managers.scope() else { return todos }
        return todos.filter { scope.has($0.manager) }
    }
    var openTodos: [TodoItem] { scopedTodos.filter { !$0.isDone } }

    /// The to-dos belonging to `shown` (when provided) or the current assistant scope, preserving `byID` indexing.
    func scopedTodos(shown: AssistantLists.Shown?) -> [TodoItem] {
        let activeScope = shown == nil ? scope : nil
        return byID.values.filter { todo in
            if let shown { return shown.owns(todo.manager) }
            if let activeScope { return activeScope.has(todo.manager) }
            return true
        }
    }

    /// Calm superseded info when a failed start is covered by a related active or finished to-do, or marked superseded
    /// by the hub's view (#21809).
    func supersededInfo(for todo: TodoItem, now: Date = .now) -> TodoSupersededInfo? {
        let view = views[todo.id]
        let target: TodoSupersededTarget? = (todo.failedToStart(view: view) || todo.isSuperseded(view: view))
            ? TodoTriageLogic.supersededFailedStartTargets(todos, now: now, views: views)[todo.id]
            : nil
        return TodoTriageLogic.supersededSummary(
            view: view,
            superseded: todo.isSuperseded(view: view) || target != nil,
            target: target,
            titleOf: { self.byID[$0]?.title }
        )
    }
    /// The last `supersededFailedStarts(now:)`: the revisions it was worked out from, the moments it holds between, and
    /// the set.
    private struct SupersededMemo {
        let todos: UInt64, views: UInt64
        let from: Date, until: Date
        let ids: Set<String>
    }

    /// `TodoTriageLogic.supersededFailedStarts(todos, now:, views:)`, worked out once per list and views (#40471): the
    /// action bar, the widget snapshot, the badge and the to-do page ask for the same set. The clock only counts for a
    /// to-do put off until a date (`somedayUntil`), so a set holds from the last such date at or before the moment it was
    /// worked out until the next one after it. A set it reuses reads nothing a view observes: a caller that must follow the
    /// list reads `todos` / `byID` and `views` itself, as the action bar and the badge do; the widget snapshot is written on
    /// `hubListChanged`, and the to-do page asks from an action.
    func supersededFailedStarts(now: Date = .now) -> Set<String> {
        if let m = supersededMemo, m.todos == todosRevision, m.views == viewsRevision, m.from <= now, now < m.until {
            return m.ids
        }
        let ids = TodoTriageLogic.supersededFailedStarts(todos, now: now, views: views)
        #if DEBUG
        supersededWorkedOut += 1
        #endif
        let dates = todos.compactMap(\.somedayUntil)
        supersededMemo = SupersededMemo(todos: todosRevision, views: viewsRevision,
                                        from: dates.filter { $0 <= now }.max() ?? .distantPast,
                                        until: dates.filter { $0 > now }.min() ?? .distantFuture, ids: ids)
        return ids
    }

    /// Keeps a set worked out off the main actor for the list and views now held (`landPrepared`): the next ask reuses it
    /// instead of working it out on the main actor while the owner types or scrolls.
    func adoptSuperseded(_ prepared: PreparedLanding.Superseded) {
        supersededMemo = SupersededMemo(todos: todosRevision, views: viewsRevision, from: prepared.from,
                                        until: prepared.until, ids: prepared.ids)
    }

    /// Whether `byID` holds every to-do of `todos` (no id twice): a set worked out from one is the other's too. Kept with
    /// the list and not observed: reading it from a view's `body` does not make the view follow `todos` as well as `byID`.
    @ObservationIgnored var listsEachTodoOnce = true

    /// The To-dos badge (the drawer, the Mac's sidebar): the current assistant's open todos, quiet tasks left out (#1731,
    /// the main conversation tells about them). The list itself still has them.
    var badgeCount: Int {
        let scoped = scopedTodos
        let superseded = scoped.contains(where: \.failedToStart) ? supersededFailedStarts(now: .now) : Set<String>()
        return scoped.count { Self.countsForOwner($0, view: views[$0.id], superseded: superseded.contains($0.id)) }
    }

    /// Whether an open to-do counts in the badge: one the owner made (no `origin`), or one a conversation handed out that
    /// waits on the owner (a decision, a check only they can do, a delivery for them to accept). A handed-out task nothing
    /// works on is its supervisor's to pick up, not the owner's, so it is not counted, as the web's `ownerNeeds` leaves
    /// it out (docs/designs cards rule 2, #13702). Superseded failed starts are closed history and never count (#21809).
    static func countsForOwner(_ todo: TodoItem, view: TodoSummary? = nil, superseded: Bool = false) -> Bool {
        guard !todo.isDone, !todo.quiet, !superseded, view?.isSuperseded != true else { return false }
        if (todo.origin ?? "").isEmpty { return true }
        return todo.waitsForOwner || todo.reviewState == .userCheck || todo.delivery?.waitsForOwner == true
    }

    /// The manager a request about to-do `id` names: its own, as the list stamped it, whichever assistant is current
    /// (docs/protocol/protocol.md "Per-manager routing"); none for the default's, or one the list doesn't have.
    func named(_ id: String) -> String? { managers.naming(byID[id]?.manager) }

    /// Shared offline error returned when a task/to-do mutation has no connected hub client.
    nonisolated static func notConnectedError() -> APIError {
        APIError(status: 0, message: String(localized: "Not connected to a hub [Todo Store 04f822]"))
    }

    /// The client a change to to-do `id` goes through: the one given (tests) or the hub's, naming the to-do's manager.
    func client(for id: String, api injected: APIClient? = nil) -> APIClient? {
        (injected ?? AppModel.shared.api)?.manager(named(id))
    }

    func requireClient(for id: String, api injected: APIClient? = nil) throws -> APIClient {
        guard let api = client(for: id, api: injected) else { throw Self.notConnectedError() }
        return api
    }

    /// A write reply can omit the manager stamp and classification carried by the list.
    func stamped(_ answer: TodoItem, as manager: String?, routes: TaskRouteFeatures) -> TodoItem {
        var answer = answer
        answer.manager = answer.manager ?? manager
        if let previous = byID[answer.id] {
            // A Core Task write receipt is narrow scalars only; fold it onto the loaded row so its agents, supervision,
            // asks, delivery, origin, checks and existing views survive the write. A full legacy reply replaces as before.
            if answer.coreWriteReceipt, previous.domain == .task {
                answer = previous.mergingCoreWrite(answer, routes: routes)
                answer.manager = answer.manager ?? manager
                // The next list refresh re-reads the detail (asks, supervision, agents) rather than trusting the older
                // cached detail across a committed write.
                coreDetailVersions.removeValue(forKey: answer.id)
            }
            answer.keepListClassification(from: previous)
        }
        answer.applyTaskRouteFeatures(routes)
        return answer
    }

    func forget() {
        generation += 1
        lastRead = nil
        reads.reset()
        pushLoop?.task.cancel()
        pushLoop = nil
        hiddenWait?.cancel()
        hiddenWait = nil
        cooldownWait?.cancel()
        cooldownWait = nil
        listReadEnded = nil
        pushUrgent = false
        ownerReadAt = nil
        lastAnswered = nil
        lastThrownByChange = 0
        lastLanded = 0
        lastReadFailed = false
        openedOn = nil
        outsideOpenAt = nil
        pushCoveredAfter = nil
        pushDirty = false
        pushAPI = nil
        revision = nil
        revisionAsked = nil
        syncedWriteSeq = 0
        legacyRefetchDone = []
        legacyRefetchVersion = 0
        missingFirstSeen = [:]
        for task in missingEnsures.values { task.cancel() }
        missingEnsures = [:]
        coreDetailVersions = [:]
        filedViews = nil
        activeReadRevision = nil
        loading = false
        changingSpaces = false
        todos = []
        error = nil
        isSupported = true
        spacesSupported = false
        persist([])
        flushCache() // the previous hub's rows must not survive a switch or sign-out
        views = [:]
        counts = nil
        due = nil
        places = nil
        placesListed = false
        placesRefused = nil
        placesFeature = false
        readAt = nil
        readAtKept = nil
        viewsRead = false
        changes = []
        firedFor = .distantPast
        timerReads = nil
        armTimer()
        if v1.isOn() { countsSource.reset() }
        armRulesClock()
        // Whether V1 is on or not (it may have been for the last hub), and now: a write of the last hub's views still
        // waiting is replaced, so it cannot land after this.
        if let save = v1.saveCache {
            viewSaver.run { save(nil) }
            viewSaver.flush()
        }
        boundHold()
    }

    /// V1 came on (a hello listed the view, or the owner picked a hub whose last hello did) or went off (another hub's
    /// pages, without it): what only V1 reads is brought up to date from what the last read had, or let go.
    func v1Changed() {
        let on = v1.isOn()
        changes = on ? timedMoments(views) : []
        armTimer()
        if on {
            recount()
            persistView()
            boundHold()
            automaticReload(api: v1.api()) // and the places, which only V1 reads
        } else {
            countsSource.reset()
            holdTimer?.cancel()
            armRulesClock()
        }
    }

    func apply(_ list: [TodoItem], recounting: Bool = true) {
        guard list != todos else { return }
        todos = list
        persist(list)
        if recounting { recount() }
    }

    /// The views and counts of a read, each set only when it changed. Kept while V1 is off too, so V1 coming on in this
    /// run has them; their moments are parsed, and they are written down, only while it is on.
    /// `viewsUnchanged`: the caller already knows `newViews` equal the views held (compared off the main actor).
    func applyView(_ newViews: [String: TodoSummary], _ newCounts: TodoCounts?, viewsUnchanged: Bool = false) {
        let viewsChanged = !viewsUnchanged && newViews != views, countsChanged = newCounts != counts
        if viewsChanged { views = newViews }
        if countsChanged { counts = newCounts }
        guard v1.isOn() else { return }
        if viewsChanged { changes = timedMoments(newViews) }
        if viewsChanged || countsChanged { persistView() }
        armTimer()
    }

    /// AppModel's pending interactions changed. Rebuild only the derived Core views; no list request is needed, and a
    /// card that disappeared is removed immediately instead of surviving in the previous view's asks.
    func refreshRuntimeInteractions() {
        guard v1.isOn(), !todos.isEmpty else { return }
        let next = v1.interactions()
        guard next != runtimeInteractions else { return }
        runtimeInteractions = next
        var updated = views
        var changed = false
        for item in todos where item.corePhase != nil {
            let view = CoreTaskViewBuilder.view(for: item, previous: views[item.id], interactions: next)
            if updated[item.id] != view {
                updated[item.id] = view
                changed = true
            }
        }
        guard changed else { return }
        applyView(updated, counts)
        recount()
    }

    static func appInteractionsChanged() {
        sceneStore?.refreshRuntimeInteractions()
    }

    func todo(id: String) -> TodoItem? {
        byID[id]
    }

    /// The id to-do `id`'s view lists for its decision asked at `round` (the accept route's `asked_at`), so an answer
    /// from the Needs You tray moves the numbers as one from its row does; "" when its view lists none.
    func askID(todo id: String, round: String) -> String {
        let moment = JSON.parseDate(round)
        return views[id]?.asks?.first { ask in
            guard let r = ask.round else { return false }
            return r == round || (moment != nil && JSON.parseDate(r) == moment)
        }?.id ?? ""
    }

}
