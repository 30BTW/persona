import Foundation
import Observation

/// Entry availability is independent of the personal list's search, unread filters and removed rows.
@MainActor @Observable final class PersonalAgentEntryModel {
    nonisolated struct Connection: Hashable, Sendable {
        var configuration: ServerConfig
        var group: String

        init(_ api: APIClient) { configuration = api.config; group = api.group }
    }

    private struct KnownSession: Equatable {
        var source: String
        var botChat: SessionKey?
    }

    private var connection: Connection?
    private var available = false
    private var sessions: Int?
    /// Open Home Chat keys (`botChat(group:)`) of configured bots currently listed in Bots (#42034).
    /// Empty until both `/api/v1/agents` and `/api/v1/agents/sessions` succeed, and cleared on error or hub switch.
    private var listedBots: Set<SessionKey> = []
    @ObservationIgnored private var revision: UInt64 = 0
    @ObservationIgnored private var configuredSources: Set<String> = []
    @ObservationIgnored private var configuredBotSources: Set<String> = []
    @ObservationIgnored private var sourcesReadAt: ContinuousClock.Instant?
    @ObservationIgnored private var listRevision: String?
    @ObservationIgnored private var knownSessions: [String: KnownSession] = [:]
    @ObservationIgnored private var listHasMore = false
    @ObservationIgnored private var listTotal: Int?
    @ObservationIgnored private let sync: PersonalAgentSync?
    @ObservationIgnored private let clock: (@Sendable () -> ContinuousClock.Instant)?

    init(sync: PersonalAgentSync? = nil, clock: (@Sendable () -> ContinuousClock.Instant)? = nil) {
        self.sync = sync
        self.clock = clock
    }

    func isAvailable(for api: APIClient?) -> Bool {
        guard let api, connection == Connection(api) else { return false }
        return available
    }

    /// How many personal agent conversations the entry leads to, for its heading; nil while unknown.
    func count(for api: APIClient?) -> Int? {
        guard isAvailable(for: api) else { return nil }
        return sessions
    }

    /// Open Home Chats of bots that currently have a visible row in Bots for `api`; empty until loaded or when Bots is hidden.
    func botChats(for api: APIClient?) -> Set<SessionKey> {
        guard isAvailable(for: api) else { return [] }
        return listedBots
    }

    /// Subscribe before loading so an account/session created during the first request is not missed.
    func watch(_ api: APIClient?) async {
        guard let api else { reset(for: nil); return }
        let changes = (sync ?? .shared).changes()
        await refresh(api)
        for await change in changes {
            guard !Task.isCancelled else { return }
            await apply(change, api: api)
        }
    }

    /// Full read (first load, pull to refresh, empty `agents` event, or reconnect): sources + base page.
    func refresh(_ api: APIClient) async {
        await performRefresh(api, includeSources: true, incremental: false)
    }

    /// Responds to a hub `agents` event: empty events read sources and a fresh page; named-session events read only
    /// changed rows from the last revision, refreshing sources alongside once they are a minute old. Pure
    /// `agents.prefs` events are ignored because availability and bot counts do not depend on list preferences.
    func apply(_ change: PersonalAgentChange, api: APIClient) async {
        if change.everything {
            await performRefresh(api, includeSources: true, incremental: false)
        } else if !change.sessionIDs.isEmpty {
            await performRefresh(api, includeSources: false, incremental: true)
        }
    }

    private func now() -> ContinuousClock.Instant { clock?() ?? .now }

    private func sourcesAreStale(at time: ContinuousClock.Instant) -> Bool {
        guard let readAt = sourcesReadAt else { return true }
        return readAt.duration(to: time) >= PersonalAgentSync.sourcesFreshness
    }

    private func publish(available nextAvailable: Bool, sessions nextSessions: Int?, botChats nextBots: Set<SessionKey>) {
        let resolvedBots = nextAvailable ? nextBots : []
        if available != nextAvailable { available = nextAvailable }
        if sessions != nextSessions { sessions = nextSessions }
        if listedBots != resolvedBots { listedBots = resolvedBots }
    }

    private func reset(for key: Connection?) {
        connection = key
        configuredSources = []
        configuredBotSources = []
        sourcesReadAt = nil
        clearListBaseline()
        publish(available: false, sessions: nil, botChats: [])
    }

    private func clearListBaseline() {
        listRevision = nil
        knownSessions = [:]
        listHasMore = false
        listTotal = nil
    }

    private static func configured(from sources: [PersonalAgentSourceStatus]) -> Set<String> {
        Set(sources.filter {
            $0.enabled && !["missing", "disabled", "no_accounts"].contains($0.setup ?? "")
                && !($0.accounts ?? []).isEmpty
        }.map(\.source))
    }

