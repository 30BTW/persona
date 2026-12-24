import Foundation

/// Which files beside an .html page its preview reads when the page's scripts and network are both on (docs/apple/ios.md
/// 「File viewer」, spec/fixtures/html-preview-reads): files below one of `roots` with no folder or file name below that
/// root starting with a dot, of a kind a web page loads (`HTMLPageSite.types`). The roots are the page's folder and the
/// conversation's folder. The page's folder reaches only the files directly in it when it is a root (`/`, a Windows
/// drive's or a network share's), the home folder or above it. The conversation's folder counts only when it is absolute
/// (`~` read against the home folder), the computer's home folder is known, and it is none of those. Paths are read as
/// their computer writes them (`normalize`); Windows paths compare in any letter case. The computer checks the same read
/// again with links followed (`file/download`'s `within`, given `folders`).
public nonisolated struct HTMLReadScope: Sendable, Equatable {
    /// A folder the page may read in, absolute and clean, and whether its subfolders too.
    public struct Root: Sendable, Equatable {
        public let folder: String
        public let subfolders: Bool
    }

    /// The page's folder first; none when the page's path is refused (`normalize`).
    public let roots: [Root]

    /// The roots' folders, for `within`.
    public var folders: [String] { roots.map(\.folder) }

    /// `page`: the page's path on the computer; `cwd`: the conversation's folder; `home`: the computer's home folder.
    public init(page: String, cwd: String?, home: String?) {
        guard let folder = Self.pageFolder(page, home: home) else {
            roots = []
            return
        }
        let h = home.flatMap { Self.normalize($0) }
        var roots = [Root(folder: folder, subfolders: !Self.wide(folder, h))]
        if let h, let c = Self.normalize(Self.expand(cwd, home)), !Self.wide(c, h), Self.key(c) != Self.key(folder) {
            roots.append(Root(folder: c, subfolders: true))
        }
        self.roots = roots
    }

    /// Whether the preview reads `path`, a local reference as `localPath` gives it.
    public func reads(_ path: String) -> Bool {
        guard let p = Self.normalize(path),
              HTMLPageSite.types.contains((p as NSString).pathExtension.lowercased()) else { return false }
        return roots.contains { root in
            let prefix = root.folder.hasSuffix("/") ? root.folder : root.folder + "/"
            guard Self.key(p).hasPrefix(Self.key(prefix)) else { return false }
            let below = p.dropFirst(prefix.count).split(separator: "/", omittingEmptySubsequences: false)
            guard root.subfolders || below.count == 1 else { return false }
            return below.allSatisfy { !$0.isEmpty && !$0.hasPrefix(".") }
        }
    }

    /// A computer's path, absolute and clean with `/` between names, or nil when it is refused: the verbatim and device
    /// forms (`\\?\`, `\\.\`), a drive with no slash after it (`C:foo`), a network path with no share, a colon in a
    /// name, or a relative path. Backslashes separate names; a drive (`C:/…`) or a share (`//server/share/…`) is never
    /// climbed above, and its root ends in `/` as `/` does.
    public static func normalize(_ path: String?) -> String? {
        guard let path else { return nil }
        let head = String(path.prefix(4))
        if [#"\\?\"#, #"\\.\"#, "//?/", "//./"].contains(head) { return nil }
        let p = path.replacingOccurrences(of: "\\", with: "/")
        var prefix: String
        var segs: [Substring]
        if p.hasPrefix("//") {
            let rest = p.dropFirst(2).split(separator: "/", omittingEmptySubsequences: false)
            guard rest.count >= 2, !rest[0].isEmpty, !rest[1].isEmpty, !rest[0].contains(":"), !rest[1].contains(":") else {
                return nil
            }
            prefix = "//\(rest[0])/\(rest[1])"
            segs = Array(rest.dropFirst(2))
        } else if let d = drive(of: p) {
            let after = p.dropFirst(2)
            guard after.isEmpty || after.hasPrefix("/") else { return nil } // C:foo
            prefix = d
            segs = after.split(separator: "/", omittingEmptySubsequences: false)
        } else if p.hasPrefix("/") {
            prefix = ""
            segs = p.split(separator: "/", omittingEmptySubsequences: false)
        } else {
            return nil
        }
        var parts: [Substring] = []
        for seg in segs where !seg.isEmpty && seg != "." {
            if seg.contains(":") { return nil }
            if seg == ".." { if !parts.isEmpty { parts.removeLast() } } else { parts.append(seg) }
        }
        return prefix + "/" + parts.joined(separator: "/")
    }

    /// The folder a page is in on its computer, normalized, or nil when its path is refused.
    public static func pageFolder(_ page: String, home: String?) -> String? {
        guard let p = normalize(expand(page, home)), !p.hasSuffix("/"), let cut = p.lastIndex(of: "/") else { return nil }
        let folder = p[..<cut]
        return normalize(folder.isEmpty || folder.hasSuffix(":") ? String(folder) + "/" : String(folder))
    }

    /// Where a reference written in a page points from the folder `dir` (normalized), or nil when it is no local file: a
    /// URL, a network or absolute path, or one refused (`normalize`). The query and fragment go first, then
    /// percent-escapes are decoded once, then backslashes separate names.
    public static func localPath(dir: String?, ref: String) -> String? {
        guard let dir else { return nil }
        var r = ref.trimmingCharacters(in: .whitespaces)
        if let cut = r.firstIndex(where: { $0 == "?" || $0 == "#" }) { r = String(r[..<cut]) }
        r = r.removingPercentEncoding ?? r
        if r.isEmpty || r.hasPrefix("/") || r.hasPrefix("\\") { return nil }
        if r.range(of: "^[A-Za-z][A-Za-z0-9+.-]*:", options: .regularExpression) != nil { return nil }
        return normalize((dir.hasSuffix("/") ? dir : dir + "/") + r.replacingOccurrences(of: "\\", with: "/"))
    }

    /// A root (`/`, `C:/`, `//server/share/`), the home folder or a folder above it (only the roots when the home folder
    /// is unknown).
    static func wide(_ folder: String, _ home: String?) -> Bool {
        if folder.hasSuffix("/") { return true }
        guard let home else { return false }
        let f = key(folder), h = key(home)
        return f == h || h.hasPrefix(f + "/")
    }

    /// `path` as names compare on its computer: a Windows path (a drive or a share) in any letter case.
    static func key(_ path: String) -> String {
        path.hasPrefix("//") || drive(of: path) != nil ? path.lowercased() : path
    }

    /// `path` with a leading `~` written as `home`.
    static func expand(_ path: String?, _ home: String?) -> String? {
        guard let path, let home, path == "~" || path.hasPrefix("~/") else { return path }
        guard path != "~" else { return home }
        // A home folder that ends in a separator (`/`, `C:\`) is not doubled: `~/a` under `/` is `/a`, never `//a`, a share.
        var folder = Substring(home)
        while let last = folder.last, last == "/" || last == "\\" { folder = folder.dropLast() }
        return String(folder) + path.dropFirst()
    }

    /// A Windows path's drive (`C:` of `C:/…`, `C:foo` or `C:` alone), or nil for any other path.
    public static func drive(of path: String) -> String? {
        let c = Array(path.prefix(2))
        guard c.count == 2, c[0].isASCII, c[0].isLetter, c[1] == ":" else { return nil }
        return String(c)
    }
}
