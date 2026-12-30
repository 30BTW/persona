import XCTest
@testable import PersonaInputKit

final class InputArbiterTests: XCTestCase {
    private func target(_ app: String = "com.example.app") -> InputArbiter.Target {
        InputArbiter.Target(app: app, pid: 10, windowID: 1)
    }

    func testSingleOwnerAndRenew() {
        var a = InputArbiter()
        let first = a.acquire(owner: "a", target: target(), approvalRevision: 3)
        XCTAssertTrue(first.accepted)
        XCTAssertEqual(first.leaseEpoch, 1)
        let busy = a.acquire(owner: "b", target: target(), approvalRevision: 3)
        XCTAssertFalse(busy.accepted)
        XCTAssertEqual(busy.code, .leaseBusy)
        let renew = a.acquire(owner: "a", target: target(), approvalRevision: 3)
        XCTAssertTrue(renew.accepted)
        XCTAssertEqual(renew.leaseEpoch, 1)
        XCTAssertTrue(a.checkInvariants().isEmpty)
    }

    func testPreemptInvalidatesOldEpochAndReleases() {
        var a = InputArbiter()
        let lease = a.acquire(owner: "a", target: target(), approvalRevision: 1)
        XCTAssertTrue(a.keyDown(epoch: lease.leaseEpoch, key: "cmd").accepted)
        let preempt = a.humanPreempt()
        XCTAssertEqual(preempt.humanEpoch, 1)
        XCTAssertEqual(preempt.releasedModifiers, ["cmd"])
        XCTAssertTrue(a.heldModifiers.isEmpty)
        let stale = a.keyDown(epoch: lease.leaseEpoch, key: "shift")
        XCTAssertFalse(stale.accepted)
        XCTAssertEqual(stale.code, .staleEpoch)
        XCTAssertTrue(a.checkInvariants().isEmpty)
    }

    func testPhysicalHoldIsNotReleasedByAgent() {
        var a = InputArbiter()
        let lease = a.acquire(owner: "a", target: target(), approvalRevision: 1)
        _ = a.keyDown(epoch: lease.leaseEpoch, key: "shift")
        a.humanKeyDown("cmd")
        let preempt = a.humanPreempt()
        XCTAssertEqual(preempt.releasedModifiers, ["shift"])
    }

    func testReleaseAndCrashReleaseButtons() {
        for crash in [false, true] {
            var a = InputArbiter()
            let lease = a.acquire(owner: "a", target: target(), approvalRevision: 1)
            _ = a.buttonDown(epoch: lease.leaseEpoch, button: "left")
            let d = crash ? a.crash() : a.release(epoch: lease.leaseEpoch)
            XCTAssertTrue(d.safeReleased)
            XCTAssertEqual(d.releasedButtons, ["left"])
            XCTAssertTrue(a.heldButtons.isEmpty)
            XCTAssertTrue(a.checkInvariants().isEmpty)
        }
    }

    func testApprovalAndTargetRevisions() {
        var a = InputArbiter()
        let lease = a.acquire(owner: "a", target: target(), approvalRevision: 5)
        XCTAssertTrue(lease.accepted)
        a.setTreeRevision(12)
        // A same-owner lease presenting a newer approval revision is re-approved and advances the epoch.
        let reapproved = a.acquire(owner: "a", target: target(), approvalRevision: 6)
        XCTAssertTrue(reapproved.accepted)
        XCTAssertEqual(reapproved.leaseEpoch, lease.leaseEpoch + 1)
        XCTAssertEqual(reapproved.approvalRevision, 6)
        // A stale approval on the new epoch is rejected.
        let stale = a.acquire(owner: "a", target: target(), approvalRevision: 4)
        XCTAssertFalse(stale.accepted)
        XCTAssertEqual(stale.code, .approvalStale)

        let action = ControlAction(op: .click, ref: "e1")
        let begin = a.beginAction(epoch: reapproved.leaseEpoch, approvalRevision: 6, treeRevision: 12,
                                  target: target(), app: "com.example.app", pid: 10, windowID: 1,
                                  action: action)
        XCTAssertTrue(begin.accepted)
        // The old epoch must not be usable after reapproval.
        let oldBegin = a.beginAction(epoch: lease.leaseEpoch, approvalRevision: 6, treeRevision: 12,
                                     target: target(), app: "com.example.app", pid: 10, windowID: 1,
                                     action: action)
        XCTAssertFalse(oldBegin.accepted)
        XCTAssertEqual(oldBegin.code, .staleEpoch)
    }

    func testProtectedAppNeverGetsLease() {
        var a = InputArbiter()
        a.setProtected(true)
        let d = a.acquire(owner: "a", target: InputArbiter.Target(app: "System Settings"), approvalRevision: 1)
        XCTAssertFalse(d.accepted)
        XCTAssertEqual(d.code, .protectedApp)
        XCTAssertTrue(a.checkInvariants().isEmpty)
    }

