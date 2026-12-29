import Foundation
import PersonaKit
import PersonaWire
import SwiftUI
import UIKit
import UserNotifications

/// Thin forwarding bridge to `chatSubscriptions` (`ChatSubscriptionManager`) preserving full `AppModel` API compatibility.
extension AppModel {
    func openExternal(machineID: String, sessionID: String, group: String?, latestAnswer: Bool = false) {
        chatSubscriptions.openExternal(machineID: machineID, sessionID: sessionID, group: group, latestAnswer: latestAnswer, in: self)
    }

    func resolveProvisionalChat() {
        chatSubscriptions.resolveProvisionalChat(in: self)
    }

    func open(_ key: SessionKey, latestAnswer: Bool = false, reveal: String? = nil, revealKey: SessionKey? = nil) {
        chatSubscriptions.open(key, latestAnswer: latestAnswer, reveal: reveal, revealKey: revealKey, in: self)
    }

    func openInPage(_ key: SessionKey, push: ((SessionKey) -> Void)?) {
        chatSubscriptions.openInPage(key, push: push, in: self)
    }

    func requestRevealChild(_ childKey: SessionKey) {
        chatSubscriptions.requestRevealChild(childKey)
    }

    func childRowsRead(_ parent: SessionKey) {
        chatSubscriptions.childRowsRead(parent, in: self)
    }

    func publishSessionDetail(_ row: Session?, for key: SessionKey) {
        chatSubscriptions.publishSessionDetail(row, for: key, in: self)
    }

    func releaseUnheldDetail(_ key: SessionKey) {
        chatSubscriptions.releaseUnheldDetail(key, in: self)
    }

    func holdHistory(_ row: Session) {
        chatSubscriptions.holdHistory(row, in: self)
    }

    func holdArchivedAgent(_ row: Session) {
        chatSubscriptions.holdArchivedAgent(row, in: self)
    }

    func restoreArchivedAgent(_ key: SessionKey) async {
        await chatSubscriptions.restoreArchivedAgent(key, in: self)
    }

    func refreshOverviewChildren(_ parent: SessionKey) async {
        await chatSubscriptions.refreshOverviewChildren(parent, in: self)
    }

    func refreshChildFolds() {
        sessionRegistry.refreshAllChildFolds { self.foldedChildren($0) }
    }

    func localChildHome(_ key: SessionKey) -> ChildSessions.Home? {
        chatSubscriptions.localChildHome(key, in: self)
    }

    func chat(_ key: SessionKey) -> ChatStore {
        chatSubscriptions.chat(key, in: self)
    }

    func dropChat(_ key: SessionKey, keepingTimeline: Bool = false) {
        chatSubscriptions.dropChat(key, keepingTimeline: keepingTimeline, in: self)
    }

    func missingSessionReason(_ key: SessionKey) -> String? {
        chatSubscriptions.missingSessionReason(key, sessionIndexed: sessionIndex[key] != nil)
    }

    func refreshHeldSessionDetails(_ group: String) {
        chatSubscriptions.refreshHeldSessionDetails(group, in: self)
    }

    func refreshSessionDetail(_ key: SessionKey, listHint: String? = nil, force: Bool = false) async {
        await chatSubscriptions.refreshSessionDetail(key, listHint: listHint, force: force, in: self)
    }

    func loadSessionDetail(_ key: SessionKey, api: APIClient, listHint: String?, read: DetailRead) async {
        await chatSubscriptions.loadSessionDetail(key, api: api, listHint: listHint, read: read, in: self)
    }

    func passesOver(_ key: SessionKey, revision: String, changes: SessionListChanges?) -> Bool {
        chatSubscriptions.passesOver(key, revision: revision, changes: changes)
    }

    func dropRetainedSessionRow(_ key: SessionKey) {
        chatSubscriptions.dropRetainedSessionRow(key, in: self)
    }

    func forgetRetainedIfUnheld(_ key: SessionKey) {
        chatSubscriptions.forgetRetainedIfUnheld(key, in: self)
    }

    func noteMissingSessionDetail(_ key: SessionKey) {
        chatSubscriptions.noteMissingSessionDetail(key, openChat: openChat, visibleSession: visibleSession)
    }

    func clearMissingSessionDetail(_ key: SessionKey) {
        chatSubscriptions.clearMissingSessionDetail(key)
    }

    func parentRow(_ key: SessionKey, api: APIClient) async -> Session? {
        await chatSubscriptions.parentRow(key, api: api, in: self)
    }

    func refreshOpenChildren(_ key: SessionKey, hint: String?) async {
        await chatSubscriptions.refreshOpenChildren(key, hint: hint, in: self)
    }

