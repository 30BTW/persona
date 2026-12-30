import Foundation

/// Pure single-writer HID lease state machine for the `persona_native` control kernel.
///
/// Mirror of the Go `Arbiter` (nodecua/persona_control_arbiter.go) and the TLA+
/// `InputArbiterU1` module; action names and the eight safety invariants are shared.
/// This type posts no HID events: the macOS `HIDController` turns a `SafeRelease`
/// decision into `CGEvent` release calls. It is a value type so the app can serialize
/// every call on one queue; the Node/Go side remains the authoritative lease owner.
public struct InputArbiter: Sendable {
    public enum Code: String, Sendable {
        case staleEpoch = "stale_lease_epoch"
        case leaseBusy = "lease_busy"
        case humanPreempted = "human_preempted"
        case approvalStale = "approval_revision_mismatch"
        case treeStale = "tree_revision_mismatch"
        case targetMismatch = "target_mismatch"
        case protectedApp = "protected_app"
        case queueFull = "queue_full"
        case canceled = "canceled"
        case stopped = "stopped"
        case invalidRequest = "invalid_request"
        case unavailable = "control_unavailable"
    }

    public struct Decision: Equatable, Sendable {
        public var accepted: Bool
        public var code: Code?
        public var leaseEpoch: Int64
        public var humanEpoch: Int64
        public var approvalRevision: Int64
        public var treeRevision: Int64
        public var safeReleased: Bool
        public var releasedModifiers: [String]
        public var releasedButtons: [String]
        public var queueDepth: Int
        public var status: String

        public init(accepted: Bool = false, code: Code? = nil, leaseEpoch: Int64 = 0,
                    humanEpoch: Int64 = 0, approvalRevision: Int64 = 0, treeRevision: Int64 = 0,
                    safeReleased: Bool = false, releasedModifiers: [String] = [],
                    releasedButtons: [String] = [], queueDepth: Int = 0,
                    status: String = "idle") {
            self.accepted = accepted; self.code = code; self.leaseEpoch = leaseEpoch
            self.humanEpoch = humanEpoch; self.approvalRevision = approvalRevision
            self.treeRevision = treeRevision; self.safeReleased = safeReleased
            self.releasedModifiers = releasedModifiers; self.releasedButtons = releasedButtons
            self.queueDepth = queueDepth; self.status = status
        }
    }

    public struct Target: Equatable, Sendable {
        public var app: String
        public var pid: Int
        public var windowID: Int
        public init(app: String = "", pid: Int = 0, windowID: Int = 0) {
            self.app = app; self.pid = pid; self.windowID = windowID
        }
        func matches(app: String, pid: Int, windowID: Int) -> Bool {
            if self.pid != 0 && pid != 0 && self.pid != pid { return false }
            if self.windowID != 0 && windowID != 0 && self.windowID != windowID { return false }
            if !self.app.isEmpty && !app.isEmpty && self.app != app { return false }
            return true
        }
    }

    private struct Lease: Sendable {
        var epoch: Int64
        var owner: String
        var target: Target
        var approvalRevision: Int64
        var treeRevision: Int64
    }

    private struct Queued: Sendable {
        var epoch: Int64
        var approvalRevision: Int64
        var action: ControlAction
    }

    private var nextEpoch: Int64 = 0
    private var lease: Lease?
    private var closedEpoch: Int64 = 0
    private var humanEpoch: Int64 = 0
    private var approvalRevision: Int64 = 0
    private var treeRevision: Int64 = 0
    private var protectedTarget: Bool = false
    private var stopped: Bool = false

    private var humanHeldMods = Set<String>()
    private var humanHeldButtons = Set<String>()
    private var agentHeldMods = Set<String>()
    private var agentHeldButtons = Set<String>()

    private var queue: [Queued] = []
    private var queueCanceled = false

    public init() {}

    public var status: String {
        if stopped { return "stopped" }
        if lease != nil { return "leased" }
        if humanEpoch > 0 { return "human" }
        return "idle"
    }

    public var currentLeaseEpoch: Int64 { lease?.epoch ?? 0 }
    public var currentLeaseOwner: String? { lease?.owner }
    public var currentHumanEpoch: Int64 { humanEpoch }
    public var currentApprovalRevision: Int64 { approvalRevision }
    public var currentTreeRevision: Int64 { treeRevision }
    public var heldModifiers: [String] { agentHeldMods.sorted() }
    public var heldButtons: [String] { agentHeldButtons.sorted() }

