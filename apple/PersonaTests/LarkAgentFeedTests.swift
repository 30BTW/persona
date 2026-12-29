import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The personal Agents on the Messages page (`LarkAgentFeed`, web `modules/lark/mixed-feed.test.ts`): put in with the
/// Feishu chats by their latest message without moving a chat, waiting for the next page when older than every chat
/// loaded, on the shelf once pinned, and alone under the "AI Assistants" pill.
@MainActor struct LarkAgentFeedTests {
    private let base = Date(timeIntervalSince1970: 1_800_000_000)
    private func at(_ h: Double) -> Date { base.addingTimeInterval(h * 3600) }
    private func chat(_ id: String, _ h: Double, unread: Int = 0, name: String? = nil, preview: String = "") -> LarkConversation {
        var c = LarkConversation(id: id, name: name ?? id, isGroup: false, unread: unread, preview: preview)
        c.updatedAt = at(h)
        return c
    }
    private func agent(_ id: String, _ h: Double?, unread: Int = 0, title: String? = nil, preview: String? = nil, mine: Bool? = nil) -> PersonalAgentSession {
        PersonalAgentSession(id: id, source: "example", sessionKey: id, provider: "grok_bot", title: title ?? id, canSend: true,
                             unreadCount: unread, rankTimeMs: h.map { Int64(at($0).timeIntervalSince1970 * 1000) } ?? 0,
                             previewText: preview, previewIsMine: mine)
    }
    private func ids(_ rows: [LarkFeedRow]) -> [String] { rows.map(\.id) }

    @Test func agentsGoBeforeTheFirstOlderChatWithoutMovingAChat() {
        let rows = LarkAgentFeed.interleave([chat("c5", 5), chat("c8", 8), chat("c2", 2)], [agent("a6", 6), agent("a9", 9), agent("a1", 1)])
        #expect(ids(rows) == ["agent:a9", "agent:a6", "c5", "c8", "c2", "agent:a1"])
    }

    @Test func olderAgentsWaitForTheNextFeishuPage() {
        let loaded = [chat("c9", 9), chat("c5", 5)]
        let agents = [agent("a7", 7), agent("a5", 5), agent("a2", 2), agent("none", nil)]
        let paged = LarkAgentFeed.rows(chats: loaded, loaded: loaded, more: true, agents: agents, query: "", agentsOnly: false, unreadOnly: false)
        #expect(ids(paged) == ["c9", "agent:a7", "c5", "agent:a5"])
        let all = LarkAgentFeed.rows(chats: loaded, loaded: loaded, more: false, agents: agents, query: "", agentsOnly: false, unreadOnly: false)
        #expect(ids(all) == ["c9", "agent:a7", "c5", "agent:a5", "agent:a2", "agent:none"])
        // nothing of Feishu loaded yet: no Agent jumps in ahead of the first page
        #expect(LarkAgentFeed.rows(chats: [], loaded: [], more: true, agents: agents, query: "", agentsOnly: false, unreadOnly: false).isEmpty)
    }

    @Test func aSearchListsEveryMatchingAgentByNameServiceOrLatestMessage() {
        let loaded = [chat("c9", 9)]
        let agents = [agent("a1", 1, title: "Helper", preview: "Draft ready"), agent("a2", 2, title: "Other")]
        #expect(ids(LarkAgentFeed.rows(chats: loaded, loaded: loaded, more: true, agents: agents, query: "draft", agentsOnly: false, unreadOnly: false)) == ["c9", "agent:a1"])
        #expect(ids(LarkAgentFeed.rows(chats: [], loaded: loaded, more: true, agents: agents, query: "grok", agentsOnly: false, unreadOnly: false)) == ["agent:a2", "agent:a1"])
    }

    @Test func unreadAndAgentsOnlyFilters() {
        let loaded = [chat("c9", 9, unread: 2)]
        let agents = [agent("a7", 7, unread: 1), agent("a8", 8)]
        #expect(ids(LarkAgentFeed.rows(chats: loaded, loaded: loaded, more: false, agents: agents, query: "", agentsOnly: false, unreadOnly: true)) == ["c9", "agent:a7"])
        #expect(ids(LarkAgentFeed.rows(chats: loaded, loaded: loaded, more: true, agents: agents, query: "", agentsOnly: true, unreadOnly: false)) == ["agent:a8", "agent:a7"])
    }

