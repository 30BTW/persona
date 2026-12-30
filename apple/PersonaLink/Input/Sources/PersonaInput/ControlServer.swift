import Foundation
import PersonaInputKit
#if os(macOS)
import AppKit
import ApplicationServices

/// Resolves the requested target against the live workspace and applies the pure protection policy.
enum TargetProtection {
    /// Reads the running applications and frontmost app from NSWorkspace, then resolves the request with
    /// `TargetPolicy.resolve`, which decides protection and yields the real positive pid.
    static func resolve(app: String?, pid: Int?) -> TargetPolicy.Resolution {
        let workspace = NSWorkspace.shared
        // Skip terminating processes at the source; TargetPolicy.resolve also filters isTerminated as defense in depth.
        let running = workspace.runningApplications
            .filter { !$0.isTerminated }
            .map { RunningAppInfo(runningApp: $0) }
        let frontmost = workspace.frontmostApplication
            .flatMap { $0.isTerminated ? nil : RunningAppInfo(runningApp: $0) }
        return TargetPolicy.resolve(app: app, pid: pid, runningApps: running, frontmost: frontmost)
    }

    /// Refusal result for an unresolved target. `protected_app` is reserved for protected apps; a missing
    /// running app or pid uses `TargetPolicy.targetNotFoundCode`, and several matching processes use
    /// `TargetPolicy.ambiguousTargetCode`.
    static func failure(_ resolution: TargetPolicy.Resolution, op: String) -> ControlResult? {
        switch resolution {
        case .resolved:
            return nil
        case .protected(let reason), .notFound(let reason), .ambiguous(_, let reason):
            return ControlResult(ok: false, op: op, code: resolution.refusalCode, reason: reason)
        }
    }
}

private extension RunningAppInfo {
    init(runningApp app: NSRunningApplication) {
        self.init(pid: Int(app.processIdentifier),
                  localizedName: app.localizedName,
                  bundleIdentifier: app.bundleIdentifier,
                  isActive: app.isActive,
                  isRegular: app.activationPolicy == .regular,
                  isTerminated: app.isTerminated)
    }
}

/// Line-delimited JSON reader over the helper socket (the existing UnixSocket delivers arbitrary chunks).
final class LineReader {
    private let socket: UnixSocket
    private var buffer = Data()

    init(socket: UnixSocket) { self.socket = socket }

    func nextLine() throws -> Data? {
        while true {
            if let newline = buffer.firstIndex(of: 0x0A) {
                let line = buffer.subdata(in: buffer.startIndex..<newline)
                buffer.removeSubrange(buffer.startIndex...newline)
                return line
            }
            let chunk = try socket.read()
            if chunk.isEmpty {
                if buffer.isEmpty { return nil }
                let rest = buffer
                buffer.removeAll()
                return rest
            }
            buffer.append(contentsOf: chunk)
        }
    }
}

/// One control session: the pure arbiter, the HID controller, the passive human-input tap and the AX tree.
/// All mutable state is guarded by `lock`; the CGEvent tap callback only enters this lock briefly.
final class ControlSession {
    typealias TargetResolver = (_ app: String?, _ pid: Int?) -> TargetPolicy.Resolution
    typealias HIDRelease = (_ modifiers: [String], _ buttons: [String]) -> Void

    private let lock = NSLock()
    /// Internal so tests can inspect lease/held state; production access goes through `lock`.
    var arbiter = InputArbiter()
    private let hid: HIDController
    private let resolveTarget: TargetResolver
    private let releaseHID: HIDRelease
    private lazy var tap: HumanInputTap = HumanInputTap { [weak self] in
        self?.humanInput()
    }
    private var tapStarted = false
    private var treeIndex: [String: AXUIElement] = [:]
    private var elementFrames: [String: ControlElement] = [:]

