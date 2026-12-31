import XCTest
@testable import PersonaInputKit

/// Regression tests for the newline-delimited JSON control protocol wire contract.
/// The Go node (`server/internal/proto/computer.go`, `nodecua/persona_control_client.go`)
/// emits snake_case keys; the helper must decode and encode exactly those keys.
final class ControlProtocolWireTests: XCTestCase {
    private func jsonObject(_ data: Data) throws -> [String: Any] {
        try XCTUnwrap(JSONSerialization.jsonObject(with: data) as? [String: Any])
    }

    func testDecodeGoControlRequestSnakeCaseKeys() throws {
        let raw = """
        {"type":"request","id":7,"session":"sess-1","op":"batch","app":"TextEdit","pid":4242,"window_id":4242,"tree_revision":9,"approval_revision":3,"lease_epoch":5,"min_epoch":2,"human_epoch":11,"ref":"e:4242:0:AXWindow","action":{"op":"double_click","ref":"e:4242:0:AXWindow","x":10,"y":20,"text":"hello","key":"return","button":"left","modifiers":["cmd","shift"],"direction":"down","amount":3},"actions":[{"op":"click","ref":"e:4242:1:AXButton"}],"wait_ms":1500,"diff":true,"reason":"preempt"}
        """
        let request = try ControlProtocol.decoder().decode(ControlRequest.self, from: Data(raw.utf8))
        XCTAssertEqual(request.id, 7)
        XCTAssertEqual(request.type, "request")
        XCTAssertEqual(request.session, "sess-1")
        XCTAssertEqual(request.op, "batch")
        XCTAssertEqual(request.app, "TextEdit")
        XCTAssertEqual(request.pid, 4242)
        XCTAssertEqual(request.windowID, 4242)
        XCTAssertEqual(request.treeRevision, 9)
        XCTAssertEqual(request.approvalRevision, 3)
        XCTAssertEqual(request.leaseEpoch, 5)
        XCTAssertEqual(request.minEpoch, 2)
        XCTAssertEqual(request.humanEpoch, 11)
        XCTAssertEqual(request.ref, "e:4242:0:AXWindow")
        XCTAssertEqual(request.waitMS, 1500)
        XCTAssertEqual(request.diff, true)
        XCTAssertEqual(request.reason, "preempt")
        let action = try XCTUnwrap(request.action)
        XCTAssertEqual(action.op, .doubleClick)
        XCTAssertEqual(action.ref, "e:4242:0:AXWindow")
        XCTAssertEqual(action.x, 10)
        XCTAssertEqual(action.y, 20)
        XCTAssertEqual(action.text, "hello")
        XCTAssertEqual(action.key, "return")
        XCTAssertEqual(action.button, "left")
        XCTAssertEqual(action.modifiers, ["cmd", "shift"])
        XCTAssertEqual(action.direction, "down")
        XCTAssertEqual(action.amount, 3)
        XCTAssertEqual(request.actions?.count, 1)
        XCTAssertEqual(request.actions?.first?.op, .click)
        XCTAssertEqual(request.actions?.first?.ref, "e:4242:1:AXButton")
    }

