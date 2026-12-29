import Foundation
import Testing
@testable import Persona

private struct PersonalAgentPrefsEventTimeout: Error, CustomStringConvertible {
    let event: String
    var description: String { "Timed out waiting for \(event)" }
}

private func waitForPersonalAgentPrefsEvent(_ expected: String, in stream: AsyncStream<String>) async throws {
    try await waitForPersonalAgentPrefsEvents([expected], in: stream)
}

private func waitForPersonalAgentPrefsEvents(_ expected: Set<String>, in stream: AsyncStream<String>) async throws {
    try await withThrowingTaskGroup(of: Void.self) { group in
        group.addTask {
            var remaining = expected
            for await event in stream {
                remaining.remove(event)
                if remaining.isEmpty { return }
            }
            throw PersonalAgentPrefsEventTimeout(event: expected.sorted().joined(separator: ", ") + " (stream ended)")
        }
        group.addTask {
            try await Task.sleep(for: .seconds(2))
            throw PersonalAgentPrefsEventTimeout(event: expected.sorted().joined(separator: ", "))
        }
        _ = try await group.next()
        group.cancelAll()
    }
}

private actor PersonalAgentPrefsHub {
    private var stored: PersonalAgentPrefs
    private var refusePut = false
    private var refuseEveryPut = false
    private var cancelPut = false
    private var putStatus = 500
    private var getStatus: Int?
    private var holdGet = false
    private var holdPut = false
    private var markPut = false
    private var releaseHeldGet: AsyncStream<Void>.Continuation?
    private var releaseHeldPut: AsyncStream<Void>.Continuation?
    private let events: AsyncStream<String>.Continuation

    init(stored: PersonalAgentPrefs, getStatus: Int? = nil, events: AsyncStream<String>.Continuation) {
        self.stored = stored
        self.getStatus = getStatus
        self.events = events
    }

    func refuseNextPut(status: Int = 500) {
        putStatus = status
        refusePut = true
    }
    func refuseEveryPut(status: Int) {
        putStatus = status
        refusePut = true
        refuseEveryPut = true
    }
    func refuseGets(status: Int) { getStatus = status }
    func cancelNextPut() { cancelPut = true }
    func holdNextGet() { holdGet = true }
    func holdNextPut() { holdPut = true }
    func markNextPutResponse() { markPut = true }

    func releaseGet() {
        releaseHeldGet?.yield(())
        releaseHeldGet?.finish()
        releaseHeldGet = nil
    }
    func releasePut() {
        releaseHeldPut?.yield(())
        releaseHeldPut?.finish()
        releaseHeldPut = nil
    }

    func answer(_ request: LocalRequest) async throws -> Data {
        if request.method == "PUT" {
            let changed = try JSONDecoder().decode(PersonalAgentPrefs.self, from: request.body ?? Data())
            if holdPut {
                holdPut = false
                let gate = AsyncStream<Void>.makeStream()
                releaseHeldPut = gate.continuation
                events.yield("put-held")
                for await _ in gate.stream { break }
                releaseHeldPut = nil
            }
            if cancelPut {
                cancelPut = false
                events.yield("put-cancelled")
                throw CancellationError()
            }
            if refusePut {
                refusePut = refuseEveryPut
                events.yield("put-failed")
                throw APIError(status: putStatus, message: "offline")
            }
            stored = changed
            if markPut {
                stored.hidden = ["confirmed": 1]
                markPut = false
            }
            events.yield("PUT")
            return try JSONEncoder().encode(stored)
        }
        let snapshot = stored
        events.yield("GET")
        if holdGet {
            holdGet = false
            let gate = AsyncStream<Void>.makeStream()
            releaseHeldGet = gate.continuation
            events.yield("get-held")
            for await _ in gate.stream { break }
            releaseHeldGet = nil
        }
        if let getStatus { throw APIError(status: getStatus, message: "offline") }
        return try JSONEncoder().encode(snapshot)
    }
}

@MainActor
private func personalAgentPrefsFixture(stored: PersonalAgentPrefs = PersonalAgentPrefs(), getStatus: Int? = nil) -> (
    store: PersonalAgentPrefsStore, hub: PersonalAgentPrefsHub, api: APIClient,
    stream: AsyncStream<String>, events: AsyncStream<String>.Continuation, defaults: UserDefaults, name: String
) {
    let events = AsyncStream<String>.makeStream()
    let hub = PersonalAgentPrefsHub(stored: stored, getStatus: getStatus, events: events.continuation)
    let api = APIClient(config: ServerConfig(url: URL(string: "https://hub.invalid")!, token: "fixture"), transport: { try await hub.answer($0) })
    let name = "com.example.persona.prefs-tests." + UUID().uuidString
    let defaults = UserDefaults(suiteName: name)!
    return (PersonalAgentPrefsStore(defaults: defaults), hub, api, events.stream, events.continuation, defaults, name)
}

