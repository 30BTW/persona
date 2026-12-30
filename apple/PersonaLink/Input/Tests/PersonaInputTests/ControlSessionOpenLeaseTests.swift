import XCTest
@testable import PersonaInput
import PersonaInputKit

final class ControlSessionOpenLeaseTests: XCTestCase {
    private let resolved = TargetPolicy.Resolution.resolved(app: "com.example.app", pid: 10)

    private final class ResolverBox {
        var resolution: TargetPolicy.Resolution
        init(_ resolution: TargetPolicy.Resolution) { self.resolution = resolution }
    }

    private final class HIDReleaseSpy {
        struct Call: Equatable {
            let modifiers: [String]
            let buttons: [String]
            let lockHeld: Bool
        }

        private(set) var calls: [Call] = []
        weak var session: ControlSession?

        func record(modifiers: [String], buttons: [String]) {
            calls.append(Call(modifiers: modifiers, buttons: buttons,
                              lockHeld: session?.isLockHeld ?? false))
        }
    }

    private func makeSession(_ resolution: TargetPolicy.Resolution)
        -> (ControlSession, HIDReleaseSpy, ResolverBox) {
        let box = ResolverBox(resolution)
        let spy = HIDReleaseSpy()
        let session = ControlSession(
            resolveTarget: { _, _ in box.resolution },
            releaseHID: { modifiers, buttons in spy.record(modifiers: modifiers, buttons: buttons) })
        spy.session = session
        return (session, spy, box)
    }

    private func openLease(session: String, approvalRevision: Int64 = 1,
                           app: String = "com.example.app", pid: Int = 10) -> ControlRequest {
        var request = ControlRequest(op: "open_lease", session: session)
        request.app = app
        request.pid = pid
        request.approvalRevision = approvalRevision
        return request
    }

    private func acquireAndHold(_ session: ControlSession, owner: String = "session-a",
                                approvalRevision: Int64 = 1) throws -> Int64 {
        let opened = session.handle(openLease(session: owner, approvalRevision: approvalRevision))
        XCTAssertTrue(opened.ok)
        let epoch = try XCTUnwrap(opened.leaseEpoch)
        XCTAssertTrue(session.arbiter.keyDown(epoch: epoch, key: "cmd").accepted)
        let button = session.arbiter.beginAction(
            epoch: epoch, approvalRevision: approvalRevision, treeRevision: 0,
            target: InputArbiter.Target(app: "com.example.app", pid: 10, windowID: 0),
            app: "com.example.app", pid: 10, windowID: 0,
            action: ControlAction(op: .buttonDown, button: "left"))
        XCTAssertTrue(button.accepted)
        XCTAssertEqual(session.arbiter.heldModifiers, ["cmd"])
        XCTAssertEqual(session.arbiter.heldButtons, ["left"])
        return epoch
    }

    private func assertRefusalReleasedHeldInput(_ result: ControlResult, code: String,
                                                reason: String,
                                                file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertFalse(result.ok, file: file, line: line)
        XCTAssertEqual(result.op, "open_lease", file: file, line: line)
        XCTAssertEqual(result.code, code, file: file, line: line)
        XCTAssertEqual(result.reason, reason, file: file, line: line)
        XCTAssertEqual(result.releasedModifiers, ["cmd"], file: file, line: line)
        XCTAssertEqual(result.releasedButtons, ["left"], file: file, line: line)
        XCTAssertEqual(result.safeReleased, true, file: file, line: line)
    }

    private func assertLeaseRevokedAndReleased(_ session: ControlSession, _ spy: HIDReleaseSpy,
                                               file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertEqual(session.arbiter.currentLeaseEpoch, 0, file: file, line: line)
        XCTAssertTrue(session.arbiter.heldModifiers.isEmpty, file: file, line: line)
        XCTAssertTrue(session.arbiter.heldButtons.isEmpty, file: file, line: line)
        XCTAssertTrue(session.arbiter.checkInvariants().isEmpty, file: file, line: line)
        XCTAssertEqual(spy.calls, [HIDReleaseSpy.Call(modifiers: ["cmd"], buttons: ["left"],
                                                      lockHeld: false)],
                       file: file, line: line)
    }

    // 1. Same-session reopen rejected as target_not_found revokes the lease and releases held input.
    func testSameSessionNotFoundReopenRevokesLeaseAndReleasesHID() throws {
        let (session, spy, box) = makeSession(resolved)
        _ = try acquireAndHold(session)
        box.resolution = .notFound(reason: "target app is not running")

        let result = session.handle(openLease(session: "session-a"))

        assertRefusalReleasedHeldInput(result, code: "target_not_found",
                                       reason: "target app is not running")
        assertLeaseRevokedAndReleased(session, spy)
    }

    // 2. Same-session reopen rejected as ambiguous_target revokes the lease and releases held input.
    func testSameSessionAmbiguousReopenRevokesLeaseAndReleasesHID() throws {
        let (session, spy, box) = makeSession(resolved)
        _ = try acquireAndHold(session)
        let candidates = [
            RunningAppInfo(pid: 10, localizedName: "Example", bundleIdentifier: "com.example.app",
                           isRegular: true),
            RunningAppInfo(pid: 11, localizedName: "Example", bundleIdentifier: "com.example.app",
                           isRegular: true),
        ]
        let reason = "ambiguous target app \"com.example.app\": 2 running processes match; "
            + "call again with pid or window_id."
        box.resolution = .ambiguous(candidates: candidates, reason: reason)

        let result = session.handle(openLease(session: "session-a"))

        assertRefusalReleasedHeldInput(result, code: "ambiguous_target", reason: reason)
        assertLeaseRevokedAndReleased(session, spy)
    }