    @Test func pinnedAgentsJoinThePinnedChatsOnTheShelf() {
        let agents = [agent("a9", 9), agent("a1", 1), agent("a4", 4)]
        let shelf = LarkAgentFeed.shelf(chats: [chat("p8", 8)], agents: agents, pins: ["a1", "a9", "gone"], agentsOnly: false)
        #expect(ids(shelf) == ["agent:a9", "p8", "agent:a1"])
        #expect(ids(LarkAgentFeed.shelf(chats: [chat("p8", 8)], agents: agents, pins: ["a1"], agentsOnly: true)) == ["agent:a1"])
        #expect(shelf.map(\.unread) == [0, 0, 0])
    }

    @Test func thePreviewIsOneLineAndMarksTheUsersOwn() {
        #expect(LarkAgentFeed.preview(agent("a", 1, preview: " hello\n world ")) == "hello world")
        #expect(LarkAgentFeed.preview(agent("a", 1, preview: "done", mine: true)) == String(localized: "Me: \("done")"))
        #expect(LarkAgentFeed.preview(agent("a", 1)) == nil)
    }

    @Test func theHubsPreviewFieldsDecodeAndStayOptional() throws {
        let full = try JSON.decoder.decode(PersonalAgentSession.self, from: Data("""
        {"id":"example:a","source":"example","sessionKey":"a","provider":"muse","title":"A","canSend":true,"unreadCount":0,
         "rankTimeMs":5,"previewText":"Hi","previewIsMine":true,"onTopRankTimeMs":42}
        """.utf8))
        #expect(full.previewText == "Hi" && full.previewIsMine == true && full.onTopRankTimeMs == 42)
        let old = try JSON.decoder.decode(PersonalAgentSession.self, from: Data("""
        {"id":"example:a","source":"example","sessionKey":"a","provider":"muse","title":"A","canSend":true,"unreadCount":0,"rankTimeMs":5}
        """.utf8))
        #expect(old.previewText == nil && old.previewIsMine == nil && old.onTopRankTimeMs == nil)
    }

    @Test func theChargeIsDrawnWheneverThereIsAFigureWhateverShowSays() {
        #expect(PersonalAgentCharge(PersonalAgentQuota(state: "ok", percent: 70, show: false))?.percent == 70)
        #expect(PersonalAgentCharge(PersonalAgentQuota(state: "ok", percent: 70))?.tone == .ok)
        #expect(PersonalAgentCharge(PersonalAgentQuota(state: "ok", remaining: 0.15))?.tone == .low)
        #expect(PersonalAgentCharge(PersonalAgentQuota(state: "ok", percent: 20))?.tone == .low)
        let used = PersonalAgentCharge(PersonalAgentQuota(state: "exhausted"))
        #expect(used?.level == 0 && used?.percent == 0 && used?.tone == .exhausted)
        #expect(PersonalAgentCharge(PersonalAgentQuota(state: "exhausted", percent: 40))?.tone == .exhausted)
        #expect(PersonalAgentCharge(PersonalAgentQuota(state: "ok", percent: 60, stale: true))?.tone == .stale)
        #expect(PersonalAgentCharge(PersonalAgentQuota(state: "ok", percent: 140))?.level == 1)
        #expect(PersonalAgentCharge(PersonalAgentQuota(state: "unknown")) == nil)
        #expect(PersonalAgentCharge(nil) == nil)
        let resets = PersonalAgentCharge(PersonalAgentQuota(state: "ok", percent: 50, resetsAt: .number(1_800_000_000_000)))
        #expect(resets?.resetsAt == Date(timeIntervalSince1970: 1_800_000_000))
        let rfcWhole = PersonalAgentCharge(PersonalAgentQuota(state: "ok", percent: 50, resetsAt: .string("2026-12-29T12:30:00Z")))
        #expect(rfcWhole?.resetsAt == JSON.parseDate("2026-12-29T12:30:00Z"))
        let rfcNano = PersonalAgentCharge(PersonalAgentQuota(state: "ok", percent: 50, resetsAt: .string("2026-12-29T12:30:00.123456789Z")))
        #expect(rfcNano?.resetsAt == JSON.parseDate("2026-12-29T12:30:00.123456789Z"))
        let rfcOffsetNano = PersonalAgentCharge(PersonalAgentQuota(state: "ok", percent: 50, resetsAt: .string("2026-12-29T20:30:00.987654321+08:00")))
        #expect(rfcOffsetNano?.resetsAt == JSON.parseDate("2026-12-29T12:30:00.987Z"))
        let badReset = PersonalAgentCharge(PersonalAgentQuota(state: "ok", percent: 50, resetsAt: .string("not-a-timestamp")))
        #expect(badReset?.resetsAt == nil)
    }