    private static func configuredBots(from sources: [PersonalAgentSourceStatus]) -> Set<String> {
        Set(sources.filter {
            $0.enabled && !["missing", "disabled", "no_accounts"].contains($0.setup ?? "")
                && !($0.accounts ?? []).isEmpty
                && (($0.providers ?? []).contains { $0.provider == "bot" }
                    || ($0.accounts ?? []).contains { $0.provider == "bot" })
        }.map(\.source))
    }

    private static func botChats(in known: [String: KnownSession], configured: Set<String>) -> Set<SessionKey> {
        var out: Set<SessionKey> = []
        for item in known.values where configured.contains(item.source) {
            if let chat = item.botChat { out.insert(chat) }
        }
        return out
    }

    /// Reads the `provider=bot` subset only when the main list has more pages and a configured bot source exists,
    /// so bots beyond page 1 are still recognized without adding network traffic to non-bot or single-page lists.
    private func fetchPagedBotChats(_ api: APIClient, configured: Set<String>, group: String) async -> Set<SessionKey> {
        var out: Set<SessionKey> = []
        var next: String?
        var cursors = Set<String>()
        var pages = 0
        do {
            repeat {
                let page = try await api.personalAgentListPage(SessionListQuery(provider: "bot"), cursor: next)
                pages += 1
                for row in page.sessions where configured.contains(row.source) {
                    if let chat = row.botChat(group: group) { out.insert(chat) }
                }
                if page.hasMore == true, pages < 5, let cursor = page.nextCursor, cursors.insert(cursor).inserted {
                    next = cursor
                } else {
                    next = nil
                }
            } while next != nil
        } catch {}
        return out
    }

    private func performRefresh(_ api: APIClient, includeSources: Bool, incremental: Bool) async {
        let key = Connection(api)
        let sameConnection = connection == key
        if !sameConnection { reset(for: key) }
        revision &+= 1
        let request = revision
        do {
            let configured: Set<String>
            let botSources: Set<String>
            if includeSources || !sameConnection || sourcesAreStale(at: now()) {
                let sources = try await api.personalAgentSources()
                let readAt = now()
                let nextConfigured = Self.configured(from: sources)
                let nextBotSources = Self.configuredBots(from: sources)
                guard !Task.isCancelled, connection == key, revision == request else { return }
                configuredSources = nextConfigured
                configuredBotSources = nextBotSources
                sourcesReadAt = readAt
                configured = nextConfigured
                botSources = nextBotSources
            } else {
                configured = configuredSources
                botSources = configuredBotSources
            }
            if configured.isEmpty {
                guard !Task.isCancelled, connection == key, revision == request else { return }
                clearListBaseline()
                publish(available: false, sessions: 0, botChats: [])
                return
            }
            if incremental && sameConnection, let since = listRevision {
                if try await refreshIncremental(api, since: since, configured: configured, botSources: botSources,
                                                key: key, request: request) {
                    return
                }
            }
            let page = try await api.personalAgentListPage(SessionListQuery())
            guard !Task.isCancelled, connection == key, revision == request else { return }
            let extra: Set<SessionKey>
            if page.hasMore == true && !botSources.isEmpty {
                extra = await fetchPagedBotChats(api, configured: configured, group: key.group)
                guard !Task.isCancelled, connection == key, revision == request else { return }
            } else {
                extra = []
            }
            applyBasePage(page, configured: configured, group: key.group, extraBotChats: extra)
        } catch {
            guard !Task.isCancelled, connection == key, revision == request else { return }
            clearListBaseline()
            publish(available: false, sessions: nil, botChats: [])
        }
    }