    func testDecodeGoControlTreeSnakeCaseKeys() throws {
        let raw = """
        {"app":"TextEdit","pid":4242,"window_id":4242,"revision":77,"root_ref":"e:4242:0:AXWindow","elements":[{"ref":"e:4242:0:AXWindow","role":"AXWindow","title":"Untitled","identifier":"doc-window","help":"Main window","enabled":true,"focused":true,"secure":false,"x":1,"y":2,"width":300,"height":400,"children":["e:4242:1:AXButton"]}],"removed":["e:4242:9:AXButton"],"changed":["e:4242:1:AXButton"]}
        """
        let tree = try ControlProtocol.decoder().decode(ControlTree.self, from: Data(raw.utf8))
        XCTAssertEqual(tree.app, "TextEdit")
        XCTAssertEqual(tree.pid, 4242)
        XCTAssertEqual(tree.windowID, 4242)
        XCTAssertEqual(tree.revision, 77)
        XCTAssertEqual(tree.rootRef, "e:4242:0:AXWindow")
        XCTAssertEqual(tree.removed, ["e:4242:9:AXButton"])
        XCTAssertEqual(tree.changed, ["e:4242:1:AXButton"])
        XCTAssertFalse(tree.truncated)
        let element = try XCTUnwrap(tree.elements.first)
        XCTAssertEqual(element.ref, "e:4242:0:AXWindow")
        XCTAssertEqual(element.role, "AXWindow")
        XCTAssertEqual(element.title, "Untitled")
        XCTAssertEqual(element.identifier, "doc-window")
        XCTAssertEqual(element.help, "Main window")
        XCTAssertTrue(element.enabled)
        XCTAssertTrue(element.focused)
        XCTAssertFalse(element.secure)
        XCTAssertEqual(element.x, 1)
        XCTAssertEqual(element.y, 2)
        XCTAssertEqual(element.width, 300)
        XCTAssertEqual(element.height, 400)
        XCTAssertEqual(element.children, ["e:4242:1:AXButton"])
    }

    func testDecodeGoControlTreeWithOmittedOptionalFields() throws {
        // Go marks app/pid/window_id/root_ref/elements/removed/changed omitempty and never sends truncated.
        let raw = #"{"revision":3}"#
        let tree = try ControlProtocol.decoder().decode(ControlTree.self, from: Data(raw.utf8))
        XCTAssertEqual(tree.revision, 3)
        XCTAssertNil(tree.app)
        XCTAssertNil(tree.pid)
        XCTAssertNil(tree.windowID)
        XCTAssertNil(tree.rootRef)
        XCTAssertEqual(tree.elements, [])
        XCTAssertNil(tree.removed)
        XCTAssertNil(tree.changed)
        XCTAssertFalse(tree.truncated)
    }

    func testDecodeGoControlElementWithOmittedZeroFields() throws {
        // Go tags enabled/focused/secure/x/y/width/height/children omitempty, so a false, zero or empty
        // value is absent from the wire JSON; decoding must produce the Go zero defaults.
        let raw = #"{"ref":"e:7:0:AXButton","role":"AXButton"}"#
        let element = try ControlProtocol.decoder().decode(ControlElement.self, from: Data(raw.utf8))
        XCTAssertEqual(element.ref, "e:7:0:AXButton")
        XCTAssertEqual(element.role, "AXButton")
        XCTAssertNil(element.title)
        XCTAssertNil(element.identifier)
        XCTAssertNil(element.help)
        XCTAssertFalse(element.enabled)
        XCTAssertFalse(element.focused)
        XCTAssertFalse(element.secure)
        XCTAssertEqual(element.x, 0)
        XCTAssertEqual(element.y, 0)
        XCTAssertEqual(element.width, 0)
        XCTAssertEqual(element.height, 0)
        XCTAssertEqual(element.children, [])
    }

    func testDecodeGoControlHelloSnakeCaseKeys() throws {
        let raw = #"{"type":"hello","control_protocol_version":1,"pid":99,"accessibility":"granted"}"#
        let hello = try ControlProtocol.decoder().decode(ControlHello.self, from: Data(raw.utf8))
        XCTAssertEqual(hello.type, "hello")
        XCTAssertEqual(hello.controlProtocolVersion, 1)
        XCTAssertEqual(hello.pid, 99)
        XCTAssertEqual(hello.accessibility, "granted")
    }

