import Foundation
import Testing
@testable import Persona

@MainActor struct PersonalAgentEntryTests {
    private let sessions = #"{"sessions":[{"id":"bridge:a","source":"bridge","sessionKey":"a","provider":"muse","title":"Example conversation","canSend":true,"unreadCount":0,"rankTimeMs":1800000000000}]}"#

    private func sources(_ hub: FakeHub, setup: String? = nil, enabled: Bool = true, accounts: Bool = true) {
        let state = setup.map { #", "setup":"\#($0)""# } ?? ""
        let rows = accounts ? #"[{"accountId":"example","provider":"muse"}]"# : "[]"
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":\#(enabled)\#(state),"accounts":\#(rows)}]}"#)
    }

    @Test func unknownAvailabilityStaysHiddenUntilBothReadsFinish() async {
        let hub = FakeHub(), entry = PersonalAgentEntryModel()
        let api = hub.client
        sources(hub)
        hub.on("GET", "/api/v1/agents/sessions") { request in
            #expect(!entry.isAvailable(for: api))
            #expect(request.query["summary"] == "1")
            return Data(sessions.utf8)
        }
        #expect(!entry.isAvailable(for: api))
        #expect(!entry.isAvailable(for: nil))
        await entry.refresh(api)
        #expect(entry.isAvailable(for: api))
    }

    @Test(arguments: ["missing", "disabled", "no_accounts"])
    func incompleteSetupHidesEvenStaleSessions(_ setup: String) async {
        let hub = FakeHub(), entry = PersonalAgentEntryModel()
        sources(hub, setup: setup)
        hub.on("GET", "/api/v1/agents/sessions", json: sessions)
        await entry.refresh(hub.client)
        #expect(!entry.isAvailable(for: hub.client))
        #expect(hub.sent("GET", "/api/v1/agents/sessions").isEmpty)
    }

    @Test func noAccountOrDisabledSourceHidesTheEntry() async {
        let hub = FakeHub(), entry = PersonalAgentEntryModel()
        hub.on("GET", "/api/v1/agents/sessions", json: sessions)
        sources(hub, accounts: false)
        await entry.refresh(hub.client)
        #expect(!entry.isAvailable(for: hub.client))
        sources(hub, enabled: false)
        await entry.refresh(hub.client)
        #expect(!entry.isAvailable(for: hub.client))
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[]}"#)
        await entry.refresh(hub.client)
        #expect(!entry.isAvailable(for: hub.client))
    }

