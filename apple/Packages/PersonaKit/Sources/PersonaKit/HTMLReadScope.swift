import Foundation

/// Which files beside an .html page its preview reads when the page's scripts and network are both on (docs/apple/ios.md
/// 「File viewer」, spec/fixtures/html-preview-reads): files below one of `roots` with no folder or file name below that
/// root starting with a dot, of a kind a web page loads (`HTMLPageSite.types`). The roots are the page's folder and the
/// conversation's folder. The page's folder reaches only the files directly in it when it is a root (`/`, a Windows
/// drive's or a network share's), the home folder or above it. The conversation's folder counts only when it is absolute
/// (`~` read against the home folder), the computer's home folder is known, and it is none of those. Paths are read as
/// their computer writes them (`normalize`); Windows paths compare in any letter case. The computer checks the same read
/// again with links followed (`file/download`'s `within`, given `folders`). With no read scope, `unscopedPageFolder` and
/// `unscopedPath` say where a page reads, a page named from an unknown home folder as written (`~/…`).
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
        if let h, let c = Self.normalize(Self.expand(cwd, home)), !Self.wide(c, h), !PathBytes.same(Self.key(c), Self.key(folder)) {
            roots.append(Root(folder: c, subfolders: true))
        }
        self.roots = roots
    }

    /// Whether the preview reads `path`, a local reference as `localPath` gives it.
    public func reads(_ path: String) -> Bool {
        guard let p = Self.normalize(path),
              HTMLPageSite.types.contains((p as NSString).pathExtension.lowercased()) else { return false }
        return roots.contains { root in
            let prefix = PathBytes.ends(root.folder, with: "/") ? root.folder : root.folder + "/"
            guard PathBytes.starts(Self.key(p), with: Self.key(prefix)) else { return false }
            let below = PathBytes.names(PathBytes.drop(p, prefix.utf8.count))
            guard root.subfolders || below.count == 1 else { return false }
            return below.allSatisfy { !$0.isEmpty && !PathBytes.starts($0, with: ".") }
        }
    }

    /// A computer's path, absolute and clean with `/` between names, or nil when it is refused: the verbatim and device
    /// forms (`\\?\`, `\\.\`), a drive with no slash after it (`C:foo`), a network path with no share, a colon in a
    /// name, or a relative path. Backslashes separate names; a drive (`C:/…`) or a share (`//server/share/…`) is never
    /// climbed above, and its root ends in `/` as `/` does.
    public static func normalize(_ path: String?) -> String? {
        guard let path else { return nil }
        // Byte by byte, as its computer reads it (`PathBytes`): a separator, colon or dot is the same byte however it is
        // followed, and names compare byte for byte.
        for head in [#"\\?\"#, #"\\.\"#, "//?/", "//./"] where PathBytes.starts(path, with: head) { return nil }
        let p = path.replacingOccurrences(of: "\\", with: "/", options: .literal)
        var prefix: String
        var segs: [String]
        if PathBytes.starts(p, with: "//") {
            let rest = PathBytes.names(PathBytes.drop(p, 2))
            guard rest.count >= 2, !rest[0].isEmpty, !rest[1].isEmpty, !PathBytes.has(rest[0], ":"), !PathBytes.has(rest[1], ":") else {
                return nil
            }
            prefix = "//\(rest[0])/\(rest[1])"
            segs = Array(rest.dropFirst(2))
        } else if let d = drive(of: p) {
            let after = PathBytes.drop(p, 2)
            guard after.isEmpty || PathBytes.starts(after, with: "/") else { return nil } // C:foo
            prefix = d
            segs = PathBytes.names(after)
        } else if PathBytes.starts(p, with: "/") {
            prefix = ""
            segs = PathBytes.names(p)
        } else {
            return nil
        }
        var parts: [String] = []
        for seg in segs where !seg.isEmpty && !PathBytes.same(seg, ".") {
            if PathBytes.has(seg, ":") { return nil }
            if PathBytes.same(seg, "..") { if !parts.isEmpty { parts.removeLast() } } else { parts.append(seg) }
        }
        return prefix + "/" + parts.joined(separator: "/")
    }

    /// The folder a page is in on its computer, normalized, or nil when its path is refused.
    public static func pageFolder(_ page: String, home: String?) -> String? {
        guard let p = normalize(expand(page, home)), !PathBytes.ends(p, with: "/"),
              let cut = p.utf8.lastIndex(of: UInt8(ascii: "/")) else { return nil }
        let folder = String(decoding: p.utf8[..<cut], as: UTF8.self)
        return normalize(folder.isEmpty || PathBytes.ends(folder, with: ":") ? folder + "/" : folder)
    }

    /// The folder of a file read with no read scope: as `pageFolder`, and with the home folder unknown, the folder of a
    /// file named from it (`~/…`) as written (`~/…`, its computer resolving `~`), refused as for any file and never above
    /// the home folder (the web's `unscopedPageFolder`, `spec/fixtures/html-preview-reads`).
    public static func unscopedPageFolder(_ page: String, home: String?) -> String? {
        home?.isEmpty == false || !fromHome(page) ? pageFolder(page, home: home) : asWritten { pageFolder(page, home: $0) }
    }

    /// Where a reference points with no read scope: as `localPath`, and from a folder written from `~` the same way under
    /// stand-in home folders, as written and never out of the home folder (the web's `unscopedRef`).
    public static func unscopedPath(dir: String?, ref: String) -> String? {
        guard let dir, fromHome(dir) else { return localPath(dir: dir, ref: ref) }
        return asWritten { localPath(dir: $0 + PathBytes.drop(dir, 1), ref: ref) }
    }

    /// A path named from the home folder (`~`, `~/…`).
    static func fromHome(_ path: String) -> Bool { PathBytes.same(path, "~") || PathBytes.starts(path, with: "~/") }

    /// What `at` gives under two different stand-in home folders, written from `~`; nil when it is refused or climbs out
    /// of the home folder (it then lands apart under the two, and cannot come back into both).
    private static func asWritten(_ at: (String) -> String?) -> String? {
        func under(_ path: String?, _ stand: String) -> String? {
            guard let path else { return nil }
            return PathBytes.same(path, stand) ? "~" : PathBytes.starts(path, with: stand + "/") ? "~" + PathBytes.drop(path, stand.utf8.count) : nil
        }
        guard let path = under(at("/~"), "/~"), let other = under(at("/~~"), "/~~"), PathBytes.same(path, other) else { return nil }
        return path
    }

    /// Where a reference written in a page points from the folder `dir` (normalized), or nil when it is no local file: a
    /// URL, a network or absolute path, or one refused (`normalize`). The query and fragment go first, then
    /// percent-escapes are decoded once, then backslashes separate names.
    public static func localPath(dir: String?, ref: String) -> String? {
        guard let dir else { return nil }
        var r = ref.trimmingCharacters(in: .whitespaces)
        if let cut = r.utf8.firstIndex(where: { $0 == UInt8(ascii: "?") || $0 == UInt8(ascii: "#") }) {
            r = String(decoding: r.utf8[..<cut], as: UTF8.self)
        }
        r = r.removingPercentEncoding ?? r
        if r.isEmpty || PathBytes.starts(r, with: "/") || PathBytes.starts(r, with: "\\") { return nil }
        if r.range(of: "^[A-Za-z][A-Za-z0-9+.-]*:", options: .regularExpression) != nil { return nil }
        return normalize((PathBytes.ends(dir, with: "/") ? dir : dir + "/") + r.replacingOccurrences(of: "\\", with: "/", options: .literal))
    }

    /// A root (`/`, `C:/`, `//server/share/`), the home folder or a folder above it (only the roots when the home folder
    /// is unknown).
    static func wide(_ folder: String, _ home: String?) -> Bool {
        if PathBytes.ends(folder, with: "/") { return true }
        guard let home else { return false }
        let f = key(folder), h = key(home)
        return PathBytes.same(f, h) || PathBytes.starts(h, with: f + "/")
    }

    /// `path` as names compare on its computer: a Windows path (a drive or a share) in any letter case.
    static func key(_ path: String) -> String {
        PathBytes.starts(path, with: "//") || drive(of: path) != nil ? path.lowercased() : path
    }

    /// `path` with a leading `~` written as `home`.
    static func expand(_ path: String?, _ home: String?) -> String? {
        guard let path, let home, !home.isEmpty, fromHome(path) else { return path }
        guard !PathBytes.same(path, "~") else { return home }
        // A home folder that ends in a separator (`/`, `C:\`) is not doubled: `~/a` under `/` is `/a`, never `//a`, a share.
        var folder = Array(home.utf8)
        while let last = folder.last, last == UInt8(ascii: "/") || last == UInt8(ascii: "\\") { folder.removeLast() }
        return String(decoding: folder, as: UTF8.self) + PathBytes.drop(path, 1)
    }

    /// A Windows path's drive (`C:` of `C:/…`, `C:foo` or `C:` alone), or nil for any other path.
    public static func drive(of path: String) -> String? {
        let b = Array(path.utf8.prefix(2))
        guard b.count == 2, (UInt8(ascii: "A")...UInt8(ascii: "Z")).contains(b[0] & 0xDF), b[1] == UInt8(ascii: ":") else { return nil }
        return String(decoding: b, as: UTF8.self)
    }
}