    // 3. Reopen onto a protected target revokes the lease fail-closed and releases held input.
    func testProtectedReopenRevokesLeaseFailClosedAndReleasesHID() throws {
        let (session, spy, box) = makeSession(resolved)
        _ = try acquireAndHold(session)
        box.resolution = .protected(reason: "protected app")

        let result = session.handle(openLease(session: "session-a"))

        assertRefusalReleasedHeldInput(result, code: "protected_app", reason: "protected_app")
        assertLeaseRevokedAndReleased(session, spy)
    }

    // 4. Same-session re-approval advances the epoch and releases the old epoch's held input.
    func testSameSessionReapprovalAdvancesEpochAndReleasesOldHeldInput() throws {
        let (session, spy, _) = makeSession(resolved)
        let firstEpoch = try acquireAndHold(session)

        let result = session.handle(openLease(session: "session-a", approvalRevision: 2))

        XCTAssertTrue(result.ok)
        XCTAssertEqual(result.op, "open_lease")
        XCTAssertEqual(result.leaseEpoch, firstEpoch + 1)
        XCTAssertEqual(result.releasedModifiers, ["cmd"])
        XCTAssertEqual(result.releasedButtons, ["left"])
        XCTAssertEqual(session.arbiter.currentLeaseEpoch, firstEpoch + 1)
        XCTAssertTrue(session.arbiter.heldModifiers.isEmpty)
        XCTAssertTrue(session.arbiter.heldButtons.isEmpty)
        XCTAssertTrue(session.arbiter.checkInvariants().isEmpty)
        XCTAssertEqual(spy.calls, [HIDReleaseSpy.Call(modifiers: ["cmd"], buttons: ["left"],
                                                      lockHeld: false)])
    }

    // 5. A different session's rejected reopen never revokes the active owner's lease or held input.
    func testDifferentSessionNotFoundAndAmbiguousKeepOwnerLeaseAndHeldInput() throws {
        for (resolution, code) in [
            (TargetPolicy.Resolution.notFound(reason: "target app is not running"), "target_not_found"),
            (.ambiguous(candidates: [
                RunningAppInfo(pid: 10, localizedName: "Example", bundleIdentifier: "com.example.app",
                               isRegular: true),
                RunningAppInfo(pid: 11, localizedName: "Example", bundleIdentifier: "com.example.app",
                               isRegular: true),
            ], reason: "ambiguous target app \"com.example.app\": 2 running processes match; "
                + "call again with pid or window_id."), "ambiguous_target"),
        ] {
            let (session, spy, box) = makeSession(resolved)
            let epoch = try acquireAndHold(session, owner: "session-a")
            box.resolution = resolution

            let result = session.handle(openLease(session: "session-b"))

            XCTAssertFalse(result.ok)
            XCTAssertEqual(result.code, code)
            XCTAssertNil(result.releasedModifiers)
            XCTAssertNil(result.releasedButtons)
            XCTAssertNil(result.safeReleased)
            XCTAssertTrue(spy.calls.isEmpty)
            XCTAssertEqual(session.arbiter.currentLeaseEpoch, epoch)
            XCTAssertEqual(session.arbiter.currentLeaseOwner, "session-a")
            XCTAssertEqual(session.arbiter.heldModifiers, ["cmd"])
            XCTAssertEqual(session.arbiter.heldButtons, ["left"])
            XCTAssertTrue(session.arbiter.checkInvariants().isEmpty)
        }
    }

    // Protected targets still revoke fail-closed even when another session presents the request.
    func testProtectedReopenByDifferentSessionRevokesLeaseFailClosed() throws {
        let (session, spy, box) = makeSession(resolved)
        _ = try acquireAndHold(session, owner: "session-a")
        box.resolution = .protected(reason: "protected app")

        let result = session.handle(openLease(session: "session-b"))

        assertRefusalReleasedHeldInput(result, code: "protected_app", reason: "protected_app")
        assertLeaseRevokedAndReleased(session, spy)
    }

    // A different session cannot take over a live lease on a resolved target or release its input.
    func testDifferentSessionResolvedOpenReturnsLeaseBusyWithoutReleasing() throws {
        let (session, spy, _) = makeSession(resolved)
        let epoch = try acquireAndHold(session, owner: "session-a")

        let result = session.handle(openLease(session: "session-b", approvalRevision: 2))

        XCTAssertFalse(result.ok)
        XCTAssertEqual(result.code, InputArbiter.Code.leaseBusy.rawValue)
        XCTAssertTrue(spy.calls.isEmpty)
        XCTAssertEqual(session.arbiter.currentLeaseEpoch, epoch)
        XCTAssertEqual(session.arbiter.currentLeaseOwner, "session-a")
        XCTAssertEqual(session.arbiter.heldModifiers, ["cmd"])
        XCTAssertEqual(session.arbiter.heldButtons, ["left"])
        XCTAssertTrue(session.arbiter.checkInvariants().isEmpty)
    }

    // A rejected first open with no live lease has nothing to release.
    func testNotFoundOpenWithoutLeaseDoesNotPostHIDRelease() {
        let (session, spy, _) = makeSession(.notFound(reason: "target app is not running"))

        let result = session.handle(openLease(session: "session-a"))

        XCTAssertFalse(result.ok)
        XCTAssertEqual(result.code, "target_not_found")
        XCTAssertNil(result.releasedModifiers)
        XCTAssertNil(result.releasedButtons)
        XCTAssertNil(result.safeReleased)
        XCTAssertTrue(spy.calls.isEmpty)
        XCTAssertTrue(session.arbiter.checkInvariants().isEmpty)
    }
}