    init(hid: HIDController = HIDController(),
         resolveTarget: @escaping TargetResolver = { TargetProtection.resolve(app: $0, pid: $1) },
         releaseHID: HIDRelease? = nil) {
        self.hid = hid
        self.resolveTarget = resolveTarget
        self.releaseHID = releaseHID ?? { modifiers, buttons in
            hid.release(modifiers: modifiers, buttons: buttons)
        }
    }

    /// Testing hook: true while `lock` is held on this thread or another (NSLock is not recursive).
    var isLockHeld: Bool {
        if lock.try() {
            lock.unlock()
            return false
        }
        return true
    }

    func startTap() {
        lock.lock()
        let started = tapStarted
        lock.unlock()
        if !started, tap.start() {
            lock.lock(); tapStarted = true; lock.unlock()
        }
    }

    func stop() {
        tap.stop()
        lock.lock()
        let epoch = arbiter.currentLeaseEpoch
        let decision = arbiter.release(epoch: epoch)
        lock.unlock()
        releaseHID(decision.releasedModifiers, decision.releasedButtons)
    }

    private func humanInput() {
        lock.lock()
        let decision = arbiter.humanPreempt()
        lock.unlock()
        releaseHID(decision.releasedModifiers, decision.releasedButtons)
    }

    func handle(_ request: ControlRequest) -> ControlResult {
        switch request.op {
        case "status":
            return statusResult()

        case "open_lease":
            let resolution = resolveTarget(request.app, request.pid)
            let owner = request.session ?? "node"
            let target = InputArbiter.Target(app: request.app ?? "", pid: request.pid ?? 0,
                                             windowID: request.windowID ?? 0)
            let outcome: (result: ControlResult, release: LeaseRelease?) = lock.withLock {
                switch resolution {
                case .resolved:
                    _ = arbiter.setProtected(false)
                    let d = arbiter.acquire(owner: owner, target: target,
                                            approvalRevision: request.approvalRevision ?? 0,
                                            minEpoch: request.minEpoch ?? 0)
                    let release = Self.releaseForSupersededLease(d)
                    return (Self.result(from: d, op: request.op), release)

                case .protected:
                    // Protected targets revoke fail-closed regardless of owner; the release is posted outside lock.
                    let protection = arbiter.setProtected(true)
                    let d = arbiter.acquire(owner: owner, target: target,
                                            approvalRevision: request.approvalRevision ?? 0,
                                            minEpoch: request.minEpoch ?? 0)
                    var result = Self.result(from: d, op: request.op)
                    guard protection.safeReleased else { return (result, nil) }
                    result.releasedModifiers = protection.releasedModifiers
                    result.releasedButtons = protection.releasedButtons
                    result.safeReleased = protection.safeReleased
                    return (result, LeaseRelease(modifiers: protection.releasedModifiers,
                                                 buttons: protection.releasedButtons))

                case .notFound(let reason):
                    _ = arbiter.setProtected(false)
                    return Self.refusedOpenLease(arbiter: &arbiter, owner: owner, op: request.op,
                                                 code: TargetPolicy.targetNotFoundCode, reason: reason)

                case .ambiguous(_, let reason):
                    _ = arbiter.setProtected(false)
                    return Self.refusedOpenLease(arbiter: &arbiter, owner: owner, op: request.op,
                                                 code: TargetPolicy.ambiguousTargetCode, reason: reason)
                }
            }
            if let release = outcome.release {
                releaseHID(release.modifiers, release.buttons)
            }
            return outcome.result

        case "tree":
            let resolution = resolveTarget(request.app, request.pid)
            if let failure = TargetProtection.failure(resolution, op: "tree") {
                return failure
            }
            guard case .resolved(let app, let pid) = resolution,
                  let snapshot = AXTreeBuilder.build(app: app, pid: pid, windowID: request.windowID) else {
                return ControlResult(ok: false, op: "tree", code: TargetPolicy.targetNotFoundCode,
                                     reason: "target app could not be resolved")
            }
            lock.withLock {
                arbiter.setTreeRevision(snapshot.tree.revision)
                treeIndex = snapshot.index
                elementFrames = Dictionary(snapshot.tree.elements.map { ($0.ref, $0) },
                                           uniquingKeysWith: { first, _ in first })
            }
            return ControlResult(ok: true, op: "tree", tree: snapshot.tree)

        case "act", "batch":
            return executeWrite(request)

        case "preempt":
            lock.lock()
            let d = arbiter.humanPreempt()
            lock.unlock()
            releaseHID(d.releasedModifiers, d.releasedButtons)
            return Self.result(from: d, op: "preempt")

        case "reconnect":
            lock.lock()
            let d = arbiter.reconnect(oldEpoch: request.leaseEpoch ?? 0)
            lock.unlock()
            releaseHID(d.releasedModifiers, d.releasedButtons)
            return Self.result(from: d, op: "reconnect")

        case "release", "release_lease", "close":
            let epoch = request.leaseEpoch ?? 0
            lock.lock()
            let d = arbiter.release(epoch: epoch)
            lock.unlock()
            releaseHID(d.releasedModifiers, d.releasedButtons)
            if request.op == "close" { tap.stop() }
            return Self.result(from: d, op: request.op)

        case "safe_release":
            // The arbiter is the source of truth for what is still held; clear its tracking before posting HID ups.
            lock.lock()
            let held = arbiter.clearAllHeld()
            lock.unlock()
            let mods = held.modifiers.isEmpty ? (request.action?.modifiers ?? []) : held.modifiers
            let buttons = held.buttons.isEmpty
                ? (request.action?.button.map { [$0] } ?? [])
                : held.buttons
            releaseHID(mods, buttons)
            var r = ControlResult(ok: true, op: "safe_release")
            r.safeReleased = true
            return r

        default:
            return ControlResult(ok: false, op: request.op, code: InputArbiter.Code.invalidRequest.rawValue,
                                 reason: "unknown control op \(request.op)")
        }
    }

