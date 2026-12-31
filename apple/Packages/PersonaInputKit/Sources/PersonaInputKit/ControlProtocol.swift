import Foundation

/// Versioned control protocol between the Persona Link node and the Persona Input helper
/// (`--control` mode). It is deliberately separate from the legacy pixel-scroll records
/// (type 200) and the Phone Screen AX socket, which keep their own wire identities.
///
/// The framing is newline-delimited JSON after the shared token handshake:
/// the helper writes a `hello` line first, then one `request`/`result` line per message.
/// Every wire struct declares explicit snake_case `CodingKeys` matching the Go `proto.PersonaControl*`
/// JSON tags. The coders use `.useDefaultKeys` on purpose: Foundation's key converters rewrite JSON
/// keys before `CodingKeys` are matched, so combining them with explicit snake_case keys would turn
/// `window_id` into `windowId` and miss `case windowID = "window_id"`.
public enum ControlProtocol {
    public static let version = 1
    public static let helloType = "hello"
    public static let requestType = "request"
    public static let resultType = "result"
    public static let errorType = "error"
    public static let queueCapacity = 32

    public static func encoder() -> JSONEncoder {
        let e = JSONEncoder()
        e.keyEncodingStrategy = .useDefaultKeys
        return e
    }

    public static func decoder() -> JSONDecoder {
        let d = JSONDecoder()
        d.keyDecodingStrategy = .useDefaultKeys
        return d
    }
}

public struct ControlHello: Codable, Equatable, Sendable {
    public var type: String
    public var controlProtocolVersion: Int
    public var pid: Int32?
    public var accessibility: String?

    private enum CodingKeys: String, CodingKey {
        case type
        case controlProtocolVersion = "control_protocol_version"
        case pid
        case accessibility
    }

    public init(controlProtocolVersion: Int = ControlProtocol.version,
                pid: Int32? = nil, accessibility: String? = nil) {
        self.type = ControlProtocol.helloType
        self.controlProtocolVersion = controlProtocolVersion
        self.pid = pid
        self.accessibility = accessibility
    }
}

/// One interactive element in the compact semantic tree. Secure fields never carry a value.
public struct ControlElement: Codable, Equatable, Sendable {
    public var ref: String
    public var role: String
    public var title: String?
    public var identifier: String?
    public var help: String?
    public var enabled: Bool
    public var focused: Bool
    public var secure: Bool
    public var x: Int
    public var y: Int
    public var width: Int
    public var height: Int
    public var children: [String]

    private enum CodingKeys: String, CodingKey {
        case ref
        case role
        case title
        case identifier
        case help
        case enabled
        case focused
        case secure
        case x
        case y
        case width
        case height
        case children
    }

    public init(ref: String, role: String, title: String? = nil, identifier: String? = nil,
                help: String? = nil, enabled: Bool = true, focused: Bool = false, secure: Bool = false,
                x: Int = 0, y: Int = 0, width: Int = 0, height: Int = 0, children: [String] = []) {
        self.ref = ref; self.role = role; self.title = title; self.identifier = identifier
        self.help = help; self.enabled = enabled; self.focused = focused; self.secure = secure
        self.x = x; self.y = y; self.width = width; self.height = height; self.children = children
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        ref = try container.decode(String.self, forKey: .ref)
        role = try container.decode(String.self, forKey: .role)
        title = try container.decodeIfPresent(String.self, forKey: .title)
        identifier = try container.decodeIfPresent(String.self, forKey: .identifier)
        help = try container.decodeIfPresent(String.self, forKey: .help)
        // Go tags the zero-valued fields omitempty, so an omitted key means the Go zero value.
        enabled = try container.decodeIfPresent(Bool.self, forKey: .enabled) ?? false
        focused = try container.decodeIfPresent(Bool.self, forKey: .focused) ?? false
        secure = try container.decodeIfPresent(Bool.self, forKey: .secure) ?? false
        x = try container.decodeIfPresent(Int.self, forKey: .x) ?? 0
        y = try container.decodeIfPresent(Int.self, forKey: .y) ?? 0
        width = try container.decodeIfPresent(Int.self, forKey: .width) ?? 0
        height = try container.decodeIfPresent(Int.self, forKey: .height) ?? 0
        children = try container.decodeIfPresent([String].self, forKey: .children) ?? []
    }
}

