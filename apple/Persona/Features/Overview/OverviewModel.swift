import Foundation
import Observation
import PersonaWire

/// Typed destinations opened when tapping Morning Overview tiles, exceptions, Needs You rows, or Today items.
nonisolated enum OverviewDestination: Hashable, Sendable {
    case computers
    case machine(MachineRef)
    case tokens
    case knowledge
    case calendar
    case todo(String)
    case routine
    case agent(SessionKey)
}

/// Captures the active hub and assistant scope so hub/manager switches cancel stale reads and clear old data.
nonisolated struct OverviewHubBinding: Equatable, Sendable {
    var group: String
    var url: URL
    var manager: String?
}

/// One existing Hub owner-waiting item shown in Overview's Needs You section.
nonisolated struct OverviewNeedsYouItem: Identifiable, Hashable, Sendable {
    var id: String
    var title: String
    var subtitle: String?
    var symbol: String
    var destination: OverviewDestination
}

/// One pre-formatted row in Overview's Today timeline (P4: formatting stays outside SwiftUI `body`).
nonisolated struct OverviewTimelineRow: Identifiable, Hashable, Sendable {
    var id: String
    var title: String
    var kind: OverviewScheduleItem.Kind
    var timeText: String
    var endText: String?
    var isPast: Bool
    var isOngoing: Bool
    var symbol: String
    var destination: OverviewDestination?
}

/// Pre-formatted snapshot for the Computers morning tile.
nonisolated struct OverviewComputersSnapshot: Equatable, Sendable {
    var summary: OverviewSummary.Computers
    var machineRefs: [String: MachineRef]
    var onlineText: String
    var cpuText: String
    var memText: String
    var isLoaded: Bool
    var hasError: Bool

    static let empty = OverviewComputersSnapshot(
        summary: OverviewSummary.Computers.compute(
            machines: [],
            historyByMachine: [:],
            now: .distantPast,
            calendar: Calendar(identifier: .gregorian)
        ),
        machineRefs: [:],
        onlineText: "",
        cpuText: "—",
        memText: "—",
        isLoaded: false,
        hasError: false
    )
}

/// Pre-formatted snapshot for the Tokens morning tile.
nonisolated struct OverviewTokensSnapshot: Equatable, Sendable {
    var summary: OverviewSummary.Tokens
    var todayText: String
    var deltaText: String?
    var deltaIsUp: Bool
    var quotaAccountName: String?
    var quotaWindowLabel: String?
    var quotaRemainingFraction: Double?
    var quotaRemainingText: String?
    var quotaResetText: String?
    var quotaTone: UsageWindows.Tone?
    var quotaStale: Bool
    var isLoaded: Bool
    var hasError: Bool

    static let empty = OverviewTokensSnapshot(
        summary: OverviewSummary.Tokens.compute(days: nil, todayFallback: nil, accounts: [], now: .distantPast),
        todayText: "—",
        deltaText: nil,
        deltaIsUp: false,
        quotaAccountName: nil,
        quotaWindowLabel: nil,
        quotaRemainingFraction: nil,
        quotaRemainingText: nil,
        quotaResetText: nil,
        quotaTone: nil,
        quotaStale: false,
        isLoaded: false,
        hasError: false
    )
}

/// Pre-formatted snapshot for the Knowledge base morning tile.
nonisolated struct OverviewKnowledgeSnapshot: Equatable, Sendable {
    var summary: OverviewSummary.KnowledgeBase
    var totalText: String
    var recentText: String?
    var statsUnsupported: Bool
    var isLoaded: Bool
    var hasError: Bool

    static let empty = OverviewKnowledgeSnapshot(
        summary: OverviewSummary.KnowledgeBase.compute(stats: nil, activity: nil, now: .distantPast),
        totalText: "—",
        recentText: nil,
        statsUnsupported: false,
        isLoaded: false,
        hasError: false
    )
}

/// Pre-formatted snapshot for the Calendar morning tile.
nonisolated struct OverviewCalendarSnapshot: Equatable, Sendable {
    var tile: OverviewSummary.CalendarTile?
    var meetingTitle: String?
    var statusText: String?
    var timeRangeText: String?
    var isInProgress: Bool
    var isLoaded: Bool

    static let empty = OverviewCalendarSnapshot(
        tile: nil,
        meetingTitle: nil,
        statusText: nil,
        timeRangeText: nil,
        isInProgress: false,
        isLoaded: false
    )
}

/// Pre-formatted snapshot for the Today timeline section.
nonisolated struct OverviewTodaySnapshot: Equatable, Sendable {
    var allDay: [OverviewTimelineRow]
    var timed: [OverviewTimelineRow]
    var nowIndex: Int
    var nowLabel: String
    var isLoaded: Bool

    var isEmpty: Bool { allDay.isEmpty && timed.isEmpty }

    static let empty = OverviewTodaySnapshot(
        allDay: [],
        timed: [],
        nowIndex: 0,
        nowLabel: "",
        isLoaded: false
    )
}

