import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct AppModelAssistantChatCoordinatorTests {
    private func makeModel() -> AppModel {
        let folder = FileManager.default.temporaryDirectory
            .appending(path: "assistant-chat-subs-\(UUID().uuidString)")
        let suiteName = "AppModelAssistantChatCoordinatorTests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defaults.removePersistentDomain(forName: suiteName)
        return AppModel(
            stateFolder: folder,
            readHubRegistry: { .registry(HubRegistry()) },
            hubSelectionDefaults: defaults,
            homeDefaults: nil
        )
    }

    // MARK: - AssistantDomainStore

    @Test func assistantConfigSyncsNarrowObservablePropertiesAndAppModelForwards() throws {
        let model = makeModel()
        let json = """
        {
          "machine_id": "m1",
          "launcher": "claude",
          "cwd": "",
          "conversations": [],
          "main": "main-1",
          "leaders": ["main-1", "dir-1", "dir-2"],
          "agents_highlights": true,
          "visual_answers_density": "compact",
          "intelligent_ui_v1": true,
          "fold_routine_relay_replies": true,
          "main_background_to_notifications": true,
          "conversation_pins_supported": true,
          "conversation_pins_orthogonal": true,
          "pinned_conversations": [{"conversation_id": "pin-1", "machine_id": "m1"}]
        }
        """
        let state = try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(json.utf8))
        model.assistantConfig = state

        #expect(model.assistantDomain.assistantMainID == "main-1")
        #expect(model.assistantMainID == "main-1")
        #expect(model.assistantDomain.agentsHighlightsEnabled)
        #expect(model.agentsHighlightsEnabled)
        #expect(model.assistantDomain.visualAnswersDensity == .compact)
        #expect(model.visualAnswersDensity == .compact)
        #expect(model.assistantDomain.intelligentUIV1Enabled)
        #expect(model.intelligentUIV1Enabled)
        #expect(model.assistantDomain.foldRoutineRelayReplies)
        #expect(model.foldRoutineRelayReplies)
        #expect(model.assistantDomain.mainBackgroundToNotifications)
        #expect(model.mainBackgroundToNotifications)
        #expect(model.savedAssistantLeaders == ["dir-1", "dir-2"])
        #expect(model.assistantLeaderIDs == ["dir-1", "dir-2"])
        #expect(model.isConversationPinned("pin-1"))
    }

    @Test func assistantDomainPureRulesMatchExpectedSemantics() {
        #expect(AssistantDomainStore.assistantSettingsConcerns(
            eventManager: "work", shownManager: "work", defaultManager: "assistant", loadedManager: nil
        ))
        #expect(!AssistantDomainStore.assistantSettingsConcerns(
            eventManager: "other", shownManager: "work", defaultManager: "assistant", loadedManager: nil
        ))
        #expect(AssistantDomainStore.backgroundFolded(placement: false, assistant: true) == false)
        #expect(AssistantDomainStore.backgroundFolded(placement: nil, assistant: false) == false)
        #expect(AssistantDomainStore.backgroundFolded(placement: nil, assistant: nil) == true)

        let prevMain = SessionKey(group: "g", machineID: "m1", sessionID: "main-1")
        let nextMain = SessionKey(group: "g", machineID: "m1", sessionID: "main-2")
        let side = SessionKey(group: "g", machineID: "m1", sessionID: "side-1")
        #expect(AssistantDomainStore.followingMainRoute(current: prevMain, previous: prevMain, updated: nextMain, mainID: "main-2") == nextMain)
        #expect(AssistantDomainStore.followingMainRoute(current: side, previous: prevMain, updated: nextMain, mainID: "main-2") == side)
    }

    @Test func assistantSettingsSequenceFencesStaleReads() {
        let store = AssistantDomainStore()
        let first = store.beginAssistantSettingsRead()
        let second = store.beginAssistantSettingsRead()
        #expect(second == first + 1)

        let model = makeModel()
        let staleSeq = first
        #expect(model.beginAssistantSettingsRead() > 0)
        #expect(store.assistantSettingsReadSequence == second)
        #expect(staleSeq < second)
    }

    // MARK: - ChatSubscriptionManager

    @Test func subscriptionReferenceCountingAndVisibilityStackCoordinateCleanly() {
        let model = makeModel()
        let key = SessionKey(group: "g1", machineID: "m1", sessionID: "s1")
        let ownerA = UUID()
        let ownerB = UUID()

        model.subscribe(key, by: ownerA)
        model.subscribe(key, by: ownerB)
        #expect(model.isSubscribed(key))
        #expect(model.isSubscribed(key, by: ownerA))
        #expect(model.isSubscribed(key, by: ownerB))
        #expect(model.chatSubscriptions.isSubscribed(key))

        model.unsubscribe(key, by: ownerA)
        #expect(model.isSubscribed(key))
        #expect(!model.isSubscribed(key, by: ownerA))
        #expect(model.isSubscribed(key, by: ownerB))

        model.unsubscribe(key, by: ownerB)
        #expect(!model.isSubscribed(key))
        #expect(!model.chatSubscriptions.isSubscribed(key))

        let key2 = SessionKey(group: "g1", machineID: "m1", sessionID: "s2")
        model.show(key, by: ownerA)
        #expect(model.visibleSession == key)
        model.show(key2, by: ownerB)
        #expect(model.visibleSession == key2)
        #expect(model.activeTimelineConversations().contains("s1"))
        #expect(model.activeTimelineConversations().contains("s2"))

        model.hide(by: ownerB)
        #expect(model.visibleSession == key)
        model.hide(by: ownerA)
        #expect(model.visibleSession == nil)
    }

    @Test func itemsAutoRetryCancellationAndETagCacheEvictionWorkOnManager() throws {
        let manager = ChatSubscriptionManager()
        let key = SessionKey(group: "g1", machineID: "m1", sessionID: "s1")

        manager.itemsRetryDelaysForTests = [0.5, 2.0]
        #expect(manager.itemsRetryDelay(forAttempt: 0) == 0.5)
        #expect(manager.itemsRetryDelay(forAttempt: 1) == 2.0)
        #expect(manager.itemsRetryDelay(forAttempt: 2) == nil)

        manager.itemsLoadGenerations[key] = 3
        manager.itemsRetryAttempts[key] = 1
        manager.cancelItemsAutoRetry(key, invalidateGeneration: true)
        #expect(manager.itemsLoadGenerations[key] == 4)
        #expect(manager.itemsRetryAttempts[key] == nil)

        let url = try #require(URL(string: "https://hub.example.com"))
        var cache = ItemsETagCache()
        for idx in 0..<(ItemsETagCache.maxSessions + 5) {
            let k = SessionKey(group: "g", machineID: "m", sessionID: "s-\(idx)")
            let scope = ItemsETagCache.Scope.after(hubURL: url, afterSeq: idx, history: nil, clearFloorSeq: nil)
            cache.record("etag-\(idx)", for: k, scope: scope)
        }
        #expect(cache.count == ItemsETagCache.maxSessions)
        let oldest = SessionKey(group: "g", machineID: "m", sessionID: "s-0")
        let oldestScope = ItemsETagCache.Scope.after(hubURL: url, afterSeq: 0, history: nil, clearFloorSeq: nil)
        #expect(cache.etag(for: oldest, scope: oldestScope) == nil)
    }

    @Test func missingSessionDetailTrackingTracksOnlyHeldChats() {
        let model = makeModel()
        let key = SessionKey(group: "g1", machineID: "m1", sessionID: "missing-1")

        // Unheld chat is ignored.
        model.noteMissingSessionDetail(key)
        #expect(model.missingSessionReason(key) == nil)

        // Open chat records and reports missing reason until cleared.
        model.openChat = key
        model.noteMissingSessionDetail(key)
        #expect(model.missingSessionDetails.contains(key))
        #expect(model.missingSessionReason(key) != nil)

        model.clearMissingSessionDetail(key)
        #expect(model.missingSessionReason(key) == nil)
    }
}