    /// Fetches `since` delta pages and merges every upserted/removed row (including previously unknown new sessions)
    /// into `knownSessions`. Returns `false` when a fresh base page read is needed (e.g., 409 expired revision
    /// or all page-1 rows were removed while `total > 0`).
    private func refreshIncremental(_ api: APIClient, since: String, configured: Set<String>, botSources: Set<String>,
                                    key: Connection, request: UInt64) async throws -> Bool {
        var next: String?
        var cursors = Set<String>()
        var upserts: [String: KnownSession] = [:]
        var removals = Set<String>()
        var target: String?
        var deltaTotal: Int?
        do {
            repeat {
                let page = try await api.personalAgentListPage(SessionListQuery(), cursor: next, since: since)
                guard !Task.isCancelled, connection == key, revision == request else { return true }
                if !page.isPaged {
                    let extra: Set<SessionKey>
                    if page.hasMore == true && !botSources.isEmpty {
                        extra = await fetchPagedBotChats(api, configured: configured, group: key.group)
                        guard !Task.isCancelled, connection == key, revision == request else { return true }
                    } else {
                        extra = []
                    }
                    applyBasePage(page, configured: configured, group: key.group, extraBotChats: extra)
                    return true
                }
                if let target, target != page.revision { throw APIError(status: 409, message: "List delta changed") }
                target = page.revision
                for row in page.sessions {
                    upserts[row.id] = KnownSession(source: row.source, botChat: row.botChat(group: key.group))
                }
                removals.formUnion(page.remove ?? [])
                deltaTotal = page.total ?? deltaTotal
                if page.hasMore == true {
                    guard let cursor = page.nextCursor, cursors.insert(cursor).inserted else {
                        throw APIError(status: 409, message: "Invalid list cursor")
                    }
                    next = cursor
                } else {
                    next = nil
                }
            } while next != nil
        } catch let error as APIError where error.status == 409 {
            return false
        }
        guard !Task.isCancelled, connection == key, revision == request else { return true }
        var updatedKnown = knownSessions
        for id in removals { updatedKnown.removeValue(forKey: id) }
        for (id, item) in upserts where !removals.contains(id) { updatedKnown[id] = item }
        let updatedTotal = deltaTotal ?? listTotal
        let shown = updatedKnown.values.filter { configured.contains($0.source) }.count
        if shown == 0, let updatedTotal, updatedTotal > 0 {
            return false
        }
        let unconfigured = updatedKnown.count - shown
        let updatedHasMore = updatedTotal.map { $0 > updatedKnown.count } ?? listHasMore
        let extra: Set<SessionKey>
        if updatedHasMore && !botSources.isEmpty {
            extra = await fetchPagedBotChats(api, configured: configured, group: key.group)
            guard !Task.isCancelled, connection == key, revision == request else { return true }
        } else {
            extra = []
        }
        knownSessions = updatedKnown
        listRevision = target
        listHasMore = updatedHasMore
        listTotal = updatedTotal
        let nextAvailable = shown > 0
        let nextSessions = updatedHasMore ? updatedTotal.map { max(shown, $0 - unconfigured) } : shown
        let nextBots = Self.botChats(in: updatedKnown, configured: configured).union(extra)
        publish(available: nextAvailable, sessions: nextSessions, botChats: nextBots)
        return true
    }

    private func applyBasePage(_ page: SessionListPage<PersonalAgentSession>, configured: Set<String>,
                               group: String, extraBotChats: Set<SessionKey>) {
        let known = Dictionary(
            page.sessions.map { ($0.id, KnownSession(source: $0.source, botChat: $0.botChat(group: group))) },
            uniquingKeysWith: { _, latest in latest }
        )
        knownSessions = known
        listRevision = page.isPaged ? page.revision : nil
        listHasMore = page.hasMore == true
        listTotal = page.total
        let shown = known.values.filter { configured.contains($0.source) }.count
        let unconfigured = known.count - shown
        let nextAvailable = shown > 0
        // A first page with more after it counts what the hub says there is in all, excluding known unconfigured rows.
        let nextSessions = listHasMore ? listTotal.map { max(shown, $0 - unconfigured) } : shown
        let nextBots = Self.botChats(in: known, configured: configured).union(extraBotChats)
        publish(available: nextAvailable, sessions: nextSessions, botChats: nextBots)
    }
}

@MainActor @Observable final class PersonalAgentListModel {
    private(set) var page: SessionListModel<PersonalAgentSession>?
    /// Removed here and not re-pulled yet: their rows leave at once, and come back if the hub refuses.
    private(set) var going: Set<String> = []
    /// What the folded Removed (N) section lists (GET /agents/hidden); empty on a hub without it.
    private(set) var removed: [PersonalAgentSession] = []
    private(set) var sources: [PersonalAgentSourceStatus] = []
    private(set) var error: String?
    private var configuration: ServerConfig?
    private var group: String?
    @ObservationIgnored private var connectionSeq: UInt64 = 0
    @ObservationIgnored private var sourcesReadAt: ContinuousClock.Instant?
    @ObservationIgnored private var sourcesSeq: UInt64 = 0
    @ObservationIgnored private var activeSourceReads = 0
    @ObservationIgnored private var removedSeq: UInt64 = 0
    @ObservationIgnored private var latestRemovedInFlight = false
    @ObservationIgnored private var removedLoaded = false
    @ObservationIgnored private var pendingRemovedCheckIDs: Set<String> = []
    @ObservationIgnored private var pendingHideConfirmationIDs: Set<String> = []
    @ObservationIgnored private var pendingKnownHiddenRestoreIDs: Set<String> = []
    @ObservationIgnored private var pendingInitialNamedIDs: Set<String> = []
    @ObservationIgnored private var lastObservedTotal: Int?
    @ObservationIgnored private var lastObservedRowCount: Int?
    @ObservationIgnored private var previousWindowBoundary: PersonalAgentSession?
    @ObservationIgnored private var pendingDeltaOutsideRows: [PersonalAgentSession] = []
    @ObservationIgnored private var restorableOutsideIDs: Set<String> = []
    @ObservationIgnored private var synchronizingPending = false
    @ObservationIgnored private var outsideReloadTask: Task<Void, Never>?
    @ObservationIgnored private var removedSyncFailed = false
    @ObservationIgnored private var metadataLoaded = false
    @ObservationIgnored private let clock: (@Sendable () -> ContinuousClock.Instant)?
    @ObservationIgnored private let waitForHints: (@MainActor () async throws -> Void)?

