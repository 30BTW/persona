import Foundation
import Testing
@testable import Persona

@MainActor struct PersonalAgentSyncTests {
    private final class TestClock: @unchecked Sendable {
        var now: ContinuousClock.Instant = .now
        func advance(by duration: Duration) { now = now.advanced(by: duration) }
    }

    private func sessionJSON(_ id: String, title: String = "Bot", rank: Int64 = 1_800_000_000_000, unread: Int = 0) -> String {
        let key = id.split(separator: ":", maxSplits: 1).last.map(String.init) ?? id
        let src = id.split(separator: ":", maxSplits: 1).first.map(String.init) ?? "bridge"
        return #"{"id":"\#(id)","source":"\#(src)","sessionKey":"\#(key)","provider":"muse","title":"\#(title)","canSend":true,"unreadCount":\#(unread),"rankTimeMs":\#(rank)}"#
    }

    private func isolatedPrefsStore() -> (store: PersonalAgentPrefsStore, cleanup: () -> Void) {
        let name = "persona.test.agent.sync.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return (PersonalAgentPrefsStore(defaults: defaults), { defaults.removePersistentDomain(forName: name) })
    }

    // MARK: - PersonalAgentSync

    @Test func syncPreservesNamedSessionIDsAndEmptyListDistinction() async {
        let sync = PersonalAgentSync()
        var iterator = sync.changes().makeAsyncIterator()

        sync.received(["bridge:a"])
        let first = await iterator.next()
        #expect(first == PersonalAgentChange(sessionIDs: ["bridge:a"], everything: false))

        sync.received([])
        let second = await iterator.next()
        #expect(second == PersonalAgentChange.all)
        #expect(second?.everything == true)
        #expect(second?.sessionIDs.isEmpty == true)
    }

    @Test func syncCoalescesNamedBurstsAndNeverDowngradesEverything() async {
        let sync = PersonalAgentSync()
        var iterator = sync.changes().makeAsyncIterator()

        // Burst of named events folds session IDs together without flipping to full reload.
        sync.received(["bridge:a"])
        sync.received(["bridge:b", "bridge:a"])
        let mergedNamed = await iterator.next()
        #expect(mergedNamed == PersonalAgentChange(sessionIDs: ["bridge:a", "bridge:b"], everything: false))

        // Full reload followed by named event while consumer is busy preserves both `everything` and named IDs.
        sync.received([])
        sync.received(["bridge:a"])
        let fullThenNamed = await iterator.next()
        #expect(fullThenNamed == PersonalAgentChange(sessionIDs: ["bridge:a"], everything: true))

        // Named event followed by full reload while consumer is busy preserves both named IDs and `everything`.
        sync.received(["bridge:a"])
        sync.received([])
        let namedThenFull = await iterator.next()
        #expect(namedThenFull == PersonalAgentChange(sessionIDs: ["bridge:a"], everything: true))
    }

    @Test func syncSingleSessionListenerWakesOnlyForMatchingIDOrEmptyList() async {
        let sync = PersonalAgentSync()
        var aIter = sync.changes(of: "bridge:a").makeAsyncIterator()
        var bIter = sync.changes(of: "bridge:b").makeAsyncIterator()

        sync.received(["bridge:a"])
        #expect(await aIter.next() != nil)

        // Empty list wakes every single-session listener (including b, which missed bridge:a).
        sync.received([])
        #expect(await aIter.next() != nil)
        #expect(await bIter.next() != nil)
    }

    @Test func syncPreservesPrefsChangedDistinctFromNamedAndNeverWakesSingleSessionListeners() async throws {
        let sync = PersonalAgentSync()
        var listIter = sync.changes().makeAsyncIterator()
        var sessionWakes = 0
        var literalPrefsIDWakes = 0

        let watchA = Task {
            for await _ in sync.changes(of: "bridge:a") { sessionWakes += 1 }
        }
        let watchLiteral = Task {
            for await _ in sync.changes(of: "agents.prefs") { literalPrefsIDWakes += 1 }
        }
        defer {
            watchA.cancel()
            watchLiteral.cancel()
        }
        await Task.yield()

        sync.receivedPrefs()
        let change = await listIter.next()
        #expect(change == PersonalAgentChange.prefs)
        #expect(change?.prefsChanged == true)
        #expect(change?.everything == false)
        #expect(change?.sessionIDs.isEmpty == true)

        try await Task.sleep(for: .milliseconds(25))
        #expect(sessionWakes == 0)
        #expect(literalPrefsIDWakes == 0)

        // Matching named event still wakes bridge:a (proving the listener was active above).
        sync.received(["bridge:a"])
        try await wait { sessionWakes == 1 }
        #expect(literalPrefsIDWakes == 0)
    }

    @Test func syncCoalescesPrefsWithNamedAndFullEventsInBothOrders() async {
        let sync = PersonalAgentSync()
        var iterator = sync.changes().makeAsyncIterator()

        sync.receivedPrefs()
        sync.received(["bridge:a"])
        #expect(await iterator.next() == PersonalAgentChange(sessionIDs: ["bridge:a"], everything: false, prefsChanged: true))

        sync.received(["bridge:b"])
        sync.receivedPrefs()
        #expect(await iterator.next() == PersonalAgentChange(sessionIDs: ["bridge:b"], everything: false, prefsChanged: true))

        sync.receivedPrefs()
        sync.received([])
        #expect(await iterator.next() == PersonalAgentChange(sessionIDs: [], everything: true, prefsChanged: true))

        sync.received([])
        sync.receivedPrefs()
        #expect(await iterator.next() == PersonalAgentChange(sessionIDs: [], everything: true, prefsChanged: true))
    }

    // MARK: - Bots page (PersonalAgentListModel)

    @Test func botsListNamedEventsSkipSourcesPrefsAndHiddenAndUseSinceRevision() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var rev = 1
        var title = "Alpha"
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            let row = self.sessionJSON("bridge:a", title: title, rank: 1_800_000_000_000 + Int64(rev))
            return Data(#"{"sessions":[\#(row)],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)

        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
        #expect(list.page?.rows.map(\.title) == ["Alpha"])

        // Five consecutive named-session events within 1 minute: rows only via `since`, never /agents, /prefs, or /hidden.
        for i in 1...5 {
            clock.advance(by: .seconds(5))
            rev += 1
            title = "Alpha \(i)"
            await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
            try await wait { list.page?.rows.first?.title == "Alpha \(i)" }
        }

        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
        let rowRequests = hub.sent("GET", "/api/v1/agents/sessions").filter { $0.query["counts"] == nil }
        #expect(rowRequests.count == 6)
        #expect(rowRequests.first?.query["since"] == nil)
        #expect(rowRequests.dropFirst().map { $0.query["since"] } == ["r1", "r2", "r3", "r4", "r5"])
    }