    func testMarkingProtectedRevokesLiveLease() {
        var a = InputArbiter()
        _ = a.acquire(owner: "a", target: target("com.example.app"), approvalRevision: 1)
        a.setProtected(true)
        XCTAssertTrue(a.checkInvariants().isEmpty)
    }

    func testCurrentLeaseOwnerTracksActiveLease() {
        var a = InputArbiter()
        XCTAssertNil(a.currentLeaseOwner)
        let lease = a.acquire(owner: "session-a", target: target(), approvalRevision: 1)
        XCTAssertEqual(a.currentLeaseOwner, "session-a")
        XCTAssertEqual(a.currentLeaseEpoch, lease.leaseEpoch)
        _ = a.release(epoch: lease.leaseEpoch)
        XCTAssertNil(a.currentLeaseOwner)
        XCTAssertEqual(a.currentLeaseEpoch, 0)
        XCTAssertTrue(a.checkInvariants().isEmpty)
    }

    func testSetProtectedReportsReleasedHeldState() {
        var a = InputArbiter()
        let lease = a.acquire(owner: "a", target: target(), approvalRevision: 1)
        _ = a.keyDown(epoch: lease.leaseEpoch, key: "cmd")
        _ = a.beginAction(epoch: lease.leaseEpoch, approvalRevision: 1, treeRevision: 0,
                          target: target(), app: "com.example.app", pid: 10, windowID: 1,
                          action: ControlAction(op: .buttonDown, button: "left"))
        XCTAssertEqual(a.heldModifiers, ["cmd"])
        XCTAssertEqual(a.heldButtons, ["left"])

        let revoked = a.setProtected(true)

        XCTAssertTrue(revoked.safeReleased)
        XCTAssertEqual(revoked.code, .protectedApp)
        XCTAssertEqual(revoked.releasedModifiers, ["cmd"])
        XCTAssertEqual(revoked.releasedButtons, ["left"])
        XCTAssertEqual(a.currentLeaseEpoch, 0)
        XCTAssertNil(a.currentLeaseOwner)
        XCTAssertTrue(a.heldModifiers.isEmpty)
        XCTAssertTrue(a.heldButtons.isEmpty)
        XCTAssertTrue(a.checkInvariants().isEmpty)
    }

    func testSetProtectedWithoutLeaseReportsNoRelease() {
        var a = InputArbiter()
        let unchanged = a.setProtected(true)
        XCTAssertFalse(unchanged.safeReleased)
        XCTAssertTrue(unchanged.releasedModifiers.isEmpty)
        XCTAssertTrue(unchanged.releasedButtons.isEmpty)
        XCTAssertEqual(a.currentLeaseEpoch, 0)
        XCTAssertTrue(a.checkInvariants().isEmpty)
    }

    func testReconnectNeverRestoresLease() {
        var a = InputArbiter()
        let lease = a.acquire(owner: "a", target: target(), approvalRevision: 1)
        let reconnect = a.reconnect(oldEpoch: lease.leaseEpoch)
        XCTAssertEqual(reconnect.code, .staleEpoch)
        let down = a.keyDown(epoch: lease.leaseEpoch, key: "cmd")
        XCTAssertFalse(down.accepted)
        let fresh = a.acquire(owner: "a", target: target(), approvalRevision: 2)
        XCTAssertTrue(fresh.accepted)
        XCTAssertNotEqual(fresh.leaseEpoch, lease.leaseEpoch)
    }

    func testBoundedQueueAndCancelNoReplay() {
        var a = InputArbiter()
        let lease = a.acquire(owner: "a", target: target(), approvalRevision: 1)
        let action = ControlAction(op: .click)
        for _ in 0..<ControlProtocol.queueCapacity {
            XCTAssertTrue(a.enqueue(epoch: lease.leaseEpoch, approvalRevision: 1, action: action).accepted)
        }
        let full = a.enqueue(epoch: lease.leaseEpoch, approvalRevision: 1, action: action)
        XCTAssertEqual(full.code, .queueFull)
        a.cancelQueue(epoch: lease.leaseEpoch)
        let (item, decision) = a.dequeue()
        XCTAssertNil(item)
        XCTAssertEqual(decision.code, .canceled)
    }

    func testTreeDiffer() {
        let old = ControlTree(revision: 1, elements: [
            ControlElement(ref: "e1", role: "button", title: "OK"),
            ControlElement(ref: "e2", role: "text", title: "Name"),
        ])
        let new = ControlTree(revision: 2, elements: [
            ControlElement(ref: "e1", role: "button", title: "OK"),
            ControlElement(ref: "e3", role: "text", title: "New"),
        ])
        let diff = ControlTreeDiffer.diff(previous: old, current: new)
        XCTAssertEqual(diff.added, ["e3"])
        XCTAssertEqual(diff.removed, ["e2"])
        XCTAssertTrue(diff.changed.isEmpty)
    }

