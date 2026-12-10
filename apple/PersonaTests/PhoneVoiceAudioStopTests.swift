import AVFoundation
import Foundation
import os
import Testing
@testable import Persona

/// Hanging up takes the voice's audio graph down off the main actor (#28858): `AVAudioPlayerNode.stop()` waits on the
/// engine's own timer queue, and on the main actor that wait held the main thread at the end of every call.
@MainActor struct PhoneVoiceAudioStopTests {
    @Test func hangingUpStopsThePlayerAndTheEngineOffTheMainThread() async throws {
        let audio = PhoneVoiceAudio(session: .system)
        let engine = StopWitness.Engine()
        let player = StopWitness.Player()
        audio.adoptForTesting(engine: engine, player: player)

        audio.stop()
        try await waitUntil { engine.stopped.value != nil && player.stopped.value != nil }

        #expect(player.stopped.value == .background, "the player node was stopped on the main thread")
        #expect(engine.stopped.value == .background, "the engine was stopped on the main thread")
    }

    @Test func aStartAfterAHangUpComesUpOnlyOnceTheOldGraphIsDown() async throws {
        let first = PhoneVoiceAudio(session: .system)
        let engine = StopWitness.Engine()
        let player = StopWitness.Player(delay: 0.2)
        first.adoptForTesting(engine: engine, player: player)
        first.stop()

        // The next call's teardown queue turn (`stop(waiting:)`, which `start` runs first) waits for the old graph.
        VoiceAudioTeardown.queue.sync {}
        #expect(player.stopped.value == .background)
        #expect(engine.stopped.value == .background)
    }

    private func waitUntil(_ done: () -> Bool) async throws {
        let deadline = Date.now.addingTimeInterval(5)
        while !done(), Date.now < deadline { try await Task.sleep(for: .milliseconds(10)) }
        #expect(done(), "the graph was never taken down")
    }
}

/// Audio nodes that note on which thread they were stopped, without touching the hardware.
private enum StopWitness {
    enum Place: Sendable, Equatable { case main, background }

    static func here() -> Place { Thread.isMainThread ? .main : .background }

    final class Engine: AVAudioEngine, @unchecked Sendable {
        let stopped = OSAllocatedUnfairLock<Place?>(initialState: nil)
        override func stop() { stopped.withLock { $0 = StopWitness.here() } }
    }

    final class Player: AVAudioPlayerNode, @unchecked Sendable {
        let stopped = OSAllocatedUnfairLock<Place?>(initialState: nil)
        private let delay: TimeInterval

        init(delay: TimeInterval = 0) {
            self.delay = delay
            super.init()
        }

        /// `delay`: as long as the engine's timer queue keeps a real player waiting.
        override func stop() {
            if delay > 0 { Thread.sleep(forTimeInterval: delay) }
            stopped.withLock { $0 = StopWitness.here() }
        }
    }
}

private extension OSAllocatedUnfairLock where State: Sendable {
    var value: State { withLock { $0 } }
}
