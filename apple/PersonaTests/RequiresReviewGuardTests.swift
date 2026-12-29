import BeautifulUI
import Foundation
import Synchronization
import Testing
import UserNotifications
@testable import Persona
import PersonaWire

/// Manager-owned `requires_review: true` permission cards (PR #44271, Refs #28613): every quick-Allow path
/// (list rows, notifications, Live Activity, Siri, urgent call, Watch) must refuse one-tap Allow and require
/// opening the complete card, while Deny and ordinary cards keep their existing behavior and the full card
/// still allows approval.
@MainActor
struct RequiresReviewGuardTests {
    private static let occurrence = "2026-12-27T07:00:00.000000001Z"

    private static func decodeInteraction(_ extraFields: String, id: String = "ix_tone_proposal_sample") throws -> Interaction {
        let prefix = extraFields.isEmpty ? "" : "," + extraFields
        let raw = #"""
        {"id":"\#(id)","machine_id":"m1","session_id":"s1","kind":"permission",
         "created_at":"\#(occurrence)","tool_name":"persona_settings","always_honored":false,
         "summary":"Proposal from example-assistant: 1 card updated.\nSee https://example.com/guide for details."\#(prefix)}
        """#
        return try JSON.decoder.decode(Interaction.self, from: Data(raw.utf8))
    }

    private final class StubSpeech: UrgentCallSpeech {
        var lines: [String]
        var said: [String] = []
        init(_ lines: [String]) { self.lines = lines }
        func say(_ text: String) async { said.append(text) }
        func listen() async -> String? { lines.isEmpty ? nil : lines.removeFirst() }
        func stop() {}
        func stopListening() {}
        var canHear: Bool { true }
    }

    private final class FakeFleetHub: Sendable {
        let answers = Mutex<[Resolution]>([])
        let cards: [Interaction]
        init(_ cards: [Interaction]) { self.cards = cards }

        var hub: FleetActions.Hub {
            FleetActions.Hub(cards: { self.cards },
                             resolve: { r in self.answers.withLock { $0.append(r) } })
        }
        var answered: [Resolution] { answers.withLock { $0 } }
    }

    @Test func requiresReviewWireDecodingAndRequiresInputContract() throws {
        let topLevelTrue = try Self.decodeInteraction(#""requires_review":true"#)
        #expect(topLevelTrue.requiresReview == true)
        #expect(topLevelTrue.requiresFullCardReview)
        #expect(topLevelTrue.requiresInput)
        #expect(!topLevelTrue.requiresFieldInput)

        // Mirrored card.requires_review also triggers requiresInput even if top-level is omitted.
        let cardOnlyTrue = try Self.decodeInteraction(#""card":{"card_class":"approve","requires_review":true}"#, id: "ix_review_card_only")
        #expect(cardOnlyTrue.requiresReview == nil)
        #expect(cardOnlyTrue.card?.requiresReview == true)
        #expect(cardOnlyTrue.requiresFullCardReview)
        #expect(cardOnlyTrue.requiresInput)
        #expect(!cardOnlyTrue.requiresFieldInput)

        // Explicit false and omitted stay quick-approvable.
        let explicitFalse = try Self.decodeInteraction(#""requires_review":false,"card":{"card_class":"approve","requires_review":false}"#, id: "ix_plain_false")
        #expect(explicitFalse.requiresReview == false)
        #expect(explicitFalse.card?.requiresReview == false)
        #expect(!explicitFalse.requiresFullCardReview)
        #expect(!explicitFalse.requiresInput)

        let omitted = try Self.decodeInteraction("", id: "ix_plain_omitted")
        #expect(omitted.requiresReview == nil)
        #expect(!omitted.requiresFullCardReview)
        #expect(!omitted.requiresInput)

        // Malformed requires_review value must not drop the card.
        let malformed = try Self.decodeInteraction(#""requires_review":"yes""#, id: "ix_malformed")
        #expect(malformed.id == "ix_malformed")
        #expect(malformed.requiresReview == nil)
        #expect(!malformed.requiresFullCardReview)
        #expect(!malformed.requiresInput)

        // Round-trip through JSON encoder/decoder preserves requires_review and requiresInput.
        let encoded = try JSON.encoder.encode(topLevelTrue)
        let roundTripped = try JSON.decoder.decode(Interaction.self, from: encoded)
        #expect(roundTripped.requiresReview == true)
        #expect(roundTripped.requiresFullCardReview)
        #expect(roundTripped.requiresInput)
        let encodedObject = try #require(try JSONSerialization.jsonObject(with: encoded) as? [String: Any])
        #expect(encodedObject["requires_review"] as? Bool == true)

        let omittedEncoded = try JSON.encoder.encode(omitted)
        let omittedObject = try #require(try JSONSerialization.jsonObject(with: omittedEncoded) as? [String: Any])
        #expect(omittedObject["requires_review"] == nil)
    }

    @Test func previewListRowAndNotificationCategoryRequireOpeningFullCard() throws {
        let reviewed = try Self.decodeInteraction(#""requires_review":true,"card":{"card_class":"approve","requires_review":true}"#)
        let cardOnly = try Self.decodeInteraction(#""card":{"card_class":"approve","requires_review":true}"#, id: "ix_card_only")
        let withFields = try Self.decodeInteraction(#""fields":[{"key":"token","label":"Token","secret":true}]"#, id: "ix_fields")
        let ordinary = try Self.decodeInteraction(#""requires_review":false"#, id: "ix_ordinary")
        let legacy = try Self.decodeInteraction("", id: "ix_legacy")

        // List / Needs-you preview row switches from quick Allow/Deny to Open to Review.
        #expect(InteractionPreviewCard.permissionPresentation(for: reviewed) == .openToReview)
        #expect(InteractionPreviewCard.permissionPresentation(for: cardOnly) == .openToReview)
        #expect(InteractionPreviewCard.permissionPresentation(for: withFields) == .openToFillIn)
        #expect(InteractionPreviewCard.permissionPresentation(for: ordinary) == .quickAllowDeny)
        #expect(InteractionPreviewCard.permissionPresentation(for: legacy) == .quickAllowDeny)

        // Notification category omits quick-Allow buttons for requires_review cards.
        #expect(NotificationActions.category(for: reviewed) == NotificationActions.inputCategory)
        #expect(NotificationActions.category(for: cardOnly) == NotificationActions.inputCategory)
        #expect(NotificationActions.category(for: ordinary) == NotificationActions.category(.permission))
        #expect(NotificationActions.category(for: legacy) == NotificationActions.category(.permission))
    }

    @Test func siriAndNotificationAndLiveActivityBlockQuickAllowWhileKeepingDeny() async throws {
        let reviewed = try Self.decodeInteraction(#""requires_review":true,"card":{"card_class":"approve","requires_review":true}"#)
        let ordinary = try Self.decodeInteraction(#""requires_review":false"#, id: "ix_ordinary")

        // Siri / ApproveFirstIntent refuses one-tap approval for requires_review cards, keeps ordinary cards.
        #expect(ApproveFirstIntent.resolution(for: reviewed) == nil)
        #expect(ApproveFirstIntent.resolution(for: ordinary) == Resolution(allow: true))

        // Notification action gate refuses Allow while permitting Deny; ordinary card allows both.
        #expect(!NotificationActions.answerable(reviewed.id, occurrence: Self.occurrence, action: NotificationActions.allow, among: [reviewed]))
        #expect(NotificationActions.answerable(reviewed.id, occurrence: Self.occurrence, action: NotificationActions.deny, among: [reviewed]))
        #expect(NotificationActions.answerable(ordinary.id, occurrence: Self.occurrence, action: NotificationActions.allow, among: [ordinary]))

        // Push userInfo carrying requires_review blocks Allow even before pendingInteractions are loaded.
        #expect(!NotificationActions.answerable(reviewed.id, occurrence: Self.occurrence, action: NotificationActions.allow,
                                                requiresReview: PushCrypto.payloadRequiresReview(["requires_review": true]), among: []))
        #expect(!NotificationActions.answerable(reviewed.id, occurrence: Self.occurrence, action: NotificationActions.allow,
                                                requiresReview: PushCrypto.payloadRequiresReview(["card": ["requires_review": true]]), among: []))
        #expect(NotificationActions.answerable(reviewed.id, occurrence: Self.occurrence, action: NotificationActions.deny,
                                               requiresReview: PushCrypto.payloadRequiresReview(["requires_review": true]), among: []))

        // Cold-launch notification Allow fetches live cards and blocks requires_review without calling resolve.
        let coldFetchCount = Mutex(0)
        let coldResolved = Mutex<[Resolution]>([])
        await #expect(throws: OutboundSenderError.needsInAppConfirmation) {
            try await NotificationActions.resolveAction(
                reviewed.id, group: "", Resolution(allow: true), occurrence: Self.occurrence,
                action: NotificationActions.allow, loaded: [],
                fetchCards: {
                    coldFetchCount.withLock { $0 += 1 }
                    return [reviewed]
                },
                resolve: { r in coldResolved.withLock { $0.append(r) } }
            )
        }
        #expect(coldFetchCount.withLock { $0 } == 1)
        #expect(coldResolved.withLock { $0 }.isEmpty)

        // Cold-launch notification Deny proceeds without blocking, and loaded ordinary Allow needs no refetch.
        let ordinaryFetchCount = Mutex(0)
        let ordinaryResolved = Mutex<[Resolution]>([])
        try await NotificationActions.resolveAction(
            ordinary.id, group: "", Resolution(allow: true), occurrence: Self.occurrence,
            action: NotificationActions.allow, loaded: [ordinary],
            fetchCards: {
                ordinaryFetchCount.withLock { $0 += 1 }
                return [ordinary]
            },
            resolve: { r in ordinaryResolved.withLock { $0.append(r) } }
        )
        #expect(ordinaryFetchCount.withLock { $0 } == 0)
        #expect(ordinaryResolved.withLock { $0 } == [Resolution(allow: true)])

        let denyResolved = Mutex<[Resolution]>([])
        try await NotificationActions.resolveAction(
            reviewed.id, group: "", Resolution(allow: false), occurrence: Self.occurrence,
            action: NotificationActions.deny, loaded: [],
            fetchCards: { [reviewed] },
            resolve: { r in denyResolved.withLock { $0.append(r) } }
        )
        #expect(denyResolved.withLock { $0 } == [Resolution(allow: false)])

        // Sealed push payload with requires_review downgrades INTERACTION_PERMISSION to INTERACTION_INPUT.
        let reviewedPushContent = UNMutableNotificationContent()
        PushCrypto.apply([
            "aps": ["alert": ["title": "Approval needed", "body": "Tone update"], "category": "INTERACTION_PERMISSION"],
            "interaction_id": reviewed.id,
            "requires_review": true,
        ], to: reviewedPushContent)
        #expect(reviewedPushContent.categoryIdentifier == NotificationActions.inputCategory)

        let cardReviewedPushContent = UNMutableNotificationContent()
        PushCrypto.apply([
            "aps": ["alert": ["title": "Approval needed", "body": "Tone update"], "category": "INTERACTION_PERMISSION"],
            "interaction_id": reviewed.id,
            "card": ["card_class": "approve", "requires_review": true],
        ], to: cardReviewedPushContent)
        #expect(cardReviewedPushContent.categoryIdentifier == NotificationActions.inputCategory)

        let ordinaryPushContent = UNMutableNotificationContent()
        PushCrypto.apply([
            "aps": ["alert": ["title": "Approval needed", "body": "Run tests"], "category": "INTERACTION_PERMISSION"],
            "interaction_id": ordinary.id,
            "requires_review": false,
        ], to: ordinaryPushContent)
        #expect(ordinaryPushContent.categoryIdentifier == NotificationActions.category(.permission))

        // Live Activity FleetState hides quick Allow for requires_review permission cards while keeping Deny bound.
        let fleet = FleetState(phase: .needsYou, needsYou: 2, items: [
            FleetState.Item(id: "m1/s1", title: "Sample Session", kind: .permission,
                            detail: "Tone proposal", interaction: reviewed.id, interactionCreatedAt: Self.occurrence),
            FleetState.Item(id: "m1/s2", title: "Build check", kind: .permission,
                            detail: "Run tests", interaction: ordinary.id, interactionCreatedAt: Self.occurrence),
        ])
        let guardedFleet = fleet.hidingQuickApprove(for: [reviewed.id])
        #expect(guardedFleet.items[0].interaction == reviewed.id)
        #expect(guardedFleet.items[0].interactionCreatedAt == Self.occurrence)
        #expect(guardedFleet.items[0].allowBlocked)
        #expect(guardedFleet.items[0].actionButtons == .permissionDenyOnly)
        #expect(guardedFleet.items[1].interaction == ordinary.id)
        #expect(!guardedFleet.items[1].allowBlocked)
        #expect(guardedFleet.items[1].actionButtons == .permissionAllowDeny)
        #expect(guardedFleet.firstActionable?.interaction == reviewed.id)

        // Live Activity FleetActions refuses Allow both when loaded and when fetched from hub; Deny still succeeds.
        for loaded in [[reviewed], []] {
            let allowHub = FakeFleetHub([reviewed])
            await #expect(throws: OutboundSenderError.needsInAppConfirmation) {
                try await FleetActions.settle(.allow, reviewed.id, group: "", occurrence: Self.occurrence, loaded: loaded) {
                    try await $0(allowHub.hub)
                }
            }
            #expect(allowHub.answered.isEmpty)

            let denyHub = FakeFleetHub([reviewed])
            try await FleetActions.settle(.deny, reviewed.id, group: "", occurrence: Self.occurrence, loaded: loaded) {
                try await $0(denyHub.hub)
            }
            #expect(denyHub.answered == [FleetActions.resolution(.deny)])
        }
    }

    @Test func watchPolicyAndProjectionAndUrgentCallAndSnapshotRefreshBlockQuickAllow() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "requires-review-watch-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        let reviewed = try Self.decodeInteraction(#""requires_review":true,"card":{"card_class":"approve","requires_review":true}"#)
        let withFields = try Self.decodeInteraction(#""fields":[{"key":"password","label":"Password","secret":true}]"#, id: "ix_watch_fields")
        let ordinary = try Self.decodeInteraction("", id: "ix_watch_plain")

        // Watch permission policy hides Allow with the review-on-iPhone guidance and blocks Allow resolution while keeping Deny.
        #expect(WatchPermissionPolicy.action(for: reviewed) == .reviewOnPhone)
        #expect(WatchPermissionPolicy.action(for: ordinary, latest: reviewed) == .reviewOnPhone)
        #expect(WatchPermissionPolicy.action(for: withFields) == .fillOnPhoneOrComputer)
        #expect(WatchPermissionPolicy.action(for: ordinary) == .allow)
        #expect(!WatchPermissionPolicy.canResolve(reviewed, resolution: Resolution(allow: true)))
        #expect(!WatchPermissionPolicy.canResolve(ordinary, latest: reviewed, resolution: Resolution(allow: true)))
        #expect(WatchPermissionPolicy.canResolve(reviewed, resolution: Resolution(allow: false)))
        #expect(WatchPermissionPolicy.canResolve(reviewed, resolution: .dismissed))
        #expect(WatchPermissionPolicy.canResolve(ordinary, resolution: Resolution(allow: true)))

        // Watch summary projection preserves requires_review and requiresInput across JSON encoding.
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        let initialWithoutFlag = try Self.decodeInteraction("", id: reviewed.id)
        model.replaceInteractions("", [initialWithoutFlag, ordinary], askedAt: Date(timeIntervalSince1970: 1_800_000_000))
        #expect(model.pendingInteractions.first { $0.id == reviewed.id }?.requiresInput == false)

        // Same-occurrence refresh from authoritative snapshot installs requires_review: true.
        model.replaceInteractions("", [reviewed, ordinary], askedAt: Date(timeIntervalSince1970: 1_800_000_005))
        #expect(model.pendingInteractions.first { $0.id == reviewed.id }?.requiresReview == true)
        #expect(model.pendingInteractions.first { $0.id == reviewed.id }?.requiresInput == true)

        let summaryData = try JSON.encoder.encode(model.watchSummary())
        let watchSummary = try JSON.decoder.decode(WatchSummary.self, from: summaryData)
        #expect(watchSummary.interactions.first { $0.id == reviewed.id }?.requiresReview == true)
        #expect(watchSummary.interactions.first { $0.id == reviewed.id }?.requiresInput == true)
        #expect(watchSummary.interactions.first { $0.id == ordinary.id }?.requiresInput == false)

        // Urgent call refuses voice approval for requires_review cards while still allowing Deny.
        let ring = UrgentCallRing(id: "call_sample", title: "Tone proposal", manager: "", conversationID: "s1", attempt: 1, group: "")
        var allowAttempted: [Resolution] = []
        await withCheckedContinuation { (done: CheckedContinuation<Void, Never>) in
            let session = UrgentCallSession(ring: ring, voice: StubSpeech(["approve", "yes"]), card: reviewed,
                                            resolve: { _, r in allowAttempted.append(r) },
                                            ended: { _ in done.resume() })
            session.start()
        }
        #expect(allowAttempted.isEmpty)

        var denyAttempted: [Resolution] = []
        await withCheckedContinuation { (done: CheckedContinuation<Void, Never>) in
            let session = UrgentCallSession(ring: ring, voice: StubSpeech(["reject", "yes"]), card: reviewed,
                                            resolve: { _, r in denyAttempted.append(r) },
                                            ended: { _ in done.resume() })
            session.start()
        }
        #expect(denyAttempted == [Resolution(allow: false)])
    }

    @Test func fullDetailCardStillPermitsAllowAfterOpening() throws {
        let reviewed = try Self.decodeInteraction(#""requires_review":true,"card":{"card_class":"approve","requires_review":true}"#)
        let ordinary = try Self.decodeInteraction(#""requires_review":false"#, id: "ix_detail_ordinary")
        // In the full detail card, the card uses the standard permission form (not field-input or outbound-sender form)
        // and keeps Allow and Deny selectable after the user opens the full card.
        #expect(!reviewed.requiresFieldInput)
        #expect(!reviewed.usesOutboundPermissionForm)
        #expect(!reviewed.offersAlways)

        let choices = BUIPermissionForm.choices(reviewed)
        let ordinaryChoices = BUIPermissionForm.choices(ordinary)
        #expect(choices == ordinaryChoices)
        #expect(choices.count == 2)
        let allowResolution = BUIPermissionForm.resolution(ApprovalAnswers(picks: [0: [0]], custom: [:]), choices: choices, interaction: reviewed)
        #expect(allowResolution == Resolution(allow: true))
        let denyResolution = BUIPermissionForm.resolution(ApprovalAnswers(picks: [0: [1]], custom: [:]), choices: choices, interaction: reviewed)
        #expect(denyResolution == Resolution(allow: false))
    }

    /// PR #44443 P1 follow-up: upgrading from a build whose disk snapshot omitted `requires_review` and
    /// `card.requires_review` installs a same-occurrence card in memory via `restoreSnapshot()`. Quick approval
    /// (`allow` / `approvePlan`) must not trust that cached occurrence without fetching live cards from the hub.
    @Test func restoredOldSnapshotCacheRevalidatesBeforeQuickApproval() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "requires-review-snapshot-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        let legacySnapshotCard = try Self.decodeInteraction("", id: "ix_tone_proposal_sample")
        let legacyWithCardNoFlag = try Self.decodeInteraction(#""card":{"card_class":"approve"}"#, id: "ix_tone_proposal_card_only")
        let explicitFalseRestored = try Self.decodeInteraction(#""requires_review":false"#, id: "ix_restored_explicit_false")
        #expect(legacySnapshotCard.requiresReview == nil)
        #expect(legacySnapshotCard.card == nil)
        #expect(legacyWithCardNoFlag.requiresReview == nil)
        #expect(legacyWithCardNoFlag.card?.requiresReview == nil)

        let liveReviewed = try Self.decodeInteraction(#""requires_review":true,"card":{"card_class":"approve","requires_review":true}"#,
                                                      id: "ix_tone_proposal_sample")
        let liveCardReviewed = try Self.decodeInteraction(#""card":{"card_class":"approve","requires_review":true}"#,
                                                          id: "ix_tone_proposal_card_only")
        let liveFalseBecameReviewed = try Self.decodeInteraction(#""requires_review":true"#, id: "ix_restored_explicit_false")

        let hub = FakeHub(url: "https://example.com")
        let registry = HubRegistry(hubs: [PairedHub(config: hub.client.config)])
        let saved = AppModel.DevSnapshot(machines: [], sessions: [],
                                         interactions: [legacySnapshotCard, legacyWithCardNoFlag, explicitFalseRestored],
                                         assistant: nil)
        StateCache.saveNow(AppModel.snapshotName(""), saved, in: folder)

        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        model.saveRegistryForTests = { _ in }
        await model.waitForSnapshotRestore()

        #expect(Set(model.pendingInteractions.map(\.id)) == ["ix_tone_proposal_sample", "ix_tone_proposal_card_only", "ix_restored_explicit_false"])
        // Disk-restored snapshot cards are not live-confirmed in this process until hub sync runs.
        #expect(model.livePendingInteractions.isEmpty)

        // Same-occurrence restored snapshot card (requiresReview == nil, card == nil) must force fetchCards() and block Allow.
        let fetchCount = Mutex(0)
        let resolved = Mutex<[Resolution]>([])
        await #expect(throws: OutboundSenderError.needsInAppConfirmation) {
            try await NotificationActions.resolveAction(
                liveReviewed.id, group: "", Resolution(allow: true), occurrence: Self.occurrence,
                action: NotificationActions.allow, loaded: model.pendingInteractions,
                fetchCards: {
                    fetchCount.withLock { $0 += 1 }
                    return [liveReviewed]
                },
                resolve: { r in resolved.withLock { $0.append(r) } }
            )
        }
        #expect(fetchCount.withLock { $0 } == 1)
        #expect(resolved.withLock { $0 }.isEmpty)

        // Restored card with `card` present but `card.requiresReview == nil` must also revalidate before Approve.
        let cardFetchCount = Mutex(0)
        let cardResolved = Mutex<[Resolution]>([])
        await #expect(throws: OutboundSenderError.needsInAppConfirmation) {
            try await NotificationActions.resolveAction(
                liveCardReviewed.id, group: "", Resolution(approve: true, mode: "acceptEdits"), occurrence: Self.occurrence,
                action: NotificationActions.approvePlan, loaded: model.pendingInteractions,
                fetchCards: {
                    cardFetchCount.withLock { $0 += 1 }
                    return [liveCardReviewed]
                },
                resolve: { r in cardResolved.withLock { $0.append(r) } }
            )
        }
        #expect(cardFetchCount.withLock { $0 } == 1)
        #expect(cardResolved.withLock { $0 }.isEmpty)

        // Passing `livePendingInteractions` (as PersonaApp does) also revalidates restored snapshots carrying false.
        let restoredFalseFetchCount = Mutex(0)
        let restoredFalseResolved = Mutex<[Resolution]>([])
        await #expect(throws: OutboundSenderError.needsInAppConfirmation) {
            try await NotificationActions.resolveAction(
                liveFalseBecameReviewed.id, group: "", Resolution(allow: true), occurrence: Self.occurrence,
                action: NotificationActions.allow, loaded: model.livePendingInteractions,
                fetchCards: {
                    restoredFalseFetchCount.withLock { $0 += 1 }
                    return [liveFalseBecameReviewed]
                },
                resolve: { r in restoredFalseResolved.withLock { $0.append(r) } }
            )
        }
        #expect(restoredFalseFetchCount.withLock { $0 } == 1)
        #expect(restoredFalseResolved.withLock { $0 }.isEmpty)

        // Older hub whose live card also omits requires_review must still allow normally after revalidation.
        let legacyHubFetchCount = Mutex(0)
        let legacyHubResolved = Mutex<[Resolution]>([])
        try await NotificationActions.resolveAction(
            legacySnapshotCard.id, group: "", Resolution(allow: true), occurrence: Self.occurrence,
            action: NotificationActions.allow, loaded: model.pendingInteractions,
            fetchCards: {
                legacyHubFetchCount.withLock { $0 += 1 }
                return [legacySnapshotCard]
            },
            resolve: { r in legacyHubResolved.withLock { $0.append(r) } }
        )
        #expect(legacyHubFetchCount.withLock { $0 } == 1)
        #expect(legacyHubResolved.withLock { $0 } == [Resolution(allow: true)])

        // Deny on a restored snapshot card proceeds without waiting for revalidation.
        let denyFetchCount = Mutex(0)
        let denyResolved = Mutex<[Resolution]>([])
        try await NotificationActions.resolveAction(
            legacySnapshotCard.id, group: "", Resolution(allow: false), occurrence: Self.occurrence,
            action: NotificationActions.deny, loaded: model.pendingInteractions,
            fetchCards: {
                denyFetchCount.withLock { $0 += 1 }
                return [liveReviewed]
            },
            resolve: { r in denyResolved.withLock { $0.append(r) } }
        )
        #expect(denyFetchCount.withLock { $0 } == 0)
        #expect(denyResolved.withLock { $0 } == [Resolution(allow: false)])

        // After hub catch-up (`replaceInteractions`), live-confirmed cards populate `livePendingInteractions` with updated flags.
        model.replaceInteractions("", [liveReviewed, explicitFalseRestored], askedAt: Date(timeIntervalSince1970: 1_800_000_000))
        #expect(Set(model.livePendingInteractions.map(\.id)) == ["ix_tone_proposal_sample", "ix_restored_explicit_false"])
        #expect(model.livePendingInteractions.first { $0.id == liveReviewed.id }?.requiresReview == true)
    }

    /// PR #44443 P2 follow-up: Live Activity projection must hide only quick Allow for review-gated and interactive
    /// outbound cards while keeping the interaction binding intact so Deny stays available (`docs/protocol/protocol.md:2135`,
    /// `docs/apple/live-activity.md:330`).
    @Test func liveActivityProjectionKeepsDenyBindingForReviewAndInteractiveCards() async throws {
        let folder = FileManager.default.temporaryDirectory.appending(path: "requires-review-fleet-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }

        let reviewed = try Self.decodeInteraction(#""requires_review":true,"card":{"card_class":"approve","requires_review":true}"#,
                                                  id: "ix_live_review")
        let senderCard = try Self.decodeInteraction(
            #""sender_options":[{"key":"bot:alpha","label":"Alpha Bot","connector":"chat","identity":"bot","chat_scope":"group"}]"#,
            id: "ix_live_sender"
        )
        let editableCard = try Self.decodeInteraction(#""editable_text":"Draft summary for team""#, id: "ix_live_editable")
        let voiceLintCard = try Self.decodeInteraction(
            #""lint_report":{"lang":"en","hard_blocks":[{"code":"POLARITY_FLIP","msg":"Check wording"}]}"#,
            id: "ix_live_voice_lint"
        )
        let ordinary = try Self.decodeInteraction(#""requires_review":false"#, id: "ix_live_ordinary")
        let reviewedPlanRaw = #"""
        {"id":"ix_live_plan_review","machine_id":"m1","session_id":"s6","kind":"plan",
         "created_at":"\#(Self.occurrence)","plan":"# Release plan","requires_review":true}
        """#
        let reviewedPlan = try JSON.decoder.decode(Interaction.self, from: Data(reviewedPlanRaw.utf8))
        let plainPlanRaw = #"""
        {"id":"ix_live_plan_plain","machine_id":"m1","session_id":"s7","kind":"plan",
         "created_at":"\#(Self.occurrence)","plan":"# Build plan"}
        """#
        let plainPlan = try JSON.decoder.decode(Interaction.self, from: Data(plainPlanRaw.utf8))

        let hub = FakeHub(url: "https://example.com")
        let registry = HubRegistry(hubs: [PairedHub(config: hub.client.config)])
        let defaults = try #require(UserDefaults(suiteName: folder.lastPathComponent))
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(registry) }, hubSelectionDefaults: defaults)
        model.saveRegistryForTests = { _ in }
        model.replaceInteractions("", [reviewed, senderCard, editableCard, voiceLintCard, ordinary, reviewedPlan, plainPlan],
                                  askedAt: Date(timeIntervalSince1970: 1_800_000_000))

        model.links.first?.fleet = FleetState(phase: .needsYou, needsYou: 7, items: [
            FleetState.Item(id: "m1/s1", title: "Tone Update", kind: .permission,
                            detail: "Proposal", interaction: reviewed.id, interactionCreatedAt: Self.occurrence),
            FleetState.Item(id: "m1/s2", title: "Outbound Reply", kind: .permission,
                            detail: "Choose sender", interaction: senderCard.id, interactionCreatedAt: Self.occurrence),
            FleetState.Item(id: "m1/s3", title: "Draft Reply", kind: .permission,
                            detail: "Edit draft", interaction: editableCard.id, interactionCreatedAt: Self.occurrence),
            FleetState.Item(id: "m1/s4", title: "Checked Reply", kind: .permission,
                            detail: "Lint check", interaction: voiceLintCard.id, interactionCreatedAt: Self.occurrence),
            FleetState.Item(id: "m1/s5", title: "Build Check", kind: .permission,
                            detail: "Run tests", interaction: ordinary.id, interactionCreatedAt: Self.occurrence),
            FleetState.Item(id: "m1/s6", title: "Review Plan", kind: .plan,
                            detail: "Release plan", interaction: reviewedPlan.id, interactionCreatedAt: Self.occurrence),
            FleetState.Item(id: "m1/s7", title: "Plain Plan", kind: .plan,
                            detail: "Build plan", interaction: plainPlan.id, interactionCreatedAt: Self.occurrence),
        ], details: true)

        let projected = model.mergedFleet()
        for (index, card) in [reviewed, senderCard, editableCard, voiceLintCard].enumerated() {
            let item = projected.items[index]
            #expect(item.interaction == card.id, "Deny binding must be retained for \(card.id)")
            #expect(item.interactionCreatedAt == Self.occurrence, "Occurrence must be retained for \(card.id)")
            #expect(item.allowBlocked, "Quick Allow must be hidden for \(card.id)")
            #expect(item.actionButtons == .permissionDenyOnly, "Permission row must show Deny without Allow for \(card.id)")

            // Live Activity intent execution still blocks Allow while allowing Deny for every gated card.
            let allowHub = FakeFleetHub([card])
            await #expect(throws: OutboundSenderError.needsInAppConfirmation) {
                try await FleetActions.settle(.allow, card.id, group: "", occurrence: Self.occurrence, loaded: [card]) {
                    try await $0(allowHub.hub)
                }
            }
            #expect(allowHub.answered.isEmpty)

            let denyHub = FakeFleetHub([card])
            try await FleetActions.settle(.deny, card.id, group: "", occurrence: Self.occurrence, loaded: [card]) {
                try await $0(denyHub.hub)
            }
            #expect(denyHub.answered == [FleetActions.resolution(.deny)])
        }

        // Ordinary permission keeps Allow + Deny; review-gated plan has no Live Activity buttons while plain plan keeps View + Approve.
        #expect(!projected.items[4].allowBlocked)
        #expect(projected.items[4].actionButtons == .permissionAllowDeny)
        #expect(projected.items[5].allowBlocked)
        #expect(projected.items[5].actionButtons == nil)
        #expect(!projected.items[6].allowBlocked)
        #expect(projected.items[6].actionButtons == .planViewApprove)
        #expect(projected.firstActionable?.interaction == reviewed.id)
        #expect(projected.lockScreenAction(stale: false)?.interaction == reviewed.id)

        // Review-gated plan ahead of an ordinary plan is skipped by firstActionable (plans have no Deny button).
        let plansOnly = FleetState(phase: .needsYou, needsYou: 2, items: [projected.items[5], projected.items[6]], details: true)
        #expect(plansOnly.firstActionable?.interaction == plainPlan.id)

        // Lock screen without details still strips all buttons including Deny (#12982).
        let hidden = projected.tailored(island: IslandPrefs(), details: false)
        #expect(hidden.firstActionable == nil)
        #expect(hidden.lockScreenAction(stale: false) == nil)
        #expect(hidden.items.allSatisfy { $0.interaction == nil && !$0.allowBlocked })

        // Multi-hub merge preserves allowBlocked and permissionDenyOnly while qualifying interaction IDs.
        let merged = FleetMerge.merge([("work", FleetState(phase: .needsYou, needsYou: 1, items: [projected.items[0]], details: true))], base: nil)
        #expect(merged.items.first?.interaction == "work|\(reviewed.id)")
        #expect(merged.items.first?.allowBlocked == true)
        #expect(merged.items.first?.actionButtons == .permissionDenyOnly)

        // ActivityKit JSON round-trip preserves allowBlocked; older/malformed payloads default to false.
        let roundTripped = try JSONDecoder().decode(FleetState.Item.self, from: JSONEncoder().encode(projected.items[0]))
        #expect(roundTripped == projected.items[0])
        let legacyItem = try JSONDecoder().decode(FleetState.Item.self, from: Data(#"{"id":"m1/s1","kind":"permission","interaction":"ix_old"}"#.utf8))
        #expect(!legacyItem.allowBlocked && legacyItem.actionButtons == .permissionAllowDeny)
        let malformedItem = try JSONDecoder().decode(FleetState.Item.self, from: Data(#"{"id":"m1/s1","kind":"permission","interaction":"ix_odd","allowBlocked":"yes"}"#.utf8))
        #expect(!malformedItem.allowBlocked && malformedItem.actionButtons == .permissionAllowDeny)
    }
}