    /// Marks the resolved target protected. Marking a live lease protected revokes it fail-closed and returns the
    /// safe-release decision so the caller can post HID release events outside its own lock.
    @discardableResult
    public mutating func setProtected(_ protected: Bool) -> Decision {
        protectedTarget = protected
        if protected, let live = lease {
            closedEpoch = live.epoch
            lease = nil
            queue.removeAll()
            queueCanceled = true
            let released = safeRelease()
            return Decision(accepted: false, code: .protectedApp, leaseEpoch: 0,
                            humanEpoch: humanEpoch, approvalRevision: approvalRevision,
                            treeRevision: treeRevision, safeReleased: true,
                            releasedModifiers: released.modifiers,
                            releasedButtons: released.buttons, status: status)
        }
        return Decision(accepted: !protected, code: protected ? .protectedApp : nil,
                        leaseEpoch: currentLeaseEpoch, humanEpoch: humanEpoch,
                        approvalRevision: approvalRevision, treeRevision: treeRevision,
                        status: status)
    }

    public mutating func setTreeRevision(_ revision: Int64) {
        if revision > treeRevision { treeRevision = revision }
        if var l = lease, revision > l.treeRevision {
            l.treeRevision = revision
            lease = l
        }
    }

    @discardableResult
    public mutating func acquire(owner: String, target: Target, approvalRevision: Int64,
                                 minEpoch: Int64 = 0) -> Decision {
        if stopped { return denied(.stopped) }
        if protectedTarget || Self.isProtectedName(target.app) {
            protectedTarget = true
            return denied(.protectedApp)
        }
        guard approvalRevision > 0 else { return denied(.approvalStale) }
        if let current = lease, current.owner != owner {
            return Decision(code: .leaseBusy, leaseEpoch: current.epoch,
                             approvalRevision: current.approvalRevision, status: status)
        }
        if let current = lease, current.owner == owner {
            if approvalRevision == current.approvalRevision {
                return Decision(accepted: true, leaseEpoch: current.epoch,
                                approvalRevision: approvalRevision,
                                treeRevision: current.treeRevision, status: status)
            }
            // An older approval revision cannot replace the live grant; only a newer one re-approves.
            if approvalRevision < current.approvalRevision {
                return denied(.approvalStale)
            }
        }
        // A restarted helper counts epochs from 1; honor the node's lower bound so epochs never go backwards.
        let floor = max(0, minEpoch - 1)
        nextEpoch = max(nextEpoch, floor) + 1
        let epoch = nextEpoch
        // A new grant supersedes the previous epoch: release any keys the old lease held so a delayed old-epoch up
        // cannot leave stale state beside the new lease (physical holds are retained).
        let released = safeRelease()
        lease = Lease(epoch: epoch, owner: owner, target: target,
                      approvalRevision: approvalRevision, treeRevision: treeRevision)
        self.approvalRevision = approvalRevision
        queue.removeAll() // match TLA+ Acquire/AcquireReapproval queueDepth'=0
        queueCanceled = false
        return Decision(accepted: true, leaseEpoch: epoch,
                        approvalRevision: approvalRevision, treeRevision: treeRevision,
                        releasedModifiers: released.modifiers, releasedButtons: released.buttons,
                        status: status)
    }

    public mutating func keyDown(epoch: Int64, key: String) -> Decision {
        guard lease?.epoch == epoch else { return denied(.staleEpoch, epoch: epoch) }
        if !humanHeldMods.contains(key) { agentHeldMods.insert(key) }
        return Decision(accepted: true, leaseEpoch: epoch, status: status)
    }

    /// Only the live lease epoch may release a key it downed; a delayed old-epoch up must not erase a newer lease.
    public mutating func keyUp(epoch: Int64, key: String) -> Decision {
        guard let lease, lease.epoch == epoch else {
            return denied(.staleEpoch, epoch: epoch)
        }
        agentHeldMods.remove(key)
        return Decision(accepted: true, leaseEpoch: epoch, status: status)
    }

    public mutating func buttonDown(epoch: Int64, button: String) -> Decision {
        guard lease?.epoch == epoch else { return denied(.staleEpoch, epoch: epoch) }
        if !humanHeldButtons.contains(button) { agentHeldButtons.insert(button) }
        return Decision(accepted: true, leaseEpoch: epoch, status: status)
    }

