import XCTest
@testable import PersonaInput
import PersonaInputKit

/// Deterministic bounded property test for the `open_lease` refusal-driven lease revocation in `ControlSession`.
///
/// Seeded sequences mix resolved, `.notFound`, `.ambiguous` and `.protected` opens across two owners with
/// hold, release, preempt and safe_release operations. Every step checks the single-owner invariants and the
/// refusal contract:
/// - same-owner `.notFound`/`.ambiguous` revokes the live lease and posts `hid.release` outside `lock`;
/// - different-owner `.notFound`/`.ambiguous` preserves the live lease and held input without `hid.release`;
/// - `.protected` revokes fail-closed regardless of requester and posts `hid.release` outside `lock`.
final class ControlSessionRefusalPropertyTests: XCTestCase {
    private struct SplitMix64 {
        private var state: UInt64
        init(seed: UInt64) { state = seed }

        mutating func next() -> UInt64 {
            state &+= 0x9E37_79B9_7F4A_7C15
            var z = state
            z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
            z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
            return z ^ (z >> 31)
        }

        mutating func int(_ upperBound: Int) -> Int { Int(next() % UInt64(upperBound)) }
        mutating func chance(_ percent: Int) -> Bool { int(100) < percent }
    }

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

    private struct Shadow {
        var owner: String?
        var epoch: Int64 = 0
        var approval: Int64?
        var humanEpoch: Int64 = 0
        var mods: Set<String> = []
        var buttons: Set<String> = []
    }

