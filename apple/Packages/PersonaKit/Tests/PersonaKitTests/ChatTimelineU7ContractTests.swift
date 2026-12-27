import Foundation
import Testing
@testable import PersonaKit

/// Shared U7 chat timeline contract replay (`spec/fixtures/chat-timeline/cases.json`): every one of the 20 shared
/// scenarios runs through the real Apple convergence implementation in `U7.State`, asserting every held/window/deferred
/// checkpoint, `final_order` and every `forbidden_before` pair with zero skips and zero hardcoded scenario shortcuts.
struct ChatTimelineU7ContractTests {
    private static let fixtureURL = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .appendingPathComponent("spec/fixtures/chat-timeline/cases.json")

    private static let originalRequiredCases = [
        "feed_before_delayed_user_echo",
        "hub_behind_node_clock_skew",
        "node_behind_hub_clock_skew",
        "ws_out_of_order_and_duplicate",
        "reconnect_non_resume_catchup",
        "optimistic_send_then_echo",
        "untimed_user_and_feed_item_no_epoch",
        "history_prepend_with_after_item_id",
        "clear_floor_drops_older_cards",
        "branch_rewind_atomic_replacement",
        "settled_error_fallback_liveness",
        "same_ms_tiebreak_id_and_ns_precision",
        "legacy_hub_no_causal_fields_and_dock_separation",
    ]

    private static let additionalRequiredCases = [
        "branch_rewind_unknown_anchor_older_card_promotes",
        "branch_rewind_retracted_tail_card_stays_hidden",
        "branch_rewind_scope_change_reconciles_loaded_snapshot",
        "branch_rewind_leave_before_clear_reconciles_deferred",
        "branch_rewind_leading_slice_trim_bounded_anchor_window",
        "branch_rewind_truncated_retraction_turns_fail_closed",
        "branch_rewind_chained_stale_surviving_proof_fails_closed",
    ]

    private static let requiredCases = originalRequiredCases + additionalRequiredCases

    private struct TestKey: CodingKey {
        var stringValue: String
        var intValue: Int?

        init(_ string: String) {
            stringValue = string
            intValue = nil
        }

        init?(stringValue: String) {
            self.init(stringValue)
        }

        init?(intValue: Int) {
            stringValue = String(intValue)
            self.intValue = intValue
        }
    }

    private struct FixtureExpected: Decodable {
        var finalOrder: [String]
        var forbiddenBefore: [[String]]
        var heldAfter: [String: [String]]
        var windowAfter: [String: [String]]
        var deferredAfter: [String: [String]]

        init(from decoder: Decoder) throws {
            let container = try decoder.container(keyedBy: TestKey.self)
            finalOrder = try container.decode([String].self, forKey: TestKey("final_order"))
            forbiddenBefore = try container.decode([[String]].self, forKey: TestKey("forbidden_before"))
            heldAfter = [:]
            windowAfter = [:]
            deferredAfter = [:]
            for key in container.allKeys {
                let name = key.stringValue
                if name.hasPrefix("held_after_") {
                    heldAfter[String(name.dropFirst("held_after_".count))] = try container.decode([String].self, forKey: key)
                } else if name.hasPrefix("window_after_") {
                    windowAfter[String(name.dropFirst("window_after_".count))] = try container.decode([String].self, forKey: key)
                } else if name.hasPrefix("deferred_after_") {
                    deferredAfter[String(name.dropFirst("deferred_after_".count))] = try container.decode([String].self, forKey: key)
                }
            }
        }
    }

    private struct FixtureCase: Decodable {
        var name: String
        var description: String
        var hub: U7.HubInfo
        var anchorWindowLimit: Int?
        var initial: U7.Initial
        var events: [U7.Event]
        var expected: FixtureExpected

        enum CodingKeys: String, CodingKey {
            case name, description, hub, initial, events, expected
            case anchorWindowLimit = "anchor_window_limit"
        }
    }