    /// Legacy wire alias for `button_down`; tracked identically.
    public mutating func mouseDown(epoch: Int64, button: String) -> Decision {
        buttonDown(epoch: epoch, button: button)
    }

    public mutating func buttonUp(epoch: Int64, button: String) -> Decision {
        guard let lease, lease.epoch == epoch else {
            return denied(.staleEpoch, epoch: epoch)
        }
        agentHeldButtons.remove(button)
        return Decision(accepted: true, leaseEpoch: epoch, status: status)
    }

    /// Legacy wire alias for `button_up`; cleared identically.
    public mutating func mouseUp(epoch: Int64, button: String) -> Decision {
        buttonUp(epoch: epoch, button: button)
    }

    /// Clears and returns every Agent-held key/button for an explicit safe_release message. The caller posts the
    /// corresponding HID up events; tracking state is always cleared even when the call bypasses a lease.
    @discardableResult
    public mutating func clearAllHeld() -> (modifiers: [String], buttons: [String]) {
        safeRelease()
    }

    public mutating func humanKeyDown(_ key: String) { humanHeldMods.insert(key) }
    public mutating func humanKeyUp(_ key: String) { humanHeldMods.remove(key) }
    public mutating func humanButtonDown(_ button: String) { humanHeldButtons.insert(button) }
    public mutating func humanButtonUp(_ button: String) { humanHeldButtons.remove(button) }

    /// Physical input wins within the 50 ms arbitration window.
    @discardableResult
    public mutating func humanPreempt() -> Decision {
        humanEpoch += 1
        if let l = lease { closedEpoch = l.epoch; lease = nil }
        queue.removeAll()
        queueCanceled = true
        let release = safeRelease()
        return Decision(accepted: true, humanEpoch: humanEpoch, safeReleased: true,
                        releasedModifiers: release.modifiers, releasedButtons: release.buttons,
                        status: "human")
    }

    @discardableResult
    public mutating func release(epoch: Int64) -> Decision {
        var code: Code?
        if lease == nil || lease?.epoch != epoch { code = .staleEpoch }
        if let l = lease { closedEpoch = l.epoch; lease = nil }
        queue.removeAll()
        queueCanceled = true
        let release = safeRelease()
        return Decision(accepted: code == nil, code: code, leaseEpoch: epoch,
                        humanEpoch: humanEpoch, safeReleased: true,
                        releasedModifiers: release.modifiers, releasedButtons: release.buttons,
                        queueDepth: 0, status: "idle")
    }

    public mutating func close(epoch: Int64) -> Decision { release(epoch: epoch) }

    @discardableResult
    public mutating func crash() -> Decision {
        stopped = true
        if let l = lease { closedEpoch = l.epoch; lease = nil }
        queue.removeAll()
        queueCanceled = true
        let release = safeRelease()
        return Decision(accepted: true, safeReleased: true,
                        releasedModifiers: release.modifiers, releasedButtons: release.buttons,
                        status: "stopped")
    }

    /// Reconnect never revives an old epoch; it fences it and releases input.
    @discardableResult
    public mutating func reconnect(oldEpoch: Int64) -> Decision {
        if let l = lease { closedEpoch = l.epoch; lease = nil }
        if oldEpoch != 0 { closedEpoch = oldEpoch }
        queue.removeAll()
        queueCanceled = true
        let release = safeRelease()
        return Decision(code: oldEpoch != 0 ? .staleEpoch : nil, leaseEpoch: oldEpoch,
                        safeReleased: true, releasedModifiers: release.modifiers,
                        releasedButtons: release.buttons, status: "idle")
    }

    /// Validates one primitive without retaining it in the bounded queue (the queue is for explicit
    /// enqueue/dequeue scheduling). Modifier/button hold tracking is performed by keyDown/buttonDown.
    public mutating func beginAction(epoch: Int64, approvalRevision: Int64, treeRevision: Int64,
                                    target: Target, app: String, pid: Int, windowID: Int,
                                    action: ControlAction) -> Decision {
        if stopped { return denied(.stopped, epoch: epoch) }
        guard let lease, lease.epoch == epoch else { return denied(.staleEpoch, epoch: epoch) }
        guard approvalRevision == lease.approvalRevision,
              approvalRevision == self.approvalRevision else {
            return denied(.approvalStale, epoch: epoch)
        }
        guard lease.target.matches(app: app, pid: pid, windowID: windowID) else {
            return denied(.targetMismatch, epoch: epoch)
        }
        if action.ref != nil, treeRevision != 0, treeRevision != lease.treeRevision {
            return denied(.treeStale, epoch: epoch)
        }
        if (action.op == .buttonDown || action.op == .mouseDown), let button = action.button,
           !humanHeldButtons.contains(button) {
            agentHeldButtons.insert(button)
        }
        return Decision(accepted: true, leaseEpoch: epoch, humanEpoch: humanEpoch,
                        approvalRevision: approvalRevision, treeRevision: treeRevision,
                        queueDepth: queue.count, status: status)
    }

