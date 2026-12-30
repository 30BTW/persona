import Foundation
import os
import PersonaWire

extension ChatStore {
    #if DEBUG
    private nonisolated static let fullHistoryMergeObserverLock =
        OSAllocatedUnfairLock<(@Sendable (SessionKey, Bool) -> Void)?>(initialState: nil)

    nonisolated static var onFullHistoryMergeWorkForTests: (@Sendable (SessionKey, Bool) -> Void)? {
        get { fullHistoryMergeObserverLock.withLock { $0 } }
        set { fullHistoryMergeObserverLock.withLock { $0 = newValue } }
    }

    private nonisolated static func reportFullHistoryMergeThreadForTests(key: SessionKey) {
        let observer = fullHistoryMergeObserverLock.withLock { $0 }
        observer?(key, Thread.isMainThread)
    }
    #endif

    /// Lexicographic `(seq, part)` position used for O(log M) fold-range and work deduplication off `@MainActor`.
    nonisolated struct CachedLine: Hashable, Sendable {
        let seq: Int
        let record: Substring
    }

    nonisolated struct CachedFoldPosition: Comparable, Hashable, Sendable {
        let seq: Int
        let part: Int

        static func < (lhs: Self, rhs: Self) -> Bool {
            (lhs.seq, lhs.part) < (rhs.seq, rhs.part)
        }
    }

    /// Merged disjoint closed intervals supporting O(log M) point-in-fold membership checks.
    private nonisolated struct FoldRangeIndex: Sendable {
        private let merged: [(start: CachedFoldPosition, end: CachedFoldPosition)]

        init(folds: [Item]) {
            var raw: [(start: CachedFoldPosition, end: CachedFoldPosition)] = []
            raw.reserveCapacity(folds.count)
            for item in folds {
                guard let f = item.fold else { continue }
                let start = CachedFoldPosition(seq: item.seq, part: item.part)
                let end = CachedFoldPosition(seq: f.throughSeq, part: Item.part(of: f.throughID))
                guard start <= end else { continue }
                raw.append((start, end))
            }
            guard !raw.isEmpty else {
                merged = []
                return
            }
            raw.sort { ($0.start, $0.end) < ($1.start, $1.end) }
            var out: [(start: CachedFoldPosition, end: CachedFoldPosition)] = []
            out.reserveCapacity(raw.count)
            for interval in raw {
                if let last = out.last, interval.start <= last.end {
                    if interval.end > last.end {
                        out[out.count - 1].end = interval.end
                    }
                } else {
                    out.append(interval)
                }
            }
            merged = out
        }

        func contains(_ pos: CachedFoldPosition) -> Bool {
            guard !merged.isEmpty else { return false }
            var lo = 0
            var hi = merged.count
            while lo < hi {
                let mid = lo + (hi - lo) / 2
                if merged[mid].start <= pos {
                    lo = mid + 1
                } else {
                    hi = mid
                }
            }
            guard lo > 0 else { return false }
            return merged[lo - 1].end >= pos
        }
    }

    /// Sorted live work positions supporting O(log M) range-contains-any checks for cached folds.
    private nonisolated struct WorkPositionIndex: Sendable {
        private let positions: [CachedFoldPosition]

        init(work: [Item]) {
            guard !work.isEmpty else {
                positions = []
                return
            }
            var raw = work.map { CachedFoldPosition(seq: $0.seq, part: $0.part) }
            raw.sort()
            positions = raw
        }

        func containsAny(from start: CachedFoldPosition, through end: CachedFoldPosition) -> Bool {
            guard start <= end, !positions.isEmpty else { return false }
            var lo = 0
            var hi = positions.count
            while lo < hi {
                let mid = lo + (hi - lo) / 2
                if positions[mid] < start {
                    lo = mid + 1
                } else {
                    hi = mid
                }
            }
            return lo < positions.count && positions[lo] <= end
        }
    }