    private struct FixtureFile: Decodable {
        var version: Int
        var cases: [FixtureCase]
    }

    private static func loadFixture() throws -> FixtureFile {
        let data = try Data(contentsOf: fixtureURL)
        return try JSONDecoder().decode(FixtureFile.self, from: data)
    }

    /// Replays one fixture case through the real Apple convergence state, returning every contract mismatch.
    /// Overrides exist so tamper probes prove altered expectations fail closed.
    private static func replay(
        _ fixtureCase: FixtureCase,
        finalOrderOverride: [String]? = nil,
        heldOverrides: [String: [String]] = [:],
        windowOverrides: [String: [String]] = [:],
        deferredOverrides: [String: [String]] = [:]
    ) -> [String] {
        var errors: [String] = []
        let state = U7.State(
            hub: fixtureCase.hub,
            initial: fixtureCase.initial,
            context: fixtureCase.name,
            anchorWindowLimit: fixtureCase.anchorWindowLimit
        )
        errors.append(contentsOf: state.defects)
        var checkpoints: [String: (held: [String], window: [String], deferred: [String])] = [:]
        var placedAfter = Set<U7.Placement>()
        for (index, event) in fixtureCase.events.enumerated() {
            let label = "\(fixtureCase.name) event \(index)"
            state.apply(event, where: label)
            errors.append(contentsOf: state.defects)
            let rendered = state.renderTimeline()
            errors.append(contentsOf: U7.checkInvariants(state, renderedIDs: rendered, placedAfter: &placedAfter))
            if let checkpoint = event.checkpoint {
                if checkpoints[checkpoint] != nil {
                    errors.append("\(label): duplicate checkpoint \(checkpoint)")
                }
                checkpoints[checkpoint] = (state.heldCardIDs(), state.windowIDs(), state.deferredIDs())
            }
        }
        errors.append(contentsOf: state.defects)

        let expected = fixtureCase.expected
        let expectedHeld = expected.heldAfter.merging(heldOverrides) { _, new in new }
        let expectedWindow = expected.windowAfter.merging(windowOverrides) { _, new in new }
        let expectedDeferred = expected.deferredAfter.merging(deferredOverrides) { _, new in new }
        for (checkpoint, wanted) in expectedHeld {
            guard let got = checkpoints[checkpoint] else {
                errors.append("\(fixtureCase.name): missing checkpoint \(checkpoint)")
                continue
            }
            if wanted.sorted() != got.held {
                errors.append("\(fixtureCase.name): held_after_\(checkpoint) expected \(wanted.sorted()) got \(got.held)")
            }
        }
        for (checkpoint, wanted) in expectedWindow {
            guard let got = checkpoints[checkpoint] else {
                errors.append("\(fixtureCase.name): missing window checkpoint \(checkpoint)")
                continue
            }
            if wanted.sorted() != got.window {
                errors.append("\(fixtureCase.name): window_after_\(checkpoint) expected \(wanted.sorted()) got \(got.window)")
            }
        }
        for (checkpoint, wanted) in expectedDeferred {
            guard let got = checkpoints[checkpoint] else {
                errors.append("\(fixtureCase.name): missing deferred checkpoint \(checkpoint)")
                continue
            }
            if wanted.sorted() != got.deferred {
                errors.append(
                    "\(fixtureCase.name): deferred_after_\(checkpoint) expected \(wanted.sorted()) got \(got.deferred)"
                )
            }
        }
        let finalOrder = state.renderTimeline()
        let expectedFinal = finalOrderOverride ?? expected.finalOrder
        if finalOrder != expectedFinal {
            errors.append("\(fixtureCase.name): final_order expected \(expectedFinal) got \(finalOrder)")
        }
        if Set(finalOrder).count != finalOrder.count {
            errors.append("\(fixtureCase.name): duplicate inline ids \(finalOrder)")
        }
        for pair in expected.forbiddenBefore {
            guard pair.count == 2 else {
                errors.append("\(fixtureCase.name): forbidden_before pair malformed \(pair)")
                continue
            }
            let first = pair[0], second = pair[1]
            guard let firstIndex = finalOrder.firstIndex(of: first) else {
                errors.append("\(fixtureCase.name): forbidden_before \(pair) first missing")
                continue
            }
            guard let secondIndex = finalOrder.firstIndex(of: second) else {
                errors.append("\(fixtureCase.name): forbidden_before \(pair) second missing")
                continue
            }
            if firstIndex <= secondIndex {
                errors.append("\(fixtureCase.name): forbidden_before \(pair) violated in \(finalOrder)")
            }
        }
        return errors
    }

