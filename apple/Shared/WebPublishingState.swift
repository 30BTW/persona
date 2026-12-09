import Foundation

/// Page sign-in and page data for published pages (#26565, #26631): the owner API in
/// server/internal/hub/artifacts_state_http.go, described in docs/server/web-publishing.md ("Page storage", "Owner API").
nonisolated extension WebPublishing {
    /// The one persistent web data store every live page opened in the app shares (`WKWebsiteDataStore(forIdentifier:)`),
    /// so the owner's page sign-in and the pages' own browser storage survive relaunches. Fixed forever: a new value would
    /// orphan what the old store holds. Previews never use it.
    static let liveWebDataStoreID = UUID(uuidString: "5C1E0A6B-3F2D-4C8E-9B71-2A6D4E8F0C35")!

    /// `POST /api/v1/artifacts/owner-session`: the page's public link and a one-time link (60 seconds) that signs the
    /// browser that opens it in as the owner. The raw links stay private so callers only get validated URLs, and only the
    /// public one is ever shared.
    struct OwnerSession: Decodable, Equatable, Sendable {
        private let publicURL: String
        private let claimURL: String
        let claimExpiresAt: Date

        enum CodingKeys: String, CodingKey {
            case publicURL = "public_url"
            case claimURL = "claim_url"
            case claimExpiresAt = "claim_expires_at"
        }

        /// Both links checked against the configured publishing origin; nil when either is not on it.
        func validatedLaunch(config: Config, appURL: URL) -> OwnerLaunch? {
            guard let publicURL = WebPublishing.validatedPublishedURL(publicURL, config: config, appURL: appURL),
                  let claimURL = WebPublishing.validatedOwnerClaimURL(claimURL, config: config, appURL: appURL),
                  Array(claimURL.pathComponents.dropLast(2)) == publicURL.pathComponents
            else { return nil }
            return OwnerLaunch(publicURL: publicURL, claimURL: claimURL)
        }
    }

    /// What opening a live page as the owner needs: the link to load first (`claimURL`, used once) and the page's own
    /// public link, the only one that is shared, copied or reloaded.
    struct OwnerLaunch: Equatable, Sendable {
        let publicURL: URL
        let claimURL: URL
    }

    /// Checks a claim link: `/s/<token>/__persona/claim?c=<code>` on the configured publishing origin, nothing else.
    static func validatedOwnerClaimURL(_ rawURL: String, config: Config, appURL: URL) -> URL? {
        guard let url = URL(string: rawURL, encodingInvalidCharacters: false),
              var parts = URLComponents(url: url, resolvingAgainstBaseURL: false),
              parts.fragment == nil,
              let items = parts.queryItems, items.count == 1, items[0].name == "c",
              let code = items[0].value, !code.isEmpty,
              parts.percentEncodedPath.hasSuffix("/__persona/claim")
        else { return nil }
        parts.percentEncodedQuery = nil
        parts.percentEncodedPath = String(parts.percentEncodedPath.dropLast("__persona/claim".count))
        guard let home = parts.string, validatedPublishedURL(home, config: config, appURL: appURL) != nil else { return nil }
        return url
    }

    /// The page's sign-in asking for the owner (`/s/<token>/__persona/login?return_to=` on the publishing origin, or the
    /// web app's `/artifacts/sign-in?return_to=` it redirects to): the path to come back to, nil when there is none.
    /// The in-app page view answers it with a fresh owner session instead of leaving for the web app.
    enum OwnerSignInRequest: Equatable, Sendable {
        case none
        case signIn(returnTo: String?)

        init(_ url: URL?, publishingOrigin initialURL: URL) {
            guard let url, let parts = URLComponents(url: url, resolvingAgainstBaseURL: false) else {
                self = .none
                return
            }
            let path = parts.percentEncodedPath
            let onPublishingOrigin = url.scheme?.lowercased() == initialURL.scheme?.lowercased()
                && url.host(percentEncoded: true)?.lowercased() == initialURL.host(percentEncoded: true)?.lowercased()
                && (url.port ?? Self.defaultPort(url)) == (initialURL.port ?? Self.defaultPort(initialURL))
            let pageLogin = onPublishingOrigin && path.hasPrefix("/s/") && path.hasSuffix("/__persona/login")
            let appSignIn = !onPublishingOrigin && path.hasSuffix("/artifacts/sign-in")
            guard pageLogin || appSignIn else {
                self = .none
                return
            }
            let returnTo = parts.queryItems?.first { $0.name == "return_to" }?.value
            self = .signIn(returnTo: returnTo.flatMap { $0.hasPrefix("/s/") && !$0.hasPrefix("//") ? $0 : nil })
        }

        private static func defaultPort(_ url: URL) -> Int {
            url.scheme?.lowercased() == "https" ? 443 : 80
        }
    }

    enum StateScope: String, CaseIterable, Identifiable, Sendable {
        case mine
        case publicRead = "public-read"

        var id: String { rawValue }
    }

    /// What `DELETE …/state` and `…/state/export` cover.
    enum StateScopes: String, Sendable {
        case all
        case mine
        case publicRead = "public-read"

        init(_ scope: StateScope) {
            switch scope {
            case .mine: self = .mine
            case .publicRead: self = .publicRead
            }
        }
    }

    /// Who last changed a key: the page itself, the owner in an app, or the assistant.
    enum StateWriter: String, Decodable, Hashable, Sendable {
        case ownerPage = "owner_page"
        case ownerApp = "owner_app"
        case assistant
        case unknown

        init(from decoder: Decoder) throws {
            self = Self(rawValue: try decoder.singleValueContainer().decode(String.self)) ?? .unknown
        }
    }

    struct StateItem: Decodable, Hashable, Identifiable, Sendable {
        var id: String { key }
        let key: String
        let scope: String
        let rev: Int64
        let bytes: Int64
        let updatedAt: Date
        let updatedBy: StateWriter?

        enum CodingKeys: String, CodingKey {
            case key, scope, rev, bytes
            case updatedAt = "updated_at"
            case updatedBy = "updated_by"
        }
    }

    struct StateUsage: Decodable, Equatable, Sendable {
        let mineBytes: Int64
        let mineKeys: Int
        let publicReadBytes: Int64
        let publicReadKeys: Int

        var bytes: Int64 { mineBytes + publicReadBytes }
        var keys: Int { mineKeys + publicReadKeys }

        func keys(in scope: StateScope) -> Int {
            scope == .mine ? mineKeys : publicReadKeys
        }

        enum CodingKeys: String, CodingKey {
            case mineBytes = "mine_bytes"
            case mineKeys = "mine_keys"
            case publicReadBytes = "public_read_bytes"
            case publicReadKeys = "public_read_keys"
        }
    }

    struct StateLimits: Decodable, Equatable, Sendable {
        let maxValueBytes: Int64
        let maxPageBytes: Int64
        let maxPageKeys: Int
        let maxOwnerBytes: Int64

        enum CodingKeys: String, CodingKey {
            case maxValueBytes = "max_value_bytes"
            case maxPageBytes = "max_page_bytes"
            case maxPageKeys = "max_page_keys"
            case maxOwnerBytes = "max_owner_bytes"
        }
    }

    /// One page of a page's data in one scope, with the page's usage, the owner's total across pages, the limits and the
    /// read-only lock (`GET /api/v1/artifacts/{id}/state`).
    struct StatePage: Decodable, Equatable, Sendable {
        let items: [StateItem]
        let nextCursor: String?
        let usage: StateUsage
        let ownerBytes: Int64
        let limits: StateLimits
        let locked: Bool

        enum CodingKeys: String, CodingKey {
            case items, usage, limits, locked
            case nextCursor = "next_cursor"
            case ownerBytes = "owner_bytes"
        }
    }

    /// One key with its value as the page wrote it (object key order kept), formatted for reading.
    struct StateValue: Equatable, Sendable {
        let item: StateItem
        let json: String
    }

    /// The characters a key (and a key prefix) may hold: `A-Z a-z 0-9 . _ : / -`, without `..`, at most 128 bytes.
    static func isValidStatePrefix(_ prefix: String) -> Bool {
        guard prefix.utf8.count <= 128, !prefix.contains("..") else { return false }
        return prefix.unicodeScalars.allSatisfy { scalar in
            switch scalar {
            case "a"..."z", "A"..."Z", "0"..."9", ".", "_", ":", "/", "-": return true
            default: return false
            }
        }
    }
}