    /// Indexed mirror of `ChatStore.earlierFold(_:overlaps:)` supporting O(log M) queries against live folds.
    private nonisolated struct EarlierFoldIndex: Sendable {
        private struct Entry: Sendable {
            let start: CachedFoldPosition
            let end: CachedFoldPosition
            let seqPos: CachedFoldPosition
        }

        private let entries: [Entry]
        private let suffixMinStart: [CachedFoldPosition]
        private let equalEndPrefixMinStart: [CachedFoldPosition]

        init(liveFolds: [Item]) {
            var raw: [Entry] = []
            raw.reserveCapacity(liveFolds.count)
            for item in liveFolds {
                guard let fold = item.fold else { continue }
                let start = CachedFoldPosition(seq: item.foldStartSeq, part: item.part)
                let end = CachedFoldPosition(seq: fold.throughSeq, part: Item.part(of: fold.throughID))
                let seqPos = CachedFoldPosition(seq: item.seq, part: item.part)
                raw.append(Entry(start: start, end: end, seqPos: seqPos))
            }
            guard !raw.isEmpty else {
                entries = []
                suffixMinStart = []
                equalEndPrefixMinStart = []
                return
            }
            raw.sort { ($0.end, $0.seqPos) < ($1.end, $1.seqPos) }
            var suffix = Array(repeating: raw[raw.count - 1].start, count: raw.count)
            for i in stride(from: raw.count - 2, through: 0, by: -1) {
                suffix[i] = min(raw[i].start, suffix[i + 1])
            }
            var eqPrefix = Array(repeating: raw[0].start, count: raw.count)
            for i in 1..<raw.count {
                if raw[i].end == raw[i - 1].end {
                    eqPrefix[i] = min(raw[i].start, eqPrefix[i - 1])
                } else {
                    eqPrefix[i] = raw[i].start
                }
            }
            entries = raw
            suffixMinStart = suffix
            equalEndPrefixMinStart = eqPrefix
        }

        func hasNewerOverlapping(_ older: Item) -> Bool {
            guard !entries.isEmpty, let olderFold = older.fold else { return false }
            let olderStart = CachedFoldPosition(seq: older.foldStartSeq, part: older.part)
            let olderEnd = CachedFoldPosition(seq: olderFold.throughSeq, part: Item.part(of: olderFold.throughID))
            let olderSeqPos = CachedFoldPosition(seq: older.seq, part: older.part)

            // First entry with `end > olderEnd`.
            var lo = 0
            var hi = entries.count
            while lo < hi {
                let mid = lo + (hi - lo) / 2
                if entries[mid].end <= olderEnd {
                    lo = mid + 1
                } else {
                    hi = mid
                }
            }
            let gtStart = lo
            if gtStart < entries.count {
                var checkIdx = gtStart
                if olderStart > olderEnd {
                    var sLo = gtStart
                    var sHi = entries.count
                    while sLo < sHi {
                        let mid = sLo + (sHi - sLo) / 2
                        if entries[mid].end < olderStart {
                            sLo = mid + 1
                        } else {
                            sHi = mid
                        }
                    }
                    checkIdx = sLo
                }
                if checkIdx < entries.count && suffixMinStart[checkIdx] <= olderEnd {
                    return true
                }
            }

            // Tie on `end == olderEnd`: requires `olderStart <= olderEnd` and `newerSeqPos < olderSeqPos`.
            guard olderStart <= olderEnd else { return false }
            var eqLo = 0
            var eqHi = gtStart
            while eqLo < eqHi {
                let mid = eqLo + (eqHi - eqLo) / 2
                if entries[mid].end < olderEnd {
                    eqLo = mid + 1
                } else {
                    eqHi = mid
                }
            }
            guard eqLo < gtStart else { return false }
            var cutLo = eqLo
            var cutHi = gtStart
            while cutLo < cutHi {
                let mid = cutLo + (cutHi - cutLo) / 2
                if entries[mid].seqPos < olderSeqPos {
                    cutLo = mid + 1
                } else {
                    cutHi = mid
                }
            }
            return cutLo > eqLo && equalEndPrefixMinStart[cutLo - 1] <= olderEnd
        }
    }

    /// Snapshot of `@MainActor` state passed into `Task.detached` for full-history cache reconciliation.
    nonisolated struct CachedHistoryMergeInput: Sendable {
        let key: SessionKey
        let history: String?
        let liveItems: [Item]
        let existingItemRevisions: [String: Int]
        let rebuildRevision: Int
        let existingBranchGroups: [String: BranchGroup]
        let droppedIDs: Set<String>
        let openedFoldEnds: [String: CachedFoldPosition]
        let clearFloorSeq: Int?
        let covered: Int
        let hasMore: Bool
        let hasAuthoritativeStart: Bool
        let loadedOnce: Bool
        let anchored: Bool
        let partial: Bool
        let fullItems: [Item]
        let fullHasMore: Bool
        let fullCovered: Int
        let fullClearFloorSeq: Int?
    }

