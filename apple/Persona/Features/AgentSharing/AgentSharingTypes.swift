import Foundation
import PersonaWire

// Frozen HTTP DTOs for Agent and Assistant conversation sharing (`docs/server/agent-sharing.md`, `docs/server/assistant-sharing.md`, `spec/fixtures/agent-sharing.json`).

/// Distinguishes computer Agent sessions from Persona assistant conversations so routes never mix.
nonisolated enum AgentShareTargetKind: String, Codable, Equatable, Sendable {
    case agent
    case assistant
}

/// Mutually exclusive message selection shapes sent to preview, create, and update endpoints.
nonisolated enum AgentShareSelection: Codable, Equatable, Sendable {
    case all
    case from(String)
    case individual([String])

    enum Mode: String, Codable, CaseIterable, Identifiable, Sendable {
        case all
        case from
        case individual
        var id: String { rawValue }
    }

    var mode: Mode {
        switch self {
        case .all: .all
        case .from: .from
        case .individual: .individual
        }
    }

    private enum CodingKeys: String, CodingKey {
        case mode
        case fromMessageID = "from_message_id"
        case messageIDs = "message_ids"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let mode = try c.decode(Mode.self, forKey: .mode)
        switch mode {
        case .all:
            self = .all
        case .from:
            self = .from(try c.decode(String.self, forKey: .fromMessageID))
        case .individual:
            self = .individual(try c.decode([String].self, forKey: .messageIDs))
        }
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(mode, forKey: .mode)
        switch self {
        case .all:
            break
        case .from(let id):
            try c.encode(id, forKey: .fromMessageID)
        case .individual(let ids):
            try c.encode(ids, forKey: .messageIDs)
        }
    }
}

nonisolated struct AgentShareToolResult: Codable, Equatable, Sendable {
    var text: String
}

/// Tagged execution item attached to an assistant message when `show_tools` is enabled.
nonisolated enum AgentShareExecution: Codable, Equatable, Sendable {
    case text(String)
    case tool(toolID: String, name: String, arguments: String, results: [AgentShareToolResult])
    case agent(toolID: String, text: String)

    private enum CodingKeys: String, CodingKey {
        case kind, text, name, arguments, results
        case toolID = "tool_id"
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        let kind = try c.decode(String.self, forKey: .kind)
        switch kind {
        case "text":
            self = .text(try c.decodeIfPresent(String.self, forKey: .text) ?? "")
        case "tool":
            self = .tool(
                toolID: try c.decodeIfPresent(String.self, forKey: .toolID) ?? "",
                name: try c.decodeIfPresent(String.self, forKey: .name) ?? "",
                arguments: try c.decodeIfPresent(String.self, forKey: .arguments) ?? "",
                results: try c.decodeIfPresent([AgentShareToolResult].self, forKey: .results) ?? []
            )
        case "agent":
            self = .agent(
                toolID: try c.decodeIfPresent(String.self, forKey: .toolID) ?? "",
                text: try c.decodeIfPresent(String.self, forKey: .text) ?? ""
            )
        default:
            throw DecodingError.dataCorruptedError(forKey: .kind, in: c, debugDescription: "Unknown share execution kind")
        }
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        switch self {
        case .text(let text):
            try c.encode("text", forKey: .kind)
            try c.encode(text, forKey: .text)
        case .tool(let toolID, let name, let arguments, let results):
            try c.encode("tool", forKey: .kind)
            try c.encode(toolID, forKey: .toolID)
            try c.encode(name, forKey: .name)
            try c.encode(arguments, forKey: .arguments)
            try c.encode(results, forKey: .results)
        case .agent(let toolID, let text):
            try c.encode("agent", forKey: .kind)
            try c.encode(toolID, forKey: .toolID)
            try c.encode(text, forKey: .text)
        }
    }
}

nonisolated struct AgentSharePublicMessage: Codable, Equatable, Identifiable, Sendable {
    var messageID: String
    var role: String
    var text: String
    var execution: [AgentShareExecution]?
    var id: String { messageID }

    enum CodingKeys: String, CodingKey {
        case messageID = "message_id"
        case role, text, execution
    }
}

nonisolated struct AgentShareCatalogMessage: Codable, Equatable, Identifiable, Sendable {
    var messageID: String
    var role: String
    var text: String
    var selectable: Bool
    var id: String { messageID }

    enum CodingKeys: String, CodingKey {
        case messageID = "message_id"
        case role, text, selectable
    }
}