    func testDecodeGoControlResultSnakeCaseKeys() throws {
        let raw = """
        {"type":"result","id":12,"ok":true,"op":"tree","code":"","reason":"","tree":{"app":"TextEdit","pid":42,"window_id":4242,"revision":9,"root_ref":"e:42:0:AXWindow","elements":[{"ref":"e:42:0:AXWindow","role":"AXWindow"}]},"lease_epoch":4,"human_epoch":2,"approval_revision":8,"tree_revision":9,"accepted":2,"released_modifiers":["cmd"],"released_buttons":["left"],"safe_released":true,"queue_depth":3}
        """
        let result = try ControlProtocol.decoder().decode(ControlResult.self, from: Data(raw.utf8))
        XCTAssertEqual(result.id, 12)
        XCTAssertEqual(result.type, "result")
        XCTAssertTrue(result.ok)
        XCTAssertEqual(result.op, "tree")
        XCTAssertEqual(result.leaseEpoch, 4)
        XCTAssertEqual(result.humanEpoch, 2)
        XCTAssertEqual(result.approvalRevision, 8)
        XCTAssertEqual(result.treeRevision, 9)
        XCTAssertEqual(result.accepted, 2)
        XCTAssertEqual(result.releasedModifiers, ["cmd"])
        XCTAssertEqual(result.releasedButtons, ["left"])
        XCTAssertEqual(result.safeReleased, true)
        XCTAssertEqual(result.queueDepth, 3)
        XCTAssertEqual(result.tree?.windowID, 4242)
        XCTAssertEqual(result.tree?.rootRef, "e:42:0:AXWindow")
        XCTAssertEqual(result.tree?.elements.first?.role, "AXWindow")
    }

    func testEncodeUsesExplicitSnakeCaseKeys() throws {
        var request = ControlRequest(op: "tree")
        request.id = 3
        request.type = "request"
        request.app = "TextEdit"
        request.pid = 4242
        request.windowID = 4242
        request.treeRevision = 9
        request.approvalRevision = 3
        request.leaseEpoch = 5
        request.minEpoch = 2
        request.humanEpoch = 11
        request.ref = "e:4242:0:AXWindow"
        request.action = ControlAction(op: .fill, ref: "e:4242:1:AXTextField", text: "hello",
                                       modifiers: ["cmd"])
        request.waitMS = 1500
        request.diff = true
        request.reason = "preempt"

        let data = try ControlProtocol.encoder().encode(request)
        let object = try jsonObject(data)
        XCTAssertEqual(object["window_id"] as? Int, 4242)
        XCTAssertEqual(object["wait_ms"] as? Int, 1500)
        XCTAssertEqual(object["tree_revision"] as? Int, 9)
        XCTAssertEqual(object["approval_revision"] as? Int, 3)
        XCTAssertEqual(object["lease_epoch"] as? Int, 5)
        XCTAssertEqual(object["min_epoch"] as? Int, 2)
        XCTAssertEqual(object["human_epoch"] as? Int, 11)
        XCTAssertNil(object["windowID"])
        XCTAssertNil(object["waitMS"])

        let decoded = try ControlProtocol.decoder().decode(ControlRequest.self, from: data)
        XCTAssertEqual(decoded.id, 3)
        XCTAssertEqual(decoded.type, "request")
        XCTAssertEqual(decoded.op, "tree")
        XCTAssertEqual(decoded.app, "TextEdit")
        XCTAssertEqual(decoded.pid, 4242)
        XCTAssertEqual(decoded.windowID, 4242)
        XCTAssertEqual(decoded.treeRevision, 9)
        XCTAssertEqual(decoded.approvalRevision, 3)
        XCTAssertEqual(decoded.leaseEpoch, 5)
        XCTAssertEqual(decoded.minEpoch, 2)
        XCTAssertEqual(decoded.humanEpoch, 11)
        XCTAssertEqual(decoded.ref, "e:4242:0:AXWindow")
        XCTAssertEqual(decoded.action?.op, .fill)
        XCTAssertEqual(decoded.action?.ref, "e:4242:1:AXTextField")
        XCTAssertEqual(decoded.action?.text, "hello")
        XCTAssertEqual(decoded.action?.modifiers, ["cmd"])
        XCTAssertEqual(decoded.waitMS, 1500)
        XCTAssertEqual(decoded.diff, true)
        XCTAssertEqual(decoded.reason, "preempt")
    }