    init(clock: (@Sendable () -> ContinuousClock.Instant)? = nil,
         waitForHints: (@MainActor () async throws -> Void)? = nil) {
        self.clock = clock
        self.waitForHints = waitForHints
    }

    func connect(_ api: APIClient) {
        guard configuration != api.config || group != api.group else { return }
        page?.cancel()
        connectionSeq &+= 1
        configuration = api.config
        group = api.group
        going = []
        removed = []
        sources = []
        error = nil
        sourcesReadAt = nil
        sourcesSeq &+= 1
        activeSourceReads = 0
        removedSeq &+= 1
        latestRemovedInFlight = false
        removedLoaded = false
        pendingRemovedCheckIDs = []
        pendingHideConfirmationIDs = []
        pendingKnownHiddenRestoreIDs = []
        pendingInitialNamedIDs = []
        lastObservedTotal = nil
        lastObservedRowCount = nil
        previousWindowBoundary = nil
        pendingDeltaOutsideRows = []
        restorableOutsideIDs = []
        synchronizingPending = false
        outsideReloadTask?.cancel()
        outsideReloadTask = nil
        removedSyncFailed = false
        metadataLoaded = false
        let hintWait = waitForHints ?? { try await Task.sleep(for: .milliseconds(150)) }
        let listPage = SessionListModel<PersonalAgentSession>(id: { $0.id }, removalID: { $0 },
            fetch: { try await api.personalAgentListPage($0, cursor: $1, since: $2) },
            counts: { try await api.sessionListCounts($0, personal: true) },
            waitForHints: hintWait)
        listPage.changed = { PersonalAgentIndex.update($0) }
        listPage.outside = { [weak self, weak listPage] rows in
            guard let self, let listPage, self.page === listPage else { return }
            self.pendingDeltaOutsideRows.append(contentsOf: rows)
        }
        listPage.published = { [weak self, weak listPage] in
            guard let self, let listPage, self.page === listPage, self.matches(api) else { return }
            let outside = self.pendingDeltaOutsideRows
            self.pendingDeltaOutsideRows = []
            // Match server ordering (sessionlist/query.go): newer rankTimeMs first, then id ascending.
            let ranksBefore: (PersonalAgentSession, PersonalAgentSession) -> Bool = { a, b in
                a.rankTimeMs != b.rankTimeMs ? a.rankTimeMs > b.rankTimeMs : a.id < b.id
            }
            let currentBoundary = listPage.rows.max(by: ranksBefore)
            if !outside.isEmpty {
                let grew = self.lastObservedTotal.map { listPage.total > $0 } ?? false
                let shrunk = self.lastObservedRowCount.map { listPage.rows.count < $0 } ?? false
                // Include the pre-delta boundary (and window shrinkage) so removing a loaded row doesn't strand
                // a concurrently restored session that now belongs in the freed window slot.
                let boundary = [self.previousWindowBoundary, currentBoundary].compactMap { $0 }.max(by: ranksBefore)
                let entering = outside.filter { row in
                    grew || shrunk || !listPage.hasMore || (boundary.map { ranksBefore(row, $0) } ?? true)
                }
                if !entering.isEmpty {
                    self.restorableOutsideIDs.formUnion(entering.map(\.id))
                    // If a delta confirms an out-of-window row entering the loaded window (for example an auto-restored
                    // hidden session whose named event arrived after initial /agents/hidden returned empty), reload page 1.
                    if listPage.paged, !self.synchronizingPending, self.pendingInitialNamedIDs.isEmpty, self.outsideReloadTask == nil {
                        let conn = self.connectionSeq
                        self.outsideReloadTask = Task { [weak self] in
                            defer { self?.outsideReloadTask = nil }
                            guard let self, self.connectionSeq == conn, self.matches(api) else { return }
                            let ids = self.restorableOutsideIDs
                            self.restorableOutsideIDs = []
                            _ = await self.reloadIfMissingFromPagedRows(ids, api: api)
                        }
                    }
                }
            }
            self.previousWindowBoundary = currentBoundary
            self.lastObservedRowCount = listPage.rows.count
            self.lastObservedTotal = listPage.total
            if listPage.error == nil { self.error = nil }
        }
        page = listPage
    }