@MainActor struct PersonalAgentPrefsStoreTests {
    @Test func failedSaveRollsBackReportsAndReloads() async throws {
        var original = PersonalAgentPrefs()
        original.pins = ["before"]
        let f = personalAgentPrefsFixture(stored: original)
        defer { f.defaults.removePersistentDomain(forName: f.name) }
        await f.store.load(f.api)
        await f.hub.refuseNextPut()
        var reported = ""
        f.store.update(f.api, { $0.togglePin("after") }, onFailure: { reported = $0 })
        #expect(f.store.prefs.pins.contains("after"), "the edit is optimistic while the PUT is in flight")

        try await waitForPersonalAgentPrefsEvent("put-failed", in: f.stream)
        try await waitForPersonalAgentPrefsEvent("GET", in: f.stream)
        #expect(reported.contains("offline"))
        #expect(f.store.prefs == original, "a failed save restores the hub-backed value instead of looking saved")
        f.events.finish()
    }

    @Test func aStaleReadDoesNotOverwriteANewerEdit() async throws {
        let f = personalAgentPrefsFixture()
        defer { f.defaults.removePersistentDomain(forName: f.name) }
        await f.store.load(f.api)
        await f.hub.holdNextGet()
        await f.hub.holdNextPut()

        let staleRead = Task { await f.store.load(f.api) }
        try await waitForPersonalAgentPrefsEvent("get-held", in: f.stream)
        f.store.update(f.api, { $0.togglePin("new") })
        try await waitForPersonalAgentPrefsEvent("put-held", in: f.stream)
        await f.hub.releaseGet()
        await staleRead.value
        #expect(f.store.prefs.pins == ["new"], "a GET that began before the edit must not erase its optimistic value")
        await f.hub.releasePut()
        try await waitForPersonalAgentPrefsEvent("PUT", in: f.stream)
        f.events.finish()
    }

    @Test func aReadStartedDuringASaveCannotReturnBeforeThatSave() async throws {
        let f = personalAgentPrefsFixture()
        defer { f.defaults.removePersistentDomain(forName: f.name) }
        await f.store.load(f.api)
        await f.hub.holdNextPut()
        await f.hub.holdNextGet()
        await f.hub.markNextPutResponse()
        f.store.update(f.api, { $0.togglePin("new") })
        try await waitForPersonalAgentPrefsEvent("put-held", in: f.stream)
        let read = Task { await f.store.load(f.api) }
        let release = Task {
            try? await Task.sleep(for: .milliseconds(50))
            await f.hub.releasePut()
        }
        await release.value
        try await waitForPersonalAgentPrefsEvents(["PUT", "get-held"], in: f.stream)
        try await waitForRefreshTest { f.store.prefs.hidden?["confirmed"] == 1 }
        await f.hub.releaseGet()
        await read.value
        #expect(f.store.prefs.pins == ["new"])
        #expect(f.store.prefs.hidden?["confirmed"] == 1, "the read must not replace the confirmed save with its older snapshot")
        f.events.finish()
    }

    @Test func savesReachTheHubInEditOrder() async throws {
        let f = personalAgentPrefsFixture()
        defer { f.defaults.removePersistentDomain(forName: f.name) }
        await f.store.load(f.api)
        await f.hub.holdNextPut()
        f.store.update(f.api, { $0.togglePin("first") })
        try await waitForPersonalAgentPrefsEvent("put-held", in: f.stream)
        f.store.update(f.api, { $0.togglePin("second") })
        let release = Task {
            try? await Task.sleep(for: .milliseconds(50))
            await f.hub.releasePut()
        }
        await release.value
        try await waitForPersonalAgentPrefsEvent("PUT", in: f.stream)
        try await waitForPersonalAgentPrefsEvent("PUT", in: f.stream)
        await f.store.load(f.api)
        #expect(f.store.prefs.pins == ["second", "first"], "an older full snapshot must not be the last write the hub stores")
        f.events.finish()
    }

    @Test func consecutiveFailuresRestoreTheLastConfirmedValueEvenWhenReloadFails() async throws {
        var original = PersonalAgentPrefs()
        original.pins = ["before"]
        let f = personalAgentPrefsFixture(stored: original)
        defer { f.defaults.removePersistentDomain(forName: f.name) }
        await f.store.load(f.api)
        await f.hub.refuseEveryPut(status: 500)
        await f.hub.refuseGets(status: 500)
        var reports: [String] = []
        f.store.update(f.api, { $0.view.group = AgentGroupBy.none.rawValue }, onFailure: { _ in reports.append("first") })
        f.store.update(f.api, { $0.view.sort = AgentSortBy.name.rawValue }, onFailure: { _ in
            reports.append("second")
            f.events.yield("reported-second")
        })
        try await waitForPersonalAgentPrefsEvent("reported-second", in: f.stream)
        try await waitForPersonalAgentPrefsEvent("GET", in: f.stream)
        #expect(reports == ["second"], "the superseded PUT neither rolls back nor reports over the latest failure")
        #expect(f.store.prefs == original, "no unsaved edit remains even when the recovery GET is unavailable")
        f.events.finish()
    }