    func testEncodeControlHelloControlProtocolVersionKey() throws {
        let hello = ControlHello(controlProtocolVersion: 1, pid: 77, accessibility: "granted")
        let data = try ControlProtocol.encoder().encode(hello)
        let object = try jsonObject(data)
        XCTAssertEqual(object["type"] as? String, "hello")
        XCTAssertEqual(object["control_protocol_version"] as? Int, 1)
        XCTAssertEqual(object["pid"] as? Int, 77)
        XCTAssertEqual(object["accessibility"] as? String, "granted")
        XCTAssertNil(object["controlProtocolVersion"])
        let decoded = try ControlProtocol.decoder().decode(ControlHello.self, from: data)
        XCTAssertEqual(decoded, hello)
    }

    func testEncodeControlTreeSnakeCaseKeysAndRoundTrip() throws {
        let tree = ControlTree(app: "TextEdit", pid: 42, windowID: 4242, revision: 9,
                               rootRef: "e:42:0:AXWindow",
                               elements: [ControlElement(ref: "e:42:0:AXWindow", role: "AXWindow",
                                                         title: "Untitled", identifier: "doc-window",
                                                         help: "Main window", enabled: true, focused: true,
                                                         secure: false, x: 1, y: 2, width: 300,
                                                         height: 400, children: ["e:42:1:AXButton"])],
                               removed: ["e:old"], changed: ["e:new"], truncated: true)
        let data = try ControlProtocol.encoder().encode(tree)
        let object = try jsonObject(data)
        XCTAssertEqual(object["window_id"] as? Int, 4242)
        XCTAssertEqual(object["root_ref"] as? String, "e:42:0:AXWindow")
        XCTAssertEqual(object["truncated"] as? Bool, true)
        XCTAssertNil(object["windowID"])
        XCTAssertNil(object["rootRef"])
        let decoded = try ControlProtocol.decoder().decode(ControlTree.self, from: data)
        XCTAssertEqual(decoded, tree)
    }

    func testEncodeControlResultSnakeCaseKeysAndRoundTrip() throws {
        var result = ControlResult(id: 8, ok: true, op: "tree", code: "ok", reason: "done")
        result.tree = ControlTree(app: "TextEdit", pid: 42, windowID: 4242, revision: 9,
                                  rootRef: "e:42:0:AXWindow",
                                  elements: [ControlElement(ref: "e:42:0:AXWindow", role: "AXWindow")])
        result.leaseEpoch = 4
        result.humanEpoch = 2
        result.approvalRevision = 8
        result.treeRevision = 9
        result.accepted = 2
        result.releasedModifiers = ["cmd"]
        result.releasedButtons = ["left"]
        result.safeReleased = true
        result.queueDepth = 3

        let data = try ControlProtocol.encoder().encode(result)
        let object = try jsonObject(data)
        XCTAssertEqual(object["lease_epoch"] as? Int, 4)
        XCTAssertEqual(object["human_epoch"] as? Int, 2)
        XCTAssertEqual(object["approval_revision"] as? Int, 8)
        XCTAssertEqual(object["tree_revision"] as? Int, 9)
        XCTAssertEqual(object["released_modifiers"] as? [String], ["cmd"])
        XCTAssertEqual(object["released_buttons"] as? [String], ["left"])
        XCTAssertEqual(object["safe_released"] as? Bool, true)
        XCTAssertEqual(object["queue_depth"] as? Int, 3)
        XCTAssertNil(object["leaseEpoch"])
        XCTAssertNil(object["releasedModifiers"])
        XCTAssertNil(object["safeReleased"])
        XCTAssertNil(object["queueDepth"])

        let decoded = try ControlProtocol.decoder().decode(ControlResult.self, from: data)
        XCTAssertEqual(decoded.id, 8)
        XCTAssertEqual(decoded.type, "result")
        XCTAssertTrue(decoded.ok)
        XCTAssertEqual(decoded.op, "tree")
        XCTAssertEqual(decoded.code, "ok")
        XCTAssertEqual(decoded.reason, "done")
        XCTAssertEqual(decoded.tree, result.tree)
        XCTAssertEqual(decoded.leaseEpoch, 4)
        XCTAssertEqual(decoded.humanEpoch, 2)
        XCTAssertEqual(decoded.approvalRevision, 8)
        XCTAssertEqual(decoded.treeRevision, 9)
        XCTAssertEqual(decoded.accepted, 2)
        XCTAssertEqual(decoded.releasedModifiers, ["cmd"])
        XCTAssertEqual(decoded.releasedButtons, ["left"])
        XCTAssertEqual(decoded.safeReleased, true)
        XCTAssertEqual(decoded.queueDepth, 3)
    }