    func runChildRefresh(_ key: SessionKey, api: APIClient, hint: String?, force: Bool) async {
        await chatSubscriptions.runChildRefresh(key, api: api, hint: hint, force: force, in: self)
    }

    func drainChildRefresh(_ key: SessionKey, initialAPI: APIClient) async {
        await chatSubscriptions.drainChildRefresh(key, initialAPI: initialAPI, in: self)
    }

    func refreshUnreadSides(_ key: SessionKey) async {
        await chatSubscriptions.refreshUnreadSides(key, in: self)
    }

    func finishChildRefresh(for key: SessionKey) {
        chatSubscriptions.finishChildRefresh(for: key)
    }

    func waitForChildRefresh(_ key: SessionKey) async {
        await chatSubscriptions.waitForChildRefresh(key)
    }

    func cancelChildRefreshWaiter(_ waiterID: UUID, for key: SessionKey) {
        chatSubscriptions.cancelChildRefreshWaiter(waiterID, for: key)
    }

    func resumeChildRefreshWaiters(for key: SessionKey) {
        chatSubscriptions.resumeChildRefreshWaiters(for: key)
    }

    nonisolated static func replacing(_ row: Session, in list: [Session]) -> [Session] {
        ChatSubscriptionManager.replacing(row, in: list)
    }

    func subscribe(_ key: SessionKey, by owner: UUID) {
        chatSubscriptions.subscribe(key, by: owner, in: self)
    }

    func unsubscribe(_ key: SessionKey, by owner: UUID) {
        chatSubscriptions.unsubscribe(key, by: owner, in: self)
    }

    func forgetAgentLive(_ key: SessionKey) {
        chatSubscriptions.forgetAgentLive(key, in: self)
    }

    func socket(_ group: String) -> LiveConnection? { link(group)?.live }

    func isSubscribed(_ key: SessionKey) -> Bool { chatSubscriptions.isSubscribed(key) }

    func isSubscribed(_ key: SessionKey, by owner: UUID) -> Bool { chatSubscriptions.isSubscribed(key, by: owner) }

    func show(_ key: SessionKey, by owner: UUID) {
        chatSubscriptions.show(key, by: owner, in: self)
    }

    func hide(by owner: UUID) {
        chatSubscriptions.hide(by: owner, in: self)
    }

    func activeTimelineConversations() -> Set<String> {
        chatSubscriptions.activeTimelineConversations(visibleSession: visibleSession, openChat: openChat)
    }

    func hasRetainedChatKey(sharing sessionID: String) -> Bool {
        chatSubscriptions.hasRetainedChatKey(sharing: sessionID, in: self)
    }

    func hasRetainedReference(to sessionID: String, outside groups: Set<String>) -> Bool {
        chatSubscriptions.hasRetainedReference(to: sessionID, outside: groups, in: self)
    }

    func resetTimelineIfUnused(_ key: SessionKey) {
        chatSubscriptions.resetTimelineIfUnused(key, in: self)
    }

    func subscribeMessage(_ key: SessionKey) -> [String: Any] {
        chatSubscriptions.subscribeMessage(key, in: self)
    }

    func existingChat(_ key: SessionKey) -> ChatStore? { chatSubscriptions.existingChat(key) }

    func applyClearBoundary(_ span: ItemSpan, to store: ChatStore, at floor: Date? = nil) {
        chatSubscriptions.applyClearBoundary(span, to: store, at: floor, in: self)
    }

    func applyDirectionClear(_ receipt: DirectionClearReceipt, to key: SessionKey) async {
        await chatSubscriptions.applyDirectionClear(receipt, to: key, in: self)
    }

    func applyBatch(_ store: ChatStore, kind: NativeContinuityInput.Kind, items: [Item], span: ItemSpan,
                    backlog: Bool = false, hasMore: Bool? = nil, moreAfter: Bool = false,
                    fallback: Bool = false, batchMore: Bool = false) -> ChatStore.Gap {
        chatSubscriptions.applyBatch(store, kind: kind, items: items, span: span, backlog: backlog,
                                     hasMore: hasMore, moreAfter: moreAfter, fallback: fallback,
                                     batchMore: batchMore, in: self)
    }

    func replaceBatch(_ store: ChatStore, items: [Item], hasMore: Bool, span: ItemSpan, fallback: Bool = false) {
        chatSubscriptions.replaceBatch(store, items: items, hasMore: hasMore, span: span, fallback: fallback, in: self)
    }

    func prependBatch(_ store: ChatStore, items: [Item], hasMore: Bool) {
        chatSubscriptions.prependBatch(store, items: items, hasMore: hasMore)
    }

