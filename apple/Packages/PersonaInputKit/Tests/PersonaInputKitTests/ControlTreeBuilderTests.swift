import XCTest
@testable import PersonaInputKit

final class ControlTreeBuilderTests: XCTestCase {
    private func makeTree() -> AXNodeDescriptor {
        let ok = AXNodeDescriptor(role: "AXButton", title: "OK", identifier: "ok",
                                  x: 1, y: 2, width: 40, height: 20)
        let cancel = AXNodeDescriptor(role: "AXButton", title: "Cancel")
        let group = AXNodeDescriptor(role: "AXGroup", children: [ok, cancel])
        let root = AXNodeDescriptor(role: "AXWindow", title: "Dialog", children: [group])
        return root
    }

    func testEmitsEveryDescendantAndNoDanglingRefs() {
        let tree = ControlTreeBuilder.build(app: "com.example", pid: 42, windowID: 7,
                                            root: makeTree())
        let roles = Set(tree.elements.map(\.role))
        XCTAssertTrue(roles.contains("AXWindow"))
        XCTAssertTrue(roles.contains("AXGroup"))
        XCTAssertTrue(roles.contains("AXButton"))
        XCTAssertEqual(tree.elements.filter { $0.role == "AXButton" }.count, 2)

        let refs = Set(tree.elements.map(\.ref))
        XCTAssertFalse(refs.isEmpty)
        for element in tree.elements {
            for child in element.children {
                XCTAssertTrue(refs.contains(child), "dangling child ref \(child)")
            }
        }
        XCTAssertEqual(tree.pid, 42)
        XCTAssertEqual(tree.windowID, 7)
        XCTAssertGreaterThan(tree.revision, 0)
    }

    func testSecureTitleIsRedacted() {
        let password = AXNodeDescriptor(role: "AXSecureTextField", title: "secret-value",
                                         children: [])
        let tree = ControlTreeBuilder.build(app: nil, pid: 1, windowID: nil, root: password)
        let element = try? XCTUnwrap(tree.elements.first)
        XCTAssertEqual(element?.secure, true)
        XCTAssertNil(element?.title)
    }

    func testRevisionIsContentStable() {
        let a = ControlTreeBuilder.build(app: nil, pid: 1, windowID: nil, root: makeTree())
        let b = ControlTreeBuilder.build(app: nil, pid: 1, windowID: nil, root: makeTree())
        XCTAssertEqual(a.revision, b.revision)
    }

    func testDeepNestingIsCapped() {
        var root = AXNodeDescriptor(role: "AXButton")
        for _ in 0..<(ControlTreeBuilder.maxDepth + 5) {
            root = AXNodeDescriptor(role: "AXGroup", children: [root])
        }
        let tree = ControlTreeBuilder.build(app: nil, pid: 1, windowID: nil, root: root)
        XCTAssertLessThanOrEqual(tree.elements.count, ControlTreeBuilder.maxNodes)
        XCTAssertTrue(tree.truncated)
        XCTAssertEqual(tree.rootRef, tree.elements.first?.ref)
        assertNoDanglingRefs(tree)
    }

    func testDepthBeyondLimitTruncatesAndKeepsRootFirst() {
        var root = AXNodeDescriptor(role: "AXWindow")
        for i in 0..<(ControlTreeBuilder.maxDepth + 4) {
            root = AXNodeDescriptor(role: i % 2 == 0 ? "AXGroup" : "AXButton", children: [root])
        }
        let tree = ControlTreeBuilder.build(app: nil, pid: 1, windowID: nil, root: root)
        XCTAssertTrue(tree.truncated)
        XCTAssertFalse(tree.elements.isEmpty)
        XCTAssertEqual(tree.rootRef, tree.elements[0].ref)
        assertNoDanglingRefs(tree)
    }

    func testNodeCountCapTruncatesWideTreeWithoutDanglingRefs() {
        let children = (0..<(ControlTreeBuilder.maxNodes + 50)).map { i in
            AXNodeDescriptor(role: "AXButton", title: "b\(i)", identifier: "b\(i)")
        }
        let root = AXNodeDescriptor(role: "AXWindow", title: "Wide", children: children)
        let tree = ControlTreeBuilder.build(app: nil, pid: 1, windowID: nil, root: root)
        XCTAssertLessThanOrEqual(tree.elements.count, ControlTreeBuilder.maxNodes)
        XCTAssertTrue(tree.truncated)
        XCTAssertEqual(tree.rootRef, tree.elements[0].ref)
        assertNoDanglingRefs(tree)
    }

    func testCenterPoint() {
        let e = ControlElement(ref: "r", role: "AXButton", x: 10, y: 20, width: 40, height: 20)
        XCTAssertEqual(e.centerPoint()?.x, 30)
        XCTAssertEqual(e.centerPoint()?.y, 30)
        let empty = ControlElement(ref: "r", role: "AXButton", width: 0, height: 0)
        XCTAssertNil(empty.centerPoint())
    }

    private func assertNoDanglingRefs(_ tree: ControlTree) {
        let refs = Set(tree.elements.map(\.ref))
        for element in tree.elements {
            for child in element.children {
                XCTAssertTrue(refs.contains(child), "dangling child ref \(child)")
            }
        }
    }
}

final class ControlTargetResolverTests: XCTestCase {
    private let frame = ControlElement(ref: "e1", role: "AXButton", x: 10, y: 20, width: 40, height: 20)
    private var elements: [String: ControlElement] { ["e1": frame] }

    func testExplicitCoordinatesWin() {
        let action = ControlAction(op: .click, x: 3, y: 4)
        XCTAssertEqual(ControlTargetResolver.resolve(action, elements: elements), .point(x: 3, y: 4))
    }

    func testHalfCoordinatesUnavailable() {
        let action = ControlAction(op: .click, x: 3)
        XCTAssertEqual(ControlTargetResolver.resolve(action, elements: elements), .unavailable)
    }

    func testValidRefResolvesCenter() {
        let action = ControlAction(op: .click, ref: "e1")
        XCTAssertEqual(ControlTargetResolver.resolve(action, elements: elements), .point(x: 30, y: 30))
    }

    func testMissingRefAndEmptyFrameUnavailable() {
        let missing = ControlAction(op: .click, ref: "nope")
        XCTAssertEqual(ControlTargetResolver.resolve(missing, elements: elements), .unavailable)
        let empty = ControlElement(ref: "zero", role: "AXButton", width: 0, height: 0)
        let action = ControlAction(op: .click, ref: "zero")
        XCTAssertEqual(ControlTargetResolver.resolve(action, elements: ["zero": empty]), .unavailable)
    }

    func testClickWithoutTargetUnavailable() {
        let action = ControlAction(op: .click)
        XCTAssertEqual(ControlTargetResolver.resolve(action, elements: elements), .unavailable)
    }

    func testReleaseOpsFallBackToLastPoint() {
        for op in [ControlActionOp.mouseUp, .buttonUp] {
            let action = ControlAction(op: op, button: "left")
            XCTAssertEqual(ControlTargetResolver.resolve(action, elements: elements), .lastPoint)
        }
    }

    func testReleaseWithInvalidRefUnavailable() {
        let action = ControlAction(op: .mouseUp, ref: "missing")
        XCTAssertEqual(ControlTargetResolver.resolve(action, elements: elements), .unavailable)
    }
}