    private let owners = ["session-a", "session-b"]
    private let resolved = TargetPolicy.Resolution.resolved(app: "com.example.app", pid: 10)
    private let notFound = TargetPolicy.Resolution.notFound(reason: "target app is not running")
    private let ambiguousReason = "ambiguous target app \"com.example.app\": 2 running processes match; "
        + "call again with pid or window_id."
    private var ambiguous: TargetPolicy.Resolution {
        .ambiguous(candidates: [
            RunningAppInfo(pid: 10, localizedName: "Example", bundleIdentifier: "com.example.app",
                           isRegular: true),
            RunningAppInfo(pid: 11, localizedName: "Example", bundleIdentifier: "com.example.app",
                           isRegular: true),
        ], reason: ambiguousReason)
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

    private func assertReleased(_ spy: HIDReleaseSpy, since count: Int, mods: [String], buttons: [String],
                                label: String, file: StaticString = #filePath, line: UInt = #line) {
        let added = Array(spy.calls.dropFirst(count))
        XCTAssertEqual(added, [HIDReleaseSpy.Call(modifiers: mods, buttons: buttons, lockHeld: false)],
                       "\(label): expected one hid.release outside lock", file: file, line: line)
    }

    private func assertNoRelease(_ spy: HIDReleaseSpy, since count: Int, label: String,
                                 file: StaticString = #filePath, line: UInt = #line) {
        XCTAssertEqual(spy.calls.count, count, "\(label): unexpected hid.release", file: file, line: line)
    }

    private func assertGlobal(_ session: ControlSession, _ shadow: Shadow, label: String,
                              file: StaticString = #filePath, line: UInt = #line) {
        let violations = session.arbiter.checkInvariants()
        XCTAssertTrue(violations.isEmpty, "\(label): invariants \(violations)", file: file, line: line)
        let owner = session.arbiter.currentLeaseOwner
        let epoch = session.arbiter.currentLeaseEpoch
        XCTAssertEqual(owner, shadow.owner, "\(label): owner", file: file, line: line)
        XCTAssertEqual(epoch, shadow.epoch, "\(label): epoch", file: file, line: line)
        XCTAssertEqual(owner == nil, epoch == 0, "\(label): single owner/epoch consistency",
                       file: file, line: line)
        if let owner {
            XCTAssertFalse(owner.isEmpty, label, file: file, line: line)
            XCTAssertGreaterThan(epoch, 0, "\(label): live owner needs a positive epoch",
                                 file: file, line: line)
        } else {
            XCTAssertTrue(session.arbiter.heldModifiers.isEmpty, "\(label): idle with held modifiers",
                          file: file, line: line)
            XCTAssertTrue(session.arbiter.heldButtons.isEmpty, "\(label): idle with held buttons",
                          file: file, line: line)
        }
        XCTAssertEqual(session.arbiter.heldModifiers, shadow.mods.sorted(), "\(label): held modifiers",
                       file: file, line: line)
        XCTAssertEqual(session.arbiter.heldButtons, shadow.buttons.sorted(), "\(label): held buttons",
                       file: file, line: line)
        XCTAssertEqual(session.arbiter.currentHumanEpoch, shadow.humanEpoch, "\(label): humanEpoch",
                       file: file, line: line)
    }

    private func runOpenLease(rng: inout SplitMix64, session: ControlSession, spy: HIDReleaseSpy,
                              box: ResolverBox, shadow: inout Shadow, label: String) {
        let requester = owners[rng.int(owners.count)]
        let approval = Int64(1 + rng.int(3))
        let resolutionKind = rng.int(4)
        let preCalls = spy.calls.count
        let pre = shadow
        var request = ControlRequest(op: "open_lease", session: requester)
        request.app = "com.example.app"
        request.pid = 10
        request.approvalRevision = approval

        switch resolutionKind {
        case 0:
            box.resolution = resolved
            let result = session.handle(request)
            if pre.owner == nil {
                XCTAssertTrue(result.ok, "\(label): fresh resolved open_lease should approve")
                XCTAssertNil(result.code, label)
                XCTAssertGreaterThan(result.leaseEpoch ?? 0, pre.epoch, "\(label): fresh epoch")
                shadow.owner = requester
                shadow.epoch = session.arbiter.currentLeaseEpoch
                shadow.approval = approval
                assertNoRelease(spy, since: preCalls, label: label)
            } else if pre.owner == requester {
                if approval == pre.approval ?? 0 {
                    XCTAssertTrue(result.ok, "\(label): same-revision reopen renews")
                    XCTAssertEqual(result.leaseEpoch ?? -1, pre.epoch, label)
                    assertNoRelease(spy, since: preCalls, label: label)
                } else if approval < pre.approval ?? 0 {
                    XCTAssertFalse(result.ok, "\(label): older approval must be rejected")
                    XCTAssertEqual(result.code, InputArbiter.Code.approvalStale.rawValue, label)
                    assertNoRelease(spy, since: preCalls, label: label)
                } else {
                    XCTAssertTrue(result.ok, "\(label): newer approval re-approves")
                    XCTAssertGreaterThan(result.leaseEpoch ?? 0, pre.epoch, label)
                    let mods = pre.mods.sorted()
                    let buttons = pre.buttons.sorted()
                    XCTAssertEqual(result.releasedModifiers ?? [], mods, label)
                    XCTAssertEqual(result.releasedButtons ?? [], buttons, label)
                    if mods.isEmpty && buttons.isEmpty {
                        assertNoRelease(spy, since: preCalls, label: label)
                    } else {
                        assertReleased(spy, since: preCalls, mods: mods, buttons: buttons, label: label)
                    }
                    shadow.epoch = session.arbiter.currentLeaseEpoch
                    shadow.approval = approval
                    shadow.mods.removeAll()
                    shadow.buttons.removeAll()
                }
            } else {
                XCTAssertFalse(result.ok, "\(label): second owner must get lease_busy")
                XCTAssertEqual(result.code, InputArbiter.Code.leaseBusy.rawValue, label)
                XCTAssertEqual(result.leaseEpoch ?? -1, pre.epoch, label)
                assertNoRelease(spy, since: preCalls, label: label)
            }

        case 1, 2:
            box.resolution = resolutionKind == 1 ? notFound : ambiguous
            let expectedCode = resolutionKind == 1
                ? TargetPolicy.targetNotFoundCode : TargetPolicy.ambiguousTargetCode
            let result = session.handle(request)
            XCTAssertFalse(result.ok, label)
            XCTAssertEqual(result.code, expectedCode, label)
            if let owner = pre.owner, owner == requester {
                // Same-owner refusal revokes the lease and releases held input outside the lock.
                let mods = pre.mods.sorted()
                let buttons = pre.buttons.sorted()
                XCTAssertEqual(result.releasedModifiers, mods, label)
                XCTAssertEqual(result.releasedButtons, buttons, label)
                XCTAssertEqual(result.safeReleased, true, label)
                assertReleased(spy, since: preCalls, mods: mods, buttons: buttons, label: label)
                shadow.owner = nil
                shadow.epoch = 0
                shadow.approval = nil
                shadow.mods.removeAll()
                shadow.buttons.removeAll()
            } else {
                // Different owner (or no lease) preserves the live lease and holds without hid.release.
                XCTAssertNil(result.releasedModifiers, label)
                XCTAssertNil(result.releasedButtons, label)
                XCTAssertNil(result.safeReleased, label)
                assertNoRelease(spy, since: preCalls, label: label)
                if let owner = pre.owner {
                    XCTAssertNotEqual(owner, requester, label)
                }
            }

        default:
            box.resolution = .protected(reason: "protected app")
            let result = session.handle(request)
            XCTAssertFalse(result.ok, label)
            XCTAssertEqual(result.code, InputArbiter.Code.protectedApp.rawValue, label)
            if pre.owner != nil {
                // Protected refusal revokes fail-closed regardless of requester and releases outside the lock.
                let mods = pre.mods.sorted()
                let buttons = pre.buttons.sorted()
                XCTAssertEqual(result.releasedModifiers, mods, label)
                XCTAssertEqual(result.releasedButtons, buttons, label)
                XCTAssertEqual(result.safeReleased, true, label)
                assertReleased(spy, since: preCalls, mods: mods, buttons: buttons, label: label)
                shadow.owner = nil
                shadow.epoch = 0
                shadow.approval = nil
                shadow.mods.removeAll()
                shadow.buttons.removeAll()
            } else {
                XCTAssertEqual(result.releasedModifiers ?? [], [], label)
                XCTAssertEqual(result.releasedButtons ?? [], [], label)
                XCTAssertEqual(result.safeReleased, false, label)
                assertNoRelease(spy, since: preCalls, label: label)
            }
        }
    }

    private func runHoldOp(rng: inout SplitMix64, session: ControlSession, spy: HIDReleaseSpy,
                           shadow: inout Shadow, label: String) {
        let preCalls = spy.calls.count
        let key = ["cmd", "shift"][rng.int(2)]
        let live = shadow.owner != nil
        // Most calls target the live epoch; one in five uses a stale epoch to prove rejection is fenced.
        let epochArg: Int64
        if live && !rng.chance(20) {
            epochArg = shadow.epoch
        } else {
            epochArg = shadow.epoch == 0 ? 1 : shadow.epoch + 1
        }
        let expected = live && epochArg == shadow.epoch
        let expectedCode: InputArbiter.Code? = expected ? nil : .staleEpoch

        switch rng.int(5) {
        case 0, 1:
            let d = session.arbiter.keyDown(epoch: epochArg, key: key)
            XCTAssertEqual(d.accepted, expected, label)
            XCTAssertEqual(d.code, expectedCode, label)
            if expected { shadow.mods.insert(key) }
        case 2:
            let d = session.arbiter.buttonDown(epoch: epochArg, button: "left")
            XCTAssertEqual(d.accepted, expected, label)
            XCTAssertEqual(d.code, expectedCode, label)
            if expected { shadow.buttons.insert("left") }
        case 3:
            let d = session.arbiter.beginAction(
                epoch: epochArg, approvalRevision: shadow.approval ?? 1, treeRevision: 0,
                target: InputArbiter.Target(app: "com.example.app", pid: 10, windowID: 0),
                app: "com.example.app", pid: 10, windowID: 0,
                action: ControlAction(op: .buttonDown, button: "left"))
            XCTAssertEqual(d.accepted, expected, label)
            XCTAssertEqual(d.code, expectedCode, label)
            if expected { shadow.buttons.insert("left") }
        default:
            if rng.chance(50) {
                let d = session.arbiter.keyUp(epoch: epochArg, key: key)
                XCTAssertEqual(d.accepted, expected, label)
                XCTAssertEqual(d.code, expectedCode, label)
                if expected { shadow.mods.remove(key) }
            } else {
                let d = session.arbiter.buttonUp(epoch: epochArg, button: "left")
                XCTAssertEqual(d.accepted, expected, label)
                XCTAssertEqual(d.code, expectedCode, label)
                if expected { shadow.buttons.remove("left") }
            }
        }
        assertNoRelease(spy, since: preCalls, label: label)
    }

    private func runReleaseOp(rng: inout SplitMix64, session: ControlSession, spy: HIDReleaseSpy,
                              shadow: inout Shadow, label: String) {
        let preCalls = spy.calls.count
        let pre = shadow
        let mods = pre.mods.sorted()
        let buttons = pre.buttons.sorted()

        switch rng.int(4) {
        case 0, 1:
            var request = ControlRequest(op: rng.chance(50) ? "release" : "release_lease")
            let stale = rng.chance(25) || pre.owner == nil
            let epochArg: Int64 = stale ? (pre.epoch == 0 ? 1 : pre.epoch + 1) : pre.epoch
            request.leaseEpoch = epochArg
            let result = session.handle(request)
            let matching = pre.owner != nil && pre.epoch == epochArg
            let expectedCode: String? = matching ? nil : InputArbiter.Code.staleEpoch.rawValue
            XCTAssertEqual(result.ok, matching, "\(label): release acceptance")
            XCTAssertEqual(result.code, expectedCode, label)
            assertReleased(spy, since: preCalls, mods: mods, buttons: buttons, label: label)
            shadow.owner = nil
            shadow.epoch = 0
            shadow.approval = nil
            shadow.mods.removeAll()
            shadow.buttons.removeAll()

        case 2:
            let result = session.handle(ControlRequest(op: "preempt"))
            XCTAssertTrue(result.ok, label)
            assertReleased(spy, since: preCalls, mods: mods, buttons: buttons, label: label)
            shadow.humanEpoch += 1
            shadow.owner = nil
            shadow.epoch = 0
            shadow.approval = nil
            shadow.mods.removeAll()
            shadow.buttons.removeAll()

        default:
            let result = session.handle(ControlRequest(op: "safe_release"))
            XCTAssertTrue(result.ok, label)
            XCTAssertEqual(result.safeReleased, true, label)
            assertReleased(spy, since: preCalls, mods: mods, buttons: buttons, label: label)
            shadow.mods.removeAll()
            shadow.buttons.removeAll()
        }
    }

    func testRefusalDrivenRevocationProperty() {
        let sequences = 128
        let steps = 32
        for sequence in 0..<sequences {
            var rng = SplitMix64(seed: 0x5067_3000_0000_0000 &+ UInt64(sequence))
            let (session, spy, box) = makeSession(resolved)
            var shadow = Shadow()
            for step in 0..<steps {
                let label = "sequence \(sequence) step \(step)"
                switch rng.int(6) {
                case 0, 1, 2:
                    runOpenLease(rng: &rng, session: session, spy: spy, box: box,
                                 shadow: &shadow, label: label)
                case 3, 4:
                    runHoldOp(rng: &rng, session: session, spy: spy, shadow: &shadow, label: label)
                default:
                    runReleaseOp(rng: &rng, session: session, spy: spy, shadow: &shadow, label: label)
                }
                assertGlobal(session, shadow, label: label)
            }
            // Every posted release, across the whole bounded sequence, happened outside the session lock.
            XCTAssertTrue(spy.calls.allSatisfy { !$0.lockHeld }, "sequence \(sequence): release under lock")
        }
    }
}
