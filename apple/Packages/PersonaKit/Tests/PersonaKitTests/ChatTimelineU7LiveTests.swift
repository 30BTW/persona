import Foundation
import Testing
@testable import PersonaKit

/// Live Apple chat timeline convergence (`U7.LiveTimeline`): unanchored/missing-anchor hold, anchor resolution,
/// settled fallback and error reveal, clear_floor_seq inclusive mapping, branch rewind defer/promote across pagination,
/// scope switches and before-clear, chained rewind proof invalidation and out-of-order convergence.
struct ChatTimelineU7LiveTests {
    private func item(
        _ id: String, _ role: U7.Role, turn: Int64, causalSeq: Int64? = nil, turnID: String? = nil, ns: Int64
    ) -> U7.Item {
        U7.Item(id: id, role: role, turn: turn, causalSeq: causalSeq, turnID: turnID, atNs: ns, atMs: ns / 1_000_000)
    }

    private func card(
        _ id: String, causalSeq: Int64? = nil, epoch: Int64? = 1, turnID: String? = nil,
        after: String? = nil, ns: Int64
    ) -> U7.FeedCard {
        U7.FeedCard(
            id: id, kind: "card", causalSeq: causalSeq, causalEpoch: epoch,
            turnID: turnID, afterItemID: after, atNs: ns, atMs: ns / 1_000_000
        )
    }

    private func entries(_ items: [U7.Item], lineIDs: [String: String]? = nil) -> [U7.ProjectedEntry] {
        items.map { item in
            U7.ProjectedEntry(
                id: lineIDs?[item.id] ?? item.id, role: item.role, turn: item.turn, causalSeq: item.causalSeq,
                atNs: item.atNs, atMs: item.atMs,
                anchors: [U7.Anchor(id: item.id, causalSeq: U7.itemCausalSeq(item))]
            )
        }
    }

    // MARK: - Unanchored / missing-anchor hold and settled fallback

    @Test func liveTimelineHoldsCardsUntilAnchorVisibleOrSettledError() {
        let timeline = U7.LiveTimeline(conversation: "conv-hold")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, ns: 1_000_000_000)
        let a1 = item("a1", .assistant, turn: 1, causalSeq: 1, ns: 1_100_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, ns: 2_000_000_000)
        let a2 = item("a2", .assistant, turn: 2, causalSeq: 2, ns: 2_100_000_000)
        let anchored = card("f-anchor", causalSeq: 77, turnID: "u2", after: "u2", ns: 2_200_000_000)
        let unanchored = card("f-unanchored", causalSeq: 78, turnID: nil, after: nil, ns: 3_000_000_000)

