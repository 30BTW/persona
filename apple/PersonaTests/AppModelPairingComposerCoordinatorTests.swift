import Foundation
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct AppModelPairingComposerCoordinatorTests {
    private func isolatedSuite() -> UserDefaults {
        let name = "AppModelPairingComposerCoordinatorTests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return defaults
    }

    private func makeModel(
        stateFolder: URL? = nil,
        readHubRegistry: @escaping () -> HubStore.Loaded = { .registry(HubRegistry()) },
        hubSelectionDefaults: UserDefaults? = nil,
        homeDefaults: UserDefaults? = nil,
        deferBootDraftsLoad: Bool = false
    ) -> AppModel {
        let folder = stateFolder ?? FileManager.default.temporaryDirectory
            .appending(path: "pairing-composer-\(UUID().uuidString)")
        let hubDefaults = hubSelectionDefaults ?? isolatedSuite()
        return AppModel(
            stateFolder: folder,
            readHubRegistry: readHubRegistry,
            hubSelectionDefaults: hubDefaults,
            homeDefaults: homeDefaults,
            deferBootDraftsLoad: deferBootDraftsLoad
        )
    }

    // MARK: - HubPairingCoordinator

    @Test func rememberHubGroupPersistsViaPrefKeyAndSkipsRedundantWrites() {
        let defaults = isolatedSuite()
        let coordinator = HubPairingCoordinator(hubGroup: "", hubSelectionDefaults: defaults)

        coordinator.rememberHubGroup("hub-a")
        #expect(coordinator.hubGroup == "hub-a")
        #expect(defaults.pref(.hubGroup) == "hub-a")

        // Setting the same group again is a no-op.
        coordinator.rememberHubGroup("hub-a")
        #expect(coordinator.hubGroup == "hub-a")

        coordinator.rememberHubGroup("hub-b")
        #expect(coordinator.hubGroup == "hub-b")
        #expect(defaults.pref(.hubGroup) == "hub-b")
    }

    @Test func saveRegistryHonorsTestHookAndAppModelForwardsState() throws {
        let defaults = isolatedSuite()
        let model = makeModel(hubSelectionDefaults: defaults)
        var captured: HubRegistry?
        model.saveRegistryForTests = { captured = $0 }

        var registry = HubRegistry()
        let url = try #require(URL(string: "https://hub-a.example.com"))
        let hub = PairedHub(config: ServerConfig(url: url, token: "tok-a"), group: "g-a", hubID: "hid-a")
        registry.hubs = [hub]

        model.saveRegistry(registry)
        #expect(captured?.hubs.count == 1)
        #expect(captured?.hubs.first?.hubID == "hid-a")
        #expect(model.hubPairing.saveRegistryForTests != nil)

        model.rememberHubGroup("g-a")
        #expect(model.hubGroup == "g-a")
        #expect(model.hubPairing.hubGroup == "g-a")
        #expect(defaults.pref(.hubGroup) == "g-a")
    }

    @Test func existingHubIndexMatchesHubIDBeforeURLAndRejectsMismatchedID() throws {
        let urlA = try #require(URL(string: "https://hub-a.example.com:8443"))
        let urlB = try #require(URL(string: "https://hub-b.example.com:8443"))
        var registry = HubRegistry()
        registry.hubs = [
            PairedHub(config: ServerConfig(url: urlA, token: "t1"), group: "g1", hubID: "hub-1"),
            PairedHub(config: ServerConfig(url: urlB, token: "t2"), group: "g2", hubID: nil),
        ]

        #expect(HubPairingCoordinator.existingHubIndex(in: registry, hubID: "hub-1", urls: [urlB]) == 0)
        #expect(HubPairingCoordinator.existingHubIndex(in: registry, hubID: nil, urls: [urlB]) == 1)
        // A different hubID must not match a hub that already carries a known hubID even if URL collides.
        #expect(HubPairingCoordinator.existingHubIndex(in: registry, hubID: "hub-other", urls: [urlA]) == nil)
    }

    @Test func prefKeyWritesRoundTripForAppModelPreferences() {
        let defaults = isolatedSuite()
        let key = SessionKey(group: "g1", machineID: "m1", sessionID: "s1")

        AppModel.rememberChat(key, defaults: defaults)
        #expect(defaults.pref(.devOpenChat) == key.path)
        AppModel.rememberChat(nil, defaults: defaults)
        #expect(defaults.pref(.devOpenChat) == nil)

        #expect(defaults.setPref("chats", for: .appTab))
        #expect(!defaults.setPref("chats", for: .appTab))
        #expect(defaults.pref(.appTab) == "chats")

        // Empty string writes distinguish "explicitly chose New Chat" ("") from "never chosen" (nil).
        #expect(defaults.pref(.assistantCurrent) == nil)
        #expect(defaults.setPref("", for: .assistantCurrent))
        #expect(defaults.pref(.assistantCurrent) == "")
        #expect(!defaults.setPref("", for: .assistantCurrent))

        #expect(defaults.setPref(["g1": true], for: .manualReadByGroup))
        #expect(!defaults.setPref(["g1": true], for: .manualReadByGroup))
        #expect(defaults.pref(.manualReadByGroup) == ["g1": true])

        #expect(defaults.setPref(["notice-1"], for: .hubNoticeDismissed))
        #expect(!defaults.setPref(["notice-1"], for: .hubNoticeDismissed))
        #expect(defaults.pref(.hubNoticeDismissed) == ["notice-1"])
    }

    // MARK: - ComposerDeliveryCoordinator

    @Test func draftStateAndSingleKeySetDraftSyncCellAndMarksWithoutFullScans() {
        let model = makeModel()
        let keyA = SessionKey(group: "g1", machineID: "m1", sessionID: "s1")
        let keyB = SessionKey(group: "g1", machineID: "m1", sessionID: "s2")

        let cellA = model.draftState(keyA)
        #expect(cellA.isEmpty)
        #expect(!model.draftMarks.contains(keyA))

        let scansBefore = model.fullDraftMarkScans
        model.setDraft("hello world", for: keyA)
        #expect(cellA.text == "hello world")
        #expect(cellA.hasText)
        #expect(model.drafts[keyA] == "hello world")
        #expect(model.draftMarks.contains(keyA))
        #expect(model.composerDelivery.draftMarks.contains(keyA))
        #expect(model.fullDraftMarkScans == scansBefore)

        model.moveDraft(from: keyA, to: keyB)
        #expect(model.drafts[keyA] == nil)
        #expect(model.drafts[keyB] == "hello world")
        #expect(!model.draftMarks.contains(keyA))
        #expect(model.draftMarks.contains(keyB))

        model.clearAllComposerDrafts()
        #expect(model.drafts.isEmpty)
        #expect(model.draftMarks.isEmpty)
        #expect(model.composerDelivery.bootResetAllDrafts)
    }

    @Test func applyLoadedComposerDraftsPreservesEarlyEditsAndClearedGroups() {
        let model = makeModel(deferBootDraftsLoad: true)
        let keptKey = SessionKey(group: "g1", machineID: "m1", sessionID: "s-disk")
        let editedKey = SessionKey(group: "g1", machineID: "m1", sessionID: "s-edited")
        let clearedKey = SessionKey(group: "g-gone", machineID: "m2", sessionID: "s-gone")

        model.setDraft("typed-early", for: editedKey)
        model.bootClearedGroups.insert("g-gone")

        model.applyLoadedComposerDrafts(
            drafts: [
                keptKey: "from-disk",
                editedKey: "stale-disk",
                clearedKey: "removed-group-disk",
            ],
            contexts: [:],
            comments: [:]
        )

        #expect(model.bootDraftsLoaded)
        #expect(model.drafts[keptKey] == "from-disk")
        #expect(model.drafts[editedKey] == "typed-early")
        #expect(model.drafts[clearedKey] == nil)
    }

    @Test func directSendDidNotDeliverClassifiesExplicitAndClientErrors() {
        let deliveredNone = APIError(status: 500, message: "err", fields: ["delivered": "none"])
        let client400 = APIError(status: 400, message: "bad request", fields: [:])
        let timeout408 = APIError(status: 408, message: "timeout", fields: [:])
        let unknownDelivery = APIError(status: 409, message: "conflict", fields: ["delivered": "unknown"])

        #expect(ComposerDeliveryCoordinator.directSendDidNotDeliver(deliveredNone))
        #expect(ComposerDeliveryCoordinator.directSendDidNotDeliver(client400))
        #expect(!ComposerDeliveryCoordinator.directSendDidNotDeliver(timeout408))
        #expect(!ComposerDeliveryCoordinator.directSendDidNotDeliver(unknownDelivery))
    }

    @Test func releaseAllSeenHonorsSeenRowsPolicy() {
        let coordinator = ComposerDeliveryCoordinator()
        let key = SessionKey(group: "g1", machineID: "m1", sessionID: "s1")
        coordinator.seenThisVisit = [key: .unread]
        coordinator.batchSeenPending = [key]

        coordinator.releaseAllSeen(keeping: [key: .justFinished], seenRows: .stay)
        #expect(coordinator.seenThisVisit.isEmpty)
        #expect(coordinator.batchSeenPending.isEmpty)
        #expect(coordinator.shownThisVisit == [key: .justFinished])

        coordinator.releaseAllSeen(keeping: [key: .unread], seenRows: .leave)
        #expect(coordinator.shownThisVisit.isEmpty)
    }
}