    private func now() -> ContinuousClock.Instant { clock?() ?? .now }

    private func sourcesAreStale(at time: ContinuousClock.Instant) -> Bool {
        guard let readAt = sourcesReadAt else { return true }
        return readAt.duration(to: time) >= PersonalAgentSync.sourcesFreshness
    }

    private func matches(_ api: APIClient) -> Bool {
        configuration == api.config && group == api.group
    }

    private func stillOnConnection(_ conn: UInt64, standalone: Bool, api: APIClient) -> Bool {
        guard connectionSeq == conn else { return false }
        return (standalone && configuration == nil && group == nil) || matches(api)
    }

    /// True once initial metadata or a page has loaded so a returning view can resync events missed while unsubscribed.
    var needsResyncOnAppear: Bool { metadataLoaded || page?.loaded == true }

    /// Full load (initial visit, connection change, empty `agents` event, reconnect): reads preferences,
    /// source status, rows, and the removed list.
    func load(_ api: APIClient, query: SessionListQuery, prefs: PersonalAgentPrefsStore = .shared) async {
        _ = await performLoad(api, query: query, prefs: prefs, reloadOnRestore: true)
    }

    /// Applies a query change on an already-loaded connection without re-reading prefs, sources, or removed;
    /// falls back to a full `load` on first visit or hub switch.
    func selectQuery(_ api: APIClient, query: SessionListQuery, prefs: PersonalAgentPrefsStore = .shared) async {
        guard matches(api), metadataLoaded else {
            await load(api, query: query, prefs: prefs)
            return
        }
        if page?.query != query {
            lastObservedTotal = nil
            lastObservedRowCount = nil
            previousWindowBoundary = nil
            pendingDeltaOutsideRows = []
            restorableOutsideIDs = []
            outsideReloadTask?.cancel()
            outsideReloadTask = nil
        }
        await page?.select(query)
        guard !Task.isCancelled, matches(api) else { return }
        if page?.paged == true {
            _ = await syncAndReloadIfPendingMissing(api)
        }
        guard !Task.isCancelled, matches(api) else { return }
        if let failure = page?.error {
            error = String(localized: "Can't connect to personal agents: \(failure)")
        } else {
            error = nil
        }
    }

    @discardableResult
    private func performLoad(_ api: APIClient, query: SessionListQuery, prefs: PersonalAgentPrefsStore,
                             reloadOnRestore: Bool, schedulePrefs: ((APIClient) -> Void)? = nil) async -> Bool {
        connect(api)
        var reloadedRows = false
        if let schedulePrefs { schedulePrefs(api) }
        let awaitPrefs = schedulePrefs == nil
        async let p: Void = awaitPrefs ? prefs.load(api) : ()
        async let st: Void = readSources(api)
        async let rem: Set<String> = fetchRemoved(api)
        await page?.select(query)
        if await syncAndReloadIfPendingMissing(api) {
            reloadedRows = true
        }
        await st
        guard !Task.isCancelled, matches(api) else {
            _ = await (p, rem)
            return reloadedRows
        }
        if let failure = page?.error {
            // Say it plainly instead of showing stale rows as if they were current (§6 step 1).
            error = String(localized: "Can't connect to personal agents: \(failure)")
        } else {
            error = nil
        }
        let restoredIDs = await rem
        if !Task.isCancelled, matches(api), page?.paged == true {
            if await syncAndReloadIfPendingMissing(api) {
                reloadedRows = true
            }
            if reloadOnRestore, await reloadIfMissingFromPagedRows(restoredIDs, api: api) {
                reloadedRows = true
            }
        }
        _ = await p
        if !Task.isCancelled, matches(api) { metadataLoaded = true }
        return reloadedRows
    }

    private func reloadPagedWindow(_ api: APIClient) async {
        await page?.reload()
        _ = await syncAndReloadIfPendingMissing(api)
    }

    private func reloadIfMissingFromPagedRows(_ ids: Set<String>, api: APIClient) async -> Bool {
        guard !ids.isEmpty, !Task.isCancelled, matches(api), page?.paged == true, page?.loaded == true else { return false }
        let visibleIDs = Set((page?.rows ?? []).map(\.id))
        guard !ids.subtracting(visibleIDs).isEmpty else { return false }
        await reloadPagedWindow(api)
        return true
    }

