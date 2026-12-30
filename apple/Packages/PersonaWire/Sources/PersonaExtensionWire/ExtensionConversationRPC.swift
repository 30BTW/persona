import Foundation

/// Only the manager may choose a conversation or a space. The UI supplies an intent.
public nonisolated enum ExtensionConversationRequest: Encodable, Sendable {
    case resolve(ExtensionConversationIntent)
    case send(ExtensionConversationIntent, operation: UUID, text: String)
    case replace(ExtensionConversationIntent, operation: UUID, text: String, revision: Int64)

    public var action: String {
        switch self {
        case .resolve: "resolve"
        case .send: "send"
        case .replace: "replace"
        }
    }

    private enum CodingKeys: String, CodingKey {
        case intent, text, revision, operation = "operation_id"
    }

    public func encode(to encoder: Encoder) throws {
        var fields = encoder.container(keyedBy: CodingKeys.self)
        switch self {
        case .resolve(let intent):
            try fields.encode(intent, forKey: .intent)
        case .send(let intent, let id, let text), .replace(let intent, let id, let text, _):
            try fields.encode(intent, forKey: .intent)
            try fields.encode(id.uuidString.lowercased(), forKey: .operation)
            try fields.encode(text, forKey: .text)
            if case .replace(_, _, _, let revision) = self {
                guard revision > 0 else { throw ExtensionStreamJSON.Failure.schema }
                try fields.encode(revision, forKey: .revision)
            }
        }
    }
}

/// Decoded only from the manager's binding endpoints, never from extension page effects.
public nonisolated struct ExtensionConversationReply: Decodable, Sendable, Equatable {
    public enum Status: String, Decodable, Sendable {
        case unbound, invalidated, active, archived
    }

    public struct Reference: Decodable, Sendable, Equatable {
        public let mid: String
        public let sid: String
    }

    public let status: Status
    public let revision: Int64
    public let conversation: Reference?
    public let startAvailable: Bool
    public let turnID: String?
    /// Optional host proof. Older managers expose the Assistant space only in the completed turn.
    public let spaceID: String?

    private enum CodingKeys: String, CodingKey {
        case status, revision, conversation, startAvailable = "start_available", turnID = "turn_id", spaceID = "space_id"
    }

    public init(from decoder: Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        status = try fields.decode(Status.self, forKey: .status)
        revision = try fields.decode(Int64.self, forKey: .revision)
        conversation = try fields.decodeIfPresent(Reference.self, forKey: .conversation)
        startAvailable = try fields.decodeIfPresent(Bool.self, forKey: .startAvailable) ?? false
        turnID = try fields.decodeIfPresent(String.self, forKey: .turnID)
        spaceID = fields.contains(.spaceID) ? try fields.decode(String.self, forKey: .spaceID) : nil
        guard revision > 0 || (status == .unbound && revision == 0),
              spaceID?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty != true else {
            throw ExtensionStreamJSON.Failure.schema
        }
        switch status {
        case .active, .archived:
            guard let conversation, !conversation.mid.isEmpty, !conversation.sid.isEmpty else {
                throw ExtensionStreamJSON.Failure.schema
            }
        case .unbound, .invalidated:
            guard conversation == nil else { throw ExtensionStreamJSON.Failure.schema }
        }
    }
}

public nonisolated struct ExtensionConversationReceipt: Decodable, Sendable {
    public enum State: String, Decodable, Sendable {
        case pending, queued, running, recording, done, failed, unknown
    }

    public struct Session: Decodable, Sendable {
        public let machineID: String
        public let sessionID: String
        public let space: String?

        private enum CodingKeys: String, CodingKey {
            case machineID = "machine_id", sessionID = "session_id", space
        }
    }

    public let operationID: String
    public let state: State
    public let session: Session?

    private enum CodingKeys: String, CodingKey {
        case operationID = "operation_id", state, session
    }
}