nonisolated struct AgentShareCatalog: Codable, Equatable, Sendable {
    var canShare: Bool
    var reason: String?
    var canIncludeFuture: Bool
    var canClaim: Bool
    var snapshotID: String?
    var snapshotVersion: String?
    var expiresAt: String?
    var complete: Bool
    var totalMessages: Int
    var omittedMessages: Int
    var omissions: [String]
    var omissionCounts: [String: Int]
    var automatedSummaryWarning: Bool
    var messages: [AgentShareCatalogMessage]
    var nextCursor: String?

    enum CodingKeys: String, CodingKey {
        case canShare = "can_share"
        case reason
        case canIncludeFuture = "can_include_future"
        case canClaim = "can_claim"
        case snapshotID = "snapshot_id"
        case snapshotVersion = "snapshot_version"
        case expiresAt = "expires_at"
        case complete
        case totalMessages = "total_messages"
        case omittedMessages = "omitted_messages"
        case omissions
        case omissionCounts = "omission_counts"
        case automatedSummaryWarning = "automated_summary_warning"
        case messages
        case nextCursor = "next_cursor"
    }

    init(canShare: Bool, reason: String? = nil, canIncludeFuture: Bool = false, canClaim: Bool = false, snapshotID: String? = nil,
         snapshotVersion: String? = nil, expiresAt: String? = nil, complete: Bool = false,
         totalMessages: Int = 0, omittedMessages: Int = 0, omissions: [String] = [],
         omissionCounts: [String: Int] = [:], automatedSummaryWarning: Bool = false,
         messages: [AgentShareCatalogMessage] = [], nextCursor: String? = nil) {
        self.canShare = canShare
        self.reason = reason
        self.canIncludeFuture = canIncludeFuture
        self.canClaim = canClaim
        self.snapshotID = snapshotID
        self.snapshotVersion = snapshotVersion
        self.expiresAt = expiresAt
        self.complete = complete
        self.totalMessages = totalMessages
        self.omittedMessages = omittedMessages
        self.omissions = omissions
        self.omissionCounts = omissionCounts
        self.automatedSummaryWarning = automatedSummaryWarning
        self.messages = messages
        self.nextCursor = nextCursor
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        canShare = try c.decode(Bool.self, forKey: .canShare)
        reason = try c.decodeIfPresent(String.self, forKey: .reason)
        canIncludeFuture = try c.decodeIfPresent(Bool.self, forKey: .canIncludeFuture) ?? false
        canClaim = try c.decodeIfPresent(Bool.self, forKey: .canClaim) ?? false
        snapshotID = try c.decodeIfPresent(String.self, forKey: .snapshotID)
        snapshotVersion = try c.decodeIfPresent(String.self, forKey: .snapshotVersion)
        expiresAt = try c.decodeIfPresent(String.self, forKey: .expiresAt)
        complete = try c.decodeIfPresent(Bool.self, forKey: .complete) ?? false
        totalMessages = try c.decodeIfPresent(Int.self, forKey: .totalMessages) ?? 0
        omittedMessages = try c.decodeIfPresent(Int.self, forKey: .omittedMessages) ?? 0
        omissions = try c.decodeIfPresent([String].self, forKey: .omissions) ?? []
        omissionCounts = try c.decodeIfPresent([String: Int].self, forKey: .omissionCounts) ?? [:]
        automatedSummaryWarning = try c.decodeIfPresent(Bool.self, forKey: .automatedSummaryWarning) ?? false
        messages = try c.decodeIfPresent([AgentShareCatalogMessage].self, forKey: .messages) ?? []
        nextCursor = try c.decodeIfPresent(String.self, forKey: .nextCursor)
    }
}