/// Injectable dependencies for `OverviewModel`. Live uses `AppModel` / `TodoStore` / `TasksStore`; tests inject `FakeHub`.
struct OverviewDeps {
    var binding: @MainActor () -> OverviewHubBinding?
    var api: @MainActor () -> APIClient?
    var apiForGroup: @MainActor (String) -> APIClient?
    var hubFeatures: @MainActor () -> Set<String>
    var scopedMachines: @MainActor () -> [Machine]
    var scopedInteractions: @MainActor () -> [Interaction]
    var todos: @MainActor () -> [TodoItem]
    var cachedTodayMeetings: @MainActor (Date, Calendar) -> [TodayBody.Meeting]
    var mainConversationID: @MainActor () -> String?
    var fetchTodayMeetings: @MainActor (String, APIClient) async -> [TodayBody.Meeting]?
    var extraScheduleItems: @MainActor (Date, Calendar) -> [OverviewScheduleItem]
    var now: @MainActor () -> Date
    var calendar: @MainActor () -> Calendar
    var navigate: @MainActor (OverviewDestination) -> Void

    init(
        binding: @escaping @MainActor () -> OverviewHubBinding?,
        api: @escaping @MainActor () -> APIClient?,
        apiForGroup: (@MainActor (String) -> APIClient?)? = nil,
        hubFeatures: @escaping @MainActor () -> Set<String> = { [] },
        scopedMachines: @escaping @MainActor () -> [Machine] = { [] },
        scopedInteractions: @escaping @MainActor () -> [Interaction] = { [] },
        todos: @escaping @MainActor () -> [TodoItem] = { [] },
        cachedTodayMeetings: @escaping @MainActor (Date, Calendar) -> [TodayBody.Meeting] = { _, _ in [] },
        mainConversationID: @escaping @MainActor () -> String? = { nil },
        fetchTodayMeetings: @escaping @MainActor (String, APIClient) async -> [TodayBody.Meeting]? = { _, _ in nil },
        extraScheduleItems: @escaping @MainActor (Date, Calendar) -> [OverviewScheduleItem] = { _, _ in [] },
        now: @escaping @MainActor () -> Date = { Date() },
        calendar: @escaping @MainActor () -> Calendar = { Calendar.current },
        navigate: @escaping @MainActor (OverviewDestination) -> Void = { _ in }
    ) {
        self.binding = binding
        self.api = api
        self.apiForGroup = apiForGroup ?? { _ in api() }
        self.hubFeatures = hubFeatures
        self.scopedMachines = scopedMachines
        self.scopedInteractions = scopedInteractions
        self.todos = todos
        self.cachedTodayMeetings = cachedTodayMeetings
        self.mainConversationID = mainConversationID
        self.fetchTodayMeetings = fetchTodayMeetings
        self.extraScheduleItems = extraScheduleItems
        self.now = now
        self.calendar = calendar
        self.navigate = navigate
    }

    static func live(navigate: @escaping @MainActor (OverviewDestination) -> Void) -> OverviewDeps {
        OverviewDeps(
            binding: {
                let model = AppModel.shared
                guard let hub = model.hub else { return nil }
                return OverviewHubBinding(group: hub.group, url: hub.config.url, manager: model.assistantManagerID)
            },
            api: { AppModel.shared.api },
            apiForGroup: { AppModel.shared.api($0) },
            hubFeatures: { AppModel.shared.hub?.features ?? [] },
            scopedMachines: { AppModel.shared.scopedMachines(inFront: true) },
            scopedInteractions: { AppModel.shared.scopedInteractions },
            todos: { TodoStore.shared.todos },
            cachedTodayMeetings: { now, calendar in
                OverviewScheduleNormalizer.cachedMeetings(in: TasksStore.shared.feeds, now: now, calendar: calendar)
            },
            mainConversationID: { AppModel.shared.assistantMain?.sessionID },
            fetchTodayMeetings: { conversation, api in
                guard let item = try? await api.today(conversation: conversation) else { return nil }
                TasksStore.shared.received(item, group: api.group)
                return item.today?.meetings
            },
            navigate: navigate
        )
    }
}

/// Scoped view model for the Morning Overview page (#23301).
/// Keeps zero page state in `AppModel.swift`, loads all four tiles independently, degrades cleanly on older hubs,
/// cancels in-flight work on hub switch, and precomputes all projections and formatted strings outside SwiftUI `body`.
@MainActor @Observable final class OverviewModel {
    private(set) var greetingText = ""
    private(set) var dateText = ""
    private(set) var computers: OverviewComputersSnapshot = .empty
    private(set) var tokens: OverviewTokensSnapshot = .empty
    private(set) var knowledge: OverviewKnowledgeSnapshot = .empty
    private(set) var calendarTile: OverviewCalendarSnapshot = .empty
    private(set) var today: OverviewTodaySnapshot = .empty
    private(set) var needsYou: [OverviewNeedsYouItem] = []

    @ObservationIgnored private var injectedDeps: OverviewDeps?
    @ObservationIgnored private var routeHandler: (@MainActor (OverviewDestination) -> Void)?
    @ObservationIgnored private var currentBinding: OverviewHubBinding?
    @ObservationIgnored private var generation: UInt64 = 0

