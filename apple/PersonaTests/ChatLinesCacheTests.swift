import Foundation
import Observation
import os
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Targeted tests for `ChatView.currentLines()` version-stamped pre-check caching, narrow per-conversation
/// `TasksStore` feed/plans revisions, `ChatStore` revision stamps, and `.apiError` row `lastLineID` reuse.
@MainActor
struct ChatLinesCacheTests {
    private func textItem(_ seq: Int, role: String = "assistant", text: String) -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: Date(timeIntervalSince1970: TimeInterval(1_700_000_000 + seq)),
             role: role, kind: .text, text: text,
             toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    private func noticeFeed(_ id: String, conversation: String, at second: TimeInterval) -> FeedItem {
        FeedItem(id: id, conversation: conversation, at: Date(timeIntervalSince1970: 1_700_000_000 + second),
                 kind: .notice, ref: nil, body: nil)
    }

    private func makeTasksStore() -> TasksStore {
        TasksStore(todoStore: TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {}),
                   viewStore: AssistantViewsStore(), toast: { _ in })
    }

    // MARK: - TasksStore narrow per-conversation revisions

    @Test func tasksStoreFeedRevisionTracksOnlyTargetConversation() {
        let store = makeTasksStore()
        let beforeA = store.feedRevision(for: "conv-a")
        let beforeB = store.feedRevision(for: "conv-b")

        let observedA = OSAllocatedUnfairLock(initialState: false)
        withObservationTracking {
            _ = store.feedRevision(for: "conv-a")
        } onChange: {
            observedA.withLock { $0 = true }
        }

        store.received(noticeFeed("f-b1", conversation: "conv-b", at: 10), group: "g1")
        #expect(store.feedRevision(for: "conv-b") != beforeB)
        #expect(store.feedRevision(for: "conv-a") == beforeA)
        #expect(!observedA.withLock { $0 }, "updating conv-b feed must not invalidate conv-a's feedRevision observer")

        store.received(noticeFeed("f-a1", conversation: "conv-a", at: 20), group: "g1")
        #expect(store.feedRevision(for: "conv-a") != beforeA)
        #expect(observedA.withLock { $0 }, "updating conv-a feed must invalidate conv-a's feedRevision observer")

        let afterA = store.feedRevision(for: "conv-a")
        store.forget()
        #expect(store.feedRevision(for: "conv-a") != afterA, "forget() must monotonically advance revisions")
        #expect(store.feedRevision(for: "conv-never-touched") != beforeA,
                "forget() must also advance epoch for untouched conversations")
    }

    @Test func tasksStorePlansRevisionAndOpenPlanIDsAreIndexedPerConversation() {
        let store = makeTasksStore()
        let beforeA = store.plansRevision(for: "conv-a")
        let beforeB = store.plansRevision(for: "conv-b")
        #expect(store.openPlanIDs(for: "conv-a").isEmpty)

        let observedA = OSAllocatedUnfairLock(initialState: false)
        withObservationTracking {
            _ = store.plansRevision(for: "conv-a")
        } onChange: {
            observedA.withLock { $0 = true }
        }

        // Open plan on unrelated conversation must not touch conv-a.
        store.received(TaskPlan(id: "plan-b1", conversation: "conv-b", tasks: [], state: .open))
        #expect(store.plansRevision(for: "conv-b") != beforeB)
        #expect(store.openPlanIDs(for: "conv-b") == ["plan-b1"])
        #expect(store.plansRevision(for: "conv-a") == beforeA)
        #expect(store.openPlanIDs(for: "conv-a").isEmpty)
        #expect(!observedA.withLock { $0 }, "updating conv-b plan must not invalidate conv-a's plansRevision observer")

        // Open plan on conv-a bumps conv-a and populates openPlanIDs.
        store.received(TaskPlan(id: "plan-a1", conversation: "conv-a", tasks: [], state: .open))
        let afterOpenA = store.plansRevision(for: "conv-a")
        #expect(afterOpenA != beforeA)
        #expect(store.openPlanIDs(for: "conv-a") == ["plan-a1"])
        #expect(observedA.withLock { $0 })

        // Closing the plan removes it from openPlanIDs and bumps conv-a again.
        store.received(TaskPlan(id: "plan-a1", conversation: "conv-a", tasks: [], state: .started))
        let afterCloseA = store.plansRevision(for: "conv-a")
        #expect(afterCloseA != afterOpenA)
        #expect(store.openPlanIDs(for: "conv-a").isEmpty)

        // forget() clears openPlanIDs and monotonically bumps revision.
        store.received(TaskPlan(id: "plan-a2", conversation: "conv-a", tasks: [], state: .open))
        let beforeForget = store.plansRevision(for: "conv-a")
        store.forget()
        #expect(store.openPlanIDs(for: "conv-a").isEmpty)
        #expect(store.plansRevision(for: "conv-a") != beforeForget)
    }

    // MARK: - ChatStore revision stamps & Transcript key

    @Test func chatStoreRevisionsAndFrozenTranscriptKeyBehavior() {
        let key = SessionKey(machineID: "box", sessionID: "rev-\(UUID().uuidString)")
        let store = ChatStore(key: key)
        let initialItemsRev = store.itemsRevision
        let initialFoldRev = store.backgroundFoldStatesVersion

        store.items = [textItem(1, role: "user", text: "Hi"), textItem(2, role: "assistant", text: "Hello")]
        #expect(store.itemsRevision != initialItemsRev)

        // Published-blocks mode keys only on `store.version` (not `itemsRevision`), preventing a premature cache miss
        // against stale `blocks` when `items.didSet` fires ahead of `scheduleRebuild()`.
        let publishedBefore = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: true)
        let nonPublishedBefore = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: false)
        let frozenBefore = ChatScratch.Transcript(store, frozenCut: 2, usesPublishedBlocks: false)

        let observedPublishedItemsRev = OSAllocatedUnfairLock(initialState: false)
        withObservationTracking {
            _ = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: true)
        } onChange: {
            observedPublishedItemsRev.withLock { $0 = true }
        }

        // Appending bumps `itemsRevision` without bumping `store.version` yet.
        store.items.append(textItem(3, role: "user", text: "Follow-up"))
        let publishedAfterAppend = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: true)
        let nonPublishedAfterAppend = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: false)
        let frozenAfter = ChatScratch.Transcript(store, frozenCut: 2, usesPublishedBlocks: false)
        #expect(publishedAfterAppend == publishedBefore,
                "published-blocks Transcript key must not invalidate on itemsRevision before store.version advances")
        #expect(!observedPublishedItemsRev.withLock { $0 },
                "published-blocks Transcript key must not observe store.itemsRevision")
        #expect(nonPublishedAfterAppend != nonPublishedBefore,
                "non-published-blocks Transcript key must still invalidate when itemsRevision changes")
        #expect(frozenAfter == frozenBefore,
                "frozen Transcript key must stay cached when appending past frozenCut")

        // Once `store.version` advances, the published-blocks Transcript key invalidates cleanly.
        store.version += 1
        let publishedAfterVersion = ChatScratch.Transcript(store, frozenCut: nil, usesPublishedBlocks: true)
        #expect(publishedAfterVersion != publishedBefore,
                "published-blocks Transcript key must invalidate when store.version advances")

        // Editing the prefix invalidates settled rows and bumps prefixRevision, invalidating frozen key too.
        store.invalidateSettled()
        let frozenInvalidated = ChatScratch.Transcript(store, frozenCut: 2, usesPublishedBlocks: false)
        #expect(frozenInvalidated != frozenBefore)

        // Background fold state version bumps only on real transitions.
        store.setBackgroundFoldLoading("fold-1")
        let afterLoading = store.backgroundFoldStatesVersion
        #expect(afterLoading != initialFoldRev)
        store.setBackgroundFoldLoading("fold-1")
        #expect(store.backgroundFoldStatesVersion == afterLoading, "no-op loading assignment must not bump version")
        store.setBackgroundFoldFailed("fold-1", message: "offline")
        #expect(store.backgroundFoldStatesVersion != afterLoading)
    }

    // MARK: - End-to-end ChatView.currentLines() cache hit & invalidation

    @Test func currentLinesCachesHitsAndInvalidatesOnlyOnRelevantStateChanges() async throws {
        let group = "cache-test-\(UUID().uuidString)"
        let sessionID = "assistant-cache-\(UUID().uuidString)"
        let key = SessionKey(group: group, machineID: "box", sessionID: sessionID)
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory
            .appending(path: "chat-lines-cache-\(UUID().uuidString)"))
        let store = model.chat(key)
        store.merge([
            textItem(1, role: "user", text: "Check status"),
            textItem(2, role: "assistant", text: "API Error: 503 service unavailable"),
        ], backlog: true, hasMore: false, authoritative: true)
        for _ in 0..<40 where store.version == 0 {
            try await Task.sleep(for: .milliseconds(25))
        }
        #expect(store.version > 0)

        TasksStore.shared.forget()
        defer {
            TasksStore.shared.forget()
            ChatScratch.debugLinesCacheObserver = nil
        }

        var events: [(hit: Bool, count: Int)] = []
        ChatScratch.debugLinesCacheObserver = { observedKey, hit, count in
            if observedKey == key {
                events.append((hit: hit, count: count))
            }
        }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(
            rootView: NavigationStack { ChatView(key: key, style: .assistant) }.environment(model)
        )
        window.isHidden = false
        defer { window.isHidden = true }

        // Wait for initial render to settle and record the first projection miss.
        for _ in 0..<60 where events.isEmpty {
            try await Task.sleep(for: .milliseconds(25))
        }
        try await Task.sleep(for: .milliseconds(150))
        window.layoutIfNeeded()

        let initialMisses = events.filter { !$0.hit }.count
        #expect(initialMisses >= 1, "initial render must populate the currentLines cache")

        // Mutating an UNRELATED conversation's feed and plans must not trigger any cache miss on `key`.
        let missesBeforeUnrelated = events.filter { !$0.hit }.count
        TasksStore.shared.received(noticeFeed("other-feed", conversation: "other-conv", at: 30), group: group)
        TasksStore.shared.received(TaskPlan(id: "other-plan", conversation: "other-conv", tasks: [], state: .open))
        try await Task.sleep(for: .milliseconds(120))
        window.layoutIfNeeded()
        #expect(events.filter { !$0.hit }.count == missesBeforeUnrelated,
                "unrelated conversation feed/plan updates must not invalidate currentLines cache")

        // Mutating THIS conversation's feed must invalidate and rebuild.
        let missesBeforeFeed = events.filter { !$0.hit }.count
        TasksStore.shared.received(noticeFeed("own-feed", conversation: sessionID, at: 40), group: group)
        for _ in 0..<40 where events.filter({ !$0.hit }).count == missesBeforeFeed {
            try await Task.sleep(for: .milliseconds(25))
            window.layoutIfNeeded()
        }
        #expect(events.filter { !$0.hit }.count > missesBeforeFeed,
                "target conversation feed update must invalidate currentLines cache")

        // Mutating THIS conversation's plan must invalidate and rebuild.
        let missesBeforePlan = events.filter { !$0.hit }.count
        TasksStore.shared.received(TaskPlan(id: "own-plan", conversation: sessionID, tasks: [], state: .open))
        for _ in 0..<40 where events.filter({ !$0.hit }).count == missesBeforePlan {
            try await Task.sleep(for: .milliseconds(25))
            window.layoutIfNeeded()
        }
        #expect(events.filter { !$0.hit }.count > missesBeforePlan,
                "target conversation plan update must invalidate currentLines cache")

        // Mutating THIS conversation's transcript items must invalidate and rebuild.
        let missesBeforeItems = events.filter { !$0.hit }.count
        store.merge([textItem(3, role: "assistant", text: "Recovered after retry")],
                    backlog: false, hasMore: false, authoritative: true)
        for _ in 0..<40 where events.filter({ !$0.hit }).count == missesBeforeItems {
            try await Task.sleep(for: .milliseconds(25))
            window.layoutIfNeeded()
        }
        #expect(events.filter { !$0.hit }.count > missesBeforeItems,
                "target conversation transcript update must invalidate currentLines cache")

        // Across these renders and lifecycle queries, cached lookups should record hits rather than rebuilding every time.
        #expect(events.contains(where: { $0.hit }),
                "repeated currentLines() lookups with unchanged revisions must hit the pre-check cache")
    }

    @Test func publishedBlocksStreamingProjectsChatLinesOnce() async throws {
        let group = "stream-hotpath-\(UUID().uuidString)"
        let sessionID = "agent-stream-\(UUID().uuidString)"
        let key = SessionKey(group: group, machineID: "box", sessionID: sessionID)
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "chat-stream-hotpath-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        let store = model.chat(key)
        store.stopCaching()
        store.merge([
            textItem(1, role: "user", text: "Run tests"),
            textItem(2, role: "assistant", text: "Starting run"),
        ], backlog: true, hasMore: false, authoritative: true)
        for _ in 0..<40 where store.version == 0 {
            try await Task.sleep(for: .milliseconds(25))
        }
        #expect(store.version > 0)

        var events: [(hit: Bool, count: Int)] = []
        ChatScratch.debugLinesCacheObserver = { observedKey, hit, count in
            if observedKey == key {
                events.append((hit: hit, count: count))
            }
        }
        defer {
            ChatScratch.debugLinesCacheObserver = nil
        }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.rootViewController = UIHostingController(
            rootView: NavigationStack { ChatView(key: key, style: .dev) }.environment(model)
        )
        window.isHidden = false
        defer { window.isHidden = true }

        // Wait for initial render to settle.
        for _ in 0..<60 where events.isEmpty {
            try await Task.sleep(for: .milliseconds(25))
        }
        try await Task.sleep(for: .milliseconds(150))
        window.layoutIfNeeded()

        let missesBeforeAppendOnly = events.filter { !$0.hit }.count

        // Mutating `store.items` alone (simulating the window between `items.didSet` and `scheduleRebuild()`
        // publishing `store.version`) must trigger ZERO premature `ChatLines` projections.
        store.items.append(textItem(3, role: "assistant", text: "Pre-rebuild delta"))
        try await Task.sleep(for: .milliseconds(100))
        window.layoutIfNeeded()
        #expect(events.filter { !$0.hit }.count == missesBeforeAppendOnly,
                "items.didSet alone must not cause a premature ChatLines cache miss in published-blocks mode")

        // Deliver 4 realistic streaming updates (`merge` -> async `scheduleRebuild()` -> `version += 1`):
        // each update must project `ChatLines` at most once (never double-projecting on itemsRevision + version).
        let missesBeforeStream = events.filter { !$0.hit }.count
        for step in 4...7 {
            let versionBefore = store.version
            store.merge([textItem(step, role: "assistant", text: "Stream step \(step)")],
                        backlog: false, hasMore: false, authoritative: true)
            for _ in 0..<40 where store.version == versionBefore {
                try await Task.sleep(for: .milliseconds(15))
            }
            #expect(store.version > versionBefore)
            try await Task.sleep(for: .milliseconds(60))
            window.layoutIfNeeded()
        }
        let streamMisses = events.filter { !$0.hit }.count - missesBeforeStream
        #expect(streamMisses <= 4,
                "4 streaming updates must trigger at most 4 ChatLines cache misses, not double-project (got \(streamMisses))")
    }

    @Test func chatFooterStackDoesNotRedrawOnUnrelatedStoreItemsAndShortCircuitsEarlyReturns() async throws {
        let key = SessionKey(group: "footer-obs-\(UUID().uuidString)", machineID: "box", sessionID: "s1")
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "chat-footer-obs-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }

        let model = AppModel(stateFolder: dir)
        let store = model.chat(key)
        store.stopCaching()
        store.merge([
            textItem(1, role: "user", text: "Hello"),
            textItem(2, role: "assistant", text: "Working"),
        ], backlog: true, hasMore: false, authoritative: true)
        for _ in 0..<40 where store.version == 0 {
            try await Task.sleep(for: .milliseconds(20))
        }

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 844)
        window.isHidden = false
        defer { window.isHidden = true }

        // 1) Early-return paths (`backgroundActivity`, `viewingHistory`) must never evaluate `activeFooter` or read `store.items`.
        var activeEvaluations = 0
        window.rootViewController = UIHostingController(
            rootView: ChatFooterStack(
                backgroundActivity: true,
                viewedAgent: { nil },
                viewingHistory: { false },
                session: { nil },
                floatsComposer: false,
                leaveSubagent: {},
                returnToCurrentHistory: {},
                activeFooter: { _ in
                    activeEvaluations += 1
                    return EmptyView()
                }
            ).environment(model)
        )
        try await Task.sleep(for: .milliseconds(60))
        window.layoutIfNeeded()
        #expect(activeEvaluations == 0, "backgroundActivity early return must skip activeFooter evaluation")

        window.rootViewController = UIHostingController(
            rootView: ChatFooterStack(
                backgroundActivity: false,
                viewedAgent: { nil },
                viewingHistory: { true },
                session: { nil },
                floatsComposer: false,
                leaveSubagent: {},
                returnToCurrentHistory: {},
                activeFooter: { _ in
                    activeEvaluations += 1
                    return EmptyView()
                }
            ).environment(model)
        )
        try await Task.sleep(for: .milliseconds(60))
        window.layoutIfNeeded()
        #expect(activeEvaluations == 0, "viewingHistory early return must skip activeFooter evaluation")

        // 2) Active footer (with no pending cards) must NOT redraw when `store.items` / `blocks` / `version` stream.
        var mainFooterBodies = 0
        ChatFooterDebugHooks.onMainFooterBody = { observedKey in
            if observedKey == key { mainFooterBodies += 1 }
        }
        defer { ChatFooterDebugHooks.onMainFooterBody = nil }

        let footerRoom = FooterRoom()
        let cardSources = CardSources()
        let dock = QuestionDockState()
        let takeover = CodexTakeoverCoordinator()
        var findCardSourcesCalls = 0
        let makeFooter: ([PendingCards.Card]) -> AnyView = { cards in
            AnyView(
                ChatFooterStack(
                    backgroundActivity: false,
                    viewedAgent: { nil },
                    viewingHistory: { false },
                    session: { nil },
                    floatsComposer: false,
                    leaveSubagent: {},
                    returnToCurrentHistory: {},
                    activeFooter: { currentSession in
                        ChatActiveFooterStack(
                            session: currentSession,
                            isRegularWidth: false,
                            key: key,
                            style: .dev,
                            pane: .chat,
                            status: .working,
                            viewing: nil,
                            usesShellComposer: false,
                            layout: .off,
                            floatsComposer: false,
                            composerTyping: false,
                            duoLandscapeBottomClearance: nil,
                            footerRoom: footerRoom,
                            cardSources: cardSources,
                            dock: dock,
                            itemManager: nil,
                            computerActivity: nil,
                            cardsDocked: false,
                            pendingCards: cards,
                            dockCards: [],
                            nextNeedsYouSession: nil,
                            pendingStrip: [],
                            footerPlan: nil,
                            showsFooterModeBar: false,
                            canAutoResumeStopped: false,
                            store: store,
                            missingSessionReason: nil,
                            composer: {
                                Composer(key: key, status: .working)
                            },
                            mentionOpen: .constant(false),
                            offeredNext: .constant(nil),
                            planOpen: .constant(false),
                            takeoverCoordinator: takeover,
                            findCardSources: { findCardSourcesCalls += 1 },
                            openNext: { _ in },
                            requestMode: { _ in },
                            openTerminal: {},
                            resumeHere: nil,
                            adoptSession: { _ in },
                            dismissPendingRecap: {},
                            sourceReason: { _, _ in EmptyView() }
                        )
                    }
                ).environment(model)
            )
        }

        window.rootViewController = UIHostingController(rootView: makeFooter([]))
        try await Task.sleep(for: .milliseconds(100))
        window.layoutIfNeeded()
        let bodiesBeforeStream = mainFooterBodies
        #expect(bodiesBeforeStream >= 1, "active footer must render initially")

        for step in 3...6 {
            let v = store.version
            store.merge([textItem(step, role: "assistant", text: "Delta \(step)")],
                        backlog: false, hasMore: false, authoritative: true)
            for _ in 0..<40 where store.version == v {
                try await Task.sleep(for: .milliseconds(15))
            }
            try await Task.sleep(for: .milliseconds(50))
            window.layoutIfNeeded()
        }
        #expect(mainFooterBodies == bodiesBeforeStream,
                "streaming unrelated items/blocks updates must not invalidate ChatMainFooterView.body")
        #expect(findCardSourcesCalls == 0,
                "card source lookup must not run when no pending cards exist")

        // 3) With a pending card mounted, `ChatCardSourcesTaskView` leaf refreshes card sources on `store.items` updates
        //    without invalidating `ChatMainFooterView.body`.
        let sampleIx = try #require(Interaction.sampleQuestion(key))
        window.rootViewController = UIHostingController(
            rootView: makeFooter([PendingCards.Card(interaction: sampleIx, enabled: true)])
        )
        for _ in 0..<40 where findCardSourcesCalls == 0 {
            try await Task.sleep(for: .milliseconds(25))
            window.layoutIfNeeded()
        }
        #expect(findCardSourcesCalls >= 1, "pending card leaf observer must trigger initial findCardSources")

        let bodiesWithCard = mainFooterBodies
        let callsBeforeItem = findCardSourcesCalls
        store.items.append(textItem(7, role: "assistant", text: "Card source item"))
        for _ in 0..<40 where findCardSourcesCalls == callsBeforeItem {
            try await Task.sleep(for: .milliseconds(25))
            window.layoutIfNeeded()
        }
        #expect(findCardSourcesCalls > callsBeforeItem,
                "leaf ChatCardSourcesTaskView must re-run findCardSources when store.items changes")
        #expect(mainFooterBodies == bodiesWithCard,
                "store.items mutation must only wake leaf ChatCardSourcesTaskView, not ChatMainFooterView.body")
    }
}