    /// Complete off-main-actor merge result ready for O(1) atomic publication on `@MainActor`.
    nonisolated struct PreparedFullHistoryMerge: Sendable {
        let clearReconciled: Bool
        let clearFloorSeq: Int?
        let itemsChanged: Bool
        let items: [Item]
        let itemRevisions: [String: Int]
        let branchGroupsByItemID: [String: BranchGroup]
        let covered: Int
        let hasMore: Bool
        let rows: [ChatRow]
        let blocks: [ChatBlock]
        let blocksWindow: BlocksWindowSnapshot
        let tasks: TaskIndex
        let derived: ChatStoreDerived
        let lastPromptID: String?
        let latestIndexedInputID: String?
    }

    private struct CachedHistoryMergeGeneration: Equatable {
        let resets: Int
        let itemsRevision: Int
        let rebuildRevision: Int
        let history: String?
        let clearFloorSeq: Int?
        let covered: Int
        let hasMore: Bool
        let loadedOnce: Bool
        let anchored: Bool
        let partial: Bool
        let hasAuthoritativeStart: Bool
        let arrivedAt: Date?
        let openedCount: Int
        let droppedCount: Int
    }

    private func currentCachedHistoryMergeGeneration() -> CachedHistoryMergeGeneration {
        CachedHistoryMergeGeneration(
            resets: resets,
            itemsRevision: itemsRevision,
            rebuildRevision: rebuildRevision,
            history: history,
            clearFloorSeq: clearFloorSeq,
            covered: covered,
            hasMore: hasMore,
            loadedOnce: loadedOnce,
            anchored: anchored,
            partial: partial,
            hasAuthoritativeStart: hasAuthoritativeStart,
            arrivedAt: arrivedAt,
            openedCount: opened.count,
            droppedCount: droppedDuringCachedLoad.count
        )
    }

    nonisolated static func makeBlocksWindowSnapshot(
        history: String?,
        items: [Item],
        hasMore: Bool,
        loadedOnce: Bool,
        anchored: Bool,
        partial: Bool
    ) -> BlocksWindowSnapshot {
        BlocksWindowSnapshot(
            history: history,
            firstSequence: items.first?.seq,
            hasItems: !items.isEmpty,
            earliestTimestamp: items.lazy.compactMap(\.ts).first(where: \.isMeaningful),
            hasMore: hasMore,
            loadedOnce: loadedOnce,
            anchored: anchored,
            partial: partial
        )
    }

    nonisolated static func promptMarkers(in items: [Item]) -> (lastPromptID: String?, latestIndexedInputID: String?) {
        let promptID = items.last { $0.role == "user" && $0.kind == .text && !$0.isWithdrawn }?.id
        let indexedID = items.last { item in
            item.isUserInput &&
            !item.isWithdrawn &&
            Injected.of(item) == nil &&
            item.from == nil &&
            MessageSource.of(item) == nil &&
            !(item.text ?? "").hasPrefix("/loop")
        }?.entry
        return (promptID, indexedID)
    }

