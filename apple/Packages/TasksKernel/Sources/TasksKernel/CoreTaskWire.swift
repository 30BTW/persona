import Foundation
import PersonaWire

public struct TaskAddress: Hashable, Sendable {
    public let manager: TaskManagerID
    public let id: TaskID

    public init(manager: TaskManagerID, id: TaskID) {
        self.manager = manager
        self.id = id
    }

    public init(_ row: TaskSummary) {
        self.init(manager: row.manager, id: row.id)
    }
}

public enum CoreTaskFilter: String, Sendable {
    case all = ""
    case active
    case needsYou = "needs_you"
    case closed
}

/// A revision describes the scoped list projection, including rows outside the current page.
public struct TaskRevision: Hashable, Sendable {
    public let scope: TaskScope
    public let value: String

    init(scope: TaskScope, value: String) {
        self.scope = scope
        self.value = value
    }
}

public struct TaskReadValidators: Equatable, Sendable {
    public let etag: String?
    public let revision: TaskRevision?
}

public enum ConditionalTaskRead<Value: Sendable>: Sendable {
    case updated(Value, TaskReadValidators)
    case notModified(TaskReadValidators)
}

/// The Core detail envelope uses the generated task summary and history records.
public struct CoreTaskDetail: Decodable, Sendable {
    public let task: Row
    public let criteria: [Criterion]
    public let rounds: [TodoRound]
    public let results: [TodoResult]?
    public let recap: TodoRecap?
    public let decisions: [JSONValue]
    public let links: [JSONValue]?
    public let gates: [JSONValue]?
    public let handoffs: [JSONValue]?

    public struct Row: Decodable, Sendable {
        public let summary: TaskSummary
        public let notes: String
        public let createdAt: Date
        public let doneAt: Date?
        public let reopenedAt: Date?
        public let seenAt: Date?
        public let quiet: Bool
        public let stage: String?
        public let stageKind: String?
        public let externalRun: TaskExternalRun?
        public let agents: [Agent]
        public let images: [Image]?
        public let context: Context

        private enum CodingKeys: String, CodingKey {
            case notes, quiet, stage, agents, images
            case createdAt = "created_at"
            case doneAt = "done_at"
            case reopenedAt = "reopened_at"
            case seenAt = "seen_at"
            case stageKind = "stage_kind"
            case externalRun = "external_run"
        }

        public init(from decoder: Decoder) throws {
            let values = try decoder.container(keyedBy: CodingKeys.self)
            summary = try TaskSummary(from: decoder)
            notes = try values.decode(String.self, forKey: .notes)
            createdAt = try values.decode(Date.self, forKey: .createdAt)
            doneAt = try values.decodeIfPresent(Date.self, forKey: .doneAt)
            reopenedAt = try values.decodeIfPresent(Date.self, forKey: .reopenedAt)
            seenAt = try values.decodeIfPresent(Date.self, forKey: .seenAt)
            quiet = try values.decode(Bool.self, forKey: .quiet)
            stage = try values.decodeIfPresent(String.self, forKey: .stage)
            stageKind = try values.decodeIfPresent(String.self, forKey: .stageKind)
            externalRun = try values.decodeIfPresent(TaskExternalRun.self, forKey: .externalRun)
            agents = try values.decode([Agent].self, forKey: .agents)
            images = try values.decodeIfPresent([Image].self, forKey: .images)
            context = try Context(from: decoder)
        }
    }

    /// Detail fields supplied by the manager for execution and review.
    public struct Context: Decodable, Sendable {
        public let origin: String?
        public let planID: String?
        public let doneBy: String?
        public let doneReason: String?
        public let cancelledAt: Date?
        public let cancelledReason: String?
        public let startError: String?
        public let brief: JSONValue?
        public let supervision: JSONValue?
        public let ask: JSONValue?
        public let decisionReview: JSONValue?
        public let delivery: JSONValue?
        public let check: JSONValue?
        public let resultReport: JSONValue?
        public let runtimePhase: String?
        public let waitState: JSONValue?

        private enum CodingKeys: String, CodingKey {
            case origin, brief, supervision, ask, delivery, check
            case planID = "plan_id"
            case doneBy = "done_by"
            case doneReason = "done_reason"
            case cancelledAt = "cancelled_at"
            case cancelledReason = "cancelled_reason"
            case startError = "start_error"
            case decisionReview = "decision_review"
            case resultReport = "result_report"
            case runtimePhase = "runtime_phase"
            case waitState = "wait_state"
        }
    }

    public struct Criterion: Decodable, Sendable {
        public let criterion: String
        public let state: String
        public let evidence: String?
        public let change: String?
        public let changedAt: Date?

        private enum CodingKeys: String, CodingKey {
            case criterion, state, evidence, change
            case changedAt = "changed_at"
        }
    }

    public struct Agent: Decodable, Sendable {
        public let machineID: MachineID
        public let sessionID: SessionID
        public let title: String
        public let linkedAt: Date
        public let releasedAt: Date?

        private enum CodingKeys: String, CodingKey {
            case title
            case machineID = "machine_id"
            case sessionID = "session_id"
            case linkedAt = "linked_at"
            case releasedAt = "released_at"
        }
    }

    public struct Image: Decodable, Identifiable, Sendable {
        public let id: String
        public let mime: String
        public let width: Int
        public let height: Int
        public let name: String?
        public let size: Int?
    }
}

public struct CoreTaskTimeline: Decodable, Sendable {
    public let id: TaskID
    public let manager: TaskManagerID
    public let events: [Event]

    public struct Event: Decodable, Sendable {
        public let kind: Kind
        public let at: Date
        public let causeRef: Cause?

        private enum CodingKeys: String, CodingKey {
            case kind, at
            case causeRef = "cause_ref"
        }
    }

    public struct Cause: Decodable, Sendable {
        public let kind: String
        public let id: String
    }

    public enum Kind: Decodable, Sendable, Equatable {
        case created, started, delivered, closed, cancelled, reopened
        case unknown(String)

        public init(from decoder: Decoder) throws {
            let value = try decoder.singleValueContainer().decode(String.self)
            self = switch value {
            case "created": .created
            case "started": .started
            case "delivered": .delivered
            case "closed": .closed
            case "cancelled": .cancelled
            case "reopened": .reopened
            default: .unknown(value)
            }
        }
    }
}

public struct CoreTaskCreate: Encodable, Sendable {
    public let title: String
    public let notes: String?

    public init(title: String, notes: String? = nil) {
        self.title = title
        self.notes = notes
    }
}

public struct CoreTaskEdit: Encodable, Sendable {
    public let title: String?
    public let notes: String?
    public let done: Bool?

    public init(title: String? = nil, notes: String? = nil, done: Bool? = nil) {
        self.title = title
        self.notes = notes
        self.done = done
    }
}

public struct CoreTaskWritten: Decodable, Sendable {
    public let id: TaskID
    public let manager: TaskManagerID
    public let title: TaskTitle
    public let notes: String
    public let quiet: Bool
    public let createdAt: Date
    public let updatedAt: Date
    public let doneAt: Date?
    public let reopenedAt: Date?
    public let seenAt: Date?
    public let externalRun: TaskExternalRun?

    private enum CodingKeys: String, CodingKey {
        case id, manager, title, notes, quiet
        case createdAt = "created_at"
        case updatedAt = "updated_at"
        case doneAt = "done_at"
        case reopenedAt = "reopened_at"
        case seenAt = "seen_at"
        case externalRun = "external_run"
    }
}