    func testDecodeGoControlBatchRequestAndResultReceiptSnakeCaseKeys() throws {
        let requestRaw = """
        {"type":"request","id":21,"op":"batch","app":"TextEdit","pid":42,"window_id":4242,"approval_revision":3,"lease_epoch":5,"tree_revision":9,"batch":{"approval_revision":3,"lease_epoch":5,"tree_revision":9,"total_timeout_ms":120000,"steps":[{"kind":"find","id":"save","timeout_ms":1500,"query":"Save","role":"AXButton"},{"kind":"act","action":{"op":"click","ref":"$save","modifiers":["cmd"]}},{"kind":"wait","condition":"element_exists","ref":"e:42:1:AXButton","timeout_ms":2000},{"kind":"assert","assertion":"title_contains","expected":"Save","ref":"e:42:1:AXButton"},{"kind":"recover","timeout_ms":1000,"fallback":{"kind":"act","action":{"op":"press","key":"escape"}}}]}}
        """
        let request = try ControlProtocol.decoder().decode(ControlRequest.self, from: Data(requestRaw.utf8))
        XCTAssertEqual(request.op, "batch")
        let batch = try XCTUnwrap(request.batch)
        XCTAssertEqual(batch.approvalRevision, 3)
        XCTAssertEqual(batch.leaseEpoch, 5)
        XCTAssertEqual(batch.treeRevision, 9)
        XCTAssertEqual(batch.totalTimeoutMS, 120000)
        XCTAssertEqual(batch.steps.count, 5)
        XCTAssertEqual(batch.steps[0].kind, "find")
        XCTAssertEqual(batch.steps[0].timeoutMS, 1500)
        XCTAssertEqual(batch.steps[0].query, "Save")
        XCTAssertEqual(batch.steps[1].action?.op, .click)
        XCTAssertEqual(batch.steps[1].action?.ref, "$save")
        XCTAssertEqual(batch.steps[2].condition, "element_exists")
        XCTAssertEqual(batch.steps[3].assertion, "title_contains")
        XCTAssertEqual(batch.steps[3].expected, "Save")
        XCTAssertEqual(batch.steps[4].fallback?.action?.op, .press)
        XCTAssertEqual(batch.steps[4].fallback?.action?.key, "escape")

        let resultRaw = """
        {"type":"result","id":21,"ok":true,"op":"batch","lease_epoch":5,"human_epoch":2,"approval_revision":3,"tree_revision":9,"accepted":3,"batch":{"ok":true,"executed":3,"halted":false,"lease_epoch":5,"human_epoch":2,"approval_revision":3,"tree_revision":9,"elapsed_ms":42,"steps":[{"index":0,"id":"save","kind":"find","status":"ok","elapsed_ms":5,"tree_revision":9,"lease_epoch":5,"resolved_ref":"e:42:1:AXButton"},{"index":1,"kind":"act","status":"ok","elapsed_ms":12,"tree_revision":9,"lease_epoch":5},{"index":2,"kind":"recover","status":"skipped","code":"recover_not_needed","elapsed_ms":0,"tree_revision":9,"lease_epoch":5}]}}
        """
        let result = try ControlProtocol.decoder().decode(ControlResult.self, from: Data(resultRaw.utf8))
        let receipt = try XCTUnwrap(result.batch)
        XCTAssertTrue(receipt.ok)
        XCTAssertEqual(receipt.executed, 3)
        XCTAssertEqual(receipt.halted, false)
        XCTAssertEqual(receipt.elapsedMS, 42)
        XCTAssertEqual(receipt.steps?.count, 3)
        XCTAssertEqual(receipt.steps?[0].resolvedRef, "e:42:1:AXButton")
        XCTAssertEqual(receipt.steps?[2].status, "skipped")
        XCTAssertEqual(receipt.steps?[2].code, "recover_not_needed")

        var encodedRequest = ControlRequest(op: "batch")
        encodedRequest.batch = batch
        let encoded = try ControlProtocol.encoder().encode(encodedRequest)
        let object = try jsonObject(encoded)
        let batchObject = try XCTUnwrap(object["batch"] as? [String: Any])
        XCTAssertEqual(batchObject["approval_revision"] as? Int, 3)
        XCTAssertEqual(batchObject["lease_epoch"] as? Int, 5)
        XCTAssertEqual(batchObject["tree_revision"] as? Int, 9)
        XCTAssertEqual(batchObject["total_timeout_ms"] as? Int, 120000)
        XCTAssertNil(batchObject["approvalRevision"])
        XCTAssertNil(batchObject["totalTimeoutMS"])
        let roundTrip = try ControlProtocol.decoder().decode(ControlRequest.self, from: encoded)
        XCTAssertEqual(roundTrip.batch, batch)
        XCTAssertNil(ControlRequest(op: "tree").batch)
        XCTAssertNil(ControlResult(ok: true, op: "tree").batch)
    }