    @Test func anOlderFailureDoesNotRollBackANewerEdit() async throws {
        let f = personalAgentPrefsFixture()
        defer { f.defaults.removePersistentDomain(forName: f.name) }
        await f.store.load(f.api)
        await f.hub.refuseNextPut()
        await f.hub.markNextPutResponse()
        var reports: [String] = []
        f.store.update(f.api, { $0.view.group = AgentGroupBy.none.rawValue }, onFailure: { _ in reports.append("first") })
        f.store.update(f.api, { $0.view.sort = AgentSortBy.name.rawValue }, onFailure: { _ in reports.append("second") })
        try await waitForPersonalAgentPrefsEvent("PUT", in: f.stream)
        try await waitForRefreshTest { f.store.prefs.hidden?["confirmed"] == 1 }
        #expect(reports.isEmpty, "the newer full snapshot includes the earlier edit, so its older failure is superseded")
        #expect(f.store.prefs.view.groupBy == .none)
        #expect(f.store.prefs.view.sortBy == .name)
        f.events.finish()
    }

    @Test func cancellationRollsBackWithoutReportingAFailure() async throws {
        var original = PersonalAgentPrefs()
        original.pins = ["before"]
        let f = personalAgentPrefsFixture(stored: original)
        defer { f.defaults.removePersistentDomain(forName: f.name) }
        await f.store.load(f.api)
        await f.hub.cancelNextPut()
        var reported = ""
        f.store.update(f.api, { $0.togglePin("after") }, onFailure: { reported = $0 })
        try await waitForPersonalAgentPrefsEvent("put-cancelled", in: f.stream)
        try await waitForPersonalAgentPrefsEvent("GET", in: f.stream)
        #expect(reported.isEmpty)
        #expect(f.store.prefs == original)
        f.events.finish()
    }

    @Test func anOlderMissingEndpointDoesNotDisableANewerSave() async throws {
        let f = personalAgentPrefsFixture()
        defer { f.defaults.removePersistentDomain(forName: f.name) }
        await f.hub.refuseNextPut(status: 404)
        f.store.update(f.api, { $0.togglePin("first") })
        f.store.update(f.api, { $0.togglePin("second") })
        try await waitForPersonalAgentPrefsEvent("put-failed", in: f.stream)
        try await waitForPersonalAgentPrefsEvent("PUT", in: f.stream)
        await f.hub.refuseGets(status: 500)
        await f.store.load(f.api) // a failed read is a barrier that cannot re-enable hub-backed saves
        f.store.update(f.api, { $0.togglePin("third") })
        try await waitForPersonalAgentPrefsEvent("PUT", in: f.stream)
        f.events.finish()
    }

    @Test(arguments: [404, 405]) func anOlderHubKeepsLocalPreferences(status: Int) async throws {
        let f = personalAgentPrefsFixture(getStatus: status)
        defer { f.defaults.removePersistentDomain(forName: f.name) }
        await f.hub.refuseEveryPut(status: status)
        var reported = ""
        f.store.update(f.api, { $0.togglePin("local") }, onFailure: { reported = $0 })
        try await waitForPersonalAgentPrefsEvent("put-failed", in: f.stream)
        await f.store.load(f.api)
        #expect(reported.isEmpty, "an older hub has no save failure: its preferences are intentionally local")
        #expect(f.store.prefs.pins == ["local"])
        f.events.finish()
    }

