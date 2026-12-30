import Foundation

/// An all-day recording lane whose foreground hook can clear a pause or restart interrupted work.
nonisolated enum RecordingDayRecoveryLane: String, CaseIterable, Sendable {
    case transcriber
    case sync
    case audioSync

    static let all: Set<RecordingDayRecoveryLane> = Set(allCases)
}

/// Decides which all-day recording lanes receive `foreground()` when the app becomes active.
///
/// This decision is deliberately independent of the Tier 2 cooldown. `background()` can cancel a lane's worker,
/// and a `403` pause or speech-model block ends only with the next foreground sweep. Every background transition
/// therefore arms all lanes once. A lane that is still blocked or paused is also due on the next activation, even
/// without a new background transition. Repeated activations with neither condition dispatch nothing, so a quick
/// switch cannot start duplicate work.
nonisolated struct RecordingDayRecoveryGate: Equatable, Sendable {
    private var pending: Set<RecordingDayRecoveryLane>

    init() {
        pending = RecordingDayRecoveryLane.all
    }

    mutating func enteredBackground() {
        pending.formUnion(RecordingDayRecoveryLane.all)
    }

    /// Takes the lanes due after a Tier 2 skip. The pending background recovery is consumed exactly once.
    mutating func takeRecovery(blockedLanes: Set<RecordingDayRecoveryLane> = []) -> Set<RecordingDayRecoveryLane> {
        let due = pending.union(blockedLanes)
        pending = []
        return due
    }

    /// The regular Tier 2 sweep retains its historical behavior: every lane is visited, whether or not a background
    /// transition is pending, because `foreground()` also releases backoff and revisits unsettled days.
    mutating func takeFullSweep() -> Set<RecordingDayRecoveryLane> {
        pending = []
        return RecordingDayRecoveryLane.all
    }
}