    private func executeWrite(_ request: ControlRequest) -> ControlResult {
        let resolution = resolveTarget(request.app, request.pid)
        if let failure = TargetProtection.failure(resolution, op: request.op) {
            return failure
        }
        var actions = request.actions ?? []
        if let action = request.action { actions.insert(action, at: 0) }
        guard !actions.isEmpty else {
            return ControlResult(ok: false, op: request.op, code: InputArbiter.Code.invalidRequest.rawValue, reason: "no action")
        }

        let epoch = request.leaseEpoch ?? 0
        let approval = request.approvalRevision ?? 0
        let treeRevision = request.treeRevision ?? 0
        let target = InputArbiter.Target(app: request.app ?? "",
                                         pid: request.pid ?? 0,
                                         windowID: request.windowID ?? 0)
        var accepted = 0
        var last: InputArbiter.Decision?
        for action in actions {
            // Track modifiers for the duration of a high-level primitive; raw down/up ops are persistent.
            let modifiers = action.modifiers ?? []
            lock.lock()
            var downOK = true
            for mod in modifiers {
                let d = arbiter.keyDown(epoch: epoch, key: mod)
                if !d.accepted { downOK = false; last = d; break }
            }
            if downOK {
                let begin = arbiter.beginAction(epoch: epoch, approvalRevision: approval,
                                                treeRevision: treeRevision, target: target,
                                                app: request.app ?? "", pid: request.pid ?? 0,
                                                windowID: request.windowID ?? 0, action: action)
                if !begin.accepted { downOK = false; last = begin }
            }
            lock.unlock()

            if !downOK, let decision = last {
                return Self.result(from: decision, op: request.op, accepted: accepted)
            }

            if let failure = perform(action) {
                // Roll back the optimistic held state added before the helper-side action failed.
                lock.lock()
                for mod in modifiers.reversed() { _ = arbiter.keyUp(epoch: epoch, key: mod) }
                if action.op == .buttonDown || action.op == .mouseDown, let button = action.button {
                    _ = arbiter.buttonUp(epoch: epoch, button: button)
                }
                lock.unlock()

                var result = ControlResult(ok: false, op: request.op,
                                           code: failure.code, reason: failure.reason)
                result.accepted = accepted
                lock.lock()
                result.leaseEpoch = arbiter.currentLeaseEpoch
                result.humanEpoch = arbiter.currentHumanEpoch
                result.approvalRevision = arbiter.currentApprovalRevision
                result.treeRevision = arbiter.currentTreeRevision
                lock.unlock()
                return result
            }

            lock.lock()
            switch action.op {
            case .keyUp:
                if let key = action.key { _ = arbiter.keyUp(epoch: epoch, key: key) }
            case .buttonUp, .mouseUp:
                if let button = action.button { _ = arbiter.buttonUp(epoch: epoch, button: button) }
            default:
                if action.op != .keyDown && action.op != .buttonDown && action.op != .mouseDown {
                    for mod in modifiers.reversed() { _ = arbiter.keyUp(epoch: epoch, key: mod) }
                }
            }
            lock.unlock()
            accepted += 1
        }

        var result = ControlResult(ok: true, op: request.op)
        result.accepted = accepted
        lock.lock()
        result.leaseEpoch = arbiter.currentLeaseEpoch
        result.humanEpoch = arbiter.currentHumanEpoch
        result.queueDepth = actions.count
        lock.unlock()
        return result
    }

