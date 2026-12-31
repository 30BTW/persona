import CoreGraphics
import Foundation
import PersonaKit

/// Panel-level splitter for long finished answers on iOS (`AnswerPartMemo`, `AssistantTextPart`).
///
/// Extends the core plain-block splitting rules with:
/// - wrapped visual-line estimation so dense CJK + inline-code replies with few raw newlines (e.g. ~3,600 bytes,
///   ~16-20 newlines wrapping to 80-100 visual lines across 2-3 iPhone screens) split into ~1-screen parts instead
///   of remaining one multi-screen `LazyVStack` row,
/// - exact `ReplyMetrics` / `MarkdownUI.Theme.persona` block gaps, and
/// - safe cuts at ATX heading boundaries without surrounding blank lines and between top-level unordered bullet items
///   while preserving CommonMark tight/loose list semantics, link definitions, fences, tables, quotes, math and HTML.
nonisolated enum ChatAnswerParts {
    enum Gap: Equatable, Hashable, Sendable {
        /// Fixed point spacing matching `ReplyMetrics` / `MarkdownUI.Theme.persona`.
        case points(CGFloat)
        /// Tight unordered-list continuation gap (`.em(ReplyMetrics.itemTop)`).
        case listItem

        func resolved(itemGap: CGFloat) -> CGFloat {
            switch self {
            case .points(let value): value
            case .listItem: itemGap
            }
        }
    }

    struct Part: Equatable, Hashable, Sendable {
        /// Markdown for this part, with any answer-wide link definitions appended so reference links resolve.
        let text: String
        /// Block spacing between the previous part's last block and this part's first; `.points(0)` for part 0.
        let gapKind: Gap
        /// 0-based line index in the original answer (`text.components(separatedBy: "\n")`) where this part starts.
        let line: Int

        /// Default-scale point gap (used by non-Dynamic-Type callers and layout tests).
        var gap: CGFloat {
            gapKind.resolved(itemGap: Theme.Level.body.size * ReplyMetrics.itemTop)
        }
    }

    /// Replies below all three thresholds stay a single row (~1.5 iPhone screens of text).
    static let minimumBytes = 4_500
    static let minimumLines = 60
    static let minimumVisualLines = 44

    /// Target budget per part (~0.8 iPhone screen so 2+ parts span or adjoin the viewport during drags).
    static let targetBytes = 2_400
    static let targetLines = 24
    static let targetVisualLines = 22

    /// Approximate full-width character columns that fit on one iPhone prose line inside a boxed reply.
    static let proseColumns: Double = 20.0
    static let listItemColumns: Double = 18.0

    /// Block kinds that have fixed margins under `MarkdownUI.Theme.persona`.
    enum Kind: Equatable {
        case paragraph
        case heading(Int)
        case code
        case table
        case bulletItem(marker: Character, looseList: Bool)

        var top: CGFloat {
            switch self {
            case .paragraph: 0
            case .heading(1): ReplyMetrics.heading1.top
            case .heading(2): ReplyMetrics.heading2.top
            case .heading(3): ReplyMetrics.heading3.top
            case .heading: ReplyMetrics.heading4.top
            case .code: ReplyMetrics.codeTop
            case .table: Theme.Space.xs
            case .bulletItem: Theme.Level.body.size * ReplyMetrics.itemTop
            }
        }

        var bottom: CGFloat {
            switch self {
            case .paragraph: ReplyMetrics.paragraphBottom
            case .heading(1): ReplyMetrics.heading1.bottom
            case .heading(2): ReplyMetrics.heading2.bottom
            case .heading(3): ReplyMetrics.heading3.bottom
            case .heading: ReplyMetrics.heading4.bottom
            case .code: ReplyMetrics.codeBottom
            case .table: Theme.Space.m
            case .bulletItem: ReplyMetrics.paragraphBottom
            }
        }
    }

    /// Estimates how many wrapped visual lines a single raw Markdown line occupies on an iPhone screen.
    static func visualLines(of line: String) -> Int {
        let trimmed = line.trimmingCharacters(in: .whitespaces)
        guard !trimmed.isEmpty else { return 0 }
        let isList = isTopLevelBullet(line) != nil
        let width = isList ? listItemColumns : proseColumns
        var columns: Double = 0
        for scalar in trimmed.unicodeScalars {
            columns += isWideScalar(scalar.value) ? 1.0 : 0.52
        }
        return max(1, Int(ceil(columns / width)))
    }

    /// Splits `text` into renderable parts when it exceeds the single-row budget and has safe cut points.
    /// Returns an empty array when the answer should stay whole.
    static func split(
        _ text: String,
        lines targetLines: Int = targetLines,
        bytes targetBytes: Int = targetBytes,
        visualLines targetVisualLines: Int = targetVisualLines
    ) -> [Part] {
        let lines = text.components(separatedBy: "\n")
        let totalBytes = text.utf8.count
        let totalVisual = totalBytes >= minimumBytes || lines.count >= minimumLines
            ? 0
            : lines.reduce(0) { $0 + visualLines(of: $1) }
        guard totalBytes >= minimumBytes || lines.count >= minimumLines || totalVisual >= minimumVisualLines else {
            return []
        }

        let blocks = parseBlocks(lines)
        guard blocks.count > 1, let definitions = linkDefinitions(lines, blocks) else { return [] }

        var parts: [Part] = []
        var start = 0
        var nextGap: Gap = .points(0)
        var size = (lines: 0, bytes: 0, visual: 0)

        for (index, block) in blocks.enumerated() {
            size.lines += block.range.count
            size.bytes += block.bytes
            size.visual += block.visualLines

            guard index + 1 < blocks.count,
                  size.lines >= targetLines || size.bytes >= targetBytes || size.visual >= targetVisualLines,
                  let cutGap = gapBetween(block, and: blocks[index + 1]) else {
                continue
            }

            let partText = sliceText(lines, blocks[start].range.lowerBound..<block.range.upperBound) + definitions
            parts.append(Part(text: partText, gapKind: nextGap, line: blocks[start].range.lowerBound))
            nextGap = cutGap
            start = index + 1
            size = (0, 0, 0)
        }

        let tailText = sliceText(lines, blocks[start].range.lowerBound..<lines.count) + definitions
        parts.append(Part(text: tailText, gapKind: nextGap, line: blocks[start].range.lowerBound))
        return parts.count > 1 ? parts : []
    }

    // MARK: - Block parsing

    struct Block {
        var range: Range<Int>
        var bytes: Int
        var visualLines: Int
        var kind: Kind?
        /// True when a blank line separated this block from the preceding block.
        var precededByBlankLine: Bool
        /// False inside display math or HTML comments that can span blank lines.
        var cuttable: Bool
    }

    static func parseBlocks(_ lines: [String]) -> [Block] {
        var out: [Block] = []
        var index = 0
        var inMath = false
        var inComment = false
        var sawBlank = false

        func updateDelimiters(for line: String, trimmed: String) {
            if line.contains("$$"), line.components(separatedBy: "$$").count.isMultiple(of: 2) {
                inMath.toggle()
            }
            if trimmed == "\\[" { inMath = true } else if trimmed == "\\]" { inMath = false }
            if let open = line.range(of: "<!--", options: .backwards) {
                inComment = line.range(of: "-->", range: open.upperBound..<line.endIndex) == nil
            } else if inComment, line.contains("-->") {
                inComment = false
            }
        }

        func appendBlock(_ range: Range<Int>, kind: Kind?, cuttable: Bool, precededByBlank: Bool) {
            var bytes = 0
            var visual = 0
            for i in range {
                bytes += lines[i].utf8.count + 1
                visual += visualLines(of: lines[i])
            }
            out.append(Block(
                range: range,
                bytes: bytes,
                visualLines: visual,
                kind: kind,
                precededByBlankLine: precededByBlank,
                cuttable: cuttable
            ))
        }

        while index < lines.count {
            let line = lines[index]
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            if trimmed.isEmpty {
                sawBlank = true
                index += 1
                continue
            }

            let start = index
            let precededByBlank = sawBlank
            sawBlank = false
            let cuttable = !inMath && !inComment

            // 1. Fenced code block at column 0.
            if cuttable, !line.hasPrefix(" "), !line.hasPrefix("\t"), let fence = MarkdownFence.opening(trimmed) {
                index += 1
                while index < lines.count {
                    let t = lines[index].trimmingCharacters(in: .whitespaces)
                    index += 1
                    if fence.isClosed(by: t) { break }
                }
                appendBlock(start..<index, kind: .code, cuttable: true, precededByBlank: precededByBlank)
                continue
            }

            // 2. Single-line ATX heading at column 0.
            if cuttable, !line.hasPrefix(" "), !line.hasPrefix("\t"), let level = atxLevel(line) {
                updateDelimiters(for: line, trimmed: trimmed)
                index += 1
                appendBlock(start..<index, kind: .heading(level), cuttable: true, precededByBlank: precededByBlank)
                continue
            }

            // 3. Top-level unordered bullet item at column 0 (plus its indented continuation lines).
            if cuttable, let marker = isTopLevelBullet(line) {
                updateDelimiters(for: line, trimmed: trimmed)
                index += 1
                var hasUnsafeChild = containsUnsafeBulletInline(line)
                var hasInternalBlank = false
                while index < lines.count {
                    let next = lines[index]
                    let nextTrimmed = next.trimmingCharacters(in: .whitespaces)
                    if nextTrimmed.isEmpty {
                        // A blank line continues the same list item only if followed by an indented line.
                        var look = index + 1
                        while look < lines.count, lines[look].trimmingCharacters(in: .whitespaces).isEmpty {
                            look += 1
                        }
                        if look < lines.count, isIndentedContinuation(lines[look]) {
                            hasInternalBlank = true
                            index = look
                            continue
                        }
                        break
                    }
                    if !next.hasPrefix(" "), !next.hasPrefix("\t") {
                        // Another top-level block (next bullet, heading, fence, thematic break, etc.) ends this item.
                        if isTopLevelBullet(next) != nil || atxLevel(next) != nil
                            || MarkdownFence.opening(nextTrimmed) != nil || isThematicBreak(nextTrimmed)
                            || nextTrimmed.hasPrefix(">") || nextTrimmed.hasPrefix("|")
                            || Pattern.orderedListItem.matches(nextTrimmed) {
                            break
                        }
                    }
                    if containsUnsafeBulletChild(next) { hasUnsafeChild = true }
                    updateDelimiters(for: next, trimmed: nextTrimmed)
                    index += 1
                }
                let kind: Kind? = (!hasInternalBlank && !hasUnsafeChild) ? .bulletItem(marker: marker, looseList: false) : nil
                appendBlock(start..<index, kind: kind, cuttable: true, precededByBlank: precededByBlank)
                continue
            }

            // 4. Generic chunk up to the next blank line, column-0 ATX heading, column-0 fence, or column-0 bullet.
            var fence: MarkdownFence?
            while index < lines.count {
                let cur = lines[index]
                let curTrimmed = cur.trimmingCharacters(in: .whitespaces)
                if let activeFence = fence {
                    index += 1
                    if activeFence.isClosed(by: curTrimmed) { fence = nil }
                    continue
                }
                if curTrimmed.isEmpty { break }
                if index > start, !inMath, !inComment, !cur.hasPrefix(" "), !cur.hasPrefix("\t") {
                    if atxLevel(cur) != nil || MarkdownFence.opening(curTrimmed) != nil {
                        break
                    }
                    // Interrupt a plain paragraph when a top-level bullet starts, except inside tables/blockquotes.
                    if isTopLevelBullet(cur) != nil,
                       !lines[start].trimmingCharacters(in: .whitespaces).hasPrefix("|"),
                       !lines[start].trimmingCharacters(in: .whitespaces).hasPrefix(">") {
                        break
                    }
                }
                if let opened = MarkdownFence.opening(curTrimmed) {
                    fence = opened
                } else {
                    updateDelimiters(for: cur, trimmed: curTrimmed)
                }
                index += 1
            }

            let slice = lines[start..<index]
            let kind = cuttable ? classifyPlainChunk(slice) : nil
            appendBlock(start..<index, kind: kind, cuttable: cuttable, precededByBlank: precededByBlank)
        }

        normalizeBulletListTightness(&out)
        return out
    }

    /// Applies CommonMark's list-level tightness rule: a contiguous run of unordered bullet items with the same marker
    /// is loose if ANY pair in the run is separated by a blank line. Cuts inside a partially loose run are disabled so
    /// splitting never changes a list's internal tightness.
    private static func normalizeBulletListTightness(_ blocks: inout [Block]) {
        var i = 0
        while i < blocks.count {
            guard case .bulletItem(let marker, _) = blocks[i].kind else {
                i += 1
                continue
            }
            var j = i + 1
            var anyBlank = false
            var allBlank = true
            while j < blocks.count, case .bulletItem(let nextMarker, _) = blocks[j].kind, nextMarker == marker {
                if blocks[j].precededByBlankLine {
                    anyBlank = true
                } else {
                    allBlank = false
                }
                j += 1
            }
            if anyBlank {
                for k in i..<j {
                    if allBlank {
                        blocks[k].kind = .bulletItem(marker: marker, looseList: true)
                    } else {
                        // Mixed tight+loose list: keep whole so CommonMark tightness stays identical.
                        blocks[k].kind = nil
                    }
                }
            }
            i = j
        }
    }

    /// Computes the exact MarkdownUI spacing between `before` and `after`, or nil if a cut here is not safe.
    private static func gapBetween(_ before: Block, and after: Block) -> Gap? {
        guard after.cuttable, let left = before.kind, let right = after.kind else { return nil }
        switch (left, right) {
        case (.bulletItem(let lm, let lLoose), .bulletItem(let rm, let rLoose)) where lm == rm && lLoose == rLoose:
            return lLoose ? .points(ReplyMetrics.paragraphBottom) : .listItem
        case (.bulletItem, .bulletItem):
            // Adjacent bullet lists with different markers or tightness: avoid subtle container-edge differences.
            return nil
        default:
            return .points(max(left.bottom, right.top))
        }
    }

    private static func classifyPlainChunk(_ chunk: ArraySlice<String>) -> Kind? {
        guard let first = chunk.first, !first.hasPrefix(" "), !first.hasPrefix("\t") else { return nil }
        if first.hasPrefix("|") {
            let rows = Array(chunk)
            guard rows.count >= 2, isDelimiterRow(rows[1]), cells(rows[0]) == cells(rows[1]),
                  rows.dropFirst(2).allSatisfy({ $0.hasPrefix("|") }) else { return nil }
            return .table
        }
        for (n, line) in chunk.enumerated() where startsOtherBlock(line, continuation: n > 0) {
            return nil
        }
        return .paragraph
    }

    static func atxLevel(_ line: String) -> Int? {
        let hashes = line.prefix(while: { $0 == "#" }).count
        guard (1...6).contains(hashes) else { return nil }
        let rest = line.dropFirst(hashes)
        return rest.isEmpty || rest.first == " " || rest.first == "\t" ? hashes : nil
    }

    /// Returns the unordered bullet marker (`-`, `*`, `+`) if `line` starts a top-level bullet item at column 0.
    static func isTopLevelBullet(_ line: String) -> Character? {
        guard let first = line.first, first == "-" || first == "*" || first == "+" else { return nil }
        let rest = line.dropFirst()
        guard let second = rest.first, second == " " || second == "\t" else { return nil }
        if isThematicBreak(line.trimmingCharacters(in: .whitespaces)) { return nil }
        return first
    }

    private static func isIndentedContinuation(_ line: String) -> Bool {
        line.hasPrefix("  ") || line.hasPrefix("\t")
    }

    private static func containsUnsafeBulletInline(_ line: String) -> Bool {
        line.contains("![") || line.contains("$") || line.contains("\\(") || line.contains("\\[")
    }

    private static func containsUnsafeBulletChild(_ line: String) -> Bool {
        let t = line.trimmingCharacters(in: .whitespaces)
        if t.hasPrefix(">") || t.hasPrefix("<") || t.hasPrefix("|") || MarkdownFence.opening(t) != nil {
            return true
        }
        if containsUnsafeBulletInline(line) || isThematicBreak(t) || Pattern.definitionStart.matches(t) {
            return true
        }
        return false
    }

    private static func startsOtherBlock(_ line: String, continuation: Bool) -> Bool {
        let t = line.trimmingCharacters(in: .whitespaces)
        if t.hasPrefix(">") || t.hasPrefix("<") || t.hasPrefix("|") || line.contains("![") { return true }
        if line.contains("$") || line.contains("\\(") || line.contains("\\[") { return true }
        if MarkdownFence.opening(t) != nil || atxLevel(t) != nil || isDelimiterRow(t) { return true }
        if Pattern.listItem.matches(t) || isThematicBreak(t) || Pattern.definitionStart.matches(t) { return true }
        if continuation, Pattern.setextUnderline.matches(t) { return true }
        return false
    }

    private static func isThematicBreak(_ line: String) -> Bool {
        Pattern.thematicBreak.matches(line)
    }

    private static func isDelimiterRow(_ line: String) -> Bool {
        line.contains("-") && Pattern.delimiterRow.matches(line.trimmingCharacters(in: .whitespaces))
            && (line.contains("|") || line.contains(":"))
    }

    private static func cells(_ line: String) -> Int {
        var t = line.trimmingCharacters(in: .whitespaces).replacingOccurrences(of: "\\|", with: "")
        if t.hasPrefix("|") { t.removeFirst() }
        if t.hasSuffix("|") { t.removeLast() }
        return t.split(separator: "|", omittingEmptySubsequences: false).count
    }

    private static func linkDefinitions(_ lines: [String], _ blocks: [Block]) -> String? {
        var found: [String] = []
        for block in blocks {
            for line in lines[block.range] {
                let t = line.trimmingCharacters(in: .whitespaces)
                guard !line.hasPrefix("    "), Pattern.definitionStart.matches(t) else { break }
                guard Pattern.definition.matches(t) else { return nil }
                found.append(t)
            }
        }
        return found.isEmpty ? "" : "\n\n" + found.joined(separator: "\n")
    }

    private static func sliceText(_ lines: [String], _ range: Range<Int>) -> String {
        var part = lines[range]
        while let last = part.last, last.trimmingCharacters(in: .whitespaces).isEmpty { part.removeLast() }
        return part.joined(separator: "\n")
    }

    private static func isWideScalar(_ v: UInt32) -> Bool {
        (0x1100...0x115F).contains(v)
            || (0x2E80...0xA4CF).contains(v)
            || (0xAC00...0xD7A3).contains(v)
            || (0xF900...0xFAFF).contains(v)
            || (0xFE10...0xFE6F).contains(v)
            || (0xFF00...0xFF60).contains(v)
            || (0xFFE0...0xFFE6).contains(v)
            || (0x1F300...0x1FAFF).contains(v)
            || (0x20000...0x2FFFD).contains(v)
    }

    private enum Pattern {
        static let listItem = make(#"^([-*+]|\d{1,9}[.)])(\s|$)"#)
        static let orderedListItem = make(#"^\d{1,9}[.)](\s|$)"#)
        static let thematicBreak = make(#"^([-*_])(\s*\1){2,}$"#)
        static let definitionStart = make(#"^\[[^\]]+\]:"#)
        static let definition = make(#"^\[[^\]]+\]:\s*\S+(\s+("[^"]*"|'[^']*'|\([^)]*\)))?$"#)
        static let setextUnderline = make(#"^(=+|-+)$"#)
        static let delimiterRow = make(#"^\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?$"#)

        private static func make(_ p: String) -> NSRegularExpression { try! NSRegularExpression(pattern: p) }
    }
}

private extension NSRegularExpression {
    nonisolated func matches(_ s: String) -> Bool {
        firstMatch(in: s, range: NSRange(s.startIndex..., in: s)) != nil
    }
}
