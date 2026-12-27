import Foundation

/// Live Apple chat timeline state built on the deterministic `U7.State` convergence model: per-conversation clear
/// floor, transcript snapshot reconciliation, bounded branch-rewind context with a deferred buffer, persisted settled
/// fallback state, anchor resolution and one causal ordering key for the rendered chat lines and feed cards.
public nonisolated extension U7 {
    struct LiveProjectInput: Sendable {
        /// Rendered chat lines mapped to their effective causal sequence and covered transcript item ids.
        public var entries: [ProjectedEntry]
        /// Every feed card of the conversation (causal and legacy).
        public var cards: [FeedCard]
        public var transcriptItems: [Item]
        public var settled: Bool
        public var error: Bool
        public var hasMore: Bool
        /// Inclusive transcript-space effective causal sequence clear floor (wire clear_floor_seq + 1).
        public var clearFloorOverride: Int64?
        public var beforeClear: Bool
        public var earlierHistoryPending: Bool?

        public init(
            entries: [ProjectedEntry] = [], cards: [FeedCard] = [], transcriptItems: [Item] = [],
            settled: Bool = false, error: Bool = false,
            hasMore: Bool = false, clearFloorOverride: Int64? = nil, beforeClear: Bool = false,
            earlierHistoryPending: Bool? = nil
        ) {
            self.entries = entries
            self.cards = cards
            self.transcriptItems = transcriptItems
            self.settled = settled
            self.error = error
            self.hasMore = hasMore
            self.clearFloorOverride = clearFloorOverride
            self.beforeClear = beforeClear
            self.earlierHistoryPending = earlierHistoryPending
        }
    }

    struct LiveProjection: Sendable {
        public var causalActive: Bool
        public var order: [String]
        /// Active causal cards held (anchor missing) plus deferred branch-rewind cards; never rendered inline.
        public var held: [String]
        public var deferred: [String]
        public var resolved: Set<String>
        public var settled: Set<String>
        public var clipped: [String]
        public var effectiveCausalSeq: [String: Int64]
    }

    final class LiveTimeline {
        public let conversation: String
        public let anchorLimit: Int
        private var state: U7.State
        private(set) public var settledFallbackIDs: Set<String> = []
        private(set) public var wireClearFloorSeq: Int64?
        private var observedCausalEpoch: Int64 = 0
        private(set) public var version: Int = 0
        private var explicitCausalHint: Bool?
        private var lastProjectionSignature: (resolved: Set<String>, settled: Set<String>, held: [String])?

        public init(
            conversation: String, anchorLimit: Int = U7.defaultAnchorWindowLimit, causalFieldsHint: Bool? = nil
        ) {
            self.conversation = conversation
            self.anchorLimit = anchorLimit > 0 ? anchorLimit : U7.defaultAnchorWindowLimit
            self.explicitCausalHint = causalFieldsHint
            self.state = U7.State(
                hub: U7.HubInfo(causalFields: causalFieldsHint ?? false), anchorWindowLimit: anchorLimit
            )
        }

        public var hubCausal: Bool { state.hubCausal }
        public var inclusiveClearFloor: Int64 { state.clearFloor }
        public var rewindContext: U7.RewindContext? { state.rewind }
        public var deferredCardIDs: [String] { state.deferredIDs() }
        public var retiredCardIDs: Set<String> { state.rewind?.retiredCardIDs ?? [] }
        public var transcriptItems: [Item] { state.transcript.values }

        private func bumpVersion() {
            version &+= 1
        }

        // MARK: Clear floor

        private func syncClearFloorInclusive(_ inclusive: Int64) {
            guard inclusive > state.clearFloor else { return }
            state.advanceClearFloor(inclusive)
            if !settledFallbackIDs.isEmpty { settledFallbackIDs.removeAll() }
            bumpVersion()
        }

        /// Record the wire exclusive `clear_floor_seq` (nil: no active clear floor). Advancing clears the superseded
        /// rewind context, deferred buffer and settled fallback state, mirroring the contract's clear_floor event.
        public func recordClearFloorSeq(_ wireSeq: Int64?) {
            guard let wire = wireSeq, wire >= 0 else { return }
            if let current = wireClearFloorSeq, wire <= current { return }
            wireClearFloorSeq = wire
            syncClearFloorInclusive(U7.clearFloorInclusive(wire))
            bumpVersion()
        }

        // MARK: Feed synchronization

        private func noteObservedEpoch(_ card: FeedCard) {
            if let epoch = U7.positive(card.causalEpoch), epoch > observedCausalEpoch {
                observedCausalEpoch = epoch
            }
        }

        /// Sync the conversation's current feed cards (full list). Returns whether causal ordering is active.
        @discardableResult
        public func syncFeed(_ cards: [FeedCard]) -> Bool {
            let causalCards = cards.filter(\.hasCausalFields)
            for card in causalCards { noteObservedEpoch(card) }
            let causalActive = explicitCausalHint ?? (!causalCards.isEmpty || state.rewind != nil)
            state.hubCausal = causalActive
            guard causalActive else { return false }
            let inputIDs = Set(causalCards.map(\.id))
            let before = state.received.keys.count + state.deferred.keys.count + state.hubLog.keys.count
            state.received.keep { id, _ in inputIDs.contains(id) }
            state.deferred.keep { id, _ in inputIDs.contains(id) }
            state.hubLog.keep { id, _ in inputIDs.contains(id) }
            state.resolved.formIntersection(inputIDs)
            state.settled.formIntersection(inputIDs)
            if state.received.keys.count + state.deferred.keys.count + state.hubLog.keys.count != before {
                bumpVersion()
            }
            for card in causalCards {
                if let existing = state.received[card.id] {
                    if existing != card {
                        state.received[card.id] = card
                        state.hubLog[card.id] = card
                        bumpVersion()
                    }
                    continue
                }
                if let existing = state.deferred[card.id], existing == card {
                    continue
                }
                let hadDeferred = state.deferred.contains(card.id)
                state.deliverFeedCard(card)
                if state.received.contains(card.id) || state.deferred.contains(card.id) {
                    state.hubLog[card.id] = card
                } else {
                    state.hubLog[card.id] = nil
                }
                if state.deferred.contains(card.id) {
                    state.deferred[card.id] = card
                }
                if !hadDeferred || state.deferred[card.id] != card {
                    bumpVersion()
                }
            }
            return true
        }

        // MARK: Transcript synchronization and branch rewind

        /// Sync the currently loaded transcript snapshot. While a rewind context is active and before-clear is false
        /// this extends the bounded anchor window and reconciles deferred cards against the snapshot.
        public func syncTranscript(
            _ items: [Item], beforeClear: Bool = false, earlierHistoryPending: Bool? = nil
        ) {
            let filtered = items.filter { U7.itemCausalSeq($0) >= state.clearFloor }
            let current = Dictionary(state.transcript.values.map { ($0.id, $0) }, uniquingKeysWith: { _, newer in newer })
            let incoming = Dictionary(filtered.map { ($0.id, $0) }, uniquingKeysWith: { _, newer in newer })
            let changed = current != incoming
            let pendingChanged = state.rewind != nil && earlierHistoryPending != nil
                && earlierHistoryPending != state.rewind?.earlierHistoryPending
            if changed || state.beforeClear != beforeClear || pendingChanged {
                state.scopeSwitch(
                    reason: "remount", items: items, beforeClear: beforeClear,
                    earlierHistoryPending: earlierHistoryPending
                )
                bumpVersion()
            }
        }

        /// Apply an authoritative branch rewind to the current loaded transcript and feed. Classifies every known card
        /// with the three-state keep/defer/retire verdict without cross-coordinate comparison.
        @discardableResult
        public func applyBranchRewind(
            toTurn: Int64, replacementItems: [Item] = [], replacementCards: [FeedCard] = [],
            earlierHistoryPending: Bool = false
        ) -> U7.RewindContext? {
            state.hubCausal = true
            var nodeLog = U7.OrderedMap<String, Item>()
            for item in state.transcript.values { nodeLog[item.id] = item }
            state.nodeLog = nodeLog
            let rewriteEpoch: Int64? = observedCausalEpoch > 0 ? observedCausalEpoch : state.rewind?.rewriteEpoch
            state.applyBranchRewind(
                toTurn: toTurn,
                replacement: U7.Replacement(items: replacementItems, cards: replacementCards),
                earlierHistoryPending: earlierHistoryPending,
                rewriteEpoch: rewriteEpoch
            )
            for card in replacementCards { noteObservedEpoch(card) }
            let replacementIDs = Set(replacementCards.map(\.id))
            if let rewind = state.rewind {
                settledFallbackIDs.subtract(replacementIDs)
                settledFallbackIDs.subtract(rewind.retiredCardIDs)
                let liveIDs = Set(state.received.keys).union(state.deferred.keys)
                settledFallbackIDs.formIntersection(liveIDs)
            }
            bumpVersion()
            return state.rewind
        }

        // MARK: Projection

        private struct ResolutionResult {
            var activeCards: [FeedCard]
            var resolved: Set<String>
            var settled: Set<String>
        }

        private func resolveCards(
            allCausalCards: [FeedCard], entries: [ProjectedEntry], clearFloor: Int64,
            priorSettled: Set<String>, replacementIDs: Set<String>, settledFlag: Bool, errorFlag: Bool,
            hasMore: Bool
        ) -> ResolutionResult {
            let visibleEntries = entries.filter { $0.effectiveCausalSeq >= clearFloor }
            let allAnchorIndex = U7.buildAnchorIndex(entries)
            let anchorIndex = U7.buildAnchorIndex(visibleEntries)
            let activeCards = allCausalCards.filter { card in
                guard let anchorID = U7.nonEmpty(card.afterItemID), let target = allAnchorIndex[anchorID] else {
                    return true
                }
                return clearFloor <= 0 || target.causalSeq >= clearFloor
            }
            let settleEnabled = settledFlag || errorFlag
            let settleMissingAnchor = errorFlag || (settledFlag && !hasMore)
            var resolved = Set<String>()
            var settled = Set<String>()
            for card in activeCards {
                let anchorID = U7.nonEmpty(card.afterItemID)
                let persisted = priorSettled.contains(card.id) && !replacementIDs.contains(card.id)
                if let anchorID {
                    if anchorIndex[anchorID] != nil {
                        resolved.insert(card.id)
                        continue
                    }
                    if persisted {
                        settled.insert(card.id)
                    } else if allAnchorIndex[anchorID] == nil && settleMissingAnchor {
                        settled.insert(card.id)
                    }
                } else if persisted || settleEnabled {
                    settled.insert(card.id)
                }
            }
            return ResolutionResult(activeCards: activeCards, resolved: resolved, settled: settled)
        }

        private func persistSettledFallback(
            allCausalCards: [FeedCard], activeCardIDs: Set<String>, resolved: Set<String>,
            settled: Set<String>, replacementIDs: Set<String>, retiredIDs: Set<String>, rewindActive: Bool
        ) {
            let presentCards = Set(allCausalCards.map(\.id))
            var nextSettled = rewindActive ? settledFallbackIDs.filter { presentCards.contains($0) } : settledFallbackIDs
            nextSettled.subtract(replacementIDs)
            nextSettled.subtract(retiredIDs)
            for card in allCausalCards where !activeCardIDs.contains(card.id) || resolved.contains(card.id) {
                nextSettled.remove(card.id)
            }
            nextSettled.formUnion(settled)
            if nextSettled != settledFallbackIDs {
                settledFallbackIDs = nextSettled
                bumpVersion()
            }
        }

        private func recordProjection(resolved: Set<String>, settled: Set<String>, held: [String]) {
            if let last = lastProjectionSignature, last.resolved == resolved, last.settled == settled,
               last.held == held {
                return
            }
            lastProjectionSignature = (resolved, settled, held)
            bumpVersion()
        }

        /// Project the rendered chat lines and feed cards under the single U7 ordering key. When causal fields are
        /// absent (legacy hub) `causalActive` is false and no anchor is fabricated.
        public func project(_ input: LiveProjectInput) -> U7.LiveProjection {
            syncTranscript(
                input.transcriptItems, beforeClear: input.beforeClear,
                earlierHistoryPending: input.earlierHistoryPending ?? input.hasMore
            )
            let causalCards = input.cards.filter(\.hasCausalFields)
            let causalActive: Bool
            if input.beforeClear {
                causalActive = explicitCausalHint ?? (state.hubCausal || !causalCards.isEmpty || state.rewind != nil)
            } else {
                causalActive = syncFeed(input.cards)
            }
            if !causalActive {
                let projection = U7.projectEntries(U7.ProjectInput(
                    hubCausal: false, transcript: input.entries, cards: input.cards,
                    clearFloor: input.clearFloorOverride ?? 0
                ))
                return U7.LiveProjection(
                    causalActive: false, order: projection.order, held: [], deferred: [],
                    resolved: [], settled: [], clipped: projection.clipped,
                    effectiveCausalSeq: projection.effectiveCausalSeq
                )
            }
            if input.beforeClear {
                // Pre-clear history view: project its items and anchored cards without clipping against the active
                // default clear floor or branch rewind, and without mutating the active transcript/resolution state.
                let resolvedResult = resolveCards(
                    allCausalCards: causalCards, entries: input.entries, clearFloor: 0,
                    priorSettled: settledFallbackIDs, replacementIDs: [], settledFlag: input.settled,
                    errorFlag: input.error, hasMore: input.hasMore
                )
                let activeIDs = Set(resolvedResult.activeCards.map(\.id))
                persistSettledFallback(
                    allCausalCards: causalCards, activeCardIDs: activeIDs,
                    resolved: resolvedResult.resolved, settled: resolvedResult.settled,
                    replacementIDs: [], retiredIDs: [], rewindActive: false
                )
                let projection = U7.projectEntries(U7.ProjectInput(
                    hubCausal: true, transcript: input.entries, cards: resolvedResult.activeCards,
                    clearFloor: 0,
                    resolved: resolvedResult.resolved, settled: resolvedResult.settled
                ))
                recordProjection(
                    resolved: resolvedResult.resolved, settled: resolvedResult.settled, held: projection.held
                )
                return U7.LiveProjection(
                    causalActive: true, order: projection.order, held: projection.held, deferred: [],
                    resolved: resolvedResult.resolved, settled: resolvedResult.settled,
                    clipped: projection.clipped, effectiveCausalSeq: projection.effectiveCausalSeq
                )
            }
            if let override = input.clearFloorOverride {
                syncClearFloorInclusive(override)
            }
            let floor = state.clearFloor
            let deferredIDs = Set(state.deferred.keys)
            let activeCausalCards = causalCards.filter {
                state.received.contains($0.id) && !deferredIDs.contains($0.id)
            }
            let replacementIDs = Set(state.rewind?.replacementCards.map(\.id) ?? [])
            let resolvedResult = resolveCards(
                allCausalCards: activeCausalCards, entries: input.entries, clearFloor: floor,
                priorSettled: settledFallbackIDs, replacementIDs: replacementIDs,
                settledFlag: input.settled, errorFlag: input.error, hasMore: input.hasMore
            )
            let activeIDs = Set(resolvedResult.activeCards.map(\.id))
            persistSettledFallback(
                allCausalCards: activeCausalCards, activeCardIDs: activeIDs,
                resolved: resolvedResult.resolved, settled: resolvedResult.settled,
                replacementIDs: replacementIDs, retiredIDs: state.rewind?.retiredCardIDs ?? [],
                rewindActive: state.rewind != nil
            )
            state.resolved = resolvedResult.resolved
            state.settled = resolvedResult.settled
            let projection = U7.projectEntries(U7.ProjectInput(
                hubCausal: true, transcript: input.entries, cards: resolvedResult.activeCards,
                clearFloor: floor,
                resolved: resolvedResult.resolved, settled: resolvedResult.settled
            ))
            var held = Set(projection.held)
            held.formUnion(deferredIDs.filter { id in causalCards.contains { $0.id == id } })
            let heldSorted = held.sorted()
            recordProjection(resolved: resolvedResult.resolved, settled: resolvedResult.settled, held: heldSorted)
            return U7.LiveProjection(
                causalActive: true, order: projection.order, held: heldSorted, deferred: deferredIDs.sorted(),
                resolved: resolvedResult.resolved, settled: resolvedResult.settled,
                clipped: projection.clipped, effectiveCausalSeq: projection.effectiveCausalSeq
            )
        }
    }
}