public struct ControlTree: Codable, Equatable, Sendable {
    public var app: String?
    public var pid: Int?
    public var windowID: Int?
    public var revision: Int64
    public var rootRef: String?
    public var elements: [ControlElement]
    public var removed: [String]?
    public var changed: [String]?
    /// True when depth/node caps cut the traversal; childRefs never point outside `elements`.
    public var truncated: Bool

    private enum CodingKeys: String, CodingKey {
        case app
        case pid
        case windowID = "window_id"
        case revision
        case rootRef = "root_ref"
        case elements
        case removed
        case changed
        case truncated
    }

    public init(app: String? = nil, pid: Int? = nil, windowID: Int? = nil, revision: Int64,
                rootRef: String? = nil, elements: [ControlElement] = [],
                removed: [String]? = nil, changed: [String]? = nil, truncated: Bool = false) {
        self.app = app; self.pid = pid; self.windowID = windowID; self.revision = revision
        self.rootRef = rootRef; self.elements = elements
        self.removed = removed; self.changed = changed; self.truncated = truncated
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        app = try container.decodeIfPresent(String.self, forKey: .app)
        pid = try container.decodeIfPresent(Int.self, forKey: .pid)
        windowID = try container.decodeIfPresent(Int.self, forKey: .windowID)
        revision = try container.decode(Int64.self, forKey: .revision)
        rootRef = try container.decodeIfPresent(String.self, forKey: .rootRef)
        elements = try container.decodeIfPresent([ControlElement].self, forKey: .elements) ?? []
        removed = try container.decodeIfPresent([String].self, forKey: .removed)
        changed = try container.decodeIfPresent([String].self, forKey: .changed)
        // `truncated` is helper-only and absent from the Go PersonaControlTree wire struct.
        truncated = try container.decodeIfPresent(Bool.self, forKey: .truncated) ?? false
    }
}

public enum ControlActionOp: String, Codable, Sendable {
    case click
    case doubleClick = "double_click"
    case rightClick = "right_click"
    case fill
    case press
    case scroll
    case focus
    case wait
    case keyDown = "key_down"
    case keyUp = "key_up"
    case buttonDown = "button_down"
    /// Legacy alias accepted from the Go arbiter vocabulary.
    case mouseDown = "mouse_down"
    case buttonUp = "button_up"
    case mouseUp = "mouse_up"
    case releaseKeys = "release_keys"
    case safeRelease = "safe_release"
}

public struct ControlAction: Codable, Equatable, Sendable {
    public var op: ControlActionOp
    public var ref: String?
    public var x: Int?
    public var y: Int?
    /// Text for fill. Never log it; approved secrets arrive via the node's fill ticket, not model JSON.
    public var text: String?
    public var key: String?
    public var button: String?
    public var modifiers: [String]?
    public var direction: String?
    public var amount: Int?

    private enum CodingKeys: String, CodingKey {
        case op
        case ref
        case x
        case y
        case text
        case key
        case button
        case modifiers
        case direction
        case amount
    }

    public init(op: ControlActionOp, ref: String? = nil, x: Int? = nil, y: Int? = nil,
                text: String? = nil, key: String? = nil, button: String? = nil,
                modifiers: [String]? = nil, direction: String? = nil, amount: Int? = nil) {
        self.op = op; self.ref = ref; self.x = x; self.y = y; self.text = text; self.key = key
        self.button = button; self.modifiers = modifiers; self.direction = direction; self.amount = amount
    }
}

/// Indirect single-value box for the recursive `fallback` step. `indirect` moves the payload out of the line,
/// and the custom single-value coding keeps the wire shape transparent (`"fallback": { ... }`), matching Go's
/// `Fallback *ControlBatchStep \`json:"fallback,omitempty"\`` without an extra wrapper key.
private indirect enum ControlBatchStepBox: Codable, Equatable, Sendable {
    case step(ControlBatchStep)

    init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        self = .step(try container.decode(ControlBatchStep.self))
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        switch self {
        case .step(let step):
            try container.encode(step)
        }
    }
}

