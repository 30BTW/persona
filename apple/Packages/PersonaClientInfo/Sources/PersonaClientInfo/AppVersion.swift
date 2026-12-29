import Foundation

/// The version and build of the running app or extension, not the library.
public nonisolated struct AppVersion: Equatable, Sendable {
    public let version: String // CFBundleShortVersionString
    public let build: String   // CFBundleVersion
    public let channel: String // debug | release

    public static let current = AppVersion(info: Bundle.main.infoDictionary ?? [:])

    init(info: [String: Any]) {
        version = info["CFBundleShortVersionString"] as? String ?? ""
        build = info["CFBundleVersion"] as? String ?? ""
        #if DEBUG
        channel = "debug"
        #else
        channel = "release"
        #endif
    }

    /// The system's version, "26.1" or "26.1.1".
    public static var systemVersion: String {
        let v = ProcessInfo.processInfo.operatingSystemVersion
        return v.patchVersion == 0 ? "\(v.majorVersion).\(v.minorVersion)" : "\(v.majorVersion).\(v.minorVersion).\(v.patchVersion)"
    }
}