/// Sealed ownership-claim preview checkpoint returned by `GET /api/v1/sessions/{mid}/{sid}/ownership-claim`.
nonisolated struct AgentShareOwnershipClaimPreview: Codable, Equatable, Sendable {
    var verificationID: String
    var verificationVersion: String
    var incarnation: String
    var sourceKind: String
    var complete: Bool
    var messageCount: Int
    var preview: [AgentSharePublicMessage]
    var nextCursor: String?
    var expiresAt: String

    enum CodingKeys: String, CodingKey {
        case verificationID = "verification_id"
        case verificationVersion = "verification_version"
        case incarnation
        case sourceKind = "source_kind"
        case complete
        case messageCount = "message_count"
        case preview
        case nextCursor = "next_cursor"
        case expiresAt = "expires_at"
    }

    init(
        verificationID: String,
        verificationVersion: String,
        incarnation: String,
        sourceKind: String,
        complete: Bool,
        messageCount: Int,
        preview: [AgentSharePublicMessage],
        nextCursor: String? = nil,
        expiresAt: String
    ) {
        self.verificationID = verificationID
        self.verificationVersion = verificationVersion
        self.incarnation = incarnation
        self.sourceKind = sourceKind
        self.complete = complete
        self.messageCount = messageCount
        self.preview = preview
        self.nextCursor = nextCursor
        self.expiresAt = expiresAt
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        verificationID = try c.decode(String.self, forKey: .verificationID)
        verificationVersion = try c.decode(String.self, forKey: .verificationVersion)
        incarnation = try c.decodeIfPresent(String.self, forKey: .incarnation) ?? ""
        sourceKind = try c.decodeIfPresent(String.self, forKey: .sourceKind) ?? ""
        complete = try c.decodeIfPresent(Bool.self, forKey: .complete) ?? false
        messageCount = try c.decodeIfPresent(Int.self, forKey: .messageCount) ?? 0
        preview = try c.decodeIfPresent([AgentSharePublicMessage].self, forKey: .preview) ?? []
        nextCursor = try c.decodeIfPresent(String.self, forKey: .nextCursor)
        expiresAt = try c.decode(String.self, forKey: .expiresAt)
    }
}

/// Ownership confirmation result returned by `POST /api/v1/sessions/{mid}/{sid}/ownership-claim`.
nonisolated struct AgentShareOwnershipClaimResult: Codable, Equatable, Sendable {
    var ownerSubject: String
    var ownerRevision: Int64
    var incarnation: String
    var auditID: String

    enum CodingKeys: String, CodingKey {
        case ownerSubject = "owner_subject"
        case ownerRevision = "owner_revision"
        case incarnation
        case auditID = "audit_id"
    }
}

nonisolated struct AgentShareSelectionSummary: Codable, Equatable, Sendable {
    var mode: AgentShareSelection.Mode
    var count: Int
}

nonisolated struct AgentShareMetadata: Codable, Equatable, Identifiable, Sendable {
    enum Status: String, Codable, Equatable, Sendable { case active, revoked, expired }
    enum PublicationStatus: String, Codable, Equatable, Sendable { case frozen, live, paused }

    var shareID: String
    var revision: Int64
    var contentVersion: Int64
    var selection: AgentShareSelectionSummary
    var includeFuture: Bool
    var showTools: Bool
    var createdAt: String
    var updatedAt: String
    var expiresAt: String
    var status: Status
    var publicationStatus: PublicationStatus
    var pauseReason: String?
    var id: String { shareID }

    enum CodingKeys: String, CodingKey {
        case shareID = "share_id"
        case revision
        case contentVersion = "content_version"
        case selection
        case includeFuture = "include_future"
        case showTools = "show_tools"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
        case expiresAt = "expires_at"
        case status
        case publicationStatus = "publication_status"
        case pauseReason = "pause_reason"
    }
}

nonisolated enum AgentShareLifetime: Int, CaseIterable, Identifiable, Codable, Sendable {
    case oneDay = 1
    case threeDays = 3
    case sevenDays = 7
    case thirtyDays = 30
    var id: Int { rawValue }
}

nonisolated struct AgentShareCreatePolicy: Encodable, Equatable, Sendable {
    var snapshotID: String
    var snapshotVersion: String
    var selection: AgentShareSelection
    var includeFuture: Bool
    var showTools: Bool
    var expiresInDays: AgentShareLifetime

    enum CodingKeys: String, CodingKey {
        case snapshotID = "snapshot_id"
        case snapshotVersion = "snapshot_version"
        case selection
        case includeFuture = "include_future"
        case showTools = "show_tools"
        case expiresInDays = "expires_in_days"
    }
}

nonisolated struct AgentShareUpdatePolicy: Encodable, Equatable, Sendable {
    var expectedRevision: Int64
    var expectedContentVersion: Int64?
    var snapshotID: String?
    var snapshotVersion: String?
    var selection: AgentShareSelection?
    var removeMessageIDs: [String]?
    var includeFuture: Bool?
    var showTools: Bool?
    var expiresAt: String?

    enum CodingKeys: String, CodingKey {
        case expectedRevision = "expected_revision"
        case expectedContentVersion = "expected_content_version"
        case snapshotID = "snapshot_id"
        case snapshotVersion = "snapshot_version"
        case selection
        case removeMessageIDs = "remove_message_ids"
        case includeFuture = "include_future"
        case showTools = "show_tools"
        case expiresAt = "expires_at"
    }
}

