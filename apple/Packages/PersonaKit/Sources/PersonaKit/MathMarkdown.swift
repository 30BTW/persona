import Foundation

/// Formulas in Markdown (docs/apple/ios.md「Math and diagrams」), rewritten into what MarkdownUI can carry before it parses:
/// - display math — `$$…$$` and `\[…\]` on lines of their own, or a line that is one formula — becomes a ```math
///   fence (`RenderedBlock` draws it);
/// - inline math — `$…$` and `\(…\)` — becomes an inline image `![…](persona-math:…)` (`MathInlineImages`).
/// Code spans, fences and indented code are left alone. A `$` opens only before a non-space and closes only after one
/// and not before a digit (pandoc's rule), so "$5 and $10" stays text; `\$` is a dollar. A span with CJK words in it
/// is prose, not a formula. A table's cells are read one by one, so a formula stays in its cell.
public nonisolated enum MathMarkdown {
    public static let scheme = "persona-math"
    public static let fence = "math"

    public static func rewrite(_ md: String) -> String {
        guard md.contains("$") || md.contains("\\(") || md.contains("\\[") else { return md }
        var out: [String] = []
        /// `within`: its opener stands behind a list or quote marker, and it ends with that item or quote too.
        var fence: (opener: MarkdownFence, within: Bool)?
        var block: (end: String, lines: [String])?
        /// Display math that stays as written, until `end` or the end of the item it is in.
        var written: String?
        var blocks = Blocks()
        var inTable = false
        let lines = md.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        for (n, line) in lines.enumerated() {
            let t = line.trimmingCharacters(in: .whitespaces)
            if var b = block {
                if t == b.end {
                    out += ["```" + Self.fence] + b.lines + ["```"]
                    block = nil
                } else {
                    b.lines.append(line)
                    block = b
                }
                continue
            }
            if let f = fence {
                let inside = f.within ? blocks.inside(line) : t
                if let inside {
                    if !f.within { blocks.pass(line) }
                    if f.opener.isClosed(by: inside) { fence = nil }
                    out.append(line)
                    continue
                }
                fence = nil
            }
            let goesOn = written == nil ? nil : blocks.goesOn(line)
            let read = blocks.read(line, inTable: inTable)
            if let end = written {
                if let goesOn {
                    if goesOn.hasPrefix(end) { written = nil } // `$$.` ends it too
                    out.append(line)
                    continue
                }
                written = nil
            }
            if read.kind != .code, let f = MarkdownFence.opening(read.text) {
                fence = (f, MarkdownFence.opening(t) == nil)
                inTable = false
                out.append(line)
                continue
            }
            if read.kind == .code {
                inTable = false
                out.append(line)
                continue
            }
            inTable = read.kind == .row || read.kind == .paragraph && n + 1 < lines.count && blocks.isHeader(read.text, over: lines[n + 1])
            // Deeper than that it stays as written: its fence would go out of the list item it is in and end the list.
            let mayDisplay = columns(line) < 4
            if read.text == "$$" || read.text == "\\[", !mayDisplay || t != read.text {
                written = read.text == "$$" ? "$$" : "\\]"
                inTable = false
                out.append(line)
                continue
            }
            if mayDisplay, t == "$$" || t == "\\[" {
                block = (t == "$$" ? "$$" : "\\]", [])
                blocks.end()
                inTable = false
                continue
            }
            let displayed = display(t)
            if !mayDisplay, displayed != nil, t.hasPrefix("$$") || t.hasPrefix("\\[") {
                out.append(line)
                continue
            }
            if inTable, t.contains("|"), displayed == nil || !t.hasPrefix("$$") && !t.hasPrefix("\\[") {
                out.append(row(line))
                continue
            }
            if mayDisplay, let tex = displayed {
                out += ["```" + Self.fence, tex, "```"]
                blocks.end()
                inTable = false
                continue
            }
            out.append(inline(line))
        }
        if let b = block { // never closed: as it was
            out += [b.end == "$$" ? "$$" : "\\["] + b.lines
        }
        return out.joined(separator: "\n")
    }

    /// How far a line is indented, a tab to the next multiple of four.
    private static func columns(_ line: String) -> Int {
        var n = 0
        for c in line {
            if c == " " { n += 1 } else if c == "\t" { n += 4 - n % 4 } else { break }
        }
        return n
    }

    /// A line that is one formula: `$$x$$`, `\[x\]`, or `$x$` alone.
    public static func display(_ t: String) -> String? {
        for (open, close) in [("$$", "$$"), ("\\[", "\\]")] where t.count > open.count + close.count && t.hasPrefix(open) && t.hasSuffix(close) {
            let tex = String(t.dropFirst(open.count).dropLast(close.count))
            if !tex.contains(close), !tex.trimmingCharacters(in: .whitespaces).isEmpty { return tex.trimmingCharacters(in: .whitespaces) }
        }
        let spans = inlineSpans(Array(t))
        if spans.count == 1, spans[0].range == 0..<t.count { return spans[0].tex }
        return nil
    }

    public struct Span: Equatable {
        public var range: Range<Int>
        public var tex: String
    }

    /// The inline formulas of a line, outside code spans.
    public static func inlineSpans(_ c: [Character]) -> [Span] {
        var spans: [Span] = []
        var i = 0
        var tick = 0 // inside a code span of this many backticks
        while i < c.count {
            if c[i] == "`" {
                var n = 0
                while i + n < c.count, c[i + n] == "`" { n += 1 }
                tick = tick == 0 ? n : (tick == n ? 0 : tick)
                i += n
                continue
            }
            if tick > 0 { i += 1; continue }
            if c[i] == "\\", i + 1 < c.count {
                if c[i + 1] == "(", let end = find(c, ["\\", ")"], from: i + 2) {
                    spans.append(Span(range: i..<(end + 2), tex: String(c[(i + 2)..<end])))
                    i = end + 2
                } else {
                    i += 2 // an escape (\$ is a dollar)
                }
                continue
            }
            if c[i] == "$", i + 1 < c.count, c[i + 1] != "$", !c[i + 1].isWhitespace {
                var j = i + 1
                var close: Int?
                while j < c.count {
                    if c[j] == "\\" { j += 2; continue }
                    if c[j] == "$" {
                        let afterDigit = j + 1 < c.count && c[j + 1].isNumber
                        if !c[j - 1].isWhitespace, !afterDigit, j + 1 >= c.count || c[j + 1] != "$", !isVariable(c, at: j) { close = j }
                        break
                    }
                    j += 1
                }
                if let close, plausible(c[(i + 1)..<close]) {
                    spans.append(Span(range: i..<(close + 1), tex: String(c[(i + 1)..<close])))
                    i = close + 1
                    continue
                }
            }
            i += 1
        }
        return spans
    }

    /// The `$` at `j` starts a shell variable, it ends no formula: `$HOME/bin:$PATH`, `$FOO/$BAR`, `${A}-${B}`. A name comes right after it, and
    /// what is before it is no end of a formula.
    private static func isVariable(_ c: [Character], at j: Int) -> Bool {
        guard j + 1 < c.count, c[j + 1].isASCII, c[j + 1].isLetter || c[j + 1] == "_" || c[j + 1] == "{" else { return false }
        return "/:;,.-=@\"".contains(c[j - 1])
    }

    /// A formula has no Chinese or Japanese words in it (outside `\text{…}`): between 「$10 一个月：」 and the next `$`
    /// is prose with two dollars in it.
    private static func plausible(_ tex: ArraySlice<Character>) -> Bool {
        guard tex.count <= 400 else { return false }
        let wide = tex.contains { ch in ch.unicodeScalars.contains { (0x3000...0x9FFF).contains($0.value) || (0xFF00...0xFFEF).contains($0.value) } }
        return !wide || String(tex).contains("\\text")
    }

    private static func find(_ c: [Character], _ pair: [Character], from: Int) -> Int? {
        var j = from
        while j + 1 < c.count {
            if c[j] == pair[0], c[j + 1] == pair[1] { return j }
            j += 1
        }
        return nil
    }

    // MARK: - Tables

    /// Which quotes and list items the lines are in, as the app's parser (cmark-gfm) keeps them. It says where a paragraph goes
    /// on, and so which of its lines is a table's header: the last one, when the line under it is a delimiter row in the same
    /// quote and item. A paragraph's line may leave the marker or the indent out, a table's may not.
    private struct Blocks {
        enum Kind { case blank, code, row, paragraph, other }
        private enum Container: Equatable {
            case quote
            /// How far its text is indented.
            case item(Int)
        }

        private var open: [Container] = []
        private var inParagraph = false
        /// The paragraph had a delimiter row of another width: the parser looks for no table in it again.
        private var isPlain = false
        /// The last line opened an item and had nothing more: a blank line ends that item.
        private var isEmptyItem = false
        /// In a block of HTML, until a blank line.
        private var inHTML = false

        /// What `line` is, and its text without the markers before it.
        mutating func read(_ line: String, inTable: Bool) -> (kind: Kind, text: String) {
            var at = Cursor(line)
            let kept = at.enter(open)
            if at.isBlank {
                if kept < open.count, open[kept] == .quote { open.removeLast(open.count - kept) } else if isEmptyItem { open.removeLast() }
                inParagraph = false
                isEmptyItem = false
                inHTML = false
                return (.blank, "")
            }
            if inHTML, kept == open.count { return (.code, at.rest) }
            inHTML = false
            var opened: [Container] = []
            // The parser takes no list marker past the hundredth on a line either: each looks at the whole of what is left.
            while at.indent < 4, let next = at.opens(interrupting: inParagraph && kept == open.count && opened.isEmpty, mayList: opened.count < 100) { opened.append(next) }
            let text = at.rest, stays = kept == open.count && opened.isEmpty
            let ends = at.indent < 4 && (AnswerParts.atxLevel(text) != nil || Self.isRule(text) || MarkdownFence.opening(text) != nil
                || startsHTML(text) || inParagraph && stays && isUnderline(text))
            if inParagraph, opened.isEmpty, !ends {
                // The parser keeps the indent of a line outside the paragraph's quote or item, and reads it as a cell.
                return (.paragraph, kept < open.count && at.indent > 0 && text.hasPrefix("|") ? "|" + text : text)
            }
            open = open.prefix(kept) + opened
            inParagraph = false
            isEmptyItem = text.isEmpty && opened.last != .quote
            if at.indent >= 4 { return (.code, text) }
            if startsHTML(text) {
                inHTML = true
                return (.code, text)
            }
            if ends { return (.other, text) }
            if inTable, stays { return (.row, text) }
            inParagraph = !text.isEmpty
            isPlain = false
            return (inParagraph ? .paragraph : .other, text)
        }

        /// Whether `text`, a paragraph's last line until now, is a table's header with `next` under it.
        mutating func isHeader(_ text: String, over next: String) -> Bool {
            guard !isPlain, next.contains("|") else { return false }
            var at = Cursor(next)
            guard at.enter(open) == open.count, at.indent < 4, AnswerParts.isDelimiterRow(at.rest) else { return false }
            guard AnswerParts.cells(text) == AnswerParts.cells(at.rest) else {
                isPlain = true
                return false
            }
            inParagraph = false
            return true
        }

        /// A formula's own fence follows, which stands in no item or quote and ends them all.
        mutating func end() {
            open = []
            inParagraph = false
            isEmptyItem = false
            inHTML = false
        }

        /// `line` is in a code block: the items it is out of are over for the parser, whatever the writer meant.
        mutating func pass(_ line: String) {
            var at = Cursor(line)
            let kept = at.enter(open)
            if !at.isBlank, kept < open.count { open.removeLast(open.count - kept) }
        }

        /// What `line` is inside the open quotes and items, nil when it is out of them.
        func inside(_ line: String) -> String? {
            var at = Cursor(line)
            return at.enter(open) == open.count ? at.rest : nil
        }

        /// `line`'s text while it is still in the open item or quote, or a line of the open paragraph; nil when that is over.
        func goesOn(_ line: String) -> String? {
            if !open.isEmpty, let text = inside(line) { return text }
            var after = self
            let next = after.read(line, inTable: false)
            return inParagraph && next.kind == .paragraph && after.open == open ? next.text : nil
        }

        private static func isRule(_ text: String) -> Bool {
            guard let mark = text.first, "-*_".contains(mark), text.allSatisfy({ $0 == mark || $0 == " " || $0 == "\t" }) else { return false }
            return AnswerParts.isThematicBreak(text)
        }

        /// The line under a heading.
        private func isUnderline(_ text: String) -> Bool { text.first.map { c in "=-".contains(c) && text.allSatisfy { $0 == c } } ?? false }

        /// A block of HTML that goes on until a blank line: a page's own tags, not one in a line of text.
        private func startsHTML(_ text: String) -> Bool {
            guard text.first == "<" else { return false }
            let tag = text.dropFirst().drop { $0 == "/" }, name = tag.prefix { $0.isASCII && ($0.isLetter || $0.isNumber) }, after = tag.dropFirst(name.count)
            guard Self.htmlBlocks.contains(name.lowercased()) else { return false }
            return after.isEmpty || " \t>".contains(after.first ?? " ") || after.hasPrefix("/>") // not `<table_name>`
        }

        private static let htmlBlocks: Set<String> = [
            "address", "article", "aside", "blockquote", "body", "caption", "center", "col", "colgroup", "dd", "details", "dialog", "dir", "div",
            "dl", "dt", "fieldset", "figcaption", "figure", "footer", "form", "h1", "h2", "h3", "h4", "h5", "h6", "head", "header", "hr", "html",
            "iframe", "legend", "li", "link", "main", "menu", "menuitem", "nav", "ol", "optgroup", "option", "p", "param", "section", "source",
            "summary", "table", "tbody", "td", "tfoot", "th", "thead", "title", "tr", "track", "ul",
        ]

        /// Goes through a line's start, marker by marker.
        private struct Cursor {
            private var left: Substring
            /// The columns of white space before `left`.
            private(set) var indent = 0
            private var column = 0

            init(_ line: String) {
                left = Substring(line)
                skip()
            }

            /// What is left, without the white space after it.
            var rest: String {
                var end = left.endIndex
                while end > left.startIndex, left[left.index(before: end)].isWhitespace { end = left.index(before: end) }
                return String(left[..<end])
            }
            var isBlank: Bool { left.isEmpty }

            private mutating func skip() {
                while let c = left.first, c == " " || c == "\t" {
                    let width = c == " " ? 1 : 4 - column % 4
                    indent += width
                    column += width
                    left = left.dropFirst()
                }
            }

            private mutating func pass(_ marker: Int) {
                left = left.dropFirst(marker)
                column += marker
                indent = 0
                skip()
            }

            /// How many of `containers` the line goes on in.
            mutating func enter(_ containers: [Container]) -> Int {
                for (n, container) in containers.enumerated() {
                    switch container {
                    case .quote:
                        guard indent < 4, left.first == ">" else { return n }
                        pass(1)
                        indent = max(0, indent - 1)
                    case .item(let width):
                        guard isBlank || indent >= width else { return n }
                        indent = max(0, indent - width)
                    }
                }
                return containers.count
            }

            /// The quote or list item that starts here. `interrupting`: over a paragraph, which only an item with text in it ends,
            /// and a number only when it is 1.
            mutating func opens(interrupting: Bool, mayList: Bool) -> Container? {
                if left.first == ">" {
                    pass(1)
                    indent = max(0, indent - 1)
                    return .quote
                }
                guard mayList else { return nil }
                let digits = left.prefix { $0.isASCII && $0.isNumber }
                guard let first = left.first, "-*+".contains(first) || !digits.isEmpty else { return nil }
                let bare = digits.isEmpty && left.dropFirst().allSatisfy { $0 == " " || $0 == "\t" } // a mark and nothing after it
                guard let content = bare ? "" : CJKEmphasis.listContent(rest), !Blocks.isRule(rest) else { return nil }
                if interrupting, content.isEmpty || !digits.isEmpty && Int(digits) != 1 { return nil }
                let before = indent, marker = digits.count + 1
                pass(marker)
                // More than four spaces after the marker are code in the item.
                let gap = isBlank || indent > 4 ? 1 : indent
                indent = max(0, indent - gap)
                return .item(before + marker + gap)
            }
        }
    }

    /// A table's row, each cell rewritten on its own. A cell ends at every `|` without a backslash right before it, in code
    /// too, as the app's parser (cmark-gfm) reads it: of `\\|` it takes the second backslash with the `|`.
    private static func row(_ line: String) -> String {
        var out = "", cell = "", escaped = false
        for ch in line {
            if ch == "|", !escaped {
                out += inline(cell) + "|"
                cell = ""
            } else {
                cell.append(ch)
            }
            escaped = ch == "\\"
        }
        return out + inline(cell)
    }

    private static func inline(_ line: String) -> String {
        guard !inlineSpans(Array(line)).isEmpty else { return line }
        let c = Array(lift(line))
        let spans = inlineSpans(c)
        var out = ""
        var at = 0
        for s in spans {
            out += String(c[at..<s.range.lowerBound])
            out += "![\(label(s.tex))](\(url(s.tex)))"
            at = s.range.upperBound
        }
        return out + String(c[at...])
    }

    // MARK: - Formulas out of bold, italics, strikethrough and links

    /// A line with every formula taken out of the bold, italics, strikethrough or link text around it (#36113). MarkdownUI
    /// draws an inline image only at a paragraph's top level and drops one inside those spans (their text goes through an
    /// `AttributedString`, which has no images), so the formula vanished. The text around it stays in its span, closed
    /// before the formula and opened again after it, with the spaces next to the formula outside (a delimiter after a
    /// space does not close): `**a $x$ b**` → `**a** $x$ **b**`, `[a $x$](u)` → `[a](u) $x$`; a span that held only the
    /// formula is gone. Innermost span first, until no formula is in one. Spans are read on one line as CommonMark reads
    /// them (`spans`); one that goes on to the next line is left as it was.
    static func lift(_ line: String) -> String {
        var line = line
        for _ in 0..<32 {
            guard let next = liftOnce(line) else { break }
            line = next
        }
        return line
    }

    /// A span of a line: all of it, its text, and what opens and closes it (`**` and `**`, `[` and `](u)`).
    struct TextSpan: Equatable {
        var outer: Range<Int>
        var inner: Range<Int>
        var open: String
        var close: String
    }

    /// The line with the innermost span that holds a formula split around its formulas; nil when no span holds one.
    private static func liftOnce(_ line: String) -> String? {
        let c = Array(line)
        let formulas = inlineSpans(c)
        guard !formulas.isEmpty else { return nil }
        func holds(_ s: TextSpan) -> Bool { formulas.contains { s.inner.contains($0.range.lowerBound) && $0.range.upperBound <= s.inner.upperBound } }
        guard let s = spans(c, formulas: formulas).filter(holds).min(by: { $0.inner.count < $1.inner.count }) else { return nil }
        var out = String(c[..<s.outer.lowerBound])
        /// A piece of the span's text between formulas, in the span again; only its spaces when that is all it is.
        func wrap(_ r: Range<Int>) {
            let piece = c[r]
            let lead = piece.prefix(while: \.isWhitespace).count
            let trail = piece.dropFirst(lead).reversed().prefix(while: \.isWhitespace).count
            let core = piece.dropFirst(lead).dropLast(trail)
            out += core.isEmpty ? String(piece)
                : String(piece.prefix(lead)) + s.open + String(core) + s.close + String(piece.suffix(trail))
        }
        var at = s.inner.lowerBound
        for f in formulas where s.inner.contains(f.range.lowerBound) {
            wrap(at..<f.range.lowerBound)
            out += String(c[f.range])
            at = f.range.upperBound
        }
        wrap(at..<s.inner.upperBound)
        return out + String(c[s.outer.upperBound...])
    }

    /// The bold, italics, strikethrough and link spans of a line. Formulas, code spans, escaped characters, autolinks and
    /// images are not looked into. A link is `[text](destination)` with its brackets and parentheses balanced; runs of
    /// `*`, `_` and `~~` open where they are left-flanking and close where they are right-flanking (`_` not inside a
    /// word), paired as CommonMark pairs them, so `**a *b*** c` is read as written (a lift writes such runs).
    static func spans(_ c: [Character], formulas: [Span]) -> [TextSpan] {
        var skip = [Bool](repeating: false, count: c.count)
        func mark(_ r: Range<Int>) { for k in r where k < c.count { skip[k] = true } }
        for f in formulas { mark(f.range) }
        var found: [TextSpan] = []
        // Code spans, escapes and autolinks first: nothing in them is a delimiter or a bracket.
        var i = 0
        while i < c.count {
            if skip[i] { i += 1; continue }
            switch c[i] {
            case "\\":
                mark(i..<(i + 2))
                i += 2
            case "`":
                var n = 0
                while i + n < c.count, c[i + n] == "`" { n += 1 }
                var j = i + n
                var close: Int?
                while j < c.count {
                    if c[j] == "`" {
                        var m = 0
                        while j + m < c.count, c[j + m] == "`" { m += 1 }
                        if m == n { close = j; break }
                        j += m
                    } else {
                        j += 1
                    }
                }
                if let close { mark(i..<(close + n)); i = close + n } else { i += n }
            case "<":
                if let j = c[(i + 1)...].firstIndex(of: ">"), j > i + 1, !c[(i + 1)..<j].contains(where: \.isWhitespace) {
                    mark(i..<(j + 1))
                    i = j + 1
                } else {
                    i += 1
                }
            default:
                i += 1
            }
        }
        // Links (and images, which are passed over): `[`, its `]` with brackets balanced, then `(`…`)` balanced.
        i = 0
        while i < c.count {
            guard !skip[i], c[i] == "[", let shut = balanced(c, from: i, open: "[", close: "]", skip: skip),
                  shut + 1 < c.count, c[shut + 1] == "(", !skip[shut + 1],
                  let end = balanced(c, from: shut + 1, open: "(", close: ")", skip: skip) else { i += 1; continue }
            let image = i > 0 && c[i - 1] == "!" && !skip[i - 1]
            if !image, shut > i + 1 {
                found.append(TextSpan(outer: i..<(end + 1), inner: (i + 1)..<shut, open: "[", close: String(c[shut...end])))
            }
            mark(image ? (i - 1)..<(end + 1) : shut..<(end + 1)) // the destination; an image whole
            i = image ? end + 1 : i + 1
        }
        // Emphasis and strikethrough runs, paired as CommonMark pairs them ("process emphasis"): a closer takes the nearest
        // opener of its character, two delimiters from each when both have two, one otherwise, from their inner sides;
        // the rule of 3 holds; `~~` pairs only with `~~`.
        func space(_ k: Int) -> Bool { k < 0 || k >= c.count || c[k].isWhitespace }
        func punctuation(_ k: Int) -> Bool { k >= 0 && k < c.count && (c[k].isPunctuation || c[k].isSymbol) }
        struct Run {
            let ch: Character
            let length: Int
            let opens: Bool
            let closes: Bool
            var start: Int // what is left of it: start..<end
            var end: Int
            var left: Int { end - start }
        }
        var runs: [Run] = []
        i = 0
        while i < c.count {
            guard !skip[i], c[i] == "*" || c[i] == "_" || c[i] == "~" else { i += 1; continue }
            let ch = c[i]
            var n = 0
            while i + n < c.count, c[i + n] == ch, !skip[i + n] { n += 1 }
            let end = i + n
            defer { i = end }
            if ch == "~", n != 2 { continue }
            let left = !space(end) && (!punctuation(end) || space(i - 1) || punctuation(i - 1))
            let right = !space(i - 1) && (!punctuation(i - 1) || space(end) || punctuation(end))
            runs.append(Run(ch: ch, length: n, opens: ch == "_" ? left && (!right || punctuation(i - 1)) : left,
                            closes: ch == "_" ? right && (!left || punctuation(end)) : right, start: i, end: end))
        }
        var k = 0
        while k < runs.count {
            guard runs[k].closes, runs[k].left > 0,
                  let o = runs[..<k].lastIndex(where: { o in
                      guard o.opens, o.left > 0, o.ch == runs[k].ch else { return false }
                      if o.ch == "~" { return o.length == runs[k].length }
                      let sum = o.length + runs[k].length
                      return !((o.closes || runs[k].opens) && sum % 3 == 0 && !(o.length % 3 == 0 && runs[k].length % 3 == 0))
                  })
            else { k += 1; continue }
            let use = runs[k].ch == "~" ? runs[k].length : (runs[o].left >= 2 && runs[k].left >= 2 ? 2 : 1)
            let inner = runs[o].end..<runs[k].start
            let delimiter = String(repeating: runs[k].ch, count: use)
            if !inner.isEmpty {
                found.append(TextSpan(outer: (runs[o].end - use)..<(runs[k].start + use), inner: inner, open: delimiter, close: delimiter))
            }
            runs[o].end -= use
            runs[k].start += use
            for between in (o + 1)..<k { runs[between].end = runs[between].start } // no longer delimiters
            if runs[k].left == 0 { k += 1 }
        }
        return found
    }

    /// Where the bracket opened at `from` closes, brackets in between balanced; nil when it does not on this line.
    private static func balanced(_ c: [Character], from: Int, open: Character, close: Character, skip: [Bool]) -> Int? {
        var depth = 0
        var j = from
        while j < c.count {
            if !skip[j] {
                if c[j] == open { depth += 1 } else if c[j] == close {
                    depth -= 1
                    if depth == 0 { return j }
                }
            }
            j += 1
        }
        return nil
    }

    /// The image's alt text (what VoiceOver reads): the TeX, without what would end the brackets.
    private static func label(_ tex: String) -> String {
        tex.replacingOccurrences(of: "[", with: "(").replacingOccurrences(of: "]", with: ")").replacingOccurrences(of: "\n", with: " ")
    }

    public static func url(_ tex: String) -> String {
        scheme + ":" + (tex.addingPercentEncoding(withAllowedCharacters: .alphanumerics) ?? "")
    }

    /// The TeX of a `persona-math:` URL.
    public static func tex(_ url: URL) -> String? {
        guard url.scheme == scheme else { return nil }
        let raw = url.absoluteString.dropFirst(scheme.count + 1)
        return String(raw).removingPercentEncoding
    }
}
