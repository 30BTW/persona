import Foundation
import Observation
import PersonaKit
import PersonaWire
import SwiftUI
import UIKit
import UserNotifications

/// Chat store lifecycle, transcript subscription reference counting, exact session-detail reads, serialized child-session
/// refreshes, transcript pagination/auto-retry, and U7 branch rewind coordination extracted from `AppModel`.
@MainActor @Observable
final class ChatSubscriptionManager {
    /// Open / subscribed chats whose exact row the hub answered with none (#8748).
    var missingSessionDetails: Set<SessionKey> = []
    /// The child card to open after a link to that child landed on its parent.
    var revealChild: ChildReveal?

    // MARK: Unobserved chat store, subscription, detail-read, child-refresh, and pagination state

    @ObservationIgnored var chats: [SessionKey: ChatStore] = [:]
    @ObservationIgnored var chatUse: [SessionKey: Int] = [:]
    @ObservationIgnored var chatTick = 0
    /// Who keeps each chat subscribed (one id per chat view).
    @ObservationIgnored var subscribers: [SessionKey: Set<UUID>] = [:]
    /// Chat views on screen, newest last: `visibleSession` is the top one.
    @ObservationIgnored var shown: [(owner: UUID, key: SessionKey)] = []
    @ObservationIgnored var filling = Set<SessionKey>()
    @ObservationIgnored var detailReads: [SessionKey: AppModel.DetailRead] = [:]
    /// The revision each held chat's last exact row answer stands at (`sessions_lookup`, #9479).
    @ObservationIgnored var detailAt: [SessionKey: String] = [:]
    @ObservationIgnored var childHints: [SessionKey: FetchHint] = [:]
    @ObservationIgnored var childForceQueued: Set<SessionKey> = []
    @ObservationIgnored var childRefreshTasks: [SessionKey: Task<Void, Never>] = [:]
    @ObservationIgnored var childRefreshAPIs: [SessionKey: APIClient] = [:]
    @ObservationIgnored var childRefreshWaiters: [SessionKey: [UUID: CheckedContinuation<Void, Never>]] = [:]
    /// Folded children of open chats, kept out of the root list window.
    @ObservationIgnored let childIndex = ChildSessionIndex()
    @ObservationIgnored var revealToken = 0
    /// Rows `retainHeldSessionRows` kept across a filtered complete landing (#8748).
    @ObservationIgnored var retainedSessionKeys: Set<SessionKey> = []
    /// An external link without a group can open the first hub before any hub has listed its sessions.
    @ObservationIgnored var provisionalChat: (key: SessionKey, latestAnswer: Bool, revision: Int)?
    @ObservationIgnored var resolvingLink: SessionKey?
    @ObservationIgnored var archivedLinkLookup: Task<Void, Never>? {
        didSet { if archivedLinkLookup == nil { resolvingLink = nil } }
    }
    /// Per-session generation and bounded retry tracking for `GET /items` recovery (#22336).
    @ObservationIgnored var itemsLoadGenerations: [SessionKey: Int] = [:]
    @ObservationIgnored var itemsAutoRetryTasks: [SessionKey: (id: UUID, task: Task<Void, Never>)] = [:]
    @ObservationIgnored var itemsRetryAttempts: [SessionKey: Int] = [:]
    /// Bounded per-session ETag cache for conditional `GET /items` (`If-None-Match` / `304 Not Modified`).
    @ObservationIgnored var itemsETagCache = ItemsETagCache()
    /// Test override for retry backoff durations (`ItemsAutoRetryPolicy.delaysSeconds` in production).
    @ObservationIgnored var itemsRetryDelaysForTests: [TimeInterval]? = nil
    @ObservationIgnored var unfolding: [String: Task<[Item], Error>] = [:]
    @ObservationIgnored var backgroundFoldTasks: [String: Task<ExpandedBackgroundFold, Error>] = [:]

    // MARK: Pure & direct subscription state helpers

    var subscribed: [SessionKey] { Array(subscribers.keys) }

    func isSubscribed(_ key: SessionKey) -> Bool { subscribers[key] != nil }

    func isSubscribed(_ key: SessionKey, by owner: UUID) -> Bool { subscribers[key]?.contains(owner) == true }

    func existingChat(_ key: SessionKey) -> ChatStore? { chats[key] }

    func endDetailSubscription(_ key: SessionKey) {
        if resolvingLink == key { resolvingLink = nil }
        detailReads[key] = nil
        detailAt[key] = nil
    }

    func invalidateDetails(on ref: MachineRef, from previous: [Session], to rows: [Session], summaries: Bool = false) {
        if let key = resolvingLink, key.machineRef == ref, rows.contains(where: { $0.key == key }) {
            resolvingLink = nil
        }
        for (key, read) in detailReads where key.machineRef == ref {
            if previous.first(where: { $0.key == key }) != rows.first(where: { $0.key == key }) {
                read.listGeneration &+= 1
                detailAt[key] = nil
                if summaries, read.gate.isRunning, read.gate.waiting == .none {
                    _ = read.gate.start(nil)
                }
            }
        }
    }

    func passesOver(_ key: SessionKey, revision: String, changes: SessionListChanges?) -> Bool {
        guard let changes, let at = detailAt[key], at == changes.since, !changes.names(key),
              detailReads[key]?.gate.isRunning != true else { return false }
        detailAt[key] = revision
        return true
    }

    func noteMissingSessionDetail(_ key: SessionKey, openChat: SessionKey?, visibleSession: SessionKey?) {
        guard isSubscribed(key) || openChat == key || visibleSession == key else { return }
        if !missingSessionDetails.contains(key) { missingSessionDetails.insert(key) }
    }

    func clearMissingSessionDetail(_ key: SessionKey) {
        missingSessionDetails.remove(key)
    }

    func missingSessionReason(_ key: SessionKey, sessionIndexed: Bool) -> String? {
        guard !sessionIndexed, missingSessionDetails.contains(key) else { return nil }
        return String(localized: "This conversation isn't available")
    }

    func requestRevealChild(_ childKey: SessionKey) {
        revealToken += 1
        revealChild = ChildReveal(key: childKey, token: revealToken)
    }

    nonisolated static func replacing(_ row: Session, in list: [Session]) -> [Session] {
        let key = row.key
        guard let first = list.firstIndex(where: { $0.key == key }) else { return list + [row] }
        var out = list
        out[first] = row
        if out[(first + 1)...].contains(where: { $0.key == key }) {
            out = out.enumerated().filter { $0.offset <= first || $0.element.key != key }.map(\.element)
        }
        return out
    }

    func itemsRetryDelay(forAttempt attempt: Int) -> TimeInterval? {
        let delays = itemsRetryDelaysForTests ?? ItemsAutoRetryPolicy.delaysSeconds
        guard attempt >= 0, attempt < delays.count else { return nil }
        return delays[attempt]
    }

    func cancelAllItemsAutoRetries() {
        for entry in itemsAutoRetryTasks.values { entry.task.cancel() }
        itemsAutoRetryTasks.removeAll()
        itemsRetryAttempts.removeAll()
        for key in Array(itemsLoadGenerations.keys) {
            itemsLoadGenerations[key, default: 0] &+= 1
        }
        for chat in chats.values { chat.setAutoRetryPending(false) }
    }

    func cancelItemsAutoRetry(_ key: SessionKey, invalidateGeneration: Bool = true) {
        itemsAutoRetryTasks[key]?.task.cancel()
        itemsAutoRetryTasks[key] = nil
        itemsRetryAttempts[key] = nil
        if invalidateGeneration {
            itemsLoadGenerations[key, default: 0] &+= 1
        }
        existingChat(key)?.setAutoRetryPending(false)
    }

    func activeTimelineConversations(visibleSession: SessionKey?, openChat: SessionKey?) -> Set<String> {
        var conversations = Set<String>()
        if let key = visibleSession { conversations.insert(key.sessionID) }
        if let key = openChat { conversations.insert(key.sessionID) }
        for entry in shown { conversations.insert(entry.key.sessionID) }
        conversations.formUnion(subscribers.keys.map(\.sessionID))
        return conversations
    }

    // MARK: AppModel-coordinated routing, chat stores, subscriptions, and pagination

    func openExternal(machineID: String, sessionID: String, group: String?, latestAnswer: Bool = false, in model: AppModel) {
        TodoStore.shared.openedFromOutside()
        let key = model.resolve(machineID: machineID, sessionID: sessionID, group: group)
        open(key, latestAnswer: latestAnswer, in: model)
        if group.flatMap(model.link) == nil, model.latest(key) == nil, model.openChat == key {
            provisionalChat = (key, latestAnswer, model.agentsNavigationRevision)
        }
    }