/// One typed step in a `ControlBatch` (persona_batch_v1). Kind selects the allowed fields; unknown kinds are
/// rejected fail-closed by the Go node before execution.
public struct ControlBatchStep: Codable, Equatable, Sendable {
    /// Maximum nesting depth of `fallback` steps accepted by the decoder (a root step plus up to this many levels).
    public static let maxFallbackDepth = 8

    public var kind: String
    public var id: String?
    public var timeoutMS: Int?
    public var ref: String?
    public var query: String?
    public var role: String?
    public var title: String?
    public var action: ControlAction?
    public var condition: String?
    public var assertion: String?
    public var expected: String?
    private var fallbackBox: ControlBatchStepBox?

    /// The single bounded deterministic fallback step; stored indirectly so the recursive value type is finite.
    public var fallback: ControlBatchStep? {
        get {
            guard case .step(let step) = fallbackBox else { return nil }
            return step
        }
        set { fallbackBox = newValue.map(ControlBatchStepBox.step) }
    }

    private enum CodingKeys: String, CodingKey {
        case kind
        case id
        case timeoutMS = "timeout_ms"
        case ref
        case query
        case role
        case title
        case action
        case condition
        case assertion
        case expected
        case fallbackBox = "fallback"
    }

    public init(kind: String, id: String? = nil, timeoutMS: Int? = nil, ref: String? = nil,
                query: String? = nil, role: String? = nil, title: String? = nil,
                action: ControlAction? = nil, condition: String? = nil, assertion: String? = nil,
                expected: String? = nil, fallback: ControlBatchStep? = nil) {
        self.kind = kind; self.id = id; self.timeoutMS = timeoutMS; self.ref = ref
        self.query = query; self.role = role; self.title = title; self.action = action
        self.condition = condition; self.assertion = assertion; self.expected = expected
        self.fallbackBox = fallback.map(ControlBatchStepBox.step)
    }

    public init(from decoder: Decoder) throws {
        // Guard recursion before decoding any child: reject payloads nested deeper than maxFallbackDepth.
        let fallbackDepth = decoder.codingPath.filter { $0.stringValue == CodingKeys.fallbackBox.stringValue }.count
        if fallbackDepth > Self.maxFallbackDepth {
            throw DecodingError.dataCorrupted(DecodingError.Context(
                codingPath: decoder.codingPath,
                debugDescription: "ControlBatchStep fallback nesting exceeds maxFallbackDepth (\(Self.maxFallbackDepth))"))
        }
        let container = try decoder.container(keyedBy: CodingKeys.self)
        kind = try container.decode(String.self, forKey: .kind)
        id = try container.decodeIfPresent(String.self, forKey: .id)
        timeoutMS = try container.decodeIfPresent(Int.self, forKey: .timeoutMS)
        ref = try container.decodeIfPresent(String.self, forKey: .ref)
        query = try container.decodeIfPresent(String.self, forKey: .query)
        role = try container.decodeIfPresent(String.self, forKey: .role)
        title = try container.decodeIfPresent(String.self, forKey: .title)
        action = try container.decodeIfPresent(ControlAction.self, forKey: .action)
        condition = try container.decodeIfPresent(String.self, forKey: .condition)
        assertion = try container.decodeIfPresent(String.self, forKey: .assertion)
        expected = try container.decodeIfPresent(String.self, forKey: .expected)
        fallbackBox = try container.decodeIfPresent(ControlBatchStepBox.self, forKey: .fallbackBox)
    }
}

/// Bounded typed batch DSL (persona_batch_v1). Every execution binds approval_revision, lease_epoch and
/// tree_revision; no arbitrary scripting runtime.
public struct ControlBatch: Codable, Equatable, Sendable {
    public var approvalRevision: Int64
    public var leaseEpoch: Int64
    public var treeRevision: Int64
    public var totalTimeoutMS: Int
    public var steps: [ControlBatchStep]

    private enum CodingKeys: String, CodingKey {
        case approvalRevision = "approval_revision"
        case leaseEpoch = "lease_epoch"
        case treeRevision = "tree_revision"
        case totalTimeoutMS = "total_timeout_ms"
        case steps
    }