    func testDecodeGoControlBatchCandidateSnakeCaseKeys() throws {
        let raw = """
        {"batch":{"approval_revision":3,"lease_epoch":5,"tree_revision":9,"total_timeout_ms":1000,"steps":[{"kind":"assert","assertion":"exists","ref":"e:42:1:AXButton"}]},"target_app":"TextEdit","source_trace_id":"trace-7","redacted":true,"read_only":true,"approval":"approved","owner_approval_revision":4,"approved_by":"owner"}
        """
        let candidate = try ControlProtocol.decoder().decode(ControlBatchCandidate.self, from: Data(raw.utf8))
        XCTAssertEqual(candidate.targetApp, "TextEdit")
        XCTAssertEqual(candidate.sourceTraceID, "trace-7")
        XCTAssertEqual(candidate.redacted, true)
        XCTAssertEqual(candidate.readOnly, true)
        XCTAssertEqual(candidate.approval, "approved")
        XCTAssertEqual(candidate.ownerApprovalRevision, 4)
        XCTAssertEqual(candidate.approvedBy, "owner")
        XCTAssertEqual(candidate.batch.steps.first?.assertion, "exists")
        let data = try ControlProtocol.encoder().encode(candidate)
        let object = try jsonObject(data)
        XCTAssertEqual(object["target_app"] as? String, "TextEdit")
        XCTAssertEqual(object["source_trace_id"] as? String, "trace-7")
        XCTAssertEqual(object["read_only"] as? Bool, true)
        XCTAssertEqual(object["owner_approval_revision"] as? Int, 4)
        XCTAssertEqual(object["approved_by"] as? String, "owner")
        XCTAssertNil(object["targetApp"])
        XCTAssertNil(object["readOnly"])
        XCTAssertEqual(try ControlProtocol.decoder().decode(ControlBatchCandidate.self, from: data), candidate)
    }