    private struct ActionFailure {
        let code: String
        let reason: String
    }

    private func targetResolution(_ action: ControlAction) -> ControlTargetResolution {
        lock.lock()
        let elements = elementFrames
        lock.unlock()
        return ControlTargetResolver.resolve(action, elements: elements)
    }

    @discardableResult
    private func perform(_ action: ControlAction) -> ActionFailure? {
        let resolution = targetResolution(action)
        switch action.op {
        case .click, .doubleClick, .rightClick:
            guard case .point(let x, let y) = resolution else {
                return ActionFailure(code: "element_unavailable",
                                      reason: "click target has no resolvable frame or coordinates")
            }
            hid.click(x: x, y: y, button: action.button ?? "left",
                      double: action.op == .doubleClick, right: action.op == .rightClick)
        case .buttonDown, .mouseDown:
            guard case .point(let x, let y) = resolution else {
                return ActionFailure(code: "element_unavailable",
                                      reason: "button-down target has no resolvable frame or coordinates")
            }
            hid.mouseDown(x: x, y: y, button: action.button ?? "left")
        case .buttonUp, .mouseUp:
            switch resolution {
            case .point(let x, let y):
                hid.mouseUp(x: x, y: y, button: action.button ?? "left")
            case .lastPoint:
                hid.mouseUpAtLastPoint(button: action.button ?? "left")
            case .unavailable:
                return ActionFailure(code: "element_unavailable",
                                      reason: "mouse-up target is unavailable")
            }
        case .fill:
            if let text = action.text { hid.typeText(text) }
        case .press:
            hid.press(key: action.key ?? "return", modifiers: action.modifiers ?? [])
        case .scroll:
            hid.scroll(direction: action.direction ?? "down", amount: action.amount ?? 1)
        case .focus:
            if let ref = action.ref {
                lock.lock()
                let index = treeIndex
                lock.unlock()
                if AXTreeBuilder.activate(ref: ref, index: index) { return nil }
            }
            if let x = action.x, let y = action.y {
                hid.click(x: x, y: y, button: "left", double: false, right: false)
            }
        case .wait:
            Thread.sleep(forTimeInterval: Double(min(action.amount ?? 500, 10_000)) / 1000.0)
        case .keyDown, .keyUp, .releaseKeys, .safeRelease:
            break // tracked via the arbiter / explicit release request
        }
        return nil
    }

