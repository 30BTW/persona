import XCTest
@testable import PersonaInputKit

final class SyntheticEventTests: XCTestCase {
    func testMarkerIsFiltered() {
        XCTAssertTrue(SyntheticEvent.isSynthetic(userData: SyntheticEvent.marker))
    }

    func testZeroAndExternalUserDataAreHuman() {
        XCTAssertFalse(SyntheticEvent.isSynthetic(userData: 0))
        XCTAssertFalse(SyntheticEvent.isSynthetic(userData: 0x1234))
        XCTAssertFalse(SyntheticEvent.isSynthetic(userData: SyntheticEvent.marker ^ 1))
    }

    /// Mirrors the tap callback: a marked event is ignored; an unmarked event preempts. Several synthesized
    /// actions and their release ups must not raise humanEpoch.
    func testSyntheticEventsDoNotPreemptArbiter() {
        var arbiter = InputArbiter()
        _ = arbiter.acquire(owner: "a", target: InputArbiter.Target(app: "x"), approvalRevision: 1)

        for userData in [SyntheticEvent.marker, SyntheticEvent.marker, 0] {
            if !SyntheticEvent.isSynthetic(userData: userData) {
                _ = arbiter.humanPreempt()
            }
        }
        XCTAssertEqual(arbiter.currentHumanEpoch, 1)

        // Repeated marker-only action + release events never bump the epoch.
        for _ in 0..<10 {
            if SyntheticEvent.isSynthetic(userData: SyntheticEvent.marker) { continue }
            _ = arbiter.humanPreempt()
        }
        XCTAssertEqual(arbiter.currentHumanEpoch, 1)
    }
}
