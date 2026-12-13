import Foundation
import LoomCore
import XCTest
@testable import PersonaMacLoom

final class ConversationSidebarTests: XCTestCase {
    func testModeDeterminesRequestAndImmediatelyRestoresClassicProjection() throws {
        XCTAssertEqual(ConversationSidebar.treePath(expandingConversations: false), "/api/v1/assistant/directions/tree")
        XCTAssertEqual(ConversationSidebar.treePath(expandingConversations: true), "/api/v1/assistant/directions/tree?conversation_homes=1")
        let classic = try value(#"{"directions":[{"id":"main","secretary":true},{"id":"pinned","tasks":[{"id":"classic"}]}]}"#)
        let expanded = try value(#"{"directions":[{"id":"main","secretary":true,"running":true,"tasks":[{"id":"main-task"}]},{"id":"pinned","tasks":[{"id":"expanded"}]}],"conversations":[{"id":"ordinary","tasks":[{"id":"ordinary-task"}]}]}"#)
        let ordinary = try value(#"{"session_id":"ordinary","assistant":true}"#)
        let on = fields(project(classic: classic, expanded: expanded, enabled: true, sessions: [ordinary]))
        XCTAssertEqual(fields(on["main"])["running"], .bool(true))
        XCTAssertEqual(rows(fields(on["main"])["tasks"]).map { $0["id"] }, [.string("main-task")])
        XCTAssertEqual(rows(rows(on["recent"]).first?["tasks"]).map { $0["id"] }, [.string("ordinary-task")])
        XCTAssertEqual(rows(rows(on["directions"]).first?["tasks"]).map { $0["id"] }, [.string("expanded")])
        XCTAssertEqual(rows(on["pinned"]), [])
        let off = fields(project(classic: classic, expanded: expanded, enabled: false, sessions: [ordinary]))
        XCTAssertEqual(off["main"], .null)
        XCTAssertEqual(rows(off["recent"]), [])
        XCTAssertEqual(rows(rows(off["directions"]).first?["tasks"]).map { $0["id"] }, [.string("classic")])
        XCTAssertEqual(rows(off["pinned"]), [])
    }

    func testAnOlderTreeKeepsPinnedAndOmitsMissingConversationHomes() throws {
        let legacy = try value(#"{"directions":[{"id":"main","secretary":true},{"id":"outside","external":true,"machine_id":"box","session_id":"work","running":false,"counts":{"working":1},"tasks":[{"id":"keep"}],"sessions":[{"machine_id":"box","session_id":"chat","state":"working","assistant":true}]}]}"#)
        XCTAssertTrue(ConversationSidebar.isTree(legacy))
        XCTAssertFalse(ConversationSidebar.isTree(.record([:])))
        let projection = fields(project(classic: legacy, expanded: legacy, enabled: true))
        XCTAssertEqual(rows(projection["recent"]), [])
        XCTAssertEqual(rows(projection["pinned"]), [])
        let direction = try XCTUnwrap(rows(projection["directions"]).first)
        XCTAssertEqual(direction["path"], .string("/s/box/work"))
        XCTAssertEqual(direction["running"], .bool(false))
        XCTAssertEqual(rows(direction["tasks"]).map { $0["id"] }, [.string("keep")])
        XCTAssertEqual(rows(direction["agents"]).map { $0["path"] }, [.string("/persona/chat")])
    }

    func testAttentionUsesScalarFallbackAndDoesNotCountUserChecksTwice() throws {
        let main = try value(#"{"directions":[{"id":"main","secretary":true,"counts":{"needs_you":3,"stuck":1,"review":3,"user_check":2}}]}"#)
        let chat = try value(#"{"session_id":"main","assistant":true,"pending_interactions":2}"#)
        let node = fields(fields(project(expanded: main, enabled: true, sessions: [chat]))["main"])
        XCTAssertEqual(node["needsYou"], .int(3))
        XCTAssertEqual(node["stuck"], .int(1))
        XCTAssertEqual(node["review"], .int(1))
        XCTAssertEqual(node["userCheck"], .int(2))
    }

    func testRecentKeepsRunningAndSelectedChatsAndSeparatesSingleAgentRoute() throws {
        let tree = try value(#"{"directions":[{"id":"main","secretary":true},{"id":"pinned"}],"conversations":[{"id":"active","running":true,"tasks":[{"id":"task","agents":[{"machine_id":"node","session_id":"agent/one"}]}]}]}"#)
        let ordinary = (1...7).map { n in
            Value.record(["session_id": .string("chat-\(n)"), "assistant": .bool(true),
                          "updated_at": .string("2026-01-0\(n)T11:49:02.123Z")])
        }
        let other = ["active", "main", "pinned", "background"].map { id in
            Value.record(["session_id": .string(id), "assistant": .bool(true)])
        }
        let assistant = try value(#"{"background_supervisor":"background"}"#)
        let recent = rows(fields(project(expanded: tree, enabled: true, sessions: ordinary + other,
                                         current: "chat-1", assistant: assistant))["recent"])
        XCTAssertEqual(recent.compactMap { $0["id"]?.asString }, ["chat-7", "chat-6", "chat-5", "chat-4", "chat-3", "chat-1", "active"])
        let task = try XCTUnwrap(rows(recent.last?["tasks"]).first)
        XCTAssertEqual(task["path"], .string("/todos/task"))
        XCTAssertEqual(rows(task["agents"]).map { $0["path"] }, [.string("/s/node/agent%2Fone")])
    }

    func testManagerRosterKeepsOlderRunningChatAbsentFromTheMachineList() throws {
        let tree = try value(#"{"directions":[{"id":"main","secretary":true}],"conversations":[{"id":"older","name":"Old title","running":true,"tasks":[{"id":"work"}]},{"id":"archived","running":true},{"id":"scheduled","running":true}]}"#)
        let newer = (1...6).map { day in
            Value.record(["session_id": .string("chat-\(day)"), "assistant": .bool(true),
                          "updated_at": .string("2026-01-0\(day)T11:49:02Z")])
        }
        let older = try value(#"{"session_id":"older","assistant":true,"title":"Reading list","state":"idle"}"#)
        let archived = try value(#"{"session_id":"archived","assistant":true,"archived":true}"#)
        let scheduled = try value(#"{"session_id":"scheduled","assistant":true,"origin":"task"}"#)
        let enrichment = try value(#"{"session_id":"chat-6","assistant":true,"machine_id":"hub","manager":"default","title":"Old live title","state":"working"}"#)
        let otherManager = try value(#"{"session_id":"other","assistant":true,"machine_id":"remote","manager":"other","state":"working"}"#)
        let metadata = Value.record(["machine_id": .string("hub"), "manager": .string("default"),
                                     "conversations": .list(newer + [older, archived, scheduled])])
        let recent = rows(fields(project(expanded: tree, enabled: true, sessions: [enrichment, otherManager], assistant: metadata))["recent"])
        XCTAssertEqual(recent.compactMap { $0["id"]?.asString }, ["chat-6", "chat-5", "chat-4", "chat-3", "chat-2", "older"])
        XCTAssertEqual(recent.first?["running"], .bool(true))
        XCTAssertNotEqual(recent.first?["title"], .string("Old live title"))
        XCTAssertEqual(recent.last?["title"], .string("Reading list"))
        XCTAssertEqual(rows(recent.last?["tasks"]).first?["id"], .string("work"))
        let fallback = ConversationSidebar.AssistantRoster(metadata).conversation("older")
        XCTAssertEqual(fields(fallback)["machine_id"], .string("hub"))
    }

    func testOrdinaryPinsSeparateFromDirectionsWorkWithConversationTreeOffAndRespectCapability() throws {
        let classic = try value(#"{"directions":[{"id":"main","secretary":true},{"id":"lead","name":"Product","tasks":[{"id":"dir-task"}]}]}"#)
        let expanded = try value(#"{"directions":[{"id":"main","secretary":true},{"id":"lead","name":"Product","tasks":[{"id":"dir-task"}]}],"conversations":[{"id":"pin-a","running":true,"tasks":[{"id":"pin-task"}]}]}"#)
        let conversations = [
            try value(#"{"session_id":"main","assistant":true,"title":"Main"}"#),
            try value(#"{"session_id":"lead","assistant":true,"title":"Lead chat"}"#),
            try value(#"{"session_id":"bg","assistant":true,"title":"Background"}"#),
            try value(#"{"session_id":"pin-a","assistant":true,"title":"Pinned A","updated_at":"2026-01-01T10:00:00Z"}"#),
            try value(#"{"session_id":"pin-b","assistant":true,"title":"Pinned B","updated_at":"2026-01-02T10:00:00Z"}"#),
            try value(#"{"session_id":"recent-1","assistant":true,"title":"Recent 1","updated_at":"2026-01-03T10:00:00Z"}"#),
        ]
        // Roster includes conflicting pin entries for main, background_supervisor, and active direction:
        // only ordinary chats pin-b then pin-a (server pin order) survive into `pinned`.
        let supportedRoster = Value.record([
            "machine_id": .string("hub"),
            "main": .string("main"),
            "background_supervisor": .string("bg"),
            "leaders": .list([.string("lead")]),
            "conversation_pins_supported": .bool(true),
            "pinned_conversations": .list([
                .record(["conversation_id": .string("main"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("bg"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("lead"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("pin-b"), "machine_id": .string("hub")]),
                .record(["conversation_id": .string("pin-a"), "machine_id": .string("hub")]),
            ]),
            "conversations": .list(conversations),
        ])

        // Conversation tree OFF: ordinary pins still project from roster (without tree task children),
        // separate from directions.
        let treeOff = fields(project(classic: classic, expanded: expanded, enabled: false, assistant: supportedRoster))
        XCTAssertEqual(rows(treeOff["directions"]).compactMap { $0["id"]?.asString }, ["lead"])
        XCTAssertEqual(rows(treeOff["pinned"]).compactMap { $0["id"]?.asString }, ["pin-b", "pin-a"])
        XCTAssertEqual(rows(treeOff["pinned"]).compactMap { $0["title"]?.asString }, ["Pinned B", "Pinned A"])
        XCTAssertEqual(rows(rows(treeOff["pinned"]).last?["tasks"]), [])
        XCTAssertEqual(rows(treeOff["recent"]), [])

        // Conversation tree ON: ordinary pins stay in `pinned`, expand conversation-home tasks,
        // and never duplicate into `recent`.
        let treeOn = fields(project(classic: classic, expanded: expanded, enabled: true, assistant: supportedRoster))
        XCTAssertEqual(rows(treeOn["directions"]).compactMap { $0["id"]?.asString }, ["lead"])
        XCTAssertEqual(rows(treeOn["pinned"]).compactMap { $0["id"]?.asString }, ["pin-b", "pin-a"])
        XCTAssertEqual(rows(rows(treeOn["pinned"]).last?["tasks"]).map { $0["id"] }, [.string("pin-task")])
        XCTAssertEqual(rows(treeOn["recent"]).compactMap { $0["id"]?.asString }, ["recent-1"])

        // No direction tree at all (e.g. tree 404 or before load): ordinary pins still project.
        let treeNil = fields(project(classic: nil, expanded: nil, enabled: false, assistant: supportedRoster))
        XCTAssertEqual(rows(treeNil["directions"]), [])
        XCTAssertEqual(rows(treeNil["pinned"]).compactMap { $0["id"]?.asString }, ["pin-b", "pin-a"])

        // Unsupported hub/manager (`conversation_pins_supported` omitted or false): `pinned` is hidden,
        // directions stay intact, and chats stay in `recent`.
        let unsupportedRoster = Value.record([
            "machine_id": .string("hub"),
            "main": .string("main"),
            "background_supervisor": .string("bg"),
            "leaders": .list([.string("lead")]),
            "conversation_pins_supported": .bool(false),
            "pinned_conversations": .list([
                .record(["conversation_id": .string("pin-b"), "machine_id": .string("hub")]),
            ]),
            "conversations": .list(conversations),
        ])
        let legacy = fields(project(classic: classic, expanded: expanded, enabled: true, assistant: unsupportedRoster))
        XCTAssertEqual(rows(legacy["directions"]).compactMap { $0["id"]?.asString }, ["lead"])
        XCTAssertEqual(rows(legacy["pinned"]), [])
        XCTAssertEqual(rows(legacy["recent"]).compactMap { $0["id"]?.asString }, ["recent-1", "pin-b", "pin-a"])
    }

    private func value(_ json: String) throws -> Value { try ValueJSON.value(data: Data(json.utf8)) }

    private func fields(_ value: Value?) -> LoomRecord {
        guard case .record(let record) = value else { return [:] }
        return record
    }

    private func rows(_ value: Value?) -> [LoomRecord] { (value?.asList ?? []).map { fields($0) } }

    private func project(classic: Value? = nil, expanded: Value?, enabled: Bool, sessions: [Value] = [],
                         current: String? = nil, assistant: Value? = nil) -> Value {
        ConversationSidebar.project(classic: classic, expanded: expanded, enabled: enabled, sessions: sessions,
                                    current: current, assistant: assistant.map(ConversationSidebar.AssistantRoster.init))
    }
}