    func resolveProvisionalChat(in model: AppModel) {
        guard let pending = provisionalChat else { return }
        guard pending.revision == model.agentsNavigationRevision, model.selectedTab == .chats else {
            provisionalChat = nil
            return
        }
        let key = model.resolve(machineID: pending.key.machineID, sessionID: pending.key.sessionID, group: nil)
        guard model.latest(key) != nil else { return }
        if key == pending.key { provisionalChat = nil; return }
        guard model.openChat == pending.key || model.visibleSession == pending.key else { return }
        provisionalChat = nil
        if model.latestAnswerFor == pending.key { model.latestAnswerFor = nil }
        open(key, latestAnswer: pending.latestAnswer, in: model)
    }

    func open(_ key: SessionKey, latestAnswer: Bool = false, reveal: String? = nil, revealKey: SessionKey? = nil, in model: AppModel) {
        guard !model.isDeletedConversation(key) else { return }
        archivedLinkLookup?.cancel()
        archivedLinkLookup = nil
        provisionalChat = nil
        if reveal == nil, revealKey == nil, !model.openingExactStar(key), model.latest(key)?.isArchivedAgent != true,
           let active = model.activeEngineHistoryHome(key), active != key {
            model.moveDraft(from: key, to: active)
            open(active, latestAnswer: latestAnswer, in: model)
            return
        }
        if reveal == nil, revealKey == nil, !model.openingExactStar(key), model.sideFold.home[key] == nil,
           let home = localChildHome(key, in: model), home.key != key {
            model.moveDraft(from: key, to: home.key)
            open(home.key, latestAnswer: latestAnswer, reveal: home.childID, revealKey: home.childKey, in: model)
            return
        }
        clearMissingSessionDetail(key)
        if let revealKey {
            revealToken += 1
            revealChild = ChildReveal(key: revealKey, token: revealToken)
        } else if let reveal {
            revealToken += 1
            revealChild = ChildReveal(sessionID: reveal, token: revealToken)
        } else {
            revealChild = nil
        }
        if latestAnswer { model.latestAnswerFor = key }
        if model.session(key)?.assistant == true {
            model.openAssistantConversation(key)
        } else {
            model.shellSettings = false
            #if os(iOS)
            if let shell = model.tabRouter as? ShellState, shell.drawer.isOpen { shell.drawer.close() }
            #endif
            model.selectedTab = .chats
            model.openChat = key
            if model.sessionIndex[key] == nil { Task { if model.openChat == key { await self.refreshSessionDetail(key, in: model) } } }
        }
    }

    func openInPage(_ key: SessionKey, push: ((SessionKey) -> Void)?, in model: AppModel) {
        guard let push, key.group == (model.hub?.group ?? ""), model.session(key)?.assistant != true, key != model.assistantMain else {
            open(key, in: model)
            return
        }
        provisionalChat = nil
        var target = key
        if let active = model.activeEngineHistoryHome(key), active != key {
            model.moveDraft(from: key, to: active)
            target = active
        }
        if model.sideFold.home[target] == nil, let home = localChildHome(target, in: model), home.key != target, let childKey = home.childKey {
            model.moveDraft(from: target, to: home.key)
            target = home.key
            revealToken += 1
            revealChild = ChildReveal(key: childKey, token: revealToken)
        } else {
            revealChild = nil
        }
        clearMissingSessionDetail(target)
        push(target)
        if model.sessionIndex[target] == nil { Task { await self.refreshSessionDetail(target, in: model) } }
    }

    func childRowsRead(_ parent: SessionKey, in model: AppModel) {
        let rows = childIndex.knownNow(parent)
        for child in rows {
            let merged: Session
            if let existing = model.sessionIndex[child.key] {
                if (existing.rev ?? -1) > (child.rev ?? -1) {
                    merged = (existing.listWaiting != nil && child.listWaiting == nil)
                        ? existing.preservingDetails(from: child)
                        : existing
                } else {
                    merged = child.preservingDetails(from: existing)
                }
            } else {
                merged = child
            }
            publishSessionDetail(merged, for: child.key, in: model)
        }
        model.refreshChildFold(parent)
        if model.sideFoldGroups.contains(parent.group), rows.contains(where: SideFold.isSideRow) { model.sessionsChanged() }
    }

    func publishSessionDetail(_ row: Session?, for key: SessionKey, in model: AppModel) {
        let presenceChanged = model.sessionRegistry.publishDetail(row, for: key)
        if presenceChanged, model.interactionStore.hasAnyInteractionsOrGroups {
            model.refreshInteractionCells()
        }
    }

    func releaseUnheldDetail(_ key: SessionKey, in model: AppModel) {
        guard !isSubscribed(key), model.openChat != key, model.visibleSession != key, model.currentStore != key else { return }
        endDetailSubscription(key)
        if model.sessionIndex[key]?.unlisted == true { publishSessionDetail(nil, for: key, in: model) }
    }

    func holdHistory(_ row: Session, in model: AppModel) {
        let key = row.key
        guard row.unlisted, !model.isDeletedConversation(key), model.sessionIndex[key]?.unlisted != false,
              model.pendingSessions[key.machineRef]?.contains(where: { $0.key == key }) != true else { return }
        retainedSessionKeys.remove(key)
        clearMissingSessionDetail(key)
        publishSessionDetail(row, for: key, in: model)
        #if os(iOS)
        model.phoneChats.fallBack(from: key, in: model)
        #endif
    }

    func holdArchivedAgent(_ row: Session, in model: AppModel) {
        clearMissingSessionDetail(row.key)
        publishSessionDetail(row, for: row.key, in: model)
    }

    func restoreArchivedAgent(_ key: SessionKey, in model: AppModel) async {
        guard model.latest(key)?.unlisted != true else { return }
        guard let api = model.api(key.group) else { return }
        do {
            try await api.unarchiveAgent(key)
            Haptics.success()
            model.toast = Toast(String(localized: "archivedAgents.restored", defaultValue: "Restored"), style: .success)
            await refreshSessionDetail(key, force: true, in: model)
            await model.refresh()
        } catch {
            Haptics.error()
            model.toast = Toast(error.shown ?? error.localizedDescription, style: .error)
        }
    }

    func refreshOverviewChildren(_ parent: SessionKey, in model: AppModel) async {
        guard !Task.isCancelled,
              model.features(parent.group).contains(ChildSessions.feature),
              let api = model.api(parent.group),
              model.socket(parent.group)?.state == .connected else { return }
        await runChildRefresh(parent, api: api, hint: nil, force: true, in: model)
    }

    func localChildHome(_ key: SessionKey, in model: AppModel) -> ChildSessions.Home? {
        guard let row = model.session(key) ?? childIndex.row(key), !row.isArchivedAgent, let parentKey = ChildSessions.parentKey(row),
              let parent = model.session(parentKey) else { return nil }
        let home = ChildSessions.home(requested: key, row: row, parent: parent)
        return home.childID == nil ? nil : home
    }

    func chat(_ key: SessionKey, in model: AppModel) -> ChatStore {
        chatTick += 1
        chatUse[key] = chatTick
        if let c = chats[key] { return c }
        AgentSync.stopDiskPull(key)
        let c = ChatStore(key: key, cacheFolder: model.stateFolder)
        #if DEBUG
        ChatTrace.shared.note(key, "store made items=\(c.items.count) covered=\(c.covered)")
        #endif
        c.onArrived = { [weak model] in model?.saveOutbox() }
        c.onEchoed = { [weak model] message in
            guard message.state == .failed else { model?.echoed[key, default: []].append(message); return }
            Task { await model?.askAboutFailed(key, message.id) }
        }
        c.hubKeepsReceipts = { [weak model] in model?.hubKeepsNoReceipts(key.group) == false }
        c.onArrivedMessages = { [weak model] messages in
            for message in messages { model?.agentSwitch.noteSendEchoed(key, id: message.id) }
            model?.recordOwnSends(messages)
        }
        c.onEchoClientMsgIDs = { [weak model] ids in
            model?.agentSwitch.noteTranscriptClientMessageIDs(key, ids: ids)
            model?.forgetEchoed(key, copies: ids)
        }
        c.onWithdrawn = { [weak model] ids in model?.messagesWithdrawn(key, ids: ids) }
        if let current = model.session(key), current.assistant == true {
            c.updateQueuePhotoMarks(queued: current.queued, own: current.ownQueuedCount)
        }
        chats[key] = c
        model.evictChats()
        return c
    }

