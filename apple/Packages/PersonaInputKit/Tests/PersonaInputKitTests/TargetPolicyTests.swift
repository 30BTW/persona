import XCTest
@testable import PersonaInputKit

final class TargetPolicyTests: XCTestCase {
    func testSuppliedProtectedAppRefused() {
        XCTAssertEqual(TargetPolicy.refusal(app: "System Settings", pid: nil, resolvedName: nil),
                       "protected app")
    }

    func testSuppliedOrdinaryAppAllowed() {
        XCTAssertNil(TargetPolicy.refusal(app: "TextEdit", pid: nil, resolvedName: nil))
    }

    func testPidOnlyUnresolvedFailsClosed() {
        XCTAssertEqual(TargetPolicy.refusal(app: nil, pid: 4242, resolvedName: nil),
                       "target process is not running")
    }

    func testPidOnlyResolvedProtectedRefused() {
        XCTAssertEqual(TargetPolicy.refusal(app: nil, pid: 42, resolvedName: "System Settings"),
                       "protected app")
    }

    func testPidOnlyResolvedOrdinaryAllowed() {
        XCTAssertNil(TargetPolicy.refusal(app: nil, pid: 42, resolvedName: "TextEdit"))
    }

    func testNoTargetResolvedRefused() {
        XCTAssertEqual(TargetPolicy.refusal(app: nil, pid: 0, resolvedName: nil),
                       "target app could not be resolved")
    }
}
