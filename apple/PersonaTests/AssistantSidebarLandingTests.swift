import Foundation
import Observation
import Testing
@testable import Persona
import PersonaWire

/// The Persona page's sidebar under small session deltas: a conversation's new line or time lands on the lists by
/// replacing its row (and ordering only the list it moved in), and whether a row may be deleted is answered from what
/// protects its assistant's conversations, worked out once and only for a row that could be deleted at all.
@MainActor
struct AssistantSidebarLandingTests {
    private let folder = FileManager.default.temporaryDirectory.appending(path: "sidebar-landing-" + UUID().uuidString)
    private let mac = MachineRef(group: "", id: "mac")

    private func conversation(_ id: String, minute: Int, extra: String = "") throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(#"""
            {"machine_id":"mac","session_id":"\#(id)","title":"Chat \#(id)","cwd":"/tmp","status":"idle","state":"idle",
             "assistant":true,"updated_at":"2027-01-15T08:\#(String(format: "%02d", minute)):00Z"\#(extra)}
            """#.utf8))
    }

    /// The next line of a conversation, said `minute` minutes past eight.
    private func said(_ row: Session, _ text: String, minute: Int) -> Session {
        var row = row
        row.rev = (row.rev ?? 0) + 1
        row.lastText = text
        row.updatedAt = ISO8601DateFormatter().date(from: "2027-01-15T08:\(String(format: "%02d", minute)):30Z")
        return row
    }

    private func app() async -> AppModel {
        let model = AppModel(stateFolder: folder)
        model.forgetRestoredForTests()
        await model.heldRetryRestoration?.done?.value
        return model
    }

    // MARK: The lists

    @Test func replacingARowOrdersOnlyTheListItMovedIn() throws {
        let rows = try (0..<8).map { try conversation("c\($0)", minute: $0) }
            + [try conversation("old", minute: 1, extra: #","archived":true"#)]
        let lists = AssistantLists(rows, group: "")
        #expect(lists.open.map(\.sessionID) == ["c7", "c6", "c5", "c4", "c3", "c2", "c1", "c0"])

        let moved = said(rows[2], "Back with the plan", minute: 9)
        let next = try #require(lists.replacing([moved.key: moved]))
        var all = rows
        all[2] = moved
        #expect(next == AssistantLists(all, group: ""), "what a full rebuild would make")
        #expect(next.open.first == moved)
        #expect(next.archived == lists.archived)

        let sameTime = said(rows[5], "A new line only", minute: 5)
        var line = sameTime
        line.updatedAt = rows[5].updatedAt
        let kept = try #require(lists.replacing([line.key: line]))
        #expect(kept.open.map(\.sessionID) == lists.open.map(\.sessionID), "a line alone keeps the order")
        #expect(kept.open.first { $0.sessionID == "c5" }?.lastText == "A new line only")

        #expect(lists.replacing([rows[3].key: rows[3]]) == nil, "the same row again: nothing to write")
        #expect(lists.replacing([:]) == nil)
    }

    @Test func aSmallDeltaLandsOnTheListsWithoutTheFullRebuild() async throws {
        let model = await app()
        let rows = try (0..<40).map { try conversation("c\($0)", minute: $0) }
        model.applySessions([mac: rows])
        for row in rows { _ = model.session(row.key) }
        #expect(model.assistantLists.open.first?.sessionID == "c39")

        let delta = [said(rows[3], "Booked the flights", minute: 50), said(rows[10], "Two options", minute: 45)]
        let fast = model.sessionsChangedFastPathCount
        let told = LockedValue(0)
        withObservationTracking { _ = model.assistantLists } onChange: { told.value += 1 }
        model.landSessionDelta(delta, of: rows, group: "")

        #expect(model.sessionsChangedFastPathCount == fast + 1, "without the full rebuild")
        #expect(told.value == 1, "the lists are told once")
        #expect(model.assistantLists.open.prefix(2).map(\.sessionID) == ["c3", "c10"])
        #expect(model.assistantLists == AssistantLists(model.allSessions, group: model.hub?.group ?? "", shown: model.assistantShown),
                "the lists a full rebuild makes")

        // The same rows again change nothing anyone reads.
        let again = LockedValue(0)
        withObservationTracking { _ = model.assistantLists } onChange: { again.value += 1 }
        model.landSessionDelta(delta, of: rows, group: "")
        #expect(again.value == 0)
    }

    // MARK: Delete

    private func row(_ id: String, fields: String = "") throws -> Session {
        try JSON.decoder.decode(Session.self, from: Data(#"{"machine_id":"box","session_id":"\#(id)","assistant":true\#(fields)}"#.utf8))
    }

    private func fixture() async throws -> (model: AppModel, hub: FakeHub) {
        let hub = FakeHub(url: "https://first.invalid")
        let folder = FileManager.default.temporaryDirectory.appending(path: "sidebar-delete-" + UUID().uuidString)
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        let registry = HubRegistry(hubs: [PairedHub(config: hub.client.config)])
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        try #require(model.link("")).transportForTests = hub.client.transport
        model.link("")?.received(HubHello(features: [RemovalRules.conversationFeature]))
        hub.on("GET", "/api/v1/assistant", json: #"""
        {"machine_id":"box","main":"main","background_supervisor":"bg","launcher":"claude","cwd":"/work",
         "leaders":["dir-1"],"conversation_pins_supported":true,"conversation_pins_orthogonal":true,
         "pinned_conversations":[{"conversation_id":"pin-1","machine_id":"box"}],
         "conversation_groups":[{"tag":"travel","color":"blue"}],"conversation_groups_conditional":true,
         "conversations":[],"timezone_picked":true}
        """#)
        await model.refreshAssistant()
        return (model, hub)
    }

    @Test func aSidebarsRowsWorkOutTheirProtectionsOnce() async throws {
        let f = try await fixture()
        let rows = try (0..<30).map { try row("side-\($0)", fields: #","title":"Side \#($0)""#) } + [
            try row("main"), try row("bg"), try row("pin-1"), try row("dir-1"),
            try row("grp-1", fields: #","tags":["travel"]"#),
            try row("arch-1", fields: #","archived":true,"tags":["travel"]"#),
        ]
        let removal = AssistantConversationRemoval(model: f.model)
        let answers = rows.map { removal.canDelete($0) }
        #expect(answers == rows.map { f.model.canDeleteAssistantConversation($0) }, "the same answers as one row at a time")
        #expect(removal.protectionsWorkedOut == 1, "one assistant's protections, worked out once for every row")
        let deletable = Set(zip(rows, answers).filter { $0.1 }.map { $0.0.sessionID })
        #expect(deletable == Set((0..<30).map { "side-\($0)" } + ["arch-1"]))
    }

    /// The rows drawn in one turn share their answers; the next turn works them out again, so a change shows.
    @Test func theRowsDrawnTogetherShareOneAnswerSet() async throws {
        let f = try await fixture()
        let rows = try (0..<20).map { try row("side-\($0)") }
        let pass = f.model.sidebarConversationRemoval()
        for row in rows { #expect(f.model.sidebarConversationRemoval().canDelete(row)) }
        #expect(f.model.sidebarConversationRemoval() === pass)
        #expect(pass.protectionsWorkedOut == 1)
        for _ in 0..<20 { await Task.yield() }
        #expect(f.model.sidebarConversationRemoval() !== pass, "the next turn starts over")
    }

    @Test func aRowThatCannotBeDeletedAnywayWorksOutNothing() async throws {
        let f = try await fixture()
        let busy = try (0..<10).map { try row("busy-\($0)", fields: #","status":"working""#) }
        let removal = AssistantConversationRemoval(model: f.model)
        #expect(busy.allSatisfy { !removal.canDelete($0) })
        #expect(removal.protectionsWorkedOut == 0, "a working conversation stops at its own facts")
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