    func dropChat(_ key: SessionKey, keepingTimeline: Bool = false, in model: AppModel) {
        model.echoed[key] = nil
        chats[key]?.stopCaching()
        AgentSync.stopDiskPull(key)
        #if DEBUG && os(iOS)
        if let store = chats[key] { ProductionContinuityShadow.shared.close(store) }
        #endif
        #if DEBUG
        if chats[key] != nil { ChatTrace.shared.note(key, "store dropped: its group went away") }
        #endif
        chats[key] = nil
        chatUse[key] = nil
        itemsETagCache.invalidate(key)
        if !keepingTimeline { resetTimelineIfUnused(key, in: model) }
        subscribers[key] = nil
        #if os(iOS)
        model.pendingSpeechBacklog.remove(key)
        #endif
        detailAt[key] = nil
        shown.removeAll { $0.key == key }
        if model.visibleSession == key { model.visibleSession = shown.last?.key }
    }

    func refreshHeldSessionDetails(_ group: String, in model: AppModel) {
        for key in model.heldSessionKeys(group: group) {
            Task {
                guard model.heldSessionKeys(group: group).contains(key), !model.isDeletedConversation(key) else { return }
                await self.refreshSessionDetail(key, force: true, in: model)
            }
        }
    }

    func refreshSessionDetail(_ key: SessionKey, listHint: String? = nil, force: Bool = false, in model: AppModel) async {
        forgetRetainedIfUnheld(key, in: model)
        let paged = model.sessionLists.lists[key.group]?.paged == true
        let missing = model.sessionIndex[key] == nil
        let retained = retainedSessionKeys.contains(key)
        let archived = model.sessionIndex[key]?.isArchivedAgent == true
        guard force || paged || missing || retained || archived || model.sessionIndex[key]?.unlisted == true else { return }
        let read = detailReads[key] ?? AppModel.DetailRead()
        detailReads[key] = read
        var hint = listHint
        while let api = model.api(key.group) {
            guard read.gate.start(hint) else { return }
            await loadSessionDetail(key, api: api, listHint: hint, read: read, in: model)
            guard detailReads[key] === read else { return }
            guard case .hint(let next) = read.gate.finish() else { break }
            hint = next
        }
        detailReads[key] = nil
    }

    func loadSessionDetail(_ key: SessionKey, api: APIClient, listHint: String?, read: AppModel.DetailRead, in model: AppModel) async {
        let generation = read.listGeneration
        func current() -> Bool {
            !Task.isCancelled && detailReads[key] === read && generation == read.listGeneration
                && model.api(key.group)?.config.url == api.config.url && !model.isDeletedConversation(key)
        }
        #if canImport(PersonaAgentSwitch)
        let switchEpoch = model.agentSwitch.currentEpoch(for: key)
        #else
        let switchEpoch: UInt64 = 0
        #endif
        do {
            let answer = try await api.sessionListDetailAnswer(key, title: model.latest(key)?.title ?? "", includingArchived: true)
            guard current() else { return }
            detailAt[key] = answer.revision
            guard let full = answer.row else {
                if answer.hidden || answer.confirmedMissing, model.sessionIndex[key]?.unlisted == true {
                    publishSessionDetail(nil, for: key, in: model)
                } else if retainedSessionKeys.contains(key) {
                    dropRetainedSessionRow(key, in: model)
                }
                noteMissingSessionDetail(key, openChat: model.openChat, visibleSession: model.visibleSession)
                #if os(iOS)
                if answer.hidden || answer.confirmedMissing { model.phoneChats.fallBack(from: key, in: model) }
                #endif
                return
            }
            if full.unlisted {
                if retainedSessionKeys.contains(key) { dropRetainedSessionRow(key, in: model) }
                if isSubscribed(key) || model.openChat == key || model.visibleSession == key || model.currentStore == key {
                    holdHistory(full, in: model)
                }
                return
            }
            guard model.keepingUndeletedConversations([full]).first != nil else { return }
            clearMissingSessionDetail(key)
            if full.isArchivedAgent {
                holdArchivedAgent(full, in: model)
                return
            }
            if let parentKey = ChildSessions.parentKey(full) {
                childIndex.hold(full)
                childRowsRead(parentKey, in: model)
                if let parent = await parentRow(parentKey, api: api, in: model) {
                    guard current() else { return }
                    if model.session(parent.key) == nil {
                        model.applySessions([parent.machineRef: Self.replacing(parent, in: model.sessionsByMachine[parent.machineRef] ?? [])])
                    }
                    if model.openChat == key {
                        model.moveDraft(from: key, to: parent.key)
                        open(parent.key, reveal: full.sessionID, revealKey: full.key, in: model)
                    }
                    return
                }
            }
            guard current() else { return }
            model.applySessions([key.machineRef: Self.replacing(full, in: model.sessionsByMachine[key.machineRef] ?? [])], observeAgentSwitch: false)
            detailAt[key] = answer.revision
            model.observeAgentSwitchDetail(full, for: key, expectedEpoch: switchEpoch)
            await refreshOpenChildren(key, hint: listHint, in: model)
        } catch {
            guard current() else { return }
            detailAt[key] = nil
            if let failure = error as? APIError {
                if failure.sessionFailure(for: key) == .deleted {
                    model.landDeletedConversation(key)
                    return
                }
                if failure.status == 404, failure.code == "session_hidden",
                   failure.sessionFailure(for: key) == .nonDetail, model.sessionIndex[key]?.unlisted == true {
                    publishSessionDetail(nil, for: key, in: model)
                }
            }
            if model.sessionIndex[key] == nil {
                noteMissingSessionDetail(key, openChat: model.openChat, visibleSession: model.visibleSession)
            }
            if isSubscribed(key), !error.isQuiet { chat(key, in: model).error = error.localizedDescription }
        }
    }

    func dropRetainedSessionRow(_ key: SessionKey, in model: AppModel) {
        retainedSessionKeys.remove(key)
        let list = (model.sessionsByMachine[key.machineRef] ?? []).filter { $0.sessionID != key.sessionID }
        model.applySessions([key.machineRef: list])
    }

    func forgetRetainedIfUnheld(_ key: SessionKey, in model: AppModel) {
        guard retainedSessionKeys.contains(key) else { return }
        if !model.heldSessionKeys(group: key.group).contains(key) { retainedSessionKeys.remove(key) }
    }

    func parentRow(_ key: SessionKey, api: APIClient, in model: AppModel) async -> Session? {
        if let known = model.session(key) { return known }
        guard model.socket(key.group)?.state == .connected else { return nil }
        return try? await api.sessionListDetail(key, title: "")
    }

    func refreshOpenChildren(_ key: SessionKey, hint: String?, in model: AppModel) async {
        guard model.features(key.group).contains(ChildSessions.feature),
              model.sessionLists.lists[key.group]?.paged == true,
              subscribers[key] != nil,
              let api = model.api(key.group),
              model.socket(key.group)?.state == .connected,
              ChildSessions.needsRead(parent: model.session(key), known: model.everyFoldedChild(key)) else { return }
        if let hint, childIndex.checkpoint(key) == hint { return }
        await runChildRefresh(key, api: api, hint: hint, force: false, in: model)
    }

    func runChildRefresh(_ key: SessionKey, api: APIClient, hint: String?, force: Bool, in model: AppModel) async {
        childRefreshAPIs[key] = api
        var gate = childHints[key] ?? FetchHint()
        guard gate.start(hint) else {
            childHints[key] = gate
            if force {
                childForceQueued.insert(key)
                await waitForChildRefresh(key)
            }
            return
        }
        childHints[key] = gate
        childRefreshTasks[key] = Task { [weak self, weak model] in
            guard let self, let model else { return }
            await self.drainChildRefresh(key, initialAPI: api, in: model)
        }
        await waitForChildRefresh(key)
    }

    func drainChildRefresh(_ key: SessionKey, initialAPI: APIClient, in model: AppModel) async {
        while true {
            let api = childRefreshAPIs[key] ?? initialAPI
            await childIndex.refresh(parent: key, api: api) { [weak model] rows in
                guard let model else { return rows }
                return model.seenOutbox.landRows(rows, at: Date())
            }
            childRowsRead(key, in: model)
            var gate = childHints[key] ?? FetchHint()
            let pending = gate.finish()
            let forced = childForceQueued.remove(key) != nil
            switch pending {
            case .none:
                childHints[key] = gate
                finishChildRefresh(for: key)
                return
            case .hint(let queued):
                let shouldContinue: Bool
                if forced {
                    shouldContinue = true
                } else if !ChildSessions.needsRead(parent: model.session(key), known: model.everyFoldedChild(key)) {
                    shouldContinue = false
                } else if let queued, childIndex.checkpoint(key) == queued {
                    shouldContinue = false
                } else {
                    shouldContinue = true
                }
                guard shouldContinue else {
                    childHints[key] = gate
                    finishChildRefresh(for: key)
                    return
                }
                _ = gate.start(queued)
                childHints[key] = gate
            }
        }
    }