    @Test func botsListNamedEventRefreshesSourcesAfterOneMinuteWithoutPrefsOrHidden() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var rev = 1
        var sourceError: String? = nil
        hub.on("GET", "/api/v1/agents") { _ in
            let err = sourceError.map { #","error":"\#($0)""# } ?? ""
            return Data(#"{"sources":[{"source":"bridge","enabled":true\#(err),"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            let row = self.sessionJSON("bridge:a", title: "Alpha \(rev)")
            return Data(#"{"sessions":[\#(row)],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)

        // At 59s: still fresh, no GET /agents.
        clock.advance(by: .seconds(59))
        rev = 2
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 2" }
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)

        // At 60s: sources become stale, re-read GET /agents with rows (still no prefs/hidden).
        clock.advance(by: .seconds(1))
        rev = 3
        sourceError = "Bridge restarting"
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 3" }
        #expect(hub.sent("GET", "/api/v1/agents").count == 2)
        #expect(list.sources.first?.error == "Bridge restarting")
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)

        // Next event 10s later: window reset by the successful read, so GET /agents is skipped again.
        clock.advance(by: .seconds(10))
        rev = 4
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 4" }
        #expect(hub.sent("GET", "/api/v1/agents").count == 2)
    }

    @Test func botsListFailedSourcesReadRetriesOnNextNamedEvent() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var failSources = true
        var rev = 1
        hub.on("GET", "/api/v1/agents") { _ in
            if failSources { throw APIError(status: 502, message: "gateway down") }
            return Data(#"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Alpha \(rev)"))],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(list.sources.isEmpty)

        // Initial GET /agents failed, so freshness clock was not armed; a named event 2s later retries GET /agents.
        clock.advance(by: .seconds(2))
        failSources = false
        rev = 2
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 2" }
        #expect(hub.sent("GET", "/api/v1/agents").count == 2)
        #expect(list.sources.count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
    }

    @Test func botsListEmptyEventAndPullToRefreshReadEverything() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var rev = 1
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Alpha \(rev)"))],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)

        // Empty session_ids (or reconnect) within 60s still reads everything.
        clock.advance(by: .seconds(5))
        rev = 2
        await list.handle(.all, api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 2" }
        #expect(hub.sent("GET", "/api/v1/agents").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 2)

        // Pull to refresh within 60s also reads everything and reloads rows from scratch (since == nil).
        clock.advance(by: .seconds(5))
        rev = 3
        await list.refresh(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(hub.sent("GET", "/api/v1/agents").count == 3)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 3)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 3)
        let rowRequests = hub.sent("GET", "/api/v1/agents/sessions").filter { $0.query["counts"] == nil }
        #expect(rowRequests.last?.query["since"] == nil)
        #expect(list.page?.rows.first?.title == "Alpha 3")
    }

    @Test func botsListEmptyPageReloadsRowsOnNamedEventWithoutReReadingSourcesPrefsOrHidden() async {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var sessionsJSON = "[]"
        var rev = "r1"
        var total = 0
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":\#(total),"machine":{},"project":{},"group":{},"state":{},"revision":"\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":\#(sessionsJSON),"remove":[],"has_more":false,"revision":"\#(rev)","total":\#(total)}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.rows.isEmpty == true)

        // A new session starts while the list is empty: reload rows only (no /agents, /prefs, /hidden).
        clock.advance(by: .seconds(5))
        sessionsJSON = "[\(sessionJSON("bridge:new", title: "New Bot"))]"
        rev = "r2"
        total = 1
        await list.handle(PersonalAgentChange.from(["bridge:new"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.rows.map(\.id) == ["bridge:new"])
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
    }

    @Test func botsListNamedEventAfterInitialRowsFailureRetriesRowsOnly() async {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var failRows = true
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if failRows { throw APIError(status: 502, message: "rows unavailable") }
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Recovered"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.loaded == false)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)

        // Metadata already loaded and sources are fresh: a named event retries rows only.
        clock.advance(by: .seconds(5))
        failRows = false
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.rows.map(\.title) == ["Recovered"])
        #expect(list.error == nil)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
    }

    @Test func botsListFullEventDuringInFlightInitialLoadTriggersFollowUpRefresh() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseFirstRead: CheckedContinuation<Void, Never>?
        var firstReadStarted = false
        var calls = 0
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.onAsync("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(max(calls, 1))"}"#.utf8)
            }
            calls += 1
            if calls == 1 {
                firstReadStarted = true
                await withCheckedContinuation { cont in releaseFirstRead = cont }
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Stale"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Fresh"))],"remove":[],"has_more":false,"revision":"r2","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { firstReadStarted }

        // Empty full event arrives while the first read is still blocked on the server's older snapshot.
        let fullEvent = Task { await list.handle(.all, api: hub.client, query: SessionListQuery(), prefs: prefs) }
        try await Task.sleep(for: .milliseconds(30))
        releaseFirstRead?.resume()
        await initial.value
        await fullEvent.value

        try await wait { list.page?.rows.first?.title == "Fresh" }
    }

    @Test func botsListSwitchHubDropsStaleHiddenAndSourcesResponses() async throws {
        let hubA = FakeHub(url: "https://hub-a.invalid")
        let hubB = FakeHub(url: "https://hub-b.invalid")
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHiddenA: CheckedContinuation<Void, Never>?
        var hiddenAStarted = false
        hubA.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridgeA","enabled":true,"accounts":[{"accountId":"a","provider":"muse"}]}]}"#)
        hubA.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hubA.on("GET", "/api/v1/agents/sessions", json: #"{"sessions":[],"remove":[],"has_more":false,"revision":"r1","total":0}"#)
        hubA.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenAStarted = true
            await withCheckedContinuation { cont in releaseHiddenA = cont }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridgeA:hidden", title: "Old Hub Hidden"))]}"#.utf8)
        }

        hubB.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridgeB","enabled":true,"accounts":[{"accountId":"b","provider":"muse"}]}]}"#)
        hubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hubB.on("GET", "/api/v1/agents/sessions", json: #"{"sessions":[],"remove":[],"has_more":false,"revision":"r1","total":0}"#)
        hubB.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)

        let list = PersonalAgentListModel(waitForHints: {})
        let loadA = Task { await list.load(hubA.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenAStarted }

        await list.load(hubB.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.sources.map(\.source) == ["bridgeB"])
        #expect(list.removed.isEmpty)

        // Late response from hub A must not clobber hub B's removed list.
        releaseHiddenA?.resume()
        await loadA.value
        #expect(list.sources.map(\.source) == ["bridgeB"])
        #expect(list.removed.isEmpty)
    }

    @Test func botsListHubSwitchDuringPullToRefreshDoesNotReconnectOldHub() async throws {
        let hubA = FakeHub(url: "https://hub-a.invalid")
        let hubB = FakeHub(url: "https://hub-b.invalid")
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseReloadA: CheckedContinuation<Void, Never>?
        var reloadAStarted = false
        hubA.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridgeA","enabled":true,"accounts":[{"accountId":"a","provider":"muse"}]}]}"#)
        hubA.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hubA.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hubA.onAsync("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            reloadAStarted = true
            await withCheckedContinuation { cont in releaseReloadA = cont }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridgeA:a", title: "Hub A"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        hubB.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridgeB","enabled":true,"accounts":[{"accountId":"b","provider":"muse"}]}]}"#)
        hubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hubB.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hubB.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridgeB:b", title: "Hub B"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let refreshA = Task { await list.refresh(hubA.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { reloadAStarted }

        await list.load(hubB.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.rows.map(\.title) == ["Hub B"])
        #expect(list.sources.map(\.source) == ["bridgeB"])

        releaseReloadA?.resume()
        await refreshA.value
        #expect(list.page?.rows.map(\.title) == ["Hub B"])
        #expect(list.sources.map(\.source) == ["bridgeB"])
        #expect(hubA.sent("GET", "/api/v1/agents").isEmpty)
    }

    @Test func botsListNamedEventRestoringHiddenSessionRefreshesRemovedWhileUnrelatedNamedSkipsHidden() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var rev = 1
        var hiddenSessionsJSON = "[\(sessionJSON("bridge:hidden", title: "Hidden Bot"))]"
        var activeSessionsJSON = "[\(sessionJSON("bridge:active", title: "Active 1"))]"
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            Data(#"{"sessions":\#(hiddenSessionsJSON)}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":\#(activeSessionsJSON),"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.removed.map(\.id) == ["bridge:hidden"])
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)

        // Unrelated named session update must NOT re-read GET /api/v1/agents/hidden.
        clock.advance(by: .seconds(5))
        rev = 2
        activeSessionsJSON = "[\(sessionJSON("bridge:active", title: "Active 2"))]"
        await list.handle(PersonalAgentChange.from(["bridge:active"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Active 2" }
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
        #expect(list.removed.map(\.id) == ["bridge:hidden"])

        // Hidden session receives a new message and auto-restores: named event must refresh Removed (N).
        clock.advance(by: .seconds(5))
        rev = 3
        hiddenSessionsJSON = "[]"
        activeSessionsJSON = "[\(sessionJSON("bridge:active", title: "Active 2")),\(sessionJSON("bridge:hidden", title: "Hidden Bot"))]"
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.map(\.id).contains("bridge:hidden") == true }
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 2)
        #expect(list.removed.isEmpty)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)

        // Subsequent named event for the now-active session must skip /agents/hidden again.
        clock.advance(by: .seconds(5))
        rev = 4
        activeSessionsJSON = "[\(sessionJSON("bridge:active", title: "Active 2")),\(sessionJSON("bridge:hidden", title: "Hidden Bot 2"))]"
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first(where: { $0.id == "bridge:hidden" })?.title == "Hidden Bot 2" }
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 2)
    }

    @Test func botsListNamedEventDuringInFlightRemovedReadRefreshesRemoved() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseFirstHidden: CheckedContinuation<Void, Never>?
        var firstHiddenStarted = false
        var hiddenCalls = 0
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenCalls += 1
            if hiddenCalls == 1 {
                firstHiddenStarted = true
                await withCheckedContinuation { cont in releaseFirstHidden = cont }
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Stale Hidden"))]}"#.utf8)
            }
            return Data(#"{"sessions":[]}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { firstHiddenStarted }

        // While initial GET /agents/hidden is in flight with stale hidden data, a named event restores bridge:hidden.
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        releaseFirstHidden?.resume()
        await initial.value

        #expect(hiddenCalls == 2)
        #expect(list.removed.isEmpty)
    }

    @Test func botsListPrefsEventReloadsPrefsOnlyWithoutTouchingSourcesRowsOrHidden() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var prefsJSON = #"{"pins":[],"view":{},"sections":[],"assign":{}}"#
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs") { _ in Data(prefsJSON.utf8) }
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[\#(sessionJSON("bridge:hidden", title: "Hidden Bot"))]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Alpha"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(prefs.prefs.pins.isEmpty)

        // Advance past the 60s sources freshness window: pure agents.prefs still reloads prefs ONLY.
        clock.advance(by: .seconds(65))
        prefsJSON = #"{"pins":["bridge:a"],"view":{"sort":"name"},"sections":[],"assign":{}}"#
        await list.handle(.prefs, api: hub.client, query: SessionListQuery(), prefs: prefs)

        #expect(prefs.prefs.pins == ["bridge:a"])
        #expect(prefs.prefs.view.sortBy == .name)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/sessions").filter { $0.query["counts"] == nil }.count == 1)
    }

    @Test func botsListCoalescedPrefsAndNamedEventReloadsPrefsAndRowsWithoutHidden() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var rev = 1
        var title = "Alpha 1"
        var prefsJSON = #"{"pins":[],"view":{},"sections":[],"assign":{}}"#
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs") { _ in Data(prefsJSON.utf8) }
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[\#(sessionJSON("bridge:hidden", title: "Hidden Bot"))]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: title))],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)

        clock.advance(by: .seconds(5))
        rev = 2
        title = "Alpha 2"
        prefsJSON = #"{"pins":["bridge:a"],"view":{},"sections":[],"assign":{}}"#
        let coalesced = PersonalAgentChange.prefs.merged(.from(["bridge:a"]))
        await list.handle(coalesced, api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.first?.title == "Alpha 2" }

        #expect(prefs.prefs.pins == ["bridge:a"])
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
    }

    @Test func botsListPrefsEventBeforeInitialLoadInitializesMetadata() async {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["bridge:a"],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Alpha"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.handle(.prefs, api: hub.client, query: SessionListQuery(), prefs: prefs)

        #expect(prefs.prefs.pins == ["bridge:a"])
        #expect(list.page?.rows.map(\.id) == ["bridge:a"])
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
    }

    @Test func botsListNamedEventMatchingGoingSessionRefreshesRemoved() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHide: CheckedContinuation<Void, Never>?
        var hideStarted = false
        var hiddenBody = #"{"sessions":[]}"#
        let row = PersonalAgentSession(id: "bridge:a", source: "bridge", sessionKey: "a", provider: "muse", title: "Alpha",
                                       canSend: true, unreadCount: 0, rankTimeMs: 1_800_000_000_000)

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden") { _ in Data(hiddenBody.utf8) }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Alpha"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }
        hub.onAsync("POST", APIClient.agentPath(row.id) + "/hide") { _ in
            hideStarted = true
            await withCheckedContinuation { cont in releaseHide = cont }
            return Data(#"{"ok":true,"hidden":true}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)

        let removeTask = Task { try await list.remove(row, api: hub.client) }
        try await wait { hideStarted && list.going.contains("bridge:a") }

        // While bridge:a is in `going`, a named event for bridge:a refreshes /agents/hidden.
        hiddenBody = #"{"sessions":[]}"#
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 2)

        releaseHide?.resume()
        let pullTask = try await removeTask.value
        await pullTask.value
        #expect(list.going.isEmpty)
    }

    @Test func botsListCoalescedFullAndHiddenRestoreEventReloadsPagedRowsInBothOrders() async throws {
        for fullFirst in [true, false] {
            let hub = FakeHub()
            let (prefs, cleanup) = isolatedPrefsStore()
            defer { cleanup() }

            var rev = 1
            var hiddenJSON = "[\(sessionJSON("bridge:hidden", title: "Hidden Bot"))]"
            var activeJSON = "[\(sessionJSON("bridge:active", title: "Active"))]"
            hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
            hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
            hub.on("GET", "/api/v1/agents/hidden") { _ in Data(#"{"sessions":\#(hiddenJSON)}"#.utf8) }
            hub.on("GET", "/api/v1/agents/sessions") { req in
                if req.query["counts"] == "1" {
                    return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
                }
                return Data(#"{"sessions":\#(activeJSON),"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
            }

            let list = PersonalAgentListModel(waitForHints: {})
            await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
            #expect(list.page?.paged == true)
            #expect(list.removed.map(\.id) == ["bridge:hidden"])

            rev = 2
            hiddenJSON = "[]"
            activeJSON = "[\(sessionJSON("bridge:hidden", title: "Hidden Bot")),\(sessionJSON("bridge:active", title: "Active"))]"
            let merged = fullFirst
                ? PersonalAgentChange.all.merged(.from(["bridge:hidden"]))
                : PersonalAgentChange.from(["bridge:hidden"]).merged(.all)
            await list.handle(merged, api: hub.client, query: SessionListQuery(), prefs: prefs)

            #expect(list.removed.isEmpty)
            #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
        }
    }

    @Test func botsListHiddenRestoreDuringInitialSessionsLoadReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseFirstPage: CheckedContinuation<Void, Never>?
        var firstPageStarted = false
        var pageCalls = 0
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        // By the time /hidden runs, bridge:hidden has already auto-restored, so /hidden is empty.
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.onAsync("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":2,"machine":{},"project":{},"group":{},"state":{"idle":2},"revision":"r2"}"#.utf8)
            }
            pageCalls += 1
            if pageCalls == 1 {
                firstPageStarted = true
                await withCheckedContinuation { cont in releaseFirstPage = cont }
                // Stale page 1 snapshot taken before bridge:hidden auto-restored.
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored")),\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { firstPageStarted }

        // Named restore event arrives while page 1 is still in flight with the stale snapshot.
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        releaseFirstPage?.resume()
        await initial.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListUnrelatedNamedEventsDuringInFlightHiddenReadKeepPagedWindowAndSkipExtraHiddenReads() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenStarted = false
        var hiddenCalls = 0
        var activeTitle = "Active 1"
        var rev = 1
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":2,"machine":{},"project":{},"group":{},"state":{"idle":2},"revision":"r\#(rev)"}"#.utf8)
            }
            if req.query["cursor"] == "p2" {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:p2", title: "Page 2"))],"remove":[],"has_more":false,"revision":"r1","total":2}"#.utf8)
            }
            if req.query["since"] != nil {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: activeTitle))],"remove":[],"has_more":false,"revision":"r\#(rev)","total":2}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: activeTitle))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r1","total":2}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenCalls += 1
            if hiddenCalls == 2 {
                hiddenStarted = true
                await withCheckedContinuation { cont in releaseHidden = cont }
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden"))]}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        await list.page?.next()
        #expect(list.page?.rows.map(\.id) == ["bridge:active", "bridge:p2"])

        // Start a slow /agents/hidden read, then deliver unrelated named events for both visible and off-window (page 3) rows.
        let slowHidden = Task { await list.loadRemoved(hub.client) }
        try await wait { hiddenStarted }
        rev = 2
        activeTitle = "Active 2"
        await list.handle(PersonalAgentChange.from(["bridge:active"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        rev = 3
        activeTitle = "Active 3"
        await list.handle(PersonalAgentChange.from(["bridge:p3"]), api: hub.client, query: SessionListQuery(), prefs: prefs)

        releaseHidden?.resume()
        await slowHidden.value
        try await wait { list.page?.rows.first?.title == "Active 3" }

        // No extra /agents/hidden read and page 2 stays intact even when an off-window session updates.
        #expect(hiddenCalls == 2)
        #expect(list.page?.rows.map(\.id) == ["bridge:active", "bridge:p2"])
    }

    @Test func botsListTransientHiddenReadFailurePreservesRemovedAndRecoversOnNextRestore() async throws {
        let hub = FakeHub()
        let clock = TestClock()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var failHidden = false
        var hiddenJSON = "[\(sessionJSON("bridge:h1", title: "Hidden 1")),\(sessionJSON("bridge:h2", title: "Hidden 2"))]"
        var activeJSON = "[\(sessionJSON("bridge:active", title: "Active"))]"
        var rev = 1
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            if failHidden { throw APIError(status: 502, message: "gateway down") }
            return Data(#"{"sessions":\#(hiddenJSON)}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":\#(activeJSON),"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(clock: { clock.now }, waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.removed.map(\.id) == ["bridge:h1", "bridge:h2"])

        // First hidden session restores, but GET /agents/hidden transiently fails with 502: keep prior `removed`.
        failHidden = true
        rev = 2
        activeJSON = "[\(sessionJSON("bridge:h1", title: "Hidden 1")),\(sessionJSON("bridge:active", title: "Active"))]"
        await list.handle(PersonalAgentChange.from(["bridge:h1"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.removed.map(\.id) == ["bridge:h1", "bridge:h2"])

        // Second hidden session restores after /agents/hidden recovers: refreshes Removed and brings h2 back.
        failHidden = false
        rev = 3
        hiddenJSON = "[]"
        activeJSON = "[\(sessionJSON("bridge:h2", title: "Hidden 2")),\(sessionJSON("bridge:h1", title: "Hidden 1")),\(sessionJSON("bridge:active", title: "Active"))]"
        await list.handle(PersonalAgentChange.from(["bridge:h2"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:h2") == true)
    }

    @Test func botsListCoalescedFullAndHiddenRestoreDuringInitialLoadReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseFirstPage: CheckedContinuation<Void, Never>?
        var firstPageStarted = false
        var pageCalls = 0
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.onAsync("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":2,"machine":{},"project":{},"group":{},"state":{"idle":2},"revision":"r2"}"#.utf8)
            }
            pageCalls += 1
            if pageCalls == 1 {
                firstPageStarted = true
                await withCheckedContinuation { cont in releaseFirstPage = cont }
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored")),\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { firstPageStarted }

        // Coalesced full + named hidden restore arrives while the initial page 1 read is still in flight.
        let merged = PersonalAgentChange.all.merged(.from(["bridge:hidden"]))
        let handling = Task { await list.handle(merged, api: hub.client, query: SessionListQuery(), prefs: prefs) }
        try await Task.sleep(for: .milliseconds(25))
        releaseFirstPage?.resume()
        await initial.value
        await handling.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListOverlappingHiddenReadsDoNotStrandPendingRestore() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHiddenA: CheckedContinuation<Void, Never>?
        var hiddenAStarted = false
        var hiddenCalls = 0
        var activeJSON = "[\(sessionJSON("bridge:active", title: "Active"))]"
        var rev = 1
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":\#(activeJSON),"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenCalls += 1
            if hiddenCalls == 2 {
                hiddenAStarted = true
                await withCheckedContinuation { cont in releaseHiddenA = cont }
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Stale A"))]}"#.utf8)
            }
            if hiddenCalls <= 3 {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden"))]}"#.utf8)
            }
            return Data(#"{"sessions":[]}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.removed.map(\.id) == ["bridge:hidden"])

        // Request A starts and hangs; Request B starts after A and completes first.
        let readA = Task { await list.loadRemoved(hub.client) }
        try await wait { hiddenAStarted }
        await list.loadRemoved(hub.client)
        #expect(hiddenCalls == 3)

        // While obsolete Request A is still in flight, bridge:hidden auto-restores -> must trigger Request C immediately.
        rev = 2
        activeJSON = "[\(sessionJSON("bridge:hidden", title: "Restored")),\(sessionJSON("bridge:active", title: "Active"))]"
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(hiddenCalls == 4)
        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)

        // Obsolete Request A returning afterwards must not restore stale hidden state.
        releaseHiddenA?.resume()
        await readA.value
        #expect(list.removed.isEmpty)
    }

    @Test func botsListHiddenRestoreDuringSlowInitialHiddenReadReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenStarted = false
        var restored = false
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenStarted = true
            await withCheckedContinuation { cont in releaseHidden = cont }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":\#(restored ? 2 : 1),"machine":{},"project":{},"group":{},"state":{"idle":\#(restored ? 2 : 1)},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if !restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored")),\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        // Wait until page 1 has loaded, while initial GET /agents/hidden is still in flight.
        try await wait { hiddenStarted && list.page?.loaded == true }

        // Hidden session auto-restores in the gap after page 1 landed and before initial /agents/hidden completes.
        restored = true
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)

        releaseHidden?.resume()
        await initial.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListCoalescedFullAndHiddenRestoreDuringSlowInitialSourcesReadReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var sourcesCalls = 0
        var releaseFirstSources: CheckedContinuation<Void, Never>?
        var firstSourcesStarted = false
        var restored = false
        hub.onAsync("GET", "/api/v1/agents") { _ in
            sourcesCalls += 1
            if sourcesCalls == 1 {
                firstSourcesStarted = true
                await withCheckedContinuation { cont in releaseFirstSources = cont }
            }
            return Data(#"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            restored ? Data(#"{"sessions":[]}"#.utf8)
                     : Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden"))]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":\#(restored ? 2 : 1),"machine":{},"project":{},"group":{},"state":{"idle":\#(restored ? 2 : 1)},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if !restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored")),\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { firstSourcesStarted && list.page?.loaded == true }

        // Coalesced full + named hidden restore arrives while page 1 is loaded and initial GET /agents is still blocked.
        restored = true
        let merged = PersonalAgentChange.all.merged(.from(["bridge:hidden"]))
        await list.handle(merged, api: hub.client, query: SessionListQuery(), prefs: prefs)

        releaseFirstSources?.resume()
        await initial.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListInitialHiddenReadFailureThenHiddenRestoreReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var failHidden = true
        var restored = false
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            if failHidden { throw APIError(status: 502, message: "gateway down") }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":\#(restored ? 2 : 1),"machine":{},"project":{},"group":{},"state":{"idle":\#(restored ? 2 : 1)},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if !restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored")),\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.removed.isEmpty)

        // Initial GET /agents/hidden failed, then bridge:hidden auto-restores and /agents/hidden recovers as empty.
        failHidden = false
        restored = true
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListHiddenRestoreArrivingDuringFollowUpHiddenReadIsNotDropped() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var hiddenCalls = 0
        var releaseFirst: CheckedContinuation<Void, Never>?
        var firstStarted = false
        var releaseSecond: CheckedContinuation<Void, Never>?
        var secondStarted = false
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenCalls += 1
            if hiddenCalls == 1 {
                firstStarted = true
                await withCheckedContinuation { cont in releaseFirst = cont }
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:h1", title: "H1")),\#(self.sessionJSON("bridge:h2", title: "H2"))]}"#.utf8)
            }
            if hiddenCalls == 2 {
                secondStarted = true
                await withCheckedContinuation { cont in releaseSecond = cont }
                // Follow-up read reflects h1 restored, but still stale for h2.
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:h2", title: "H2"))]}"#.utf8)
            }
            return Data(#"{"sessions":[]}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { firstStarted }

        // h1 restores during the first hidden read -> triggers follow-up read #2.
        await list.handle(PersonalAgentChange.from(["bridge:h1"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        releaseFirst?.resume()
        try await wait { secondStarted }

        // h2 restores during follow-up read #2 -> triggers follow-up read #3 instead of being dropped.
        await list.handle(PersonalAgentChange.from(["bridge:h2"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        releaseSecond?.resume()
        await initial.value

        #expect(hiddenCalls == 3)
        #expect(list.removed.isEmpty)
    }

    @Test func botsListManualRestoreAndUndoReloadPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        let hiddenRow = PersonalAgentSession(id: "bridge:hidden", source: "bridge", sessionKey: "hidden",
                                             provider: "muse", title: "Hidden Bot", canSend: true,
                                             unreadCount: 0, rankTimeMs: 1_800_000_000_000)
        var restored = false
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            restored ? Data(#"{"sessions":[]}"#.utf8) : Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden Bot"))]}"#.utf8)
        }
        hub.on("POST", APIClient.agentPath(hiddenRow.id) + "/unhide") { _ in
            restored = true
            return Data(#"{"ok":true,"hidden":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":\#(restored ? 2 : 1),"machine":{},"project":{},"group":{},"state":{"idle":\#(restored ? 2 : 1)},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if !restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden Bot")),\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.paged == true)
        #expect(list.removed.map(\.id) == ["bridge:hidden"])
        #expect(list.page?.rows.map(\.id) == ["bridge:active"])

        // Manual Restore (also used by toast Undo) must bring bridge:hidden back into the paged list immediately.
        try await list.restore(hiddenRow, api: hub.client)
        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListSlowPrefsEventDoesNotBlockSubsequentSessionUpdatesWhenScheduled() async throws {
        let hub = FakeHub()
        let sync = PersonalAgentSync()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var prefsCalls = 0
        var releaseSecondPrefs: CheckedContinuation<Void, Never>?
        var secondPrefsStarted = false
        var rev = 1
        var title = "Alpha 1"
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.onAsync("GET", "/api/v1/agents/prefs") { _ in
            prefsCalls += 1
            if prefsCalls == 2 {
                secondPrefsStarted = true
                await withCheckedContinuation { cont in releaseSecondPrefs = cont }
                return Data(#"{"pins":["bridge:a"],"view":{},"sections":[],"assign":{}}"#.utf8)
            }
            return Data(#"{"pins":[],"view":{},"sections":[],"assign":{}}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r\#(rev)"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: title))],"remove":[],"has_more":false,"revision":"r\#(rev)","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)

        let watcher = Task {
            var prefsTask: Task<Void, Never>?
            defer { prefsTask?.cancel() }
            for await change in sync.changes() {
                guard !Task.isCancelled else { return }
                await list.handle(change, api: hub.client, query: SessionListQuery(), prefs: prefs) { api in
                    prefsTask?.cancel()
                    prefsTask = Task { await prefs.load(api) }
                }
            }
        }
        defer {
            let cont = releaseSecondPrefs
            releaseSecondPrefs = nil
            cont?.resume()
            watcher.cancel()
        }
        await Task.yield()

        // Pure agents.prefs event starts a slow GET /agents/prefs, yet a named session event lands immediately.
        sync.receivedPrefs()
        try await wait { secondPrefsStarted }

        rev = 2
        title = "Alpha 2"
        sync.received(["bridge:a"])
        try await wait { list.page?.rows.first?.title == "Alpha 2" }

        let cont = releaseSecondPrefs
        releaseSecondPrefs = nil
        cont?.resume()
        try await wait { prefs.prefs.pins == ["bridge:a"] }
    }

    @Test func botsListHiddenRestoreDuringPullToRefreshReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseRefreshPage: CheckedContinuation<Void, Never>?
        var refreshPageStarted = false
        var pageCalls = 0
        var restored = false
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            restored ? Data(#"{"sessions":[]}"#.utf8) : Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden Bot"))]}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":\#(restored ? 2 : 1),"machine":{},"project":{},"group":{},"state":{"idle":\#(restored ? 2 : 1)},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            pageCalls += 1
            if pageCalls == 2 {
                refreshPageStarted = true
                await withCheckedContinuation { cont in releaseRefreshPage = cont }
                // Stale page 1 snapshot captured before bridge:hidden auto-restored during pull-to-refresh.
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            if !restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored")),\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.paged == true)
        #expect(list.removed.map(\.id) == ["bridge:hidden"])

        // Pull-to-refresh starts reloading page 1; while it holds a stale snapshot, bridge:hidden auto-restores.
        let refreshing = Task { await list.refresh(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { refreshPageStarted }

        restored = true
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.removed.isEmpty)

        releaseRefreshPage?.resume()
        await refreshing.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListManualRestoreWithConcurrentAutoRestoreReloadsBothIntoPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        let hiddenA = PersonalAgentSession(id: "bridge:hA", source: "bridge", sessionKey: "hA",
                                           provider: "muse", title: "Hidden A", canSend: true,
                                           unreadCount: 0, rankTimeMs: 1_800_000_000_000)
        var restoredA = false
        var restoredB = false
        var pageCalls = 0
        var releaseRestorePage: CheckedContinuation<Void, Never>?
        var restorePageStarted = false

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("POST", APIClient.agentPath(hiddenA.id) + "/unhide") { _ in
            restoredA = true
            return Data(#"{"ok":true,"hidden":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            var rows: [String] = []
            if !restoredA { rows.append(self.sessionJSON("bridge:hA", title: "Hidden A")) }
            if !restoredB { rows.append(self.sessionJSON("bridge:hB", title: "Hidden B")) }
            return Data(#"{"sessions":[\#(rows.joined(separator: ","))]}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = 1 + (restoredA ? 1 : 0) + (restoredB ? 1 : 0)
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(pageCalls + 1)"}"#.utf8)
            }
            pageCalls += 1
            if pageCalls == 2 {
                restorePageStarted = true
                await withCheckedContinuation { cont in releaseRestorePage = cont }
                // Snapshot from A's manual restore before B auto-restored.
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hA", title: "Hidden A")),\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
            }
            var rows = [self.sessionJSON("bridge:active", title: "Active")]
            if restoredA { rows.insert(self.sessionJSON("bridge:hA", title: "Hidden A"), at: 0) }
            if restoredB { rows.insert(self.sessionJSON("bridge:hB", title: "Hidden B"), at: 0) }
            return Data(#"{"sessions":[\#(rows.joined(separator: ","))],"remove":[],"has_more":false,"revision":"r\#(pageCalls)","total":\#(rows.count)}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.paged == true)
        #expect(list.removed.map(\.id) == ["bridge:hA", "bridge:hB"])

        // Manually restore A; while its paged reload is in flight, B receives a message and auto-restores.
        let restoringA = Task { try await list.restore(hiddenA, api: hub.client) }
        try await wait { restorePageStarted }

        restoredB = true
        await list.handle(PersonalAgentChange.from(["bridge:hB"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.removed.isEmpty)

        releaseRestorePage?.resume()
        try await restoringA.value

        #expect(list.removed.isEmpty)
        let ids = Set(list.page?.rows.map(\.id) ?? [])
        #expect(ids.contains("bridge:hA"))
        #expect(ids.contains("bridge:hB"))
    }

    @Test func botsListManualRestoreReloadsPagedRowsWhenAnotherHiddenSessionRestoresBeforeEvent() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        let hiddenA = PersonalAgentSession(id: "bridge:hA", source: "bridge", sessionKey: "hA",
                                           provider: "muse", title: "Hidden A", canSend: true,
                                           unreadCount: 0, rankTimeMs: 1_800_000_000_000)
        var restoredA = false
        var restoredB = false
        var pageCalls = 0
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("POST", APIClient.agentPath(hiddenA.id) + "/unhide") { _ in
            restoredA = true
            return Data(#"{"ok":true,"hidden":false}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            // By the time /agents/hidden runs after A's paged reload, B has already auto-restored (before B's WS event).
            if pageCalls >= 2 { restoredB = true }
            var rows: [String] = []
            if !restoredA { rows.append(self.sessionJSON("bridge:hA", title: "Hidden A")) }
            if !restoredB { rows.append(self.sessionJSON("bridge:hB", title: "Hidden B")) }
            return Data(#"{"sessions":[\#(rows.joined(separator: ","))]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = 1 + (restoredA ? 1 : 0) + (restoredB ? 1 : 0)
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(pageCalls + 1)"}"#.utf8)
            }
            pageCalls += 1
            var rows = [self.sessionJSON("bridge:active", title: "Active")]
            if restoredA { rows.insert(self.sessionJSON("bridge:hA", title: "Hidden A"), at: 0) }
            if restoredB { rows.insert(self.sessionJSON("bridge:hB", title: "Hidden B"), at: 0) }
            return Data(#"{"sessions":[\#(rows.joined(separator: ","))],"remove":[],"has_more":false,"revision":"r\#(pageCalls)","total":\#(rows.count)}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.paged == true)
        #expect(list.removed.map(\.id) == ["bridge:hA", "bridge:hB"])

        // Restore A: page reload #2 returns [hA, active], then /agents/hidden reveals B also left `removed`
        // before any WS event for B arrives -> pull triggers a paged reload so B appears in rows too.
        try await list.restore(hiddenA, api: hub.client)
        #expect(list.removed.isEmpty)
        let ids = Set(list.page?.rows.map(\.id) ?? [])
        #expect(ids.contains("bridge:hA"))
        #expect(ids.contains("bridge:hB"))
    }

    @Test func botsListBackToBackAutoRestoresReloadSecondMissingSessionIntoPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var restoredA = false
        var restoredB = false
        var pageCalls = 0
        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenSecondStarted = false
        var hiddenCalls = 0

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenCalls += 1
            if hiddenCalls == 2 {
                hiddenSecondStarted = true
                await withCheckedContinuation { cont in releaseHidden = cont }
                // By the time /agents/hidden returns for A's restore, B has also auto-restored (before B's WS event).
                restoredB = true
                return Data(#"{"sessions":[]}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hA", title: "Hidden A")),\#(self.sessionJSON("bridge:hB", title: "Hidden B"))]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = 1 + (restoredA ? 1 : 0) + (restoredB ? 1 : 0)
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(pageCalls + 1)"}"#.utf8)
            }
            pageCalls += 1
            var rows = [self.sessionJSON("bridge:active", title: "Active")]
            if restoredA { rows.insert(self.sessionJSON("bridge:hA", title: "Hidden A"), at: 0) }
            if restoredB { rows.insert(self.sessionJSON("bridge:hB", title: "Hidden B"), at: 0) }
            return Data(#"{"sessions":[\#(rows.joined(separator: ","))],"remove":[],"has_more":false,"revision":"r\#(pageCalls)","total":\#(rows.count)}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.paged == true)
        #expect(list.removed.map(\.id) == ["bridge:hA", "bridge:hB"])

        // A auto-restores: page reload #2 lands [hA, active], then /agents/hidden returns [] (both hA and hB left `removed`).
        // Because hB is missing from page.rows, handle triggers a follow-up paged reload so both hA and hB appear.
        restoredA = true
        let handleA = Task { await list.handle(PersonalAgentChange.from(["bridge:hA"]), api: hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenSecondStarted && pageCalls >= 2 }
        #expect(list.page?.rows.map(\.id) == ["bridge:hA", "bridge:active"])

        releaseHidden?.resume()
        await handleA.value

        #expect(list.removed.isEmpty)
        let ids = Set(list.page?.rows.map(\.id) ?? [])
        #expect(ids.contains("bridge:hA"))
        #expect(ids.contains("bridge:hB"))
    }

    @Test func botsListFailedManualRestoreStillReloadsConcurrentlyAutoRestoredSessionIntoPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        let hiddenA = PersonalAgentSession(id: "bridge:hA", source: "bridge", sessionKey: "hA", provider: "muse",
                                           title: "Hidden A", canSend: true, unreadCount: 0, rankTimeMs: 1_800_000_000_000)
        var restoredB = false
        var pageCalls = 0
        var hiddenCalls = 0

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("POST", APIClient.agentPath(hiddenA.id) + "/unhide") { _ in
            // A's unhide fails, while B concurrently auto-restored on the hub.
            restoredB = true
            throw APIError(status: 500, message: "unhide failed")
        }
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            hiddenCalls += 1
            if restoredB {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hA", title: "Hidden A"))]}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hA", title: "Hidden A")),\#(self.sessionJSON("bridge:hB", title: "Hidden B"))]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = restoredB ? 2 : 1
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(pageCalls + 1)"}"#.utf8)
            }
            pageCalls += 1
            var rows = [self.sessionJSON("bridge:active", title: "Active")]
            if restoredB { rows.insert(self.sessionJSON("bridge:hB", title: "Hidden B"), at: 0) }
            return Data(#"{"sessions":[\#(rows.joined(separator: ","))],"remove":[],"has_more":false,"revision":"r\#(pageCalls)","total":\#(rows.count)}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.paged == true)
        #expect(list.removed.map(\.id) == ["bridge:hA", "bridge:hB"])

        await #expect(throws: APIError.self) { try await list.restore(hiddenA, api: hub.client) }
        #expect(hiddenCalls == 2)
        #expect(list.removed.map(\.id) == ["bridge:hA"])
        let ids = Set(list.page?.rows.map(\.id) ?? [])
        #expect(ids.contains("bridge:hB"))
        #expect(ids.contains("bridge:active"))
    }

    @Test func botsListFailedManualRestoreWithFailedHiddenReadPreservesSessionInRemoved() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        let hiddenA = PersonalAgentSession(id: "bridge:hA", source: "bridge", sessionKey: "hA", provider: "muse",
                                           title: "Hidden A", canSend: true, unreadCount: 0, rankTimeMs: 1_800_000_000_000)
        var failHidden = false
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            if failHidden { throw APIError(status: 502, message: "gateway down") }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hA", title: "Hidden A")),\#(self.sessionJSON("bridge:hB", title: "Hidden B"))]}"#.utf8)
        }
        hub.on("POST", APIClient.agentPath(hiddenA.id) + "/unhide") { _ in
            throw APIError(status: 500, message: "unhide failed")
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.removed.map(\.id) == ["bridge:hA", "bridge:hB"])

        // Both unhide and the fallback GET /agents/hidden fail: hA must stay in `removed` so it never vanishes from both lists.
        failHidden = true
        await #expect(throws: APIError.self) { try await list.restore(hiddenA, api: hub.client) }
        #expect(list.removed.map(\.id) == ["bridge:hA", "bridge:hB"])
        #expect(list.page?.rows.map(\.id) == ["bridge:active"])
    }

    @Test func botsListUnrelatedOffWindowNamedEventDuringInitialHiddenReadKeepsScrolledPageAndSkipsReload() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenStarted = false
        var hiddenCalls = 0
        var rev = 1
        var p3Title = "Page 3"
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenCalls += 1
            hiddenStarted = true
            await withCheckedContinuation { cont in releaseHidden = cont }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden"))]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":3,"machine":{},"project":{},"group":{},"state":{"idle":3},"revision":"r\#(rev)"}"#.utf8)
            }
            if req.query["cursor"] == "p2" {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:p2", title: "Page 2", rank: 1_800_000_002_000))],"remove":[],"has_more":true,"next_cursor":"p3","revision":"r1","total":3}"#.utf8)
            }
            if req.query["since"] != nil {
                // Unrelated page-3 row updated without growing total or outranking the loaded window.
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:p3", title: p3Title, rank: 1_800_000_001_000))],"remove":[],"has_more":false,"revision":"r\#(rev)","total":3}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active", rank: 1_800_000_003_000))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r1","total":3}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenStarted && list.page?.loaded == true }

        // User scrolls to page 2 while initial GET /agents/hidden is still in flight, then an unrelated page-3 session updates.
        await list.page?.next()
        #expect(list.page?.rows.map(\.id) == ["bridge:active", "bridge:p2"])

        rev = 2
        p3Title = "Page 3 Updated"
        await list.handle(PersonalAgentChange.from(["bridge:p3"]), api: hub.client, query: SessionListQuery(), prefs: prefs)

        releaseHidden?.resume()
        await initial.value

        #expect(hiddenCalls == 1)
        #expect(list.removed.map(\.id) == ["bridge:hidden"])
        #expect(list.page?.rows.map(\.id) == ["bridge:active", "bridge:p2"])
        let pageOneReads = hub.sent("GET", "/api/v1/agents/sessions").filter {
            $0.query["counts"] == nil && $0.query["cursor"] == nil && $0.query["since"] == nil
        }
        #expect(pageOneReads.count == 1)
    }

    @Test func botsListPrefsUpdateChangingQueryModeSkipsRedundantMetadataReads() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var prefsJSON = #"{"pins":[],"view":{},"sections":[],"assign":{}}"#
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs") { _ in Data(prefsJSON.utf8) }
        hub.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Alpha"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initialQuery = SessionListQuery(legacy: AgentListLoadingPolicy.personal(prefs.prefs, query: ""))
        await list.selectQuery(hub.client, query: initialQuery, prefs: prefs)
        #expect(list.page?.paged == true)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)

        // Another device pins a session -> agents.prefs reloads prefs, flipping AgentListLoadingPolicy to legacy/complete.
        prefsJSON = #"{"pins":["bridge:a"],"view":{"sort":"name"},"sections":[],"assign":{}}"#
        await list.handle(.prefs, api: hub.client, query: initialQuery, prefs: prefs)
        let updatedQuery = SessionListQuery(legacy: AgentListLoadingPolicy.personal(prefs.prefs, query: ""))
        #expect(updatedQuery != initialQuery)

        // Mirrors PersonalAgentListView's `.task(id: listQuery)` calling `selectQuery`: only sessions re-read.
        await list.selectQuery(hub.client, query: updatedQuery, prefs: prefs)
        #expect(list.page?.paged == false)
        #expect(list.page?.query == updatedQuery)
        #expect(hub.sent("GET", "/api/v1/agents/sessions").filter { $0.query["counts"] == nil }.count == 2)
        #expect(hub.sent("GET", "/api/v1/agents/prefs").count == 2)
        #expect(hub.sent("GET", "/api/v1/agents").count == 1)
        #expect(hub.sent("GET", "/api/v1/agents/hidden").count == 1)
    }

    @Test func botsListStaleRestoreAfterHubSwitchAndSwitchBackDoesNotResetNewConnectionPage() async throws {
        let hubA = FakeHub(url: "https://hub-a.test")
        let hubB = FakeHub(url: "https://hub-b.test")
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        let hiddenA = PersonalAgentSession(id: "bridge:hA", source: "bridge", sessionKey: "hA", provider: "muse",
                                           title: "Hidden A", canSend: true, unreadCount: 0, rankTimeMs: 1_800_000_000_000)
        var releaseUnhide: CheckedContinuation<Void, Never>?
        var unhideStarted = false

        hubA.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hubA.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hubA.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[\#(sessionJSON("bridge:hA", title: "Hidden A"))]}"#)
        hubA.onAsync("POST", APIClient.agentPath(hiddenA.id) + "/unhide") { _ in
            unhideStarted = true
            await withCheckedContinuation { cont in releaseUnhide = cont }
            return Data(#"{"ok":true,"hidden":false}"#.utf8)
        }
        hubA.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":2,"machine":{},"project":{},"group":{},"state":{"idle":2},"revision":"r1"}"#.utf8)
            }
            if req.query["cursor"] == "p2" {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a2", title: "A2"))],"remove":[],"has_more":false,"revision":"r1","total":2}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a1", title: "A1"))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r1","total":2}"#.utf8)
        }

        hubB.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"b1","provider":"muse"}]}]}"#)
        hubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hubB.on("GET", "/api/v1/agents/hidden", json: #"{"sessions":[]}"#)
        hubB.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                return Data(#"{"total":1,"machine":{},"project":{},"group":{},"state":{"idle":1},"revision":"r1"}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:b1", title: "B1"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hubA.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.removed.map(\.id) == ["bridge:hA"])

        // Start restoring on Hub A, then switch A -> B -> A and scroll the fresh Hub A connection to page 2.
        let staleRestore = Task { try await list.restore(hiddenA, api: hubA.client) }
        try await wait { unhideStarted }

        await list.load(hubB.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.rows.map(\.id) == ["bridge:b1"])

        await list.load(hubA.client, query: SessionListQuery(), prefs: prefs)
        await list.page?.next()
        #expect(list.page?.rows.map(\.id) == ["bridge:a1", "bridge:a2"])
        let pageOneReadsBefore = hubA.sent("GET", "/api/v1/agents/sessions")
            .filter { $0.query["counts"] == nil && $0.query["cursor"] == nil && $0.query["since"] == nil }.count
        let hiddenReadsBefore = hubA.sent("GET", "/api/v1/agents/hidden").count

        // Complete the stale restore from generation 1: generation 3's paged window and hidden list must stay untouched.
        releaseUnhide?.resume()
        try await staleRestore.value

        #expect(list.page?.rows.map(\.id) == ["bridge:a1", "bridge:a2"])
        let pageOneReadsAfter = hubA.sent("GET", "/api/v1/agents/sessions")
            .filter { $0.query["counts"] == nil && $0.query["cursor"] == nil && $0.query["since"] == nil }.count
        #expect(pageOneReadsAfter == pageOneReadsBefore)
        #expect(hubA.sent("GET", "/api/v1/agents/hidden").count == hiddenReadsBefore)
    }

    @Test func botsListSwitchingBackToPagedModeDuringHiddenAutoRestoreReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var restored = false
        var releaseFirstPaged: CheckedContinuation<Void, Never>?
        var firstPagedStarted = false
        var pagedCalls = 0

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            restored ? Data(#"{"sessions":[]}"#.utf8)
                     : Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden Bot"))]}"#.utf8)
        }
        hub.onAsync("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = restored ? 2 : 1
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(pagedCalls + 1)"}"#.utf8)
            }
            // Legacy query sends no limit/cursor/since/counts.
            if req.query.isEmpty {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))]}"#.utf8)
            }
            pagedCalls += 1
            if pagedCalls == 1 {
                firstPagedStarted = true
                await withCheckedContinuation { cont in releaseFirstPaged = cont }
                // Stale page 1 snapshot captured before bridge:hidden auto-restored.
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden Bot")),\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.selectQuery(hub.client, query: SessionListQuery(legacy: true, text: "Act"), prefs: prefs)
        #expect(list.page?.paged == false)
        #expect(list.removed.map(\.id) == ["bridge:hidden"])

        // User clears search -> switches back to paged mode; while page 1 is in flight, bridge:hidden auto-restores
        // and GET /agents/hidden returns [] before page 1 lands.
        let switchingToPaged = Task {
            await list.selectQuery(hub.client, query: SessionListQuery(legacy: false), prefs: prefs)
        }
        try await wait { firstPagedStarted }

        restored = true
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client,
                          query: SessionListQuery(legacy: false), prefs: prefs)
        #expect(list.removed.isEmpty)

        releaseFirstPaged?.resume()
        await switchingToPaged.value

        #expect(list.page?.paged == true)
        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListReturningToViewResyncsMissedPrefsAndAutoRestoredHiddenSession() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var prefsJSON = #"{"pins":[],"view":{},"sections":[],"assign":{}}"#
        var restored = false
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs") { _ in Data(prefsJSON.utf8) }
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            restored ? Data(#"{"sessions":[]}"#.utf8)
                     : Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden Bot"))]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = restored ? 2 : 1
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if !restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden Bot")),\#(self.sessionJSON("bridge:active", title: "Active"))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        #expect(list.needsResyncOnAppear == false)
        await list.selectQuery(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.needsResyncOnAppear == true)
        #expect(list.removed.map(\.id) == ["bridge:hidden"])
        #expect(prefs.prefs.pins.isEmpty)

        // While the user is inside a session (view `.task` unsubscribed), another device pins a session and
        // bridge:hidden auto-restores without any live WS event reaching the list.
        prefsJSON = #"{"pins":["bridge:active"],"view":{},"sections":[],"assign":{}}"#
        restored = true

        // On return, `.task` sees `needsResyncOnAppear == true` and runs `handle(.all, ...)` before awaiting the stream.
        await list.handle(.all, api: hub.client, query: SessionListQuery(), prefs: prefs)

        #expect(prefs.prefs.pins == ["bridge:active"])
        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListHiddenRestoreWithConcurrentRemovalKeepingTotalUnchangedDuringInitialHiddenReadReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenStarted = false
        var restored = false
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenStarted = true
            await withCheckedContinuation { cont in releaseHidden = cont }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                // Total stays 2: bridge:hidden auto-restored while bridge:other left the query concurrently.
                return Data(#"{"total":2,"machine":{},"project":{},"group":{},"state":{"idle":2},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if !restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active", rank: 1_800_000_003_000))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r1","total":2}"#.utf8)
            }
            if req.query["since"] != nil {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored", rank: 1_800_000_004_000))],"remove":["bridge:other"],"has_more":false,"revision":"r2","total":2}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored", rank: 1_800_000_004_000)),\#(self.sessionJSON("bridge:active", title: "Active", rank: 1_800_000_003_000))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenStarted && list.page?.loaded == true }

        // bridge:hidden auto-restores with a newer rank while bridge:other leaves, keeping total == 2.
        restored = true
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)

        releaseHidden?.resume()
        await initial.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListImmediateAutoRestoreAfterHideReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        let sessionA = PersonalAgentSession(id: "bridge:a", source: "bridge", sessionKey: "a", provider: "muse",
                                            title: "Session A", canSend: true, unreadCount: 0, rankTimeMs: 1_800_000_002_000)
        var hiddenA = false
        var syncRemovedA = false
        var autoRestoredA = false

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("POST", APIClient.agentPath(sessionA.id) + "/hide") { _ in
            hiddenA = true
            return Data(#"{"ok":true,"hidden":true}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            // By the time pull's GET /agents/hidden runs, A has already auto-restored on the hub, so /hidden is empty.
            if hiddenA && syncRemovedA { autoRestoredA = true }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = (syncRemovedA && !autoRestoredA) ? 1 : 2
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(autoRestoredA ? 3 : (syncRemovedA ? 2 : 1))"}"#.utf8)
            }
            if req.query["since"] != nil {
                // Pull's synchronize removes A from page.rows before A auto-restores.
                syncRemovedA = true
                return Data(#"{"sessions":[],"remove":["bridge:a"],"has_more":false,"revision":"r2","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Session A", rank: 1_800_000_002_000)),\#(self.sessionJSON("bridge:b", title: "Session B", rank: 1_800_000_001_000))],"remove":[],"has_more":false,"revision":"r\#(autoRestoredA ? 3 : 1)","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.paged == true)
        #expect(list.page?.rows.map(\.id) == ["bridge:a", "bridge:b"])

        let pullTask = try await list.remove(sessionA, api: hub.client)
        await pullTask.value

        #expect(autoRestoredA == true)
        #expect(list.going.isEmpty)
        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:a") == true)
    }

    @Test func botsListAutoRestoreAfterHideWhenInitialHiddenReadFailedReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        let sessionA = PersonalAgentSession(id: "bridge:a", source: "bridge", sessionKey: "a", provider: "muse",
                                            title: "Session A", canSend: true, unreadCount: 0, rankTimeMs: 1_800_000_002_000)
        var failHidden = false
        var autoRestoredA = false

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("POST", APIClient.agentPath(sessionA.id) + "/hide") { _ in
            failHidden = true
            return Data(#"{"ok":true,"hidden":true}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            if failHidden { throw APIError(status: 502, message: "gateway down") }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = autoRestoredA ? 2 : 1
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(autoRestoredA ? 3 : 2)"}"#.utf8)
            }
            if req.query["since"] != nil {
                return Data(#"{"sessions":[],"remove":["bridge:a"],"has_more":false,"revision":"r2","total":1}"#.utf8)
            }
            if !autoRestoredA && failHidden {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:b", title: "Session B", rank: 1_800_000_001_000))],"remove":[],"has_more":false,"revision":"r2","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Session A", rank: 1_800_000_002_000)),\#(self.sessionJSON("bridge:b", title: "Session B", rank: 1_800_000_001_000))],"remove":[],"has_more":false,"revision":"r\#(autoRestoredA ? 3 : 1)","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        #expect(list.page?.rows.map(\.id) == ["bridge:a", "bridge:b"])

        // Hide A; pull's GET /agents/hidden fails with 502, leaving A out of page.rows and removed still empty.
        let pullTask = try await list.remove(sessionA, api: hub.client)
        await pullTask.value
        #expect(list.going.isEmpty)
        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id) == ["bridge:b"])

        // Hub recovers and A auto-restores: A's named event must refresh /agents/hidden and reload A into page.rows.
        failHidden = false
        autoRestoredA = true
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:a") == true)
    }

    @Test func botsListReturningAfterFailedHideConfirmationReloadsAutoRestoredSessionIntoPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        let sessionA = PersonalAgentSession(id: "bridge:a", source: "bridge", sessionKey: "a", provider: "muse",
                                            title: "Session A", canSend: true, unreadCount: 0, rankTimeMs: 1_800_000_002_000)
        var failHidden = false
        var autoRestoredA = false

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.on("POST", APIClient.agentPath(sessionA.id) + "/hide") { _ in
            failHidden = true
            return Data(#"{"ok":true,"hidden":true}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/hidden") { _ in
            if failHidden { throw APIError(status: 502, message: "gateway down") }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = autoRestoredA ? 2 : 1
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(autoRestoredA ? 3 : 2)"}"#.utf8)
            }
            if req.query["since"] != nil {
                return Data(#"{"sessions":[],"remove":["bridge:a"],"has_more":false,"revision":"r2","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Session A", rank: 1_800_000_002_000)),\#(self.sessionJSON("bridge:b", title: "Session B", rank: 1_800_000_001_000))],"remove":[],"has_more":false,"revision":"r\#(autoRestoredA ? 3 : 1)","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        await list.load(hub.client, query: SessionListQuery(), prefs: prefs)
        let pullTask = try await list.remove(sessionA, api: hub.client)
        await pullTask.value
        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id) == ["bridge:b"])

        // While navigated away (unsubscribed), hub recovers and A auto-restores without any live named event.
        // On return, `.task` sends `.all`: `removedBefore` includes pendingHideConfirmationIDs so page 1 reloads.
        failHidden = false
        autoRestoredA = true
        await list.handle(.all, api: hub.client, query: SessionListQuery(), prefs: prefs)

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:a") == true)
    }

    @Test func botsListNamedRestoreEventArrivingAfterInitialHiddenReadReturnedEmptyReloadsPagedRows() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenStarted = false
        var restored = false
        var hiddenCalls = 0
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenCalls += 1
            hiddenStarted = true
            await withCheckedContinuation { cont in releaseHidden = cont }
            // By the time /agents/hidden returns, bridge:hidden already auto-restored on the hub.
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = restored ? 2 : 1
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if !restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active", rank: 1_800_000_001_000))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored", rank: 1_800_000_002_000)),\#(self.sessionJSON("bridge:active", title: "Active", rank: 1_800_000_001_000))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenStarted && list.page?.loaded == true }

        // 1. Page 1 already loaded [active]. 2. bridge:hidden auto-restores. 3. /agents/hidden finishes returning [].
        restored = true
        releaseHidden?.resume()
        await initial.value
        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id) == ["bridge:active"])

        // 4. Named WS event arrives AFTER initial /agents/hidden completed: delta confirms bridge:hidden entering
        //    the window and reloads page 1 without extra /agents/hidden reads.
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.map(\.id).contains("bridge:hidden") == true }
        #expect(hiddenCalls == 1)
    }

    @Test func botsListMixedDeltaWithOffWindowPendingAndConcurrentAutoRestoreReloadsPageOne() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenStarted = false
        var restoredB = false
        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenStarted = true
            await withCheckedContinuation { cont in releaseHidden = cont }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = restoredB ? 4 : 3
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(restoredB ? 2 : 1)"}"#.utf8)
            }
            if req.query["cursor"] == "p2" {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:p2", title: "Page 2", rank: 1_800_000_002_000))],"remove":[],"has_more":true,"next_cursor":"p3","revision":"r1","total":3}"#.utf8)
            }
            if req.query["since"] != nil {
                // Mixed delta: unrelated older page-3 session A + newly auto-restored session B entering page 1.
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:p3", title: "Page 3 Updated", rank: 1_800_000_001_000)),\#(self.sessionJSON("bridge:hB", title: "Restored B", rank: 1_800_000_004_000))],"remove":[],"has_more":false,"revision":"r2","total":4}"#.utf8)
            }
            if restoredB {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hB", title: "Restored B", rank: 1_800_000_004_000)),\#(self.sessionJSON("bridge:active", title: "Active", rank: 1_800_000_003_000))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r2","total":4}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active", rank: 1_800_000_003_000))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r1","total":3}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenStarted && list.page?.loaded == true }
        await list.page?.next()

        // Named event is ONLY for unrelated page-3 session A, while the since delta also returns concurrently
        // auto-restored session B entering page 1: B must not be stranded in restorableOutsideIDs.
        restoredB = true
        await list.handle(PersonalAgentChange.from(["bridge:p3"]), api: hub.client, query: SessionListQuery(), prefs: prefs)

        releaseHidden?.resume()
        await initial.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hB") == true)
    }

    @Test func botsListReturningAfterCancelledInitialLoadResyncsAutoRestoredHiddenSession() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseFirstHidden: CheckedContinuation<Void, Never>?
        var firstHiddenStarted = false
        var hiddenCalls = 0
        var restored = false

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenCalls += 1
            if hiddenCalls == 1 {
                firstHiddenStarted = true
                await withCheckedContinuation { cont in releaseFirstHidden = cont }
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Hidden"))]}"#.utf8)
            }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                let count = restored ? 2 : 1
                return Data(#"{"total":\#(count),"machine":{},"project":{},"group":{},"state":{"idle":\#(count)},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if !restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:active", title: "Active", rank: 1_800_000_001_000))],"remove":[],"has_more":false,"revision":"r1","total":1}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored", rank: 1_800_000_002_000)),\#(self.sessionJSON("bridge:active", title: "Active", rank: 1_800_000_001_000))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { firstHiddenStarted && list.page?.loaded == true }

        // User leaves the list mid-initial-load (cancelling /hidden before metadataLoaded becomes true).
        initial.cancel()
        releaseFirstHidden?.resume()
        await initial.value
        #expect(list.page?.loaded == true)
        #expect(list.needsResyncOnAppear == true)

        // While away, bridge:hidden auto-restores. On return, `.task` sees `needsResyncOnAppear == true` and runs `.all`.
        restored = true
        await list.handle(.all, api: hub.client, query: SessionListQuery(), prefs: prefs)
        try await wait { list.page?.rows.map(\.id).contains("bridge:hidden") == true }
        #expect(list.removed.isEmpty)
    }

    @Test func botsListDeltaUpdatingLastRowRankStillDetectsConcurrentHiddenRestoreUsingWindowMinimum() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenStarted = false
        var restored = false

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenStarted = true
            await withCheckedContinuation { cont in releaseHidden = cont }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                // Total stays 3: bridge:hidden restores at rank 110 while bridge:other leaves.
                return Data(#"{"total":3,"machine":{},"project":{},"group":{},"state":{"idle":3},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if req.query["since"] != nil {
                // In-place delta bumps the last visible row (b2) from 80 -> 120, while bridge:hidden restores at 110
                // (below 120, above window minimum 100) and bridge:other leaves so total stays 3.
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:b2", title: "B2 Updated", rank: 120)),\#(self.sessionJSON("bridge:hidden", title: "Restored", rank: 110))],"remove":["bridge:other"],"has_more":false,"revision":"r2","total":3}"#.utf8)
            }
            if restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:b2", title: "B2 Updated", rank: 120)),\#(self.sessionJSON("bridge:hidden", title: "Restored", rank: 110)),\#(self.sessionJSON("bridge:b1", title: "B1", rank: 100))],"remove":[],"has_more":false,"revision":"r2","total":3}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:b1", title: "B1", rank: 100)),\#(self.sessionJSON("bridge:b2", title: "B2", rank: 80))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r1","total":3}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenStarted && list.page?.loaded == true }
        #expect(list.page?.rows.map(\.id) == ["bridge:b1", "bridge:b2"])

        restored = true
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        releaseHidden?.resume()
        await initial.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:hidden") == true)
    }

    @Test func botsListSameRankTieBreakerDetectsConcurrentHiddenRestoreMatchingServerOrder() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenStarted = false
        var restored = false

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenStarted = true
            await withCheckedContinuation { cont in releaseHidden = cont }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                // Total stays 2 while bridge:a restores at rank 100 and bridge:other leaves.
                return Data(#"{"total":2,"machine":{},"project":{},"group":{},"state":{"idle":2},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if req.query["since"] != nil {
                // Same rankTimeMs (100) as boundary bridge:b; server orders bridge:a before bridge:b by id ascending.
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Restored A", rank: 100))],"remove":["bridge:other"],"has_more":false,"revision":"r2","total":2}"#.utf8)
            }
            if restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:a", title: "Restored A", rank: 100)),\#(self.sessionJSON("bridge:b", title: "Boundary B", rank: 100))],"remove":[],"has_more":false,"revision":"r2","total":2}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:b", title: "Boundary B", rank: 100))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r1","total":2}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenStarted && list.page?.loaded == true }
        #expect(list.page?.rows.map(\.id) == ["bridge:b"])

        restored = true
        await list.handle(PersonalAgentChange.from(["bridge:a"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        releaseHidden?.resume()
        await initial.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id).contains("bridge:a") == true)
    }

    @Test func botsListRemovingBottomRowWhileHiddenSessionRestoresBetweenRanksReloadsPageOne() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenStarted = false
        var restored = false

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenStarted = true
            await withCheckedContinuation { cont in releaseHidden = cont }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                // Total stays 3: bottom loaded row (rank 100) is removed while bridge:hidden restores at rank 200.
                return Data(#"{"total":3,"machine":{},"project":{},"group":{},"state":{"idle":3},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if req.query["since"] != nil {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored", rank: 200))],"remove":["bridge:low"],"has_more":false,"revision":"r2","total":3}"#.utf8)
            }
            if restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:high", title: "High", rank: 300)),\#(self.sessionJSON("bridge:hidden", title: "Restored", rank: 200))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r2","total":3}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:high", title: "High", rank: 300)),\#(self.sessionJSON("bridge:low", title: "Low", rank: 100))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r1","total":3}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenStarted && list.page?.loaded == true }
        #expect(list.page?.rows.map(\.id) == ["bridge:high", "bridge:low"])

        restored = true
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        releaseHidden?.resume()
        await initial.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id) == ["bridge:high", "bridge:hidden"])
    }

    @Test func botsListRemovingBottomRowWhileHiddenSessionRestoresBelowOldBoundaryReloadsPageOne() async throws {
        let hub = FakeHub()
        let (prefs, cleanup) = isolatedPrefsStore()
        defer { cleanup() }

        var releaseHidden: CheckedContinuation<Void, Never>?
        var hiddenStarted = false
        var restored = false

        hub.on("GET", "/api/v1/agents", json: #"{"sources":[{"source":"bridge","enabled":true,"accounts":[{"accountId":"a1","provider":"muse"}]}]}"#)
        hub.on("GET", "/api/v1/agents/prefs", json: #"{"pins":[],"view":{},"sections":[],"assign":{}}"#)
        hub.onAsync("GET", "/api/v1/agents/hidden") { _ in
            hiddenStarted = true
            await withCheckedContinuation { cont in releaseHidden = cont }
            return Data(#"{"sessions":[]}"#.utf8)
        }
        hub.on("GET", "/api/v1/agents/sessions") { req in
            if req.query["counts"] == "1" {
                // Page 1 had [300, 100], page 2 has [50]; removing 100 while restoring 90 keeps total == 3.
                return Data(#"{"total":3,"machine":{},"project":{},"group":{},"state":{"idle":3},"revision":"r\#(restored ? 2 : 1)"}"#.utf8)
            }
            if req.query["cursor"] == "p2" {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:p2", title: "Page 2", rank: 50))],"remove":[],"has_more":false,"revision":"r1","total":3}"#.utf8)
            }
            if req.query["since"] != nil {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:hidden", title: "Restored 90", rank: 90))],"remove":["bridge:low"],"has_more":false,"revision":"r2","total":3}"#.utf8)
            }
            if restored {
                return Data(#"{"sessions":[\#(self.sessionJSON("bridge:high", title: "High", rank: 300)),\#(self.sessionJSON("bridge:hidden", title: "Restored 90", rank: 90))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r2","total":3}"#.utf8)
            }
            return Data(#"{"sessions":[\#(self.sessionJSON("bridge:high", title: "High", rank: 300)),\#(self.sessionJSON("bridge:low", title: "Low", rank: 100))],"remove":[],"has_more":true,"next_cursor":"p2","revision":"r1","total":3}"#.utf8)
        }

        let list = PersonalAgentListModel(waitForHints: {})
        let initial = Task { await list.load(hub.client, query: SessionListQuery(), prefs: prefs) }
        try await wait { hiddenStarted && list.page?.loaded == true }
        #expect(list.page?.rows.map(\.id) == ["bridge:high", "bridge:low"])

        restored = true
        await list.handle(PersonalAgentChange.from(["bridge:hidden"]), api: hub.client, query: SessionListQuery(), prefs: prefs)
        releaseHidden?.resume()
        await initial.value

        #expect(list.removed.isEmpty)
        #expect(list.page?.rows.map(\.id) == ["bridge:high", "bridge:hidden"])
    }

    private func wait(_ condition: () -> Bool) async throws {
        let deadline = ContinuousClock.now.advanced(by: .seconds(3))
        while !condition(), ContinuousClock.now < deadline { try await Task.sleep(for: .milliseconds(10)) }
        #expect(condition())
    }
}