        // Anchor u2 is not loaded yet and the transcript is still live: both cards stay held and never render.
        let live = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1]), cards: [anchored, unanchored], transcriptItems: [u1, a1],
            settled: false, error: false, hasMore: false
        ))
        #expect(live.causalActive)
        #expect(live.order == ["u1", "a1"])
        #expect(live.held == ["f-anchor", "f-unanchored"])
        #expect(Set(live.order).isDisjoint(with: Set(live.held)))

        // Settled with older history still pending: the unanchored card settles after the known user item, while the
        // missing-anchor card stays held for the page that may contain its anchor.
        let settledPending = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1]), cards: [anchored, unanchored], transcriptItems: [u1, a1],
            settled: true, error: false, hasMore: true
        ))
        #expect(settledPending.order == ["u1", "a1", "f-unanchored"])
        #expect(settledPending.held == ["f-anchor"])
        #expect(settledPending.settled.contains("f-unanchored"))
        #expect(!settledPending.order.contains("f-anchor"))
        #expect(settledPending.order.firstIndex(of: "u1")! < settledPending.order.firstIndex(of: "f-unanchored")!)

        // The anchor page arrives: the anchored card resolves automatically and sorts after the turn's item.
        let resolved = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2, a2]), cards: [anchored, unanchored],
            transcriptItems: [u1, a1, u2, a2], settled: true, error: false, hasMore: false
        ))
        #expect(resolved.order == ["u1", "a1", "u2", "a2", "f-anchor", "f-unanchored"])
        #expect(resolved.resolved.contains("f-anchor"))
        #expect(resolved.held.isEmpty)

        // Error reveal: a missing-anchor card settles even with older history pending, after the known user item.
        let errorTimeline = U7.LiveTimeline(conversation: "conv-error")
        let errorReveal = errorTimeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1]), cards: [anchored], transcriptItems: [u1, a1],
            settled: true, error: true, hasMore: true
        ))
        #expect(errorReveal.order == ["u1", "a1", "f-anchor"])
        #expect(errorReveal.settled.contains("f-anchor"))
        #expect(errorReveal.order.firstIndex(of: "u1")! < errorReveal.order.firstIndex(of: "f-anchor")!)

        // Legacy hub without causal fields fabricates no anchors: cards keep the wall-clock fallback order.
        let legacyTimeline = U7.LiveTimeline(conversation: "conv-legacy")
        let legacyCard = card("legacy-1", causalSeq: nil, epoch: nil, turnID: nil, after: nil, ns: 500_000_000)
        let legacy = legacyTimeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [legacyCard], transcriptItems: [u1], settled: false
        ))
        #expect(!legacy.causalActive)
        #expect(legacy.order == ["legacy-1", "u1"])
        #expect(legacy.held.isEmpty)
    }

    // MARK: - Clear floor mapping

    @Test func liveClearFloorUsesInclusiveWireMappingAndClearsRewindState() {
        let timeline = U7.LiveTimeline(conversation: "conv-floor")
        let items = [
            item("u1", .user, turn: 1, causalSeq: 1, ns: 1_000_000_000),
            item("u2", .user, turn: 2, causalSeq: 2, ns: 2_000_000_000),
            item("u3", .user, turn: 3, causalSeq: 3, ns: 3_000_000_000),
        ]
        let cards = [
            card("c1", causalSeq: 1, epoch: 1, turnID: "u1", after: "u1", ns: 1_100),
            card("c2", causalSeq: 2, epoch: 2, turnID: "u2", after: "u2", ns: 2_100),
            card("c-anchor-clip", causalSeq: 99, epoch: 2, turnID: "u2", after: "u2", ns: 2_200),
            card("c-odd", causalSeq: 1, epoch: 2, turnID: "u3", after: "u3", ns: 3_100),
        ]
        #expect(timeline.inclusiveClearFloor == 0)
        timeline.recordClearFloorSeq(1)
        #expect(timeline.wireClearFloorSeq == 1)
        #expect(timeline.inclusiveClearFloor == 2)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        let first = timeline.project(U7.LiveProjectInput(
            entries: entries(items), cards: cards, transcriptItems: items, settled: true
        ))
        #expect(first.causalActive)
        #expect(first.order == ["u2", "c2", "c-anchor-clip", "u3", "c-odd"])
        #expect(!first.order.contains("u1"))
        #expect(!first.order.contains("c1"), "pre-clear epoch rows stay behind the feed clear fence")
        #expect(first.order.contains("c-anchor-clip"))
        #expect(first.order.contains("c-odd"), "own low feed causal_seq never overrides a visible anchor")

        // A stale lower clear_floor_seq never retreats the floor.
        timeline.recordClearFloorSeq(0)
        #expect(timeline.inclusiveClearFloor == 2)

        // Advancing the wire floor clears the superseded rewind/deferred/settled fallback state (inclusive + 1).
        timeline.recordClearFloorSeq(2)
        #expect(timeline.inclusiveClearFloor == 3)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 3, clearBeforeSeq: 99))
        let postSecond = card("c-odd2", causalSeq: 100, epoch: 3, turnID: "u3", after: "u3", ns: 3_200)
        let second = timeline.project(U7.LiveProjectInput(
            entries: entries(items), cards: cards + [postSecond], transcriptItems: items, settled: true
        ))
        #expect(second.order == ["u3", "c-odd2"])
        #expect(!second.order.contains("c-odd"), "an advancing clear fence drops the prior generation")
        #expect(timeline.deferredCardIDs.isEmpty)
        #expect(timeline.rewindContext == nil)
        #expect(U7.clearFloorInclusive(2) == 3)
        #expect(U7.clearFloorInclusive(nil) == 0)
    }

    // MARK: - Branch rewind, pagination, scope switch and before-clear

    @Test func liveBranchRewindDefersThenPromotesAcrossPaginationScopeAndBeforeClear() {
        let timeline = U7.LiveTimeline(conversation: "conv-rewind")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let u4 = item("u4", .user, turn: 4, causalSeq: 4, turnID: "turn-4", ns: 4_000_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_000_000_000)
        let keepCard = card("c-keep", causalSeq: 44, turnID: "turn-1", after: "u1", ns: 1_100)
        let tailCard = card("c-tail", causalSeq: 1, turnID: "turn-4", after: "u4", ns: 4_100)
        let olderCard = card("c-older", causalSeq: 45, turnID: "turn-2", after: "u2", ns: 2_100)

        // Initial projection loads the tail cards and resolves the visible anchor only.
        let before = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, u4]), cards: [keepCard, tailCard], transcriptItems: [u1, u4], settled: true
        ))
        #expect(before.order == ["u1", "c-keep", "u4", "c-tail"])

        // Authoritative rewrite to turn 1 retracts u4: c-tail retires; c-older (anchor not loaded) defers.
        timeline.syncTranscript([u1, u4], earlierHistoryPending: true)
        timeline.syncFeed([keepCard, tailCard])
        timeline.applyBranchRewind(toTurn: 1, earlierHistoryPending: true)
        #expect(timeline.retiredCardIDs.contains("c-tail"))
        let after = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [keepCard, tailCard, olderCard], transcriptItems: [u1],
            settled: true, earlierHistoryPending: true
        ))
        #expect(after.order == ["u1", "c-keep"])
        #expect(after.deferred == ["c-older"])
        #expect(after.held.contains("c-older"))
        #expect(!after.order.contains("c-tail"))
        #expect(!after.order.contains("c-older"))

        // A stale feed page replay cannot resurrect the retired card.
        let stale = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [tailCard, keepCard, olderCard], transcriptItems: [u1],
            settled: true, earlierHistoryPending: true
        ))
        #expect(!stale.order.contains("c-tail"))
        #expect(!stale.held.contains("c-tail"))
        #expect(!stale.deferred.contains("c-tail"))

        // Prepending the older transcript page that holds u2 reconciles the window and promotes c-older.
        let prepended = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, u2]), cards: [keepCard, tailCard, olderCard],
            transcriptItems: [u1, u2], settled: true, earlierHistoryPending: false
        ))
        #expect(prepended.order == ["u1", "c-keep", "u2", "c-older"])
        #expect(prepended.resolved.contains("c-older"))
        #expect(prepended.deferred.isEmpty)
        #expect(!prepended.order.contains("c-tail"))

        // Conversation/scope switch reconciles deferred cards against the already-loaded snapshot.
        let scopeTimeline = U7.LiveTimeline(conversation: "conv-scope")
        scopeTimeline.syncTranscript([u1], earlierHistoryPending: true)
        scopeTimeline.syncFeed([keepCard, olderCard])
        scopeTimeline.applyBranchRewind(toTurn: 1, earlierHistoryPending: true)
        let deferredScope = scopeTimeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [keepCard, olderCard], transcriptItems: [u1],
            settled: true, earlierHistoryPending: true
        ))
        #expect(deferredScope.deferred == ["c-older"])
        let switched = scopeTimeline.project(U7.LiveProjectInput(
            entries: entries([u1, u2]), cards: [keepCard, olderCard], transcriptItems: [u1, u2],
            settled: true, earlierHistoryPending: false
        ))
        #expect(switched.order == ["u1", "c-keep", "u2", "c-older"])
        #expect(switched.deferred.isEmpty)

        // Before-clear view keeps the deferred buffer untouched while older items load, then reconciles on leave.
        let clearTimeline = U7.LiveTimeline(conversation: "conv-before-clear")
        clearTimeline.syncTranscript([u1], earlierHistoryPending: true)
        clearTimeline.syncFeed([keepCard, olderCard])
        clearTimeline.applyBranchRewind(toTurn: 1, earlierHistoryPending: true)
        let beforeClear = clearTimeline.project(U7.LiveProjectInput(
            entries: entries([u1, u2]), cards: [keepCard, olderCard], transcriptItems: [u1, u2],
            settled: true, beforeClear: true, earlierHistoryPending: true
        ))
        #expect(beforeClear.order.contains("c-older"), "pre-clear view renders older anchored cards transiently")
        #expect(clearTimeline.deferredCardIDs == ["c-older"], "before-clear loading does not promote deferred cards")
        let afterLeave = clearTimeline.project(U7.LiveProjectInput(
            entries: entries([u1, u2]), cards: [keepCard, olderCard], transcriptItems: [u1, u2],
            settled: true, beforeClear: false, earlierHistoryPending: false
        ))
        #expect(afterLeave.order == ["u1", "c-keep", "u2", "c-older"])
        #expect(afterLeave.deferred.isEmpty)
    }

    @Test func liveChainedRewindInvalidatesStaleSurvivingProof() {
        let timeline = U7.LiveTimeline(conversation: "conv-chained", anchorLimit: 3)
        let uS = item("u-s", .user, turn: 2, causalSeq: 2, turnID: "turn-s", ns: 2_000_000_000)
        let turnT = item("turn-t", .user, turn: 3, causalSeq: 3, turnID: "turn-t", ns: 3_000_000_000)
        let uTail = item("u-tail", .user, turn: 4, causalSeq: 4, turnID: "turn-tail", ns: 4_000_000_000)
        timeline.syncTranscript([uS, turnT, uTail], earlierHistoryPending: true)
        timeline.applyBranchRewind(toTurn: 3, earlierHistoryPending: true)
        #expect(timeline.rewindContext?.survivingTurnIDs.contains("turn-t") == true)

        // Queue three node-log items while disconnected; chained rewrite 2 retracts them and turn-t, overflowing.
        timeline.syncTranscript([uS, turnT], earlierHistoryPending: true)
        for index in 1...3 {
            let turn = Int64(4 + index)
            timeline.syncTranscript(
                timeline.transcriptItems + [item(
                    "u-z\(index)", .user, turn: turn, causalSeq: turn, turnID: "turn-z\(index)",
                    ns: turn * 1_000_000_000
                )],
                earlierHistoryPending: true
            )
        }
        // The live transcript snapshot after rewrite 1 holds turn-t; rewrite 2 retracts it and the queued items.
        let snapshot = timeline.transcriptItems
        timeline.applyBranchRewind(toTurn: 2, earlierHistoryPending: true)
        #expect(snapshot.count >= 2)
        let rewind = timeline.rewindContext
        #expect(rewind != nil)
        #expect(rewind?.survivingTurnIDs.contains("turn-t") != true)
        #expect(rewind?.removedTurnIDsTruncated == true || rewind?.removedItemIDsTruncated == true)
        #expect((rewind?.removedTurnIDs.count ?? 0) <= 3)
        #expect((rewind?.survivingTurnIDs.count ?? 0) <= 3)

        let staleCard = card("c-stale-turn", causalSeq: 1, turnID: "turn-t", after: nil, ns: 900)
        let unknownCard = card("c-unknown", causalSeq: 2, turnID: "turn-unknown", after: nil, ns: 950)
        let olderCard = card("c-older", causalSeq: 3, turnID: "turn-older-alive", after: nil, ns: 1_500)
        let survivorCard = card("c-survivor", causalSeq: 4, turnID: "turn-s", after: nil, ns: 2_100)
        let pending = timeline.project(U7.LiveProjectInput(
            entries: entries([uS]), cards: [staleCard, unknownCard, olderCard, survivorCard],
            transcriptItems: timeline.rewindContext?.visibleItemIDs.compactMap { id in
                timeline.transcriptItems.first { $0.id == id }
            } ?? [uS],
            settled: true, earlierHistoryPending: true
        ))
        #expect(pending.deferred.contains("c-stale-turn"))
        #expect(pending.deferred.contains("c-unknown"))
        #expect(!pending.order.contains("c-stale-turn"))
        #expect(pending.order.contains("c-survivor"), "a genuinely surviving turn-only card keeps immediately")

        // Older page proves turn-older-alive; stale and unknown cards retire once history is complete.
        let uOld = item("u-old", .user, turn: 1, causalSeq: 1, turnID: "turn-older-alive", ns: 1_000_000_000)
        let complete = timeline.project(U7.LiveProjectInput(
            entries: entries([uOld, uS]), cards: [staleCard, unknownCard, olderCard, survivorCard],
            transcriptItems: [uOld, uS], settled: true, earlierHistoryPending: false
        ))
        #expect(complete.deferred.isEmpty)
        #expect(!complete.order.contains("c-stale-turn"))
        #expect(!complete.order.contains("c-unknown"))
        #expect(complete.order.contains("c-older"))
        #expect(complete.order.contains("c-survivor"))
        // A later stale page replay cannot resurrect them.
        let replay = timeline.project(U7.LiveProjectInput(
            entries: entries([uOld, uS]), cards: [staleCard, unknownCard, olderCard, survivorCard],
            transcriptItems: [uOld, uS], settled: true, earlierHistoryPending: false
        ))
        #expect(!replay.order.contains("c-stale-turn"))
        #expect(!replay.deferred.contains("c-stale-turn"))
    }

    // MARK: - Out-of-order convergence property

    @Test func liveTimelineConvergesUnderOutOfOrderChunks() {
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, ns: 1_000_000_000)
        let a1 = item("a1", .assistant, turn: 1, causalSeq: 1, ns: 1_100_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, ns: 2_000_000_000)
        let a2 = item("a2", .assistant, turn: 2, causalSeq: 2, ns: 2_100_000_000)
        let u3 = item("u3", .user, turn: 3, causalSeq: 3, ns: 3_000_000_000)
        let a3 = item("a3", .assistant, turn: 3, causalSeq: 3, ns: 3_100_000_000)
        let cards = [
            card("c1", causalSeq: 44, turnID: "u1", after: "u1", ns: 1_200_000_000),
            card("c2", causalSeq: 45, turnID: "a2", after: "a2", ns: 2_200_000_000),
            card("c3", causalSeq: 46, turnID: "u3", after: "u3", ns: 3_200_000_000),
            card("c4", causalSeq: 47, turnID: nil, after: nil, ns: 4_000_000_000),
        ]
        let canonical = U7.LiveTimeline(conversation: "conv-canonical")
        let canonicalResult = canonical.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2, a2, u3, a3]), cards: cards,
            transcriptItems: [u1, a1, u2, a2, u3, a3], settled: true, earlierHistoryPending: false
        ))
        #expect(canonicalResult.order == ["u1", "a1", "c1", "u2", "a2", "c2", "u3", "a3", "c3", "c4"])

        let chunks: [[U7.Item]] = [
            [u3, a3],
            [u1, a1],
            [u2, a2],
        ]
        for permutation in [[0, 1, 2], [2, 0, 1], [1, 2, 0], [2, 1, 0]] {
            let timeline = U7.LiveTimeline(conversation: "conv-shuffled")
            var loaded: [U7.Item] = []
            for chunkIndex in permutation {
                loaded = chunks[chunkIndex] + loaded
                let result = timeline.project(U7.LiveProjectInput(
                    entries: entries(loaded), cards: cards, transcriptItems: loaded,
                    settled: true, hasMore: true, earlierHistoryPending: true
                ))
                for id in result.order where id.hasPrefix("c") {
                    guard let c = cards.first(where: { $0.id == id }), let anchor = c.afterItemID else { continue }
                    #expect(result.order.contains(anchor), "card \(id) rendered before its anchor \(anchor)")
                }
                #expect(Set(result.held).isDisjoint(with: Set(result.order)))
            }
            let final = timeline.project(U7.LiveProjectInput(
                entries: entries(loaded), cards: cards, transcriptItems: loaded,
                settled: true, earlierHistoryPending: false
            ))
            #expect(final.order == canonicalResult.order, "permutation \(permutation) diverged")
            #expect(final.held.isEmpty)
        }
    }

    @Test func liveFeedClearFenceDropsReplayedPreClearCardsInDefaultReads() {
        let timeline = U7.LiveTimeline(conversation: "conv-fence")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let u2 = item("u2", .user, turn: 101, causalSeq: 101, turnID: "turn-2", ns: 5_000_000_000)
        let preUnanchored = card("pre-unanchored", causalSeq: 11, epoch: 1, turnID: nil, after: nil, ns: 9_000_000_000)
        let preAnchored = card("pre-anchored", causalSeq: 12, epoch: 1, turnID: "turn-1", after: "u1", ns: 9_000_000_000)
        let before = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [preUnanchored, preAnchored], transcriptItems: [u1], settled: false
        ))
        #expect(before.order == ["u1", "pre-anchored"])
        #expect(before.held == ["pre-unanchored"])
        timeline.recordClearBoundary(clearFloorSeq: 100, clearFloorAtNs: 4_000_000_000)
        #expect(timeline.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 12))
        let postCard = card("post-card", causalSeq: 13, epoch: 2, turnID: "turn-2", after: "u2", ns: 6_000_000_000)
        let staleEpoch = card("stale-epoch", causalSeq: 14, epoch: 1, turnID: nil, after: nil, ns: 9_900_000_000)
        let staleSeq = card("stale-seq", causalSeq: 12, epoch: 2, turnID: "turn-2", after: "old-anchor", ns: 9_900_000_000)
        let defaultRead = timeline.project(U7.LiveProjectInput(
            entries: entries([u2]), cards: [postCard, staleEpoch, staleSeq, preUnanchored, preAnchored],
            transcriptItems: [u2], settled: true, hasMore: false
        ))
        #expect(defaultRead.order == ["u2", "post-card"])
        #expect(!defaultRead.order.contains("stale-epoch"))
        #expect(!defaultRead.order.contains("stale-seq"))
        #expect(!defaultRead.order.contains("pre-unanchored"))
        #expect(!defaultRead.order.contains("pre-anchored"))
        #expect(defaultRead.held.isEmpty)
        #expect(defaultRead.settled.isEmpty)
        let legacy = U7.FeedCard(id: "legacy", kind: "notice", atNs: 500, atMs: 0)
        #expect(U7.cardSurvivesClearFence(legacy, timeline.feedClearFence))

        // The pre-clear history view keeps the earlier cards visible without the default fence.
        let historyRead = timeline.project(U7.LiveProjectInput(
            entries: entries([u1]), cards: [preUnanchored, preAnchored], transcriptItems: [u1],
            settled: true, beforeClear: true, earlierHistoryPending: false
        ))
        #expect(historyRead.order.contains("pre-anchored"))
        #expect(historyRead.order.contains("pre-unanchored"))
        #expect(historyRead.settled.contains("pre-unanchored"))

        // An empty-store clear aligns its provisional fence upward once to the first post-clear generation.
        let fresh = U7.LiveTimeline(conversation: "conv-fence-align")
        fresh.recordClearFloorSeq(101)
        #expect(fresh.feedClearFence == U7.FeedClearFence(clearEpoch: 2, clearBeforeSeq: 0))
        let u3 = item("u3", .user, turn: 102, causalSeq: 102, turnID: "turn-3", ns: 6_000_000_000)
        let epoch3 = card("epoch3", causalSeq: 16, epoch: 3, turnID: nil, after: nil, ns: 6_100_000_000)
        let alignedFirst = fresh.project(U7.LiveProjectInput(
            entries: entries([u3]), cards: [epoch3], transcriptItems: [u3], settled: true
        ))
        #expect(fresh.feedClearFence == U7.FeedClearFence(clearEpoch: 3, clearBeforeSeq: 0))
        #expect(alignedFirst.order == ["u3", "epoch3"])
        let staleEpoch2 = card("stale-epoch2", causalSeq: 10, epoch: 2, turnID: nil, after: nil, ns: 6_200_000_000)
        let aligned = fresh.project(U7.LiveProjectInput(
            entries: entries([u3]), cards: [epoch3, staleEpoch2], transcriptItems: [u3], settled: true
        ))
        #expect(fresh.feedClearFence == U7.FeedClearFence(clearEpoch: 3, clearBeforeSeq: 0))
        #expect(aligned.order == ["u3", "epoch3"])
        #expect(!aligned.order.contains("stale-epoch2"))
    }

    @Test func liveRemoteTailRewriteRetiresRemovedAnchorsAndKeepsSurvivingTurn() {
        let timeline = U7.LiveTimeline(conversation: "conv-remote-rewind")
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let a1 = item("a1", .assistant, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_100_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_000_000_000)
        let a2 = item("a2", .assistant, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_100_000_000)
        let u3 = item("u3", .user, turn: 3, causalSeq: 3, turnID: "turn-3", ns: 3_000_000_000)
        let c1 = card("c1", causalSeq: 41, epoch: 1, turnID: "turn-1", after: "u1", ns: 1_200_000_000)
        let c2 = card("c2", causalSeq: 42, epoch: 1, turnID: "turn-2", after: "u2", ns: 2_200_000_000)
        let c2a = card("c2a", causalSeq: 43, epoch: 1, turnID: "turn-2", after: "a2", ns: 2_300_000_000)
        let c3 = card("c3", causalSeq: 44, epoch: 1, turnID: "turn-3", after: "u3", ns: 3_200_000_000)
        let initial = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2, a2, u3]), cards: [c1, c2, c2a, c3],
            transcriptItems: [u1, a1, u2, a2, u3], settled: true
        ))
        #expect(initial.order == ["u1", "a1", "c1", "u2", "a2", "c2", "c2a", "u3", "c3"])
        #expect(timeline.rewindContext == nil)
        // Another client rewinds the loaded tail including a same-turn assistant item while user u2 survives.
        let detected = timeline.syncTranscript([u1, a1, u2], earlierHistoryPending: false)
        #expect(detected)
        #expect(timeline.rewindContext != nil)
        #expect(timeline.retiredCardIDs.contains("c2a"))
        #expect(timeline.retiredCardIDs.contains("c3"))
        #expect(!timeline.retiredCardIDs.contains("c2"))
        let after = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2]), cards: [c1, c2, c2a, c3],
            transcriptItems: [u1, a1, u2], settled: true
        ))
        #expect(after.order == ["u1", "a1", "c1", "u2", "c2"])
        #expect(after.held.isEmpty)
        #expect(after.deferred.isEmpty)
        // A stale replay cannot bring the retired cards back.
        let replay = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2]), cards: [c1, c2, c2a, c3],
            transcriptItems: [u1, a1, u2], settled: true
        ))
        #expect(!replay.order.contains("c2a"))
        #expect(!replay.order.contains("c3"))
    }

    @Test func liveTranscriptSyncDistinguishesPaginationClearAndBeforeClearFromRemoteRewind() {
        let timeline = U7.LiveTimeline(conversation: "conv-remote-distinguish")
        let old = item("old", .user, turn: 1, causalSeq: 1, turnID: "turn-old", ns: 1_000_000_000)
        let live = item("live", .user, turn: 2, causalSeq: 2, turnID: "turn-live", ns: 2_000_000_000)
        #expect(!timeline.syncTranscript([live], earlierHistoryPending: true))
        #expect(timeline.rewindContext == nil)
        // Normal older-page pagination adds a leading item and never records a branch rewrite.
        #expect(!timeline.syncTranscript([old, live], earlierHistoryPending: false))
        #expect(timeline.rewindContext == nil)
        // A leading-slice trim removes only the oldest loaded item, not a tail.
        #expect(!timeline.syncTranscript([live], earlierHistoryPending: false))
        #expect(timeline.rewindContext == nil)
        // Before-clear toggles do not record a branch rewrite.
        #expect(!timeline.syncTranscript([old, live], beforeClear: true, earlierHistoryPending: false))
        #expect(timeline.rewindContext == nil)
        #expect(!timeline.syncTranscript([live], beforeClear: false, earlierHistoryPending: false))
        #expect(timeline.rewindContext == nil)

        let clearTimeline = U7.LiveTimeline(conversation: "conv-clear-distinguish")
        let oldUser = item("old-user", .user, turn: 1, causalSeq: 1, turnID: "turn-old", ns: 1_000_000_000)
        let oldCard = card("old-card", causalSeq: 2, epoch: 1, turnID: "turn-old", after: "old-user", ns: 1_100_000_000)
        _ = clearTimeline.project(U7.LiveProjectInput(
            entries: entries([oldUser]), cards: [oldCard], transcriptItems: [oldUser], settled: true
        ))
        clearTimeline.recordClearBoundary(clearFloorSeq: 10, clearFloorAtNs: 1_500_000_000)
        let newUser = item("new-user", .user, turn: 11, causalSeq: 11, turnID: "turn-new", ns: 2_000_000_000)
        #expect(!clearTimeline.syncTranscript([newUser], earlierHistoryPending: false))
        #expect(clearTimeline.rewindContext == nil)
        #expect(clearTimeline.retiredCardIDs.isEmpty)
        let clearedRead = clearTimeline.project(U7.LiveProjectInput(
            entries: entries([newUser]), cards: [oldCard], transcriptItems: [newUser], settled: true
        ))
        #expect(clearedRead.order == ["new-user"])

        // A frozen leading-slice projection never records a remote rewrite while the real live tail is withheld.
        let frozenProjectionTimeline = U7.LiveTimeline(conversation: "conv-frozen-slice")
        let f1 = item("f1", .user, turn: 1, causalSeq: 1, ns: 1_000_000_000)
        let f2 = item("f2", .assistant, turn: 1, causalSeq: 1, ns: 1_100_000_000)
        _ = frozenProjectionTimeline.syncTranscript([f1])
        #expect(!frozenProjectionTimeline.syncTranscript([f1, f2], earlierHistoryPending: false, allowsRemoteRewind: false))
        #expect(frozenProjectionTimeline.rewindContext == nil)
    }

    @Test func rewindEvidenceKeepsSurvivingUserTurnForSameTurnAssistantAndToolItems() {
        let u1 = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let a1 = item("a1", .assistant, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_100_000_000)
        let u2 = item("u2", .user, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_000_000_000)
        let tool2 = item("tool2", .assistant, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_050_000_000)
        let a2 = item("a2", .assistant, turn: 2, causalSeq: 2, turnID: "turn-2", ns: 2_100_000_000)
        let u3 = item("u3", .user, turn: 3, causalSeq: 3, turnID: "turn-3", ns: 3_000_000_000)
        let evidence = U7.rewindEvidence(previous: [u1, a1, u2, tool2, a2, u3], current: [u1, a1, u2])
        #expect(evidence.toTurn == 2)
        #expect(evidence.removedItemIDs == ["tool2", "a2", "u3"])
        #expect(!evidence.removedTurnIDs.contains("turn-2"))
        #expect(evidence.removedTurnIDs.contains("turn-3"))
        #expect(evidence.visibleItemIDs == ["u1", "a1", "u2"])
        #expect(evidence.survivingTurnIDs.contains("turn-2"))
        #expect(evidence.anchorCausalSeqs["u2"] == 2)

        let timeline = U7.LiveTimeline(conversation: "conv-local-evidence")
        let keepUser = card("keep-user", causalSeq: 41, epoch: 1, turnID: "turn-2", after: "u2", ns: 2_200_000_000)
        let retireTool = card("retire-tool", causalSeq: 42, epoch: 1, turnID: "turn-2", after: "tool2", ns: 2_250_000_000)
        let retireLater = card("retire-later", causalSeq: 43, epoch: 1, turnID: "turn-3", after: "u3", ns: 3_200_000_000)
        _ = timeline.syncTranscript([u1, a1, u2, tool2, a2, u3], earlierHistoryPending: false, allowsRemoteRewind: false)
        _ = timeline.syncFeed([keepUser, retireTool, retireLater])
        _ = timeline.applyBranchRewind(toTurn: evidence.toTurn, earlierHistoryPending: false, evidence: evidence)
        #expect(timeline.retiredCardIDs.contains("retire-tool"))
        #expect(timeline.retiredCardIDs.contains("retire-later"))
        #expect(!timeline.retiredCardIDs.contains("keep-user"))
        let after = timeline.project(U7.LiveProjectInput(
            entries: entries([u1, a1, u2]), cards: [keepUser, retireTool, retireLater],
            transcriptItems: [u1, a1, u2], settled: true
        ))
        #expect(after.order.contains("keep-user"))
        #expect(!after.order.contains("retire-tool"))
        #expect(!after.order.contains("retire-later"))
    }

    @Test func rewindEvidenceWithoutOverlapKeepsSurvivingOlderSnapshot() {
        let earlier = item("u1", .user, turn: 1, causalSeq: 1, turnID: "turn-1", ns: 1_000_000_000)
        let later = item("u3", .user, turn: 3, causalSeq: 3, turnID: "turn-3", ns: 3_000_000_000)
        let evidence = U7.rewindEvidence(previous: [later], current: [earlier])
        #expect(evidence.toTurn == 0)
        #expect(evidence.removedItemIDs == ["u3"])
        #expect(evidence.visibleItemIDs == ["u1"])
        let timeline = U7.LiveTimeline(conversation: "conv-no-overlap")
        let keep = card("keep-older", causalSeq: 51, epoch: 1, turnID: "turn-1", after: "u1", ns: 1_100_000_000)
        _ = timeline.syncTranscript([earlier], earlierHistoryPending: false, allowsRemoteRewind: false)
        _ = timeline.syncFeed([keep])
        _ = timeline.applyBranchRewind(toTurn: evidence.toTurn, earlierHistoryPending: false, evidence: evidence)
        #expect(timeline.transcriptItems.map(\.id) == ["u1"])
        #expect(!timeline.retiredCardIDs.contains("keep-older"))
        let after = timeline.project(U7.LiveProjectInput(
            entries: entries([earlier]), cards: [keep], transcriptItems: [earlier], settled: true
        ))
        #expect(after.order == ["u1", "keep-older"])
    }
}
