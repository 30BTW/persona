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

        let liveBefore = ChatScratch.Transcript(store, frozenCut: nil)
        let frozenBefore = ChatScratch.Transcript(store, frozenCut: 2)

        // Appending after a frozen cut bumps itemsRevision (invalidating live key) but preserves frozen prefix key.
        store.items.append(textItem(3, role: "user", text: "Follow-up"))
        let liveAfter = ChatScratch.Transcript(store, frozenCut: nil)
        let frozenAfter = ChatScratch.Transcript(store, frozenCut: 2)
        #expect(liveAfter != liveBefore, "live Transcript key must invalidate when itemsRevision changes")
        #expect(frozenAfter == frozenBefore, "frozen Transcript key must stay cached when appending past frozenCut")

        // Editing the prefix invalidates settled rows and bumps prefixRevision, invalidating frozen key too.
        store.invalidateSettled()
        let frozenInvalidated = ChatScratch.Transcript(store, frozenCut: 2)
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
}