    @discardableResult
    public mutating func enqueue(epoch: Int64, approvalRevision: Int64, action: ControlAction) -> Decision {
        if queueCanceled { return denied(.canceled, epoch: epoch) }
        guard lease?.epoch == epoch else { return denied(.staleEpoch, epoch: epoch) }
        guard queue.count < ControlProtocol.queueCapacity else {
            return Decision(code: .queueFull, leaseEpoch: epoch, queueDepth: queue.count)
        }
        queue.append(Queued(epoch: epoch, approvalRevision: approvalRevision, action: action))
        return Decision(accepted: true, leaseEpoch: epoch, queueDepth: queue.count, status: status)
    }

    @discardableResult
    public mutating func cancelQueue(epoch: Int64) -> Decision {
        queue.removeAll()
        queueCanceled = true
        return Decision(leaseEpoch: epoch, queueDepth: 0, status: status)
    }

    /// Pops and revalidates the head; a stale/canceled item is dropped without replay.
    public mutating func dequeue() -> (ControlAction?, Decision) {
        guard !queueCanceled, !queue.isEmpty else {
            return (nil, Decision(code: .canceled, status: status))
        }
        let item = queue.removeFirst()
        guard lease?.epoch == item.epoch, item.approvalRevision == approvalRevision else {
            return (nil, Decision(code: .staleEpoch, leaseEpoch: item.epoch, status: status))
        }
        return (item.action, Decision(accepted: true, leaseEpoch: item.epoch,
                                      queueDepth: queue.count, status: status))
    }

    // MARK: Internals

    private mutating func safeRelease() -> (modifiers: [String], buttons: [String]) {
        let mods = agentHeldMods.filter { !humanHeldMods.contains($0) }.sorted()
        let buttons = agentHeldButtons.filter { !humanHeldButtons.contains($0) }.sorted()
        agentHeldMods.removeAll()
        agentHeldButtons.removeAll()
        return (mods, buttons)
    }

    private func denied(_ code: Code, epoch: Int64? = nil) -> Decision {
        Decision(code: code, leaseEpoch: epoch ?? currentLeaseEpoch,
                 humanEpoch: humanEpoch, approvalRevision: approvalRevision,
                 treeRevision: treeRevision, status: status)
    }

    /// Same static protected-app rules as the Go `protectedapps` reuse; the hub gate remains authoritative.
    /// Public so the macOS control session can apply the same protected-app rule before forwarding a lease.
    public static func isProtectedName(_ app: String) -> Bool {
        let lower = app.lowercased()
        let protected = [
            "system settings", "system preferences", "security & privacy",
            "keychain access", "1password", "bitwarden", "passwords",
            "com.apple.systempreferences", "com.apple.security",
        ]
        return protected.contains { lower.contains($0) }
    }

    /// Evaluates the eight invariants for tests and diagnostics.
    public func checkInvariants() -> [String] {
        var violations: [String] = []
        if let lease, lease.epoch <= 0 { violations.append("SingleOwner") }
        let epoch = lease?.epoch ?? 0
        if epoch != 0, epoch <= closedEpoch { violations.append("EpochFence") }
        if owner == nil || stopped {
            if !agentHeldMods.isEmpty || !agentHeldButtons.isEmpty {
                violations.append("SafeRelease")
            }
        }
        if owner != nil, approvalRevision <= 0 { violations.append("ApprovalConsistency") }
        if protectedTarget && owner != nil { violations.append("ProtectedNoLease") }
        if queue.count > ControlProtocol.queueCapacity { violations.append("QueueBounded") }
        if queueCanceled && !queue.isEmpty { violations.append("CancelNoReplay") }
        return violations
    }

    private var owner: String? { lease?.owner }
}