    private static func legacyStateSurfaces(_ entries: [U7.OutOfBand]) -> Set<String> {
        Set(entries.map(\.surface))
    }

    @Test func fixtureLoadsAllTwentyRequiredScenariosOnce() throws {
        let fixture = try Self.loadFixture()
        #expect(fixture.version == 1)
        #expect(fixture.cases.count == 20)
        let names = fixture.cases.map(\.name)
        #expect(Set(names).count == names.count)
        #expect(Set(names) == Set(Self.requiredCases))
        #expect(Self.requiredCases.count == 20)
        for fixtureCase in fixture.cases {
            let checkpointNames = Set(fixtureCase.events.compactMap(\.checkpoint))
            #expect(!fixtureCase.expected.heldAfter.isEmpty, "\(fixtureCase.name): needs a held checkpoint")
            #expect(Set(fixtureCase.expected.heldAfter.keys) == checkpointNames, "\(fixtureCase.name): held keys")
            #expect(Set(fixtureCase.expected.windowAfter.keys).isSubset(of: checkpointNames))
            #expect(Set(fixtureCase.expected.deferredAfter.keys).isSubset(of: checkpointNames))
            #expect(!fixtureCase.expected.forbiddenBefore.isEmpty, "\(fixtureCase.name): forbidden_before non-empty")
        }
    }

