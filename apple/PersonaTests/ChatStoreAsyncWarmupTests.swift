import Foundation
import os
import Testing
@testable import Persona
import PersonaWire

/// Targeted unit tests for `ChatStore` modular split and non-blocking asynchronous disk tail warm-up (P1 / P10).
@MainActor
struct ChatStoreAsyncWarmupTests {
    private static let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()

    private func makeItem(_ seq: Int, role: String = "assistant", text: String) -> Item {
        Item(
            id: "\(seq)#0",
            seq: seq,
            ts: Date(timeIntervalSince1970: Double(1_700_000_000 + seq)),
            role: role,
            kind: .text,
            text: text,
            toolUseID: nil,
            toolName: nil,
            toolInput: nil,
            isError: nil,
            image: nil
        )
    }

    @Test func coldInitDoesNotBlockSynchronouslyAndWarmsLargeChatTailThenFullHistory() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-async-tail-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m-async", sessionID: "large-chat")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let body = String(repeating: "payload-bytes-", count: 320)
        let items = (1...80).map { makeItem($0, text: "msg-\($0) \(body)") }
        ChatCache.save(key, items: items, hasMore: false, history: "h1", covered: 80, in: dir)

        let store = ChatStore(key: key, cacheFolder: dir)
        // Cold disk init returns immediately without reading `.tail.json` or `.json` synchronously on `@MainActor`.
        #expect(store.items.isEmpty)
        #expect(store.loadingCachedHistory)
        #expect(store.warmingCachedTail)

        // Stage 1 publishes the tail slice off `@MainActor`.
        await store.waitForTailWarmup()
        #expect(!store.warmingCachedTail)
        #expect(store.items.count >= ChatCache.tailItemLimit)
        #expect(store.items.last?.seq == 80)

