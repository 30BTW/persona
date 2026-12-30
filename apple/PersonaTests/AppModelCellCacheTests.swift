import Foundation
import Observation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct AppModelCellCacheTests {
    private func makeModel(_ name: String, defaults: UserDefaults? = nil) -> (AppModel, URL) {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("appmodel-cell-cache-\(name)-\(UUID().uuidString)", isDirectory: true)
        let model = AppModel(stateFolder: dir, homeDefaults: defaults)
        model.forgetRestoredForTests()
        return (model, dir)
    }

    private func decodeSession(
        group: String = "",
        machineID: String = "mac",
        sessionID: String,
        spaceID: String? = nil,
        workflowCall: String? = nil
    ) throws -> Session {
        var json: [String: Any] = [
            "machine_id": machineID,
            "session_id": sessionID,
            "title": "Session \(sessionID)",
            "cwd": "/tmp",
            "status": "idle",
            "state": "idle",
            "updated_at": "2027-01-15T08:00:00Z"
        ]
        if let spaceID { json["space_id"] = spaceID }
        if let workflowCall {
            json["workflows"] = [[
                "id": "wf-\(workflowCall)",
                "name": "Build",
                "status": "running",
                "tool_use_id": workflowCall
            ]]
        }
        var session = try JSON.decoder.decode(Session.self, from: JSONSerialization.data(withJSONObject: json))
        session.group = group
        return session
    }

    private func decodeInteraction(
        id: String,
        group: String = "",
        machineID: String = "mac",
        sessionID: String,
        createdAt: String,
        requestHomeSessionID: String? = nil,
        foldedSide: String? = nil
    ) throws -> Interaction {
        var json: [String: Any] = [
            "id": id,
            "machine_id": machineID,
            "session_id": sessionID,
            "kind": "permission",
            "tool_name": "Bash",
            "created_at": createdAt
        ]
        if let requestHomeSessionID {
            json["folded_under"] = requestHomeSessionID
        }
        if let foldedSide { json["folded_side"] = foldedSide }
        var ix = try JSON.decoder.decode(Interaction.self, from: JSONSerialization.data(withJSONObject: json))
        ix.group = group
        return ix
    }

    @Test func interactionCellsIsolateSessionsAndSortOnce() throws {
        let (model, dir) = makeModel("interaction-cells")
        defer { try? FileManager.default.removeItem(at: dir) }

        let keyA = SessionKey(group: "", machineID: "mac", sessionID: "sA")
        let keyB = SessionKey(group: "", machineID: "mac", sessionID: "sB")

        // Seed observation tracking on session A's interactions cell.
        var invalidatedA = 0
        withObservationTracking {
            _ = model.interactions(for: keyA)
        } onChange: {
            MainActor.assumeIsolated { invalidatedA += 1 }
        }

        // An interaction landing for session B must NOT invalidate session A's cell.
        let cardB = try decodeInteraction(id: "ix-b1", sessionID: "sB", createdAt: "2027-01-15T08:00:02Z")
        model.handle(.interaction(cardB), group: "")
        #expect(invalidatedA == 0)
        #expect(model.interactions(for: keyA).isEmpty)
        #expect(model.interactions(for: keyB).map(\.id) == ["ix-b1"])

        // Adding cards out of timestamp order for session A invalidates A and returns chronological order.
        let cardA2 = try decodeInteraction(id: "ix-a2", sessionID: "sA", createdAt: "2027-01-15T08:00:10Z")
        let cardA1 = try decodeInteraction(id: "ix-a1", sessionID: "sA", createdAt: "2027-01-15T08:00:05Z")
        model.handle(.interaction(cardA2), group: "")
        #expect(invalidatedA == 1)

        var invalidatedA2 = 0
        withObservationTracking {
            _ = model.interactions(for: keyA)
        } onChange: {
            MainActor.assumeIsolated { invalidatedA2 += 1 }
        }
        model.handle(.interaction(cardA1), group: "")
        #expect(invalidatedA2 == 1)
        #expect(model.interactions(for: keyA).map(\.id) == ["ix-a1", "ix-a2"])

        // Settling B's card must not invalidate A's cell.
        var invalidatedA3 = 0
        withObservationTracking {
            _ = model.interactions(for: keyA)
        } onChange: {
            MainActor.assumeIsolated { invalidatedA3 += 1 }
        }
        model.handle(.interactionResolved(cardB.id, assistant: nil), group: "")
        #expect(invalidatedA3 == 0)
        #expect(model.interactions(for: keyB).isEmpty)
        #expect(model.interactions(for: keyA).map(\.id) == ["ix-a1", "ix-a2"])
    }

    @Test func interactionCellsRefreshFoldedHomeAndSideWhenSessionPresenceChanges() throws {
        let (model, dir) = makeModel("interaction-folded")
        defer { try? FileManager.default.removeItem(at: dir) }

        let ref = MachineRef(group: "", id: "mac")
        let parentKey = SessionKey(group: "", machineID: "mac", sessionID: "parent")
        let sideKey = SessionKey(group: "", machineID: "mac", sessionID: "side")
        let childKey = SessionKey(group: "", machineID: "mac", sessionID: "child")

        let folded = try decodeInteraction(
            id: "ix-folded",
            sessionID: "child",
            createdAt: "2027-01-15T08:00:01Z",
            requestHomeSessionID: "parent",
            foldedSide: "side"
        )
        model.handle(.interaction(folded), group: "")

        // Before parent/side sessions exist in sessionIndex, only direct childKey sees the card.
        #expect(model.interactions(for: childKey).map(\.id) == ["ix-folded"])
        #expect(model.interactions(for: parentKey).isEmpty)
        #expect(model.interactions(for: sideKey).isEmpty)

        // When parent and side sessions arrive, their interaction cells refresh automatically.
        let parentSession = try decodeSession(sessionID: "parent")
        let sideSession = try decodeSession(sessionID: "side")
        model.applySessions([ref: [parentSession, sideSession]])
        #expect(model.interactions(for: parentKey).map(\.id) == ["ix-folded"])
        #expect(model.interactions(for: sideKey).map(\.id) == ["ix-folded"])

        // When parent and side disappear from sessionIndex, folded visibility clears while direct sessionKey remains.
        model.applySessions([ref: []])
        #expect(model.interactions(for: parentKey).isEmpty)
        #expect(model.interactions(for: sideKey).isEmpty)
        #expect(model.interactions(for: childKey).map(\.id) == ["ix-folded"])
    }

    @Test func hotPathUserDefaultsWritesSkipUnchangedValues() throws {
        let suiteName = "com.persona.tests.place-guards.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        defer { defaults.removePersistentDomain(forName: suiteName) }

        let (model, dir) = makeModel("defaults-guards", defaults: defaults)
        defer { try? FileManager.default.removeItem(at: dir) }

        var writes = 0
        let token = NotificationCenter.default.addObserver(
            forName: UserDefaults.didChangeNotification,
            object: defaults,
            queue: nil
        ) { _ in
            writes += 1
        }
        defer { NotificationCenter.default.removeObserver(token) }

        // First write to app.tab persists once; repeated same-value assignments must not write.
        model.selectedTab = .chats
        let afterFirstTab = writes
        #expect(afterFirstTab >= 1)
        #expect(defaults.string(forKey: "app.tab") == AppTab.chats.rawValue)

        model.selectedTab = .chats
        model.selectedTab = .chats
        #expect(writes == afterFirstTab, "unchanged selectedTab must not trigger UserDefaults write")

        // First write to assistant.current persists once; repeated identical assignments must not write.
        let conv = SessionKey(group: "", machineID: "mac", sessionID: "conv-1")
        model.assistantCurrent = conv
        let afterFirstConv = writes
        #expect(afterFirstConv > afterFirstTab)
        #expect(defaults.string(forKey: "assistant.current") == conv.path)

        model.assistantCurrent = conv
        model.assistantCurrent = conv
        #expect(writes == afterFirstConv, "unchanged assistantCurrent must not trigger UserDefaults write")

        // Clearing assistantCurrent writes "" once; subsequent nil sets must not write again.
        model.assistantCurrent = nil
        let afterNilConv = writes
        #expect(afterNilConv > afterFirstConv)
        #expect(defaults.string(forKey: "assistant.current") == "")

        model.assistantCurrent = nil
        #expect(writes == afterNilConv, "repeated nil assistantCurrent must not rewrite empty string")

        // rememberChat writes only on change and skips removeObject when already absent.
        let prevRemembered = AppModel.rememberedChat
        defer { AppModel.rememberedChat = prevRemembered }

        AppModel.rememberChat(nil, defaults: defaults)
        #expect(writes == afterNilConv, "clearing already-absent dev.openChat must not write")

        AppModel.rememberChat(conv, defaults: defaults)
        let afterRemember = writes
        #expect(afterRemember > afterNilConv)
        #expect(defaults.string(forKey: "dev.openChat") == conv.path)

        AppModel.rememberChat(conv, defaults: defaults)
        #expect(writes == afterRemember, "unchanged rememberChat must not rewrite dev.openChat")

        AppModel.rememberChat(nil, defaults: defaults)
        let afterClearRemember = writes
        #expect(afterClearRemember > afterRemember)
        #expect(defaults.object(forKey: "dev.openChat") == nil)

        AppModel.rememberChat(nil, defaults: defaults)
        #expect(writes == afterClearRemember, "second clear of dev.openChat must not write")
    }

    @Test func cellDictionariesEvictInactiveEntriesAndCleanUpByGroupAndMemoryWarning() throws {
        let (model, dir) = makeModel("cell-eviction")
        defer { try? FileManager.default.removeItem(at: dir) }

        model.cellCacheLimit = 3
        let ref1 = MachineRef(group: "g1", id: "mac")
        let ref2 = MachineRef(group: "g2", id: "mac")
        var g1Sessions: [Session] = []
        for i in 0..<8 {
            g1Sessions.append(try decodeSession(group: "g1", sessionID: "s\(i)", spaceID: "sp\(i)", workflowCall: "c\(i)"))
        }
        let g2Session = try decodeSession(group: "g2", sessionID: "keep", spaceID: "sp-keep", workflowCall: "c-keep")
        model.applySessions([ref1: g1Sessions, ref2: [g2Session]])

        // Mark s0 as active (visible) so eviction protects it across all cell dictionaries.
        let protectedKey = g1Sessions[0].key
        model.visibleSession = protectedKey

        for (idx, s) in g1Sessions.enumerated() {
            _ = model.session(s.key)
            _ = model.sessionWithLine(s.key)
            _ = model.sides(of: s.key)
            _ = model.workflow(s.key, call: "c\(idx)")
            _ = model.siblings(of: s.key)
            _ = model.childRows(s.key)
            _ = model.interactions(for: s.key)
        }

        let counts = model.cellCacheCountsForTests
        #expect(counts.session <= 3)
        #expect(counts.sessionLine <= 3)
        #expect(counts.side <= 3)
        #expect(counts.workflow <= 3)
        #expect(counts.space <= 3)
        #expect(counts.childFold <= 3)
        #expect(counts.interaction <= 3)

        // Memory warning prunes inactive entries while keeping the active visible session.
        _ = model.session(g2Session.key)
        _ = model.sessionWithLine(g2Session.key)
        _ = model.sides(of: g2Session.key)
        _ = model.workflow(g2Session.key, call: "c-keep")
        _ = model.siblings(of: g2Session.key)
        _ = model.childRows(g2Session.key)
        _ = model.interactions(for: g2Session.key)

        model.pruneInactiveCells()
        let afterPrune = model.cellCacheCountsForTests
        #expect(afterPrune.session == 1)
        #expect(afterPrune.sessionLine == 1)
        #expect(afterPrune.side == 1)
        #expect(afterPrune.workflow == 1)
        #expect(afterPrune.space == 1)
        #expect(afterPrune.childFold == 1)
        #expect(afterPrune.interaction == 1)

        // Populate g1 and g2 again, then forget g1: only g2 cells remain.
        model.visibleSession = nil
        _ = model.session(g1Sessions[1].key)
        _ = model.session(g2Session.key)
        _ = model.sessionWithLine(g1Sessions[1].key)
        _ = model.sessionWithLine(g2Session.key)
        _ = model.sides(of: g1Sessions[1].key)
        _ = model.sides(of: g2Session.key)
        _ = model.workflow(g1Sessions[1].key, call: "c1")
        _ = model.workflow(g2Session.key, call: "c-keep")
        _ = model.siblings(of: g1Sessions[1].key)
        _ = model.siblings(of: g2Session.key)
        _ = model.childRows(g1Sessions[1].key)
        _ = model.childRows(g2Session.key)
        _ = model.interactions(for: g1Sessions[1].key)
        _ = model.interactions(for: g2Session.key)

        model.forgetGroups(["g1"])
        let afterForget = model.cellCacheCountsForTests
        #expect(afterForget.session == 1)
        #expect(afterForget.sessionLine == 1)
        #expect(afterForget.side == 1)
        #expect(afterForget.workflow == 1)
        #expect(afterForget.space == 1)
        #expect(afterForget.childFold == 1)
        #expect(afterForget.interaction == 1)
    }

    @Test func cellCacheEvictionOverLimitDoesNotWidenObservationToProtectedProperties() throws {
        let (model, dir) = makeModel("eviction-observation-boundary")
        defer { try? FileManager.default.removeItem(at: dir) }

        model.cellCacheLimit = 3
        let ref = MachineRef(group: "", id: "mac")
        var sessions: [Session] = []
        for i in 0..<8 {
            sessions.append(try decodeSession(group: "", sessionID: "s\(i)", spaceID: "sp\(i)", workflowCall: "c\(i)"))
        }
        model.applySessions([ref: sessions])

        let mainAssistantJSON = """
        {"machine_id":"mac","launcher":"claude","cwd":"/work","main":"s0","conversations":[],"leaders":[]}
        """
        let mainAssistant = try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(mainAssistantJSON.utf8))
        model.assistantConfig = mainAssistant
        model.openChat = sessions[1].key
        model.visibleSession = sessions[2].key

        // Verify all three mirrors are protected by protectedSessionKeys().
        let protected = model.protectedSessionKeys()
        #expect(protected.contains(sessions[0].key), "assistantMain must remain protected")
        #expect(protected.contains(sessions[1].key), "openChat must remain protected")
        #expect(protected.contains(sessions[2].key), "visibleSession must remain protected")

        // Populate beyond cellCacheLimit inside withObservationTracking to force trim*CellsIfNeeded() -> protectedSessionKeys().
        var widenedInvalidations = 0
        withObservationTracking {
            for (idx, s) in sessions.enumerated() {
                _ = model.session(s.key)
                _ = model.sessionWithLine(s.key)
                _ = model.sides(of: s.key)
                _ = model.workflow(s.key, call: "c\(idx)")
                _ = model.siblings(of: s.key)
                _ = model.childRows(s.key)
                _ = model.interactions(for: s.key)
                _ = model.delegated(for: s.key)
                _ = model.liveRetry(s.key)
                _ = model.liveCompaction(s.key)
            }
        } onChange: {
            MainActor.assumeIsolated { widenedInvalidations += 1 }
        }

        // Mutating coarse properties read by protectedSessionKeys() must NOT invalidate the tracked body.
        model.openChat = sessions[3].key
        model.visibleSession = sessions[4].key
        let updatedAssistantJSON = """
        {"machine_id":"mac","launcher":"claude","cwd":"/work","main":"s5","conversations":[],"leaders":[]}
        """
        model.assistantConfig = try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(updatedAssistantJSON.utf8))
        model.hubGroup = "secondary"

        #expect(widenedInvalidations == 0, "cell eviction must not widen observation to openChat/visibleSession/assistantMain/hubGroup")
        #expect(model.protectedSessionKeys().contains(sessions[3].key))
        #expect(model.protectedSessionKeys().contains(sessions[4].key))
        #expect(model.openChatNow == sessions[3].key)
        #expect(model.visibleSessionNow == sessions[4].key)
    }
}