/// Paths byte by byte, as their computer reads them: a separator, colon or dot is one byte (all ASCII, never inside
/// another character's bytes) however it is followed, and names compare byte for byte. Swift's `Character` would join
/// `/` and a following combining mark into one, and `==` would take two spellings of a name as the same.
nonisolated enum PathBytes {
    static func starts(_ s: String, with prefix: String) -> Bool { s.utf8.starts(with: prefix.utf8) }
    static func ends(_ s: String, with suffix: String) -> Bool { s.utf8.reversed().starts(with: suffix.utf8.reversed()) }
    static func same(_ a: String, _ b: String) -> Bool { a.utf8.elementsEqual(b.utf8) }
    static func has(_ s: String, _ c: Unicode.Scalar) -> Bool { c.isASCII && s.utf8.contains(UInt8(c.value)) }
    /// `s` without its first `n` bytes (`n` ASCII bytes).
    static func drop(_ s: String, _ n: Int) -> String { String(decoding: s.utf8.dropFirst(n), as: UTF8.self) }
    /// The names of `s` between its `/`s.
    static func names(_ s: String, omittingEmpty: Bool = false) -> [String] {
        s.utf8.split(separator: UInt8(ascii: "/"), omittingEmptySubsequences: omittingEmpty).map { String(decoding: $0, as: UTF8.self) }
    }
}