    private func statusResult() -> ControlResult {
        lock.lock()
        let status = arbiter.status
        let epoch = arbiter.currentLeaseEpoch
        let human = arbiter.currentHumanEpoch
        let approval = arbiter.currentApprovalRevision
        let tree = arbiter.currentTreeRevision
        lock.unlock()
        var r = ControlResult(ok: true, op: "status")
        r.leaseEpoch = epoch
        r.humanEpoch = human
        r.approvalRevision = approval
        r.treeRevision = tree
        r.reason = status
        return r
    }

    private struct LeaseRelease {
        let modifiers: [String]
        let buttons: [String]
    }

    /// Release payload for an acquire that superseded a previous epoch with held modifiers or buttons.
    private static func releaseForSupersededLease(_ d: InputArbiter.Decision) -> LeaseRelease? {
        guard !d.releasedModifiers.isEmpty || !d.releasedButtons.isEmpty else { return nil }
        return LeaseRelease(modifiers: d.releasedModifiers, buttons: d.releasedButtons)
    }

    /// Revokes the active lease only when it belongs to the requesting owner and reports the released input.
    /// A different owner's lease and held keys stay untouched; no lease means nothing to release.
    private static func refusedOpenLease(arbiter: inout InputArbiter, owner: String, op: String,
                                         code: String, reason: String)
        -> (result: ControlResult, release: LeaseRelease?) {
        var result = ControlResult(ok: false, op: op, code: code, reason: reason)
        guard arbiter.currentLeaseOwner == owner, arbiter.currentLeaseEpoch != 0 else {
            return (result, nil)
        }
        let released = arbiter.release(epoch: arbiter.currentLeaseEpoch)
        result.releasedModifiers = released.releasedModifiers
        result.releasedButtons = released.releasedButtons
        result.safeReleased = released.safeReleased
        return (result, LeaseRelease(modifiers: released.releasedModifiers,
                                     buttons: released.releasedButtons))
    }

    private static func result(from d: InputArbiter.Decision, op: String, accepted: Int? = nil) -> ControlResult {
        var r = ControlResult(ok: d.accepted, op: op, code: d.code.map { $0.rawValue }, reason: d.code?.rawValue)
        r.leaseEpoch = d.leaseEpoch
        r.humanEpoch = d.humanEpoch
        r.approvalRevision = d.approvalRevision
        r.treeRevision = d.treeRevision
        r.safeReleased = d.safeReleased
        r.releasedModifiers = d.releasedModifiers
        r.releasedButtons = d.releasedButtons
        r.queueDepth = d.queueDepth
        if let accepted { r.accepted = accepted }
        return r
    }
}

enum ControlServer {
    static func run(socket path: String, token: String) -> Int32 {
        do {
            let socket = try UnixSocket.connect(path: path)
            defer { socket.close() }
            try socket.write(Array((token + "\n").utf8))

            let session = ControlSession()
            // Release HID state on EOF, read error or normal close, never only on the happy path.
            defer { session.stop() }
            session.startTap()

            let encoder = ControlProtocol.encoder()
            let decoder = ControlProtocol.decoder()
            let hello = try encoder.encode(ControlHello(pid: Int32(ProcessInfo.processInfo.processIdentifier),
                                                       accessibility: AXIsProcessTrusted() ? "granted" : "missing"))
            var helloLine = hello
            helloLine.append(0x0A)
            try socket.write(Array(helloLine))

            let reader = LineReader(socket: socket)
            while let line = try reader.nextLine() {
                let request = try decoder.decode(ControlRequest.self, from: line)
                var result = session.handle(request)
                // Echo the envelope correlation id and response type so the Go client matches every reply.
                result.id = request.id
                result.type = ControlProtocol.resultType
                let response = try encoder.encode(result)
                var responseLine = response
                responseLine.append(0x0A)
                try socket.write(Array(responseLine))
            }
            return 0
        } catch {
            FileHandle.standardError.write(Data("persona-input control: \(error)\n".utf8))
            return 1
        }
    }
}

private extension NSLock {
    func withLock<T>(_ body: () -> T) -> T {
        lock()
        defer { unlock() }
        return body()
    }
}
#endif
