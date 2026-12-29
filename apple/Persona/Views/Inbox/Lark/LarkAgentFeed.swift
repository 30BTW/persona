import Foundation
import Observation

/// Which source slice the Messages page shows (orthogonal to the Unread filter).
nonisolated enum LarkFeedScope: Hashable, Sendable {
    case all
    case source(String)
    case agents
    case coding
}

/// One row of the Messages page: a messaging conversation, a personal Agent, or an active coding Agent (web `modules/lark/mixed-feed.ts`).
nonisolated enum LarkFeedRow: Identifiable, Hashable, Sendable {
    case chat(LarkConversation)
    case agent(PersonalAgentSession)
    case coding(Session)

    /// Legacy chats keep their raw id; multi-source chats use their source-scoped key so identical ids across sources
    /// never collide in a `ForEach` or scroll anchor. Agents stay under their own prefixes.
    var id: String {
        switch self {
        case .chat(let c): c.sourceID == nil ? c.id : c.key
        case .agent(let s): LarkAgentFeed.key(s.id)
        case .coding(let s): LarkAgentFeed.codingKey(s.key)
        }
    }

    var unread: Int {
        switch self {
        case .chat(let c): c.badge
        case .agent(let s): s.unreadCount
        case .coding(let s): s.pendingInteractions
        }
    }
}