    public init(approvalRevision: Int64 = 0, leaseEpoch: Int64 = 0, treeRevision: Int64 = 0,
                totalTimeoutMS: Int = 0, steps: [ControlBatchStep] = []) {
        self.approvalRevision = approvalRevision; self.leaseEpoch = leaseEpoch
        self.treeRevision = treeRevision; self.totalTimeoutMS = totalTimeoutMS; self.steps = steps
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        approvalRevision = try container.decodeIfPresent(Int64.self, forKey: .approvalRevision) ?? 0
        leaseEpoch = try container.decodeIfPresent(Int64.self, forKey: .leaseEpoch) ?? 0
        treeRevision = try container.decodeIfPresent(Int64.self, forKey: .treeRevision) ?? 0
        totalTimeoutMS = try container.decodeIfPresent(Int.self, forKey: .totalTimeoutMS) ?? 0
        steps = try container.decodeIfPresent([ControlBatchStep].self, forKey: .steps) ?? []
    }
}

/// Deterministic receipt for one executed or skipped batch step.
public struct ControlBatchStepReceipt: Codable, Equatable, Sendable {
    public var index: Int
    public var id: String?
    public var kind: String
    public var status: String
    public var code: String?
    public var reason: String?
    public var elapsedMS: Int64?
    public var treeRevision: Int64?
    public var leaseEpoch: Int64?
    public var resolvedRef: String?
    public var recoverUsed: Bool?

    private enum CodingKeys: String, CodingKey {
        case index
        case id
        case kind
        case status
        case code
        case reason
        case elapsedMS = "elapsed_ms"
        case treeRevision = "tree_revision"
        case leaseEpoch = "lease_epoch"
        case resolvedRef = "resolved_ref"
        case recoverUsed = "recover_used"
    }

    public init(index: Int, id: String? = nil, kind: String, status: String, code: String? = nil,
                reason: String? = nil, elapsedMS: Int64? = nil, treeRevision: Int64? = nil,
                leaseEpoch: Int64? = nil, resolvedRef: String? = nil, recoverUsed: Bool? = nil) {
        self.index = index; self.id = id; self.kind = kind; self.status = status
        self.code = code; self.reason = reason; self.elapsedMS = elapsedMS
        self.treeRevision = treeRevision; self.leaseEpoch = leaseEpoch
        self.resolvedRef = resolvedRef; self.recoverUsed = recoverUsed
    }
}

/// Structured result of one ControlBatch execution.
public struct ControlBatchReceipt: Codable, Equatable, Sendable {
    public var ok: Bool
    public var steps: [ControlBatchStepReceipt]?
    public var executed: Int
    public var halted: Bool?
    public var code: String?
    public var reason: String?
    public var leaseEpoch: Int64?
    public var humanEpoch: Int64?
    public var approvalRevision: Int64?
    public var treeRevision: Int64?
    public var elapsedMS: Int64?

    private enum CodingKeys: String, CodingKey {
        case ok
        case steps
        case executed
        case halted
        case code
        case reason
        case leaseEpoch = "lease_epoch"
        case humanEpoch = "human_epoch"
        case approvalRevision = "approval_revision"
        case treeRevision = "tree_revision"
        case elapsedMS = "elapsed_ms"
    }

    public init(ok: Bool, steps: [ControlBatchStepReceipt]? = nil, executed: Int = 0,
                halted: Bool? = nil, code: String? = nil, reason: String? = nil,
                leaseEpoch: Int64? = nil, humanEpoch: Int64? = nil,
                approvalRevision: Int64? = nil, treeRevision: Int64? = nil,
                elapsedMS: Int64? = nil) {
        self.ok = ok; self.steps = steps; self.executed = executed; self.halted = halted
        self.code = code; self.reason = reason; self.leaseEpoch = leaseEpoch
        self.humanEpoch = humanEpoch; self.approvalRevision = approvalRevision
        self.treeRevision = treeRevision; self.elapsedMS = elapsedMS
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        ok = try container.decodeIfPresent(Bool.self, forKey: .ok) ?? false
        steps = try container.decodeIfPresent([ControlBatchStepReceipt].self, forKey: .steps)
        executed = try container.decodeIfPresent(Int.self, forKey: .executed) ?? 0
        halted = try container.decodeIfPresent(Bool.self, forKey: .halted)
        code = try container.decodeIfPresent(String.self, forKey: .code)
        reason = try container.decodeIfPresent(String.self, forKey: .reason)
        leaseEpoch = try container.decodeIfPresent(Int64.self, forKey: .leaseEpoch)
        humanEpoch = try container.decodeIfPresent(Int64.self, forKey: .humanEpoch)
        approvalRevision = try container.decodeIfPresent(Int64.self, forKey: .approvalRevision)
        treeRevision = try container.decodeIfPresent(Int64.self, forKey: .treeRevision)
        elapsedMS = try container.decodeIfPresent(Int64.self, forKey: .elapsedMS)
    }
}