    /// Filters cached history items against live state using `Set` lookups and O(log M) interval/position indices,
    /// eliminating the O(N×M) nested scans over `liveFolds` / `liveBackgroundFolds` / `liveWork`.
    nonisolated static func filterMissingCachedItems(
        fullItems: [Item],
        liveItems: [Item],
        existingIDs: Set<String>,
        droppedIDs: Set<String>,
        openedFoldEnds: [String: CachedFoldPosition],
        effectiveFloor: Int
    ) -> [Item] {
        // A live line wins over a cached line at its seq, except for the cached blocks of the same record: one record
        // gives several blocks one seq (Antigravity's `#thinking`, `#text`, `#tool<k>`), and a live page may hold
        // only some of them.
        let existingSeqs = Set(liveItems.map(\.seq))
        let existingRecords = Set(liveItems.map { CachedLine(seq: $0.seq, record: $0.record) })
        var liveFolds: [Item] = []
        var liveBackgroundFolds: [Item] = []
        var liveWork: [Item] = []
        var liveFoldIDs: Set<String> = []
        var liveBackgroundFoldIDs: Set<String> = []
        for item in liveItems {
            if item.kind == .fold {
                if item.fold?.isBackground == true {
                    liveBackgroundFolds.append(item)
                    liveBackgroundFoldIDs.insert(item.id)
                } else {
                    liveFolds.append(item)
                    liveFoldIDs.insert(item.id)
                }
            } else if item.isWork {
                liveWork.append(item)
            }
        }
        let liveFoldRanges = FoldRangeIndex(folds: liveFolds)
        let liveBackgroundFoldRanges = FoldRangeIndex(folds: liveBackgroundFolds)
        let liveEarlierFoldIndex = EarlierFoldIndex(liveFolds: liveFolds)
        let liveWorkIndex = WorkPositionIndex(work: liveWork)

        return fullItems.filter { item in
            guard item.seq > effectiveFloor else { return false }
            guard !existingIDs.contains(item.id),
                  !existingSeqs.contains(item.seq) || existingRecords.contains(CachedLine(seq: item.seq, record: item.record))
            else { return false }
            guard !droppedIDs.contains(item.id) else { return false }
            if item.kind == .fold,
               let wasEnd = openedFoldEnds[item.id],
               let now = item.fold,
               CachedFoldPosition(seq: now.throughSeq, part: Item.part(of: now.throughID)) <= wasEnd
            {
                return false
            }
            let pos = CachedFoldPosition(seq: item.seq, part: item.part)
            if item.isWork, liveFoldRanges.contains(pos) { return false }
            if item.kind != .fold, liveBackgroundFoldRanges.contains(pos) { return false }
            if item.kind == .fold, item.fold?.isBackground != true {
                if liveFoldIDs.contains(item.id)
                    || liveFoldRanges.contains(pos)
                    || liveEarlierFoldIndex.hasNewerOverlapping(item)
                {
                    return false
                }
                if let fold = item.fold {
                    let end = CachedFoldPosition(seq: fold.throughSeq, part: Item.part(of: fold.throughID))
                    if liveWorkIndex.containsAny(from: pos, through: end) { return false }
                }
            }
            if item.kind == .fold, item.fold?.isBackground == true {
                if liveBackgroundFoldIDs.contains(item.id) || liveBackgroundFoldRanges.contains(pos) {
                    return false
                }
            }
            return true
        }
    }

    /// Performs full-history deduplication, sorted merge, and derived projection construction off `@MainActor`.
    nonisolated static func computeCachedFullHistoryMerge(_ input: CachedHistoryMergeInput) -> PreparedFullHistoryMerge? {
        let currentFloor = input.clearFloorSeq ?? -1
        let fullFloor = input.fullClearFloorSeq ?? -1
        var clearReconciled = false
        var effectiveClearFloor = input.clearFloorSeq
        var liveItems = input.liveItems
        var itemsChanged = false
        if fullFloor > currentFloor {
            effectiveClearFloor = input.fullClearFloorSeq
            let beforeCount = liveItems.count
            liveItems.removeAll { $0.seq <= fullFloor }
            if liveItems.count != beforeCount { itemsChanged = true }
            clearReconciled = true
        }

        let effectiveFloor = effectiveClearFloor ?? 0
        let existingIDs: Set<String> = itemsChanged
            ? Set(liveItems.map(\.id))
            : Set(input.existingItemRevisions.keys)
        let missing = filterMissingCachedItems(
            fullItems: input.fullItems,
            liveItems: liveItems,
            existingIDs: existingIDs,
            droppedIDs: input.droppedIDs,
            openedFoldEnds: input.openedFoldEnds,
            effectiveFloor: effectiveFloor
        )
        let nextCovered = max(input.covered, input.fullCovered)
        let nextHasMore = input.hasAuthoritativeStart ? input.hasMore : input.fullHasMore
        guard clearReconciled || !missing.isEmpty || nextCovered != input.covered || nextHasMore != input.hasMore else {
            return nil
        }

        var mergedItems = liveItems
        var nextBranchGroups = input.existingBranchGroups
        if !missing.isEmpty {
            var merged: [Item] = []
            merged.reserveCapacity(liveItems.count + missing.count)
            var i = 0
            var j = 0
            while i < missing.count && j < liveItems.count {
                if (missing[i].seq, missing[i].part) < (liveItems[j].seq, liveItems[j].part) {
                    merged.append(missing[i])
                    i += 1
                } else {
                    merged.append(liveItems[j])
                    j += 1
                }
            }
            if i < missing.count { merged.append(contentsOf: missing[i...]) }
            if j < liveItems.count { merged.append(contentsOf: liveItems[j...]) }
            mergedItems = merged
            itemsChanged = true
            for it in missing {
                if let bg = it.branchGroup { nextBranchGroups[it.id] = bg }
            }
        }

        var nextItemRevisions = input.existingItemRevisions
        if itemsChanged {
            var rebuiltRevs: [String: Int] = [:]
            rebuiltRevs.reserveCapacity(mergedItems.count)
            for item in mergedItems {
                rebuiltRevs[item.id] = input.existingItemRevisions[item.id] ?? input.rebuildRevision
            }
            nextItemRevisions = rebuiltRevs
        }

        let rows = ChatStore.buildRows(mergedItems)
        let blocks = ChatBlock.build(rows)
        let blocksWindow = makeBlocksWindowSnapshot(
            history: input.history,
            items: mergedItems,
            hasMore: nextHasMore,
            loadedOnce: input.loadedOnce,
            anchored: input.anchored,
            partial: input.partial
        )
        let tasks = TaskIndex.build(mergedItems)
        let derived = ChatStoreDerived.build(mergedItems)
        let markers = promptMarkers(in: mergedItems)

        return PreparedFullHistoryMerge(
            clearReconciled: clearReconciled,
            clearFloorSeq: effectiveClearFloor,
            itemsChanged: itemsChanged,
            items: mergedItems,
            itemRevisions: nextItemRevisions,
            branchGroupsByItemID: nextBranchGroups,
            covered: nextCovered,
            hasMore: nextHasMore,
            rows: rows,
            blocks: blocks,
            blocksWindow: blocksWindow,
            tasks: tasks,
            derived: derived,
            lastPromptID: markers.lastPromptID,
            latestIndexedInputID: markers.latestIndexedInputID
        )
    }