/// The personal Agents and optional active coding Agents on the Messages page (docs/extensions/lark-migration.md
/// "Personal Agents in Messages"): listed with the Feishu chats, the latest message/activity first, without moving a
/// Feishu row. While Feishu has a next page, an Agent older than the oldest chat loaded waits for it: a later page may
/// hold newer chats, and the Agent would jump up past them. A search lists every match. Pinned Agents sit on the shelf
/// with the pinned chats and stay in the list, as pinned chats do here.
nonisolated enum LarkAgentFeed {
    static func key(_ id: String) -> String { "agent:" + id }
    static func codingKey(_ key: SessionKey) -> String { "coding:" + key.path }

    private static func time(_ s: PersonalAgentSession) -> Int64 { max(0, s.rankTimeMs) }
    private static func time(_ s: Session) -> Int64 {
        guard let at = s.updatedAt ?? s.startedAt else { return 0 }
        return max(0, Int64((at.timeIntervalSince1970 * 1000).rounded()))
    }
    private static func time(_ c: LarkConversation) -> Int64 {
        guard let at = c.updatedAt else { return 0 }
        return max(0, Int64((at.timeIntervalSince1970 * 1000).rounded()))
    }
    private static func rowTime(_ row: LarkFeedRow) -> Int64 {
        switch row {
        case .chat(let c): time(c)
        case .agent(let s): time(s)
        case .coding(let s): time(s)
        }
    }

    /// Non-archived, top-level coding Agent sessions eligible for the Messages mixed feed.
    static func eligibleCoding(_ sessions: [Session]) -> [Session] {
        sessions.filter { s in
            !s.assistant
                && s.archived != true
                && s.isSubagent != true
                && (s.foldedUnder ?? "").isEmpty
                && s.hiddenByDirectory != true
        }
    }

    /// Whether a coding Agent counts as unread/needing attention for the Messages Unread filter.
    static func isUnreadCoding(_ s: Session, muted: Bool = false) -> Bool {
        guard !muted else { return false }
        return s.pendingInteractions > 0 || s.state == .unread || s.state == .needsYou
    }

    /// Newest first, ties by id so the order holds across refreshes.
    static func newest(_ agents: [PersonalAgentSession]) -> [PersonalAgentSession] {
        agents.sorted { time($0) != time($1) ? time($0) > time($1) : $0.id < $1.id }
    }

    /// Coding Agents newest first, ties by key path so the order holds across refreshes.
    static func newestCoding(_ sessions: [Session]) -> [Session] {
        sessions.sorted { time($0) != time($1) ? time($0) > time($1) : $0.key.path < $1.key.path }
    }

    /// Non-Lark rows newest first, ties by row id so ordering stays deterministic across refreshes.
    private static func newestMixed(_ agents: [PersonalAgentSession], _ coding: [Session]) -> [LarkFeedRow] {
        let combined = agents.map(LarkFeedRow.agent) + coding.map(LarkFeedRow.coding)
        return combined.sorted { rowTime($0) != rowTime($1) ? rowTime($0) > rowTime($1) : $0.id < $1.id }
    }

    /// `chats` in their own order with each personal Agent and coding Agent put before the first chat older than it.
    static func interleave(_ chats: [LarkConversation], _ agents: [PersonalAgentSession], coding: [Session] = []) -> [LarkFeedRow] {
        let rest = newestMixed(agents, coding)
        var out: [LarkFeedRow] = []
        out.reserveCapacity(chats.count + rest.count)
        var next = rest.startIndex
        for c in chats {
            let at = time(c)
            while next < rest.endIndex, rowTime(rest[next]) > at { out.append(rest[next]); next += 1 }
            out.append(.chat(c))
        }
        out.append(contentsOf: rest[next...])
        return out
    }

    /// Whether a personal Agent matches a search: its name, its service, its latest message.
    static func matches(_ s: PersonalAgentSession, _ query: String) -> Bool {
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !q.isEmpty else { return true }
        return [s.title, s.provider, PersonalAgentArrange.providerLabel(s.provider), s.previewText ?? ""]
            .contains { $0.localizedStandardContains(q) }
    }

    /// Whether a coding Agent matches a search: title, folder, model, agent/vendor, hosting engine, or latest text.
    static func matches(_ s: Session, _ query: String) -> Bool {
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !q.isEmpty else { return true }
        let identity = CodingAgentIdentity(s)
        let engine = HostingEngine.of(s)?.displayName ?? ""
        return [
            s.displayTitle,
            s.title,
            s.folderName,
            s.cwd,
            s.lastText ?? "",
            s.agent ?? "",
            s.agentLabelHint ?? "",
            s.model ?? "",
            identity.name,
            engine,
            s.machineID,
        ].contains { $0.localizedStandardContains(q) }
    }

    /// The personal Agents the list shows under the loaded Feishu pages: those not older than the oldest chat loaded
    /// while there is a next page (none before the first page, none without a time), every one once there is none.
    static func shown(_ agents: [PersonalAgentSession], loaded chats: [LarkConversation], more: Bool) -> [PersonalAgentSession] {
        guard more else { return agents }
        guard !chats.isEmpty else { return [] }
        let oldest = chats.map(time).min() ?? 0
        return agents.filter { time($0) > 0 && time($0) >= oldest }
    }

    /// The coding Agents shown under the loaded Feishu pages (same paging boundary rule as personal Agents).
    static func shownCoding(_ sessions: [Session], loaded chats: [LarkConversation], more: Bool) -> [Session] {
        guard more else { return sessions }
        guard !chats.isEmpty else { return [] }
        let oldest = chats.map(time).min() ?? 0
        return sessions.filter { time($0) > 0 && time($0) >= oldest }
    }

    /// Backwards-compatible list helper for personal Agents only.
    /// `chats` is the caller's already-filtered Feishu list (`LarkConversationsModel.listed`, which already reflects
    /// Feishu's unread filter/gateway page); `loaded` holds the loaded pages for the paging boundary; `unreadOnly`
    /// filters the personal Agents.
    static func rows(chats: [LarkConversation], loaded: [LarkConversation], more: Bool, agents: [PersonalAgentSession],
                     query: String, agentsOnly: Bool, unreadOnly: Bool) -> [LarkFeedRow] {
        rows(chats: chats, loaded: loaded, more: more, agents: agents, coding: [],
             mutedCoding: [], query: query, scope: agentsOnly ? .agents : .all, unreadOnly: unreadOnly)
    }

    /// Merges conversations from multiple messaging sources newest-first with deterministic key tie-breaking.
    static func mergeSources(_ lists: [[LarkConversation]]) -> [LarkConversation] {
        let flat = lists.flatMap { $0 }
        guard lists.count > 1 else { return flat }
        return flat.sorted { a, b in
            let ta = time(a), tb = time(b)
            return ta != tb ? ta > tb : a.key < b.key
        }
    }

    /// The page's list combining messaging conversations, personal Agents, and active coding Agents.
    /// `chats` is the caller's already-filtered conversation list (for legacy Lark, `LarkConversationsModel.listed`,
    /// already filtered when `filter == .unread`); `loaded` is the loaded pages used for the paging boundary;
    /// `unreadOnly` filters personal and coding Agents.
    static func rows(chats: [LarkConversation], loaded: [LarkConversation], more: Bool,
                     agents: [PersonalAgentSession], coding: [Session], mutedCoding: Set<SessionKey> = [],
                     query: String, scope: LarkFeedScope, unreadOnly: Bool) -> [LarkFeedRow] {
        let searching = !query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        let pickedAgents = (scope == .all || scope == .agents)
            ? agents.filter { matches($0, query) && (!unreadOnly || $0.unreadCount > 0) }
            : []
        let pickedCoding = (scope == .all || scope == .coding)
            ? eligibleCoding(coding).filter {
                matches($0, query) && (!unreadOnly || isUnreadCoding($0, muted: mutedCoding.contains($0.key)))
            }
            : []
        switch scope {
        case .agents:
            return newest(pickedAgents).map(LarkFeedRow.agent)
        case .coding:
            return newestCoding(pickedCoding).map(LarkFeedRow.coding)
        case .source(let sourceID):
            return chats.filter { $0.sourceID == sourceID }.map(LarkFeedRow.chat)
        case .all:
            let shownA = searching ? pickedAgents : shown(pickedAgents, loaded: loaded, more: more)
            let shownC = searching ? pickedCoding : shownCoding(pickedCoding, loaded: loaded, more: more)
            return interleave(chats, shownA, coding: shownC)
        }
    }

    /// Backwards-compatible shelf helper for personal Agents only.
    static func shelf(chats: [LarkConversation], agents: [PersonalAgentSession], pins: [String], agentsOnly: Bool) -> [LarkFeedRow] {
        shelf(chats: chats, agents: agents, pins: pins, coding: [], codingPins: [], scope: agentsOnly ? .agents : .all)
    }

    /// The shelf: pinned chats with pinned personal Agents and coding Agents by latest activity.
    static func shelf(chats: [LarkConversation], agents: [PersonalAgentSession], pins: [String],
                      coding: [Session], codingPins: Set<SessionKey>, scope: LarkFeedScope) -> [LarkFeedRow] {
        let byID = Dictionary(agents.map { ($0.id, $0) }, uniquingKeysWith: { a, _ in a })
        let pinnedAgents = (scope == .all || scope == .agents) ? pins.compactMap { byID[$0] } : []
        let pinnedCoding = (scope == .all || scope == .coding) ? eligibleCoding(coding).filter { codingPins.contains($0.key) } : []
        switch scope {
        case .all:
            return interleave(chats, pinnedAgents, coding: pinnedCoding)
        case .source(let sourceID):
            return chats.filter { $0.sourceID == sourceID }.map(LarkFeedRow.chat)
        case .agents:
            return interleave([], pinnedAgents, coding: [])
        case .coding:
            return interleave([], [], coding: pinnedCoding)
        }
    }

    /// The second line of a personal Agent's row: its latest message on one line, "Me: …" for the user's own; nil without one.
    static func preview(_ s: PersonalAgentSession) -> String? {
        let text = (s.previewText ?? "").split(whereSeparator: \.isWhitespace).joined(separator: " ")
        guard !text.isEmpty else { return nil }
        return s.previewIsMine == true ? String(localized: "Me: \(text)", comment: "A personal Agent's latest message, sent by the user, in the Messages list") : text
    }

    /// One-line fallback preview for a coding Agent when no richer list preview is available.
    static func codingSummary(_ s: Session) -> String? {
        let text = (s.lastText ?? "").split(whereSeparator: \.isWhitespace).joined(separator: " ")
        return text.isEmpty ? nil : text
    }
}