    @Test func aSlowerEarlierReadDoesNotOverwriteANewerRead() async throws {
        let hub = FakeHub()
        var releaseFirst: CheckedContinuation<Void, Never>?
        var firstStarted = false
        var calls = 0
        hub.onAsync("GET", "/api/v1/agents/prefs") { _ in
            calls += 1
            if calls == 1 {
                firstStarted = true
                await withCheckedContinuation { cont in releaseFirst = cont }
                return Data(#"{"pins":["stale"],"view":{},"sections":[],"assign":{}}"#.utf8)
            }
            return Data(#"{"pins":["fresh"],"view":{},"sections":[],"assign":{}}"#.utf8)
        }
        let name = "com.example.persona.prefs-order." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        let store = PersonalAgentPrefsStore(defaults: defaults)

        let slow = Task { await store.load(hub.client) }
        try await waitForRefreshTest { firstStarted }
        await store.load(hub.client)
        #expect(store.prefs.pins == ["fresh"])

        releaseFirst?.resume()
        await slow.value
        #expect(store.prefs.pins == ["fresh"], "an older in-flight GET must not overwrite a newer GET")
    }

    @Test func switchingHubAndCancellingReadDropStaleResponses() async throws {
        let hubA = FakeHub(url: "https://hub-a.invalid")
        let hubB = FakeHub(url: "https://hub-b.invalid")
        var releaseA: CheckedContinuation<Void, Never>?
        var aStarted = false
        hubA.onAsync("GET", "/api/v1/agents/prefs") { _ in
            aStarted = true
            await withCheckedContinuation { cont in releaseA = cont }
            return Data(#"{"pins":["hubA"],"view":{},"sections":[],"assign":{}}"#.utf8)
        }
        hubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["hubB"],"view":{},"sections":[],"assign":{}}"#)

        let name = "com.example.persona.prefs-hub." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        let store = PersonalAgentPrefsStore(defaults: defaults)

        let loadA = Task { await store.load(hubA.client) }
        try await waitForRefreshTest { aStarted }
        await store.load(hubB.client)
        #expect(store.prefs.pins == ["hubB"])

        releaseA?.resume()
        await loadA.value
        #expect(store.prefs.pins == ["hubB"], "a late response from hub A must not overwrite hub B")

        // A cancelled read must not overwrite prefs when its transport finishes.
        var releaseCancelled: CheckedContinuation<Void, Never>?
        var cancelledStarted = false
        hubB.onAsync("GET", "/api/v1/agents/prefs") { _ in
            cancelledStarted = true
            await withCheckedContinuation { cont in releaseCancelled = cont }
            return Data(#"{"pins":["cancelled"],"view":{},"sections":[],"assign":{}}"#.utf8)
        }
        let cancelled = Task { await store.load(hubB.client) }
        try await waitForRefreshTest { cancelledStarted }
        cancelled.cancel()
        releaseCancelled?.resume()
        await cancelled.value
        #expect(store.prefs.pins == ["hubB"])
    }

    @Test func editAfterHubSwitchBeforeTargetLoadsDoesNotOverwriteTargetHub() async throws {
        let hubA = FakeHub(url: "https://hub-a-switch.invalid")
        let hubB = FakeHub(url: "https://hub-b-switch.invalid")
        var releaseB: CheckedContinuation<Void, Never>?
        var bStarted = false
        var bPutCount = 0

        hubA.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["hubA"],"view":{},"sections":[],"assign":{}}"#)
        hubB.onAsync("GET", "/api/v1/agents/prefs") { _ in
            bStarted = true
            await withCheckedContinuation { cont in releaseB = cont }
            return Data(#"{"pins":["hubB"],"view":{},"sections":[],"assign":{}}"#.utf8)
        }
        hubB.on("PUT", "/api/v1/agents/prefs") { req in
            bPutCount += 1
            return req.body ?? Data(#"{"pins":[],"view":{},"sections":[],"assign":{}}"#.utf8)
        }

        let name = "com.example.persona.prefs-switch-guard." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        let store = PersonalAgentPrefsStore(defaults: defaults)

        await store.load(hubA.client)
        #expect(store.prefs.pins == ["hubA"])

        // Switch to Hub B while its initial GET is still in flight: editing on Hub B must NOT PUT Hub A's snapshot
        // to Hub B and must NOT invalidate Hub B's in-flight GET.
        let loadB = Task { await store.load(hubB.client) }
        try await waitForRefreshTest { bStarted }
        #expect(store.prefs.pins.isEmpty)
        store.update(hubB.client, { $0.togglePin("from-lark") })
        #expect(bPutCount == 0)

        releaseB?.resume()
        await loadB.value
        #expect(bPutCount == 0)
        #expect(store.prefs.pins == ["hubB"], "Hub B's delayed initial GET must still apply after blocked pre-load edit")

        // Switch to a third hub whose initial GET fails: editing must still not PUT Hub B's snapshot to Hub C.
        let hubC = FakeHub(url: "https://hub-c-switch.invalid")
        var cPutCount = 0
        hubC.on("GET", "/api/v1/agents/prefs") { _ in throw APIError(status: 502, message: "offline") }
        hubC.on("PUT", "/api/v1/agents/prefs") { req in
            cPutCount += 1
            return req.body ?? Data(#"{"pins":[],"view":{},"sections":[],"assign":{}}"#.utf8)
        }
        await store.load(hubC.client)
        store.update(hubC.client, { $0.togglePin("should-not-write") })
        #expect(cPutCount == 0)
        #expect(store.prefs.pins.isEmpty)

        // Rapid A -> B -> A switch: returning to Hub A while Hub A's fresh GET is still in flight (or failed)
        // must NOT PUT empty prefs back onto Hub A or invalidate Hub A's reload.
        var aPutCount = 0
        var releaseA2: CheckedContinuation<Void, Never>?
        var a2Started = false
        var failA = false
        hubA.onAsync("GET", "/api/v1/agents/prefs") { _ in
            a2Started = true
            if failA { throw APIError(status: 502, message: "offline") }
            await withCheckedContinuation { cont in releaseA2 = cont }
            return Data(#"{"pins":["hubA"],"view":{},"sections":[],"assign":{}}"#.utf8)
        }
        hubA.on("PUT", "/api/v1/agents/prefs") { req in
            aPutCount += 1
            return req.body ?? Data(#"{"pins":[],"view":{},"sections":[],"assign":{}}"#.utf8)
        }

        let reloadA = Task { await store.load(hubA.client) }
        try await waitForRefreshTest { a2Started }
        #expect(store.prefs.pins.isEmpty)
        store.update(hubA.client, { $0.togglePin("premature-on-return") })
        #expect(aPutCount == 0)

        releaseA2?.resume()
        await reloadA.value
        #expect(aPutCount == 0)
        #expect(store.prefs.pins == ["hubA"], "returning to Hub A must wait for its reload before accepting edits")

        // A -> C (failed) -> A (failed): edit on A must still be blocked while A's reload failed.
        await store.load(hubC.client)
        failA = true
        await store.load(hubA.client)
        store.update(hubA.client, { $0.togglePin("premature-after-failure") })
        #expect(aPutCount == 0)
        #expect(store.prefs.pins.isEmpty)
    }

    @Test func roundTripHubSwitchWaitsForInFlightPutBeforeReloadingOriginalHub() async throws {
        let hubA = FakeHub(url: "https://hub-a-put.invalid")
        let hubB = FakeHub(url: "https://hub-b-put.invalid")
        var storedA = PersonalAgentPrefs()
        var releaseFirstPut: CheckedContinuation<Void, Never>?
        var firstPutStarted = false
        var putCount = 0

        hubA.on("GET", "/api/v1/agents/prefs") { _ in
            try JSONEncoder().encode(storedA)
        }
        hubA.onAsync("PUT", "/api/v1/agents/prefs") { req in
            putCount += 1
            let incoming = try JSONDecoder().decode(PersonalAgentPrefs.self, from: req.body ?? Data())
            if putCount == 1 {
                firstPutStarted = true
                await withCheckedContinuation { cont in releaseFirstPut = cont }
            }
            storedA = incoming
            return try JSONEncoder().encode(storedA)
        }
        hubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["hubB"],"view":{},"sections":[],"assign":{}}"#)

        let name = "com.example.persona.prefs-put-roundtrip." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        let store = PersonalAgentPrefsStore(defaults: defaults)

        await store.load(hubA.client)
        store.update(hubA.client, { $0.togglePin("X") })
        try await waitForRefreshTest { firstPutStarted }

        // Switch to Hub B (loads immediately without waiting for Hub A's in-flight PUT), then switch back to Hub A.
        await store.load(hubB.client)
        #expect(store.prefs.pins == ["hubB"])

        let reloadA = Task { await store.load(hubA.client) }
        // Give reloadA a turn to await Hub A's in-flight PUT before releasing it.
        await Task.yield()
        releaseFirstPut?.resume()
        await reloadA.value
        #expect(store.prefs.pins == ["X"])

        // Subsequent edit on Hub A must include X rather than overwriting it.
        store.update(hubA.client, { $0.togglePin("Y") })
        try await waitForRefreshTest { putCount == 2 }
        #expect(Set(storedA.pins) == ["X", "Y"])
    }

    @Test func editForOtherHubBeforeInitialLoadConfirmsDoesNotWriteToOtherHub() async throws {
        let hubA = FakeHub(url: "https://hub-a-unconfirmed.invalid")
        let hubB = FakeHub(url: "https://hub-b-unconfirmed.invalid")
        var bPutCount = 0

        hubA.on("GET", "/api/v1/agents/prefs") { _ in throw APIError(status: 502, message: "offline") }
        hubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["hubB"],"view":{},"sections":[],"assign":{}}"#)
        hubB.on("PUT", "/api/v1/agents/prefs") { req in
            bPutCount += 1
            return req.body ?? Data()
        }

        let name = "com.example.persona.prefs-unconfirmed-other." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        var cached = PersonalAgentPrefs()
        cached.pins = ["stale-cache"]
        if let data = try? JSONEncoder().encode(cached) {
            NativeStateMigration.writePrefs(data, defaults: defaults)
        }
        let store = PersonalAgentPrefsStore(defaults: defaults)

        // First load on Hub A fails (activeHub == A, confirmedHub == nil), then direct edit targets Hub B.
        await store.load(hubA.client)
        store.update(hubB.client, { $0.togglePin("from-other") })
        try await waitForRefreshTest { store.prefs.pins == ["hubB"] }
        #expect(bPutCount == 0, "must not PUT cached/Hub A prefs onto Hub B before Hub B loads")
    }

    @Test func legacyHubLocalPreferencesSurviveHubSwitchRoundTrip() async throws {
        let legacyHubA = FakeHub(url: "https://legacy-hub-a.invalid")
        let modernHubB = FakeHub(url: "https://modern-hub-b.invalid")

        legacyHubA.on("GET", "/api/v1/agents/prefs") { _ in throw APIError(status: 404, message: "not found") }
        legacyHubA.on("PUT", "/api/v1/agents/prefs") { _ in throw APIError(status: 404, message: "not found") }
        modernHubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["hubB"],"view":{},"sections":[],"assign":{}}"#)

        let name = "com.example.persona.prefs-legacy-roundtrip." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        let store = PersonalAgentPrefsStore(defaults: defaults)

        await store.load(legacyHubA.client)
        store.update(legacyHubA.client, {
            $0.togglePin("local-a")
            $0.view.sort = AgentSortBy.name.rawValue
        })
        #expect(store.prefs.pins == ["local-a"])
        #expect(store.prefs.view.sortBy == .name)

        // Switch to modern Hub B, then return to legacy Hub A: A's local prefs must be restored.
        await store.load(modernHubB.client)
        #expect(store.prefs.pins == ["hubB"])

        await store.load(legacyHubA.client)
        #expect(store.prefs.pins == ["local-a"])
        #expect(store.prefs.view.sortBy == .name)
    }

    @Test func editAfterFailedHubSwitchLoadReportsFailureRetriesLoadAndRecovers() async throws {
        let hubA = FakeHub(url: "https://hub-a-recover.invalid")
        let hubB = FakeHub(url: "https://hub-b-recover.invalid")
        var failB = true
        var storedB = PersonalAgentPrefs()
        storedB.pins = ["existing-b"]
        var bPutCount = 0

        hubA.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["hubA"],"view":{},"sections":[],"assign":{}}"#)
        hubB.on("GET", "/api/v1/agents/prefs") { _ in
            if failB { throw APIError(status: 502, message: "offline") }
            return try JSONEncoder().encode(storedB)
        }
        hubB.on("PUT", "/api/v1/agents/prefs") { req in
            bPutCount += 1
            storedB = try JSONDecoder().decode(PersonalAgentPrefs.self, from: req.body ?? Data())
            return try JSONEncoder().encode(storedB)
        }

        let name = "com.example.persona.prefs-recover-switch." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        let store = PersonalAgentPrefsStore(defaults: defaults)

        await store.load(hubA.client)
        #expect(store.prefs.pins == ["hubA"])

        // Switch to Hub B while Hub B is returning 502.
        await store.load(hubB.client)
        #expect(store.prefs.pins.isEmpty)

        // Hub B recovers, then user tries to edit: edit must NOT PUT empty snapshot, must report failure,
        // AND must trigger a recovery GET so Hub B's prefs load and subsequent edits succeed.
        failB = false
        var reported = ""
        store.update(hubB.client, { $0.togglePin("new-b") }, onFailure: { reported = $0 })
        #expect(!reported.isEmpty)
        #expect(bPutCount == 0)

        try await waitForRefreshTest { store.prefs.pins == ["existing-b"] }

        // Now that Hub B is confirmed, user's retry edit saves both existing-b and new-b.
        store.update(hubB.client, { $0.togglePin("new-b") })
        try await waitForRefreshTest { bPutCount == 1 }
        #expect(Set(storedB.pins) == ["existing-b", "new-b"])
    }

    @Test func restartWithPreviousHubCacheDoesNotOverwriteNewHubBeforeTargetLoads() async throws {
        let hubA = FakeHub(url: "https://hub-a-restart.invalid")
        let hubB = FakeHub(url: "https://hub-b-restart.invalid")
        var storedB = PersonalAgentPrefs()
        storedB.pins = ["hubB-server"]
        var failB = true
        var bPutCount = 0

        hubA.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["hubA-cached"],"view":{},"sections":[],"assign":{}}"#)
        hubB.on("GET", "/api/v1/agents/prefs") { _ in
            if failB { throw APIError(status: 502, message: "offline") }
            return try JSONEncoder().encode(storedB)
        }
        hubB.on("PUT", "/api/v1/agents/prefs") { req in
            bPutCount += 1
            storedB = try JSONDecoder().decode(PersonalAgentPrefs.self, from: req.body ?? Data())
            return try JSONEncoder().encode(storedB)
        }

        let name = "com.example.persona.prefs-restart." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }

        // Session 1 loads Hub A and caches Hub A's prefs + owner in UserDefaults.
        let beforeRestart = PersonalAgentPrefsStore(defaults: defaults)
        await beforeRestart.load(hubA.client)
        #expect(beforeRestart.prefs.pins == ["hubA-cached"])

        // Session 2 (after restart) connects first to Hub B whose initial GET fails: editing on Hub B must NOT
        // write Hub A's cached prefs onto Hub B.
        let afterRestart = PersonalAgentPrefsStore(defaults: defaults)
        await afterRestart.load(hubB.client)
        #expect(afterRestart.prefs.pins.isEmpty)

        var reported = ""
        afterRestart.update(hubB.client, { $0.togglePin("new-on-b") }, onFailure: { reported = $0 })
        #expect(!reported.isEmpty)
        #expect(bPutCount == 0)

        // Once Hub B recovers, editing triggers recovery GET and loads Hub B's authoritative prefs without clobbering.
        failB = false
        afterRestart.update(hubB.client, { $0.togglePin("new-on-b") })
        try await waitForRefreshTest { afterRestart.prefs.pins == ["hubB-server"] }
        #expect(bPutCount == 0)
    }

    @Test func staleGenerationReadDoesNotBlockRecoveryAfterReturningToOriginalHub() async throws {
        let hubA = FakeHub(url: "https://hub-a-stale-gen.invalid")
        let hubB = FakeHub(url: "https://hub-b-stale-gen.invalid")
        var releaseFirstA: CheckedContinuation<Void, Never>?
        var firstAStarted = false
        var aGetCalls = 0
        var failSecondA = true

        hubA.onAsync("GET", "/api/v1/agents/prefs") { _ in
            aGetCalls += 1
            if aGetCalls == 1 {
                firstAStarted = true
                await withCheckedContinuation { cont in releaseFirstA = cont }
                return Data(#"{"pins":["stale-gen-a"],"view":{},"sections":[],"assign":{}}"#.utf8)
            }
            if aGetCalls == 2 && failSecondA {
                throw APIError(status: 502, message: "offline")
            }
            return Data(#"{"pins":["recovered-a"],"view":{},"sections":[],"assign":{}}"#.utf8)
        }
        hubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["hubB"],"view":{},"sections":[],"assign":{}}"#)

        let name = "com.example.persona.prefs-stale-gen-recover." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        let store = PersonalAgentPrefsStore(defaults: defaults)

        // Start a slow read on Hub A (gen 0), switch to Hub B (gen 1), switch back to Hub A (gen 2) whose read fails.
        let slowA = Task { await store.load(hubA.client) }
        try await waitForRefreshTest { firstAStarted }

        await store.load(hubB.client)
        #expect(store.prefs.pins == ["hubB"])

        await store.load(hubA.client)
        #expect(store.prefs.pins.isEmpty)

        // While slowA (gen 0) is STILL in flight, an edit on Hub A (gen 2) must still start recovery GET #3.
        failSecondA = false
        store.update(hubA.client, { $0.togglePin("retry") })
        try await waitForRefreshTest { store.prefs.pins == ["recovered-a"] }
        #expect(aGetCalls == 3)

        releaseFirstA?.resume()
        await slowA.value
        #expect(store.prefs.pins == ["recovered-a"])
    }

    @Test func legacyHubMigratesPreUpgradeUnownedCacheAndPersistsAcrossRestart() async throws {
        let legacyHubA = FakeHub(url: "https://legacy-upgrade-a.invalid")
        let modernHubB = FakeHub(url: "https://modern-upgrade-b.invalid")
        legacyHubA.on("GET", "/api/v1/agents/prefs") { _ in throw APIError(status: 404, message: "not found") }
        legacyHubA.on("PUT", "/api/v1/agents/prefs") { _ in throw APIError(status: 404, message: "not found") }
        modernHubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["hubB"],"view":{},"sections":[],"assign":{}}"#)

        let name = "com.example.persona.prefs-legacy-upgrade." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }

        // Simulate pre-upgrade disk cache with no stored owner key.
        var preUpgrade = PersonalAgentPrefs()
        preUpgrade.pins = ["pre-upgrade-pin"]
        preUpgrade.view.sort = AgentSortBy.name.rawValue
        if let data = try? JSONEncoder().encode(preUpgrade) {
            NativeStateMigration.writePrefs(data, defaults: defaults)
        }

        // After upgrade, connecting to legacy 404 hub A migrates and preserves pre-upgrade local prefs.
        let store1 = PersonalAgentPrefsStore(defaults: defaults)
        await store1.load(legacyHubA.client)
        #expect(store1.prefs.pins == ["pre-upgrade-pin"])
        #expect(store1.prefs.view.sortBy == .name)

        // Switch to modern hub B, then restart the app and return to legacy hub A: local prefs survive restart.
        await store1.load(modernHubB.client)
        #expect(store1.prefs.pins == ["hubB"])

        let store2 = PersonalAgentPrefsStore(defaults: defaults)
        await store2.load(legacyHubA.client)
        #expect(store2.prefs.pins == ["pre-upgrade-pin"])
        #expect(store2.prefs.view.sortBy == .name)
    }