    /// Pre-decoded and pre-built cache slice prepared off `@MainActor` so publishing cached history on the main
    /// actor performs only O(1) property assignment (P1 / P10).
    nonisolated struct PreparedCachePayload: Sendable {
        let items: [Item]
        let hasMore: Bool
        let history: String?
        let covered: Int
        let clearFloorSeq: Int?
        let rows: [ChatRow]
        let blocks: [ChatBlock]
        let tasks: TaskIndex
        let derived: ChatStoreDerived

        static func build(
            from loaded: (items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?),
            key: SessionKey
        ) -> Self {
            let items = ChatStore.withImageRefs(loaded.items, key)
            let rows = ChatStore.buildRows(items)
            let blocks = ChatBlock.build(rows)
            let tasks = TaskIndex.build(items)
            let derived = ChatStoreDerived.build(items)
            return Self(
                items: items,
                hasMore: loaded.hasMore,
                history: loaded.history,
                covered: loaded.covered ?? (items.last?.seq ?? 0),
                clearFloorSeq: loaded.clearFloorSeq,
                rows: rows,
                blocks: blocks,
                tasks: tasks,
                derived: derived
            )
        }
    }

    nonisolated private enum AsyncWarmupStage1: Sendable {
        case tail(PreparedCachePayload)
        case full(PreparedCachePayload)
        case empty
    }

    func applyPrewarmed(_ prewarmed: ChatPrewarmCache.Prewarmed) {
        clearFloorSeq = prewarmed.clearFloorSeq
        items = prewarmed.items
        reindexItems()
        branchGroupsByItemID = [:]
        for it in items {
            if let bg = it.branchGroup { branchGroupsByItemID[it.id] = bg }
        }
        hasMore = prewarmed.hasMore
        history = prewarmed.history
        covered = prewarmed.covered
        rows = prewarmed.rows
        blocks = prewarmed.blocks
        blocksWindow = makeBlocksWindow(items: items, hasMore: hasMore, loadedOnce: loadedOnce, anchored: anchored, partial: partial)
        tasks = prewarmed.tasks
        applyDerived(prewarmed.derived)
        syncPromptMarkers()
        version += 1
    }

    func applyPreparedCachePayload(_ prepared: PreparedCachePayload) {
        clearFloorSeq = prepared.clearFloorSeq
        opened = [:]
        backgroundFoldStates = [:]
        droppedDuringCachedLoad.removeAll()
        invalidateSettled()
        items = prepared.items
        if !pending.isEmpty {
            pending.removeAll { msg in items.contains { PendingMessage.tied($0, to: msg.id) == true } }
        }
        reindexItems()
        branchGroupsByItemID = [:]
        for it in items {
            if let bg = it.branchGroup { branchGroupsByItemID[it.id] = bg }
        }
        hasMore = prepared.hasMore
        history = prepared.history
        covered = prepared.covered
        rows = prepared.rows
        blocks = prepared.blocks
        blocksWindow = makeBlocksWindow(items: items, hasMore: hasMore, loadedOnce: loadedOnce, anchored: anchored, partial: partial)
        tasks = prepared.tasks
        applyDerived(prepared.derived)
        syncPromptMarkers()
        version += 1
    }