    @Test func aQuotaInAnotherShapeNeverBreaksTheList() throws {
        let rows = try JSON.decoder.decode([PersonalAgentSession].self, from: Data("""
        [{"id":"x:a","source":"x","sessionKey":"a","provider":"muse","title":"A","canSend":true,"unreadCount":0,"rankTimeMs":5,
          "quota":{"state":"low","percent":"fifteen","remaining":0.15,"buckets":[{"id":"day"}],"show":false}},
         {"id":"x:b","source":"x","sessionKey":"b","provider":"muse","title":"B","canSend":true,"unreadCount":0,"rankTimeMs":5,"quota":"n/a"}]
        """.utf8))
        #expect(rows.count == 2)
        #expect(rows[0].charge?.percent == 15 && rows[0].charge?.tone == .low)
        #expect(rows[1].charge == nil)
    }

    @Test func theFeedModelKeepsItsListWhenAReadFails() {
        let model = LarkAgentFeedModel(sessions: [agent("a", 1)])
        #expect(model.sessions.map(\.id) == ["a"])
    }

    private func sessionJSON(_ id: String, title: String? = nil, rank: Int64 = 1_800_000_000_000, unread: Int = 0) -> String {
        #"{"id":"\#(id)","source":"example","sessionKey":"\#(id)","provider":"grok_bot","title":"\#(title ?? id)","canSend":true,"unreadCount":\#(unread),"rankTimeMs":\#(rank)}"#
    }

    @Test func feedModelUsesPagedCompleteLoadAndIncrementalSinceDeltasOnNamedEvents() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let model = LarkAgentFeedModel(sync: sync)

