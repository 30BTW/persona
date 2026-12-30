import Testing
@testable import Persona

struct RecordingDayRecoveryGateTests {
    @Test func launchArmsEveryLaneOnce() {
        var gate = RecordingDayRecoveryGate()

        #expect(gate.takeRecovery() == RecordingDayRecoveryLane.all)
        #expect(gate.takeRecovery().isEmpty)
    }

    @Test func quickReturnAfterBackgroundResumesEveryLaneOnce() {
        var gate = RecordingDayRecoveryGate()
        #expect(gate.takeFullSweep() == RecordingDayRecoveryLane.all)

        gate.enteredBackground()

        // The Tier 2 gate may still be inside its 45-second cooldown after a five-second background stay.
        // Recording recovery has no time threshold: the next activation takes all three lanes exactly once.
        #expect(gate.takeRecovery() == RecordingDayRecoveryLane.all)
        #expect(gate.takeRecovery().isEmpty)
    }

    @Test func forbiddenSyncPauseIsDueWithoutAnotherBackground() {
        var gate = RecordingDayRecoveryGate()
        _ = gate.takeFullSweep()

        // A 403 in the text upload pauses it until foreground, even if the app never backgrounded again.
        #expect(gate.takeRecovery(blockedLanes: [.sync]) == [.sync])
        #expect(gate.takeRecovery().isEmpty)
    }

    @Test func transcriptionBlockAndAudioForbiddenPauseRecoverTheirOwnLanes() {
        var gate = RecordingDayRecoveryGate()
        _ = gate.takeFullSweep()

        #expect(gate.takeRecovery(blockedLanes: [.transcriber]) == [.transcriber])
        #expect(gate.takeRecovery(blockedLanes: [.audioSync]) == [.audioSync])
        #expect(gate.takeRecovery(blockedLanes: [.transcriber, .audioSync]) == [.transcriber, .audioSync])
        #expect(gate.takeRecovery().isEmpty)
    }

    @Test func repeatedActivationDoesNotDispatchDuplicateRecovery() {
        var gate = RecordingDayRecoveryGate()
        gate.enteredBackground()
        #expect(gate.takeRecovery() == RecordingDayRecoveryLane.all)

        for _ in 0..<5 {
            #expect(gate.takeRecovery().isEmpty)
        }

        gate.enteredBackground()
        #expect(gate.takeRecovery() == RecordingDayRecoveryLane.all)
    }

    @Test func regularTier2SweepStillVisitsAllLanesAndConsumesPendingRecovery() {
        var gate = RecordingDayRecoveryGate()
        gate.enteredBackground()

        #expect(gate.takeFullSweep() == RecordingDayRecoveryLane.all)
        #expect(gate.takeRecovery().isEmpty)
        // A later periodic Tier 2 run keeps the historical full foreground sweep even with no background pending.
        #expect(gate.takeFullSweep() == RecordingDayRecoveryLane.all)
    }
}