/// The personal Agents the Messages page lists: the hub's list (Removed ones left out), kept current on its `agents`
/// events via paged `since` deltas where supported. A failed read keeps the last list.
@MainActor @Observable final class LarkAgentFeedModel {
    private(set) var sessions: [PersonalAgentSession] = []
    @ObservationIgnored private var connection: PersonalAgentEntryModel.Connection?
    @ObservationIgnored private var listRevision: String?
    @ObservationIgnored private var requestID: UInt64 = 0
    @ObservationIgnored private let sync: PersonalAgentSync?

    init(sessions: [PersonalAgentSession] = [], sync: PersonalAgentSync? = nil) {
        self.sessions = sessions
        self.sync = sync
    }

    /// Subscribes before the first read, so a change during it is not missed.
    func watch(_ api: APIClient?, prefs: PersonalAgentPrefsStore? = nil) async {
        guard let api else {
            connection = nil
            listRevision = nil
            requestID &+= 1
            if !sessions.isEmpty { sessions = [] }
            return
        }
        let changes = (sync ?? .shared).changes()
        // Each watch owns its own prefs task so an exiting earlier watch cannot cancel a newer watch's load,
        // and a slow `/agents/prefs` response never stalls incoming session updates in `changes`.
        var watchPrefsTask: Task<Void, Never>?
        func startPrefsLoad() {
            guard let prefs else { return }
            watchPrefsTask?.cancel()
            watchPrefsTask = Task { await prefs.load(api) }
        }
        defer { watchPrefsTask?.cancel() }
        startPrefsLoad()
        await refresh(api)
        for await change in changes {
            guard !Task.isCancelled else { return }
            if change.everything || change.prefsChanged { startPrefsLoad() }
            await applySessions(change, api: api)
        }
    }

    /// Full read (initial load, empty `agents` event, reconnect): loads every page and records the revision.
    func refresh(_ api: APIClient) async {
        await loadFull(api)
    }

    /// Named-session events read only changes since the last revision; empty events re-read the whole list;
    /// pure `agents.prefs` events reload preferences without touching `/agents/sessions`.
    func apply(_ change: PersonalAgentChange, api: APIClient, prefs: PersonalAgentPrefsStore? = nil) async {
        async let p: Void = loadPrefsIfNeeded(api, prefs: prefs, needed: change.everything || change.prefsChanged)
        await applySessions(change, api: api)
        await p
    }