    // Raw tile inputs retained per hub so periodic clock ticks re-project without extra network reads.
    @ObservationIgnored private var latestMetrics: [MachineRef: MachineMetrics] = [:]
    @ObservationIgnored private var cpuHistoryByMachine: [String: [MetricPoint]] = [:]
    @ObservationIgnored private var computersLoaded = false
    @ObservationIgnored private var computersError = false

    @ObservationIgnored private var usageDays: UsageDays?
    @ObservationIgnored private var usageAccounts: [UsageAccount] = []
    @ObservationIgnored private var usageHubDay: String?
    @ObservationIgnored private var tokensLoaded = false
    @ObservationIgnored private var tokensError = false

    @ObservationIgnored private var kbStats: KBStats?
    @ObservationIgnored private var kbActivity: [KBStats.EntryActivity]?
    @ObservationIgnored private var kbStatsUnsupported = false
    @ObservationIgnored private var kbLoaded = false
    @ObservationIgnored private var kbError = false

    @ObservationIgnored private var fetchedMeetings: [TodayBody.Meeting]?
    @ObservationIgnored private var fetchedRoutines: [APIClient.ScheduledTask] = []
    @ObservationIgnored private var scheduleLoaded = false

    // Independent per-tile in-flight tasks cancelled on hub switch or page teardown.
    @ObservationIgnored private var computersTask: Task<Void, Never>?
    @ObservationIgnored private var tokensTask: Task<Void, Never>?
    @ObservationIgnored private var knowledgeTask: Task<Void, Never>?
    @ObservationIgnored private var scheduleTask: Task<Void, Never>?

    /// Trivial initializer for `@State` construction (performance rule P3).
    init() {}

    /// Test factory injecting a custom `OverviewDeps` (e.g., `FakeHub` transport + fixed clock).
    static func testing(deps: OverviewDeps) -> OverviewModel {
        let model = OverviewModel()
        model.injectedDeps = deps
        return model
    }

    func setNavigator(_ navigate: @escaping @MainActor (OverviewDestination) -> Void) {
        routeHandler = navigate
    }

    func open(_ destination: OverviewDestination) {
        if let routeHandler {
            routeHandler(destination)
        } else {
            deps.navigate(destination)
        }
    }

    private var deps: OverviewDeps {
        injectedDeps ?? OverviewDeps.live(navigate: { [weak self] destination in
            self?.routeHandler?(destination)
        })
    }

    /// Synchronizes hub binding and refreshes all four tiles independently.
    func refresh(force: Bool = false) async {
        let bindingChanged = syncHubIfNeeded()
        let gen = generation
        let now = deps.now()
        let calendar = deps.calendar()

        updateHeader(now: now, calendar: calendar)
        reprojectLocal(now: now, calendar: calendar)

        guard deps.api() != nil else {
            if bindingChanged { clearSnapshots() }
            return
        }

        if force || bindingChanged || !computersLoaded {
            computersTask?.cancel()
            computersTask = Task { await self.loadComputers(gen: gen, now: now, calendar: calendar) }
        }
        if force || bindingChanged || !tokensLoaded {
            tokensTask?.cancel()
            tokensTask = Task { await self.loadTokens(gen: gen, now: now, calendar: calendar) }
        }
        if force || bindingChanged || !knowledgeLoaded {
            knowledgeTask?.cancel()
            knowledgeTask = Task { await self.loadKnowledge(gen: gen, now: now) }
        }
        if force || bindingChanged || !scheduleLoaded {
            scheduleTask?.cancel()
            scheduleTask = Task { await self.loadSchedule(gen: gen, now: now, calendar: calendar) }
        }

        await computersTask?.value
        await tokensTask?.value
        await knowledgeTask?.value
        await scheduleTask?.value
    }

    /// Periodic refresh while Overview is visible and active (P9): updates time-sensitive projections
    /// and reloads usage history when the Hub's configured day rolls over.
    func tick() async {
        if syncHubIfNeeded() {
            await refresh(force: true)
            return
        }
        let gen = generation
        let now = deps.now()
        let calendar = deps.calendar()
        updateHeader(now: now, calendar: calendar)
        reprojectAll(now: now, calendar: calendar)

        if let expectedDay = usageHubDay,
           let currentDay = Self.hubDayString(now: now, zone: usageDays?.zone, fallback: calendar),
           currentDay != expectedDay,
           deps.api() != nil {
            tokensTask?.cancel()
            tokensTask = Task { await self.loadTokens(gen: gen, now: now, calendar: calendar) }
            await tokensTask?.value
        }
    }

    /// Re-projects local live inputs (machines, interactions, todos) without starting network requests.
    func syncLiveInputs() {
        guard !syncHubIfNeeded() else { return }
        let now = deps.now()
        let calendar = deps.calendar()
        reprojectLocal(now: now, calendar: calendar)
    }