/// Read-only candidate reusable batch distilled from a successful trace; saving or promoting requires explicit owner
/// approval. Never carries raw secrets/credentials and never targets a protected app.
public struct ControlBatchCandidate: Codable, Equatable, Sendable {
    public var batch: ControlBatch
    public var targetApp: String
    public var sourceTraceID: String?
    public var redacted: Bool?
    public var readOnly: Bool?
    public var approval: String?
    public var ownerApprovalRevision: Int64?
    public var approvedBy: String?

    private enum CodingKeys: String, CodingKey {
        case batch
        case targetApp = "target_app"
        case sourceTraceID = "source_trace_id"
        case redacted
        case readOnly = "read_only"
        case approval
        case ownerApprovalRevision = "owner_approval_revision"
        case approvedBy = "approved_by"
    }

    public init(batch: ControlBatch, targetApp: String, sourceTraceID: String? = nil,
                redacted: Bool? = nil, readOnly: Bool? = nil, approval: String? = nil,
                ownerApprovalRevision: Int64? = nil, approvedBy: String? = nil) {
        self.batch = batch; self.targetApp = targetApp; self.sourceTraceID = sourceTraceID
        self.redacted = redacted; self.readOnly = readOnly; self.approval = approval
        self.ownerApprovalRevision = ownerApprovalRevision; self.approvedBy = approvedBy
    }
}

public struct ControlRequest: Codable, Sendable {
    /// Envelope id echoed by the result so the Go client can correlate responses.
    public var id: Int?
    /// Envelope type ("request" on the wire; the result uses "result").
    public var type: String?
    public var session: String?
    /// status | open_lease | release_lease | tree | act | batch | preempt | reconnect | release | close | safe_release
    public var op: String
    public var app: String?
    public var pid: Int?
    public var windowID: Int?
    public var treeRevision: Int64?
    public var approvalRevision: Int64?
    public var leaseEpoch: Int64?
    /// Lower bound for the epoch assigned on (re)open; a restarted helper aligns its counter to it.
    public var minEpoch: Int64?
    public var humanEpoch: Int64?
    public var ref: String?
    public var action: ControlAction?
    public var actions: [ControlAction]?
    /// Typed ControlBatch DSL for op "batch" (persona_batch_v1).
    public var batch: ControlBatch?
    public var waitMS: Int?
    public var diff: Bool?
    public var reason: String?

    private enum CodingKeys: String, CodingKey {
        case id
        case type
        case session
        case op
        case app
        case pid
        case windowID = "window_id"
        case treeRevision = "tree_revision"
        case approvalRevision = "approval_revision"
        case leaseEpoch = "lease_epoch"
        case minEpoch = "min_epoch"
        case humanEpoch = "human_epoch"
        case ref
        case action
        case actions
        case batch
        case waitMS = "wait_ms"
        case diff
        case reason
    }

    public init(op: String, session: String? = nil, batch: ControlBatch? = nil) {
        self.op = op; self.session = session; self.batch = batch
    }
}

public struct ControlResult: Codable, Sendable {
    /// Echoed request id; the Go client requires equality with the wire id.
    public var id: Int?
    /// Always "result" on the wire.
    public var type: String?
    public var ok: Bool
    public var op: String?
    public var code: String?
    public var reason: String?
    public var tree: ControlTree?
    public var leaseEpoch: Int64?
    public var humanEpoch: Int64?
    public var approvalRevision: Int64?
    public var treeRevision: Int64?
    public var accepted: Int?
    public var releasedModifiers: [String]?
    public var releasedButtons: [String]?
    public var safeReleased: Bool?
    public var queueDepth: Int?
    /// Structured per-step receipt for a typed ControlBatch execution (persona_batch_v1).
    public var batch: ControlBatchReceipt?