nonisolated struct AgentShareAcknowledgement: Codable, Equatable, Sendable {
    var sensitiveContent: Bool = true
    var policyVersion: Int
    var previewID: String
    var insecureTransport: Bool?

    enum CodingKeys: String, CodingKey {
        case sensitiveContent = "sensitive_content"
        case policyVersion = "policy_version"
        case previewID = "preview_id"
        case insecureTransport = "insecure_transport"
    }
}

nonisolated struct AgentSharePreview: Codable, Equatable, Sendable {
    var previewID: String
    var expiresAt: String
    var policyVersion: Int
    var canCreate: Bool
    var reason: String?
    var selectedCount: Int
    var omittedCount: Int
    var omissions: [String]
    var omissionCounts: [String: Int]
    var automatedSummaryWarning: Bool
    var messages: [AgentSharePublicMessage]
    var nextCursor: String?
    var requiresInsecureTransportAck: Bool
    var transportWarning: String?

    enum CodingKeys: String, CodingKey {
        case previewID = "preview_id"
        case expiresAt = "expires_at"
        case policyVersion = "policy_version"
        case canCreate = "can_create"
        case reason
        case selectedCount = "selected_count"
        case omittedCount = "omitted_count"
        case omissions
        case omissionCounts = "omission_counts"
        case automatedSummaryWarning = "automated_summary_warning"
        case messages
        case nextCursor = "next_cursor"
        case requiresInsecureTransportAck = "requires_insecure_transport_ack"
        case transportWarning = "transport_warning"
    }

    init(previewID: String, expiresAt: String, policyVersion: Int, canCreate: Bool = true, reason: String? = nil,
         selectedCount: Int, omittedCount: Int, omissions: [String] = [], omissionCounts: [String: Int] = [:],
         automatedSummaryWarning: Bool = false, messages: [AgentSharePublicMessage], nextCursor: String? = nil,
         requiresInsecureTransportAck: Bool = false, transportWarning: String? = nil) {
        self.previewID = previewID
        self.expiresAt = expiresAt
        self.policyVersion = policyVersion
        self.canCreate = canCreate
        self.reason = reason
        self.selectedCount = selectedCount
        self.omittedCount = omittedCount
        self.omissions = omissions
        self.omissionCounts = omissionCounts
        self.automatedSummaryWarning = automatedSummaryWarning
        self.messages = messages
        self.nextCursor = nextCursor
        self.requiresInsecureTransportAck = requiresInsecureTransportAck
        self.transportWarning = transportWarning
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        previewID = try c.decodeIfPresent(String.self, forKey: .previewID) ?? ""
        expiresAt = try c.decode(String.self, forKey: .expiresAt)
        policyVersion = try c.decode(Int.self, forKey: .policyVersion)
        canCreate = try c.decodeIfPresent(Bool.self, forKey: .canCreate) ?? true
        reason = try c.decodeIfPresent(String.self, forKey: .reason)
        selectedCount = try c.decode(Int.self, forKey: .selectedCount)
        omittedCount = try c.decode(Int.self, forKey: .omittedCount)
        omissions = try c.decodeIfPresent([String].self, forKey: .omissions) ?? []
        omissionCounts = try c.decodeIfPresent([String: Int].self, forKey: .omissionCounts) ?? [:]
        automatedSummaryWarning = try c.decodeIfPresent(Bool.self, forKey: .automatedSummaryWarning) ?? false
        messages = try c.decodeIfPresent([AgentSharePublicMessage].self, forKey: .messages) ?? []
        nextCursor = try c.decodeIfPresent(String.self, forKey: .nextCursor)
        requiresInsecureTransportAck = try c.decodeIfPresent(Bool.self, forKey: .requiresInsecureTransportAck) ?? false
        transportWarning = try c.decodeIfPresent(String.self, forKey: .transportWarning)
    }
}

/// Never emit the one-time bearer link or token in `description` / `debugDescription`.
nonisolated struct AgentShareCreateResponse: Codable, Equatable, Sendable, CustomStringConvertible, CustomDebugStringConvertible {
    var share: AgentShareMetadata
    var publicURL: String

    enum CodingKeys: String, CodingKey {
        case share
        case publicURL = "public_url"
    }

    var description: String { "AgentShareCreateResponse(redacted)" }
    var debugDescription: String { "AgentShareCreateResponse(redacted)" }
}

nonisolated struct AgentShareListResponse: Codable, Equatable, Sendable {
    var shares: [AgentShareMetadata]

    init(shares: [AgentShareMetadata] = []) { self.shares = shares }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        shares = try c.decodeIfPresent([AgentShareMetadata].self, forKey: .shares) ?? []
    }

    enum CodingKeys: String, CodingKey { case shares }
}