    /// Cancels all in-flight tile tasks and invalidates pending callbacks.
    func cancelAll() {
        generation &+= 1
        computersTask?.cancel()
        tokensTask?.cancel()
        knowledgeTask?.cancel()
        scheduleTask?.cancel()
        computersTask = nil
        tokensTask = nil
        knowledgeTask = nil
        scheduleTask = nil
    }

    /// Detects hub or assistant switches, cancels previous hub's tasks, and clears old hub state.
    @discardableResult
    func syncHubIfNeeded() -> Bool {
        let next = deps.binding()
        guard next != currentBinding else { return false }
        cancelAll()
        currentBinding = next
        resetRawState()
        clearSnapshots()
        return true
    }

    private var knowledgeLoaded: Bool { kbLoaded }

    private func resetRawState() {
        latestMetrics = [:]
        cpuHistoryByMachine = [:]
        computersLoaded = false
        computersError = false
        usageDays = nil
        usageAccounts = []
        usageHubDay = nil
        tokensLoaded = false
        tokensError = false
        kbStats = nil
        kbActivity = nil
        kbStatsUnsupported = false
        kbLoaded = false
        kbError = false
        fetchedMeetings = nil
        fetchedRoutines = []
        scheduleLoaded = false
    }

    private func clearSnapshots() {
        computers = .empty
        tokens = .empty
        knowledge = .empty
        calendarTile = .empty
        today = .empty
        needsYou = []
    }

    // MARK: - Independent Tile Loaders

    private func loadComputers(gen: UInt64, now: Date, calendar: Calendar) async {
        let machines = deps.scopedMachines()
        var freshMetrics: [MachineRef: MachineMetrics] = [:]
        var anyFailed = false

        let groups = Array(Set(machines.map(\.group))).sorted()
        let activeGroups = groups.isEmpty ? [currentBinding?.group ?? ""] : groups

        await withTaskGroup(of: (String, Result<[MachineMetrics], Error>).self) { group in
            for g in activeGroups {
                guard let client = deps.apiForGroup(g) ?? deps.api() else { continue }
                group.addTask {
                    do {
                        return (g, .success(try await client.metricsOverview()))
                    } catch {
                        return (g, .failure(error))
                    }
                }
            }
            for await (g, result) in group {
                switch result {
                case .success(let list):
                    for item in list {
                        freshMetrics[MachineRef(group: g, id: item.machineID)] = item
                    }
                case .failure(let error):
                    if !error.isCancellation {
                        if let apiError = error as? APIError, apiError.status == 404 {
                            // Unmonitored older hub: degrade cleanly without error.
                        } else {
                            anyFailed = true
                        }
                    }
                }
            }
        }
        guard !Task.isCancelled, generation == gen else { return }

        var history: [String: [MetricPoint]] = [:]
        let onlineMachines = machines.filter(\.online)
        await withTaskGroup(of: (String, [MetricPoint]?).self) { group in
            for machine in onlineMachines {
                guard let client = deps.apiForGroup(machine.group) ?? deps.api() else { continue }
                let machineID = machine.id
                let key = machine.ref.path
                group.addTask {
                    let points = try? await client.machineMetrics(machineID, range: .day).points
                    return (key, points)
                }
            }
            for await (key, points) in group {
                if let points, !points.isEmpty {
                    history[key] = points
                }
            }
        }
        guard !Task.isCancelled, generation == gen else { return }

        latestMetrics = freshMetrics
        cpuHistoryByMachine = history
        computersLoaded = true
        computersError = anyFailed && freshMetrics.isEmpty
        reprojectComputers(now: now, calendar: calendar)
        // If usage history was unavailable, latest metrics' UsageCards supply todayFallback for Tokens.
        if tokensLoaded && usageDays == nil {
            reprojectTokens(now: now)
        }
    }

    private func loadTokens(gen: UInt64, now: Date, calendar: Calendar) async {
        guard let api = deps.api() else { return }

        async let daysResult: Result<UsageDays, Error> = {
            do { return .success(try await api.usageDays(8)) }
            catch { return .failure(error) }
        }()
        async let accountsResult: Result<[UsageAccount], Error> = {
            do { return .success(try await api.usageWindows()) }
            catch { return .failure(error) }
        }()

        let (daysRes, accountsRes) = await (daysResult, accountsResult)
        guard !Task.isCancelled, generation == gen else { return }

        var failed = false
        switch daysRes {
        case .success(let fresh):
            usageDays = fresh
            usageHubDay = Self.hubDayString(now: now, zone: fresh.zone, fallback: calendar)
        case .failure(let error):
            usageDays = nil
            usageHubDay = Self.hubDayString(now: now, zone: nil, fallback: calendar)
            if !error.isCancellation {
                if let apiError = error as? APIError, apiError.status == 404 {
                    // Older hub without /api/v1/usage/days: gracefully degrade using todayFallback.
                } else {
                    failed = true
                }
            }
        }

        switch accountsRes {
        case .success(let accounts):
            usageAccounts = accounts
        case .failure(let error):
            usageAccounts = []
            if !error.isCancellation {
                failed = true
            }
        }

        tokensLoaded = true
        tokensError = failed && usageDays == nil && usageAccounts.isEmpty && todayUsageFallback == nil
        reprojectTokens(now: now)
    }

