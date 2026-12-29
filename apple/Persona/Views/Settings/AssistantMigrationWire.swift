import Foundation
import PersonaWire

nonisolated struct MigrationItem: Decodable, Sendable, Identifiable {
    enum Status: String, Decodable, Sendable, CaseIterable {
        case ready, busy, blocked, unsupported, unknown, skipped, pending, running, succeeded, failed, undone
        case inDoubt = "in_doubt", skippedExists = "skipped_exists", restoreFailed = "restore_failed"
    }

    let id, kind: String
    let title, path, reasonCode, batchId, operationId, error: String?
    let status: Status
    let selected, required, retryable: Bool
    let directory: Bool?
    let attempts: Int
    let bytes: Int64?

    var selectable: Bool {
        !required && (status == .ready || status == .busy)
    }
    var included: Bool { required || (selectable && selected) }
    var failure: Bool { [.failed, .restoreFailed, .inDoubt].contains(status) }
}

nonisolated struct MigrationPlan: Decodable, Sendable {
    struct Target: Decodable, Sendable {
        let machineId, launcherState, mappingState: String
        let online: Bool
        let launcherName, reasonCode: String?
    }

    struct Count: Decodable, Sendable, Identifiable {
        let kind: String
        let status: MigrationItem.Status
        let count: Int
        var id: String { kind + ":" + status.rawValue }
    }

    let planDigest, snapshotDigest, sourceMachineId: String
    let target: Target
    let defaultMachine, inboxTwin: MigrationItem
    let conversations: [MigrationItem]
    let tasks: [MigrationItem]
    let files: [MigrationItem]
    let spaces: [MigrationItem]
    let blockers: [String]
    let notices: [String]
    let counts: [Count]
    let canExecute, includeFiles, includeOtherConversations, moveInboxTwin, filesPreservedOnUndo: Bool

    var selectedIds: [String] { conversations.filter(\.included).map(\.id) }
    var executable: Bool { canExecute && blockers.isEmpty && !planDigest.isEmpty && target.online }

    private enum CodingKeys: String, CodingKey {
        case planDigest, snapshotDigest, sourceMachineId, target, defaultMachine, inboxTwin
        case conversations, tasks, files, spaces, blockers, notices, counts
        case canExecute, includeFiles, includeOtherConversations, moveInboxTwin, filesPreservedOnUndo
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        planDigest = try c.decode(String.self, forKey: .planDigest)
        snapshotDigest = try c.decode(String.self, forKey: .snapshotDigest)
        sourceMachineId = try c.decode(String.self, forKey: .sourceMachineId)
        target = try c.decode(Target.self, forKey: .target)
        defaultMachine = try c.decode(MigrationItem.self, forKey: .defaultMachine)
        inboxTwin = try c.decode(MigrationItem.self, forKey: .inboxTwin)
        conversations = try c.decodeIfPresent([MigrationItem].self, forKey: .conversations) ?? []
        tasks = try c.decodeIfPresent([MigrationItem].self, forKey: .tasks) ?? []
        files = try c.decodeIfPresent([MigrationItem].self, forKey: .files) ?? []
        spaces = try c.decodeIfPresent([MigrationItem].self, forKey: .spaces) ?? []
        blockers = try c.decodeIfPresent([String].self, forKey: .blockers) ?? []
        notices = try c.decodeIfPresent([String].self, forKey: .notices) ?? []
        counts = try c.decodeIfPresent([Count].self, forKey: .counts) ?? []
        canExecute = try c.decode(Bool.self, forKey: .canExecute)
        includeFiles = try c.decode(Bool.self, forKey: .includeFiles)
        includeOtherConversations = try c.decode(Bool.self, forKey: .includeOtherConversations)
        moveInboxTwin = try c.decode(Bool.self, forKey: .moveInboxTwin)
        filesPreservedOnUndo = try c.decode(Bool.self, forKey: .filesPreservedOnUndo)
    }
}

nonisolated struct MigrationBatch: Decodable, Sendable, Identifiable {
    enum State: String, Decodable, CaseIterable, Sendable {
        case executing, completed, partial, failed, undoing, undone, undoPartial = "undo_partial"
        var active: Bool { self == .executing || self == .undoing }
    }

    let id, requestId, planDigest: String
    let state: State
    let plan: MigrationPlan
    let steps: [MigrationItem]
    let createdAt, updatedAt: Date
    let completedAt, undoneAt: Date?
    let canRetry, canUndo, filesPreserved: Bool

    private enum CodingKeys: String, CodingKey {
        case id, requestId, planDigest, state, plan, steps
        case createdAt, updatedAt, completedAt, undoneAt
        case canRetry, canUndo, filesPreserved
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(String.self, forKey: .id)
        requestId = try c.decode(String.self, forKey: .requestId)
        planDigest = try c.decode(String.self, forKey: .planDigest)
        state = try c.decode(State.self, forKey: .state)
        plan = try c.decode(MigrationPlan.self, forKey: .plan)
        steps = try c.decodeIfPresent([MigrationItem].self, forKey: .steps) ?? []
        createdAt = try c.decode(Date.self, forKey: .createdAt)
        updatedAt = try c.decode(Date.self, forKey: .updatedAt)
        completedAt = try c.decodeIfPresent(Date.self, forKey: .completedAt)
        undoneAt = try c.decodeIfPresent(Date.self, forKey: .undoneAt)
        canRetry = try c.decode(Bool.self, forKey: .canRetry)
        canUndo = try c.decode(Bool.self, forKey: .canUndo)
        filesPreserved = try c.decode(Bool.self, forKey: .filesPreserved)
    }
}

nonisolated struct MigrationReply: Decodable, Sendable {
    let plan: MigrationPlan?
    let batch: MigrationBatch?
    let duplicate: Bool?
    let batches: [MigrationBatch]

    private enum CodingKeys: String, CodingKey {
        case plan, batch, duplicate, batches
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        plan = try c.decodeIfPresent(MigrationPlan.self, forKey: .plan)
        batch = try c.decodeIfPresent(MigrationBatch.self, forKey: .batch)
        duplicate = try c.decodeIfPresent(Bool.self, forKey: .duplicate)
        batches = try c.decodeIfPresent([MigrationBatch].self, forKey: .batches) ?? []
    }

    private static let decoder: JSONDecoder = {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        decoder.dateDecodingStrategy = JSON.strictDecoder.dateDecodingStrategy
        return decoder
    }()

    static func decode(_ data: Data) throws -> Self {
        try decoder.decode(Self.self, from: data)
    }
}