    func applyCachedPayload(_ cached: (items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?)) {
        applyPreparedCachePayload(PreparedCachePayload.build(from: cached, key: key))
    }

    /// Awaits completion of Stage 1 (fast `.tail.json` slice or single-file `.json` read) without waiting for
    /// Stage 2 full history hydration on large chats.
    func waitForTailWarmup() async {
        _ = await tailWarmupTask?.value
    }

    /// Awaits completion of the entire asynchronous disk cache warm-up pipeline (tail + full history reconciliation).
    func waitForCachedHistoryLoad() async {
        await fullHistoryLoadTask?.value
    }

    /// Starts safe two-stage off-main-actor disk cache warm-up so `ChatStore.init` never performs synchronous
    /// disk I/O on `@MainActor`:
    /// 1. Stage 1 reads `.tail.json` (large chats) or `.json` (small/legacy chats) and prebuilds rows/blocks off
    ///    the main actor, painting the tail as soon as it lands.
    /// 2. When `.tail.json` existed, Stage 2 loads full `.json` off the main actor and reconciles seamlessly via
    ///    `mergeCachedFullHistory` without clobbering live server state, folds, or drops.
    func startAsyncDiskWarmup() {
        let key = self.key
        let cacheFolder = self.cacheFolder
        let expectedResets = self.resets
        loadingCachedHistory = true
        warmingCachedTail = true

        let tailTask = Task<PreparedCachePayload?, Never> { [weak self] in
            let stage1: AsyncWarmupStage1 = await Task.detached(priority: .userInitiated) {
                guard !Task.isCancelled else { return .empty }
                if let tail = ChatCache.loadTail(key, in: cacheFolder) {
                    return .tail(PreparedCachePayload.build(from: tail, key: key))
                }
                if let full = ChatCache.load(key, in: cacheFolder) {
                    return .full(PreparedCachePayload.build(from: full, key: key))
                }
                return .empty
            }.value
            guard !Task.isCancelled, let self else { return nil }
            switch stage1 {
            case .empty:
                self.finishAsyncCacheWarmupEmpty(expectedResets: expectedResets)
                return nil
            case .full(let prepared):
                await self.applyAsyncFullCacheWarmup(prepared, expectedResets: expectedResets)
                return nil
            case .tail(let tailPrepared):
                let shouldLoadFull = self.applyAsyncTailWarmup(tailPrepared, expectedResets: expectedResets)
                return shouldLoadFull ? tailPrepared : nil
            }
        }
        tailWarmupTask = tailTask

        fullHistoryLoadTask = Task { [weak self] in
            guard let tailPrepared = await tailTask.value else { return }
            guard !Task.isCancelled else { return }
            let full = await Task.detached(priority: .userInitiated) {
                guard !Task.isCancelled else {
                    return Optional<(items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?)>.none
                }
                return ChatCache.load(key, in: cacheFolder).map { loaded in
                    (
                        items: ChatStore.withImageRefs(loaded.items, key),
                        hasMore: loaded.hasMore,
                        history: loaded.history,
                        covered: loaded.covered,
                        clearFloorSeq: loaded.clearFloorSeq
                    )
                }
            }.value
            guard !Task.isCancelled else { return }
            await self?.mergeCachedFullHistory(
                full,
                expectedHistory: tailPrepared.history,
                expectedClearFloor: tailPrepared.clearFloorSeq,
                expectedCovered: tailPrepared.covered,
                expectedLastSeq: tailPrepared.items.last?.seq,
                expectedResets: expectedResets
            )
        }
    }

    private func applyAsyncTailWarmup(_ tail: PreparedCachePayload, expectedResets: Int) -> Bool {
        guard !Task.isCancelled, resets == expectedResets else { return false }
        warmingCachedTail = false
        if arrivedAt == nil, !loadedOnce, items.isEmpty, history == nil {
            applyPreparedCachePayload(tail)
        }
        return true
    }