    private func loadKnowledge(gen: UInt64, now: Date) async {
        guard let api = deps.api() else { return }
        let supportsStats = deps.hubFeatures().contains(KBStats.feature)

        async let statsOutcome: (stats: KBStats?, unsupported: Bool, failed: Bool) = {
            guard supportsStats else { return (nil, true, false) }
            do {
                let decoded = try await api.getDecodedOffMain(KBStats.path, as: KBStats.self)
                return (decoded, false, false)
            } catch let error as APIError where KBStats.isUnsupported(statusCode: error.status) {
                return (nil, true, false)
            } catch {
                return (nil, false, !error.isCancellation)
            }
        }()

        async let activityOutcome: (entries: [KBStats.EntryActivity]?, failed: Bool) = {
            await Self.fetchCompleteKBActivity(api: api)
        }()

        let (statsRes, activityRes) = await (statsOutcome, activityOutcome)
        guard !Task.isCancelled, generation == gen else { return }

        kbStats = statsRes.stats
        kbStatsUnsupported = statsRes.unsupported
        kbActivity = activityRes.entries
        kbLoaded = true
        kbError = (statsRes.failed && activityRes.entries == nil) || (activityRes.failed && statsRes.stats == nil)
        reprojectKnowledge(now: now)
    }

    /// Decodes every `/api/v1/kb/{kind}` list off the main actor. Returns nil unless ALL kinds succeed with non-nil `items`.
    private static func fetchCompleteKBActivity(api: APIClient) async -> ([KBStats.EntryActivity]?, Bool) {
        var collected: [KBStats.EntryActivity] = []
        var complete = true
        var hadError = false

        await withTaskGroup(of: Result<[KBStats.EntryActivity]?, Error>.self) { group in
            for kind in KBStats.EntryKind.allCases {
                let path = "/api/v1/kb/\(kind.rawValue)"
                group.addTask {
                    do {
                        let list = try await api.getDecodedOffMain(path, as: KBStats.ActivityList.self)
                        return .success(list.items)
                    } catch {
                        return .failure(error)
                    }
                }
            }
            for await result in group {
                switch result {
                case .success(let items):
                    if let items {
                        collected.append(contentsOf: items)
                    } else {
                        complete = false
                    }
                case .failure(let error):
                    complete = false
                    if !error.isCancellation { hadError = true }
                }
            }
        }
        return (complete ? collected : nil, hadError)
    }

    private func loadSchedule(gen: UInt64, now: Date, calendar: Calendar) async {
        guard let api = deps.api() else { return }
        let mainID = deps.mainConversationID()
        let cached = deps.cachedTodayMeetings(now, calendar)

        async let meetingsTask: [TodayBody.Meeting]? = {
            if !cached.isEmpty { return cached }
            guard let mainID else { return nil }
            return await deps.fetchTodayMeetings(mainID, api)
        }()
        async let routinesTask: [APIClient.ScheduledTask] = {
            (try? await api.scheduledTasks()) ?? []
        }()

        let (meetings, routines) = await (meetingsTask, routinesTask)
        guard !Task.isCancelled, generation == gen else { return }

        fetchedMeetings = meetings
        fetchedRoutines = routines
        scheduleLoaded = true
        reprojectScheduleAndNeedsYou(now: now, calendar: calendar)
    }

    // MARK: - Projections & Formatting (Outside SwiftUI `body`, P4)

    private var todayUsageFallback: Int64? {
        let cards = latestMetrics.values.compactMap(\.usage)
        guard !cards.isEmpty else { return nil }
        return cards.reduce(Int64(0)) { $0 + $1.today.total }
    }

    private func updateHeader(now: Date, calendar: Calendar) {
        let hour = calendar.component(.hour, from: now)
        let greeting: String
        if hour < 5 {
            greeting = String(localized: "overview.greeting.late", defaultValue: "Good evening", comment: "Overview greeting late at night")
        } else if hour < 12 {
            greeting = String(localized: "overview.greeting.morning", defaultValue: "Good morning", comment: "Overview greeting in the morning")
        } else if hour < 18 {
            greeting = String(localized: "overview.greeting.afternoon", defaultValue: "Good afternoon", comment: "Overview greeting in the afternoon")
        } else {
            greeting = String(localized: "overview.greeting.evening", defaultValue: "Good evening", comment: "Overview greeting in the evening")
        }
        let date = now.formatted(Date.FormatStyle(calendar: calendar).month(.wide).day().weekday(.wide))
        if greetingText != greeting { greetingText = greeting }
        if dateText != date { dateText = date }
    }

    private func reprojectLocal(now: Date, calendar: Calendar) {
        reprojectComputers(now: now, calendar: calendar)
        reprojectScheduleAndNeedsYou(now: now, calendar: calendar)
    }

    private func reprojectAll(now: Date, calendar: Calendar) {
        reprojectComputers(now: now, calendar: calendar)
        reprojectTokens(now: now)
        reprojectKnowledge(now: now)
        reprojectScheduleAndNeedsYou(now: now, calendar: calendar)
    }