    func testControlBatchFallbackIsTransparentFlatJSONAndSupportsNestedRoundTrip() throws {
        // (a) Decode the Go flat recursive wire shape: "fallback" is a direct nested object, not a wrapper.
        let raw = """
        {"kind":"recover","id":"r1","timeout_ms":1000,"fallback":{"kind":"recover","id":"r2","timeout_ms":500,"fallback":{"kind":"act","action":{"op":"press","key":"escape"}}}}
        """
        let decoded = try ControlProtocol.decoder().decode(ControlBatchStep.self, from: Data(raw.utf8))
        XCTAssertEqual(decoded.kind, "recover")
        XCTAssertEqual(decoded.id, "r1")
        XCTAssertEqual(decoded.timeoutMS, 1000)
        XCTAssertEqual(decoded.fallback?.kind, "recover")
        XCTAssertEqual(decoded.fallback?.id, "r2")
        XCTAssertEqual(decoded.fallback?.timeoutMS, 500)
        XCTAssertEqual(decoded.fallback?.fallback?.kind, "act")
        XCTAssertEqual(decoded.fallback?.fallback?.action?.op, .press)
        XCTAssertEqual(decoded.fallback?.fallback?.action?.key, "escape")
        XCTAssertNil(decoded.fallback?.fallback?.fallback)

        // (b) Re-encode as flat nested "fallback" objects with snake_case keys and no wrapper key.
        let encoded = try ControlProtocol.encoder().encode(decoded)
        let object = try jsonObject(encoded)
        XCTAssertEqual(object["timeout_ms"] as? Int, 1000)
        XCTAssertNil(object["timeoutMS"])
        XCTAssertNil(object["fallbackBox"])
        let fallbackObject = try XCTUnwrap(object["fallback"] as? [String: Any])
        XCTAssertEqual(fallbackObject["kind"] as? String, "recover")
        XCTAssertEqual(fallbackObject["timeout_ms"] as? Int, 500)
        XCTAssertNil(fallbackObject["fallbackBox"])
        let leafObject = try XCTUnwrap(fallbackObject["fallback"] as? [String: Any])
        XCTAssertEqual(leafObject["kind"] as? String, "act")
        XCTAssertEqual((leafObject["action"] as? [String: Any])?["key"] as? String, "escape")
        XCTAssertNil(leafObject["fallback"])

        // A step without a fallback omits the "fallback" key entirely.
        let plain = ControlBatchStep(kind: "find", query: "Save")
        let plainData = try ControlProtocol.encoder().encode(plain)
        let plainObject = try jsonObject(plainData)
        XCTAssertNil(plainObject["fallback"])
        XCTAssertNil(plainObject["fallbackBox"])
        XCTAssertFalse(String(decoding: plainData, as: UTF8.self).contains("fallback"))
        XCTAssertEqual(try ControlProtocol.decoder().decode(ControlBatchStep.self, from: plainData), plain)

        // (c) Three levels built through the public init and computed property round-trip with Equatable.
        let leaf = ControlBatchStep(kind: "assert", ref: "$save", assertion: "exists")
        let inner = ControlBatchStep(kind: "recover", id: "r2", timeoutMS: 500, fallback: leaf)
        let outer = ControlBatchStep(kind: "recover", id: "r1", timeoutMS: 1000, fallback: inner)
        XCTAssertEqual(outer.fallback, inner)
        XCTAssertEqual(outer.fallback?.fallback, leaf)
        let outerData = try ControlProtocol.encoder().encode(outer)
        let outerObject = try jsonObject(outerData)
        let innerObject = try XCTUnwrap(outerObject["fallback"] as? [String: Any])
        let leafOuterObject = try XCTUnwrap(innerObject["fallback"] as? [String: Any])
        XCTAssertEqual(leafOuterObject["kind"] as? String, "assert")
        XCTAssertEqual(leafOuterObject["ref"] as? String, "$save")
        XCTAssertNil(leafOuterObject["fallback"])
        let outerRoundTrip = try ControlProtocol.decoder().decode(ControlBatchStep.self, from: outerData)
        XCTAssertEqual(outerRoundTrip, outer)
        XCTAssertEqual(outerRoundTrip.fallback?.fallback, leaf)
        XCTAssertEqual(outer, outerRoundTrip)

        var mutable = ControlBatchStep(kind: "recover")
        XCTAssertNil(mutable.fallback)
        mutable.fallback = leaf
        XCTAssertEqual(mutable.fallback, leaf)
        XCTAssertEqual(try ControlProtocol.decoder().decode(
            ControlBatchStep.self, from: try ControlProtocol.encoder().encode(mutable)), mutable)
        mutable.fallback = nil
        XCTAssertNil(mutable.fallback)
        XCTAssertNil(try jsonObject(try ControlProtocol.encoder().encode(mutable))["fallback"])

        // (d) Compatibility defaults for requests and results without a batch remain nil.
        XCTAssertNil(ControlRequest(op: "tree").batch)
        XCTAssertNil(ControlResult(ok: true, op: "tree").batch)
    }