    private func applyAsyncFullCacheWarmup(_ prepared: PreparedCachePayload, expectedResets: Int) async {
        guard !Task.isCancelled, resets == expectedResets else { return }
        warmingCachedTail = false
        if arrivedAt == nil, !loadedOnce, items.isEmpty, history == nil {
            loadingCachedHistory = false
            tailWarmupTask = nil
            fullHistoryLoadTask = nil
            droppedDuringCachedLoad.removeAll()
            let shouldSave = pendingSaveAfterFullHistory
            let shouldFlush = pendingFlushAfterFullHistory
            pendingSaveAfterFullHistory = false
            pendingFlushAfterFullHistory = false
            applyPreparedCachePayload(prepared)
            if shouldSave {
                scheduleSave()
                if shouldFlush { cacheSaver.flush() }
            }
            return
        }
        await mergeCachedFullHistory(
            (
                items: prepared.items,
                hasMore: prepared.hasMore,
                history: prepared.history,
                covered: prepared.covered,
                clearFloorSeq: prepared.clearFloorSeq
            ),
            expectedHistory: history,
            expectedClearFloor: clearFloorSeq,
            expectedCovered: covered,
            expectedLastSeq: items.last?.seq,
            expectedResets: expectedResets,
            prebuilt: prepared
        )
    }

    private func finishAsyncCacheWarmupEmpty(expectedResets: Int) {
        guard !Task.isCancelled, resets == expectedResets else { return }
        warmingCachedTail = false
        loadingCachedHistory = false
        tailWarmupTask = nil
        fullHistoryLoadTask = nil
        droppedDuringCachedLoad.removeAll()
        let shouldSave = pendingSaveAfterFullHistory
        let shouldFlush = pendingFlushAfterFullHistory
        pendingSaveAfterFullHistory = false
        pendingFlushAfterFullHistory = false
        if shouldSave {
            scheduleSave()
            if shouldFlush { cacheSaver.flush() }
        }
    }

    private func finishCachedFullHistoryLoad(forceSave: Bool, publish: () -> Void) {
        loadingCachedHistory = false
        fullHistoryLoadTask = nil
        droppedDuringCachedLoad.removeAll()
        let shouldSave = pendingSaveAfterFullHistory || forceSave
        let shouldFlush = pendingFlushAfterFullHistory
        pendingSaveAfterFullHistory = false
        pendingFlushAfterFullHistory = false
        publish()
        if shouldSave {
            scheduleSave()
            if shouldFlush { cacheSaver.flush() }
        }
    }

    func cancelCachedFullHistoryLoad() {
        tailWarmupTask?.cancel()
        tailWarmupTask = nil
        fullHistoryLoadTask?.cancel()
        fullHistoryLoadTask = nil
        warmingCachedTail = false
        loadingCachedHistory = false
        pendingSaveAfterFullHistory = false
        pendingFlushAfterFullHistory = false
        droppedDuringCachedLoad.removeAll()
    }