    private func reprojectComputers(now: Date, calendar: Calendar) {
        let machines = deps.scopedMachines()
        let refs = Dictionary(machines.map { ($0.ref.path, $0.ref) }, uniquingKeysWith: { a, _ in a })
        let inputs = machines.map { m in
            ResourcesFleetMachine(
                id: m.ref.path,
                name: m.name,
                online: m.online,
                cores: m.system?.cores,
                memory: m.system?.memory,
                metrics: latestMetrics[m.ref]
            )
        }
        let summary = OverviewSummary.Computers.compute(
            machines: inputs,
            historyByMachine: cpuHistoryByMachine,
            now: now,
            calendar: calendar
        )
        let onlineText = summary.fleet.total > 0
            ? String(localized: "overview.computers.online", defaultValue: "\(summary.fleet.online)/\(summary.fleet.total)", comment: "Overview Computers tile: online over total count")
            : ""
        let cpuText = summary.fleet.cpuPercent.map { "\(Int($0.rounded()))%" } ?? "—"
        let memText = summary.fleet.memPercent.map { "\(Int($0.rounded()))%" } ?? "—"
        let next = OverviewComputersSnapshot(
            summary: summary,
            machineRefs: refs,
            onlineText: onlineText,
            cpuText: cpuText,
            memText: memText,
            isLoaded: computersLoaded,
            hasError: computersError
        )
        if computers != next { computers = next }
    }

    private func reprojectTokens(now: Date) {
        let summary = OverviewSummary.Tokens.compute(
            days: usageDays,
            todayFallback: todayUsageFallback,
            accounts: usageAccounts,
            now: now
        )
        let todayText = summary.today.map { TokenFormat.count($0) } ?? "—"
        var deltaText: String?
        var deltaIsUp = false
        if let pct = summary.changePercent {
            let rounded = Int(pct.rounded())
            deltaIsUp = rounded > 0
            let magnitude = abs(rounded)
            if rounded > 0 {
                deltaText = String(localized: "overview.tokens.deltaUp", defaultValue: "+\(magnitude)% vs 7d avg", comment: "Overview Tokens tile: percent above 7-day average")
            } else if rounded < 0 {
                deltaText = String(localized: "overview.tokens.deltaDown", defaultValue: "-\(magnitude)% vs 7d avg", comment: "Overview Tokens tile: percent below 7-day average")
            } else {
                deltaText = String(localized: "overview.tokens.deltaFlat", defaultValue: "0% vs 7d avg", comment: "Overview Tokens tile: equal to 7-day average")
            }
        }
        let quota = summary.tightestQuota
        let resetText = quota.flatMap { q -> String? in
            let text = UsageWindows.resetLabel(q.window.resetsAt, now: now)
            return text.isEmpty ? nil : text
        }
        let next = OverviewTokensSnapshot(
            summary: summary,
            todayText: todayText,
            deltaText: deltaText,
            deltaIsUp: deltaIsUp,
            quotaAccountName: quota?.account.name,
            quotaWindowLabel: quota?.window.label,
            quotaRemainingFraction: quota.map { min(max($0.remainingPercent / 100.0, 0), 1) },
            quotaRemainingText: quota.map { UsageWindows.percentText($0.remainingPercent) },
            quotaResetText: resetText,
            quotaTone: quota?.tone,
            quotaStale: quota?.account.stale ?? false,
            isLoaded: tokensLoaded,
            hasError: tokensError
        )
        if tokens != next { tokens = next }
    }

    private func reprojectKnowledge(now: Date) {
        let summary = OverviewSummary.KnowledgeBase.compute(stats: kbStats, activity: kbActivity, now: now)
        let totalText = summary.totalEntries.map { $0.formatted() } ?? "—"
        let recentText: String? = summary.recent.map { recent in
            if recent.newOrChanged == 0 {
                return String(localized: "overview.kb.noChanges24h", defaultValue: "No changes · 24h", comment: "Overview Knowledge tile: zero entries changed in last 24 hours")
            }
            return String(localized: "overview.kb.changed24h", defaultValue: "\(recent.newOrChanged) changed · 24h", comment: "Overview Knowledge tile: count of entries changed in last 24 hours")
        }
        let next = OverviewKnowledgeSnapshot(
            summary: summary,
            totalText: totalText,
            recentText: recentText,
            statsUnsupported: kbStatsUnsupported,
            isLoaded: kbLoaded,
            hasError: kbError
        )
        if knowledge != next { knowledge = next }
    }