    @Test func freshInstallEditDuringDelayedInitialLoadDoesNotOverwriteServerPrefs() async throws {
        let hub = FakeHub(url: "https://fresh-install-hub.invalid")
        var releaseGet: CheckedContinuation<Void, Never>?
        var getStarted = false
        var putCount = 0

        hub.onAsync("GET", "/api/v1/agents/prefs") { _ in
            getStarted = true
            await withCheckedContinuation { cont in releaseGet = cont }
            return Data(#"{"pins":["from-other-device"],"view":{"sort":"name"},"sections":[],"assign":{}}"#.utf8)
        }
        hub.on("PUT", "/api/v1/agents/prefs") { req in
            putCount += 1
            return req.body ?? Data()
        }

        let name = "com.example.persona.prefs-fresh-install." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        let store = PersonalAgentPrefsStore(defaults: defaults)

        let initialLoad = Task { await store.load(hub.client) }
        try await waitForRefreshTest { getStarted }

        var reported = ""
        store.update(hub.client, { $0.togglePin("premature-pin") }, onFailure: { reported = $0 })
        #expect(!reported.isEmpty)
        #expect(putCount == 0)

        releaseGet?.resume()
        await initialLoad.value
        #expect(putCount == 0)
        #expect(store.prefs.pins == ["from-other-device"])
        #expect(store.prefs.view.sortBy == .name)
    }

    @Test func upgradeConnectingToModernHubFirstStillMigratesLegacyHubAfterRestart() async throws {
        let modernHubB = FakeHub(url: "https://modern-first-b.invalid")
        let legacyHubA = FakeHub(url: "https://legacy-second-a.invalid")
        modernHubB.on("GET", "/api/v1/agents/prefs", json: #"{"pins":["hubB"],"view":{},"sections":[],"assign":{}}"#)
        legacyHubA.on("GET", "/api/v1/agents/prefs") { _ in throw APIError(status: 404, message: "not found") }
        legacyHubA.on("PUT", "/api/v1/agents/prefs") { _ in throw APIError(status: 404, message: "not found") }

        let name = "com.example.persona.prefs-modern-first-legacy-second." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }

        // Pre-upgrade disk cache with no owner key.
        var preUpgrade = PersonalAgentPrefs()
        preUpgrade.pins = ["legacy-pin"]
        preUpgrade.view.sort = AgentSortBy.name.rawValue
        if let data = try? JSONEncoder().encode(preUpgrade) {
            NativeStateMigration.writePrefs(data, defaults: defaults)
        }

        // First launch after upgrade connects to modern Hub B first.
        let store1 = PersonalAgentPrefsStore(defaults: defaults)
        await store1.load(modernHubB.client)
        #expect(store1.prefs.pins == ["hubB"])

        // App restarts, then connects to legacy 404 Hub A: pre-upgrade local prefs are still migrated and restored.
        let store2 = PersonalAgentPrefsStore(defaults: defaults)
        await store2.load(legacyHubA.client)
        #expect(store2.prefs.pins == ["legacy-pin"])
        #expect(store2.prefs.view.sortBy == .name)
    }

    @Test func sameHubRestartEditDuringDelayedInitialLoadDoesNotOverwriteRemoteChanges() async throws {
        let hubA = FakeHub(url: "https://same-hub-restart.invalid")
        var storedA = PersonalAgentPrefs()
        storedA.pins = ["X"]
        var releaseSecondGet: CheckedContinuation<Void, Never>?
        var secondGetStarted = false
        var getCalls = 0
        var putCount = 0

        hubA.onAsync("GET", "/api/v1/agents/prefs") { _ in
            getCalls += 1
            if getCalls == 2 {
                secondGetStarted = true
                await withCheckedContinuation { cont in releaseSecondGet = cont }
            }
            return try JSONEncoder().encode(storedA)
        }
        hubA.on("PUT", "/api/v1/agents/prefs") { req in
            putCount += 1
            storedA = try JSONDecoder().decode(PersonalAgentPrefs.self, from: req.body ?? Data())
            return try JSONEncoder().encode(storedA)
        }

        let name = "com.example.persona.prefs-same-hub-restart." + UUID().uuidString
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }

        // Session 1 caches [X] for Hub A.
        let beforeRestart = PersonalAgentPrefsStore(defaults: defaults)
        await beforeRestart.load(hubA.client)
        #expect(beforeRestart.prefs.pins == ["X"])

        // While app is closed, another device adds Y on Hub A.
        storedA.pins = ["X", "Y"]

        // Session 2 restarts on the SAME Hub A: cached [X] displays immediately, but an edit while the initial GET
        // is still in flight must wait for server confirmation instead of PUTting [X, Z] and clobbering Y.
        let afterRestart = PersonalAgentPrefsStore(defaults: defaults)
        #expect(afterRestart.prefs.pins == ["X"])

        let initialLoad = Task { await afterRestart.load(hubA.client) }
        try await waitForRefreshTest { secondGetStarted }

        var reported = ""
        afterRestart.update(hubA.client, { $0.togglePin("Z") }, onFailure: { reported = $0 })
        #expect(!reported.isEmpty)
        #expect(putCount == 0)

        releaseSecondGet?.resume()
        await initialLoad.value
        #expect(putCount == 0)
        #expect(afterRestart.prefs.pins == ["X", "Y"])

        // Once confirmed, editing Z saves [Z, X, Y] without losing Y.
        afterRestart.update(hubA.client, { $0.togglePin("Z") })
        try await waitForRefreshTest { putCount == 1 }
        #expect(Set(storedA.pins) == ["X", "Y", "Z"])
    }
}
