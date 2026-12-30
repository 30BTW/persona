import Foundation

/// One running application as observed by the platform layer (`NSWorkspace.shared.runningApplications`).
/// It is a pure value so target resolution can be unit tested without AppKit.
public struct RunningAppInfo: Equatable, Sendable {
    public var pid: Int
    public var localizedName: String?
    public var bundleIdentifier: String?
    public var isActive: Bool
    public var isRegular: Bool
    /// True when the process has terminated or is terminating. Terminated apps never count as running targets.
    public var isTerminated: Bool

    public init(pid: Int, localizedName: String? = nil, bundleIdentifier: String? = nil,
                isActive: Bool = false, isRegular: Bool = false, isTerminated: Bool = false) {
        self.pid = pid
        self.localizedName = localizedName
        self.bundleIdentifier = bundleIdentifier
        self.isActive = isActive
        self.isRegular = isRegular
        self.isTerminated = isTerminated
    }
}

/// Pure target policy for control requests. The macOS app layer reads `NSWorkspace` and passes the running
/// applications in; this enum decides fail-closed protection and resolves app-only / frontmost targets to a
/// concrete running process without AppKit so every path is unit testable.
public enum TargetPolicy {
    /// Non-protected refusal code when the requested target is not running or cannot be resolved.
    /// `protected_app` is reserved strictly for protected apps.
    public static let targetNotFoundCode = "target_not_found"

    /// Non-protected refusal code when several running processes match an app-only target and the caller
    /// must choose one with an explicit pid or window_id.
    public static let ambiguousTargetCode = "ambiguous_target"

    /// Outcome of resolving a requested target to a concrete running process.
    public enum Resolution: Equatable, Sendable {
        case resolved(app: String, pid: Int)
        case protected(reason: String)
        case notFound(reason: String)
        case ambiguous(candidates: [RunningAppInfo], reason: String)

        /// Wire code for a refusal; nil when the target resolved.
        public var refusalCode: String? {
            switch self {
            case .resolved:
                return nil
            case .protected:
                return InputArbiter.Code.protectedApp.rawValue
            case .notFound:
                return TargetPolicy.targetNotFoundCode
            case .ambiguous:
                return TargetPolicy.ambiguousTargetCode
            }
        }
    }

    /// Resolves a request target deterministically:
    /// 1. A non-zero pid must belong to a running app and every supplied/resolved name is checked for protection.
    /// 2. An app-only request matches running apps by bundle identifier, then localized name. A single unique
    ///    running pid resolves; several matching pids fail closed as `.ambiguous` with sorted candidates so the
    ///    caller must retry with pid or window_id; it never falls back to pid 0 or the frontmost app.
    /// 3. An empty app and pid 0 uses the frontmost app when it has a positive pid.
    public static func resolve(app: String?, pid: Int?, runningApps: [RunningAppInfo],
                               frontmost: RunningAppInfo?) -> Resolution {
        let requestedApp = app?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        let requestedPID = pid ?? 0

        if requestedPID != 0 {
            let matches = runningApps.filter {
                $0.pid == requestedPID && $0.pid > 0 && !$0.isTerminated
            }
            guard let running = bestMatch(matches) else {
                return .notFound(reason: "target process is not running")
            }
            if isProtected(requestedApp) || isProtected(running.localizedName)
                || isProtected(running.bundleIdentifier) {
                return .protected(reason: "protected app")
            }
            let name = !requestedApp.isEmpty
                ? requestedApp
                : nonEmpty(running.localizedName) ?? nonEmpty(running.bundleIdentifier) ?? ""
            return .resolved(app: name, pid: running.pid)
        }

        if !requestedApp.isEmpty {
            if isProtected(requestedApp) {
                return .protected(reason: "protected app")
            }
            let rawMatches = matchingApps(requestedApp, in: runningApps)
            guard !rawMatches.isEmpty else {
                return .notFound(reason: "target app is not running")
            }
            // Fail closed before dedup or ambiguity: a protected match is always refused as protected, never
            // returned among ambiguous candidates and never with its pid in the reason.
            for match in rawMatches where isProtected(match.localizedName)
                || isProtected(match.bundleIdentifier) {
                return .protected(reason: "protected app")
            }
            let unique = dedupeByPID(rawMatches)
            if unique.count == 1, let running = unique.first {
                let name = nonEmpty(running.localizedName) ?? nonEmpty(running.bundleIdentifier)
                    ?? requestedApp
                return .resolved(app: name, pid: running.pid)
            }
            let sorted = sortedCandidates(unique)
            return .ambiguous(candidates: sorted,
                              reason: ambiguousReason(requestedApp: requestedApp, candidates: sorted))
        }

        guard let frontmost, frontmost.pid > 0, !frontmost.isTerminated else {
            return .notFound(reason: "frontmost app could not be resolved")
        }
        if isProtected(frontmost.localizedName) || isProtected(frontmost.bundleIdentifier) {
            return .protected(reason: "protected app")
        }
        return .resolved(app: frontmost.localizedName ?? frontmost.bundleIdentifier ?? "",
                         pid: frontmost.pid)
    }

    /// All live apps matching an app-only request: case-insensitive exact bundle identifier first,
    /// then case-insensitive exact localized name. Terminated and non-positive pid entries never match.
    private static func matchingApps(_ app: String, in runningApps: [RunningAppInfo]) -> [RunningAppInfo] {
        let candidates = runningApps.filter { $0.pid > 0 && !$0.isTerminated }
        let lowered = app.lowercased()
        let byBundle = candidates.filter { nonEmpty($0.bundleIdentifier)?.lowercased() == lowered }
        if !byBundle.isEmpty { return byBundle }
        return candidates.filter { nonEmpty($0.localizedName)?.lowercased() == lowered }
    }

