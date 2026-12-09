import Foundation

/// A model id the way people read it (#26534), as the web's `lib/model-display.ts` writes it; both are pinned by
/// spec/fixtures/model-names/names.json. "claude-opus-5-5" is "Opus 5.5", "seed-ultrafast[1m]" is "Seed Ultrafast",
/// "openai/gpt-5.5" is "GPT-5.5"; where a model runs and its context window are not part of its name, and a name with
/// capitals of its own ("GLM-4.6") is kept as written. Display only: requests carry the raw id.
nonisolated enum ModelNames {
    /// `id` as people read it; "" for an empty id or a placeholder such as "<synthetic>".
    static func displayName(_ id: String?) -> String {
        let s = cleanRef(id)
        if s.isEmpty || placeholder(s) { return "" }
        let base = core(s)
        if base.isEmpty {
            let t = s.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
            return !t.isEmpty && t != s ? displayName(t) : ""
        }
        if let named = claude(base) ?? gpt(base) { return named }
        // A name, not an id (ids have no spaces): its lower-case words as a name's ("seed Lite" → "Seed Lite").
        if base.contains(where: \.isWhitespace) {
            return base.split(whereSeparator: \.isWhitespace).map { w in
                let w = String(w)
                return matches(w, "^[a-z0-9.]+$") ? word(w) : w
            }.joined(separator: " ")
        }
        if base.lowercased() != base { return base }
        return base.split(whereSeparator: { "-_:".contains($0) }).map { word(String($0)) }.joined(separator: " ")
    }

    /// The context window a trailing size marker names, in capitals ("[1m]" → "1M"); "" when the id has none.
    static func contextSize(_ id: String?) -> String { cutWindow(cleanRef(id)).size }

    /// A model as a confirmation or a list wrote it, without terminal styling, Markdown marks or quotes around it, or
    /// what Claude Code says after it ("`Opus 5.5` and saved as your default for new sessions").
    static func cleanRef(_ id: String?) -> String {
        var s = replacing(id ?? "", "\u{1b}\\[[\\d;]*[@-~]", with: "")
        if let saved = s.lowercased().range(of: " and saved as "), saved.lowerBound > s.lowercased().startIndex {
            s = String(s.prefix(s.lowercased().distance(from: s.lowercased().startIndex, to: saved.lowerBound)))
        }
        let marks = CharacterSet(charactersIn: "`*\"'")
        while true {
            let t = s.trimmingCharacters(in: .whitespacesAndNewlines).trimmingCharacters(in: marks)
                .trimmingCharacters(in: .whitespacesAndNewlines)
            if t == s { return s }
            s = t
        }
    }

    /// A name a list gives, without a trailing context-window qualifier ("Opus 5.5 (1M context)", "Opus [1m]"), and
    /// the size it named ("1M"; "" when none). Another qualifier ("Default (recommended)") stays.
    static func withoutContextQualifier(_ name: String) -> (name: String, size: String) {
        guard let m = groups(name, "^(.*?)\\s*[(（\\[]([^()（）\\[\\]]*)[)）\\]]\\s*$"), // i18n-ignore
              let head = m[1]?.trimmingCharacters(in: .whitespaces), !head.isEmpty,
              let inner = m[2]?.trimmingCharacters(in: .whitespaces),
              let size = groups(inner, "^(\\d+(?:\\.\\d+)?)\\s*([km])(?:\\s*(?:context|ctx|tokens?|上下文|コンテキスト))?$", caseInsensitive: true), // i18n-ignore
              let digits = size[1], let unit = size[2] else { return (name, "") }
        return (head, digits + unit.uppercased())
    }

    // MARK: The web's helpers

    private static let tiers: Set<String> = ["opus", "sonnet", "haiku", "fable"]
    private static let brands = ["deepseek": "DeepSeek", "minimax": "MiniMax", "openai": "OpenAI"]

    private static func core(_ id: String) -> String {
        var s = cutWindow(id).name
        if let slash = s.lastIndex(of: "/") { s = String(s[s.index(after: slash)...]) }
        if s.hasPrefix("~") { s.removeFirst() }
        let lower = s.lowercased()
        if let r = lower.range(of: "anthropic.") {
            let at = lower.distance(from: lower.startIndex, to: r.lowerBound)
            let prefix = String(s.prefix(max(at - 1, 0)))
            if at == 0 || (at > 1 && at <= 9 && Array(s)[at - 1] == "." && matches(prefix, "^[a-zA-Z]+$")) {
                s = String(s.dropFirst(at + "anthropic.".count))
            }
        }
        if let vertex = s.lastIndex(of: "@"), vertex > s.startIndex { s = String(s[..<vertex]) }
        s = replacing(s, "-v\\d+:\\d+$", with: "")
        if let r = s.range(of: "-\\d{8}(?:-\\d{1,2})?$", options: .regularExpression), r.lowerBound > s.startIndex {
            s.removeSubrange(r)
        }
        return s
    }

    private static func cutWindow(_ s: String) -> (name: String, size: String) {
        guard let m = groups(s, "^(.+?)\\s*(?:\\[(\\d+(?:\\.\\d+)?)([km])\\]|\\(\\s*(\\d+(?:\\.\\d+)?)([km])\\s+context\\s*\\))$",
                             caseInsensitive: true),
              let name = m[1], let digits = m[2] ?? m[4], let unit = m[3] ?? m[5] else { return (s, "") }
        return (name.trimmingCharacters(in: .whitespaces), digits + unit.uppercased())
    }

    private static func cap(_ s: String) -> String { s.isEmpty ? s : s.prefix(1).uppercased() + s.dropFirst() }

    private static func claude(_ s: String) -> String? {
        let l = s.lowercased()
        if tiers.contains(l) { return cap(l) }
        guard l.hasPrefix("claude-") else { return nil }
        let parts = l.dropFirst("claude-".count).split(separator: "-", omittingEmptySubsequences: false).map(String.init)
        let versions = { (xs: ArraySlice<String>) in xs.allSatisfy { matches($0, "^\\d{1,2}$") } }
        if let first = parts.first, tiers.contains(first), versions(parts.dropFirst()) {
            return [cap(first), parts.dropFirst().joined(separator: ".")].filter { !$0.isEmpty }.joined(separator: " ")
        }
        if parts.count > 1, let last = parts.last, tiers.contains(last), versions(parts.dropLast()) {
            return "\(cap(last)) \(parts.dropLast().joined(separator: "."))"
        }
        return nil
    }

    private static func gpt(_ s: String) -> String? {
        let l = s.lowercased()
        guard l.hasPrefix("gpt-") else { return nil }
        let parts = l.dropFirst(4).split(separator: "-", omittingEmptySubsequences: false).map(String.init)
        guard !parts.isEmpty, !parts.contains(where: \.isEmpty) else { return nil }
        return "GPT-" + parts.enumerated().map { $0.offset == 0 ? $0.element : cap($0.element) }.joined(separator: " ")
    }

    private static func word(_ w: String) -> String {
        if let brand = brands[w] { return brand }
        if matches(w, "^\\d[\\d.]*$") || matches(w, "^o\\d+$") { return w }
        if w.count <= 4 && matches(w, "^[a-z]+$") && !matches(w, "[aeiouy]") { return w.uppercased() }
        if matches(w, "^\\d+[bkm]$") { return w.uppercased() }
        return cap(w)
    }

    private static func placeholder(_ s: String) -> Bool { s.hasPrefix("<") && s.hasSuffix(">") }

    // MARK: Regular expressions

    private static func matches(_ s: String, _ pattern: String) -> Bool {
        s.range(of: pattern, options: .regularExpression) != nil
    }

    private static func replacing(_ s: String, _ pattern: String, with template: String) -> String {
        s.replacingOccurrences(of: pattern, with: template, options: .regularExpression)
    }

    /// The capture groups of the first match (index 0 the whole match; nil for a group that took no part).
    private static func groups(_ s: String, _ pattern: String, caseInsensitive: Bool = false) -> [String?]? {
        guard let re = try? NSRegularExpression(pattern: pattern, options: caseInsensitive ? [.caseInsensitive] : []),
              let m = re.firstMatch(in: s, range: NSRange(s.startIndex..., in: s)) else { return nil }
        return (0..<m.numberOfRanges).map { i in Range(m.range(at: i), in: s).map { String(s[$0]) } }
    }
}