    private func syncAndReloadIfPendingMissing(_ api: APIClient, alreadySynchronized: Bool = false) async -> Bool {
        var reloaded = false
        var synced = alreadySynchronized
        for _ in 0..<3 {
            guard !Task.isCancelled, matches(api), page?.loaded == true else { break }
            let knownPending = pendingKnownHiddenRestoreIDs
            pendingKnownHiddenRestoreIDs = []
            if !knownPending.isEmpty {
                guard page?.paged == true else { break }
                let visibleIDs = Set((page?.rows ?? []).map(\.id))
                if !knownPending.subtracting(visibleIDs).isEmpty {
                    await page?.reload()
                    reloaded = true
                    synced = false
                    continue
                }
            }
            let initialPending = pendingInitialNamedIDs
            if !initialPending.isEmpty {
                guard page?.paged == true else {
                    pendingInitialNamedIDs = []
                    restorableOutsideIDs = []
                    break
                }
                let visibleIDs = Set((page?.rows ?? []).map(\.id))
                let missingInitial = initialPending.subtracting(visibleIDs)
                pendingInitialNamedIDs.subtract(initialPending)
                if !missingInitial.isEmpty, !synced, missingInitial.isDisjoint(with: restorableOutsideIDs) {
                    // Check a `since` delta first so unrelated off-window updates never reset a scrolled page.
                    synchronizingPending = true
                    await page?.synchronize()
                    synchronizingPending = false
                    synced = true
                    guard !Task.isCancelled, matches(api), page?.loaded == true, page?.paged == true else { break }
                }
                let confirmed = restorableOutsideIDs
                    .subtracting(Set((page?.rows ?? []).map(\.id)))
                restorableOutsideIDs = []
                if !confirmed.isEmpty {
                    await page?.reload()
                    reloaded = true
                    synced = false
                    continue
                }
            } else if !restorableOutsideIDs.isEmpty, page?.paged == true {
                let confirmed = restorableOutsideIDs
                    .subtracting(Set((page?.rows ?? []).map(\.id)))
                restorableOutsideIDs = []
                if !confirmed.isEmpty {
                    await page?.reload()
                    reloaded = true
                    synced = false
                    continue
                }
            }
            break
        }
        return reloaded
    }

    /// Pull-to-refresh: reloads rows from scratch and reads preferences, source status, and removed list.
    func refresh(_ api: APIClient, query: SessionListQuery, prefs: PersonalAgentPrefsStore = .shared) async {
        connect(api)
        await reloadPagedWindow(api)
        guard !Task.isCancelled, matches(api) else { return }
        await load(api, query: query, prefs: prefs)
    }