    func mergeCachedFullHistory(
        _ full: (items: [Item], hasMore: Bool, history: String?, covered: Int?, clearFloorSeq: Int?)?,
        expectedHistory: String?,
        expectedClearFloor: Int?,
        expectedCovered: Int,
        expectedLastSeq: Int?,
        expectedResets: Int,
        prebuilt: PreparedCachePayload? = nil
    ) async {
        guard !Task.isCancelled, resets == expectedResets else { return }
        guard let full else {
            finishCachedFullHistoryLoad(forceSave: false) {}
            return
        }
        let fullCovered = full.covered ?? (full.items.last?.seq ?? 0)
        let tailWasStale = full.history != expectedHistory
            || full.clearFloorSeq != expectedClearFloor
            || fullCovered > expectedCovered
            || (full.items.last?.seq ?? 0) > (expectedLastSeq ?? 0)

        while !Task.isCancelled {
            guard resets == expectedResets else { return }
            let generation = currentCachedHistoryMergeGeneration()

            // Full `.json` is always written before `.tail.json`. If no live server state arrived yet and `.tail.json`
            // lagged behind `.json`, prepare and reconcile directly from `full` off `@MainActor`:
            // - A history change supersedes any local fold state opened on the obsolete tail generation.
            // - Same-history stale replacement only runs when no local folds/drops happened; otherwise fall through to merge.
            if arrivedAt == nil, !loadedOnce, history == expectedHistory, clearFloorSeq == expectedClearFloor,
               (full.history != expectedHistory || (tailWasStale && opened.isEmpty && droppedDuringCachedLoad.isEmpty))
            {
                let payload: PreparedCachePayload
                if let prebuilt {
                    payload = prebuilt
                } else {
                    let key = self.key
                    let fullCopy = full
                    payload = await Task.detached(priority: .userInitiated) {
                        #if DEBUG
                        ChatStore.reportFullHistoryMergeThreadForTests(key: key)
                        #endif
                        return PreparedCachePayload.build(from: fullCopy, key: key)
                    }.value
                }
                guard !Task.isCancelled, resets == expectedResets else { return }
                guard currentCachedHistoryMergeGeneration() == generation else { continue }
                finishCachedFullHistoryLoad(forceSave: true) {
                    self.applyPreparedCachePayload(payload)
                }
                return
            }

            // If live server data already established a different history, do not overwrite it with a mismatched cache.
            guard full.history == history else {
                finishCachedFullHistoryLoad(forceSave: false) {}
                return
            }

            let openedFoldEnds: [String: CachedFoldPosition] = opened.reduce(into: [:]) { acc, pair in
                if let fold = pair.value.fold {
                    acc[pair.key] = CachedFoldPosition(seq: fold.throughSeq, part: Item.part(of: fold.throughID))
                }
            }
            let input = CachedHistoryMergeInput(
                key: key,
                history: history,
                liveItems: items,
                existingItemRevisions: itemRevisions,
                rebuildRevision: rebuildRevision,
                existingBranchGroups: branchGroupsByItemID,
                droppedIDs: droppedDuringCachedLoad,
                openedFoldEnds: openedFoldEnds,
                clearFloorSeq: clearFloorSeq,
                covered: covered,
                hasMore: hasMore,
                hasAuthoritativeStart: hasAuthoritativeStart,
                loadedOnce: loadedOnce,
                anchored: anchored,
                partial: partial,
                fullItems: full.items,
                fullHasMore: full.hasMore,
                fullCovered: fullCovered,
                fullClearFloorSeq: full.clearFloorSeq
            )

            let prepared = await Task.detached(priority: .userInitiated) {
                #if DEBUG
                ChatStore.reportFullHistoryMergeThreadForTests(key: input.key)
                #endif
                return ChatStore.computeCachedFullHistoryMerge(input)
            }.value

            guard !Task.isCancelled, resets == expectedResets else { return }
            guard currentCachedHistoryMergeGeneration() == generation else { continue }

            finishCachedFullHistoryLoad(forceSave: tailWasStale) {
                guard let prepared else { return }
                if prepared.clearReconciled {
                    self.clearFloorSeq = prepared.clearFloorSeq
                }
                if prepared.itemsChanged {
                    self.items = prepared.items
                    self.itemRevisions = prepared.itemRevisions
                    self.branchGroupsByItemID = prepared.branchGroupsByItemID
                    self.invalidateSettled()
                    if self.rebuildScheduled {
                        self.rebuildRevision += 1
                    }
                }
                self.covered = prepared.covered
                self.hasMore = prepared.hasMore
                self.rows = prepared.rows
                self.blocks = prepared.blocks
                self.blocksWindow = prepared.blocksWindow
                self.tasks = prepared.tasks
                self.applyDerived(prepared.derived)
                if self.lastPromptID != prepared.lastPromptID {
                    self.lastPromptID = prepared.lastPromptID
                }
                if self.latestIndexedInputID != prepared.latestIndexedInputID {
                    self.latestIndexedInputID = prepared.latestIndexedInputID
                }
                self.version += 1
            }
            return
        }
    }

    func flushCache() {
        if loadingCachedHistory {
            if pendingSaveAfterFullHistory { pendingFlushAfterFullHistory = true }
            return
        }
        cacheSaver.flush()
    }

    func stopCaching() {
        keepsCache = false
        pendingSaveAfterFullHistory = false
        pendingFlushAfterFullHistory = false
        cacheSaver.cancel()
    }

    func scheduleSave() {
        guard keepsCache, !awaitsCacheBaseline, !partial, !hasFallbackItems else { return }
        if loadingCachedHistory {
            pendingSaveAfterFullHistory = true
            return
        }
        cacheSaver.run { [weak self] in
            guard let self, self.keepsCache, !self.awaitsCacheBaseline, !self.partial, !self.hasFallbackItems,
                  !self.loadingCachedHistory else { return }
            ChatCache.queueSave(key, items: items, hasMore: hasMore, history: history, covered: covered,
                                committedToSeq: committedToSeq, clearFloorSeq: clearFloorSeq, in: cacheFolder)
        }
    }
}
