import Foundation

/// The page a push opens (`link`, assistantwire.Notification.Link, #19126): an app path the hub checked
/// (`PushLinkOK`), such as `/reviews/2026-W49`. A tap hands `persona://app<path>` to the modules
/// (`Modules.registry.handle`), as a URL the app is opened with; one no module claims opens the app's own page for that path
/// (`AppModel.openPushLink`). With neither, or no link (an older hub), the tap opens what it opened before. Pure, for the tests.
nonisolated enum PushLink {
    /// The push's key; optional, older hubs leave it out.
    static let key = "link"

    /// The URL a push's link opens, or nil without one or for anything but an app path.
    static func url(_ info: [AnyHashable: Any]) -> URL? {
        guard let path = info[key] as? String, isAppPath(path) else { return nil }
        return URL(string: "persona://app" + path)
    }

    /// An app path as the hub allows it: one leading "/", letters, digits and "/-_.~" only, no "..", 200 bytes at most.
    static func isAppPath(_ path: String) -> Bool {
        guard path.utf8.count >= 2, path.utf8.count <= 200, path.hasPrefix("/"), !path.hasPrefix("//"),
              !path.contains("/../"), !path.hasSuffix("/..") else { return false }
        return path.unicodeScalars.allSatisfy { c in
            ("a"..."z").contains(c) || ("A"..."Z").contains(c) || ("0"..."9").contains(c) || "/-_.~".unicodeScalars.contains(c)
        }
    }
}