/// Raw JSON text, read without a round trip through dictionaries, so a value shows exactly as the page stored it.
nonisolated enum RawJSON {
    /// The text of the value at `path` (object members, outermost first) in `data`; nil when absent or malformed.
    static func text(at path: [String], in data: Data) -> String? {
        let bytes = [UInt8](data)
        var range = 0..<bytes.count
        for key in path {
            guard let next = member(key, in: bytes, within: range) else { return nil }
            range = next
        }
        return String(decoding: bytes[range], as: UTF8.self)
    }

    /// `raw` indented two spaces per level, members in their own order; strings are left exactly as written.
    static func pretty(_ raw: String) -> String {
        var out = ""
        var depth = 0
        var inString = false
        var escaped = false
        let chars = Array(raw)
        var i = 0
        func newline() { out += "\n" + String(repeating: "  ", count: depth) }
        while i < chars.count {
            let c = chars[i]
            if inString {
                out.append(c)
                if escaped { escaped = false } else if c == "\\" { escaped = true } else if c == "\"" { inString = false }
                i += 1
                continue
            }
            switch c {
            case "\"":
                inString = true
                out.append(c)
            case "{", "[":
                let close: Character = c == "{" ? "}" : "]"
                var j = i + 1
                while j < chars.count, chars[j].isWhitespace { j += 1 }
                if j < chars.count, chars[j] == close {
                    out += String(c) + String(close)
                    i = j
                } else {
                    out.append(c)
                    depth += 1
                    newline()
                }
            case "}", "]":
                depth = max(0, depth - 1)
                newline()
                out.append(c)
            case ",":
                out.append(c)
                newline()
            case ":":
                out += ": "
            case _ where c.isWhitespace:
                break
            default:
                out.append(c)
            }
            i += 1
        }
        return out
    }

    private static func member(_ key: String, in b: [UInt8], within range: Range<Int>) -> Range<Int>? {
        var i = skipSpace(b, range.lowerBound, range.upperBound)
        guard i < range.upperBound, b[i] == UInt8(ascii: "{") else { return nil }
        i += 1
        while true {
            i = skipSpace(b, i, range.upperBound)
            guard i < range.upperBound else { return nil }
            if b[i] == UInt8(ascii: "}") { return nil }
            guard b[i] == UInt8(ascii: "\""), let keyEnd = skipString(b, i, range.upperBound) else { return nil }
            let name = try? JSONDecoder().decode(String.self, from: Data(b[i..<keyEnd]))
            i = skipSpace(b, keyEnd, range.upperBound)
            guard i < range.upperBound, b[i] == UInt8(ascii: ":") else { return nil }
            let start = skipSpace(b, i + 1, range.upperBound)
            guard let end = skipValue(b, start, range.upperBound) else { return nil }
            if name == key { return start..<end }
            i = skipSpace(b, end, range.upperBound)
            guard i < range.upperBound else { return nil }
            if b[i] == UInt8(ascii: ",") { i += 1 } else { return nil }
        }
    }

    private static func skipSpace(_ b: [UInt8], _ from: Int, _ end: Int) -> Int {
        var i = from
        while i < end, [0x20, 0x09, 0x0A, 0x0D].contains(b[i]) { i += 1 }
        return i
    }

    /// The index just past the string starting at `from` (which is a quote).
    private static func skipString(_ b: [UInt8], _ from: Int, _ end: Int) -> Int? {
        var i = from + 1
        while i < end {
            switch b[i] {
            case UInt8(ascii: "\\"): i += 2
            case UInt8(ascii: "\""): return i + 1
            default: i += 1
            }
        }
        return nil
    }

    /// The index just past the value starting at `from`.
    private static func skipValue(_ b: [UInt8], _ from: Int, _ end: Int) -> Int? {
        guard from < end else { return nil }
        switch b[from] {
        case UInt8(ascii: "\""):
            return skipString(b, from, end)
        case UInt8(ascii: "{"), UInt8(ascii: "["):
            var depth = 0
            var i = from
            while i < end {
                switch b[i] {
                case UInt8(ascii: "\""):
                    guard let next = skipString(b, i, end) else { return nil }
                    i = next
                    continue
                case UInt8(ascii: "{"), UInt8(ascii: "["):
                    depth += 1
                case UInt8(ascii: "}"), UInt8(ascii: "]"):
                    depth -= 1
                    if depth == 0 { return i + 1 }
                default:
                    break
                }
                i += 1
            }
            return nil
        default:
            var i = from
            while i < end, ![UInt8(ascii: ","), UInt8(ascii: "}"), UInt8(ascii: "]"), 0x20, 0x09, 0x0A, 0x0D].contains(b[i]) { i += 1 }
            return i > from ? i : nil
        }
    }
}
