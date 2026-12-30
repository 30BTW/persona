import Foundation

/// Pure target policy for pid-only requests. The macOS app layer resolves a pid to an app name/bundle via
/// `NSRunningApplication`; this function decides fail-closed protection without AppKit so it is unit testable.
public enum TargetPolicy {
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