    private func applySessions(_ change: PersonalAgentChange, api: APIClient) async {
        if change.everything {
            await loadFull(api)
        } else if !change.sessionIDs.isEmpty {
            if connection != PersonalAgentEntryModel.Connection(api) || listRevision == nil {
                await loadFull(api)
            } else {
                await loadDelta(api)
            }
        }
    }

    private func loadPrefsIfNeeded(_ api: APIClient, prefs: PersonalAgentPrefsStore?, needed: Bool) async {
        guard needed, let prefs else { return }
        await prefs.load(api)
    }

    private func loadFull(_ api: APIClient) async {
        let key = PersonalAgentEntryModel.Connection(api)
        if connection != key {
            connection = key
            listRevision = nil
            if !sessions.isEmpty { sessions = [] }
        }
        requestID &+= 1
        let mine = requestID
        for attempt in 0..<2 {
            do {
                var page = try await api.personalAgentListPage(SessionListQuery(), limit: SessionListQuery.completePageSize)
                guard !Task.isCancelled, connection == key, requestID == mine else { return }
                var collected = page.sessions
                if page.isPaged {
                    var cursors = Set<String>()
                    while page.hasMore == true {
                        guard let next = page.nextCursor, cursors.insert(next).inserted else {
                            throw APIError(status: 0, message: "Invalid list cursor")
                        }
                        let more = try await api.personalAgentListPage(SessionListQuery(), cursor: next, limit: SessionListQuery.completePageSize)
                        guard !Task.isCancelled, connection == key, requestID == mine else { return }
                        guard more.revision == page.revision else {
                            throw APIError(status: 409, message: "List snapshot changed")
                        }
                        collected += more.sessions
                        page.hasMore = more.hasMore
                        page.nextCursor = more.nextCursor
                    }
                }
                guard !Task.isCancelled, connection == key, requestID == mine else { return }
                let list = Self.unique(collected)
                listRevision = page.isPaged ? page.revision : nil
                if list != sessions { sessions = list }
                return
            } catch let error as APIError where error.status == 409 && attempt == 0 {
                guard !Task.isCancelled, connection == key, requestID == mine else { return }
                continue
            } catch {
                return
            }
        }
    }

    private func loadDelta(_ api: APIClient) async {
        let key = PersonalAgentEntryModel.Connection(api)
        guard connection == key, let since = listRevision else {
            await loadFull(api)
            return
        }
        requestID &+= 1
        let mine = requestID
        do {
            var next: String?
            var cursors = Set<String>()
            var upserts: [String: PersonalAgentSession] = [:]
            var upsertOrder: [String] = []
            var removals = Set<String>()
            var target: String?
            repeat {
                let page = try await api.personalAgentListPage(SessionListQuery(), cursor: next, since: since, limit: SessionListQuery.completePageSize)
                guard !Task.isCancelled, connection == key, requestID == mine else { return }
                if !page.isPaged {
                    let list = Self.unique(page.sessions)
                    listRevision = nil
                    if list != sessions { sessions = list }
                    return
                }
                if let target, target != page.revision { throw APIError(status: 409, message: "List delta changed") }
                target = page.revision
                for row in page.sessions {
                    if upserts[row.id] == nil { upsertOrder.append(row.id) }
                    upserts[row.id] = row
                }
                removals.formUnion(page.remove ?? [])
                if page.hasMore == true {
                    guard let cursor = page.nextCursor, cursors.insert(cursor).inserted else {
                        throw APIError(status: 409, message: "Invalid list cursor")
                    }
                    next = cursor
                } else {
                    next = nil
                }
            } while next != nil
            guard !Task.isCancelled, connection == key, requestID == mine else { return }
            var existingIDs = Set<String>()
            var updated = sessions.compactMap { row -> PersonalAgentSession? in
                guard !removals.contains(row.id) else { return nil }
                existingIDs.insert(row.id)
                return upserts[row.id] ?? row
            }
            for id in upsertOrder where !existingIDs.contains(id) && !removals.contains(id) {
                if let row = upserts[id] { updated.append(row) }
            }
            listRevision = target
            if updated != sessions { sessions = updated }
        } catch let error as APIError where error.status == 409 {
            guard !Task.isCancelled, connection == key, requestID == mine else { return }
            listRevision = nil
            await loadFull(api)
        } catch {
            // Keep the last list and revision on transient errors.
        }
    }

    private static func unique(_ list: [PersonalAgentSession]) -> [PersonalAgentSession] {
        var seen = Set<String>()
        return list.filter { seen.insert($0.id).inserted }
    }
}
