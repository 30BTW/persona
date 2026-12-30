import Foundation
import Testing
import PersonaExtensionWire

struct ExtensionConversationRPCTests {
    @Test func exactRequestFields() throws {
        let intent = ExtensionConversationIntent(scope: .init("note"), objectRef: .init("obj_abcd"))
        let id = UUID()
        let requests: [ExtensionConversationRequest] = [
            .resolve(intent), .send(intent, operation: id, text: "Question"),
            .replace(intent, operation: id, text: "Question", revision: 7)
        ]
        #expect(requests.map(\.action) == ["resolve", "send", "replace"])
        for request in requests {
            let data = try JSONEncoder().encode(request)
            let body = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
            #expect(body["intent"] as? [String: String] == ["scope": "note", "object_ref": "obj_abcd"])
            var keys = ["intent"]
            if request.action != "resolve" {
                keys += ["operation_id", "text"]
                #expect(body["operation_id"] as? String == id.uuidString.lowercased())
                #expect(body["text"] as? String == "Question")
            }
            if request.action == "replace" {
                keys.append("revision")
                #expect(body["revision"] as? Int == 7)
            }
            #expect(Set(body.keys) == Set(keys))
        }
        #expect(throws: (any Error).self) {
            try JSONEncoder().encode(ExtensionConversationRequest.replace(intent, operation: id, text: "Q", revision: 0))
        }
    }

    @Test func managerResponsesFailClosed() throws {
        func decode(_ json: String) throws -> ExtensionConversationReply {
            try JSONDecoder().decode(ExtensionConversationReply.self, from: Data(json.utf8))
        }
        for json in [
            #"{"status":"active","revision":1}"#,
            #"{"status":"archived","revision":1,"conversation":{"mid":"box","sid":""}}"#,
            #"{"status":"invalidated","revision":0}"#,
            #"{"status":"unbound","revision":-1}"#,
            #"{"status":"future","revision":1}"#,
            #"{"status":"active","revision":1,"conversation":{"mid":"box","sid":"s"},"space_id":""}"#
        ] {
            #expect(throws: (any Error).self) { try decode(json) }
        }
        #expect(try !decode(#"{"status":"unbound","revision":0}"#).startAvailable)
        let changed = try decode(#"{"status":"invalidated","revision":3,"start_available":true}"#)
        #expect(changed.startAvailable && changed.revision == 3)
        let active = try decode(#"{"status":"active","revision":1,"conversation":{"mid":"box","sid":"s"},"turn_id":"op","space_id":"notes"}"#)
        #expect(active.turnID == "op" && active.spaceID == "notes")
        let receipt = try JSONDecoder().decode(ExtensionConversationReceipt.self, from: Data(
            #"{"operation_id":"op","state":"done","session":{"machine_id":"box","session_id":"s","space":"notes","space_id":"tool"}}"#.utf8))
        #expect(receipt.operationID == active.turnID && receipt.session?.space == active.spaceID)
        #expect(receipt.session?.machineID == active.conversation?.mid && receipt.session?.sessionID == active.conversation?.sid)
    }
}
