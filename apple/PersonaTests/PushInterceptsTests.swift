import Foundation
import Testing
@testable import Persona
import PersonaWire

@MainActor
struct PushInterceptsTests {
    private func decode<T: Decodable>(_ json: [String: Any]) -> T {
        try! JSON.decoder.decode(T.self, from: JSONSerialization.data(withJSONObject: json))
    }

    private func record(_ at: String, level: String = "P1", reason: String = "ln_p1_held", title: String? = nil,
                        body: String? = nil, related: String? = nil, also: [String]? = nil,
                        todo: String? = nil, machine: String? = nil, session: String? = nil, url: String? = nil) -> PushIntercept {
        var json: [String: Any] = ["at": at, "level": level, "reason": reason]
        if let title { json["title"] = title }
        if let body { json["body"] = body }
        if let related { json["related_key"] = related }
        if let also { json["also"] = also }
        if let todo { json["todo_id"] = todo }
        if let machine { json["machine_id"] = machine }
        if let session { json["session_id"] = session }
        if let url { json["url"] = url }
        return decode(json)
    }

    @Test func destinationsAreTypedOrBoundedLegacyOnly() {
        let known: Set<String> = ["todo_1"]
        #expect(PushInterceptsLogic.destination(record("2026-11-14T02:00:00Z", todo: "todo_1"), knownTodoIDs: known) == .todo("todo_1"))
        #expect(PushInterceptsLogic.destination(record("2026-11-14T02:00:00Z", machine: "mac", session: "s1"), knownTodoIDs: known) ==
            .session(group: "", machineID: "mac", sessionID: "s1"))
        #expect(PushInterceptsLogic.destination(record("2026-11-14T02:00:00Z", related: "todo:todo_1@2026-11-14T00:00:00Z"), knownTodoIDs: known) == .todo("todo_1"))
        #expect(PushInterceptsLogic.destination(record("2026-11-14T02:00:00Z", related: "https://example.com/pull/1"), knownTodoIDs: known) ==
            .url(URL(string: "https://example.com/pull/1")!))
        for item in [
            record("2026-11-14T02:00:00Z", todo: "missing"),
            record("2026-11-14T02:00:00Z", related: "session-id-only"),
            record("2026-11-14T02:00:00Z", related: "ix:request-1"),
            record("2026-11-14T02:00:00Z", related: "notify:assistant/ext/id"),
            record("2026-11-14T02:00:00Z", related: "javascript:alert(1)"),
            record("2026-11-14T02:00:00Z", machine: "mac"),
        ] {
            #expect(PushInterceptsLogic.destination(item, knownTodoIDs: known) == nil)
        }
    }

    // Settings › Notifications › Low-Distraction Mode (#8157): the switch sends the choice and shows what the hub answered.
    @Test func settingsSwitchPutsTheChoiceAndReadsTheHubsAnswer() async throws {
        let hub = FakeHub()
        hub.on("PUT", "/api/v1/push/grading", json: #"{"enabled":true}"#)
        let saved = try await hub.client.setPushLnMode(true)
        #expect(saved.enabled)
        let body = try JSONSerialization.jsonObject(with: try #require(hub.sent("PUT", "/api/v1/push/grading").last?.body)) as? [String: Any]
        #expect(body?["enabled"] as? Bool == true)
    }
}
