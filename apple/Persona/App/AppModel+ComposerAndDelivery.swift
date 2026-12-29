import Foundation
import PersonaKit
import PersonaWire
import SwiftUI
import UIKit

extension AppModel {
    enum DirectSendRetryKey: Hashable {
        case message(SessionKey, String, [String])
        case explicit(UUID)
    }

    struct DirectSend {
        let id: UUID
        let delivery: FollowUpDelivery
    }

    func loadComposerDraftsAsync() {
        composerDelivery.loadComposerDraftsAsync(in: self)
    }

    func enqueueEarlyBootComposerFlush() {
        composerDelivery.enqueueEarlyBootComposerFlush(in: self)
    }

    func applyLoadedComposerDrafts(
        drafts: [SessionKey: String],
        contexts: [SessionKey: [ContextRef]],
        comments: [SessionKey: [MessageComment]]
    ) {
        composerDelivery.applyLoadedComposerDrafts(drafts: drafts, contexts: contexts, comments: comments, in: self)
    }

    var drafts: [SessionKey: String] {
        get { composerDelivery.draftStorage }
        set { composerDelivery.setAllDrafts(newValue, save: { self.saveDrafts() }, mark: { self.markDrafts() }) }
    }

    func draftState(_ key: SessionKey) -> ComposerDraftState {
        composerDelivery.draftState(key)
    }

    #if os(iOS)
    func takePhoneInputs(in group: String) -> PhoneChatResume.SavedInputs {
        composerDelivery.takePhoneInputs(in: group, model: self)
    }

    func restorePhoneInputs(_ saved: PhoneChatResume.SavedInputs, group: String, excluding edited: Set<SessionKey>) {
        composerDelivery.restorePhoneInputs(saved, group: group, excluding: edited, in: self)
    }
    #endif

    func setDraft(_ text: String, for key: SessionKey) {
        composerDelivery.setDraft(text, for: key, in: self)
    }

    func setComposerContexts(_ refs: [ContextRef], for key: SessionKey) {
        composerDelivery.setComposerContexts(refs, for: key)
    }

    func setComposerComments(_ comments: [MessageComment], for key: SessionKey) {
        composerDelivery.setComposerComments(comments, for: key)
    }

    func clearAllComposerDrafts() {
        composerDelivery.clearAllComposerDrafts(in: self)
    }

    func moveDraft(from: SessionKey, to: SessionKey) {
        composerDelivery.moveDraft(from: from, to: to, in: self)
    }

    func composerAttachments(_ key: SessionKey) -> ComposerAttachments {
        composerDelivery.composerAttachments(key)
    }

    func starterDraft(_ page: String) -> StarterDraft {
        composerDelivery.starterDraft(page, in: self)
    }

    func healthReportUploads() -> FileUploads {
        composerDelivery.healthReportUploads(for: hubGroup)
    }

    nonisolated static func queueEditGuard(for session: Session, ownQueue: [String]) -> (expectedQueue: [String]?, expectedUnconfirmed: [Int]?) {
        ComposerDeliveryCoordinator.queueEditGuard(for: session, ownQueue: ownQueue)
    }

    func editQueued(_ key: SessionKey, index: Int, delete: Bool) async {
        await composerDelivery.editQueued(key, index: index, delete: delete, in: self)
    }

    func restoreQueued(_ key: SessionKey, _ draft: QueuedDraft, sent: [ImagePayload],
                       preservePayloads: Bool) async -> (left: Int, unpreviewable: Int) {
        await composerDelivery.restoreQueued(key, draft, sent: sent, preservePayloads: preservePayloads, in: self)
    }

    static func composerPhoto(_ payload: ImagePayload) async -> (UIImage, ImagePayload)? {
        await ComposerDeliveryCoordinator.composerPhoto(payload)
    }

    func machinePhoto(_ key: SessionKey, _ path: String) async -> (UIImage, ImagePayload)? {
        await composerDelivery.machinePhoto(key, path, in: self)
    }

    func moveQueued(_ key: SessionKey, index: Int, by step: Int) async {
        await composerDelivery.moveQueued(key, index: index, by: step, in: self)
    }

    func canDeliverQueuedRelays(_ key: SessionKey) -> Bool {
        composerDelivery.canDeliverQueuedRelays(key, in: self)
    }

    nonisolated static func canDeliverQueuedRelays(session: Session, compactionInFlight: Bool = false) -> Bool {
        ComposerDeliveryCoordinator.canDeliverQueuedRelays(session: session, compactionInFlight: compactionInFlight)
    }

    func deliverQueuedRelays(_ key: SessionKey) async {
        await composerDelivery.deliverQueuedRelays(key, in: self)
    }