    func testSnakeCaseProtocolRoundTrip() throws {
        var req = ControlRequest(op: "act")
        req.leaseEpoch = 7
        req.action = ControlAction(op: .fill, ref: "e1", text: "secret")
        let data = try ControlProtocol.encoder().encode(req)
        let decoded = try ControlProtocol.decoder().decode(ControlRequest.self, from: data)
        XCTAssertEqual(decoded.leaseEpoch, 7)
        XCTAssertEqual(decoded.action?.op, .fill)
        let raw = String(data: data, encoding: .utf8) ?? ""
        XCTAssertTrue(raw.contains("lease_epoch"))
    }

    func testStaleUpDoesNotEraseNewLeaseHeldKey() {
        var a = InputArbiter()
        let first = a.acquire(owner: "a", target: target(), approvalRevision: 1)
        _ = a.keyDown(epoch: first.leaseEpoch, key: "cmd")
        let second = a.acquire(owner: "a", target: target(), approvalRevision: 2)
        XCTAssertEqual(second.leaseEpoch, first.leaseEpoch + 1)
        _ = a.keyDown(epoch: second.leaseEpoch, key: "shift")
        // A delayed up carrying the old epoch must be ignored and must not remove shift.
        let stale = a.keyUp(epoch: first.leaseEpoch, key: "cmd")
        XCTAssertFalse(stale.accepted)
        XCTAssertEqual(a.heldModifiers, ["shift"])
        let valid = a.keyUp(epoch: second.leaseEpoch, key: "shift")
        XCTAssertTrue(valid.accepted)
        XCTAssertTrue(a.heldModifiers.isEmpty)
    }

    func testMouseDownAndButtonDownTrackSameButton() {
        var a = InputArbiter()
        let lease = a.acquire(owner: "a", target: target(), approvalRevision: 1)
        for op in [ControlActionOp.mouseDown, .buttonDown] {
            let begin = a.beginAction(epoch: lease.leaseEpoch, approvalRevision: 1, treeRevision: 0,
                                      target: target(), app: "com.example.app", pid: 10, windowID: 1,
                                      action: ControlAction(op: op, button: "left"))
            XCTAssertTrue(begin.accepted, "\(op) should be accepted")
        }
        let preempt = a.humanPreempt()
        XCTAssertEqual(preempt.releasedButtons, ["left"])
        XCTAssertTrue(a.heldButtons.isEmpty)
    }

    func testReapprovalClearsStaleQueue() {
        var a = InputArbiter()
        let lease = a.acquire(owner: "a", target: target(), approvalRevision: 1)
        let action = ControlAction(op: .click)
        for _ in 0..<ControlProtocol.queueCapacity {
            let enqueued = a.enqueue(epoch: lease.leaseEpoch, approvalRevision: 1, action: action)
            XCTAssertTrue(enqueued.accepted)
        }
        let full = a.enqueue(epoch: lease.leaseEpoch, approvalRevision: 1, action: action)
        XCTAssertEqual(full.code, .queueFull)

        // A new approval/epoch grants a fresh lease and clears the old epoch's queued actions.
        let renewed = a.acquire(owner: "a", target: target(), approvalRevision: 2)
        XCTAssertEqual(renewed.leaseEpoch, lease.leaseEpoch + 1)
        let after = a.enqueue(epoch: renewed.leaseEpoch, approvalRevision: 2, action: action)
        XCTAssertTrue(after.accepted)
        XCTAssertEqual(after.queueDepth, 1)
    }

    func testMouseUpClearsButtonTrackedByMouseDown() {
        var a = InputArbiter()
        let lease = a.acquire(owner: "a", target: target(), approvalRevision: 1)
        _ = a.beginAction(epoch: lease.leaseEpoch, approvalRevision: 1, treeRevision: 0,
                          target: target(), app: "com.example.app", pid: 10, windowID: 1,
                          action: ControlAction(op: .mouseDown, button: "left"))
        let up = a.mouseUp(epoch: lease.leaseEpoch, button: "left")
        XCTAssertTrue(up.accepted)
        XCTAssertTrue(a.heldButtons.isEmpty)
    }

    func testAcquireMinEpochAlignsRestartedCounterAndRejectsOldEpoch() {
        // A restarted helper starts at 1, but the node supplies a lower bound so the epoch never regresses.
        var restarted = InputArbiter()
        let lease = restarted.acquire(owner: "a", target: target(), approvalRevision: 1, minEpoch: 5)
        XCTAssertEqual(lease.leaseEpoch, 5)

        let oldEpoch = restarted.beginAction(epoch: 1, approvalRevision: 1, treeRevision: 0,
                                             target: target(), app: "com.example.app",
                                             pid: 10, windowID: 1,
                                             action: ControlAction(op: .click))
        XCTAssertFalse(oldEpoch.accepted)
        XCTAssertEqual(oldEpoch.code, .staleEpoch)

        // On the same live arbiter a newer approval advances monotonically; the floor never reuses an epoch.
        let reapproval = restarted.acquire(owner: "a", target: target(), approvalRevision: 2, minEpoch: 5)
        XCTAssertEqual(reapproval.leaseEpoch, 6)
    }
}