    /// Handles a hub `agents` / `agents.prefs` event:
    /// - Empty `session_ids`, reconnects, or uninitialized state reload prefs, sources, rows, and removed.
    /// - Pure `agents.prefs` events reload `GET /api/v1/agents/prefs` only.
    /// - Named-session events re-read rows (via `since=<revision>` when paged), reload `GET /api/v1/agents/prefs`
    ///   when coalesced with `agents.prefs`, refresh `GET /api/v1/agents` once a minute old, and refresh
    ///   `GET /api/v1/agents/hidden` only when a named session matches `removed` / `going` or recovers from a prior
    ///   failed hidden read (coalescing in-flight reads without wiping scrolled pages on unrelated events).
    func handle(_ change: PersonalAgentChange, api: APIClient, query: SessionListQuery,
                prefs: PersonalAgentPrefsStore = .shared,
                schedulePrefs: ((APIClient) -> Void)? = nil) async {
        guard change.everything || change.prefsChanged || !change.sessionIDs.isEmpty else { return }
        let reconnected = !matches(api)
        let wasLoaded = !reconnected && page?.loaded == true
        let wasLoading = !reconnected && page?.loading == true
        let matchedKnownHidden = !reconnected && !change.sessionIDs.isEmpty
            && (!going.isDisjoint(with: change.sessionIDs)
                || !pendingHideConfirmationIDs.isDisjoint(with: change.sessionIDs)
                || removed.contains { change.sessionIDs.contains($0.id) })
        let missingFromRows = !wasLoaded ? change.sessionIDs
            : change.sessionIDs.subtracting(Set((page?.rows ?? []).map(\.id)))
        if !wasLoaded && wasLoading && matchedKnownHidden {
            pendingKnownHiddenRestoreIDs.formUnion(change.sessionIDs)
        } else if (!removedLoaded || !wasLoaded) && !missingFromRows.isEmpty && !matchedKnownHidden {
            pendingInitialNamedIDs.formUnion(missingFromRows)
        }
        if change.everything || reconnected || (!metadataLoaded && !wasLoaded && !wasLoading) {
            let removedBefore = Set(removed.map(\.id)).union(pendingHideConfirmationIDs)
            let matchedHiddenBefore = matchedKnownHidden
            let reloadedInLoad = await performLoad(api, query: query, prefs: prefs,
                                                   reloadOnRestore: !(wasLoaded || wasLoading),
                                                   schedulePrefs: schedulePrefs)
            guard !Task.isCancelled, matches(api) else { return }
            if wasLoaded || wasLoading {
                let removedAfter = Set(removed.map(\.id))
                var restoredIDs = removedBefore.subtracting(removedAfter)
                if matchedHiddenBefore { restoredIDs.formUnion(change.sessionIDs) }
                // A paged delta only updates rows already in the window, so an empty page or any restored hidden
                // session still missing from page 1 reads page 1 afresh.
                if page?.rows.isEmpty == true && !reloadedInLoad {
                    await reloadPagedWindow(api)
                } else if await reloadIfMissingFromPagedRows(restoredIDs, api: api) {
                    // Reloaded page 1 to bring restored hidden row(s) back into the window.
                } else if !reloadedInLoad {
                    page?.invalidate()
                }
            }
            return
        }
        if change.sessionIDs.isEmpty {
            if change.prefsChanged {
                if let schedulePrefs { schedulePrefs(api) } else { await prefs.load(api) }
            }
            return
        }
        let readPrefs = change.prefsChanged
        if readPrefs, let schedulePrefs { schedulePrefs(api) }
        let readStaleSources = activeSourceReads == 0 && sourcesAreStale(at: now())
        let readRemovedNow: Bool
        if latestRemovedInFlight {
            pendingRemovedCheckIDs.formUnion(change.sessionIDs)
            readRemovedNow = false
        } else {
            readRemovedNow = matchedKnownHidden || removedSyncFailed
        }
        let awaitPrefs = readPrefs && schedulePrefs == nil
        async let p: Void = awaitPrefs ? prefs.load(api) : ()
        async let st: Void = readStaleSources ? readSources(api) : ()
        async let rem: Set<String> = readRemovedNow ? fetchRemoved(api) : []
        var awaitedRowRead = false
        var synchronizedPending = false
        if page?.loaded != true && page?.loading != true {
            await page?.select(query)
            awaitedRowRead = true
        } else if (page?.rows.isEmpty == true || (matchedKnownHidden && page?.paged == true)) && page?.loaded == true {
            // A paged delta only updates rows already in the window, so an empty page or an auto-restored hidden
            // session reloads page 1 to bring the returned row back into the list.
            await reloadPagedWindow(api)
            awaitedRowRead = true
        } else if !pendingInitialNamedIDs.isEmpty && page?.paged == true && page?.loaded == true {
            await page?.synchronize()
            awaitedRowRead = true
            synchronizedPending = true
        } else {
            page?.invalidate()
        }
        let (_, _, restoredIDs) = await (p, st, rem)
        if !Task.isCancelled, matches(api), page?.paged == true, page?.loaded == true {
            if await syncAndReloadIfPendingMissing(api, alreadySynchronized: synchronizedPending) {
                awaitedRowRead = true
            }
            if await reloadIfMissingFromPagedRows(restoredIDs, api: api) {
                awaitedRowRead = true
            }
        }
        if awaitedRowRead, !Task.isCancelled, matches(api) {
            if let failure = page?.error {
                error = String(localized: "Can't connect to personal agents: \(failure)")
            } else {
                error = nil
            }
        }
    }

    private func readSources(_ api: APIClient) async {
        guard matches(api) else { return }
        let conn = connectionSeq
        sourcesSeq &+= 1
        let mine = sourcesSeq
        activeSourceReads += 1
        defer { if connectionSeq == conn, activeSourceReads > 0 { activeSourceReads -= 1 } }
        guard let fetched = try? await api.personalAgentSources() else { return }
        let readAt = now()
        guard !Task.isCancelled, matches(api), sourcesSeq == mine else { return }
        sources = fetched
        sourcesReadAt = readAt
    }

    func loadRemoved(_ api: APIClient) async {
        let restoredIDs = await fetchRemoved(api)
        _ = await reloadIfMissingFromPagedRows(restoredIDs, api: api)
    }