    func unfoldBatch(_ store: ChatStore, fold: Item, items: [Item]) {
        chatSubscriptions.unfoldBatch(store, fold: fold, items: items)
    }

    func applyPrefetch(_ store: ChatStore, items: [Item], span: ItemSpan, moreAfter: Bool, fallback: Bool = false) -> ChatStore.Gap {
        chatSubscriptions.applyPrefetch(store, items: items, span: span, moreAfter: moreAfter, fallback: fallback, in: self)
    }

    func cancelAllItemsAutoRetries() {
        chatSubscriptions.cancelAllItemsAutoRetries()
    }

    func cancelItemsAutoRetry(_ key: SessionKey, invalidateGeneration: Bool = true) {
        chatSubscriptions.cancelItemsAutoRetry(key, invalidateGeneration: invalidateGeneration)
    }

    func itemsRetryDelay(forAttempt attempt: Int) -> TimeInterval? {
        chatSubscriptions.itemsRetryDelay(forAttempt: attempt)
    }

    func scheduleItemsAutoRetry(_ key: SessionKey, generation: Int, replacing activeTaskID: UUID? = nil) {
        chatSubscriptions.scheduleItemsAutoRetry(key, generation: generation, replacing: activeTaskID, in: self)
    }

    func retryLoadItems(_ key: SessionKey) {
        chatSubscriptions.retryLoadItems(key, in: self)
    }

    func loadInitial(_ key: SessionKey, isAutoRetry: Bool = false, expectedGeneration: Int? = nil, retryTaskID: UUID? = nil) async {
        await chatSubscriptions.loadInitial(key, isAutoRetry: isAutoRetry, expectedGeneration: expectedGeneration,
                                            retryTaskID: retryTaskID, in: self)
    }

    func applyU7BranchRewind(_ key: SessionKey, items: [Item], cutAt itemID: String) async {
        await chatSubscriptions.applyU7BranchRewind(key, items: items, cutAt: itemID, in: self)
    }

    @discardableResult
    func applyAuthoritativeLatestPage(_ key: SessionKey, allowConditional: Bool = false) async -> APIClient.ItemsResponse? {
        await chatSubscriptions.applyAuthoritativeLatestPage(key, allowConditional: allowConditional, in: self)
    }

    func refreshBranchOverlay(_ key: SessionKey) async {
        await chatSubscriptions.refreshBranchOverlay(key, in: self)
    }

    func settle(_ key: SessionKey, _ gap: ChatStore.Gap) {
        chatSubscriptions.settle(key, gap, in: self)
    }

    func fill(_ key: SessionKey, startingAfter: Int? = nil, shouldApply: (@MainActor () -> Bool)? = nil) async {
        await chatSubscriptions.fill(key, startingAfter: startingAfter, shouldApply: shouldApply, in: self)
    }

    func fillCheckingFallback(_ key: SessionKey, startingAfter: Int? = nil, shouldApply: (@MainActor () -> Bool)? = nil) async -> Bool {
        await chatSubscriptions.fillCheckingFallback(key, startingAfter: startingAfter, shouldApply: shouldApply, in: self)
    }

    func reload(_ key: SessionKey, shouldApply: (@MainActor () -> Bool)? = nil) async {
        await chatSubscriptions.reload(key, shouldApply: shouldApply, in: self)
    }

    func reloadCheckingFallback(_ key: SessionKey, shouldApply: (@MainActor () -> Bool)? = nil) async -> Bool {
        await chatSubscriptions.reloadCheckingFallback(key, shouldApply: shouldApply, in: self)
    }

    func unfold(_ key: SessionKey, _ fold: Item) async throws {
        try await chatSubscriptions.unfold(key, fold, in: self)
    }

    @discardableResult
    func expandBackgroundFold(_ key: SessionKey, _ fold: Item, continueFrom: Int? = nil) async -> ExpandedBackgroundFold? {
        await chatSubscriptions.expandBackgroundFold(key, fold, continueFrom: continueFrom, in: self)
    }

    @discardableResult
    func expandBackgroundInnerFold(_ key: SessionKey, parentID: String, fold: Item) async -> Bool {
        await chatSubscriptions.expandBackgroundInnerFold(key, parentID: parentID, fold: fold, in: self)
    }

    @discardableResult
    func loadOlder(_ key: SessionKey, turns: Int = 2) async -> Bool {
        await chatSubscriptions.loadOlder(key, turns: turns, in: self)
    }

    @discardableResult
    func loadEarlierDirectionHistory(_ key: SessionKey, turns: Int = 2) async -> Bool {
        await chatSubscriptions.loadEarlierDirectionHistory(key, turns: turns, in: self)
    }
}