    func sendQueuedNow(_ key: SessionKey, stopBackground: Bool = false) async {
        await composerDelivery.sendQueuedNow(key, stopBackground: stopBackground, in: self)
    }

    func followUpPreference(for row: Session) -> Bool? {
        composerDelivery.followUpPreference(for: row, in: self)
    }

    func followUpSteer(_ key: SessionKey, text: String, choice: Bool? = nil) -> Bool? {
        composerDelivery.followUpSteer(key, text: text, choice: choice, in: self)
    }

    func allowSend(_ key: SessionKey, forMessage: Bool = false) -> Bool {
        composerDelivery.allowSend(key, forMessage: forMessage, in: self)
    }

    @discardableResult
    func sendNow(_ key: SessionKey, text: String, images: [ImagePayload] = [], via: APIClient.MessageVia? = nil,
                 isOwnerComposer: Bool = false) -> Bool {
        composerDelivery.sendNow(key, text: text, images: images, via: via, isOwnerComposer: isOwnerComposer, in: self)
    }

    func clearContext(_ key: SessionKey) async -> SessionKey? {
        await composerDelivery.clearContext(key, in: self)
    }

    func retry(_ key: SessionKey, _ msg: PendingMessage, clearDraft: String? = nil) {
        composerDelivery.retry(key, msg, clearDraft: clearDraft, in: self)
    }

    func discard(_ key: SessionKey, _ msg: PendingMessage) {
        composerDelivery.discard(key, msg, in: self)
    }

    func undoDiscard(_ key: SessionKey, _ msg: PendingMessage, at i: Int) {
        composerDelivery.undoDiscard(key, msg, at: i, in: self)
    }

    func deliver(_ key: SessionKey, _ msg: PendingMessage, clearDraft: String? = nil) {
        composerDelivery.deliver(key, msg, clearDraft: clearDraft, in: self)
    }

    func sendDirect(_ api: APIClient, _ key: SessionKey, text: String, images: [ImagePayload] = [],
                    launcher: String? = nil, model: String? = nil, clientMsgID: UUID? = nil) async throws {
        try await composerDelivery.sendDirect(api, key, text: text, images: images, launcher: launcher,
                                              model: model, clientMsgID: clientMsgID, in: self)
    }

    nonisolated static func directSendDidNotDeliver(_ error: Error) -> Bool {
        ComposerDeliveryCoordinator.directSendDidNotDeliver(error)
    }

    func send(_ key: SessionKey, text: String, images: [ImagePayload] = [], haptic: Bool = true, clientMsgID: UUID? = nil) async -> Bool {
        await composerDelivery.send(key, text: text, images: images, haptic: haptic, clientMsgID: clientMsgID, in: self)
    }

    func seenMark(_ key: SessionKey) -> SeenOutbox.Mark? {
        composerDelivery.seenMark(key)
    }

    func markSeen(_ key: SessionKey) {
        composerDelivery.markSeen(key, in: self)
    }

    func sawChat(_ key: SessionKey) {
        composerDelivery.sawChat(key, in: self)
    }

    func seen(_ key: SessionKey, manual: Bool) {
        composerDelivery.seen(key, manual: manual, in: self)
    }

    func noteShownUnseen(_ rows: [SessionKey: AgentListOrder.Held]) {
        composerDelivery.noteShownUnseen(rows, in: self)
    }

    func holdNotedSeen(_ keys: some Sequence<SessionKey>) {
        composerDelivery.holdNotedSeen(keys, sessionIndex: sessionIndex)
    }

    func releaseSeen(_ keys: some Sequence<SessionKey>) {
        composerDelivery.releaseSeen(keys)
    }

    func releaseAllSeen(keeping shown: [SessionKey: AgentListOrder.Held] = [:]) {
        composerDelivery.releaseAllSeen(keeping: shown, seenRows: seenRows)
    }

    func forgetSeen(in groups: Set<String>? = nil) {
        composerDelivery.forgetSeen(in: groups, model: self)
    }

    func sendSeen(_ key: SessionKey, manual: Bool) {
        composerDelivery.sendSeen(key, manual: manual, in: self)
    }

    func deliverSeen(_ key: SessionKey, overHTTP: Bool = false, manual: Bool? = nil) {
        composerDelivery.deliverSeen(key, overHTTP: overHTTP, manual: manual, in: self)
    }

    func scheduleSeenCheck() {
        composerDelivery.scheduleSeenCheck(in: self)
    }

    func markSeen(_ keys: [SessionKey]) {
        composerDelivery.markSeen(keys, in: self)
    }
}