    /// Reads `GET /api/v1/agents/hidden`, preserving the previous `removed` list on transient failures (clearing it
    /// on 404/405 for hubs without the route) and coalescing bounded follow-up reads when a named event matching a
    /// returned hidden session arrived while the request was in flight. Returns the set of previously removed IDs
    /// that left `removed`.
    @discardableResult
    private func fetchRemoved(_ api: APIClient) async -> Set<String> {
        let startConfig = configuration
        let startGroup = group
        let standalone = startConfig == nil && startGroup == nil
        guard standalone || matches(api) else { return [] }
        let conn = connectionSeq
        var restoredIDs: Set<String> = []
        var followUpsRemaining = 3
        while true {
            removedSeq &+= 1
            let mine = removedSeq
            latestRemovedInFlight = true
            let result: Result<[PersonalAgentSession], Error>
            do {
                result = .success(try await api.hiddenPersonalAgents())
            } catch {
                result = .failure(error)
            }
            if connectionSeq == conn, removedSeq == mine {
                latestRemovedInFlight = false
            }
            guard !Task.isCancelled, connectionSeq == conn, removedSeq == mine else {
                if connectionSeq == conn, removedSeq == mine, !pendingRemovedCheckIDs.isEmpty {
                    pendingRemovedCheckIDs = []
                    removedSyncFailed = true
                }
                return restoredIDs
            }
            // Accept when connected to the same hub, or when called standalone before `connect(_:)` (configuration still nil).
            guard (standalone && configuration == nil && group == nil) || matches(api) else { return restoredIDs }
            switch result {
            case .success(let fetched):
                removedLoaded = true
                let beforeIDs = Set(removed.map(\.id)).union(pendingHideConfirmationIDs)
                pendingHideConfirmationIDs = []
                let afterIDs = Set(fetched.map(\.id))
                restoredIDs.formUnion(beforeIDs.subtracting(afterIDs))
                removed = fetched
                removedSyncFailed = false
                let pending = pendingRemovedCheckIDs
                pendingRemovedCheckIDs = []
                if !pending.isDisjoint(with: afterIDs) {
                    if followUpsRemaining > 0 {
                        followUpsRemaining -= 1
                        continue
                    }
                    removedSyncFailed = true
                }
                return restoredIDs
            case .failure(let err as APIError) where err.status == 404 || err.status == 405:
                removed = []
                removedLoaded = true
                removedSyncFailed = false
                pendingRemovedCheckIDs = []
                pendingHideConfirmationIDs = []
                return restoredIDs
            case .failure:
                removedSyncFailed = true
                pendingRemovedCheckIDs = []
                return restoredIDs
            }
        }
    }

    /// Remove from List: the row goes at once and stays gone while the list is pulled again (the returned task); a
    /// refusal puts it back and is thrown for the caller to say. Returns once the hub took it, so Undo shows at once.
    @discardableResult
    func remove(_ s: PersonalAgentSession, api: APIClient) async throws -> Task<Void, Never> {
        let conn = connectionSeq
        let standalone = configuration == nil && group == nil
        going.insert(s.id)
        do {
            try await api.hidePersonalAgent(s.id)
        } catch {
            if stillOnConnection(conn, standalone: standalone, api: api) { going.remove(s.id) }
            throw error
        }
        if stillOnConnection(conn, standalone: standalone, api: api) {
            pendingHideConfirmationIDs.insert(s.id)
        }
        return Task {
            if stillOnConnection(conn, standalone: standalone, api: api) {
                await pull(api, expectedConnection: conn, standalone: standalone)
            }
            if stillOnConnection(conn, standalone: standalone, api: api) { going.remove(s.id) }
        }
    }

    /// Restore (and the toast's Undo): back in the list.
    func restore(_ s: PersonalAgentSession, api: APIClient) async throws {
        let conn = connectionSeq
        let standalone = configuration == nil && group == nil
        let originalIndex = removed.firstIndex { $0.id == s.id }
        let original = originalIndex.map { removed.remove(at: $0) }
        do {
            try await api.unhidePersonalAgent(s.id)
        } catch {
            guard stillOnConnection(conn, standalone: standalone, api: api) else { throw error }
            var restoredIDs = await fetchRemoved(api)
            guard stillOnConnection(conn, standalone: standalone, api: api) else { throw error }
            if removedSyncFailed {
                // Without an authoritative hidden list, restore the local entry so it doesn't vanish from both lists.
                if !removed.contains(where: { $0.id == s.id }), let original {
                    removed.insert(original, at: min(originalIndex ?? 0, removed.count))
                }
            } else if !removed.contains(where: { $0.id == s.id }) {
                restoredIDs.insert(s.id)
            }
            _ = await reloadIfMissingFromPagedRows(restoredIDs, api: api)
            throw error
        }
        guard stillOnConnection(conn, standalone: standalone, api: api) else { return }
        await pull(api, reloadPaged: true, expectedConnection: conn, standalone: standalone)
    }

    private func pull(_ api: APIClient, reloadPaged: Bool = false, expectedConnection: UInt64? = nil,
                      standalone: Bool = false) async {
        let conn = expectedConnection ?? connectionSeq
        guard !Task.isCancelled, stillOnConnection(conn, standalone: standalone, api: api) else { return }
        if let page {
            if page.paged && !reloadPaged { await page.synchronize() } else { await reloadPagedWindow(api) }
        }
        guard !Task.isCancelled, stillOnConnection(conn, standalone: standalone, api: api) else { return }
        let restoredIDs = await fetchRemoved(api)
        guard !Task.isCancelled, stillOnConnection(conn, standalone: standalone, api: api), page?.paged == true else { return }
        _ = await syncAndReloadIfPendingMissing(api)
        _ = await reloadIfMissingFromPagedRows(restoredIDs, api: api)
    }
}