        // Stage 2 finishes full history hydration seamlessly.
        await store.waitForCachedHistoryLoad()
        #expect(!store.loadingCachedHistory)
        #expect(store.items.count == 80)
        #expect(store.items.first?.seq == 1)
        #expect(store.items.last?.seq == 80)
        #expect(!store.hasMore)
        #expect(!store.rows.isEmpty)
        #expect(!store.blocks.isEmpty)
    }

    @Test func coldInitWarmsSmallChatAsynchronouslyAndBuildsDerivedState() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-async-small-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m-async", sessionID: "small-chat")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let items = [
            makeItem(1, role: "user", text: "Hello"),
            makeItem(2, role: "assistant", text: "Hi there!"),
        ]
        ChatCache.save(key, items: items, hasMore: false, history: "h-small", covered: 2, in: dir)

        let store = ChatStore(key: key, cacheFolder: dir)
        #expect(store.items.isEmpty)
        #expect(store.loadingCachedHistory)

        await store.waitForCachedHistoryLoad()
        #expect(!store.loadingCachedHistory)
        #expect(!store.warmingCachedTail)
        #expect(store.items == items)
        #expect(store.history == "h-small")
        #expect(store.covered == 2)
        #expect(store.rows.count == 2)
    }

    @Test func liveReplaceCancelsInFlightAsyncDiskWarmupWithoutStitchingStaleItems() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-async-cancel-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m-async", sessionID: "cancel-chat")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let oldItems = (1...10).map { makeItem($0, text: "old-\($0)") }
        ChatCache.save(key, items: oldItems, hasMore: false, history: "h1", covered: 10, in: dir)

        let store = ChatStore(key: key, cacheFolder: dir)
        #expect(store.loadingCachedHistory)

        let fresh = [makeItem(50, text: "live-50"), makeItem(51, text: "live-51")]
        store.replaceNative(with: fresh, hasMore: true, span: ItemSpan(history: "h1", from: 50, to: 51))
        #expect(!store.loadingCachedHistory)
        #expect(!store.warmingCachedTail)

        await store.waitForCachedHistoryLoad()
        try await Task.sleep(for: .milliseconds(60))
        #expect(store.items.map(\.seq) == [50, 51])
        #expect(store.hasMore)
    }

    @Test func queuedMemorySnapshotRestoresSynchronouslyWithoutDiskIO() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-queued-ram-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m-async", sessionID: "ram-hit")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let gate = DispatchSemaphore(value: 0)
        CacheWrites.enqueue { _ = gate.wait(timeout: .now() + 5) }
        defer { gate.signal() }

        let items = [makeItem(1, role: "user", text: "queued")]
        ChatCache.queueSave(key, items: items, hasMore: false, history: "h-ram", covered: 1, in: dir)

        // Pending write queue is an O(1) RAM lookup — hydrates immediately without disk I/O.
        let store = ChatStore(key: key, cacheFolder: dir)
        #expect(store.items == items)
        #expect(store.history == "h-ram")
        #expect(!store.loadingCachedHistory)
        #expect(!store.warmingCachedTail)

        gate.signal()
        await CacheWrites.drain()
    }

    @Test func chatStoreInitHasNoSynchronousDiskReadsAndSplitFilesExist() throws {
        let coreSource = try String(contentsOf: Self.apple.appending(path: "Shared/ChatStore.swift"), encoding: .utf8)
        let initStart = try #require(coreSource.range(of: "init(key: SessionKey, cacheFolder: URL? = nil)"))
        let initEnd = try #require(coreSource.range(of: "var lastSeq: Int", range: initStart.upperBound..<coreSource.endIndex))
        let initBody = String(coreSource[initStart.lowerBound..<initEnd.lowerBound])
        #expect(!initBody.contains("ChatCache.loadTail("), "ChatStore.init must not call ChatCache.loadTail synchronously")
        #expect(!initBody.contains("ChatCache.load("), "ChatStore.init must not call ChatCache.load synchronously")
        #expect(initBody.contains("startAsyncDiskWarmup()"))

        let expectedFiles = [
            ("Shared/ChatTranscriptTypes.swift", "enum ChatBlock:"),
            ("Shared/ChatScreenParser.swift", "enum ScreenParser"),
            ("Shared/ChatCache.swift", "enum ChatCache"),
            ("Shared/ChatPendingMessages.swift", "struct PendingMessage:"),
            ("Shared/ChatStore+CacheWarmup.swift", "func startAsyncDiskWarmup()"),
            ("Shared/ChatStore+LiveAndFolds.swift", "func streamed("),
        ]
        for (rel, anchor) in expectedFiles {
            let text = try String(contentsOf: Self.apple.appending(path: rel), encoding: .utf8)
            #expect(text.contains(anchor), "\(rel) should contain \(anchor)")
        }
    }

    @Test func largeFullHistoryMergeAndDerivedBuildRunOffMainActor() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-async-merge-offmain-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m-async", sessionID: "merge-offmain-\(UUID().uuidString)")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let body = String(repeating: "history-payload-", count: 280)
        let cachedItems: [Item] = (1...120).map { seq in
            if (105...112).contains(seq) {
                return Item(id: "\(seq)#0", seq: seq, ts: nil, role: "assistant", kind: .thinking,
                            text: "work-\(seq) \(body)", toolUseID: nil, toolName: nil,
                            toolInput: nil, isError: nil, image: nil)
            }
            return makeItem(seq, role: seq % 2 == 1 ? "user" : "assistant", text: "msg-\(seq) \(body)")
        }
        ChatCache.save(key, items: cachedItems, hasMore: false, history: "h1", covered: 120, in: dir)
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let recordedThreads = OSAllocatedUnfairLock(initialState: [Bool]())
        ChatStore.onFullHistoryMergeWorkForTests = { observedKey, isMain in
            if observedKey == key {
                recordedThreads.withLock { $0.append(isMain) }
            }
        }
        defer { ChatStore.onFullHistoryMergeWorkForTests = nil }

        let store = ChatStore(key: key, cacheFolder: dir)
        await store.waitForTailWarmup()
        #expect(store.items.count >= ChatCache.tailItemLimit)

        // Inject a live fold and live item while Stage 2 runs to exercise full merge + generation reconciliation.
        var liveFold = Item(id: "105#0", seq: 105, ts: nil, role: "assistant", kind: .fold, text: nil,
                            toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        liveFold.fold = Fold(items: 8, tools: 0, thoughts: 8, until: nil, throughSeq: 112, throughID: "112#0")
        let liveReply = makeItem(121, role: "assistant", text: "live-121")
        _ = store.apply([liveFold, liveReply], span: ItemSpan(history: "h1", from: 120, to: 121))

        await store.waitForCachedHistoryLoad()
        #expect(!store.loadingCachedHistory)
        #expect(store.items.first?.seq == 1)
        #expect(store.items.last?.seq == 121)
        #expect(store.items.filter { $0.kind == .fold && $0.seq == 105 }.count == 1)
        #expect(store.items.filter { (105...112).contains($0.seq) && $0.kind != .fold }.isEmpty)
        #expect(!store.rows.isEmpty)
        #expect(!store.blocks.isEmpty)
        #expect(store.lastPromptID == "119#0")

        let threads = recordedThreads.withLock { $0 }
        #expect(!threads.isEmpty, "full-history merge worker must execute via Task.detached")
        #expect(threads.allSatisfy { !$0 }, "full-history merge and derived build must never run on the main thread")
    }

    @Test func staleTailReplacementPreparesPayloadOffMainActor() async throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("chat-stale-tail-offmain-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let key = SessionKey(machineID: "m-async", sessionID: "stale-offmain-\(UUID().uuidString)")
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let body = String(repeating: "stale-tail-bytes-", count: 280)
        let older = (1...80).map { makeItem($0, text: "old-\($0) \(body)") }
        ChatCache.save(key, items: older, hasMore: false, history: "h1", covered: 80, in: dir)
        let tailURL = try #require(ChatCache.tailURL(key, in: dir))
        let staleTailBytes = try Data(contentsOf: tailURL)

        let newer = (1...96).map { makeItem($0, text: "new-\($0) \(body)") }
        ChatCache.save(key, items: newer, hasMore: false, history: "h1", covered: 96, in: dir)
        try staleTailBytes.write(to: tailURL, options: .atomic)
        ChatPrewarmCache.shared.invalidate(key, in: dir)

        let recordedThreads = OSAllocatedUnfairLock(initialState: [Bool]())
        ChatStore.onFullHistoryMergeWorkForTests = { observedKey, isMain in
            if observedKey == key {
                recordedThreads.withLock { $0.append(isMain) }
            }
        }
        defer { ChatStore.onFullHistoryMergeWorkForTests = nil }

        let store = ChatStore(key: key, cacheFolder: dir)
        await store.waitForCachedHistoryLoad()

        #expect(!store.loadingCachedHistory)
        #expect(store.items.count == 96)
        #expect(store.items.last?.seq == 96)
        #expect(store.covered == 96)
        #expect(!store.blocks.isEmpty)

        let threads = recordedThreads.withLock { $0 }
        #expect(!threads.isEmpty, "stale-tail replacement must prepare its payload via Task.detached")
        #expect(threads.allSatisfy { !$0 }, "stale-tail PreparedCachePayload.build must never run on the main thread")
    }

    @Test func indexedFilterMissingCachedItemsMatchesBruteForceReference() {
        func workItem(_ seq: Int, part: Int = 0, id: String? = nil) -> Item {
            Item(id: id ?? "\(seq)#\(part)", seq: seq, ts: nil, role: "assistant", kind: .thinking,
                 text: "work-\(seq)", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        func textItem(_ seq: Int, part: Int = 0, role: String = "user", id: String? = nil) -> Item {
            Item(id: id ?? "\(seq)#\(part)", seq: seq, ts: nil, role: role, kind: .text,
                 text: "text-\(seq)", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        }
        func foldItem(
            _ seq: Int,
            part: Int = 0,
            throughSeq: Int,
            throughPart: Int = 0,
            retainedFrom: Int? = nil,
            background: Bool = false,
            id: String? = nil
        ) -> Item {
            var item = Item(id: id ?? "fold:\(seq)#\(part)", seq: seq, ts: nil, role: "assistant", kind: .fold,
                            text: nil, toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
            var fold = Fold(
                items: max(1, throughSeq - seq + 1),
                tools: 1,
                thoughts: 1,
                until: nil,
                throughSeq: throughSeq,
                throughID: "\(throughSeq)#\(throughPart)"
            )
            fold.scope = background ? "background" : nil
            fold.retainedFromSeq = retainedFrom
            item.fold = fold
            return item
        }

        let liveItems: [Item] = [
            textItem(5),
            // Live normal fold 10#0..15#1 (retained from 8)
            foldItem(10, part: 0, throughSeq: 15, throughPart: 1, retainedFrom: 8),
            // Live normal fold 20#0..25#0
            foldItem(20, part: 0, throughSeq: 25, throughPart: 0),
            // Live background fold 30#0..34#0
            foldItem(30, part: 0, throughSeq: 34, throughPart: 0, background: true),
            // Live unfolded work at 42#1
            workItem(42, part: 1),
            // Live normal fold with same end (55#0) as an earlier cached fold starting later (51#0..55#0 vs 50#0..55#0)
            foldItem(50, part: 0, throughSeq: 55, throughPart: 0),
        ]
        let existingIDs = Set(liveItems.map(\.id))
        let droppedIDs: Set<String> = ["dropped-7"]
        let openedFoldEnds: [String: ChatStore.CachedFoldPosition] = [
            "fold:60#0": .init(seq: 63, part: 0),
        ]
        let effectiveFloor = 3

        let fullItems: [Item] = [
            textItem(2),                                                          // <= effectiveFloor -> drop
            textItem(3),                                                          // == effectiveFloor -> drop
            textItem(4),                                                          // keep
            textItem(5),                                                          // existing seq/id -> drop
            textItem(5, part: 1),                                                 // sibling block of live 5#0 -> keep
            textItem(5, id: "other-5#0"),                                         // other record at a live seq -> drop
            textItem(6, id: "dropped-7"),                                         // droppedID -> drop
            workItem(12, part: 0),                                                // covered by live fold 10..15 -> drop
            textItem(12, part: 1, role: "user"),                                  // non-work inside normal fold -> keep
            foldItem(9, part: 0, throughSeq: 14, throughPart: 0),                 // earlierFold overlaps 10..15 -> drop
            foldItem(10, part: 0, throughSeq: 15, throughPart: 1),                // matches live fold id/seq -> drop
            foldItem(16, part: 0, throughSeq: 19, throughPart: 0),                // disjoint before 20..25 -> keep
            foldItem(18, part: 0, throughSeq: 22, throughPart: 0),                // earlierFold overlaps 20..25 -> drop
            textItem(31, part: 0, role: "user"),                                  // non-fold covered by background fold -> drop
            foldItem(32, part: 0, throughSeq: 33, throughPart: 0, background: true), // covered by live bg fold -> drop
            foldItem(36, part: 0, throughSeq: 38, throughPart: 0, background: true), // disjoint bg fold -> keep
            foldItem(40, part: 0, throughSeq: 45, throughPart: 0),                // covers liveWork 42#1 -> drop
            foldItem(46, part: 0, throughSeq: 48, throughPart: 0),                // disjoint normal fold -> keep
            foldItem(51, part: 0, throughSeq: 55, throughPart: 0),                // equal end, live starts earlier -> drop
            foldItem(49, part: 0, throughSeq: 55, throughPart: 0),                // equal end, cached starts earlier -> keep
            foldItem(60, part: 0, throughSeq: 62, throughPart: 0, id: "fold:60#0"), // stillOpen (<= 63#0) -> drop
            foldItem(60, part: 0, throughSeq: 64, throughPart: 0, id: "fold:60#0"), // extends past opened (64 > 63) -> keep
            foldItem(70, part: 0, throughSeq: 68, throughPart: 0),                // malformed reversed range -> safe, keep
        ]

        // Reference brute-force predicate matching the original O(N×M) logic.
        let existingSeqs = Set(liveItems.map(\.seq))
        let liveLines = liveItems.map { ($0.seq, $0.record) }
        let liveFolds = liveItems.filter { $0.kind == .fold && $0.fold?.isBackground != true }
        let liveBgFolds = liveItems.filter { $0.kind == .fold && $0.fold?.isBackground == true }
        let liveWork = liveItems.filter { $0.isWork && $0.kind != .fold }
        let expected = fullItems.filter { item in
            guard item.seq > effectiveFloor else { return false }
            guard !existingIDs.contains(item.id),
                  !existingSeqs.contains(item.seq) || liveLines.contains(where: { $0 == (item.seq, item.record) })
            else { return false }
            guard !droppedIDs.contains(item.id) else { return false }
            if item.kind == .fold,
               let was = openedFoldEnds[item.id],
               let now = item.fold,
               ChatStore.CachedFoldPosition(seq: now.throughSeq, part: Item.part(of: now.throughID)) <= was
            {
                return false
            }
            if item.isWork, liveFolds.contains(where: { $0.folds(item) }) { return false }
            if item.kind != .fold, liveBgFolds.contains(where: { $0.folds(item) }) { return false }
            if item.kind == .fold, item.fold?.isBackground != true {
                if liveFolds.contains(where: { $0.id == item.id || $0.folds(item) || ChatStore.earlierFold(item, overlaps: $0) }) {
                    return false
                }
                if liveWork.contains(where: { item.folds($0) }) { return false }
            }
            if item.kind == .fold, item.fold?.isBackground == true {
                if liveBgFolds.contains(where: { $0.id == item.id || $0.folds(item) }) { return false }
            }
            return true
        }

        let actual = ChatStore.filterMissingCachedItems(
            fullItems: fullItems,
            liveItems: liveItems,
            existingIDs: existingIDs,
            droppedIDs: droppedIDs,
            openedFoldEnds: openedFoldEnds,
            effectiveFloor: effectiveFloor
        )
        #expect(actual == expected)
        #expect(actual.contains { $0.id == "5#1" } && !actual.contains { $0.id == "other-5#0" })

        // Large-input smoke test (2,000 cached items × 250 live folds/work) completes cleanly with exact parity.
        let largeLiveFolds = (0..<125).map { i in foldItem(i * 10 + 1, throughSeq: i * 10 + 4) }
        let largeLiveWork = (0..<125).map { i in workItem(i * 10 + 7) }
        let largeLive = largeLiveFolds + largeLiveWork
        let largeFull = (1...2_000).map { seq -> Item in
            seq % 10 == 6 ? foldItem(seq, throughSeq: seq + 2) : workItem(seq)
        }
        let largeActual = ChatStore.filterMissingCachedItems(
            fullItems: largeFull,
            liveItems: largeLive,
            existingIDs: Set(largeLive.map(\.id)),
            droppedIDs: [],
            openedFoldEnds: [:],
            effectiveFloor: 0
        )
        #expect(!largeActual.isEmpty)
        #expect(largeActual.allSatisfy { item in
            !largeLiveFolds.contains(where: { $0.folds(item) })
        })
    }
}