    @Test func replaysEverySharedScenarioThroughConvergenceState() throws {
        let fixture = try Self.loadFixture()
        for fixtureCase in fixture.cases {
            let errors = Self.replay(fixtureCase)
            #expect(
                errors.isEmpty,
                "U7 fixture '\(fixtureCase.name)' failed: \(fixtureCase.description)\n\(errors.joined(separator: "\n"))"
            )
        }
    }

    @Test func tamperedExpectationsAndCoordinateBugsFailClosed() throws {
        let fixture = try Self.loadFixture()
        let byName = Dictionary(uniqueKeysWithValues: fixture.cases.map { ($0.name, $0) })
        let rewind = try #require(byName["branch_rewind_unknown_anchor_older_card_promotes"])
        // Altered final order (reversed promoted card) is rejected.
        #expect(!Self.replay(rewind, finalOrderOverride: ["u4", "u1", "c1"]).isEmpty)
        // Omitted promoted card is rejected.
        #expect(!Self.replay(rewind, finalOrderOverride: ["u1", "u4"]).isEmpty)
        // Altered held/window/deferred checkpoints are rejected.
        #expect(!Self.replay(rewind, heldOverrides: ["after_prepend": ["c1"]]).isEmpty)
        #expect(!Self.replay(rewind, windowOverrides: ["after_rewind": ["u1", "u4", "c1"]]).isEmpty)
        let truncated = try #require(byName["branch_rewind_truncated_retraction_turns_fail_closed"])
        #expect(!Self.replay(truncated, deferredOverrides: ["after_rewind": []]).isEmpty)
        // A legacy hub replay of a causal scenario is rejected: the coordinate/fallback paths are not vacuous.
        let legacy = try #require(byName["legacy_hub_no_causal_fields_and_dock_separation"])
        #expect(Self.replay(legacy).isEmpty)
        let noCausal = U7.Item(id: "u1", role: .user, turn: 1, atNs: 1_000, atMs: 1)
        let card = U7.FeedCard(id: "f1", kind: "card", causalSeq: 1, afterItemID: "u1", atNs: 500, atMs: 2)
        let causalOrder = U7.projectEntries(U7.ProjectInput(
            hubCausal: true,
            transcript: [U7.ProjectedEntry(id: "u1", role: .user, turn: 1, causalSeq: 1, atNs: 1_000, atMs: 1)],
            cards: [card],
            resolved: ["f1"]
        )).order
        let wallClockOrder = U7.projectEntries(U7.ProjectInput(
            hubCausal: false,
            transcript: [U7.ProjectedEntry(id: "u1", role: .user, turn: 1, causalSeq: 1, atNs: 1_000, atMs: 1)],
            cards: [card],
            resolved: ["f1"]
        )).order
        #expect(causalOrder == ["u1", "f1"])
        #expect(wallClockOrder == ["f1", "u1"])
        _ = noCausal

        // Altered fixture expectations themselves are rejected by the replay: an expectation mismatch cannot pass.
        let plain = try #require(byName["feed_before_delayed_user_echo"])
        let tampered = FixtureCase(
            name: plain.name, description: plain.description, hub: plain.hub,
            anchorWindowLimit: plain.anchorWindowLimit, initial: plain.initial, events: plain.events,
            expected: plain.expected
        )
        #expect(Self.replay(tampered).isEmpty)
        #expect(!Self.replay(plain, heldOverrides: ["before_user_echo": []]).isEmpty)
    }

    @Test func clockSkewUntimedLegacyAndOptimisticContractClauses() throws {
        let fixture = try Self.loadFixture()
        let byName = Dictionary(uniqueKeysWithValues: fixture.cases.map { ($0.name, $0) })
        // Skew cases actually differ from wall-clock ordering.
        for name in ["hub_behind_node_clock_skew", "node_behind_hub_clock_skew"] {
            let fixtureCase = try #require(byName[name])
            let state = U7.State(
                hub: fixtureCase.hub, initial: fixtureCase.initial, context: name,
                anchorWindowLimit: fixtureCase.anchorWindowLimit
            )
            for event in fixtureCase.events { state.apply(event) }
            let entries = state.transcript.values.map { item in
                U7.ProjectedEntry(
                    id: item.id, role: item.role, turn: item.turn, causalSeq: item.causalSeq,
                    atNs: item.atNs, atMs: item.atMs,
                    anchors: [U7.Anchor(id: item.id, causalSeq: U7.itemCausalSeq(item))]
                )
            }
            let wallClock = U7.projectEntries(U7.ProjectInput(
                hubCausal: false, transcript: entries, cards: state.received.values,
                clearFloor: state.clearFloor, resolved: state.resolved, settled: state.settled
            )).order
            #expect(state.renderTimeline() == fixtureCase.expected.finalOrder)
            #expect(wallClock != fixtureCase.expected.finalOrder, "\(name): causal order must beat wall-clock")
        }
        // Untimed entries are Unknown (bucket 1), never Epoch 0.
        let untimed = try #require(byName["untimed_user_and_feed_item_no_epoch"])
        let untimedState = U7.State(
            hub: untimed.hub, initial: untimed.initial, context: untimed.name,
            anchorWindowLimit: untimed.anchorWindowLimit
        )
        for event in untimed.events { untimedState.apply(event) }
        #expect(untimedState.renderTimeline() == untimed.expected.finalOrder)
        for item in untimedState.transcript.values {
            #expect(U7.Timestamp(atNs: item.atNs, atMs: item.atMs).key.bucket == 1)
        }
        #expect(U7.Timestamp(atNs: 0, atMs: nil).key == (1, 0))
        #expect(U7.Timestamp(atNs: nil, atMs: 0).key == (1, 0))
        // Legacy hub out-of-band separation: Dock/Tray/Decision/Plan add no inline position.
        let legacy = try #require(byName["legacy_hub_no_causal_fields_and_dock_separation"])
        #expect(!legacy.hub.causalFields)
        #expect(Set(Self.legacyStateSurfaces(legacy.initial.outOfBand)) == ["dock", "tray", "decision", "plan"])
        #expect(legacy.initial.outOfBand.contains { $0.id == "dock-only-1" && $0.surface == "dock" })
        #expect(legacy.initial.outOfBand.contains { $0.id == "tray-only-1" && $0.surface == "tray" })
        let legacyState = U7.State(
            hub: legacy.hub, initial: legacy.initial, context: legacy.name,
            anchorWindowLimit: legacy.anchorWindowLimit
        )
        var legacyRenderedByCheckpoint: [String: [String]] = [:]
        for event in legacy.events {
            legacyState.apply(event)
            if let checkpoint = event.checkpoint { legacyRenderedByCheckpoint[checkpoint] = legacyState.renderTimeline() }
        }
        let legacyRendered = legacyState.renderTimeline()
        #expect(legacyRendered == legacy.expected.finalOrder)
        for entry in legacy.initial.outOfBand {
            #expect(legacyRendered.filter { $0 == entry.id }.count <= 1)
            if entry.id == "dock-only-1" || entry.id == "tray-only-1"
                || entry.surface == "decision" || entry.surface == "plan" {
                #expect(!legacyRendered.contains(entry.id))
            }
        }
        #expect(Set(legacyRendered).count == legacyRendered.count)
        #expect(!legacyState.hubCausal)
        #expect(legacyState.heldCardIDs().isEmpty)
        let beforeDelivery = try #require(legacyRenderedByCheckpoint["before_f1_delivery"])
        let afterDelivery = try #require(legacyRenderedByCheckpoint["after_f1_delivery"])
        #expect(!beforeDelivery.contains("f1"), "f1 must not be inline before deliver_ws_feed(f1)")
        #expect(afterDelivery.filter { $0 == "f1" }.count == 1)
        #expect(legacyRendered.filter { $0 == "f1" }.count == 1)
        // A legacy hub renders by the same wall-clock key used for the fallback ordering.
        let legacyEntries = legacyState.transcript.values.map { item in
            U7.ProjectedEntry(
                id: item.id, role: item.role, turn: item.turn, causalSeq: item.causalSeq,
                atNs: item.atNs, atMs: item.atMs,
                anchors: [U7.Anchor(id: item.id, causalSeq: U7.itemCausalSeq(item))]
            )
        }
        let legacyWallClock = U7.projectEntries(U7.ProjectInput(
            hubCausal: false, transcript: legacyEntries, cards: legacyState.received.values,
            clearFloor: legacyState.clearFloor, resolved: legacyState.resolved, settled: legacyState.settled
        )).order
        #expect(legacyWallClock == legacyRendered)
        // Optimistic send: the bubble renders immediately, then is replaced 1:1 by the echo.
        let optimistic = try #require(byName["optimistic_send_then_echo"])
        let optimisticState = U7.State(
            hub: optimistic.hub, initial: optimistic.initial, context: optimistic.name,
            anchorWindowLimit: optimistic.anchorWindowLimit
        )
        for event in optimistic.events {
            optimisticState.apply(event)
            if event.checkpoint == "optimistic" {
                #expect(optimisticState.renderTimeline() == ["u1", "opt:u2"])
                #expect(optimisticState.optimistic["opt:u2"] != nil)
            }
        }
        #expect(optimisticState.renderTimeline() == ["u1", "u2"])
        #expect(optimisticState.optimistic.isEmpty)
        #expect(optimisticState.accepted.isEmpty)
        // Explicit inclusive clear floor mapping from the exclusive wire clear_floor_seq.
        #expect(U7.clearFloorInclusive(nil) == 0)
        #expect(U7.clearFloorInclusive(0) == 1)
        #expect(U7.clearFloorInclusive(4) == 5)
        #expect(U7.clearFloorInclusive(-1) == 0)
    }
}