    func refreshUnreadSides(_ key: SessionKey, in model: AppModel) async {
        guard model.sideFoldGroups.contains(key.group),
              model.features(key.group).contains(ChildSessions.feature),
              model.sessionLists.isPaged(key.group),
              let api = model.api(key.group),
              model.socket(key.group)?.state == .connected else { return }
        let parent = model.sessionsByMachine[key.machineRef]?.first { $0.sessionID == key.sessionID } ?? model.session(key)
        guard (parent?.children?.sidesUnread ?? 0) > 0 else { return }
        if childIndex.isLoaded(key), childIndex.knownNow(key).contains(where: SideFold.isSideRow) { return }
        await runChildRefresh(key, api: api, hint: nil, force: false, in: model)
    }

    func finishChildRefresh(for key: SessionKey) {
        childRefreshTasks[key] = nil
        childRefreshAPIs[key] = nil
        resumeChildRefreshWaiters(for: key)
    }

    func waitForChildRefresh(_ key: SessionKey) async {
        let waiterID = UUID()
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                if Task.isCancelled || childRefreshTasks[key] == nil {
                    continuation.resume()
                    return
                }
                childRefreshWaiters[key, default: [:]][waiterID] = continuation
            }
        } onCancel: {
            Task { @MainActor [weak self] in
                self?.cancelChildRefreshWaiter(waiterID, for: key)
            }
        }
    }

    func cancelChildRefreshWaiter(_ waiterID: UUID, for key: SessionKey) {
        guard var waiters = childRefreshWaiters[key],
              let continuation = waiters.removeValue(forKey: waiterID) else { return }
        if waiters.isEmpty {
            childRefreshWaiters[key] = nil
        } else {
            childRefreshWaiters[key] = waiters
        }
        continuation.resume()
    }

    func resumeChildRefreshWaiters(for key: SessionKey) {
        guard let waiters = childRefreshWaiters.removeValue(forKey: key) else { return }
        for continuation in waiters.values { continuation.resume() }
    }

    func subscribe(_ key: SessionKey, by owner: UUID, in model: AppModel) {
        guard !model.isDeletedConversation(key) else { return }
        let first = subscribers[key, default: []].isEmpty
        subscribers[key, default: []].insert(owner)
        guard first else { return }
        let store = chat(key, in: model)
        #if os(iOS)
        if UIDevice.current.userInterfaceIdiom == .phone { model.pendingSpeechBacklog.insert(key) }
        #endif
        forgetAgentLive(key, in: model)
        Task { if self.isSubscribed(key) { await self.refreshSessionDetail(key, in: model) } }
        model.socket(key.group)?.send(subscribeMessage(key, in: model))
        if (model.socket(key.group)?.state != .connected && (!store.loadedOnce || !store.anchored))
            || (!store.anchored && store.pageErrorKind != nil) {
            let generation = itemsLoadGenerations[key, default: 0]
            Task {
                guard self.itemsLoadGenerations[key, default: 0] == generation else { return }
                await self.loadInitial(key, in: model)
            }
        }
    }

    func unsubscribe(_ key: SessionKey, by owner: UUID, in model: AppModel) {
        guard var owners = subscribers[key], owners.remove(owner) != nil else { return }
        guard owners.isEmpty else { subscribers[key] = owners; return }
        subscribers[key] = nil
        cancelItemsAutoRetry(key, invalidateGeneration: true)
        chats[key]?.flushCache()
        #if os(iOS)
        model.pendingSpeechBacklog.remove(key)
        #endif
        endDetailSubscription(key)
        forgetAgentLive(key, in: model)
        model.sessionRegistry.clearLiveStatus(key)
        if model.openChat != key, model.visibleSession != key, !shown.contains(where: { $0.key == key }) {
            clearMissingSessionDetail(key)
            retainedSessionKeys.remove(key)
        }
        if let row = model.sessionIndex[key], row.isArchivedAgent || row.unlisted {
            publishSessionDetail(nil, for: key, in: model)
        }
        model.socket(key.group)?.send(["type": "unsubscribe", "machine_id": key.machineID, "session_id": key.sessionID])
    }

    func forgetAgentLive(_ key: SessionKey, in model: AppModel) {
        guard let store = existingChat(key) else { return }
        model.updateLiveStatus(key, nil, working: false, subscribed: false)
        guard store.liveIsAgents else { return }
        model.deltas.drop(key)
        store.dropLive()
    }

    func show(_ key: SessionKey, by owner: UUID, in model: AppModel) {
        shown.removeAll { $0.owner == owner }
        shown.append((owner, key))
        model.visibleSession = key
        NotificationActions.clearDelivered(key)
        resolveProvisionalChat(in: model)
    }

    func hide(by owner: UUID, in model: AppModel) {
        let previous = model.visibleSession
        shown.removeAll { $0.owner == owner }
        model.visibleSession = shown.last?.key
        if let pending = provisionalChat, previous == pending.key, model.visibleSession != previous, model.openChat != pending.key {
            provisionalChat = nil
        }
    }

    func hasRetainedChatKey(sharing sessionID: String, in model: AppModel) -> Bool {
        chats.keys.contains { $0.sessionID == sessionID && !model.isDeletedConversation($0) }
    }

    func hasRetainedReference(to sessionID: String, outside groups: Set<String>, in model: AppModel) -> Bool {
        if chats.keys.contains(where: {
            $0.sessionID == sessionID && !groups.contains($0.group) && !model.isDeletedConversation($0)
        }) { return true }
        return model.sessionsByMachine.contains { key, rows in
            !groups.contains(key.group) && rows.contains { $0.sessionID == sessionID && $0.deleted != true }
        }
    }

    func resetTimelineIfUnused(_ key: SessionKey, in model: AppModel) {
        guard !hasRetainedChatKey(sharing: key.sessionID, in: model) else { return }
        ChatTimelineU7Store.shared.reset(key.sessionID)
    }

    func subscribeMessage(_ key: SessionKey, in model: AppModel) -> [String: Any] {
        AgentSync.shared.subscribing(key)
        var msg: [String: Any] = ["type": "subscribe", "machine_id": key.machineID, "session_id": key.sessionID, "lazy_images": true,
                                  "fold_work": true]
        let store = chat(key, in: model)
        let since = store.stableCovered
        if since > 0 { msg["since_seq"] = since }
        #if DEBUG && os(iOS)
        ProductionContinuityShadow.shared.recordSubscribeCursor(since > 0 ? since : nil, for: store)
        #endif
        return msg
    }

    func applyClearBoundary(_ span: ItemSpan, to store: ChatStore, at floor: Date? = nil, in model: AppModel) {
        let changed = store.adoptClearBoundary(span)
        let key = store.key
        if changed {
            model.deltas.drop(key)
            #if os(iOS)
            model.pendingSpeechBacklog.remove(key)
            #endif
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.close(store)
            #endif
        }
        guard key.group == model.hub?.group, changed || floor != nil else { return }
        let client = model.api(key.group)?.manager(model.feedManager(of: key.sessionID, group: key.group))
        TasksStore.shared.resetFeedAfterClear(
            key.sessionID, group: key.group, at: floor, clearFloorSeq: store.clearFloorSeq, api: client
        )
    }

    func applyDirectionClear(_ receipt: DirectionClearReceipt, to key: SessionKey, in model: AppModel) async {
        let span = ItemSpan(history: receipt.history, clearFloorSeq: receipt.clearFloorSeq)
        let store = chat(key, in: model)
        guard store.acceptsClearBoundary(span), store.acceptsClearReceipt(epoch: receipt.epoch) else { return }
        applyClearBoundary(span, to: store, at: receipt.clearFloorAt, in: model)
        await reload(key, in: model)
        await refreshSessionDetail(key, force: true, in: model)
    }

    func applyBatch(_ store: ChatStore, kind: NativeContinuityInput.Kind, items: [Item], span: ItemSpan,
                    backlog: Bool = false, hasMore: Bool? = nil, moreAfter: Bool = false,
                    fallback: Bool = false, batchMore: Bool = false, in model: AppModel) -> ChatStore.Gap {
        guard store.acceptsClearBoundary(span) else { return .none }
        #if DEBUG
        let before = (count: store.items.count, resets: store.resets, history: store.history)
        defer {
            if store.resets != before.resets || (before.count > 0 && store.items.isEmpty) {
                ChatTrace.shared.note(store.key, "store emptied by \(kind) batch: items \(before.count)→\(store.items.count) "
                                      + "resets \(before.resets)→\(store.resets) history \(store.history == before.history ? "same" : "changed")")
            }
        }
        #endif
        applyClearBoundary(span, to: store, in: model)
        #if DEBUG
        let gap = store.apply(.batch(kind, items: items, span: span, backlog: backlog,
                                     hasMore: hasMore, moreAfter: moreAfter, fallback: fallback,
                                     batchMore: batchMore)) ?? .none
        #else
        let gap = store.apply(items, span: span, backlog: backlog, hasMore: hasMore, moreAfter: moreAfter,
                              fallback: fallback, authoritativeTail: kind == .latest, batchMore: batchMore)
        #endif
        #if os(iOS)
        if kind == .after, !moreAfter, !batchMore, case .none = gap { model.pendingSpeechBacklog.remove(store.key) }
        #endif
        return gap
    }

    func replaceBatch(_ store: ChatStore, items: [Item], hasMore: Bool, span: ItemSpan, fallback: Bool = false, in model: AppModel) {
        applyClearBoundary(span, to: store, in: model)
        #if DEBUG
        _ = store.apply(.batch(.reloaded, items: items, span: span, hasMore: hasMore, fallback: fallback))
        #else
        store.replace(with: items, hasMore: hasMore, span: span, fallback: fallback)
        #endif
    }

    func prependBatch(_ store: ChatStore, items: [Item], hasMore: Bool) {
        #if DEBUG
        _ = store.apply(.batch(.older, items: items, span: ItemSpan(), hasMore: hasMore))
        #else
        store.prepend(items, hasMore: hasMore)
        #endif
    }

    func unfoldBatch(_ store: ChatStore, fold: Item, items: [Item]) {
        #if DEBUG
        _ = store.apply(.range(items, fold: fold, more: false))
        #else
        store.unfold(fold, into: items)
        #endif
    }

    func applyPrefetch(_ store: ChatStore, items: [Item], span: ItemSpan, moreAfter: Bool, fallback: Bool = false, in model: AppModel) -> ChatStore.Gap {
        applyBatch(store, kind: .after, items: items, span: span, moreAfter: moreAfter, fallback: fallback, in: model)
    }

    func scheduleItemsAutoRetry(_ key: SessionKey, generation: Int, replacing activeTaskID: UUID? = nil, in model: AppModel) {
        guard itemsLoadGenerations[key] == generation else { return }
        let attempt = itemsRetryAttempts[key] ?? 0
        guard let delay = itemsRetryDelay(forAttempt: attempt) else {
            if itemsAutoRetryTasks[key]?.id != activeTaskID {
                itemsAutoRetryTasks[key]?.task.cancel()
            }
            itemsAutoRetryTasks[key] = nil
            existingChat(key)?.setAutoRetryPending(false)
            return
        }
        itemsRetryAttempts[key] = attempt + 1
        existingChat(key)?.setAutoRetryPending(true)
        if itemsAutoRetryTasks[key]?.id != activeTaskID {
            itemsAutoRetryTasks[key]?.task.cancel()
        }
        let taskID = UUID()
        let task = Task { [weak self, weak model] in
            defer {
                if let self, self.itemsAutoRetryTasks[key]?.id == taskID {
                    self.itemsAutoRetryTasks[key] = nil
                }
            }
            if delay > 0 {
                try? await Task.sleep(for: .seconds(delay))
            }
            guard !Task.isCancelled, let self, let model else { return }
            guard self.itemsLoadGenerations[key] == generation else { return }
            let store = self.chat(key, in: model)
            guard !store.anchored || store.pageErrorKind != nil else {
                self.cancelItemsAutoRetry(key, invalidateGeneration: false)
                return
            }
            await self.loadInitial(key, isAutoRetry: true, expectedGeneration: generation, retryTaskID: taskID, in: model)
        }
        itemsAutoRetryTasks[key] = (id: taskID, task: task)
    }

    func retryLoadItems(_ key: SessionKey, in model: AppModel) {
        let store = chat(key, in: model)
        guard !store.retryingItems else { return }
        cancelItemsAutoRetry(key, invalidateGeneration: true)
        store.setRetryingItems(true)
        if isSubscribed(key), model.socket(key.group)?.state == .connected {
            model.socket(key.group)?.send(subscribeMessage(key, in: model))
        }
        Task { await self.loadInitial(key, in: model) }
    }

    func loadInitial(_ key: SessionKey, isAutoRetry: Bool = false, expectedGeneration: Int? = nil, retryTaskID: UUID? = nil, in model: AppModel) async {
        guard !model.isDeletedConversation(key) else { return }
        guard let api = model.api(key.group) else {
            existingChat(key)?.setRetryingItems(false)
            return
        }
        let generation: Int
        if isAutoRetry {
            guard let expectedGeneration, itemsLoadGenerations[key] == expectedGeneration else { return }
            generation = expectedGeneration
        } else {
            itemsAutoRetryTasks[key]?.task.cancel()
            itemsAutoRetryTasks[key] = nil
            itemsRetryAttempts[key] = 0
            itemsLoadGenerations[key, default: 0] &+= 1
            generation = itemsLoadGenerations[key, default: 0]
        }
        do {
            let cached = chat(key, in: model)
            let afterSeq = cached.stableCovered
            let needsFreshTimelineMeta = model.timelineFoldPolicy(for: key) != nil && cached.timelineEntries.isEmpty
            if !cached.items.isEmpty, afterSeq > 0, !cached.hasFallbackItems, !cached.partial, !needsFreshTimelineMeta {
                #if DEBUG && os(iOS)
                ProductionContinuityShadow.shared.recordAfterCursor(afterSeq, for: cached)
                #endif
                let afterScope = ItemsETagCache.Scope.after(
                    hubURL: api.config.url, afterSeq: afterSeq, history: cached.history, clearFloorSeq: cached.clearFloorSeq
                )
                let heldAfterETag = cached.pageErrorKind == nil ? itemsETagCache.etag(for: key, scope: afterScope) : nil
                let (maybeResponse, returnedAfterETag) = try await api.itemsConditional(key, afterSeq: afterSeq, etag: heldAfterETag)
                guard !Task.isCancelled, itemsLoadGenerations[key] == generation else { return }
                guard let response = maybeResponse else {
                    itemsETagCache.record(returnedAfterETag ?? heldAfterETag, for: key, scope: afterScope)
                    cached.setRetryingItems(false)
                    if itemsAutoRetryTasks[key]?.id == retryTaskID { itemsAutoRetryTasks[key] = nil }
                    cancelItemsAutoRetry(key, invalidateGeneration: false)
                    return
                }
                if response.moreAfter != true {
                    guard cached.acceptsClearBoundary(response.span) else { return }
                    let isFallback = response.fallback == true
                    let gap = applyBatch(cached, kind: .pushed, items: response.items, span: response.span,
                                         backlog: true, moreAfter: false, fallback: isFallback, in: model)
                    cached.applyTailBranches(response.tailBranches, authoritative: false)
                    cached.setRetryingItems(false)
                    if !isFallback {
                        if response.items.isEmpty && cached.stableCovered == afterSeq {
                            let updatedAfterScope = ItemsETagCache.Scope.after(
                                hubURL: api.config.url, afterSeq: afterSeq, history: cached.history, clearFloorSeq: cached.clearFloorSeq
                            )
                            itemsETagCache.record(returnedAfterETag, for: key, scope: updatedAfterScope)
                        } else {
                            itemsETagCache.clear(key, scope: afterScope)
                        }
                        if itemsAutoRetryTasks[key]?.id == retryTaskID { itemsAutoRetryTasks[key] = nil }
                        cancelItemsAutoRetry(key, invalidateGeneration: false)
                    } else if cached.pageErrorKind != nil {
                        itemsETagCache.invalidate(key)
                        scheduleItemsAutoRetry(key, generation: generation, replacing: retryTaskID, in: model)
                    } else {
                        itemsETagCache.invalidate(key)
                        cached.setAutoRetryPending(false)
                        if let entry = itemsAutoRetryTasks[key], entry.id != retryTaskID {
                            entry.task.cancel()
                            itemsAutoRetryTasks[key] = nil
                        }
                    }
                    settle(key, gap, in: model)
                    return
                }
            }
            let foldQuery = model.historyFoldQuery(for: key)
            let canConditionallyValidate = !cached.items.isEmpty && cached.anchored && !cached.hasFallbackItems
                && !cached.partial && !needsFreshTimelineMeta && cached.pageErrorKind == nil
            let latestScope = ItemsETagCache.latestScope(hubURL: api.config.url, foldQuery: foldQuery, store: cached)
            let heldLatestETag = canConditionallyValidate ? itemsETagCache.etag(for: key, scope: latestScope) : nil
            let (maybeRes, returnedLatestETag) = try await api.itemsConditional(
                key, beforeSeq: nil, foldBackground: foldQuery.foldBackground,
                timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses, etag: heldLatestETag
            )
            guard !Task.isCancelled, itemsLoadGenerations[key] == generation else { return }
            let store = chat(key, in: model)
            guard let res = maybeRes else {
                itemsETagCache.record(returnedLatestETag ?? heldLatestETag, for: key, scope: latestScope)
                store.setRetryingItems(false)
                if itemsAutoRetryTasks[key]?.id == retryTaskID { itemsAutoRetryTasks[key] = nil }
                cancelItemsAutoRetry(key, invalidateGeneration: false)
                return
            }
            guard store.acceptsClearBoundary(res.span) else { return }
            let isFallback = res.fallback == true
            let gap: ChatStore.Gap
            if needsFreshTimelineMeta && !store.items.isEmpty {
                replaceBatch(store, items: res.items, hasMore: res.hasMore, span: res.span, fallback: isFallback, in: model)
                store.recordTimelineEntries(res.timelineEntries, replace: true)
                gap = .none
            } else {
                gap = applyBatch(store, kind: .latest, items: res.items, span: res.span, backlog: true, hasMore: res.hasMore, fallback: isFallback, in: model)
                store.recordTimelineEntries(res.timelineEntries)
            }
            store.applyBranchOverlay(items: res.items, tailBranches: res.tailBranches)
            store.setRetryingItems(false)
            if !isFallback {
                if store.anchored && !store.items.isEmpty {
                    let appliedScope = ItemsETagCache.latestScope(hubURL: api.config.url, foldQuery: foldQuery, store: store)
                    itemsETagCache.record(returnedLatestETag, for: key, scope: appliedScope)
                } else {
                    itemsETagCache.invalidate(key)
                }
                if itemsAutoRetryTasks[key]?.id == retryTaskID {
                    itemsAutoRetryTasks[key] = nil
                }
                cancelItemsAutoRetry(key, invalidateGeneration: false)
            } else if store.pageErrorKind != nil {
                itemsETagCache.invalidate(key)
                scheduleItemsAutoRetry(key, generation: generation, replacing: retryTaskID, in: model)
            } else {
                itemsETagCache.invalidate(key)
                store.setAutoRetryPending(false)
                if itemsLoadGenerations[key] == generation {
                    if itemsAutoRetryTasks[key]?.id != retryTaskID {
                        itemsAutoRetryTasks[key]?.task.cancel()
                    }
                    itemsAutoRetryTasks[key] = nil
                }
            }
            settle(key, gap, in: model)
        } catch {
            #if DEBUG
            ChatTrace.shared.note(key, "items failed: \(ChatTrace.failure(error))" + (isAutoRetry ? " (auto retry)" : ""))
            #endif
            guard !Task.isCancelled, itemsLoadGenerations[key] == generation else { return }
            if (error as? APIError)?.sessionFailure(for: key) == .deleted {
                model.landDeletedConversation(key)
                return
            }
            let store = chat(key, in: model)
            store.setRetryingItems(false)
            guard let failure = ItemsLoadErrorClassifier.classify(error) else { return }
            store.recordItemsLoadError(failure, historyNotFound: error.isHistoryNotFound)
            if !error.isHistoryNotFound && failure.retryable && (store.items.isEmpty || !store.anchored) {
                scheduleItemsAutoRetry(key, generation: generation, replacing: retryTaskID, in: model)
            } else {
                store.setAutoRetryPending(false)
                if itemsLoadGenerations[key] == generation {
                    if itemsAutoRetryTasks[key]?.id != retryTaskID {
                        itemsAutoRetryTasks[key]?.task.cancel()
                    }
                    itemsAutoRetryTasks[key] = nil
                }
            }
        }
    }

    func applyU7BranchRewind(_ key: SessionKey, items: [Item], cutAt itemID: String, in model: AppModel) async {
        guard model.hub == nil || key.group == model.hub?.group else { return }
        let store = chat(key, in: model)
        let api = model.api(key.group)?.manager(model.feedManager(of: key.sessionID, group: key.group))
        let snapshot = items.contains(where: { $0.id == itemID }) ? items : store.items
        if let target = snapshot.first(where: { $0.id == itemID })
            ?? store.items.first(where: { $0.id == itemID }) {
            let source = snapshot.first(where: { $0.id == itemID }) != nil ? snapshot : store.items
            let order = (target.seq, target.part)
            let survivors = source.filter { ($0.seq, $0.part) < order }
            let evidence = U7.rewindEvidence(
                previous: source.u7Items(), current: survivors.u7Items()
            )
            TasksStore.shared.resetFeedAfterRewind(
                key.sessionID, group: key.group, items: survivors, toTurn: evidence.toTurn,
                hasMore: store.hasMore, api: api, evidence: evidence
            )
            return
        }
        let timelinePrevious = ChatTimelineU7Store.shared.lastTranscriptItems(key.sessionID)
        let previousItems: [U7.Item]
        if timelinePrevious.contains(where: { $0.id == itemID }) {
            previousItems = timelinePrevious
        } else if !items.isEmpty {
            previousItems = items.u7Items()
        } else {
            previousItems = timelinePrevious
        }
        itemsETagCache.invalidate(key)
        let page = await applyAuthoritativeLatestPage(key, allowConditional: false, in: model)
        let currentItems = page?.items ?? store.items
        let evidence = U7.rewindEvidence(
            previous: previousItems.isEmpty ? snapshot.u7Items() : previousItems,
            current: currentItems.u7Items()
        )
        TasksStore.shared.resetFeedAfterRewind(
            key.sessionID, group: key.group, items: currentItems, toTurn: evidence.toTurn,
            hasMore: page?.hasMore ?? store.hasMore, api: api, evidence: evidence
        )
    }

    @discardableResult
    func applyAuthoritativeLatestPage(_ key: SessionKey, allowConditional: Bool = false, in model: AppModel) async -> APIClient.ItemsResponse? {
        guard let api = model.api(key.group) else { return nil }
        let store = chat(key, in: model)
        do {
            let foldQuery = model.historyFoldQuery(for: key)
            let canConditionallyValidate = allowConditional && !store.items.isEmpty && store.anchored
                && !store.hasFallbackItems && !store.partial && store.pageErrorKind == nil
            let latestScope = ItemsETagCache.latestScope(hubURL: api.config.url, foldQuery: foldQuery, store: store)
            let heldETag = canConditionallyValidate ? itemsETagCache.etag(for: key, scope: latestScope) : nil
            let (maybePage, returnedETag) = try await api.itemsConditional(
                key, beforeSeq: nil, foldBackground: foldQuery.foldBackground,
                timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses, etag: heldETag
            )
            guard !model.isDeletedConversation(key), existingChat(key) === store else { return nil }
            guard let page = maybePage else {
                itemsETagCache.record(returnedETag ?? heldETag, for: key, scope: latestScope)
                return nil
            }
            guard store.acceptsClearBoundary(page.span) else { return nil }
            let isFallback = page.fallback == true
            let gap = applyBatch(store, kind: .latest, items: page.items, span: page.span, backlog: true, hasMore: page.hasMore, fallback: isFallback, in: model)
            store.recordTimelineEntries(page.timelineEntries)
            store.applyBranchOverlay(items: page.items, tailBranches: page.tailBranches)
            if !isFallback && store.anchored && !store.items.isEmpty {
                let appliedScope = ItemsETagCache.latestScope(hubURL: api.config.url, foldQuery: foldQuery, store: store)
                itemsETagCache.record(returnedETag, for: key, scope: appliedScope)
            } else {
                itemsETagCache.invalidate(key)
            }
            settle(key, gap, in: model)
            return page
        } catch {
            return nil
        }
    }

    func refreshBranchOverlay(_ key: SessionKey, in model: AppModel) async {
        _ = await applyAuthoritativeLatestPage(key, allowConditional: true, in: model)
    }

    func settle(_ key: SessionKey, _ gap: ChatStore.Gap, in model: AppModel) {
        switch gap {
        case .none: break
        case .reload: Task { await self.reload(key, in: model) }
        case .fill: Task { await self.fill(key, in: model) }
        }
    }

    func fill(_ key: SessionKey, startingAfter: Int? = nil, shouldApply: (@MainActor () -> Bool)? = nil, in model: AppModel) async {
        _ = await fillCheckingFallback(key, startingAfter: startingAfter, shouldApply: shouldApply, in: model)
    }

    func fillCheckingFallback(_ key: SessionKey, startingAfter: Int? = nil, shouldApply: (@MainActor () -> Bool)? = nil, in model: AppModel) async -> Bool {
        guard shouldApply?() ?? true, let api = model.api(key.group), !filling.contains(key) else { return false }
        filling.insert(key)
        let store = chat(key, in: model)
        var completed = false
        var sawFallback = false
        defer {
            filling.remove(key)
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.fillCompleted(completed, in: store)
            #endif
        }
        var nextAfter = startingAfter ?? store.stableCovered
        for _ in 0..<8 {
            guard shouldApply?() ?? true else { return sawFallback }
            let afterSeq = nextAfter
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.recordAfterCursor(afterSeq, for: store)
            #endif
            let afterScope = ItemsETagCache.Scope.after(
                hubURL: api.config.url, afterSeq: afterSeq, history: store.history, clearFloorSeq: store.clearFloorSeq
            )
            let heldAfterETag = (!store.hasFallbackItems && store.pageErrorKind == nil)
                ? itemsETagCache.etag(for: key, scope: afterScope) : nil
            let response: APIClient.NewerResponse?
            var returnedAfterETag: String?
            var notModified = false
            do {
                let result = try await api.itemsConditional(key, afterSeq: afterSeq, etag: heldAfterETag)
                response = result.response
                returnedAfterETag = result.etag
                notModified = result.response == nil
            } catch {
                #if DEBUG
                ChatTrace.shared.note(key, "fill failed after seq=\(afterSeq): \(ChatTrace.failure(error))")
                #endif
                response = nil
            }
            guard shouldApply?() ?? true else { return sawFallback }
            if notModified {
                itemsETagCache.record(returnedAfterETag ?? heldAfterETag, for: key, scope: afterScope)
                completed = true
                return sawFallback
            }
            guard let r = response, store.acceptsClearBoundary(r.span) else { return sawFallback }
            let coveredBefore = store.covered
            let moreAfter = r.moreAfter == true
            let isFallback = r.fallback == true
            if isFallback { sawFallback = true }
            let contiguousMore = moreAfter && r.span.from.map { $0 <= coveredBefore } == true
            let gap = applyBatch(store, kind: .after, items: r.items, span: r.span, moreAfter: moreAfter, fallback: isFallback, in: model)
            store.applyTailBranches(r.tailBranches, authoritative: false)
            if !isFallback && !moreAfter && r.items.isEmpty && store.stableCovered == afterSeq {
                let updatedAfterScope = ItemsETagCache.Scope.after(
                    hubURL: api.config.url, afterSeq: afterSeq, history: store.history, clearFloorSeq: store.clearFloorSeq
                )
                itemsETagCache.record(returnedAfterETag, for: key, scope: updatedAfterScope)
            } else {
                itemsETagCache.clear(key, scope: afterScope)
            }
            switch gap {
            case .none: completed = true; return sawFallback
            case .fill:
                let progressed = store.covered > coveredBefore
                    || r.span.to.map { $0 > coveredBefore || $0 > afterSeq } == true
                guard progressed else { completed = true; return sawFallback }
                if contiguousMore {
                    if let to = r.span.to {
                        if store.committedToSeq != nil {
                            nextAfter = to > afterSeq ? to : store.stableCovered
                        } else {
                            nextAfter = max(to, store.stableCovered)
                        }
                    } else {
                        nextAfter = store.stableCovered
                    }
                } else {
                    nextAfter = store.stableCovered
                }
                continue
            case .reload:
                if await reloadCheckingFallback(key, shouldApply: shouldApply, in: model) { sawFallback = true }
                completed = true
                return sawFallback
            }
        }
        if await reloadCheckingFallback(key, shouldApply: shouldApply, in: model) { sawFallback = true }
        completed = true
        return sawFallback
    }

    func reload(_ key: SessionKey, shouldApply: (@MainActor () -> Bool)? = nil, in model: AppModel) async {
        _ = await reloadCheckingFallback(key, shouldApply: shouldApply, in: model)
    }

    func reloadCheckingFallback(_ key: SessionKey, shouldApply: (@MainActor () -> Bool)? = nil, in model: AppModel) async -> Bool {
        guard shouldApply?() ?? true, let api = model.api(key.group) else {
            if shouldApply?() ?? true { chat(key, in: model).clearPendingReload() }
            return false
        }
        var applied = false
        #if DEBUG && os(iOS)
        var completed = false
        let store = chat(key, in: model)
        #endif
        defer {
            if !applied { chat(key, in: model).clearPendingReload() }
            #if DEBUG && os(iOS)
            if !completed { ProductionContinuityShadow.shared.failed(.fillFailed, in: store) }
            #endif
        }
        do {
            itemsETagCache.invalidate(key)
            let foldQuery = model.historyFoldQuery(for: key)
            let (maybePage, returnedETag) = try await api.itemsConditional(
                key, beforeSeq: nil, foldBackground: foldQuery.foldBackground,
                timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses, etag: nil
            )
            guard let page = maybePage else { return false }
            guard shouldApply?() ?? true else { return false }
            let targetStore = chat(key, in: model)
            guard targetStore.acceptsClearBoundary(page.span) else { return false }
            let isFallback = page.fallback == true
            replaceBatch(targetStore, items: page.items, hasMore: page.hasMore, span: page.span, fallback: isFallback, in: model)
            targetStore.recordTimelineEntries(page.timelineEntries, replace: true)
            applied = true
            targetStore.applyBranchOverlay(items: page.items, tailBranches: page.tailBranches)
            if !isFallback {
                if targetStore.anchored && !targetStore.items.isEmpty {
                    let appliedScope = ItemsETagCache.latestScope(hubURL: api.config.url, foldQuery: foldQuery, store: targetStore)
                    itemsETagCache.record(returnedETag, for: key, scope: appliedScope)
                }
                cancelItemsAutoRetry(key, invalidateGeneration: false)
            }
            #if os(iOS)
            model.pendingSpeechBacklog.remove(key)
            #endif
            #if DEBUG && os(iOS)
            completed = true
            #endif
            ChatTrace.shared.note(key, "reload n=\(page.items.count) to=\(page.span.to.map(String.init) ?? "?") kept=\(chat(key, in: model).items.count - page.items.count)")
            return isFallback
        } catch {
            #if DEBUG
            ChatTrace.shared.note(key, "reload failed: \(ChatTrace.failure(error))")
            #endif
            if shouldApply?() ?? true {
                let store = chat(key, in: model)
                if error.isHistoryNotFound {
                    if let failure = ItemsLoadErrorClassifier.classify(error) {
                        store.recordItemsLoadError(failure, historyNotFound: true)
                    } else {
                        store.error = error.shown
                        store.historyNotFound = true
                    }
                    cancelItemsAutoRetry(key, invalidateGeneration: false)
                } else if (store.items.isEmpty || !store.anchored), let failure = ItemsLoadErrorClassifier.classify(error) {
                    store.recordItemsLoadError(failure, historyNotFound: false)
                    if failure.retryable && isSubscribed(key) {
                        itemsLoadGenerations[key, default: 0] &+= 1
                        let generation = itemsLoadGenerations[key, default: 0]
                        itemsRetryAttempts[key] = 0
                        scheduleItemsAutoRetry(key, generation: generation, in: model)
                    }
                }
            }
            return false
        }
    }

    func unfold(_ key: SessionKey, _ fold: Item, in model: AppModel) async throws {
        guard let api = model.api(key.group) else { return }
        let id = "\(key.path)/\(fold.id)/\(fold.foldRequestID)"
        if let running = unfolding[id] {
            _ = try await running.value
            return
        }
        let store = chat(key, in: model)
        let history = store.history
        let includeEarlier = store.showingEarlierHistory && fold.foldStartSeq <= (store.clearFloorSeq ?? 0)
        let task = Task { try await api.foldedWork(key, fold, includeBeforeClear: includeEarlier) }
        #if DEBUG
        _ = chat(key, in: model).apply(.event(.openFold, fold: fold))
        #endif
        unfolding[id] = task
        defer { unfolding[id] = nil }
        do {
            let items = try await task.value
            guard store.history == history, !includeEarlier || store.showingEarlierHistory else { return }
            unfoldBatch(store, fold: fold, items: items)
        } catch {
            #if DEBUG && os(iOS)
            ProductionContinuityShadow.shared.failed(.rangeFailed, in: chat(key, in: model), fold: fold)
            #endif
            throw error
        }
    }

    @discardableResult
    func expandBackgroundFold(_ key: SessionKey, _ fold: Item, continueFrom: Int? = nil, in model: AppModel) async -> ExpandedBackgroundFold? {
        guard fold.fold?.isBackground == true, let api = model.api(key.group) else { return nil }
        let store = chat(key, in: model)
        if continueFrom == nil, let cached = store.loadedBackgroundFold(fold.id) { return cached }
        let taskID = "\(key.path)/\(fold.id)/\(continueFrom ?? fold.seq)"
        if let running = backgroundFoldTasks[taskID] {
            _ = try? await running.value
            return store.loadedBackgroundFold(fold.id)
        }
        let history = store.history
        let includeEarlier = store.showingEarlierHistory && fold.seq <= (store.clearFloorSeq ?? 0)
        let task = Task { try await api.backgroundFoldPage(key, fold: fold, continueFrom: continueFrom, includeBeforeClear: includeEarlier) }
        backgroundFoldTasks[taskID] = task
        if continueFrom == nil { store.setBackgroundFoldLoading(fold.id) }
        defer { backgroundFoldTasks[taskID] = nil }
        do {
            let page = try await task.value
            guard store.history == history, !includeEarlier || store.showingEarlierHistory else { return nil }
            store.applyBackgroundFoldPage(fold.id, page: page, continuation: continueFrom != nil)
            return store.loadedBackgroundFold(fold.id)
        } catch {
            if store.history == history { store.setBackgroundFoldFailed(fold.id, message: error.shown ?? error.localizedDescription) }
            return nil
        }
    }

    @discardableResult
    func expandBackgroundInnerFold(_ key: SessionKey, parentID: String, fold: Item, in model: AppModel) async -> Bool {
        guard fold.fold?.isBackground != true, let api = model.api(key.group) else { return false }
        let store = chat(key, in: model)
        guard store.loadedBackgroundFold(parentID) != nil else { return false }
        let history = store.history
        let includeEarlier = store.showingEarlierHistory && fold.foldStartSeq <= (store.clearFloorSeq ?? 0)
        do {
            let items = try await api.foldedWork(key, fold, includeBeforeClear: includeEarlier)
            guard store.history == history, !includeEarlier || store.showingEarlierHistory else { return false }
            return store.expandBackgroundFoldInner(parentID, fold: fold, items: items)
        } catch {
            return false
        }
    }

    @discardableResult
    func loadOlder(_ key: SessionKey, turns: Int = 2, in model: AppModel) async -> Bool {
        SDKOperations.olderLoaded()
        let store = chat(key, in: model)
        if !store.hasMore, store.showingEarlierHistory {
            return await loadEarlierDirectionHistory(key, turns: turns, in: model)
        }
        guard let api = model.api(key.group), store.hasMore, !store.isLoadingOlder,
              let first = store.items.first(where: { $0.seq > (store.clearFloorSeq ?? -1) }) else { return false }
        let requestedHistory = store.history
        store.isLoadingOlder = true
        #if DEBUG && os(iOS)
        ProductionContinuityShadow.shared.loadOlder(store)
        #endif
        defer { store.isLoadingOlder = false }
        do {
            let foldQuery = model.historyFoldQuery(for: key)
            let res = try await api.items(key, beforeSeq: first.seq, turns: turns,
                                          foldBackground: foldQuery.foldBackground,
                                          timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses)
            guard !Task.isCancelled, store.history == requestedHistory, store.acceptsClearBoundary(res.span) else { return false }
            if store.adoptableClearChange(res.span) {
                applyClearBoundary(res.span, to: store, in: model)
                await reload(key, in: model)
                return false
            }
            guard requestedHistory == nil || res.history == nil || requestedHistory == res.history else { return false }
            prependBatch(store, items: res.items, hasMore: res.hasMore)
            store.recordTimelineEntries(res.timelineEntries)
            return true
        } catch {
            let missing = error.isHistoryNotFound
            #if DEBUG && os(iOS)
            if !missing { ProductionContinuityShadow.shared.failed(.olderFailed, in: store) }
            #endif
            if missing, store.history == requestedHistory { prependBatch(store, items: [], hasMore: false) }
            if !error.isOffline { model.show(error) }
            return false
        }
    }

    @discardableResult
    func loadEarlierDirectionHistory(_ key: SessionKey, turns: Int = 2, in model: AppModel) async -> Bool {
        let store = chat(key, in: model)
        guard !Task.isCancelled, !store.isLoadingOlder, let floor = store.clearFloorSeq,
              floor >= 0, floor < Int.max else { return false }
        if floor == 0 {
            guard !store.showingEarlierHistory else { return false }
            store.revealEarlierHistoryWithoutItems()
            return true
        }
        guard let api = model.api(key.group), let history = store.history,
              let before = store.showingEarlierHistory ? store.earlierBefore : floor + 1 else { return false }
        store.isLoadingOlder = true
        defer { store.isLoadingOlder = false }
        do {
            let foldQuery = model.historyFoldQuery(for: key)
            let page = try await api.items(key, beforeSeq: before, turns: turns, includeBeforeClear: true,
                                           foldBackground: foldQuery.foldBackground,
                                           timelineMeta: foldQuery.timelineMeta, foldClasses: foldQuery.foldClasses)
            guard !Task.isCancelled, store.history == history else { return false }
            if store.adoptableClearChange(page.span) {
                applyClearBoundary(page.span, to: store, in: model)
                await reload(key, in: model)
                return false
            }
            guard page.history == history, page.clearFloorSeq == floor else { return false }
            store.appendEarlierHistory(page, requestedBefore: before)
            store.recordTimelineEntries(page.timelineEntries)
            return true
        } catch {
            if !Task.isCancelled { model.show(error) }
            return false
        }
    }
}