    private func reprojectScheduleAndNeedsYou(now: Date, calendar: Calendar) {
        let meetings = fetchedMeetings ?? deps.cachedTodayMeetings(now, calendar)
        let todos = deps.todos()
        let extra = deps.extraScheduleItems(now, calendar)

        let items = OverviewScheduleNormalizer.normalize(
            meetings: meetings,
            todos: todos,
            routines: fetchedRoutines,
            extra: extra,
            calendar: calendar
        )
        let calSummary = OverviewSummary.CalendarTile.compute(items, now: now)
        let timeline = TodayTimeline.compute(items, now: now, calendar: calendar)

        let nextCalendar: OverviewCalendarSnapshot
        if let calSummary {
            let statusText: String
            let inProgress: Bool
            switch calSummary.status {
            case .inProgress(let endsIn):
                inProgress = true
                let dur = Self.formatCountdown(endsIn)
                statusText = String(localized: "overview.calendar.endsIn", defaultValue: "Ends in \(dur)", comment: "Overview Calendar tile: countdown until active meeting ends")
            case .upcoming(let startsIn):
                inProgress = false
                let dur = Self.formatCountdown(startsIn)
                statusText = String(localized: "overview.calendar.startsIn", defaultValue: "In \(dur)", comment: "Overview Calendar tile: countdown until upcoming meeting starts")
            }
            let rangeText: String?
            if case let .timed(start, end) = calSummary.meeting.timing {
                let startClock = Self.shortTime(start, calendar: calendar)
                if let end {
                    rangeText = "\(startClock) – \(Self.shortTime(end, calendar: calendar))"
                } else {
                    rangeText = startClock
                }
            } else {
                rangeText = nil
            }
            nextCalendar = OverviewCalendarSnapshot(
                tile: calSummary,
                meetingTitle: calSummary.meeting.title,
                statusText: statusText,
                timeRangeText: rangeText,
                isInProgress: inProgress,
                isLoaded: scheduleLoaded
            )
        } else {
            nextCalendar = OverviewCalendarSnapshot(
                tile: nil,
                meetingTitle: nil,
                statusText: nil,
                timeRangeText: nil,
                isInProgress: false,
                isLoaded: scheduleLoaded
            )
        }
        if calendarTile != nextCalendar { calendarTile = nextCalendar }

        let allDayRows = timeline.allDay.map { item in
            Self.timelineRow(item, now: now, calendar: calendar)
        }
        let timedRows = timeline.timed.map { item in
            Self.timelineRow(item, now: now, calendar: calendar)
        }
        let nextToday = OverviewTodaySnapshot(
            allDay: allDayRows,
            timed: timedRows,
            nowIndex: timeline.nowIndex,
            nowLabel: Self.shortTime(now, calendar: calendar),
            isLoaded: scheduleLoaded
        )
        if today != nextToday { today = nextToday }

        let nextNeedsYou = OverviewNeedsYouBuilder.build(
            interactions: deps.scopedInteractions(),
            todos: todos
        )
        if needsYou != nextNeedsYou { needsYou = nextNeedsYou }
    }

    // MARK: - Formatting Helpers

    nonisolated static func shortTime(_ date: Date, calendar: Calendar) -> String {
        date.formatted(Date.FormatStyle(calendar: calendar).hour(.twoDigits(amPM: .omitted)).minute(.twoDigits))
    }

    nonisolated static func formatCountdown(_ seconds: TimeInterval) -> String {
        let clamped = max(60, Int(ceil(seconds / 60.0)) * 60)
        let totalMinutes = clamped / 60
        let days = totalMinutes / (24 * 60)
        let hours = (totalMinutes % (24 * 60)) / 60
        let minutes = totalMinutes % 60
        if days > 0 {
            return hours > 0
                ? String(localized: "overview.duration.daysHours", defaultValue: "\(days)d \(hours)h", comment: "Compact countdown duration in days and hours")
                : String(localized: "overview.duration.days", defaultValue: "\(days)d", comment: "Compact countdown duration in days")
        }
        if hours > 0 {
            return minutes > 0
                ? String(localized: "overview.duration.hoursMinutes", defaultValue: "\(hours)h \(minutes)m", comment: "Compact countdown duration in hours and minutes")
                : String(localized: "overview.duration.hours", defaultValue: "\(hours)h", comment: "Compact countdown duration in hours")
        }
        return String(localized: "overview.duration.minutes", defaultValue: "\(totalMinutes)m", comment: "Compact countdown duration in minutes")
    }

    nonisolated static func hubDayString(now: Date, zone: String?, fallback calendar: Calendar) -> String? {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = zone.flatMap(TimeZone.init(identifier:)) ?? calendar.timeZone
        let c = cal.dateComponents([.year, .month, .day], from: now)
        guard let y = c.year, let m = c.month, let d = c.day else { return nil }
        return String(format: "%04d-%02d-%02d", y, m, d)
    }

    private static func timelineRow(_ item: OverviewScheduleItem, now: Date, calendar: Calendar) -> OverviewTimelineRow {
        let symbol: String
        let destination: OverviewDestination?
        switch item.kind {
        case .meeting:
            symbol = Theme.Icon.video
            destination = .calendar
        case .todo:
            symbol = Theme.Icon.todo
            let rawID = item.id.hasPrefix("todo:") ? String(item.id.dropFirst("todo:".count)) : item.id
            destination = .todo(rawID)
        case .routine:
            symbol = Theme.Icon.time
            destination = .routine
        case .event:
            symbol = Theme.Icon.calendarView
            destination = .calendar
        }

        let timeText: String
        let endText: String?
        let isPast: Bool
        let isOngoing: Bool
        switch item.timing {
        case .allDay:
            timeText = String(localized: "All Day")
            endText = nil
            isPast = false
            isOngoing = false
        case let .timed(start, end):
            timeText = shortTime(start, calendar: calendar)
            endText = end.map { shortTime($0, calendar: calendar) }
            if let end {
                isOngoing = start <= now && end > now
                isPast = end <= now
            } else {
                isOngoing = false
                isPast = start < now
            }
        }
        return OverviewTimelineRow(
            id: item.id,
            title: item.title,
            kind: item.kind,
            timeText: timeText,
            endText: endText,
            isPast: isPast,
            isOngoing: isOngoing,
            symbol: symbol,
            destination: destination
        )
    }
}