        var deltaMode = 0
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] == nil {
                if req.query["cursor"] == nil {
                    #expect(req.query["summary"] == "1")
                    #expect(req.query["limit"] == String(SessionListQuery.completePageSize))
                    return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: "A1"))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r1","total":2}"#.utf8)
                }
                #expect(req.query["cursor"] == "p2")
                return Data(#"{"sessions":[\#(self.sessionJSON("example:b", title: "B1"))],"remove":[],"has_more":false,"revision":"r1","total":2}"#.utf8)
            }
            deltaMode += 1
            switch deltaMode {
            case 1:
                #expect(req.query["since"] == "r1")
                return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: "A2", unread: 3))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
            case 2:
                #expect(req.query["since"] == "r2")
                return Data(#"{"sessions":[\#(self.sessionJSON("example:c", title: "C1"))],"remove":["example:b"],"has_more":false,"revision":"r3","total":2}"#.utf8)
            default:
                return Data(#"{"sessions":[],"remove":[],"has_more":false,"revision":"r3","total":2}"#.utf8)
            }
        }

        let watch = Task { await model.watch(hub.client) }
        defer { watch.cancel() }
        try await wait { model.sessions.map(\.id) == ["example:a", "example:b"] }
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == 2)

        // Named event 1: updates existing row in place via `since=r1` (1 request, 1 changed row).
        sync.received(["example:a"])
        try await wait { model.sessions.first(where: { $0.id == "example:a" })?.title == "A2" }
        #expect(model.sessions.first(where: { $0.id == "example:a" })?.unreadCount == 3)
        #expect(model.sessions.map(\.id) == ["example:a", "example:b"])

        // Named event 2: appends new session and removes deleted session via `since=r2`.
        sync.received(["example:c"])
        try await wait { model.sessions.map(\.id) == ["example:a", "example:c"] }
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == 4)
        #expect(hub.sent("GET", "/api/v1/agents").isEmpty)
    }

    @Test func feedModelEmptyEventRecoversFullListAnd409FallsBackAndFailuresPreserveState() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let model = LarkAgentFeedModel(sync: sync)

        var baseTitle = "A1"
        var baseRev = "r1"
        var deltaError: Int? = nil
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] != nil {
                if let status = deltaError {
                    deltaError = nil
                    throw APIError(status: status, message: "delta failed")
                }
                return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: "A-delta"))],"remove":[],"has_more":false,"revision":"r2","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: baseTitle))],"remove":[],"has_more":false,"revision":"\#(baseRev)","total":1}"#.utf8)
        }

        let watch = Task { await model.watch(hub.client) }
        defer { watch.cancel() }
        try await wait { model.sessions.first?.title == "A1" }

        // Transient 502 delta failure keeps existing rows and existing revision `r1`.
        deltaError = 502
        sync.received(["example:a"])
        try await wait { hub.sent("GET", "/api/v1/agents/sessions").count == 2 }
        #expect(model.sessions.first?.title == "A1")

        // Next named event retries from `r1` and lands `A-delta` at `r2`.
        sync.received(["example:a"])
        try await wait { model.sessions.first?.title == "A-delta" }
        #expect(hub.sent("GET", "/api/v1/agents/sessions").last?.query["since"] == "r1")

        // 409 revision_expired on `since=r2` falls back to full load cleanly.
        deltaError = 409
        baseTitle = "A-rebaselined"
        baseRev = "r9"
        sync.received(["example:a"])
        try await wait { model.sessions.first?.title == "A-rebaselined" }
        #expect(hub.sent("GET", "/api/v1/agents/sessions").last?.query["since"] == nil)

        // Empty session_ids event (reconnect / list-level change) always does a full read (`since == nil`).
        baseTitle = "A-full"
        baseRev = "r10"
        sync.received([])
        try await wait { model.sessions.first?.title == "A-full" }
        #expect(hub.sent("GET", "/api/v1/agents/sessions").last?.query["since"] == nil)
    }

    @Test func feedModelSupportsLegacyUnpagedHub() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let model = LarkAgentFeedModel(sync: sync)

        var title = "Legacy 1"
        hub.on("GET", "/api/v1/agents/sessions") { _ in
            Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: title))]}"#.utf8)
        }

        let watch = Task { await model.watch(hub.client) }
        defer { watch.cancel() }
        try await wait { model.sessions.first?.title == "Legacy 1" }

        title = "Legacy 2"
        sync.received(["example:a"])
        try await wait { model.sessions.first?.title == "Legacy 2" }
        #expect(hub.sent("GET", "/api/v1/agents/sessions").allSatisfy { $0.query["since"] == nil })
    }

    @Test func feedModelSwitchingHubClearsPreviousHubSessionsEvenWhenNewHubFails() async {
        let hubA = FakeHub(url: "https://hub-a.invalid")
        let hubB = FakeHub(url: "https://hub-b.invalid")
        hubA.on("GET", "/api/v1/agents/sessions",
                json: #"{"sessions":[\#(sessionJSON("example:a", title: "Hub A"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#)
        hubB.on("GET", "/api/v1/agents/sessions") { _ in throw APIError(status: 502, message: "hub B down") }

        let model = LarkAgentFeedModel()
        await model.refresh(hubA.client)
        #expect(model.sessions.map(\.title) == ["Hub A"])

        // Switching to a failing hub must clear Hub A's sessions rather than leaking them across hubs.
        await model.refresh(hubB.client)
        #expect(model.sessions.isEmpty)
    }

    @Test func feedModelPrefsEventReloadsPrefsOnlyWithoutSessionReadAndCoalescesWithNamed() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let suiteName = "persona.test.lark.feed.prefs.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defaults.removePersistentDomain(forName: suiteName)
        defer { defaults.removePersistentDomain(forName: suiteName) }
        let prefs = PersonalAgentPrefsStore(defaults: defaults)

        var prefsJSON = #"{"pins":[],"view":{},"sections":[],"assign":{}}"#
        var deltaTitle = "A2"
        var deltaRev = "r2"
        hub.on("GET", "/api/v1/agents/prefs") { _ in Data(prefsJSON.utf8) }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] == nil {
                return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: "A1"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: deltaTitle))],"remove":[],"has_more":false,"revision":"\#(deltaRev)","total":1}"#.utf8)
        }

        let model = LarkAgentFeedModel(sync: sync)
        let watch = Task { await model.watch(hub.client, prefs: prefs) }
        defer { watch.cancel() }
        try await wait { model.sessions.first?.title == "A1" && hub.sent("GET", "/api/v1/agents/prefs").count == 1 }
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == 1)

        // Pure agents.prefs event reloads /agents/prefs only — zero /agents/sessions requests.
        prefsJSON = #"{"pins":["example:a"],"view":{},"sections":[],"assign":{}}"#
        sync.receivedPrefs()
        try await wait { prefs.prefs.pins == ["example:a"] }
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == 1)

        // Pure named session event updates via `since` without touching /agents/prefs.
        sync.received(["example:a"])
        try await wait { model.sessions.first?.title == "A2" }
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == 2)

        // Coalesced prefs + named event updates both prefs and sessions.
        prefsJSON = #"{"pins":[],"view":{},"sections":[],"assign":{}}"#
        deltaTitle = "A3"
        deltaRev = "r3"
        await model.apply(PersonalAgentChange.prefs.merged(.from(["example:a"])), api: hub.client, prefs: prefs)
        #expect(prefs.prefs.pins.isEmpty)
        #expect(model.sessions.first?.title == "A3")
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 3)
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == 3)

        // Without a prefs store, pure prefs events are a complete no-op.
        let headless = LarkAgentFeedModel()
        await headless.refresh(hub.client)
        let sessionsBefore = hub.sent("GET", "/api/v1/agents/sessions").count
        let prefsBefore = hub.sent("GET", "/api/v1/agents/prefs").count
        await headless.apply(.prefs, api: hub.client)
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == sessionsBefore)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == prefsBefore)
    }

    @Test func feedModelSlowInitialPrefsDoesNotBlockIncomingSessionUpdates() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let suiteName = "persona.test.lark.feed.slowprefs.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defaults.removePersistentDomain(forName: suiteName)
        defer { defaults.removePersistentDomain(forName: suiteName) }
        let prefs = PersonalAgentPrefsStore(defaults: defaults)

        var releasePrefs: CheckedContinuation<Void, Never>?
        var prefsStarted = false
        hub.onAsync("GET", "/api/v1/agents/prefs") { _ in
            prefsStarted = true
            await withCheckedContinuation { cont in releasePrefs = cont }
            return Data(#"{"pins":["example:a"],"view":{},"sections":[],"assign":{}}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] == nil {
                return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: "A1"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: "A2"))],"remove":[],"has_more":false,"revision":"r2","total":1}"#.utf8)
        }

        let model = LarkAgentFeedModel(sync: sync)
        let watch = Task { await model.watch(hub.client, prefs: prefs) }
        defer {
            let cont = releasePrefs
            releasePrefs = nil
            cont?.resume()
            watch.cancel()
        }
        try await wait { model.sessions.first?.title == "A1" && prefsStarted }

        // While initial GET /agents/prefs is still blocked, a named session event still lands immediately.
        sync.received(["example:a"])
        try await wait { model.sessions.first?.title == "A2" }

        let cont = releasePrefs
        releasePrefs = nil
        cont?.resume()
        try await wait { prefs.prefs.pins == ["example:a"] }
    }

    @Test func feedModelSlowSubsequentPrefsEventDoesNotBlockSessionUpdates() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let suiteName = "persona.test.lark.feed.slowprefs2.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defaults.removePersistentDomain(forName: suiteName)
        defer { defaults.removePersistentDomain(forName: suiteName) }
        let prefs = PersonalAgentPrefsStore(defaults: defaults)

        var prefsCalls = 0
        var releaseSecondPrefs: CheckedContinuation<Void, Never>?
        var secondPrefsStarted = false
        hub.onAsync("GET", "/api/v1/agents/prefs") { _ in
            prefsCalls += 1
            if prefsCalls == 2 {
                secondPrefsStarted = true
                await withCheckedContinuation { cont in releaseSecondPrefs = cont }
                return Data(#"{"pins":["example:a"],"view":{},"sections":[],"assign":{}}"#.utf8)
            }
            return Data(#"{"pins":[],"view":{},"sections":[],"assign":{}}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] == nil {
                return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: "A1"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: "A2"))],"remove":[],"has_more":false,"revision":"r2","total":1}"#.utf8)
        }

        let model = LarkAgentFeedModel(sync: sync)
        let watch = Task { await model.watch(hub.client, prefs: prefs) }
        defer {
            let cont = releaseSecondPrefs
            releaseSecondPrefs = nil
            cont?.resume()
            watch.cancel()
        }
        try await wait { model.sessions.first?.title == "A1" && prefsCalls == 1 }

        // Subsequent agents.prefs event starts a slow GET /agents/prefs, but named session updates still land immediately.
        sync.receivedPrefs()
        try await wait { secondPrefsStarted }

        sync.received(["example:a"])
        try await wait { model.sessions.first?.title == "A2" }

        let cont = releaseSecondPrefs
        releaseSecondPrefs = nil
        cont?.resume()
        try await wait { prefs.prefs.pins == ["example:a"] }
    }

    @Test func feedModelOverlappingWatchExitDoesNotCancelNewerWatchPrefsLoad() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let suiteName = "persona.test.lark.feed.overlap.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defaults.removePersistentDomain(forName: suiteName)
        defer { defaults.removePersistentDomain(forName: suiteName) }
        let prefs = PersonalAgentPrefsStore(defaults: defaults)

        var sessionCalls = 0
        var releaseFirstSessions: CheckedContinuation<Void, Never>?
        var firstSessionsStarted = false
        var prefsCalls = 0
        var releaseSecondPrefs: CheckedContinuation<Void, Never>?
        var secondPrefsStarted = false

        hub.onAsync("GET", "/api/v1/agents/sessions") { _ in
            sessionCalls += 1
            if sessionCalls == 1 {
                firstSessionsStarted = true
                await withCheckedContinuation { cont in releaseFirstSessions = cont }
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("example:a", title: "A1"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/agents/prefs") { _ in
            prefsCalls += 1
            if prefsCalls == 2 {
                secondPrefsStarted = true
                await withCheckedContinuation { cont in releaseSecondPrefs = cont }
                return Data(#"{"pins":["example:a"],"view":{},"sections":[],"assign":{}}"#.utf8)
            }
            return Data(#"{"pins":[],"view":{},"sections":[],"assign":{}}"#.utf8)
        }

        let model = LarkAgentFeedModel(sync: sync)
        let oldWatch = Task { await model.watch(hub.client, prefs: prefs) }
        try await wait { firstSessionsStarted }

        // Cancel oldWatch while its initial sessions fetch is suspended, then start newWatch before oldWatch exits.
        oldWatch.cancel()
        let newWatch = Task { await model.watch(hub.client, prefs: prefs) }
        defer {
            let c1 = releaseFirstSessions
            releaseFirstSessions = nil
            c1?.resume()
            let c2 = releaseSecondPrefs
            releaseSecondPrefs = nil
            c2?.resume()
            oldWatch.cancel()
            newWatch.cancel()
        }
        try await wait { secondPrefsStarted }

        // Let oldWatch finish exiting; its cleanup must NOT cancel newWatch's in-flight prefs load.
        let c1 = releaseFirstSessions
        releaseFirstSessions = nil
        c1?.resume()
        await oldWatch.value

        let c2 = releaseSecondPrefs
        releaseSecondPrefs = nil
        c2?.resume()
        try await wait { prefs.prefs.pins == ["example:a"] }
    }

    private func wait(_ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: .seconds(3))
        while !condition(), ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(10)) }
        #expect(condition())
    }

    private func coding(_ id: String, _ h: Double?, state: String = "idle", pending: Int = 0, host: String = "orca",
                        title: String? = nil, lastText: String? = nil, archived: Bool = false,
                        assistant: Bool = false, subagent: Bool = false, foldedUnder: String? = nil,
                        hiddenByDirectory: Bool = false) -> Session {
        let updated = h.map { ISO8601DateFormatter().string(from: at($0)) }
        let status = state == "needs_you" ? "blocked" : state == "unread" ? "done" : state
        var fields = #""machine_id":"m1","session_id":"\#(id)","title":"\#(title ?? id)","cwd":"/work/\#(id)","status":"\#(status)","state":"\#(state)","pending_interactions":\#(pending),"host":"\#(host)""#
        if let updated { fields += #","updated_at":"\#(updated)""# }
        if let lastText { fields += #","last_text":"\#(lastText)""# }
        if archived { fields += #","archived":true"# }
        if assistant { fields += #","assistant":true"# }
        if subagent { fields += #","is_subagent":true"# }
        if let foldedUnder { fields += #","folded_under":"\#(foldedUnder)""# }
        if hiddenByDirectory { fields += #","hidden_by_directory":true"# }
        return try! JSON.decoder.decode(Session.self, from: Data("{\(fields)}".utf8))
    }

    @Test func eligibleCodingExcludesArchivedAssistantAndSubagents() {
        let active = coding("s1", 7)
        let archived = coding("s2", 9, archived: true)
        let assistant = coding("s3", 10, assistant: true)
        let subagent = coding("s4", 11, subagent: true)
        let folded = coding("s5", 12, foldedUnder: "s1")
        let hidden = coding("s6", 13, hiddenByDirectory: true)
        #expect(LarkAgentFeed.eligibleCoding([active, archived, assistant, subagent, folded, hidden]).map(\.sessionID) == ["s1"])
    }

    @Test func codingAgentsInterleaveRespectPagingSearchFilterAndPins() {
        let loaded = [chat("c9", 9, unread: 1), chat("c5", 5)]
        let personal = [agent("a8", 8)]
        let sOrca = coding("s7", 7, state: "needs_you", pending: 2, host: "orca", title: "Router refactor", lastText: "Ready to review")
        let sHerdr = coding("s2", 2, state: "unread", host: "herdr", title: "Parser fix")
        let sArchived = coding("s10", 10, archived: true)

        let paged = LarkAgentFeed.rows(chats: loaded, loaded: loaded, more: true, agents: personal,
                                       coding: [sOrca, sHerdr, sArchived], query: "", scope: .all, unreadOnly: false)
        #expect(ids(paged) == ["c9", "agent:a8", "coding:m1/s7", "c5"])

        let codingOnly = LarkAgentFeed.rows(chats: loaded, loaded: loaded, more: true, agents: personal,
                                            coding: [sOrca, sHerdr, sArchived], query: "", scope: .coding, unreadOnly: false)
        #expect(ids(codingOnly) == ["coding:m1/s7", "coding:m1/s2"])

        let searched = LarkAgentFeed.rows(chats: [], loaded: loaded, more: true, agents: personal,
                                          coding: [sOrca, sHerdr], query: "herdr", scope: .all, unreadOnly: false)
        #expect(ids(searched) == ["coding:m1/s2"])

        // `chats` is the caller's already-filtered unread Feishu list (`LarkConversationsModel.listed`), while `loaded`
        // keeps the loaded pages; `unreadOnly` filters personal and coding Agents (excluding muted coding Agents).
        let unreadChats = loaded.filter { $0.badge > 0 }
        let unreadUnmuted = LarkAgentFeed.rows(chats: unreadChats, loaded: loaded, more: false, agents: [],
                                               coding: [sOrca, sHerdr], mutedCoding: [sHerdr.key],
                                               query: "", scope: .all, unreadOnly: true)
        #expect(ids(unreadUnmuted) == ["c9", "coding:m1/s7"])

        let shelf = LarkAgentFeed.shelf(chats: [chat("p4", 4)], agents: personal, pins: ["a8"],
                                        coding: [sOrca, sHerdr], codingPins: [sOrca.key], scope: .all)
        #expect(ids(shelf) == ["agent:a8", "coding:m1/s7", "p4"])
        #expect(shelf[1].unread == 2)
    }

    @Test func codingAgentsPreferenceDefaultsToOff() {
        let key = MessagesPreference.codingAgentsKey
        let previous = UserDefaults.standard.object(forKey: key)
        defer {
            if let previous { UserDefaults.standard.set(previous, forKey: key) }
            else { UserDefaults.standard.removeObject(forKey: key) }
        }
        UserDefaults.standard.removeObject(forKey: key)
        #expect(UserDefaults.standard.bool(forKey: key) == false)
    }
}