    private enum CodingKeys: String, CodingKey {
        case id
        case type
        case ok
        case op
        case code
        case reason
        case tree
        case leaseEpoch = "lease_epoch"
        case humanEpoch = "human_epoch"
        case approvalRevision = "approval_revision"
        case treeRevision = "tree_revision"
        case accepted
        case releasedModifiers = "released_modifiers"
        case releasedButtons = "released_buttons"
        case safeReleased = "safe_released"
        case queueDepth = "queue_depth"
        case batch
    }

    public init(id: Int? = nil, type: String? = ControlProtocol.resultType,
                ok: Bool, op: String? = nil, code: String? = nil, reason: String? = nil,
                tree: ControlTree? = nil, batch: ControlBatchReceipt? = nil) {
        self.id = id; self.type = type; self.ok = ok; self.op = op; self.code = code; self.reason = reason
        self.tree = tree; self.batch = batch
    }
}

/// Stable element references: a path-derived id within one revision. The same AX node keeps its ref across
/// revisions as long as its role/identifier/path is unchanged; the differ reports the rest as removed/changed.
public enum ElementRef {
    public static func make(pid: Int, path: [Int], role: String, identifier: String?) -> String {
        let pathText = path.map(String.init).joined(separator: ".")
        let ident = identifier?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let suffix = ident.isEmpty ? "" : ":" + ident
        return "e:\(pid):\(pathText)\(suffix)"
    }
}

/// Computes the dirty diff between two semantic trees by stable ref.
public struct TreeDiff: Sendable {
    public var changed: [String]
    public var removed: [String]
    public var added: [String]

    public init(changed: [String], removed: [String], added: [String]) {
        self.changed = changed; self.removed = removed; self.added = added
    }
}

public enum ControlTreeDiffer {
    public static func diff(previous: ControlTree?, current: ControlTree) -> TreeDiff {
        let old = Dictionary(uniqueKeysWithValues: (previous?.elements ?? []).map { ($0.ref, $0) })
        var changed: [String] = []
        var added: [String] = []
        for element in current.elements {
            if let before = old[element.ref] {
                if before != element { changed.append(element.ref) }
            } else {
                added.append(element.ref)
            }
        }
        let currentRefs = Set(current.elements.map(\.ref))
        let removed = old.keys.filter { !currentRefs.contains($0) }.sorted()
        return TreeDiff(changed: changed.sorted(), removed: removed, added: added.sorted())
    }

    /// Returns a copy of current with removed/changed populated for the wire.
    public static func withDiff(previous: ControlTree?, current: ControlTree) -> ControlTree {
        let d = diff(previous: previous, current: current)
        var tree = current
        tree.removed = d.removed
        tree.changed = d.changed
        return tree
    }
}

extension ControlElement {
    /// Center of the element's frame in global display points, or nil when the frame is missing/empty.
    public func centerPoint() -> (x: Int, y: Int)? {
        guard width > 0, height > 0 else { return nil }
        return (x + width / 2, y + height / 2)
    }
}

/// Where a mouse action should be delivered. Pure so the resolution rules can be unit tested without AppKit.
public enum ControlTargetResolution: Equatable, Sendable {
    case point(x: Int, y: Int)
    case lastPoint
    case unavailable
}

public enum ControlTargetResolver {
    /// Resolves an action target from explicit coordinates, an element ref, or the last pointer location for
    /// pure release ops. Missing/invalid targets are `.unavailable`; callers must fail closed instead of clicking (0,0).
    public static func resolve(_ action: ControlAction,
                              elements: [String: ControlElement]) -> ControlTargetResolution {
        if let x = action.x, let y = action.y {
            return .point(x: x, y: y)
        }
        if action.x != nil || action.y != nil {
            // Half-specified coordinates are invalid rather than silently defaulting the other axis.
            return .unavailable
        }
        if let ref = action.ref, !ref.isEmpty {
            guard let center = elements[ref]?.centerPoint() else { return .unavailable }
            return .point(x: center.x, y: center.y)
        }
        if action.op == .buttonUp || action.op == .mouseUp {
            return .lastPoint
        }
        return .unavailable
    }
}
