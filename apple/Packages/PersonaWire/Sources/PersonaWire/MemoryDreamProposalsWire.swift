// Hand-written to match schema/wire/memory-dream-proposals.schema.json.
// Memory dream proposals: Owner-confirmed writing style and global action boundary proposals plus anonymized regression cases from automatic memory organization.

import Foundation

/// Stable identifier for a pending or decided memory organization proposal.
/// It encodes as the bare string.
public nonisolated struct MemoryDreamProposalID: RawRepresentable, Codable, Hashable, Sendable, CustomStringConvertible {
    public let rawValue: String

    public init(rawValue: String) {
        self.rawValue = rawValue
    }

    public init(_ rawValue: String) {
        self.rawValue = rawValue
    }

    public var description: String { rawValue }

    public init(from decoder: Decoder) throws {
        rawValue = try decoder.singleValueContainer().decode(String.self)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Stable identifier for an anonymized fact or polarity regression case.
/// It encodes as the bare string.
public nonisolated struct MemoryDreamRegressionID: RawRepresentable, Codable, Hashable, Sendable, CustomStringConvertible {
    public let rawValue: String

    public init(rawValue: String) {
        self.rawValue = rawValue
    }

    public init(_ rawValue: String) {
        self.rawValue = rawValue
    }

    public var description: String { rawValue }

    public init(from decoder: Decoder) throws {
        rawValue = try decoder.singleValueContainer().decode(String.self)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Deterministic 4-way classification of an owner edit diff before learning.
/// A value this app does not know decodes to .unknown with the raw value, and encodes back as it came.
public nonisolated enum MemoryDreamDiffClass: Codable, Hashable, Sendable {
    case factOrPolarityFix
    case actionBoundary
    case newInfoAdded
    case stableTonePreference
    /// A value this app does not know, kept as it came.
    case unknown(String)

    public static let all: [MemoryDreamDiffClass] = [.factOrPolarityFix, .actionBoundary, .newInfoAdded, .stableTonePreference]

    public init(rawValue: String) {
        switch rawValue {
        case "fact_or_polarity_fix": self = .factOrPolarityFix
        case "action_boundary": self = .actionBoundary
        case "new_info_added": self = .newInfoAdded
        case "stable_tone_preference": self = .stableTonePreference
        default: self = .unknown(rawValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .factOrPolarityFix: "fact_or_polarity_fix"
        case .actionBoundary: "action_boundary"
        case .newInfoAdded: "new_info_added"
        case .stableTonePreference: "stable_tone_preference"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Whether a proposal applies to a single chat or person's writing style or to a global outbound action boundary.
/// A value this app does not know decodes to .unknown with the raw value, and encodes back as it came.
public nonisolated enum MemoryDreamProposalScope: Codable, Hashable, Sendable {
    case entityStyle
    case globalBoundary
    /// A value this app does not know, kept as it came.
    case unknown(String)

    public static let all: [MemoryDreamProposalScope] = [.entityStyle, .globalBoundary]

    public init(rawValue: String) {
        switch rawValue {
        case "entity_style": self = .entityStyle
        case "global_boundary": self = .globalBoundary
        default: self = .unknown(rawValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .entityStyle: "entity_style"
        case .globalBoundary: "global_boundary"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Decision lifecycle status of a memory organization proposal.
/// A value this app does not know decodes to .unknown with the raw value, and encodes back as it came.
public nonisolated enum MemoryDreamProposalStatus: Codable, Hashable, Sendable {
    case pending
    case approved
    case rejected
    /// A value this app does not know, kept as it came.
    case unknown(String)

    public static let all: [MemoryDreamProposalStatus] = [.pending, .approved, .rejected]

    public init(rawValue: String) {
        switch rawValue {
        case "pending": self = .pending
        case "approved": self = .approved
        case "rejected": self = .rejected
        default: self = .unknown(rawValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .pending: "pending"
        case .approved: "approved"
        case .rejected: "rejected"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Target entity bucket for a memory organization proposal.
/// A value this app does not know decodes to .unknown with the raw value, and encodes back as it came.
public nonisolated enum MemoryDreamProposalEntityKind: Codable, Hashable, Sendable {
    case chats
    case people
    case global
    /// A value this app does not know, kept as it came.
    case unknown(String)

    public static let all: [MemoryDreamProposalEntityKind] = [.chats, .people, .global]

    public init(rawValue: String) {
        switch rawValue {
        case "chats": self = .chats
        case "people": self = .people
        case "global": self = .global
        default: self = .unknown(rawValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .chats: "chats"
        case .people: "people"
        case .global: "global"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Detected language partition for a proposal or regression case.
/// A value this app does not know decodes to .unknown with the raw value, and encodes back as it came.
public nonisolated enum MemoryDreamProposalLang: Codable, Hashable, Sendable {
    case zh
    case en
    /// A value this app does not know, kept as it came.
    case unknown(String)

    public static let all: [MemoryDreamProposalLang] = [.zh, .en]

    public init(rawValue: String) {
        switch rawValue {
        case "zh": self = .zh
        case "en": self = .en
        default: self = .unknown(rawValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .zh: "zh"
        case .en: "en"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Normalized global action-boundary category used for deduplication.
/// A value this app does not know decodes to .unknown with the raw value, and encodes back as it came.
public nonisolated enum MemoryDreamBoundaryPattern: Codable, Hashable, Sendable {
    case unpromptedCommitment
    case piggybackedAsk
    case oversteppedAction
    /// A value this app does not know, kept as it came.
    case unknown(String)

    public static let all: [MemoryDreamBoundaryPattern] = [.unpromptedCommitment, .piggybackedAsk, .oversteppedAction]

    public init(rawValue: String) {
        switch rawValue {
        case "unprompted_commitment": self = .unpromptedCommitment
        case "piggybacked_ask": self = .piggybackedAsk
        case "overstepped_action": self = .oversteppedAction
        default: self = .unknown(rawValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .unpromptedCommitment: "unprompted_commitment"
        case .piggybackedAsk: "piggybacked_ask"
        case .oversteppedAction: "overstepped_action"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Entry point that originated the edited send recorded in the anonymized regression pool.
/// The schema's literal "unknown" maps to .unknownValue; other unknown values stay in .unknown.
public nonisolated enum MemoryDreamRegressionOriginKind: Codable, Hashable, Sendable {
    case main
    case leader
    case inboxAgent
    case desktop
    case api
    case unknownValue
    /// A value this app does not know, kept as it came.
    case unknown(String)

    public static let all: [MemoryDreamRegressionOriginKind] = [.main, .leader, .inboxAgent, .desktop, .api, .unknownValue]

    public init(rawValue: String) {
        switch rawValue {
        case "main": self = .main
        case "leader": self = .leader
        case "inbox_agent": self = .inboxAgent
        case "desktop": self = .desktop
        case "api": self = .api
        case "unknown": self = .unknownValue
        default: self = .unknown(rawValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .main: "main"
        case .leader: "leader"
        case .inboxAgent: "inbox_agent"
        case .desktop: "desktop"
        case .api: "api"
        case .unknownValue: "unknown"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Optional owner-selected edit reason recorded on a regression case.
/// A value this app does not know decodes to .unknown with the raw value, and encodes back as it came.
public nonisolated enum MemoryDreamRegressionEditReason: Codable, Hashable, Sendable {
    case tooLong
    case tone
    case factError
    case overstepped
    case other
    /// A value this app does not know, kept as it came.
    case unknown(String)

    public static let all: [MemoryDreamRegressionEditReason] = [.tooLong, .tone, .factError, .overstepped, .other]

    public init(rawValue: String) {
        switch rawValue {
        case "too_long": self = .tooLong
        case "tone": self = .tone
        case "fact_error": self = .factError
        case "overstepped": self = .overstepped
        case "other": self = .other
        default: self = .unknown(rawValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .tooLong: "too_long"
        case .tone: "tone"
        case .factError: "fact_error"
        case .overstepped: "overstepped"
        case .other: "other"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Whether the latest preference change has verified original-message quotes.
/// A value this app does not know decodes to .unknown with the raw value, and encodes back as it came.
public nonisolated enum MemoryDreamPreferenceEvidenceStatus: Codable, Hashable, Sendable {
    case verified
    case unavailable
    /// A value this app does not know, kept as it came.
    case unknown(String)

    public static let all: [MemoryDreamPreferenceEvidenceStatus] = [.verified, .unavailable]

    public init(rawValue: String) {
        switch rawValue {
        case "verified": self = .verified
        case "unavailable": self = .unavailable
        default: self = .unknown(rawValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .verified: "verified"
        case .unavailable: "unavailable"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// Current approval readiness derived from the proposal's recorded replay report.
/// A value this app does not know decodes to .unknown with the raw value, and encodes back as it came.
public nonisolated enum MemoryDreamRegressionGateStatus: Codable, Hashable, Sendable {
    case missing
    case stale
    case unverified
    case failed
    case ready
    /// A value this app does not know, kept as it came.
    case unknown(String)

    public static let all: [MemoryDreamRegressionGateStatus] = [.missing, .stale, .unverified, .failed, .ready]

    public init(rawValue: String) {
        switch rawValue {
        case "missing": self = .missing
        case "stale": self = .stale
        case "unverified": self = .unverified
        case "failed": self = .failed
        case "ready": self = .ready
        default: self = .unknown(rawValue)
        }
    }

    public var rawValue: String {
        switch self {
        case .missing: "missing"
        case .stale: "stale"
        case .unverified: "unverified"
        case .failed: "failed"
        case .ready: "ready"
        case .unknown(let raw): raw
        }
    }

    public init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self.init(rawValue: raw)
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        try c.encode(rawValue)
    }
}

/// One anonymized before-to-after example pair demonstrating a preferred edit.
public nonisolated struct MemoryDreamFewShotPair: Codable, Hashable, Sendable {
    public var before: String
    public var after: String

    public init(before: String = "", after: String = "") {
        self.before = before
        self.after = after
    }

    enum CodingKeys: String, CodingKey {
        case before
        case after
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.before = (try? c.decodeIfPresent(String.self, forKey: .before)) ?? ""
        self.after = (try? c.decodeIfPresent(String.self, forKey: .after)) ?? ""
    }
}

/// Original-message evidence status for the most recent preference run while source evidence is enabled.
public nonisolated struct MemoryDreamPreferenceEvidenceSummary: Codable, Hashable, Sendable {
    public var status: MemoryDreamPreferenceEvidenceStatus
    public var runID: MemoryDreamOperationID?
    public var sourceMessageCount: Int

    public init(status: MemoryDreamPreferenceEvidenceStatus = .unknown(""), runID: MemoryDreamOperationID? = nil, sourceMessageCount: Int = 0) {
        self.status = status
        self.runID = runID
        self.sourceMessageCount = sourceMessageCount
    }

    enum CodingKeys: String, CodingKey {
        case status
        case runID = "run_id"
        case sourceMessageCount = "source_message_count"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.status = (try? c.decodeIfPresent(MemoryDreamPreferenceEvidenceStatus.self, forKey: .status)) ?? .unknown("")
        self.runID = try? c.decodeIfPresent(MemoryDreamOperationID.self, forKey: .runID)
        self.sourceMessageCount = (try? c.decodeIfPresent(Int.self, forKey: .sourceMessageCount)) ?? 0
    }
}

/// Body-free replay summary and current gate decision for one style proposal.
public nonisolated struct MemoryDreamRegressionSummary: Codable, Hashable, Sendable {
    public var status: MemoryDreamRegressionGateStatus
    public var pass: Int
    public var fail: Int
    public var unverified: Int
    public var executable: Int
    public var hardBlock: Int
    public var requiredExecutable: Int

    public init(status: MemoryDreamRegressionGateStatus = .unknown(""), pass: Int = 0, fail: Int = 0, unverified: Int = 0, executable: Int = 0, hardBlock: Int = 0, requiredExecutable: Int = 0) {
        self.status = status
        self.pass = pass
        self.fail = fail
        self.unverified = unverified
        self.executable = executable
        self.hardBlock = hardBlock
        self.requiredExecutable = requiredExecutable
    }

    enum CodingKeys: String, CodingKey {
        case status
        case pass
        case fail
        case unverified
        case executable
        case hardBlock = "hard_block"
        case requiredExecutable = "required_executable"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.status = (try? c.decodeIfPresent(MemoryDreamRegressionGateStatus.self, forKey: .status)) ?? .unknown("")
        self.pass = (try? c.decodeIfPresent(Int.self, forKey: .pass)) ?? 0
        self.fail = (try? c.decodeIfPresent(Int.self, forKey: .fail)) ?? 0
        self.unverified = (try? c.decodeIfPresent(Int.self, forKey: .unverified)) ?? 0
        self.executable = (try? c.decodeIfPresent(Int.self, forKey: .executable)) ?? 0
        self.hardBlock = (try? c.decodeIfPresent(Int.self, forKey: .hardBlock)) ?? 0
        self.requiredExecutable = (try? c.decodeIfPresent(Int.self, forKey: .requiredExecutable)) ?? 0
    }
}

/// A human-confirmed proposal generated from classified owner edits.
public nonisolated struct MemoryDreamProposal: Codable, Hashable, Sendable {
    public var id: MemoryDreamProposalID
    public var scope: MemoryDreamProposalScope
    public var status: MemoryDreamProposalStatus
    public var entityKey: String
    public var entityLabel: String
    public var entityKind: MemoryDreamProposalEntityKind
    public var lang: MemoryDreamProposalLang
    public var boundaryPattern: MemoryDreamBoundaryPattern?
    public var before: String?
    public var after: String
    public var pairs: [MemoryDreamFewShotPair]
    public var summary: String
    public var sources: [MemoryDreamSource]?
    public var sentIDs: [Int64]?
    public var createdAt: String
    public var decidedAt: String?
    public var appliedRunID: MemoryDreamOperationID?
    /// Present only while the style regression gate is enabled and this is an entity style proposal.
    public var regression: MemoryDreamRegressionSummary?

    public init(
        id: MemoryDreamProposalID = MemoryDreamProposalID(""),
        scope: MemoryDreamProposalScope = .unknown(""),
        status: MemoryDreamProposalStatus = .unknown(""),
        entityKey: String = "",
        entityLabel: String = "",
        entityKind: MemoryDreamProposalEntityKind = .unknown(""),
        lang: MemoryDreamProposalLang = .unknown(""),
        boundaryPattern: MemoryDreamBoundaryPattern? = nil,
        before: String? = nil,
        after: String = "",
        pairs: [MemoryDreamFewShotPair] = [],
        summary: String = "",
        sources: [MemoryDreamSource]? = nil,
        sentIDs: [Int64]? = nil,
        createdAt: String = "",
        decidedAt: String? = nil,
        appliedRunID: MemoryDreamOperationID? = nil,
        regression: MemoryDreamRegressionSummary? = nil
    ) {
        self.id = id
        self.scope = scope
        self.status = status
        self.entityKey = entityKey
        self.entityLabel = entityLabel
        self.entityKind = entityKind
        self.lang = lang
        self.boundaryPattern = boundaryPattern
        self.before = before
        self.after = after
        self.pairs = pairs
        self.summary = summary
        self.sources = sources
        self.sentIDs = sentIDs
        self.createdAt = createdAt
        self.decidedAt = decidedAt
        self.appliedRunID = appliedRunID
        self.regression = regression
    }

    enum CodingKeys: String, CodingKey {
        case id
        case scope
        case status
        case entityKey = "entity_key"
        case entityLabel = "entity_label"
        case entityKind = "entity_kind"
        case lang
        case boundaryPattern = "boundary_pattern"
        case before
        case after
        case pairs
        case summary
        case sources
        case sentIDs = "sent_ids"
        case createdAt = "created_at"
        case decidedAt = "decided_at"
        case appliedRunID = "applied_run_id"
        case regression
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.id = (try? c.decodeIfPresent(MemoryDreamProposalID.self, forKey: .id)) ?? MemoryDreamProposalID("")
        self.scope = (try? c.decodeIfPresent(MemoryDreamProposalScope.self, forKey: .scope)) ?? .unknown("")
        self.status = (try? c.decodeIfPresent(MemoryDreamProposalStatus.self, forKey: .status)) ?? .unknown("")
        self.entityKey = (try? c.decodeIfPresent(String.self, forKey: .entityKey)) ?? ""
        self.entityLabel = (try? c.decodeIfPresent(String.self, forKey: .entityLabel)) ?? ""
        self.entityKind = (try? c.decodeIfPresent(MemoryDreamProposalEntityKind.self, forKey: .entityKind)) ?? .unknown("")
        self.lang = (try? c.decodeIfPresent(MemoryDreamProposalLang.self, forKey: .lang)) ?? .unknown("")
        self.boundaryPattern = try? c.decodeIfPresent(MemoryDreamBoundaryPattern.self, forKey: .boundaryPattern)
        self.before = try? c.decodeIfPresent(String.self, forKey: .before)
        self.after = (try? c.decodeIfPresent(String.self, forKey: .after)) ?? ""
        self.pairs = (try? c.decodeIfPresent([MemoryDreamFewShotPair].self, forKey: .pairs)) ?? []
        self.summary = (try? c.decodeIfPresent(String.self, forKey: .summary)) ?? ""
        self.sources = try? c.decodeIfPresent([MemoryDreamSource].self, forKey: .sources)
        self.sentIDs = try? c.decodeIfPresent([Int64].self, forKey: .sentIDs)
        self.createdAt = (try? c.decodeIfPresent(String.self, forKey: .createdAt)) ?? ""
        self.decidedAt = try? c.decodeIfPresent(String.self, forKey: .decidedAt)
        self.appliedRunID = try? c.decodeIfPresent(MemoryDreamOperationID.self, forKey: .appliedRunID)
        self.regression = try? c.decodeIfPresent(MemoryDreamRegressionSummary.self, forKey: .regression)
    }
}

/// An anonymized fact or polarity correction stored for offline regression checks and excluded from tone learning.
public nonisolated struct MemoryDreamRegressionCase: Codable, Hashable, Sendable {
    public var id: MemoryDreamRegressionID
    public var lang: MemoryDreamProposalLang
    public var originKind: MemoryDreamRegressionOriginKind
    public var editReason: MemoryDreamRegressionEditReason?
    public var hardBlockCodes: [String]?
    public var beforeMasked: String
    public var afterMasked: String
    public var recordedAt: String

    public init(
        id: MemoryDreamRegressionID = MemoryDreamRegressionID(""),
        lang: MemoryDreamProposalLang = .unknown(""),
        originKind: MemoryDreamRegressionOriginKind = .unknown(""),
        editReason: MemoryDreamRegressionEditReason? = nil,
        hardBlockCodes: [String]? = nil,
        beforeMasked: String = "",
        afterMasked: String = "",
        recordedAt: String = ""
    ) {
        self.id = id
        self.lang = lang
        self.originKind = originKind
        self.editReason = editReason
        self.hardBlockCodes = hardBlockCodes
        self.beforeMasked = beforeMasked
        self.afterMasked = afterMasked
        self.recordedAt = recordedAt
    }

    enum CodingKeys: String, CodingKey {
        case id
        case lang
        case originKind = "origin_kind"
        case editReason = "edit_reason"
        case hardBlockCodes = "hard_block_codes"
        case beforeMasked = "before_masked"
        case afterMasked = "after_masked"
        case recordedAt = "recorded_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.id = (try? c.decodeIfPresent(MemoryDreamRegressionID.self, forKey: .id)) ?? MemoryDreamRegressionID("")
        self.lang = (try? c.decodeIfPresent(MemoryDreamProposalLang.self, forKey: .lang)) ?? .unknown("")
        self.originKind = (try? c.decodeIfPresent(MemoryDreamRegressionOriginKind.self, forKey: .originKind)) ?? .unknown("")
        self.editReason = try? c.decodeIfPresent(MemoryDreamRegressionEditReason.self, forKey: .editReason)
        self.hardBlockCodes = try? c.decodeIfPresent([String].self, forKey: .hardBlockCodes)
        self.beforeMasked = (try? c.decodeIfPresent(String.self, forKey: .beforeMasked)) ?? ""
        self.afterMasked = (try? c.decodeIfPresent(String.self, forKey: .afterMasked)) ?? ""
        self.recordedAt = (try? c.decodeIfPresent(String.self, forKey: .recordedAt)) ?? ""
    }
}

/// Owner-only response listing pending proposals and the anonymized fact-regression pool count.
public nonisolated struct MemoryDreamProposalsResponse: Codable, Hashable, Sendable {
    public var proposals: [MemoryDreamProposal]
    public var regressionCount: Int
    /// Present only while preference source evidence is enabled.
    public var preferenceEvidence: MemoryDreamPreferenceEvidenceSummary?

    public init(proposals: [MemoryDreamProposal] = [], regressionCount: Int = 0, preferenceEvidence: MemoryDreamPreferenceEvidenceSummary? = nil) {
        self.proposals = proposals
        self.regressionCount = regressionCount
        self.preferenceEvidence = preferenceEvidence
    }

    enum CodingKeys: String, CodingKey {
        case proposals
        case regressionCount = "regression_count"
        case preferenceEvidence = "preference_evidence"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.proposals = (try? c.decodeIfPresent([MemoryDreamProposal].self, forKey: .proposals)) ?? []
        self.regressionCount = (try? c.decodeIfPresent(Int.self, forKey: .regressionCount)) ?? 0
        self.preferenceEvidence = try? c.decodeIfPresent(MemoryDreamPreferenceEvidenceSummary.self, forKey: .preferenceEvidence)
    }
}

/// Response returned after approving or rejecting a memory organization proposal.
public nonisolated struct MemoryDreamProposalDecisionResponse: Codable, Hashable, Sendable {
    public var proposal: MemoryDreamProposal
    public var appliedRun: MemoryDreamRun?

    public init(proposal: MemoryDreamProposal = MemoryDreamProposal(), appliedRun: MemoryDreamRun? = nil) {
        self.proposal = proposal
        self.appliedRun = appliedRun
    }

    enum CodingKeys: String, CodingKey {
        case proposal
        case appliedRun = "applied_run"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.proposal = (try? c.decodeIfPresent(MemoryDreamProposal.self, forKey: .proposal)) ?? MemoryDreamProposal()
        self.appliedRun = try? c.decodeIfPresent(MemoryDreamRun.self, forKey: .appliedRun)
    }
}
