import Foundation
import PersonaWire

/// Shared wire constants and types for Conversation Topics (`server/internal/assistantwire/conversation_topics.go`).
nonisolated enum ConversationTopicsWire {
    static let feature = "conversation_topics"
}

/// Whether the connected default manager can persist and serve Conversation Topics boards.
nonisolated enum ConversationTopicsCapability: Codable, Hashable, Sendable {
    case available
    case unavailable
    case unknown(String)

    init(rawValue: String) {
        switch rawValue {
        case "available": self = .available
        case "unavailable": self = .unavailable
        default: self = .unknown(rawValue)
        }
    }

    var rawValue: String {
        switch self {
        case .available: "available"
        case .unavailable: "unavailable"
        case .unknown(let raw): raw
        }
    }

    init(from decoder: Decoder) throws {
        self.init(rawValue: try decoder.singleValueContainer().decode(String.self))
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}

/// Owner-visible discussion lifecycle of one topic.
nonisolated enum ConversationTopicStatus: Codable, Hashable, Sendable {
    case needsAction
    case handedOff
    case resolved
    case unknown(String)

    init(rawValue: String) {
        switch rawValue {
        case "needs_action": self = .needsAction
        case "handed_off": self = .handedOff
        case "resolved": self = .resolved
        default: self = .unknown(rawValue)
        }
    }

    var rawValue: String {
        switch self {
        case .needsAction: "needs_action"
        case .handedOff: "handed_off"
        case .resolved: "resolved"
        case .unknown(let raw): raw
        }
    }

    init(from decoder: Decoder) throws {
        self.init(rawValue: try decoder.singleValueContainer().decode(String.self))
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}

/// Honest coverage freshness of a review board; never implies archive safety.
nonisolated enum ConversationTopicFreshness: Codable, Hashable, Sendable {
    case fresh
    case stale
    case incomplete
    case error
    case unavailable
    case unknown
    case other(String)

    init(rawValue: String) {
        switch rawValue {
        case "fresh": self = .fresh
        case "stale": self = .stale
        case "incomplete": self = .incomplete
        case "error": self = .error
        case "unavailable": self = .unavailable
        case "unknown": self = .unknown
        default: self = .other(rawValue)
        }
    }

    var rawValue: String {
        switch self {
        case .fresh: "fresh"
        case .stale: "stale"
        case .incomplete: "incomplete"
        case .error: "error"
        case .unavailable: "unavailable"
        case .unknown: "unknown"
        case .other(let raw): raw
        }
    }

    init(from decoder: Decoder) throws {
        self.init(rawValue: try decoder.singleValueContainer().decode(String.self))
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}

/// Whether a topic's source message can be jumped to in the conversation transcript.
nonisolated enum ConversationTopicSourceState: Codable, Hashable, Sendable {
    case available
    case missing
    case unknown
    case other(String)

    init(rawValue: String) {
        switch rawValue {
        case "available": self = .available
        case "missing": self = .missing
        case "unknown": self = .unknown
        default: self = .other(rawValue)
        }
    }

    var rawValue: String {
        switch self {
        case .available: "available"
        case .missing: "missing"
        case .unknown: "unknown"
        case .other(let raw): raw
        }
    }

    init(from decoder: Decoder) throws {
        self.init(rawValue: try decoder.singleValueContainer().decode(String.self))
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}

/// Whether a linked to-do's canonical projection is available.
nonisolated enum ConversationTopicTodoState: Codable, Hashable, Sendable {
    case available
    case missing
    case unavailable
    case unknown(String)

    init(rawValue: String) {
        switch rawValue {
        case "available": self = .available
        case "missing": self = .missing
        case "unavailable": self = .unavailable
        default: self = .unknown(rawValue)
        }
    }

    var rawValue: String {
        switch self {
        case .available: "available"
        case .missing: "missing"
        case .unavailable: "unavailable"
        case .unknown(let raw): raw
        }
    }

    init(from decoder: Decoder) throws {
        self.init(rawValue: try decoder.singleValueContainer().decode(String.self))
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}

/// Localized labels supplied by the manager; state tokens remain stable.
nonisolated struct ConversationTopicLabels: Codable, Hashable, Sendable {
    var needsAction: String = ""
    var handedOff: String = ""
    var resolved: String = ""
    var fresh: String = ""
    var stale: String = ""
    var incomplete: String = ""
    var error: String = ""
    var unknown: String = ""
    var unavailable: String = ""
    var pendingDelivery: String = ""

    enum CodingKeys: String, CodingKey {
        case needsAction = "needs_action"
        case handedOff = "handed_off"
        case resolved, fresh, stale, incomplete, error, unknown, unavailable
        case pendingDelivery = "pending_delivery"
    }

    init(
        needsAction: String = "",
        handedOff: String = "",
        resolved: String = "",
        fresh: String = "",
        stale: String = "",
        incomplete: String = "",
        error: String = "",
        unknown: String = "",
        unavailable: String = "",
        pendingDelivery: String = ""
    ) {
        self.needsAction = needsAction
        self.handedOff = handedOff
        self.resolved = resolved
        self.fresh = fresh
        self.stale = stale
        self.incomplete = incomplete
        self.error = error
        self.unknown = unknown
        self.unavailable = unavailable
        self.pendingDelivery = pendingDelivery
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        needsAction = try c.decodeIfPresent(String.self, forKey: .needsAction) ?? ""
        handedOff = try c.decodeIfPresent(String.self, forKey: .handedOff) ?? ""
        resolved = try c.decodeIfPresent(String.self, forKey: .resolved) ?? ""
        fresh = try c.decodeIfPresent(String.self, forKey: .fresh) ?? ""
        stale = try c.decodeIfPresent(String.self, forKey: .stale) ?? ""
        incomplete = try c.decodeIfPresent(String.self, forKey: .incomplete) ?? ""
        error = try c.decodeIfPresent(String.self, forKey: .error) ?? ""
        unknown = try c.decodeIfPresent(String.self, forKey: .unknown) ?? ""
        unavailable = try c.decodeIfPresent(String.self, forKey: .unavailable) ?? ""
        pendingDelivery = try c.decodeIfPresent(String.self, forKey: .pendingDelivery) ?? ""
    }
}

/// Authoritative counts of live, non-deleted topics computed by the manager.
nonisolated struct ConversationTopicCounts: Codable, Hashable, Sendable {
    var needsAction: Int = 0
    var handedOff: Int = 0
    var resolved: Int = 0
    var total: Int = 0

    enum CodingKeys: String, CodingKey {
        case needsAction = "needs_action"
        case handedOff = "handed_off"
        case resolved, total
    }

    init(needsAction: Int = 0, handedOff: Int = 0, resolved: Int = 0, total: Int = 0) {
        self.needsAction = needsAction
        self.handedOff = handedOff
        self.resolved = resolved
        self.total = total
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        needsAction = try c.decodeIfPresent(Int.self, forKey: .needsAction) ?? 0
        handedOff = try c.decodeIfPresent(Int.self, forKey: .handedOff) ?? 0
        resolved = try c.decodeIfPresent(Int.self, forKey: .resolved) ?? 0
        total = try c.decodeIfPresent(Int.self, forKey: .total) ?? 0
    }
}

/// Canonical linked to-do projection carried alongside a topic without altering discussion state.
nonisolated struct ConversationTopicTodoProjection: Codable, Hashable, Sendable {
    var state: ConversationTopicTodoState = .unavailable
    var summary: TodoSummary?

    enum CodingKeys: String, CodingKey { case state, summary }

    init(state: ConversationTopicTodoState = .unavailable, summary: TodoSummary? = nil) {
        self.state = state
        self.summary = summary
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        state = try c.decodeIfPresent(ConversationTopicTodoState.self, forKey: .state) ?? .unavailable
        summary = try c.decodeIfPresent(TodoSummary.self, forKey: .summary)
    }
}

/// One live topic on a logical conversation's review board.
nonisolated struct ConversationTopic: Codable, Hashable, Identifiable, Sendable {
    var id: String
    var title: String
    var status: ConversationTopicStatus
    var resolution: String = ""
    var todoID: String = ""
    var targetConversationID: String = ""
    var sourceItemID: String = ""
    var sourcePath: String = ""
    var sourceState: ConversationTopicSourceState = .unknown
    var userOverride: Bool = false
    var todo: ConversationTopicTodoProjection?
    var updatedAt: String = ""

    enum CodingKeys: String, CodingKey {
        case id, title, status, resolution, todo
        case todoID = "todo_id"
        case targetConversationID = "target_conversation_id"
        case sourceItemID = "source_item_id"
        case sourcePath = "source_path"
        case sourceState = "source_state"
        case userOverride = "user_override"
        case updatedAt = "updated_at"
    }

    init(
        id: String,
        title: String,
        status: ConversationTopicStatus,
        resolution: String = "",
        todoID: String = "",
        targetConversationID: String = "",
        sourceItemID: String = "",
        sourcePath: String = "",
        sourceState: ConversationTopicSourceState = .unknown,
        userOverride: Bool = false,
        todo: ConversationTopicTodoProjection? = nil,
        updatedAt: String = ""
    ) {
        self.id = id
        self.title = title
        self.status = status
        self.resolution = resolution
        self.todoID = todoID
        self.targetConversationID = targetConversationID
        self.sourceItemID = sourceItemID
        self.sourcePath = sourcePath
        self.sourceState = sourceState
        self.userOverride = userOverride
        self.todo = todo
        self.updatedAt = updatedAt
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(String.self, forKey: .id) ?? ""
        title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
        status = try c.decodeIfPresent(ConversationTopicStatus.self, forKey: .status) ?? .unknown("")
        resolution = try c.decodeIfPresent(String.self, forKey: .resolution) ?? ""
        todoID = try c.decodeIfPresent(String.self, forKey: .todoID) ?? ""
        targetConversationID = try c.decodeIfPresent(String.self, forKey: .targetConversationID) ?? ""
        sourceItemID = try c.decodeIfPresent(String.self, forKey: .sourceItemID) ?? ""
        sourcePath = try c.decodeIfPresent(String.self, forKey: .sourcePath) ?? ""
        sourceState = try c.decodeIfPresent(ConversationTopicSourceState.self, forKey: .sourceState) ?? .unknown
        userOverride = try c.decodeIfPresent(Bool.self, forKey: .userOverride) ?? false
        todo = try c.decodeIfPresent(ConversationTopicTodoProjection.self, forKey: .todo)
        updatedAt = try c.decodeIfPresent(String.self, forKey: .updatedAt) ?? ""
    }
}

/// Authoritative review board for one public logical conversation.
nonisolated struct ConversationTopicBoard: Codable, Hashable, Sendable {
    var logicalConversationID: String = ""
    var goal: String = ""
    var version: Int64 = 0
    var coveredThroughItemID: String = ""
    var freshness: ConversationTopicFreshness = .unknown
    var lastError: String = ""
    var persistent: Bool = false
    var updatedAt: String = ""
    var counts: ConversationTopicCounts = ConversationTopicCounts()
    var topics: [ConversationTopic] = []

    enum CodingKeys: String, CodingKey {
        case logicalConversationID = "logical_conversation_id"
        case goal, version, freshness, persistent, counts, topics
        case coveredThroughItemID = "covered_through_item_id"
        case lastError = "last_error"
        case updatedAt = "updated_at"
    }

    init(
        logicalConversationID: String = "",
        goal: String = "",
        version: Int64 = 0,
        coveredThroughItemID: String = "",
        freshness: ConversationTopicFreshness = .unknown,
        lastError: String = "",
        persistent: Bool = false,
        updatedAt: String = "",
        counts: ConversationTopicCounts = ConversationTopicCounts(),
        topics: [ConversationTopic] = []
    ) {
        self.logicalConversationID = logicalConversationID
        self.goal = goal
        self.version = version
        self.coveredThroughItemID = coveredThroughItemID
        self.freshness = freshness
        self.lastError = lastError
        self.persistent = persistent
        self.updatedAt = updatedAt
        self.counts = counts
        self.topics = topics
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        logicalConversationID = try c.decodeIfPresent(String.self, forKey: .logicalConversationID) ?? ""
        goal = try c.decodeIfPresent(String.self, forKey: .goal) ?? ""
        version = try c.decodeIfPresent(Int64.self, forKey: .version) ?? 0
        coveredThroughItemID = try c.decodeIfPresent(String.self, forKey: .coveredThroughItemID) ?? ""
        freshness = try c.decodeIfPresent(ConversationTopicFreshness.self, forKey: .freshness) ?? .unknown
        lastError = try c.decodeIfPresent(String.self, forKey: .lastError) ?? ""
        persistent = try c.decodeIfPresent(Bool.self, forKey: .persistent) ?? false
        updatedAt = try c.decodeIfPresent(String.self, forKey: .updatedAt) ?? ""
        counts = try c.decodeIfPresent(ConversationTopicCounts.self, forKey: .counts) ?? ConversationTopicCounts()
        topics = try c.decodeIfPresent([ConversationTopic].self, forKey: .topics) ?? []
    }

    /// True when the board carries substantive topics, a goal, or an explicit incomplete/error state.
    var hasSubstantivePresence: Bool {
        counts.total > 0 ||
            !topics.isEmpty ||
            !goal.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ||
            freshness == .error ||
            freshness == .incomplete
    }

    func groupedTopics() -> GroupedConversationTopics {
        var needsAction: [ConversationTopic] = []
        var handedOff: [ConversationTopic] = []
        var resolved: [ConversationTopic] = []
        var other: [ConversationTopic] = []
        for topic in topics {
            switch topic.status {
            case .needsAction: needsAction.append(topic)
            case .handedOff: handedOff.append(topic)
            case .resolved: resolved.append(topic)
            case .unknown: other.append(topic)
            }
        }
        return GroupedConversationTopics(needsAction: needsAction, handedOff: handedOff, resolved: resolved, other: other)
    }
}

/// Response for GET / POST items / PATCH items on Conversation Topics.
nonisolated struct ConversationTopicsRead: Codable, Hashable, Sendable {
    var capability: ConversationTopicsCapability = .unavailable
    var board: ConversationTopicBoard?
    var labels: ConversationTopicLabels = ConversationTopicLabels()

    enum CodingKeys: String, CodingKey { case capability, board, labels }

    init(
        capability: ConversationTopicsCapability = .unavailable,
        board: ConversationTopicBoard? = nil,
        labels: ConversationTopicLabels = ConversationTopicLabels()
    ) {
        self.capability = capability
        self.board = board
        self.labels = labels
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        capability = try c.decodeIfPresent(ConversationTopicsCapability.self, forKey: .capability) ?? .unavailable
        board = try c.decodeIfPresent(ConversationTopicBoard.self, forKey: .board)
        labels = try c.decodeIfPresent(ConversationTopicLabels.self, forKey: .labels) ?? ConversationTopicLabels()
    }
}

/// Grouped live topics in display priority order.
nonisolated struct GroupedConversationTopics: Equatable, Sendable {
    var needsAction: [ConversationTopic] = []
    var handedOff: [ConversationTopic] = []
    var resolved: [ConversationTopic] = []
    var other: [ConversationTopic] = []
}

/// Lightweight outer overview entry badge; hidden when empty, loading, or unavailable/unknown.
nonisolated struct ConversationTopicsBadge: Equatable, Sendable {
    var shown = false
    var needsAction = 0
    var total = 0
}

/// Owner manual addition payload (`POST /api/v1/assistant/conversations/{id}/topics/items`).
nonisolated struct ConversationTopicAddInput: Encodable, Sendable {
    var expectedVersion: Int64
    var title: String
    var status: ConversationTopicStatus
    var resolution: String?

    enum CodingKeys: String, CodingKey {
        case expectedVersion = "expected_version"
        case title, status, resolution
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(expectedVersion, forKey: .expectedVersion)
        try c.encode(title, forKey: .title)
        try c.encode(status.rawValue, forKey: .status)
        if let resolution, !resolution.isEmpty {
            try c.encode(resolution, forKey: .resolution)
        }
    }
}

/// Owner correction payload (`PATCH /api/v1/assistant/conversations/{id}/topics/items/{item_id}`).
nonisolated struct ConversationTopicPatchInput: Encodable, Sendable {
    var expectedVersion: Int64
    var title: String?
    var status: ConversationTopicStatus?
    var resolution: String?
    var deleted: Bool?

    enum CodingKeys: String, CodingKey {
        case expectedVersion = "expected_version"
        case title, status, resolution, deleted
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(expectedVersion, forKey: .expectedVersion)
        if let title { try c.encode(title, forKey: .title) }
        if let status { try c.encode(status.rawValue, forKey: .status) }
        if let resolution { try c.encode(resolution, forKey: .resolution) }
        if let deleted { try c.encode(deleted, forKey: .deleted) }
    }
}

extension APIClient {
    private static func topicSegment(_ raw: String) -> String {
        HubPath.segment(raw)
    }

    /// Reads one logical conversation's review board; old-hub 404 and 503 map to unavailable, never zero counts.
    func conversationTopics(conversation: String) async throws -> ConversationTopicsRead {
        do {
            return try await getDecodedOffMain(
                "/api/v1/assistant/conversations/\(Self.topicSegment(conversation))/topics",
                as: ConversationTopicsRead.self
            )
        } catch let error as APIError {
            let code = error.code?.trimmingCharacters(in: .whitespacesAndNewlines)
            if error.status == 503 || (error.status == 404 && code?.isEmpty != false) {
                return ConversationTopicsRead(capability: .unavailable, board: nil, labels: ConversationTopicLabels())
            }
            throw error
        }
    }

    /// Schedules an asynchronous incremental organization pass (`POST …/topics/refresh`, 202 Accepted).
    func refreshConversationTopics(conversation: String) async throws {
        _ = try await post(
            "/api/v1/assistant/conversations/\(Self.topicSegment(conversation))/topics/refresh",
            body: [String: String]()
        )
    }

    /// Adds an owner-authored topic synchronously without a model call (`POST …/topics/items`).
    func addConversationTopic(conversation: String, input: ConversationTopicAddInput) async throws -> ConversationTopicsRead {
        let data = try await request(
            "POST",
            "/api/v1/assistant/conversations/\(Self.topicSegment(conversation))/topics/items",
            body: input
        )
        return try JSON.decoder.decode(ConversationTopicsRead.self, from: data)
    }

    /// Applies an owner correction or deletion tombstone synchronously (`PATCH …/topics/items/{item_id}`).
    func patchConversationTopic(
        conversation: String,
        itemID: String,
        input: ConversationTopicPatchInput
    ) async throws -> ConversationTopicsRead {
        let data = try await request(
            "PATCH",
            "/api/v1/assistant/conversations/\(Self.topicSegment(conversation))/topics/items/\(Self.topicSegment(itemID))",
            body: input
        )
        return try JSON.decoder.decode(ConversationTopicsRead.self, from: data)
    }
}