    @Test func emptySessionsHideAndLaterSessionsShowWithoutRecreatingTheModel() async {
        let hub = FakeHub(), entry = PersonalAgentEntryModel()
        sources(hub)
        hub.on("GET", "/api/v1/agents/sessions", json: #"{"sessions":[],"has_more":false,"total":0,"revision":"1"}"#)
        await entry.refresh(hub.client)
        #expect(!entry.isAvailable(for: hub.client))
        hub.on("GET", "/api/v1/agents/sessions", json: sessions)
        await entry.refresh(hub.client)
        #expect(entry.isAvailable(for: hub.client))
        hub.on("GET", "/api/v1/agents/sessions", json: #"{"sessions":[]}"#)
        await entry.refresh(hub.client)
        #expect(!entry.isAvailable(for: hub.client))
    }

    @Test func unavailableSiblingSourceDoesNotHideAConfiguredSource() async {
        let hub = FakeHub(), entry = PersonalAgentEntryModel()
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"old","enabled":true,"setup":"missing","accounts":[]},{"source":"bridge","enabled":true,"accounts":[{"accountId":"example","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/sessions", json: sessions)
        await entry.refresh(hub.client)
        #expect(entry.isAvailable(for: hub.client))
    }

    @Test func errorsAndChangingHubHidePreviouslyAvailableEntry() async {
        let hub = FakeHub(), entry = PersonalAgentEntryModel()
        sources(hub)
        hub.on("GET", "/api/v1/agents/sessions", json: sessions)
        await entry.refresh(hub.client)
        #expect(entry.isAvailable(for: hub.client))
        var other = hub.client
        other.group = "other"
        #expect(!entry.isAvailable(for: other))
        other = hub.client
        other.config.token = "changed"
        #expect(!entry.isAvailable(for: other))
        hub.on("GET", "/api/v1/agents/sessions") { _ in throw APIError(status: 502, message: "Unavailable") }
        await entry.refresh(hub.client)
        #expect(!entry.isAvailable(for: hub.client))
    }

    @Test func hubEventsRefreshHiddenEntryAndHideItAfterLastSessionLeaves() async throws {
        let hub = FakeHub(), entry = PersonalAgentEntryModel()
        sources(hub)
        hub.on("GET", "/api/v1/agents/sessions", json: #"{"sessions":[]}"#)
        let watch = Task { await entry.watch(hub.client) }
        defer { watch.cancel() }
        try await wait { !hub.sent("GET", "/api/v1/agents/sessions").isEmpty }
        #expect(!entry.isAvailable(for: hub.client))
        hub.on("GET", "/api/v1/agents/sessions", json: sessions)
        PersonalAgentSync.shared.received([])
        try await wait { entry.isAvailable(for: hub.client) }
        hub.on("GET", "/api/v1/agents/sessions", json: #"{"sessions":[]}"#)
        PersonalAgentSync.shared.received(["bridge:a"])
        try await wait { !entry.isAvailable(for: hub.client) }
    }

    private final class TestClock: @unchecked Sendable {
        var now: ContinuousClock.Instant = .now
        func advance(by duration: Duration) { now = now.advanced(by: duration) }
    }

    private func row(_ id: String, source: String = "bridge", rank: Int64 = 1_800_000_000_000) -> String {
        let key = id.split(separator: ":", maxSplits: 1).last.map(String.init) ?? id
        return #"{"id":"\#(id)","source":"\#(source)","sessionKey":"\#(key)","provider":"muse","title":"\#(id)","canSend":true,"unreadCount":0,"rankTimeMs":\#(rank)}"#
    }

    @Test func namedEventsUseSinceDeltaAndSkipSourcesWithinOneMinute() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let clock = TestClock()
        let entry = PersonalAgentEntryModel(sync: sync, clock: { clock.now })
        sources(hub)

        var rev = 1
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] == nil {
                return Data(#"{"sessions":[\#(self.row("bridge:a"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            rev += 1
            return Data(#"{"sessions":[\#(self.row("bridge:a", rank: 1_800_000_000_000 + Int64(rev)))],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let watch = Task { await entry.watch(hub.client) }
        defer { watch.cancel() }
        try await wait { entry.count(for: hub.client) == 1 }
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)

        // 5 consecutive named-session events within 1 minute: 0 extra GET /agents, 5 incremental `since` deltas.
        for i in 1...5 {
            clock.advance(by: .seconds(5))
            sync.received(["bridge:a"])
            try await wait { hub.sent("GET", "/api/v1/agents/sessions").count == 1 + i }
        }
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        let sessionRequests = hub.sent("GET", "/api/v1/agents/sessions")
        #expect(sessionRequests.first?.query["since"] == nil)
        #expect(sessionRequests.dropFirst().map { $0.query["since"] } == ["r1", "r2", "r3", "r4", "r5"])
        #expect(entry.isAvailable(for: hub.client))
        #expect(entry.count(for: hub.client) == 1)
    }

    @Test func namedEventForUnknownNewSessionUpdatesHeadingCountAndAvailability() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let clock = TestClock()
        let entry = PersonalAgentEntryModel(sync: sync, clock: { clock.now })
        sources(hub)

        // Start empty on a paging hub (entry hidden).
        var deltaBody = #"{"sessions":[],"remove":[],"has_more":false,"revision":"r1","total":0}"#
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] == nil {
                return Data(#"{"sessions":[],"remove":[],"has_more":false,"revision":"r1","total":0}"#.utf8)
            }
            return Data(deltaBody.utf8)
        }

        let watch = Task { await entry.watch(hub.client) }
        defer { watch.cancel() }
        try await wait { !hub.sent("GET", "/api/v1/agents/sessions").isEmpty }
        #expect(!entry.isAvailable(for: hub.client))
        #expect(entry.count(for: hub.client) == nil)

        // Unknown session bridge:new appears via named event -> heading appears with count 1, no GET /agents.
        clock.advance(by: .seconds(5))
        deltaBody = #"{"sessions":[\#(row("bridge:new"))],"remove":[],"has_more":false,"revision":"r2","total":1}"#
        sync.received(["bridge:new"])
        try await wait { entry.count(for: hub.client) == 1 }
        #expect(entry.isAvailable(for: hub.client))
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)

        // Second unknown session bridge:second appears via named event -> count becomes 2.
        clock.advance(by: .seconds(5))
        deltaBody = #"{"sessions":[\#(row("bridge:second"))],"remove":[],"has_more":false,"revision":"r3","total":2}"#
        sync.received(["bridge:second"])
        try await wait { entry.count(for: hub.client) == 2 }
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)

        // Session from an unconfigured source does not inflate the configured heading count.
        clock.advance(by: .seconds(5))
        deltaBody = #"{"sessions":[\#(row("disabled:x", source: "disabled"))],"remove":[],"has_more":false,"revision":"r4","total":3}"#
        sync.received(["disabled:x"])
        try await wait { hub.sent("GET", "/api/v1/agents/sessions").count == 4 }
        #expect(entry.count(for: hub.client) == 2)

        // Removing both configured sessions hides the entry.
        clock.advance(by: .seconds(5))
        deltaBody = #"{"sessions":[],"remove":["bridge:new","bridge:second"],"has_more":false,"revision":"r5","total":1}"#
        sync.received(["bridge:new", "bridge:second"])
        try await wait { !entry.isAvailable(for: hub.client) }
        #expect(entry.count(for: hub.client) == nil)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
    }

    @Test func namedEventOnMultiPageListPreservesTotalAndFallsBackWhenPageOneEmpties() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let clock = TestClock()
        let entry = PersonalAgentEntryModel(sync: sync, clock: { clock.now })
        sources(hub)

        var baseBody = #"{"sessions":[\#(row("bridge:1")),\#(row("bridge:2"))],"remove":[],"has_more":true,"next_cursor":"c1","revision":"r1","total":60}"#
        var deltaBody = ""
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] == nil { return Data(baseBody.utf8) }
            return Data(deltaBody.utf8)
        }

        let watch = Task { await entry.watch(hub.client) }
        defer { watch.cancel() }
        try await wait { entry.count(for: hub.client) == 60 }

        // Unknown new session added on a multi-page list: delta has_more=false means no more delta pages, NOT <= 50 rows.
        clock.advance(by: .seconds(5))
        deltaBody = #"{"sessions":[\#(row("bridge:61"))],"remove":[],"has_more":false,"revision":"r2","total":61}"#
        sync.received(["bridge:61"])
        try await wait { entry.count(for: hub.client) == 61 }
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)

        // Adding a session from an unconfigured source must not inflate the configured multi-page count.
        clock.advance(by: .seconds(5))
        deltaBody = #"{"sessions":[\#(row("disabled:x", source: "disabled"))],"remove":[],"has_more":false,"revision":"r3","total":62}"#
        sync.received(["disabled:x"])
        try await wait { hub.sent("GET", "/api/v1/agents/sessions").count == 3 }
        #expect(entry.count(for: hub.client) == 61)

        // All known page-1 sessions removed while total > 0: falls back to a fresh base page read instead of falsely hiding.
        clock.advance(by: .seconds(5))
        baseBody = #"{"sessions":[\#(row("bridge:remaining"))],"remove":[],"has_more":false,"revision":"r4","total":1}"#
        deltaBody = #"{"sessions":[],"remove":["bridge:1","bridge:2","bridge:61","disabled:x"],"has_more":false,"revision":"r4","total":1}"#
        sync.received(["bridge:1", "bridge:2", "bridge:61"])
        try await wait { entry.count(for: hub.client) == 1 }
        #expect(entry.isAvailable(for: hub.client))
        #expect(hub.sent("GET", "/api/v1/agents/sessions").last?.query["since"] == nil)
    }

    @Test func namedEventReReadsSourcesAfterOneMinuteAndRecoversFrom409() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let clock = TestClock()
        let entry = PersonalAgentEntryModel(sync: sync, clock: { clock.now })
        sources(hub)

        var expireNextDelta = false
        var baseRev = "r1"
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] != nil {
                if expireNextDelta {
                    expireNextDelta = false
                    throw APIError(status: 409, message: "revision_expired")
                }
                return Data(#"{"sessions":[\#(self.row("bridge:a"))],"remove":[],"has_more":false,"revision":"r2","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.row("bridge:a")),\#(self.row("bridge:b"))],"remove":[],"has_more":false,"revision":"\#(baseRev)","total":2}"#.utf8)
        }

        let watch = Task { await entry.watch(hub.client) }
        defer { watch.cancel() }
        try await wait { entry.count(for: hub.client) == 2 }
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)

        // 409 on delta falls back to base page read without re-reading GET /agents within 60s.
        clock.advance(by: .seconds(10))
        expireNextDelta = true
        baseRev = "r10"
        sync.received(["bridge:a"])
        try await wait { hub.sent("GET", "/api/v1/agents/sessions").count == 3 }
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(entry.count(for: hub.client) == 2)

        // At >= 60s since initial sources read, named event re-reads GET /agents alongside delta.
        clock.advance(by: .seconds(50))
        sync.received(["bridge:a"])
        try await wait { hub.sent("GET", "/api/v1/agents").count == 2 }
        #expect(hub.sent("GET", "/api/v1/agents/sessions").last?.query["since"] == "r10")

        // Empty event (reconnect / list change) within 60s still does full GET /agents + base page read.
        clock.advance(by: .seconds(5))
        sync.received([])
        try await wait { hub.sent("GET", "/api/v1/agents").count == 3 }
        #expect(hub.sent("GET", "/api/v1/agents/sessions").last?.query["since"] == nil)
    }

    private func botRow(
        _ id: String,
        source: String,
        machineID: String = "studio",
        sessionID: String? = "s-home",
        rank: Int64 = 1_800_000_000_000
    ) -> String {
        let sessionField = sessionID.map { #","sessionId":"\#($0)""# } ?? ""
        return #"{"id":"\#(id)","source":"\#(source)","sessionKey":"endpoint","provider":"bot","title":"Research bot","canSend":true,"unreadCount":0,"rankTimeMs":\#(rank),"bot":{"machineId":"\#(machineID)"\#(sessionField),"status":"idle","needsYou":0}}"#
    }

    @Test func botChatsStayEmptyUntilLoadedAndTrackDeltaAdditionsRemovalsAndHomeChanges() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let clock = TestClock()
        let entry = PersonalAgentEntryModel(sync: sync, clock: { clock.now })
        let api: APIClient = {
            var client = hub.client
            client.group = "work"
            return client
        }()

        hub.on("GET", "/api/v1/agents", json: """
        {"sources":[
          {"source":"bot_orca-1","enabled":true,"providers":[{"provider":"bot"}],"accounts":[{"accountId":"orca-1","provider":"bot"}]},
          {"source":"bot_orca-2","enabled":true,"providers":[{"provider":"bot"}],"accounts":[{"accountId":"orca-2","provider":"bot"}]},
          {"source":"bot_disabled","enabled":false,"providers":[{"provider":"bot"}],"accounts":[{"accountId":"d","provider":"bot"}]}
        ]}
        """)

        var deltaBody = ""
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] == nil {
                // Before the sessions read returns, botChats must still be empty so nothing flickers.
                #expect(entry.botChats(for: api).isEmpty)
                let body = """
                {"sessions":[
                  \(self.botRow("bot_orca-1:endpoint", source: "bot_orca-1", machineID: "studio", sessionID: "home-1")),
                  \(self.botRow("bot_orca-2:endpoint", source: "bot_orca-2", machineID: "studio", sessionID: nil)),
                  \(self.botRow("bot_disabled:endpoint", source: "bot_disabled", machineID: "studio", sessionID: "home-disabled"))
                ],"remove":[],"has_more":false,"revision":"r1","total":3}
                """
                return Data(body.utf8)
            }
            return Data(deltaBody.utf8)
        }

        let watch = Task { await entry.watch(api) }
        defer { watch.cancel() }
        let home1 = SessionKey(group: "work", machineID: "studio", sessionID: "home-1")
        try await wait { entry.botChats(for: api) == [home1] }
        #expect(entry.isAvailable(for: api))
        #expect(entry.botChats(for: hub.client).isEmpty, "another hub group reads empty")
        #expect(entry.botChats(for: nil).isEmpty)
        // Single-page list makes no extra provider=bot fetch.
        #expect(hub.sent("GET", "/api/v1/agents/sessions").allSatisfy { $0.query["provider"] == nil })

        // Bot 1 rotates to a new Home Chat and Bot 2 opens its first Home Chat via incremental delta.
        clock.advance(by: .seconds(5))
        let home1Next = SessionKey(group: "work", machineID: "studio", sessionID: "home-1b")
        let home2 = SessionKey(group: "work", machineID: "studio", sessionID: "home-2")
        deltaBody = """
        {"sessions":[
          \(botRow("bot_orca-1:endpoint", source: "bot_orca-1", machineID: "studio", sessionID: "home-1b")),
          \(botRow("bot_orca-2:endpoint", source: "bot_orca-2", machineID: "studio", sessionID: "home-2"))
        ],"remove":[],"has_more":false,"revision":"r2","total":3}
        """
        sync.received(["bot_orca-1:endpoint", "bot_orca-2:endpoint"])
        try await wait { entry.botChats(for: api) == [home1Next, home2] }

        // User removes Bot 1 from Bots: its Home Chat immediately leaves botChats so it reappears in Agents.
        clock.advance(by: .seconds(5))
        deltaBody = #"{"sessions":[],"remove":["bot_orca-1:endpoint"],"has_more":false,"revision":"r3","total":2}"#
        sync.received(["bot_orca-1:endpoint"])
        try await wait { entry.botChats(for: api) == [home2] }

        // Error clears botChats along with availability so nothing becomes unreachable.
        hub.on("GET", "/api/v1/agents/sessions") { _ in throw APIError(status: 502, message: "Unavailable") }
        await entry.refresh(api)
        #expect(!entry.isAvailable(for: api))
        #expect(entry.botChats(for: api).isEmpty)
    }

    @Test func multiPageListWithBotSourceFetchesProviderBotPagesWhileNonBotSkipsThem() async throws {
        let hub = FakeHub()
        let entry = PersonalAgentEntryModel()
        hub.on("GET", "/api/v1/agents", json: """
        {"sources":[
          {"source":"bridge","enabled":true,"accounts":[{"accountId":"example","provider":"muse"}]},
          {"source":"bot_orca-1","enabled":true,"providers":[{"provider":"bot"}],"accounts":[{"accountId":"orca-1","provider":"bot"}]}
        ]}
        """)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["provider"] == "bot" {
                let body = """
                {"sessions":[\(self.botRow("bot_orca-1:endpoint", source: "bot_orca-1", machineID: "studio", sessionID: "home-p2"))],
                 "has_more":false,"revision":"r1","total":1}
                """
                return Data(body.utf8)
            }
            let body = #"{"sessions":[\#(self.row("bridge:1"))],"has_more":true,"next_cursor":"c1","revision":"r1","total":60}"#
            return Data(body.utf8)
        }

        await entry.refresh(hub.client)
        #expect(entry.isAvailable(for: hub.client))
        #expect(entry.botChats(for: hub.client) == [SessionKey(machineID: "studio", sessionID: "home-p2")])
        #expect(hub.sent("GET", "/api/v1/agents/sessions").filter { $0.query["provider"] == "bot" }.count == 1)

        // Without any configured bot source, a multi-page list sends zero provider=bot requests.
        let nonBotHub = FakeHub()
        let nonBotEntry = PersonalAgentEntryModel()
        sources(nonBotHub)
        nonBotHub.on("GET", "/api/v1/agents/sessions",
                     json: #"{"sessions":[\#(row("bridge:1"))],"has_more":true,"next_cursor":"c1","revision":"r1","total":60}"#)
        await nonBotEntry.refresh(nonBotHub.client)
        #expect(nonBotEntry.isAvailable(for: nonBotHub.client))
        #expect(nonBotEntry.botChats(for: nonBotHub.client).isEmpty)
        #expect(nonBotHub.sent("GET", "/api/v1/agents/sessions").filter { $0.query["provider"] == "bot" }.isEmpty)
    }

    @Test func prefsOnlyEventDoesNotTriggerSourcesOrSessionReadsAndCoalescedStillUpdates() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let clock = TestClock()
        let entry = PersonalAgentEntryModel(sync: sync, clock: { clock.now })
        sources(hub)

        var deltaBody = #"{"sessions":[\#(row("bridge:a")),\#(row("bridge:b"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["since"] == nil {
                return Data(#"{"sessions":[\#(self.row("bridge:a"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(deltaBody.utf8)
        }

        await entry.refresh(hub.client)
        #expect(entry.count(for: hub.client) == 1)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == 1)

        // Pure agents.prefs event (even after 60s) must trigger zero /agents and zero /agents/sessions reads.
        clock.advance(by: .seconds(65))
        await entry.apply(.prefs, api: hub.client)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == 1)

        // Burst-coalesced prefs + named session event still applies the incremental delta (and refreshes stale sources).
        await entry.apply(PersonalAgentChange.prefs.merged(.from(["bridge:b"])), api: hub.client)
        #expect(entry.count(for: hub.client) == 2)
        #expect(hub.sent("GET", "/api/v1/agents").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents/sessions").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents/sessions").last?.query["since"] == "r1")
    }

    private func wait(_ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: .seconds(3))
        while !condition(), ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(10)) }
        #expect(condition())
    }
}