    func testControlBatchFallbackDepthLimitRejectsOverlyNestedJSON() throws {
        var nested = "{\"kind\":\"assert\",\"assertion\":\"exists\",\"ref\":\"e:1\"}"
        for _ in 0..<10 {
            nested = "{\"kind\":\"recover\",\"timeout_ms\":1000,\"fallback\":\(nested)}"
        }
        XCTAssertThrowsError(try ControlProtocol.decoder().decode(ControlBatchStep.self, from: Data(nested.utf8))) { error in
            guard case DecodingError.dataCorrupted(let context) = error else {
                XCTFail("expected DecodingError.dataCorrupted, got \(error)")
                return
            }
            XCTAssertTrue(context.debugDescription.contains("maxFallbackDepth"))
        }

        var within = "{\"kind\":\"assert\",\"assertion\":\"exists\",\"ref\":\"e:1\"}"
        for _ in 0..<ControlBatchStep.maxFallbackDepth {
            within = "{\"kind\":\"recover\",\"timeout_ms\":1000,\"fallback\":\(within)}"
        }
        let decoded = try ControlProtocol.decoder().decode(ControlBatchStep.self, from: Data(within.utf8))
        var cursor: ControlBatchStep? = decoded
        var levels = 0
        while let next = cursor?.fallback {
            levels += 1
            cursor = next
        }
        XCTAssertEqual(ControlBatchStep.maxFallbackDepth, 8)
        XCTAssertEqual(levels, ControlBatchStep.maxFallbackDepth)
        XCTAssertEqual(cursor?.kind, "assert")
        XCTAssertEqual(cursor?.ref, "e:1")
    }

    func testControlActionAndElementRoundTrip() throws {
        let action = ControlAction(op: .rightClick, ref: "e:1:0:AXButton", x: 5, y: 6,
                                   text: "value", key: "tab", button: "right",
                                   modifiers: ["option"], direction: "up", amount: 2)
        let actionData = try ControlProtocol.encoder().encode(action)
        XCTAssertEqual(try ControlProtocol.decoder().decode(ControlAction.self, from: actionData), action)

        let element = ControlElement(ref: "e:1:0:AXButton", role: "AXButton", title: "Save",
                                     identifier: "save", help: "Save document", enabled: true,
                                     focused: false, secure: false, x: 10, y: 20, width: 30,
                                     height: 40, children: ["e:1:1:AXImage"])
        let elementData = try ControlProtocol.encoder().encode(element)
        XCTAssertEqual(try ControlProtocol.decoder().decode(ControlElement.self, from: elementData), element)
    }
}
