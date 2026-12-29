import Foundation
import Observation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct InteractionStoreBoundsAndObservationTests {
    private static let repoRoot = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()

    private func makeModel(_ name: String) -> (AppModel, URL) {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("track6b-\(name)-\(UUID().uuidString)", isDirectory: true)
        let model = AppModel(stateFolder: dir)
        model.forgetRestoredForTests()
        return (model, dir)
    }

    private func decodeInteraction(
        id: String,
        group: String = "",
        machineID: String = "mac",
        sessionID: String = "s1",
        kind: String = "permission",
        createdAt: String? = "2027-01-15T08:00:05Z",
        mirrorOf: String? = nil
    ) throws -> Interaction {
        var json: [String: Any] = [
            "id": id,
            "machine_id": machineID,
            "session_id": sessionID,
            "kind": kind,
            "tool_name": "Bash"
        ]
        if let createdAt { json["created_at"] = createdAt }
        if let mirrorOf { json["mirror_of"] = mirrorOf }
        var ix = try JSON.decoder.decode(Interaction.self, from: JSONSerialization.data(withJSONObject: json))
        ix.group = group
        return ix
    }

    private func decodeAssistantState(
        main: String? = "main",
        leaders: [String] = [],
        foldRoutineRelayReplies: Bool? = nil,
        mainBackgroundToNotifications: Bool? = nil,
        agentsHighlights: Bool? = nil,
        recentTaskChats: Bool? = nil
    ) throws -> APIClient.AssistantState {
        var json: [String: Any] = [
            "machine_id": "hub",
            "launcher": "claude",
            "cwd": "/work",
            "conversations": [],
            "leaders": leaders
        ]
        if let main { json["main"] = main }
        if let foldRoutineRelayReplies { json["fold_routine_relay_replies"] = foldRoutineRelayReplies }
        if let mainBackgroundToNotifications { json["main_background_to_notifications"] = mainBackgroundToNotifications }
        if let agentsHighlights { json["agents_highlights"] = agentsHighlights }
        if let recentTaskChats { json["recent_task_chats"] = recentTaskChats }
        return try JSON.decoder.decode(
            APIClient.AssistantState.self,
            from: JSONSerialization.data(withJSONObject: json)
        )
    }

    private func decodeSessionLive(_ raw: String) throws -> SessionLive {
        try JSONDecoder().decode(SessionLive.self, from: Data(raw.utf8))
    }

    private func decodeFeedItem(id: String) throws -> FeedItem {
        let json: [String: Any] = [
            "id": id,
            "conversation": "main",
            "kind": "message",
            "at": "2027-01-15T08:00:00Z"
        ]
        return try JSON.decoder.decode(FeedItem.self, from: JSONSerialization.data(withJSONObject: json))
    }

    // MARK: - InteractionStore sorted caches & O(1) lookup

    @Test func interactionStoreCachesSortedPendingLiveAndAggregateLists() throws {
        let (model, dir) = makeModel("interaction-caches")
        defer { try? FileManager.default.removeItem(at: dir) }

        let store = model.interactionStore
        let t1 = "2027-01-15T08:00:01Z"
        let t2 = "2027-01-15T08:00:02Z"

        // Snapshot-restored cards (unobserved by live source) populate pending + aggregate, not livePending.
        let cardB = try decodeInteraction(id: "ix-b", sessionID: "s1", createdAt: t2)
        let cardA = try decodeInteraction(id: "ix-a", sessionID: "s1", createdAt: t1)
        let tieZ = try decodeInteraction(id: "ix-z", sessionID: "s1", createdAt: t1)
        store.interactions = [cardB.uid: cardB, tieZ.uid: tieZ, cardA.uid: cardA]

        #expect(store.pendingInteractions.map(\.id) == ["ix-a", "ix-z", "ix-b"])
        #expect(store.cachedPending.map(\.id) == ["ix-a", "ix-z", "ix-b"])
        #expect(store.aggregatePendingInteractions.map(\.id) == ["ix-a", "ix-z", "ix-b"])
        #expect(store.livePendingInteractions.isEmpty)

        // Confirming identical cards via replaceInteractions promotes them into cachedLivePending even when interactions did not change.
        model.replaceInteractions("", [cardB, cardA, tieZ], askedAt: .now)
        #expect(store.livePendingInteractions.map(\.id) == ["ix-a", "ix-z", "ix-b"])

        // Adding a display mirror updates pending + livePending but must NOT invalidate aggregatePendingInteractions.
        var aggregateInvalidations = 0
        withObservationTracking {
            _ = store.aggregatePendingInteractions
        } onChange: {
            MainActor.assumeIsolated { aggregateInvalidations += 1 }
        }
        let mirror = try decodeInteraction(id: "ix-m", sessionID: "s2", createdAt: "2027-01-15T08:00:03Z", mirrorOf: "ix-a")
        model.receiveLiveInteraction(mirror)

        #expect(aggregateInvalidations == 0, "adding a display mirror must not invalidate cachedAggregate")
        #expect(store.pendingInteractions.map(\.id) == ["ix-a", "ix-z", "ix-b", "ix-m"])
        #expect(store.livePendingInteractions.map(\.id) == ["ix-a", "ix-z", "ix-b", "ix-m"])
        #expect(store.aggregatePendingInteractions.map(\.id) == ["ix-a", "ix-z", "ix-b"])

        // Adding an unobserved snapshot card must NOT invalidate cachedLivePending.
        var liveInvalidations = 0
        withObservationTracking {
            _ = store.livePendingInteractions
        } onChange: {
            MainActor.assumeIsolated { liveInvalidations += 1 }
        }
        let snapshotOnly = try decodeInteraction(id: "ix-snap", sessionID: "s3", createdAt: "2027-01-15T08:00:04Z")
        store.interactions[snapshotOnly.uid] = snapshotOnly

        #expect(liveInvalidations == 0, "adding an unobserved card must not invalidate cachedLivePending")
        #expect(store.pendingInteractions.map(\.id).contains("ix-snap"))
        #expect(!store.livePendingInteractions.map(\.id).contains("ix-snap"))

        // Clearing interactions empties all three caches.
        store.interactions = [:]
        #expect(store.pendingInteractions.isEmpty)
        #expect(store.livePendingInteractions.isEmpty)
        #expect(store.aggregatePendingInteractions.isEmpty)
    }

    @Test func sessionlessCardSheetUsesO1DictionaryLookup() throws {
        let (model, dir) = makeModel("sessionless-o1")
        defer { try? FileManager.default.removeItem(at: dir) }

        let sessionless = try decodeInteraction(id: "script-1", sessionID: "", createdAt: "2027-01-15T08:00:01Z")
        #expect(model.interactions[sessionless.uid] == nil)
        model.receiveLiveInteraction(sessionless)
        #expect(model.interactions[sessionless.uid] != nil)
        model.receiveInteractionResolved(sessionless.id, assistant: nil, group: "")
        #expect(model.interactions[sessionless.uid] == nil)

        // Guard against regressing SessionlessCardSheet back to linear pendingInteractions.contains.
        let sourceURL = Self.repoRoot.appending(path: "apple/Persona/Views/Interactions/InteractionViews.swift")
        let source = try String(contentsOf: sourceURL, encoding: .utf8)
        let sheetRange = try #require(source.range(of: "struct SessionlessCardSheet"))
        let sheetSlice = source[sheetRange.lowerBound...]
        let endRange = sheetSlice.range(of: "extension Interaction {")?.lowerBound ?? sheetSlice.endIndex
        let sheetBody = String(sheetSlice[..<endRange])
        #expect(sheetBody.contains("model.interactions[interaction.uid] != nil"))
        #expect(!sheetBody.contains("model.pendingInteractions.contains"))
    }

    // MARK: - InteractionStore delegatedCells isolation & LRU cap

    @Test func delegatedCellsIsolatePerSessionAndEvictInactiveLRU() throws {
        let store = InteractionStore()
        store.cellCacheLimit = 2

        let keyA = SessionKey(group: "g1", machineID: "mac", sessionID: "sA")
        let keyB = SessionKey(group: "g1", machineID: "mac", sessionID: "sB")
        let keyC = SessionKey(group: "g1", machineID: "mac", sessionID: "sC")
        let keyOtherGroup = SessionKey(group: "g2", machineID: "mac", sessionID: "sD")

        var invalidatedA = 0
        withObservationTracking {
            _ = store.delegated(for: keyA, protected: { [keyA] }, isLive: { _ in false })
        } onChange: {
            MainActor.assumeIsolated { invalidatedA += 1 }
        }

        // Adding a delegated answer for session B must NOT invalidate session A's delegated cell.
        let qB = try decodeInteraction(id: "q-b", group: "g1", sessionID: "sB", kind: "question")
        store.keepDelegated(qB, AssistantAnswer(answers: ["q": "yes"], reason: "auto"))
        #expect(invalidatedA == 0, "delegated answer for another session must not invalidate session A's cell")
        #expect(store.delegated(for: keyB, protected: { [keyA] }, isLive: { _ in false }).map(\.id) == [qB.uid])

        // Adding a delegated answer for session A DOES invalidate A's cell.
        let qA = try decodeInteraction(id: "q-a", group: "g1", sessionID: "sA", kind: "question")
        store.keepDelegated(qA, AssistantAnswer(answers: ["q": "ok"], reason: "auto"))
        #expect(invalidatedA == 1)
        #expect(store.delegated(for: keyA, protected: { [keyA] }, isLive: { _ in false }).map(\.id) == [qA.uid])

        // Dropping B's answer must NOT invalidate A's cell.
        var invalidatedA2 = 0
        withObservationTracking {
            _ = store.delegated(for: keyA, protected: { [keyA] }, isLive: { _ in false })
        } onChange: {
            MainActor.assumeIsolated { invalidatedA2 += 1 }
        }
        store.dropDelegated(qB.uid)
        #expect(invalidatedA2 == 0)
        #expect(store.delegated(for: keyB, protected: { [keyA] }, isLive: { _ in false }).isEmpty)

        // LRU eviction keeps cell count bounded by cellCacheLimit while preserving protected keyA.
        _ = store.delegated(for: keyC, protected: { [keyA] }, isLive: { _ in false })
        #expect(store.delegatedCellCountForTests == 2)

        _ = store.delegated(for: keyOtherGroup, protected: { [keyA] }, isLive: { _ in false })
        #expect(store.delegatedCellCountForTests == 2)

        store.forgetCells(inGroups: ["g1"])
        #expect(store.delegatedCellCountForTests == 1)

        store.pruneInactiveCells(protected: [], isLive: { _ in false })
        #expect(store.delegatedCellCountForTests == 0)
    }

    // MARK: - Narrow AppModel assistant properties

    @Test func narrowAssistantPropertiesSyncAndAvoidCoarseAssistantConfigObservation() throws {
        let (model, dir) = makeModel("narrow-assistant-props")
        defer { try? FileManager.default.removeItem(at: dir) }

        model.assistantConfig = try decodeAssistantState(
            main: "main-chat",
            leaders: ["lead-1", "", "main-chat", "lead-2"],
            foldRoutineRelayReplies: true,
            mainBackgroundToNotifications: true,
            agentsHighlights: false,
            recentTaskChats: false
        )

        #expect(model.assistantLeaderIDs == ["lead-1", "lead-2"])
        #expect(model.savedAssistantLeaders == ["lead-1", "lead-2"])
        #expect(model.assistantLeaders == ["lead-1", "lead-2"])
        #expect(model.foldRoutineRelayReplies == true)
        #expect(model.mainBackgroundToNotifications == true)

        // Track all narrow properties and assistantLeaders while mutating UNRELATED assistantConfig fields.
        var leaderIDsChanges = 0
        var leadersChanges = 0
        var foldRelayChanges = 0
        var mainBgChanges = 0
        withObservationTracking {
            _ = model.assistantLeaderIDs
        } onChange: {
            MainActor.assumeIsolated { leaderIDsChanges += 1 }
        }
        withObservationTracking {
            _ = model.assistantLeaders
        } onChange: {
            MainActor.assumeIsolated { leadersChanges += 1 }
        }
        withObservationTracking {
            _ = model.foldRoutineRelayReplies
        } onChange: {
            MainActor.assumeIsolated { foldRelayChanges += 1 }
        }
        withObservationTracking {
            _ = model.mainBackgroundToNotifications
        } onChange: {
            MainActor.assumeIsolated { mainBgChanges += 1 }
        }

        // Unrelated fields change on assistantConfig.
        model.assistantConfig = try decodeAssistantState(
            main: "main-chat",
            leaders: ["lead-1", "lead-2"],
            foldRoutineRelayReplies: true,
            mainBackgroundToNotifications: true,
            agentsHighlights: true,
            recentTaskChats: true
        )

        #expect(leaderIDsChanges == 0, "unrelated assistantConfig change must not invalidate assistantLeaderIDs")
        #expect(leadersChanges == 0, "unrelated assistantConfig change must not invalidate assistantLeaders")
        #expect(foldRelayChanges == 0, "unrelated assistantConfig change must not invalidate foldRoutineRelayReplies")
        #expect(mainBgChanges == 0, "unrelated assistantConfig change must not invalidate mainBackgroundToNotifications")

        // Pending optimistic endDirectionAndPin updates assistantLeaderIDs and assistantLeaders immediately.
        let scope = model.conversationOrderScope
        let pin = APIClient.AssistantState.ConversationPin(conversationId: "lead-1", machineId: "hub")
        let token = model.conversationPinsPending.begin(.endDirectionAndPin(pin), id: "lead-1", in: scope)
        #expect(leaderIDsChanges == 1)
        #expect(leadersChanges == 1)
        #expect(model.assistantLeaderIDs == ["lead-2"])
        #expect(model.assistantLeaders == ["lead-2"])

        model.conversationPinsPending.finish(id: "lead-1", token: token, in: scope)
        #expect(model.assistantLeaderIDs == ["lead-1", "lead-2"])

        // Changing the narrow boolean flags updates and invalidates them.
        model.assistantConfig = try decodeAssistantState(
            main: "main-chat",
            leaders: ["lead-1", "lead-2"],
            foldRoutineRelayReplies: false,
            mainBackgroundToNotifications: false
        )
        #expect(foldRelayChanges == 1)
        #expect(mainBgChanges == 1)
        #expect(model.foldRoutineRelayReplies == false)
        #expect(model.mainBackgroundToNotifications == false)

        // Clearing assistantConfig resets all narrow properties.
        model.assistantConfig = nil
        #expect(model.assistantLeaderIDs.isEmpty)
        #expect(model.savedAssistantLeaders.isEmpty)
        #expect(model.assistantLeaders.isEmpty)
        #expect(model.foldRoutineRelayReplies == false)
        #expect(model.mainBackgroundToNotifications == false)
    }

    // MARK: - Bounded collections (1/3): InteractionStore reanswered & undated endedInteractionIDs

    @Test func interactionStoreCapsReansweredAndUndatedEndedInteractionIDs() {
        let store = InteractionStore()

        // 1. reanswered cap with LRU refresh on repeat updates
        let reanswerLimit = InteractionStore.reansweredLimit
        for i in 0..<reanswerLimit {
            store.noteReanswer("uid-\(i)", ["q": "v\(i)"])
        }
        // Touch uid-0 so it becomes most-recently-used and survives eviction.
        store.noteReanswer("uid-0", ["q2": "refreshed"])
        store.noteReanswer("uid-new", ["q": "latest"])

        #expect(store.reanswered.count == reanswerLimit)
        #expect(store.reanswered["uid-0"] == ["q": "v0", "q2": "refreshed"])
        #expect(store.reanswered["uid-1"] == nil, "oldest untouched reanswered entry should be evicted")
        #expect(store.reanswered["uid-new"] == ["q": "latest"])

        // 2. undated endedInteractionIDs FIFO cap (via markEndedOccurrence and direct insert)
        let endedLimit = InteractionStore.endedInteractionIDLimit
        for i in 0..<(endedLimit + 25) {
            store.markEndedOccurrence("undated-\(i)", .init(wire: nil, date: nil))
        }
        #expect(store.endedInteractionIDs.count == endedLimit)
        #expect(!store.endedInteractionIDs.contains("undated-0"))
        #expect(!store.endedInteractionIDs.contains("undated-24"))
        #expect(store.endedInteractionIDs.contains("undated-25"))
        #expect(store.endedInteractionIDs.contains("undated-\(endedLimit + 24)"))

        // Direct set mutation also enforces the cap.
        store.endedInteractionIDs.insert("direct-extra")
        #expect(store.endedInteractionIDs.count == endedLimit)
        #expect(store.endedInteractionIDs.contains("direct-extra"))
    }

    // MARK: - Bounded collections (2/3): SessionRegistry liveRetryCells & liveCompactionCells

    @Test func sessionRegistryCapsLiveRetryAndCompactionCellsWithLRU() throws {
        let registry = SessionRegistry()
        registry.cellCacheLimit = 3

        let retryLive = try decodeSessionLive(
            #"{"verb":"Working","elapsed_s":5,"retry_error":"429 Synthetic rate limit","retry_attempt":2,"retry_max":5}"#
        )
        let compactionLive = try decodeSessionLive(
            #"{"verb":"Compacting conversation","elapsed_s":4,"at":"2027-01-15T08:00:00Z"}"#
        )

        let keys = (0..<6).map { SessionKey(group: "g1", machineID: "mac", sessionID: "s\($0)") }
        let protected: Set<SessionKey> = [keys[0]]

        // Populate liveRetryCells beyond cellCacheLimit; protected key 0 survives eviction with its retry state intact.
        for key in keys {
            registry.updateLiveStatus(key, retryLive, working: true, subscribed: true, protected: { protected })
            _ = registry.liveRetry(key, protected: { protected })
        }
        #expect(registry.liveCellCountsForTests.liveRetry <= 3)
        #expect(registry.liveRetry(keys[0], protected: { protected }) != nil)

        // Populate liveCompactionCells beyond cellCacheLimit; protected key 0 survives eviction with compaction intact.
        for key in keys {
            registry.updateLiveStatus(key, compactionLive, working: true, subscribed: true, protected: { protected })
            _ = registry.liveCompaction(key, protected: { protected })
        }
        #expect(registry.liveCellCountsForTests.liveCompaction <= 3)
        #expect(registry.hasLiveCompaction(keys[0]))

        // Group cleanup and inactive pruning remove live cells cleanly.
        let otherGroup = SessionKey(group: "g2", machineID: "mac", sessionID: "keep")
        registry.updateLiveStatus(otherGroup, compactionLive, working: true, subscribed: true, protected: { protected })
        registry.forget(groups: ["g1"])
        #expect(registry.liveCellCountsForTests.liveCompaction == 1)

        registry.pruneInactive(protected: [])
        #expect(registry.liveCellCountsForTests.liveRetry == 0)
        #expect(registry.liveCellCountsForTests.liveCompaction == 0)
    }

    // MARK: - Bounded collections (3/3): TasksStore message/undone sets

    @Test func tasksStoreCapsLaterSentFiledAndUndoneSets() throws {
        let store = TasksStore(toast: { _ in })
        let limit = TasksStore.messageStateLimit
        let overflow = 20

        for i in 0..<(limit + overflow) {
            store.later("later-\(i)")
            store.recordSentMessage("sent-\(i)")
            store.recordFiledMessage("filed-\(i)")
            store.recordUndone("undo-\(i)")
        }

        #expect(store.laterMessageCountForTests == limit)
        #expect(store.sentMessages.count == limit)
        #expect(store.filedMessages.count == limit)
        #expect(store.undone.count == limit)

        // Oldest entries are evicted FIFO while newest remain.
        #expect(!store.isLater(try decodeFeedItem(id: "later-0")))
        #expect(store.isLater(try decodeFeedItem(id: "later-\(limit + overflow - 1)")))
        #expect(!store.sentMessages.contains("sent-0"))
        #expect(store.sentMessages.contains("sent-\(limit + overflow - 1)"))
        #expect(!store.filedMessages.contains("filed-0"))
        #expect(store.filedMessages.contains("filed-\(limit + overflow - 1)"))
        #expect(!store.undone.contains("undo-0"))
        #expect(store.undone.contains("undo-\(limit + overflow - 1)"))

        // Removing with unlater and resetting with forget() keep counts consistent.
        store.unlater("later-\(limit + overflow - 1)")
        #expect(store.laterMessageCountForTests == limit - 1)

        store.forget()
        #expect(store.laterMessageCountForTests == 0)
        #expect(store.sentMessages.isEmpty)
        #expect(store.filedMessages.isEmpty)
        #expect(store.undone.isEmpty)
    }
}