    /// Merges duplicate records for the same positive pid: ORs activity/regular flags and keeps the first
    /// non-empty localized name and bundle identifier.
    private static func dedupeByPID(_ apps: [RunningAppInfo]) -> [RunningAppInfo] {
        var order: [Int] = []
        var merged: [Int: RunningAppInfo] = [:]
        for app in apps where app.pid > 0 {
            if var existing = merged[app.pid] {
                existing.isActive = existing.isActive || app.isActive
                existing.isRegular = existing.isRegular || app.isRegular
                if nonEmpty(existing.localizedName) == nil, let name = nonEmpty(app.localizedName) {
                    existing.localizedName = name
                }
                if nonEmpty(existing.bundleIdentifier) == nil,
                   let bundle = nonEmpty(app.bundleIdentifier) {
                    existing.bundleIdentifier = bundle
                }
                merged[app.pid] = existing
            } else {
                order.append(app.pid)
                merged[app.pid] = app
            }
        }
        return order.compactMap { merged[$0] }
    }

    /// Deterministic candidate order for ambiguity results: active first, then regular, pid ascending,
    /// bundle ascending and localized name ascending.
    private static func sortedCandidates(_ apps: [RunningAppInfo]) -> [RunningAppInfo] {
        apps.sorted { lhs, rhs in
            if lhs.isActive != rhs.isActive { return lhs.isActive && !rhs.isActive }
            if lhs.isRegular != rhs.isRegular { return lhs.isRegular && !rhs.isRegular }
            if lhs.pid != rhs.pid { return lhs.pid < rhs.pid }
            let lhsBundle = lhs.bundleIdentifier ?? ""
            let rhsBundle = rhs.bundleIdentifier ?? ""
            if lhsBundle != rhsBundle { return lhsBundle < rhsBundle }
            return (lhs.localizedName ?? "") < (rhs.localizedName ?? "")
        }
    }

    private static func ambiguousReason(requestedApp: String, candidates: [RunningAppInfo]) -> String {
        let listed = candidates.map { candidate in
            let app = escapeField(candidate.localizedName ?? "")
            let bundle = escapeField(candidate.bundleIdentifier ?? "")
            return "pid=\(candidate.pid) (app=\"\(app)\", bundle=\"\(bundle)\", "
                + "active=\(candidate.isActive), regular=\(candidate.isRegular))"
        }.joined(separator: "; ")
        return "ambiguous target app \"\(escapeField(requestedApp))\": \(candidates.count) "
            + "running processes match; call again with pid or window_id. Candidates: \(listed)"
    }

    /// Escapes a candidate field so the ambiguity reason stays pure ASCII: quotes, backslashes and control
    /// characters are backslash-escaped, and non-ASCII scalars become JSON-style `\uXXXX` escapes.
    private static func escapeField(_ text: String) -> String {
        var out = ""
        for scalar in text.unicodeScalars {
            switch scalar.value {
            case 0x5C:
                out += "\\\\"
            case 0x22:
                out += "\\\""
            case 0x0A:
                out += "\\n"
            case 0x0D:
                out += "\\r"
            case 0x20...0x7E:
                out += String(scalar)
            default:
                let value = scalar.value
                if value <= 0xFFFF {
                    out += String(format: "\\u%04X", value)
                } else {
                    let adjusted = value - 0x10000
                    let high = 0xD800 + (adjusted >> 10)
                    let low = 0xDC00 + (adjusted & 0x3FF)
                    out += String(format: "\\u%04X\\u%04X", high, low)
                }
            }
        }
        return out
    }

    /// Deterministic tie-break: active first, then regular, then lowest pid, then names.
    private static func bestMatch(_ apps: [RunningAppInfo]) -> RunningAppInfo? {
        apps.min { lhs, rhs in
            if lhs.isActive != rhs.isActive { return lhs.isActive && !rhs.isActive }
            if lhs.isRegular != rhs.isRegular { return lhs.isRegular && !rhs.isRegular }
            if lhs.pid != rhs.pid { return lhs.pid < rhs.pid }
            let lhsBundle = lhs.bundleIdentifier ?? ""
            let rhsBundle = rhs.bundleIdentifier ?? ""
            if lhsBundle != rhsBundle { return lhsBundle < rhsBundle }
            return (lhs.localizedName ?? "") < (rhs.localizedName ?? "")
        }
    }

    private static func nonEmpty(_ text: String?) -> String? {
        guard let trimmed = text?.trimmingCharacters(in: .whitespacesAndNewlines),
              !trimmed.isEmpty else { return nil }
        return trimmed
    }

    private static func isProtected(_ name: String?) -> Bool {
        guard let name = nonEmpty(name) else { return false }
        return InputArbiter.isProtectedName(name)
    }

    /// Legacy refusal helper kept for compatibility with existing callers and tests. New callers use
    /// `resolve(app:pid:runningApps:frontmost:)`, which resolves the real running process and checks both names.
    /// - Parameters:
    ///   - app: app name/bundle id supplied by the node (may be empty).
    ///   - pid: target process id (0 when the request is app/window based).
    ///   - resolvedName: name the platform resolver found for a non-zero pid; nil when the pid is not running.
    /// - Returns: a refusal reason when unresolved or protected, nil when allowed.
    public static func refusal(app: String?, pid: Int?, resolvedName: String?) -> String? {
        var name = app?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if name.isEmpty, let pid, pid != 0 {
            guard let resolvedName,
                  !resolvedName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
                return "target process is not running"
            }
            name = resolvedName
        }
        let fallback = name.trimmingCharacters(in: .whitespacesAndNewlines)
        if fallback.isEmpty {
            return "target app could not be resolved"
        }
        return InputArbiter.isProtectedName(fallback) ? "protected app" : nil
    }
}