nonisolated struct AgentShareDetailResponse: Codable, Equatable, Sendable {
    var share: AgentShareMetadata
    var canWiden: Bool
    var reason: String?

    enum CodingKeys: String, CodingKey {
        case share
        case canWiden = "can_widen"
        case reason
    }
}

nonisolated struct AgentShareMessagePage: Codable, Equatable, Sendable {
    var revision: Int64
    var contentVersion: Int64
    var messages: [AgentSharePublicMessage]
    var nextCursor: String?

    enum CodingKeys: String, CodingKey {
        case revision
        case contentVersion = "content_version"
        case messages
        case nextCursor = "next_cursor"
    }

    init(revision: Int64, contentVersion: Int64, messages: [AgentSharePublicMessage] = [], nextCursor: String? = nil) {
        self.revision = revision
        self.contentVersion = contentVersion
        self.messages = messages
        self.nextCursor = nextCursor
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        revision = try c.decode(Int64.self, forKey: .revision)
        contentVersion = try c.decode(Int64.self, forKey: .contentVersion)
        messages = try c.decodeIfPresent([AgentSharePublicMessage].self, forKey: .messages) ?? []
        nextCursor = try c.decodeIfPresent(String.self, forKey: .nextCursor)
    }
}

nonisolated struct AgentShareUpdateResponse: Codable, Equatable, Sendable {
    var share: AgentShareMetadata
}

nonisolated struct AgentShareRevokeResponse: Codable, Equatable, Sendable {
    var shareID: String
    var revision: Int64
    var status: AgentShareMetadata.Status

    enum CodingKeys: String, CodingKey {
        case shareID = "share_id"
        case revision, status
    }
}

/// Structural sharing failure carrying only an allowlisted code and optional HTTP status—never raw bodies, tokens, or URLs.
nonisolated struct AgentShareError: Error, Equatable, Sendable, CustomStringConvertible {
    var code: String
    var status: Int?

    init(code: String, status: Int? = nil) {
        self.code = code
        self.status = status
    }

    var description: String { "AgentShareError(\(code))" }
}

/// Validates returned public share URLs before presenting them to the user.
nonisolated enum AgentSharePublicURLValidator {
    private static let tokenPathRegex = try! NSRegularExpression(pattern: #"^/share/[A-Za-z0-9_-]{64}$"#)

    static func isValid(_ raw: String, hubOrigin: URL?, insecureTransportAcknowledged: Bool) -> Bool {
        guard let components = URLComponents(string: raw),
              let scheme = components.scheme?.lowercased(),
              scheme == "https" || (scheme == "http" && insecureTransportAcknowledged),
              let host = components.host?.lowercased(), !host.isEmpty,
              components.user == nil, components.password == nil,
              components.query == nil, components.fragment == nil else {
            return false
        }
        let path = components.percentEncodedPath
        let range = NSRange(path.startIndex..., in: path)
        guard tokenPathRegex.firstMatch(in: path, range: range) != nil else { return false }
        if let hubOrigin, sameOrigin(components, hubOrigin) { return false }
        return true
    }

    private static func sameOrigin(_ a: URLComponents, _ bURL: URL) -> Bool {
        guard let b = URLComponents(url: bURL, resolvingAgainstBaseURL: false),
              let sA = a.scheme?.lowercased(), let sB = b.scheme?.lowercased(),
              let hA = a.host?.lowercased(), let hB = b.host?.lowercased() else {
            return false
        }
        return sA == sB && hA == hB && effectivePort(scheme: sA, port: a.port) == effectivePort(scheme: sB, port: b.port)
    }

    private static func effectivePort(scheme: String, port: Int?) -> Int? {
        if let port { return port }
        switch scheme {
        case "https": return 443
        case "http": return 80
        default: return nil
        }
    }
}

/// RFC3339 date parsing and cached display formatting off `body`.
nonisolated enum AgentShareDates {
    private static let isoFractional = Date.ISO8601FormatStyle(includingFractionalSeconds: true)
    private static let isoStandard = Date.ISO8601FormatStyle(includingFractionalSeconds: false)

    static func parseISO(_ raw: String) -> Date? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }
        if let parsed = try? isoFractional.parse(trimmed) { return parsed }
        return try? isoStandard.parse(trimmed)
    }

    static func formatISO(_ date: Date) -> String {
        isoStandard.format(date)
    }

    static func displayTime(_ iso: String) -> String {
        guard let date = parseISO(iso) else { return "—" }
        return date.formatted(date: .abbreviated, time: .shortened)
    }
}
