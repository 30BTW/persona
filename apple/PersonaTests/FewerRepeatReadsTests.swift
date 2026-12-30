import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Lists that rarely change are read again only when stale (#41159): the extensions' declarations, the extension list,
/// the top bar's launcher models, and the direction tree after a burst of pushes.
@MainActor @Suite(.serialized)
struct FewerRepeatReadsTests {
    @MainActor private final class ManualTime {
        var now = ContinuousClock.now
        var sleepers: [(at: ContinuousClock.Instant, wake: CheckedContinuation<Void, Never>)] = []

        func sleep(until at: ContinuousClock.Instant) async {
            await withCheckedContinuation { sleepers.append((at, $0)) }
        }

        func advance(_ by: Duration) {
            now += by
            let due = sleepers.filter { $0.at <= now }
            sleepers.removeAll { $0.at <= now }
            for sleeper in due { sleeper.wake.resume() }
        }
    }

    @MainActor private final class Log {
        var ran: [Int] = []
        var entered = 0
    }

    @Test func aBurstReadsAtOnceAndOnceMoreAtTheEndOfTheSecond() async throws {
        let time = ManualTime(), log = Log()
        let reads = ReadCoalescer(window: .seconds(1), now: { time.now }, sleep: { await time.sleep(until: $0) })
        await reads.run { log.ran.append(1) }
        #expect(log.ran == [1], "the first read goes at once")

        var callers: [Task<Void, Never>] = []
        for n in 2...5 {
            time.now += .milliseconds(100)
            callers.append(Task {
                log.entered += 1
                await reads.run { log.ran.append(n) }
            })
        }
        try await waitForRefreshTest { log.entered == 4 && time.sleepers.count == 1 }
        #expect(log.ran == [1], "the others wait for the end of the second")
        time.advance(.seconds(1))
        for caller in callers { await caller.value }
        #expect(log.ran.count == 2 && (2...5).contains(log.ran[1]), "one more read, and every caller back after it")

        time.now += .seconds(2)
        await reads.run { log.ran.append(6) }
        #expect(log.ran.last == 6 && log.ran.count == 3, "a read a second later goes at once again")
    }

    private func textsHub() -> (FakeHub, APIClient) {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions/-/prompts", json: #"{"prompts":[]}"#)
        hub.on("GET", "/api/v1/extensions/-/triage-templates", json: #"{"templates":[]}"#)
        var api = hub.client
        api.extensionsAPI = true
        return (hub, api)
    }

    @Test func everyInputFieldSharesOneCopyUntilAnExtensionChanges() async {
        let (hub, api) = textsHub()
        var revision = 0
        let shared = SharedExtensionTexts(revision: { revision })
        let first = ExtensionTextContributions(shared: shared), second = ExtensionTextContributions(shared: shared)
        await first.load(api: api)
        await second.load(api: api)
        await first.load(api: api)
        #expect(hub.sent("GET", "/api/v1/extensions/-/prompts").count == 1)
        #expect(hub.sent("GET", "/api/v1/extensions/-/triage-templates").count == 1)

        revision += 1
        await second.load(api: api)
        #expect(hub.sent("GET", "/api/v1/extensions/-/prompts").count == 2, "an extension changed")

        let aged = ExtensionTextContributions(shared: SharedExtensionTexts(maxAge: .zero, revision: { revision }))
        await aged.load(api: api)
        await aged.load(api: api)
        #expect(hub.sent("GET", "/api/v1/extensions/-/prompts").count == 4, "an aged copy is read again")
    }

    @Test func aFailedHalfKeepsNoCopy() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions/-/prompts", json: #"{"prompts":[]}"#)
        hub.on("GET", "/api/v1/extensions/-/triage-templates") { _ in throw APIError(status: 502, message: "Temporarily unavailable") }
        var api = hub.client
        api.extensionsAPI = true
        let field = ExtensionTextContributions(shared: SharedExtensionTexts(revision: { 0 }))
        await field.load(api: api)
        await field.load(api: api)
        #expect(hub.sent("GET", "/api/v1/extensions/-/prompts").count == 2)
    }

    @Test func theExtensionListIsSharedForTwoMinutesOrUntilAnExtensionChanges() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions", json: #"{"extensions":[{"id":"voice","name":"Voice","kind":"voice","status":"running"}]}"#)
        var api = hub.client
        api.extensionsAPI = true
        var revision = 0
        let cache = ExtensionListCache(revision: { revision })
        #expect(try await cache.plugins(api).map(\.id) == ["voice"])
        _ = try await cache.plugins(api)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 1)
        revision += 1
        _ = try await cache.plugins(api)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 2)

        let aged = ExtensionListCache(maxAge: .zero, revision: { revision })
        _ = try await aged.plugins(api)
        _ = try await aged.plugins(api)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 4)
    }

    @Test func pushGradingsSwitchIsReadOncePerConnectionUnlessAnEventLeavesItOut() async {
        var on = true
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/notifications", json: #"{"notifications":[]}"#)
        hub.on("GET", "/api/v1/push/grading") { _ in Data(#"{"enabled":\#(on)}"#.utf8) }
        hub.on("GET", "/api/v1/push/intercepts", json: #"{"intercepts":[]}"#)
        let store = AssistantNotificationsStore(deps: .init(api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in }),
                                                knownTodoIDs: { [] })
        func reads() -> Int { hub.sent("GET", "/api/v1/push/grading").count }
        store.configure(group: "g1")
        await store.load()
        await store.load()
        await store.invalidateAndWait(manager: nil)
        #expect(reads() == 1, "known after the first read")
        #expect(hub.sent("GET", "/api/v1/assistant/notifications").count == 3)

        on = false
        await store.handlePushGradingChangedAndWait(enabled: false)
        #expect(reads() == 1 && !store.lowDistractionEnabled, "the event named it")
        await store.handlePushGradingChangedAndWait(enabled: nil)
        #expect(reads() == 2, "an event without it")

        store.connected()
        await store.load()
        #expect(reads() == 3, "a new connection")
        await store.reloadAll()
        #expect(reads() == 4, "a pull to refresh")
        store.configure(group: "g2")
        await store.load()
        #expect(reads() == 5, "another hub")
    }

    @MainActor private final class Held {
        var started = false
        private var waiting: CheckedContinuation<Void, Never>?
        func wait() async {
            started = true
            await withCheckedContinuation { waiting = $0 }
        }
        func release() {
            waiting?.resume()
            waiting = nil
        }
    }

    /// A switch read under way when an event (or Settings) changes the switch answers what it was before: the event's
    /// value stays, and the read after it does not ask again.
    @Test func aSwitchReadUnderWayDoesNotUndoTheEventThatCameMeanwhile() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/notifications", json: #"{"notifications":[]}"#)
        hub.on("GET", "/api/v1/push/intercepts", json: #"{"intercepts":[]}"#)
        let held = Held()
        hub.onAsync("GET", "/api/v1/push/grading") { _ in
            await held.wait()
            return Data(#"{"enabled":true}"#.utf8)
        }
        let store = AssistantNotificationsStore(deps: .init(api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in }),
                                                knownTodoIDs: { [] })
        store.configure(group: "g1")
        let first = Task { await store.load() }
        try await waitForRefreshTest { held.started }
        await store.handlePushGradingChangedAndWait(enabled: false)
        #expect(!store.lowDistractionEnabled)
        held.release()
        await first.value
        try await waitForRefreshTest { hub.sent("GET", "/api/v1/assistant/notifications").count == 2 }
        for _ in 0..<200 { await Task.yield() }
        #expect(!store.lowDistractionEnabled, "the older answer did not undo the event")
        #expect(hub.sent("GET", "/api/v1/push/grading").count == 1)
    }

    /// The switch's event against the reads of one load, in each order that can come (#41175 review): whatever the
    /// load was reading when the event came, the event's word is what stays, and the load queued behind it reads only
    /// what that word needs.
    @Test(arguments: [false, true])
    func anEventDuringTheInterceptsReadIsNotUndoneByIt(named: Bool) async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/notifications", json: #"{"notifications":[]}"#)
        var mode = true
        hub.on("GET", "/api/v1/push/grading") { _ in Data(#"{"enabled":\#(mode)}"#.utf8) }
        let held = Held()
        var interceptReads = 0
        hub.onAsync("GET", "/api/v1/push/intercepts") { _ in
            interceptReads += 1
            if interceptReads == 1 { await held.wait() }
            return Data(Self.oneIntercept.utf8)
        }
        let store = Self.notifications(hub)
        let first = Task { await store.load() }
        try await waitForRefreshTest { held.started }
        // Switched off on another device while the intercepts were being read: an event that names it, or one that
        // does not (the next load asks).
        mode = false
        await store.handlePushGradingChangedAndWait(enabled: named ? false : nil)
        held.release()
        await first.value
        try await waitForRefreshTest { hub.sent("GET", "/api/v1/assistant/notifications").count == 2 && !store.isRefreshing }
        #expect(!store.lowDistractionEnabled, "the intercepts read did not put the switch back on")
        #expect(store.entries.isEmpty, "no intercept shows with the switch off")
        #expect(hub.sent("GET", "/api/v1/push/grading").count == (named ? 1 : 2), "asked again only for an event without it")
        #expect(interceptReads == 1)
    }

    /// Switched on while the switch was being read as off: the event's word stands, and the intercepts are read for it.
    @Test func anEventSwitchingOnDuringTheSwitchReadReadsTheIntercepts() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/notifications", json: #"{"notifications":[]}"#)
        hub.on("GET", "/api/v1/push/intercepts", json: Self.oneIntercept)
        let held = Held()
        hub.onAsync("GET", "/api/v1/push/grading") { _ in
            await held.wait()
            return Data(#"{"enabled":false}"#.utf8)
        }
        let store = Self.notifications(hub)
        let first = Task { await store.load() }
        try await waitForRefreshTest { held.started }
        await store.handlePushGradingChangedAndWait(enabled: true)
        held.release()
        await first.value
        try await waitForRefreshTest { hub.sent("GET", "/api/v1/assistant/notifications").count == 2 && !store.isRefreshing }
        #expect(store.lowDistractionEnabled)
        #expect(store.entries.map(\.title) == ["Agent finished"])
        #expect(hub.sent("GET", "/api/v1/push/grading").count == 1)
    }

    /// An event before any read is under way: nothing races, and the load after it does not ask for the switch.
    @Test func anEventWithNoReadUnderWayIsTakenAsItIs() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/notifications", json: #"{"notifications":[]}"#)
        hub.on("GET", "/api/v1/push/grading", json: #"{"enabled":true}"#)
        hub.on("GET", "/api/v1/push/intercepts", json: Self.oneIntercept)
        let store = Self.notifications(hub)
        await store.load()
        #expect(store.entries.map(\.title) == ["Agent finished"])
        await store.handlePushGradingChangedAndWait(enabled: false)
        #expect(!store.lowDistractionEnabled)
        #expect(store.entries.isEmpty)
        #expect(hub.sent("GET", "/api/v1/push/grading").count == 1)
    }

    private static let oneIntercept = #"""
    {"intercepts":[{"at":"2026-12-03T09:50:00Z","level":"P2","reason":"ln_p2_silent","title":"Agent finished","machine_id":"mac-1","session_id":"agent-9"}]}
    """#

    /// A notifications store whose day is the intercept's (2026-12-03, UTC), so the intercept counts as today's.
    private static func notifications(_ hub: FakeHub) -> AssistantNotificationsStore {
        let now = JSON.parseDate("2026-12-03T10:00:00Z")!
        var utc = Calendar(identifier: .gregorian)
        utc.timeZone = TimeZone(secondsFromGMT: 0)!
        let store = AssistantNotificationsStore(deps: .init(api: { hub.client }, report: { _ in }, toast: { _ in }, open: { _ in }),
                                                knownTodoIDs: { [] }, now: { now }, calendar: utc)
        store.configure(group: "g1")
        return store
    }

    /// On a hub without operation events an uninstall settles here, with no push: the copies of what the extensions
    /// declare and list are read again all the same (#41175 review).
    @Test func anUninstallOnAnOlderHubDropsTheCopies() async throws {
        let hub = FakeHub()
        hub.on("DELETE", "/api/v1/extensions/example-calendar/-/", json: #"{"ok":true}"#)
        let operations = ExtensionOperations(deps: .init(api: { hub.client }, features: { [] }, hub: { "fake" },
                                                         defaultID: { nil }, poll: .milliseconds(10), patience: 60))
        let before = ExtensionDeclarations.revision
        _ = try await operations.uninstall("example-calendar", name: nil, cascade: false, members: false)
        #expect(hub.sent("DELETE", "/api/v1/extensions/example-calendar/-/").count == 1)
        #expect(ExtensionDeclarations.revision > before)
    }

    /// On a hub with operation events, an install this phone started and follows by poll may end while its socket is
    /// down: the poll's ended read drops the copies, as the event would have (#41175 review).
    @Test func aFollowedOperationEndingByPollDropsTheCopies() {
        let operations = ExtensionOperations(deps: .init(api: { nil }, features: { ["extension_operations"] }, hub: { "fake" },
                                                         defaultID: { nil }, poll: .milliseconds(10), patience: 60))
        let started = Date(timeIntervalSince1970: 1_800_000_000)
        var op = ExtensionOperation(id: "op-followed", kind: .install, extensionID: "example-calendar", startedAt: started,
                                    updatedAt: started)
        operations.received(op)
        let before = ExtensionDeclarations.revision
        op.state = .succeeded
        op.updatedAt = started.addingTimeInterval(5)
        operations.received(op)
        #expect(ExtensionDeclarations.revision > before)
    }

    /// On a hub with operation events, an operation that ended while offline is discovered on reconnect by `reload()`
    /// and invalidates `ExtensionDeclarations`, forcing the shared extension list (and tunnel refresh) to reread (#41175 review).
    @Test func anOfflineEndedOperationFoundOnReloadDropsTheCopiesAndFencesInFlightReads() async throws {
        let hub = FakeHub()
        var phase = "before"
        let held = Held()
        hub.onAsync("GET", "/api/v1/extensions") { _ in
            if phase == "before" {
                await held.wait()
                return Data(#"{"extensions":[{"id":"old-tunnel","name":"Old","kind":"tunnel","status":"running"}]}"#.utf8)
            }
            return Data(#"{"extensions":[{"id":"new-tunnel","name":"New","kind":"tunnel","status":"running"}]}"#.utf8)
        }
        hub.on("GET", "/api/v1/extensions/-/operations", json: #"""
        {"operations":[{"id":"op-offline","kind":"install","extension_id":"new-tunnel","state":"succeeded","started_at":"2026-12-26T00:00:00Z","updated_at":"2026-12-26T00:01:00Z"}]}
        """#)
        var api = hub.client
        api.extensionsAPI = true
        let cache = ExtensionListCache()
        let operations = ExtensionOperations(deps: .init(api: { api }, features: { ["extension_operations"] }, hub: { "fake" },
                                                         defaultID: { nil }, poll: .milliseconds(10), patience: 60))

        // Start a tunnel/list read before reload discovers the offline-ended operation.
        let staleRead = Task { try await cache.plugins(api) }
        try await waitForRefreshTest { held.started }
        let before = ExtensionDeclarations.revision
        phase = "after"
        await operations.reload()
        #expect(ExtensionDeclarations.revision > before, "reload discovered an operation that ended while offline")

        // A reader after reload must not join the stale in-flight read and must see the fresh list.
        let fresh = try await cache.plugins(api)
        #expect(fresh.map(\.id) == ["new-tunnel"])
        held.release()
        _ = try await staleRead.value
        #expect(try await cache.plugins(api).map(\.id) == ["new-tunnel"], "the stale read did not overwrite the fresh cache")
        #expect(hub.sent("GET", "/api/v1/extensions").count == 2)
    }

    /// A list with an extension still starting (the hub just restarted) is not kept: the next asker reads again.
    @Test func aListWithAnExtensionStartingIsNotKept() async throws {
        let hub = FakeHub()
        var status = "starting"
        hub.on("GET", "/api/v1/extensions") { _ in
            Data(#"{"extensions":[{"id":"voice","name":"Voice","kind":"voice","status":"\#(status)"}]}"#.utf8)
        }
        var api = hub.client
        api.extensionsAPI = true
        let cache = ExtensionListCache(revision: { 0 })
        #expect(try await cache.plugins(api).first?.status == "starting")
        status = "running"
        #expect(try await cache.plugins(api).first?.status == "running")
        _ = try await cache.plugins(api)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 2, "the running list is kept")
    }

    /// Voice told to ask again (a setting changed) does not get the shared list's old copy.
    @Test func voiceToldToAskAgainReadsTheListAgain() async {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/extensions", json: #"{"extensions":[{"id":"voice","name":"Voice","kind":"voice","status":"running"}]}"#)
        hub.on("GET", "/api/v1/extensions/voice/info", json: #"{"protocol":2,"features":["target"]}"#)
        var api = hub.client
        api.extensionsAPI = true
        let cache = ExtensionListCache(revision: { 0 })
        let support = VoiceSupport(list: { try await cache.plugins($0) }, forgetList: { cache.forget(group: $0) })
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        await support.refresh(group: "", api: api, now: now, platform: .phone)
        await support.refresh(group: "", api: api, now: now.addingTimeInterval(61), platform: .phone)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 1, "voice's own minute is up, the shared copy is not")
        support.forget(group: "")
        await support.refresh(group: "", api: api, now: now.addingTimeInterval(62), platform: .phone)
        #expect(hub.sent("GET", "/api/v1/extensions").count == 2)
    }

    @Test func theTopBarReadsALaunchersModelsOnceInTwoMinutesAndAfterSettingsChange() async throws {
        let box = MachineRef(id: "box")
        let path = "/api/v1/machines/box/launchers/team/models"
        let hub = FakeHub()
        hub.on("GET", path, json: #"{"models":[]}"#)
        let app = AppModel()
        app.apiForTests = hub.client
        var now = Date(timeIntervalSince1970: 1_000_000)
        app.assistantLauncherClock = { now }

        _ = try await app.assistantLauncherModelOptions(box, launcher: "team")
        _ = try await app.assistantLauncherModelOptions(box, launcher: "team")
        #expect(hub.sent("GET", path).count == 1)
        #expect(hub.sent("GET", path).first?.query["purpose"] == "assistant")

        now += AppModel.assistantLauncherModelsFresh
        _ = try await app.assistantLauncherModelOptions(box, launcher: "team")
        #expect(hub.sent("GET", path).count == 2, "aged")

        app.launcherDefaultsChanged()
        _ = try await app.assistantLauncherModelOptions(box, launcher: "team")
        #expect(hub.sent("GET", path).count == 3, "Model Settings changed")

        app.forgetAssistantLauncherModels()
        _ = try await app.assistantLauncherModelOptions(box, launcher: "team")
        #expect(hub.sent("GET", path).count == 4, "a typed model was forgotten")
    }

    /// A read begun before a typed model is forgotten answers from before: it is neither kept nor shown. Its caller gets
    /// the list as it is after (#41159 review), and two callers at once share one read.
    @Test func aLauncherModelsReadFromBeforeAForgetIsNotKeptOrShown() async throws {
        let box = MachineRef(id: "box")
        let path = "/api/v1/machines/box/launchers/team/models"
        let hub = FakeHub()
        let held = Held()
        var answers = [#"{"models":[{"id":"typed-old"}]}"#, #"{"models":[]}"#]
        hub.onAsync("GET", path) { _ in
            let answer = answers.removeFirst()
            if answer.contains("typed-old") { await held.wait() }
            return Data(answer.utf8)
        }
        let app = AppModel()
        app.apiForTests = hub.client
        let early = Task { try await app.assistantLauncherModelOptions(box, launcher: "team") }
        try await waitForRefreshTest { held.started }
        let joined = Task { try await app.assistantLauncherModelOptions(box, launcher: "team") }
        for _ in 0..<20 { await Task.yield() }
        #expect(hub.sent("GET", path).count == 1, "a second caller shares the read under way")
        app.forgetAssistantLauncherModels()
        let after = try await app.assistantLauncherModelOptions(box, launcher: "team")
        #expect(after.isEmpty)
        held.release()
        #expect(try await early.value.isEmpty, "the early caller gets the list after the forget")
        #expect(try await joined.value.isEmpty)
        #expect(try await app.assistantLauncherModelOptions(box, launcher: "team").isEmpty, "the copy kept is the newer one")
        #expect(hub.sent("GET", path).count == 2)
    }
}