/// Bounded per-session ETag cache for conditional `GET /api/v1/sessions/{mid}/{sid}/items` (`If-None-Match` / `304`).
struct ItemsETagCache {
    enum Scope: Hashable {
        case latest(
            hubURL: URL,
            turns: Int,
            includeBeforeClear: Bool,
            foldBackground: Bool,
            timelineMeta: Bool,
            foldClasses: String?,
            history: String?,
            clearFloorSeq: Int?,
            covered: Int,
            lastItemID: String?
        )
        case after(
            hubURL: URL,
            afterSeq: Int,
            history: String?,
            clearFloorSeq: Int?
        )
    }

    private struct Entry {
        var latest: (scope: Scope, etag: String)?
        var after: (scope: Scope, etag: String)?
    }

    static let maxSessions = 64
    private var entries: [SessionKey: Entry] = [:]
    private var order: [SessionKey] = []

    @MainActor static func latestScope(hubURL: URL, foldQuery: UIPlacementTimelineHistoryQuery, store: ChatStore,
                                       turns: Int = 2, includeBeforeClear: Bool = false) -> Scope {
        .latest(
            hubURL: hubURL,
            turns: turns,
            includeBeforeClear: includeBeforeClear,
            foldBackground: foldQuery.foldBackground,
            timelineMeta: foldQuery.timelineMeta,
            foldClasses: foldQuery.foldClasses,
            history: store.history,
            clearFloorSeq: store.clearFloorSeq,
            covered: store.covered,
            lastItemID: store.items.last?.id
        )
    }

