import Foundation
import Observation
import PersonaWire
import Testing
@testable import Persona

/// What a push costs while the Persona page is open (#50715): a small `sessions` read lands on the rows it brought, an
/// empty one on none (#41917), and nothing the shell or the conversation shows is told of a push that changed none of it.
@MainActor
struct SessionLandingIsolationTests {
    private let folder = FileManager.default.temporaryDirectory.appending(path: "session-landing-" + UUID().uuidString)
    private let mac = MachineRef(group: "", id: "mac")
    private let nas = MachineRef(group: "", id: "nas")

    private func session(_ id: String, machine: String = "mac", state: String = "working", text: String = "", extra: String = "") throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(#"""
            {"machine_id":"\#(machine)","session_id":"\#(id)","title":"Agent \#(id)","cwd":"/tmp","status":"\#(state == "working" ? "working" : "idle")",
             "state":"\#(state)","last_text":"\#(text)","updated_at":"2027-01-15T08:00:00Z"\#(extra)}
            """#.utf8))
    }

    /// The next step of a working agent, as a row of the list says it.
    private func stepped(_ row: Session, _ n: Int) -> Session {
        var row = row
        row.rev = (row.rev ?? 0) + 1
        row.updatedAt = Date(timeIntervalSince1970: 1_800_100_000 + Double(n))
        row.lastText = "step \(n)"
        row.activity = "Reading file \(n)"
        return row
    }

    /// Past the read of the held messages, until which a delta lands its whole window (`landSessionDelta`).
    private func app() async -> AppModel {
        let model = AppModel(stateFolder: folder)
        model.forgetRestoredForTests()
        await model.heldRetryRestoration?.done?.value
        return model
    }

    /// How many of `reads` are told of a change while `body` runs, by name.
    private func told(_ reads: [String: () -> Void], by body: () throws -> Void) rethrows -> [String] {
        let told = LockedValue<[String]>([])
        for (name, read) in reads {
            withObservationTracking(read) { told.value.append(name) }
        }
        try body()
        return told.value.sorted()
    }

    // MARK: The list window

    private func window(_ delta: SessionListPage<Session>, rows: [Session]) -> SessionListModel<Session> {
        let counts = SessionListCounts(total: 9, machine: [:], project: [:], group: [:], state: [:], revision: "r1")
        return SessionListModel(id: { $0.id }, removalID: { SessionListIdentity.runtime($0, group: "")?.path }, fetch: { _, _, since in
            since == nil
                ? SessionListPage(sessions: rows, remove: [], hasMore: false, nextCursor: nil, revision: "r0", total: rows.count)
                : delta
        }, counts: { _ in counts })
    }

    @Test func anEmptyDeltaMovesTheRevisionAndTouchesNoRow() async throws {
        let rows = try (0..<50).map { try session("s\($0)") }
        let list = window(SessionListPage(sessions: [], remove: [], hasMore: false, nextCursor: nil, revision: "r1", total: 61), rows: rows)
        await list.load()
        var landed = 0, published = 0
        list.changed = { _ in landed += 1 }
        list.changedRows = { _ in landed += 1 }
        list.outside = { _ in landed += 1 }
        list.published = { published += 1 }
        let stamp = list.rowsStamp
        let told = LockedValue(false)
        withObservationTracking { _ = list.rows } onChange: { told.value = true }

        await list.synchronize()

        #expect(list.revision == "r1" && list.total == 61, "what the delta did say is taken")
        #expect(published == 1)
        #expect(landed == 0 && list.rowsStamp == stamp && !told.value, "the held rows are neither rebuilt nor handed on")
        #expect(list.rows == rows)
    }

    @Test func aSmallDeltaHandsOnOnlyTheRowsItBrought() async throws {
        let rows = try (0..<50).map { try session("s\($0)") }
        let same = rows[7]
        let elsewhere = try session("s90")
        let delta = SessionListPage(sessions: [stepped(rows[3], 1), same, stepped(rows[20], 2), elsewhere], remove: [], hasMore: false,
                                    nextCursor: nil, revision: "r1", total: 51)
        let list = window(delta, rows: rows)
        await list.load()
        var landed: [[String]] = []
        list.changed = { _ in Issue.record("a delta of a window hands on every loaded row") }
        list.outside = { _ in Issue.record("changedRows takes the rows outside the window too") }
        list.changedRows = { landed.append($0.map(\.sessionID)) }

        await list.synchronize()

        #expect(landed == [["s3", "s20", "s90"]])
        #expect(list.rows.count == 50 && list.rows[3].lastText == "step 1" && list.rows[20].lastText == "step 2")
    }

    @Test func aRemovalAloneIsStillHandedOn() async throws {
        let rows = try (0..<5).map { try session("s\($0)") }
        let list = window(SessionListPage(sessions: [], remove: [#"["mac","s2"]"#], hasMore: false, nextCursor: nil, revision: "r1", total: 4),
                          rows: rows)
        await list.load()
        var landed: [[Session]] = []
        list.changedRows = { landed.append($0) }
        await list.synchronize()
        #expect(landed == [[]], "the cards and the counts read the list again")
        #expect(list.rows.map(\.sessionID) == ["s0", "s1", "s3", "s4"])
    }

    // MARK: The landing

    @Test func aTenRowDeltaSkipsTheFullRebuildAndEndsWhereItWould() async throws {
        let model = await app()
        let macs = try (0..<30).map { try session("a\($0)") } + [try session("chat", extra: #","assistant":true"#)]
        let others = try (0..<30).map { try session("b\($0)", machine: "nas", state: $0 == 0 ? "needs_you" : "idle") }
        model.applySessions([mac: macs, nas: others])
        for row in macs + others { _ = model.session(row.key); _ = model.sessionWithLine(row.key) }

        let delta = (0..<6).map { stepped(macs[$0], $0) } + [stepped(macs[30], 6)] + (1..<4).map { stepped(others[$0], $0 + 6) }
        let fast = model.sessionsChangedFastPathCount, calls = model.sessionsChangedCallsForTests
        let told = LockedValue(0)
        withObservationTracking { _ = model.allSessions } onChange: { told.value += 1 }
        model.landSessionDelta(delta, of: macs + others, group: "")

        #expect(model.sessionsChangedCallsForTests == calls + 1, "one landing")
        #expect(model.sessionsChangedFastPathCount == fast + 1, "without the full rebuild")
        #expect(told.value == 1)
        for row in delta {
            #expect(model.latest(row.key) == row)
            #expect(model.sessionWithLine(row.key)?.lastText == row.lastText)
        }

        struct Shown: Equatable {
            var all: [Session], now: [Session], index: [SessionKey: Session], lists: AssistantLists, going: [DockAgent], badges: TabBadges
            var cells: [Session?]
        }
        func shown() -> Shown {
            Shown(all: model.allSessions.sorted { $0.key.path < $1.key.path }, now: model.sessionsNow.sorted { $0.key.path < $1.key.path },
                  index: model.sessionIndex, lists: model.assistantLists, going: model.goingAgents, badges: model.badges,
                  cells: (macs + others).map { model.session($0.key) })
        }
        let incremental = shown()
        #expect(incremental.lists.open.first?.lastText == "step 6")
        model.sessionsChanged()
        #expect(shown() == incremental, "a full rebuild finds nothing left to change")
    }

    @Test func oneRowThatChangedStateSendsTheWholeDeltaThroughTheRebuild() async throws {
        let model = await app()
        let rows = try (0..<5).map { try session("a\($0)") }
        model.applySessions([mac: rows])
        let waits = try session("a4", state: "needs_you")
        let fast = model.sessionsChangedFastPathCount
        model.landSessionDelta([stepped(rows[0], 1), waits], of: rows, group: "")
        #expect(model.sessionsChangedFastPathCount == fast)
        #expect(model.latest(rows[0].key)?.lastText == "step 1")
        #expect(model.goingAgents.first?.key == waits.key, "what needs the user leads the dock")
    }

    /// While the held messages are still being read the whole window lands with the delta: its older copy never wins.
    @Test func aDeltaDuringTheHeldMessagesReadKeepsItsNewRows() throws {
        let model = AppModel(stateFolder: folder)
        model.forgetRestoredForTests()
        try #require(model.heldRetryRestoration != nil)
        let rows = try (0..<3).map { try session("a\($0)") }
        model.applySessions([mac: rows])
        model.landSessionDelta([stepped(rows[1], 1)], of: rows, group: "")
        #expect(model.latest(rows[1].key)?.lastText == "step 1")
    }

    // MARK: Who is told

    /// What the shell and the Persona page read outside the conversation itself.
    private func chrome(_ model: AppModel, chat: SessionKey) -> [String: () -> Void] {
        [
            "badges": { _ = model.badges },
            "agentsWaiting": { _ = model.agentsWaiting },
            "todoNavigationCount": { _ = model.todoNavigationCount },
            "assistantConversations": { _ = model.assistantConversations },
            "assistantCurrent": { _ = model.assistantCurrent },
            "assistantMain": { _ = model.assistantMain },
            "goingAgents": { _ = model.goingAgents },
            "personaState": { _ = model.personaState(chat, machineID: "mac") },
            "chat": { _ = model.session(chat) },
            "cards": { _ = model.interactions(for: chat) },
        ]
    }

    @Test func anotherAgentsStepTellsNothingOnThePersonaPage() async throws {
        let model = await app()
        let chat = try session("chat", state: "idle", extra: #","assistant":true"#)
        let rows = try (0..<8).map { try session("a\($0)") }
        model.applySessions([mac: rows + [chat]])
        let told = told(chrome(model, chat: chat.key)) {
            model.landSessionDelta((0..<8).map { stepped(rows[$0], $0) }, of: rows + [chat], group: "")
        }
        #expect(told == [])
    }

    @Test func anotherAgentsLiveStatusTellsNothingOnThePersonaPage() async throws {
        let model = await app()
        let chat = try session("chat", state: "idle", extra: #","assistant":true"#)
        let other = try session("a0")
        model.applySessions([mac: [other, chat]])
        let live = try #require(ServerEvent.decode(Data(
            #"{"type":"live","machine_id":"mac","session_id":"a0","live":{"text":"working on it"}}"#.utf8)))
        let told = told(chrome(model, chat: chat.key)) { model.handle(live, group: "") }
        #expect(told == [])
    }

    /// A card changes the counts it is in, and nothing about a conversation it is not of.
    @Test func anotherAgentsCardLeavesTheConversationAlone() async throws {
        let model = await app()
        let chat = try session("chat", state: "idle", extra: #","assistant":true"#)
        let other = try session("a0")
        model.applySessions([mac: [other, chat]])
        let card = try JSON.decoder.decode(Interaction.self, from: Data(
            #"{"id":"ix","machine_id":"mac","session_id":"a0","kind":"permission","status":"pending","title":"Run"}"#.utf8))
        let told = told(chrome(model, chat: chat.key)) { model.receiveLiveInteraction(card) }
        #expect(Set(told).isDisjoint(with: ["assistantConversations", "assistantCurrent", "assistantMain", "personaState", "chat", "cards"]))
    }

    // MARK: Inbox

    private func item(_ id: String, triage: String, read: Bool = false, title: String = "Hello", extra: String = "") -> String {
        #"{"id":"\#(id)","source":"mail","kind":"mail","account":"a","account_name":"A","preview":"","count":1,"title":"\#(title)","tier":"\#(triage)","read":\#(read),"created_at":"2027-01-15T08:00:00Z","updated_at":"2027-01-15T08:00:00Z"\#(extra)}"#
    }

    private func reads(_ store: InboxStore) -> [String: () -> Void] {
        ["unread": { _ = store.unreadCount }, "needsYou": { _ = store.scopedNeedsYou }, "handedOff": { _ = store.scopedHandedOff }]
    }

    @Test func anInboxPushTellsOnlyWhoeverShowsWhatItChanged() async throws {
        let hub = FakeHub()
        let store = InboxStore(saved: .init(items: [], cursor: nil, hub: nil), cacheFolder: nil)
        func land(_ items: [String]) async {
            hub.on("GET", "/api/v1/inbox", json: #"{"items":[\#(items.joined(separator: ","))]}"#)
            await store.reload(from: hub.client).value
        }
        func told(after items: [String]) async -> [String] {
            let told = LockedValue<[String]>([])
            for (name, read) in reads(store) { withObservationTracking(read) { told.value.append(name) } }
            let revision = store.itemsRevision
            await land(items)
            #expect(store.itemsRevision > revision, "the push did change the list")
            return told.value.sorted()
        }
        let asks = item("ask", triage: "action")
        await land([asks])
        #expect(store.unreadCount == 1 && store.actionCount == 1)

        #expect(await told(after: [asks, item("news", triage: "fyi")]) == [], "mail that asks nothing")
        #expect(await told(after: [asks, item("news", triage: "fyi", title: "Sorted")]) == [])
        #expect(await told(after: [item("ask", triage: "action", title: "Reworded")]) == ["needsYou"], "its row, not the count")
        #expect(store.scopedNeedsYou.first?.title == "Reworded")
        #expect(await told(after: [item("ask", triage: "action", read: true)]) == ["needsYou", "unread"])
        #expect(store.unreadCount == 0 && store.actionCount == 1)
        let handed = #","handoffs":[{"machine_id":"mac","session_id":"main","at":"2027-01-15T09:00:00Z"}]"#
        #expect(await told(after: [item("ask", triage: "action", read: true), item("news", triage: "fyi", extra: handed)]) == ["handedOff"])
        store.forget()
        #expect(store.needsYou.isEmpty && store.handedOff.isEmpty && store.unreadCount == 0)
    }

    @Test func theSavedListIsCountedBeforeTheFirstPush() throws {
        let saved = try JSON.decoder.decode([InboxItem].self, from: Data("[\(item("a", triage: "action")),\(item("b", triage: "fyi"))]".utf8))
        let store = InboxStore(saved: .init(items: saved, cursor: nil, hub: nil), cacheFolder: nil)
        #expect(store.unreadCount == 1 && store.needsYou.map(\.id) == ["a"])
    }
}

private nonisolated final class LockedValue<Value: Sendable>: @unchecked Sendable {
    private let lock = NSLock()
    private var storage: Value
    init(_ initial: Value) { storage = initial }
    var value: Value {
        get { lock.withLock { storage } }
        set { lock.withLock { storage = newValue } }
    }
}