/// Pure normalizer turning Hub Today meetings, open Todos, enabled Routines, and optional extra items
/// into source-qualified `OverviewScheduleItem` values using the shared local `Calendar`.
nonisolated enum OverviewScheduleNormalizer {
    static func cachedMeetings(in feeds: [String: [FeedItem]], now: Date, calendar: Calendar) -> [TodayBody.Meeting] {
        guard let todayKey = OverviewModel.hubDayString(now: now, zone: nil, fallback: calendar) else { return [] }
        for feed in feeds.values {
            if let body = feed.last(where: { $0.kind == .today && $0.today?.date == todayKey })?.today,
               let meetings = body.meetings {
                return meetings
            }
        }
        return []
    }

    static func normalize(
        meetings: [TodayBody.Meeting],
        todos: [TodoItem],
        routines: [APIClient.ScheduledTask],
        extra: [OverviewScheduleItem],
        calendar: Calendar
    ) -> [OverviewScheduleItem] {
        var items: [OverviewScheduleItem] = []
        var seenIDs: Set<String> = []

        for (index, meeting) in meetings.enumerated() {
            let id = "meeting:\(Int(meeting.start.timeIntervalSince1970)):\(index):\(meeting.title)"
            guard seenIDs.insert(id).inserted else { continue }
            items.append(OverviewScheduleItem(
                id: id,
                title: meeting.title,
                kind: .meeting,
                timing: .timed(start: meeting.start, end: meeting.end)
            ))
        }

        for todo in todos where !todo.isDone && !todo.isCancelled {
            let id = "todo:\(todo.id)"
            guard seenIDs.insert(id).inserted else { continue }
            if let dueAt = todo.dueAt {
                items.append(OverviewScheduleItem(
                    id: id,
                    title: todo.title,
                    kind: .todo,
                    timing: .timed(start: dueAt, end: nil)
                ))
            } else if let dayStart = TodosLogic.dueDay(todo, calendar: calendar) {
                items.append(OverviewScheduleItem(
                    id: id,
                    title: todo.title,
                    kind: .todo,
                    timing: .allDay(start: dayStart, end: nil)
                ))
            }
        }

        for routine in routines where routine.enabled {
            let runs = routine.nextRuns.isEmpty ? [routine.nextRun].compactMap { $0 } : routine.nextRuns
            for run in runs {
                let id = "routine:\(routine.id):\(Int(run.timeIntervalSince1970))"
                guard seenIDs.insert(id).inserted else { continue }
                items.append(OverviewScheduleItem(
                    id: id,
                    title: routine.title,
                    kind: .routine,
                    timing: .timed(start: run, end: nil)
                ))
            }
        }

        for item in extra where seenIDs.insert(item.id).inserted {
            items.append(item)
        }
        return items
    }
}

/// Pure builder converting existing Hub owner-waiting interactions and todos into `OverviewNeedsYouItem` rows.
/// Does NOT implement recap/ranking/headline heuristics (server-owned projection per #23192).
@MainActor enum OverviewNeedsYouBuilder {
    static func build(interactions: [Interaction], todos: [TodoItem]) -> [OverviewNeedsYouItem] {
        var items: [OverviewNeedsYouItem] = []

        for ix in interactions where !ix.isDisplayMirror && !ix.supervisorHeld {
            let title = ix.sessionTitle?.isEmpty == false
                ? ix.sessionTitle!
                : (ix.cwd.map { URL(fileURLWithPath: $0).lastPathComponent } ?? String(localized: "Agent"))
            let ask = ix.askLine(includeToolName: false) ?? ix.summary ?? ix.questions?.first?.question ?? ix.title
            items.append(OverviewNeedsYouItem(
                id: "interaction:\(ix.id)",
                title: title,
                subtitle: ask.isEmpty ? nil : ask,
                symbol: ix.symbol,
                destination: .agent(ix.sessionKey)
            ))
        }

        for todo in todos where todo.waitsForOwner {
            let subtitle = todo.openAsk?.question?.trimmingCharacters(in: .whitespacesAndNewlines)
            items.append(OverviewNeedsYouItem(
                id: "todo:\(todo.id)",
                title: todo.title,
                subtitle: subtitle?.isEmpty == false ? subtitle : StateName.needsYou.text,
                symbol: Theme.Icon.todo,
                destination: .todo(todo.id)
            ))
        }

        return items
    }
}