    var count: Int { entries.count }

    func etag(for key: SessionKey, scope: Scope) -> String? {
        guard let entry = entries[key] else { return nil }
        switch scope {
        case .latest:
            return entry.latest?.scope == scope ? entry.latest?.etag : nil
        case .after:
            return entry.after?.scope == scope ? entry.after?.etag : nil
        }
    }

    mutating func record(_ etag: String?, for key: SessionKey, scope: Scope) {
        guard let etag, !etag.isEmpty else {
            clear(key, scope: scope)
            return
        }
        var entry = entries[key] ?? Entry()
        switch scope {
        case .latest: entry.latest = (scope, etag)
        case .after: entry.after = (scope, etag)
        }
        entries[key] = entry
        order.removeAll { $0 == key }
        order.append(key)
        while order.count > Self.maxSessions {
            let evicted = order.removeFirst()
            entries.removeValue(forKey: evicted)
        }
    }

    mutating func clear(_ key: SessionKey, scope: Scope) {
        guard var entry = entries[key] else { return }
        switch scope {
        case .latest: entry.latest = nil
        case .after: entry.after = nil
        }
        if entry.latest == nil && entry.after == nil {
            entries.removeValue(forKey: key)
            order.removeAll { $0 == key }
        } else {
            entries[key] = entry
        }
    }

    mutating func invalidate(_ key: SessionKey) {
        entries.removeValue(forKey: key)
        order.removeAll { $0 == key }
    }

    mutating func invalidateAll() {
        entries.removeAll()
        order.removeAll()
    }
}
