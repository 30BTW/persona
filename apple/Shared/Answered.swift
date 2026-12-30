import Foundation

// Shared answered interaction formatting and status handling (docs/protocol/protocol.md, #1688).
// Aligns with web/src/lib/answered.ts and Android HubInteractionCenter.

nonisolated struct ResolveResult: Codable, Sendable {
    var ok: Bool?
    var already: Bool?
    var status: String?
    var resolution: Resolution?
}

// The hub still holds the card in these states (#18270). A terminal draft or dialog refused delivery before typing
// anything, so the user can try again once it is cleared.
nonisolated enum AnswerDelivery: String, Sendable {
    case queued, unconfirmed
    case inputDraft = "input_draft"
    case dialogOpen = "dialog_open"

    /// Explicit resolution action asking the manager to interrupt the turn and deliver a queued answer now (#19397).
    static let interruptAndDeliverAction = "interrupt_and_deliver"

    var blocksAnswer: Bool { self == .queued || self == .unconfirmed }

    /// Localized wait-reason copy for a queued answer (`answer_wait_reason`, #19397).
    /// Nil, blank, or unknown future codes fall back to the generic in-turn busy copy, matching Web and Android.
    static func waitReasonText(_ reason: String?) -> String {
        switch reason?.trimmingCharacters(in: .whitespacesAndNewlines) {
        case "checking":
            return String(localized: "Checking how to deliver the answer.")
        case "working", "busy":
            return String(localized: "The current turn is running and safe in-turn delivery is unavailable.")
        case "delivery_busy":
            return String(localized: "Another message is being delivered to this Agent.")
        case "transcript_unavailable":
            return String(localized: "The conversation record cannot be read right now.")
        case "native_layout", "native_unavailable":
            return String(localized: "The native question screen could not be identified safely.")
        case "native_changed":
            return String(localized: "The native question changed before submission.")
        case "draft":
            return String(localized: "The native answer editor contains a local draft.")
        case "protocol_unsupported":
            return String(localized: "This Codex version does not support in-turn answers.")
        case "older_peer":
            return String(localized: "Persona on the Agent's computer needs an update for safe in-turn answers.")
        case "compacting":
            return String(localized: "The Agent is compacting its conversation.")
        case "multiple_questions":
            return String(localized: "Several questions are open; the native target cannot be identified safely.")
        case "protocol_unavailable":
            return String(localized: "The Codex connection is not ready to accept an in-turn answer.")
        case "claude_hook_unavailable":
            return String(localized: "This question has no confirmed in-turn reply channel. Sending through the available channel would interrupt the turn.")
        default:
            return String(localized: "The current turn is running and safe in-turn delivery is unavailable.")
        }
    }

    /// Non-negative whole seconds elapsed since `queuedAt` at `now`.
    static func elapsedSeconds(since queuedAt: Date, now: Date) -> Int {
        max(0, Int(floor(now.timeIntervalSince(queuedAt))))
    }

    /// Localized elapsed wait suffix (`Waiting 12s.`), matching Web and Android.
    static func waitElapsedText(seconds: Int) -> String {
        let clamped = max(0, seconds)
        return String(localized: "Waiting \(clamped)s.")
    }

    /// Complete localized status line for an interaction's delivery state at `now`.
    /// Keeps the legacy generic queued copy when older managers omit both `answer_wait_reason` and `answer_queued_at`.
    static func statusLine(for interaction: Interaction, now: Date = .now) -> String? {
        guard let state = interaction.answerDeliveryState else { return nil }
        switch state {
        case .queued:
            let trimmedReason = interaction.answerWaitReason?.trimmingCharacters(in: .whitespacesAndNewlines)
            let hasReason = trimmedReason?.isEmpty == false
            let queuedAt = interaction.answerQueuedAt.flatMap { $0.isMeaningful ? $0 : nil }
            if !hasReason, queuedAt == nil {
                return String(localized: "The answer is queued. It will be delivered when the Agent is idle.")
            }
            let reason = waitReasonText(trimmedReason)
            if let queuedAt {
                let elapsed = waitElapsedText(seconds: elapsedSeconds(since: queuedAt, now: now))
                return "\(reason) \(elapsed)"
            }
            return reason
        case .unconfirmed:
            return String(localized: "Codex did not confirm the answer. Check the conversation or terminal before trying again.")
        case .inputDraft:
            return String(localized: "The terminal has a draft. Send or clear it there, then submit your answer again.")
        case .dialogOpen:
            return String(localized: "The terminal is waiting for a choice. Resolve it there, then submit your answer again.")
        }
    }
}

nonisolated extension Resolution {
    var isInterruptAndDeliver: Bool { action == AnswerDelivery.interruptAndDeliverAction }
}

nonisolated extension Interaction {
    var answerDeliveryState: AnswerDelivery? { answerDelivery.flatMap(AnswerDelivery.init(rawValue:)) }
    var answerLocked: Bool { answerDeliveryState?.blocksAnswer == true }
    var canInterruptQueuedAnswer: Bool { answerDeliveryState == .queued && canInterruptAnswer == true }

    /// Whether `resolution` may be submitted against this card's current delivery lock.
    /// Ordinary answers stay blocked while `answerLocked` is true; explicit `interrupt_and_deliver`
    /// recovery bypasses `answerLocked` only while queued with `can_interrupt_answer == true`.
    func allowsResolutionWhileLocked(_ resolution: Resolution) -> Bool {
        if resolution.isInterruptAndDeliver { return canInterruptQueuedAnswer }
        return !answerLocked
    }
}

// Like Web's markCardAnswerQueued, show the receipt on the current card as soon as the hub accepts it.
nonisolated func markInteractionAnswerQueued(_ interactions: [Interaction], answered: Interaction) -> [Interaction] {
    interactions.map { interaction in
        guard interaction.answerDelivery == nil, interactionRemovalMatches(interaction, resolved: answered) else {
            return interaction
        }
        var queued = interaction
        queued.answerDelivery = AnswerDelivery.queued.rawValue
        return queued
    }
}

/// Clears `canInterruptAnswer` on the matching queued occurrence after the hub accepts `interrupt_and_deliver`.
nonisolated func markInteractionInterruptRequested(_ interactions: [Interaction], interrupted: Interaction) -> [Interaction] {
    interactions.map { interaction in
        guard interaction.canInterruptQueuedAnswer, interactionRemovalMatches(interaction, resolved: interrupted) else {
            return interaction
        }
        var updated = interaction
        updated.canInterruptAnswer = false
        return updated
    }
}

nonisolated struct AnswerLine: Hashable, Sendable {
    var label: String
    var answer: String
}

nonisolated enum Answered {
    static var modeLabels: [String: String] {
        [
            "acceptEdits": String(localized: "Auto-Edit"),
            "bypassPermissions": String(localized: "Allow Everything"),
            "default": String(localized: "Confirm each step")
        ]
    }

    static func answerLines(_ ix: Interaction, _ r: Resolution) -> [AnswerLine] {
        if r.cancel == true { return [AnswerLine(label: "", answer: String(localized: "Question closed without an answer"))] }
        if r.dismiss == true { return [AnswerLine(label: "", answer: String(localized: "Handed back to the computer"))] }
        switch ix.kind {
        case .question:
            let answers = r.answers ?? [:]
            return (ix.questions ?? []).map { q in
                AnswerLine(label: shownQuestion(ix, q.question), answer: answers[q.question] ?? String(localized: "(No answer)"))
            }
        case .plan:
            if r.approve == true {
                let mode = r.mode ?? ""
                let text = modeLabels[mode].map { String(localized: "Approve (\($0))", comment: "Plan approved, with the permission mode") } ?? String(localized: "Approve [Notification Actions 8cbe69]")
                return [AnswerLine(label: "", answer: text)]
            }
            if let feedback = r.feedback, !feedback.isEmpty {
                return [AnswerLine(label: "", answer: String(localized: "Send back: \(feedback)"))]
            }
            return [AnswerLine(label: "", answer: String(localized: "Send Back [Notification Actions a20f13]"))]
        case .permission:
            if r.allow == true {
                let edited = !(r.editedText?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ?? true)
                let base: String
                if r.always == true {
                    base = String(localized: "Always Allow")
                } else if edited {
                    base = String(localized: "Allowed (edited)")
                } else {
                    base = String(localized: "Allow [Notification Actions ce7ef2]")
                }
                let senderKey = (r.selectedSender?.isEmpty == false ? r.selectedSender : ix.defaultSender)
                if let senderKey,
                   let senderLabel = ix.senderOptions?.first(where: { $0.key == senderKey })?.label.trimmingCharacters(in: .whitespacesAndNewlines),
                   !senderLabel.isEmpty {
                    return [AnswerLine(label: "", answer: "\(base) · \(senderLabel)")]
                }
                return [AnswerLine(label: "", answer: base)]
            }
            if r.allow == false {
                if let msg = r.message?.trimmingCharacters(in: .whitespacesAndNewlines), !msg.isEmpty {
                    return [AnswerLine(label: "", answer: String(localized: "Denied: \(msg)"))]
                }
                return [AnswerLine(label: "", answer: String(localized: "Deny"))]
            }
            return [AnswerLine(label: "", answer: String(localized: "Done [Inbox View 59f6c8]"))]
        case .elicitation:
            return elicitationLines(ix, r)
        default:
            // A held message's card (#25971): whether it went in, not the option's words.
            if let receipt = ix.heldMessage?.receipt(r) { return [AnswerLine(label: "", answer: receipt)] }
            let options = ix.dialog?.options ?? []
            func labelOf(_ key: String) -> String {
                options.first(where: { $0.key == key })?.label ?? key
            }
            let isSecret = ix.secret == true || r.text == "<redacted>"
            let typed = (r.text?.isEmpty == false) ? (isSecret ? String(localized: "(Entered)") : r.text!) : nil
            var picked: [String] = []
            if let opts = r.options {
                picked = opts.map(labelOf)
            } else if let opt = r.option {
                picked = [labelOf(opt)]
            }
            let all = (picked + (typed.map { [$0] } ?? [])).filter { !$0.isEmpty }
            let combined = all.joined(separator: String(localized: ", ", comment: "Separator between items in a list"))
            return [AnswerLine(label: "", answer: combined.isEmpty ? String(localized: "Done [Inbox View 59f6c8]") : combined)]
        }
    }

    /// An MCP form or link: how it was answered, and for a form what was filled in (a secret only says it was), in the
    /// form's order.
    private static func elicitationLines(_ ix: Interaction, _ r: Resolution) -> [AnswerLine] {
        switch r.action {
        case Elicitation.Action.decline.rawValue: return [AnswerLine(label: "", answer: String(localized: "Declined"))]
        case Elicitation.Action.cancel.rawValue: return [AnswerLine(label: "", answer: String(localized: "Canceled"))]
        case Elicitation.Action.accept.rawValue: break
        default: return [AnswerLine(label: "", answer: String(localized: "Done [Inbox View 59f6c8]"))]
        }
        if ix.elicitation?.isURL == true { return [AnswerLine(label: "", answer: String(localized: "Opened the link, continued"))] }
        let content = r.content ?? [:]
        let lines = Elicitation.fields(ix.elicitation?.requestedSchema, order: ix.elicitation?.fieldOrder).compactMap { f in
            content[f.key].map { AnswerLine(label: f.title, answer: Elicitation.shown(f, $0)) }
        }
        return lines.isEmpty ? [AnswerLine(label: "", answer: String(localized: "Submitted"))] : lines
    }

    static func endedText(_ status: String?) -> String {
        switch status {
        case "expired":
            return String(localized: "The question expired; your answer wasn't delivered")
        case "cancelled":
            return String(localized: "The question was withdrawn on the computer; your answer wasn't delivered")
        case "dismissed":
            return String(localized: "The question was handed back to the computer; your answer wasn't delivered")
        default:
            return String(localized: "The question is closed; your answer wasn't delivered")
        }
    }

    /// Plain words for a question of a `format: "markdown"` card (#41426, #41541); any other card keeps the text
    /// as written. Marks-only Markdown falls back to the input so a label never goes blank.
    static func shownQuestion(_ ix: Interaction, _ text: String) -> String {
        guard ix.format == "markdown" else { return text }
        let plain = plainMarkdown(text)
        return plain.isEmpty ? text : plain
    }

    // Compiled once (P4: never compile NSRegularExpression per call).
    private static let blockquoteRe = try! NSRegularExpression(pattern: #"^(?:\s*>)+\s?"#)
    private static let headingOpenRe = try! NSRegularExpression(pattern: #"^\s*#{1,6}\s+"#)
    private static let headingCloseRe = try! NSRegularExpression(pattern: #"\s+#+\s*$"#)
    private static let listMarkerRe = try! NSRegularExpression(pattern: #"^\s*(?:[-*+]|\d{1,9}[.)])\s+(?:\[[ xX]\]\s+)?"#)
    private static let autolinkRe = try! NSRegularExpression(pattern: #"<(https?://[^\s<>]+)>"#)
    private static let literalTokenRe = try! NSRegularExpression(
        pattern: #"[A-Za-z0-9_.~-]++(?:/[A-Za-z0-9_.~-]++)+|[A-Za-z0-9_.-]+\.[A-Za-z0-9]{1,8}"#
    )
    private static let inlineLinkRe = try! NSRegularExpression(pattern: #"!?\[([^\]\n]*)\]\([^)\n]*\)"#)
    private static let refLinkRe = try! NSRegularExpression(pattern: #"\[([^\]\n]+)\]\[[^\]\n]*\]"#)
    private static let boldStarRe = try! NSRegularExpression(pattern: #"\*\*(?=\S)([^\n]*?\S)\*\*"#)
    private static let boldUnderRe = try! NSRegularExpression(pattern: #"(^|[^A-Za-z0-9_])__(?=\S)([^\n]*?\S)__(?![A-Za-z0-9_])"#)
    private static let strikeRe = try! NSRegularExpression(pattern: #"(^|[^A-Za-z0-9_])~~(?=\S)([^\n]*?\S)~~(?![A-Za-z0-9_])"#)
    private static let italicStarRe = try! NSRegularExpression(pattern: #"(^|[^A-Za-z0-9_*])\*(?=\S)([^*\n]*?\S)\*(?![A-Za-z0-9_*])"#)
    private static let italicUnderRe = try! NSRegularExpression(pattern: #"(^|[^A-Za-z0-9_])_(?=\S)([^_\n]*?\S)_(?![A-Za-z0-9_])"#)
    private static let unpairedStarTickRe = try! NSRegularExpression(pattern: #"\*{2,}|`+"#)
    private static let unpairedUnderTildeRe = try! NSRegularExpression(pattern: #"_{2,}|~{2,}"#)
    private static let htmlTagRe = try! NSRegularExpression(pattern: #"</?[a-zA-Z][^<>]*>"#)

    /// One-line plain words from Markdown, matching web's `plainMarkdown` (`web/src/lib/plain-markdown.ts`):
    /// drops fences, rules, table delimiters, blockquotes, headings, list/task markers, emphasis, links, inline HTML,
    /// and backslash escapes, while keeping code spans, autolinks, paths, dotted filenames, and single-tilde text.
    static func plainMarkdown(_ md: String) -> String {
        let normalized = md
            .replacingOccurrences(of: "\r\n", with: "\n")
            .replacingOccurrences(of: "\r", with: "\n")
        var lines: [String] = []
        for rawLine in normalized.split(separator: "\n", omittingEmptySubsequences: false) {
            var line = String(rawLine)
            if isFenceLine(line) || isRuleLine(line) || isTableDelimiterLine(line) { continue }
            line = stripBlockPrefix(line)
            if isTableRow(line) {
                line = flattenTableRow(line)
            }
            let plain = collapseWhitespace(plainLine(line))
            if !plain.isEmpty { lines.append(plain) }
        }
        return lines.joined(separator: " ")
    }

    private static func isFenceLine(_ line: String) -> Bool {
        let rest = line.drop(while: \.isWhitespace)
        guard let first = rest.first, first == "`" || first == "~" else { return false }
        return rest.prefix(while: { $0 == first }).count >= 3
    }

    private static func isRuleLine(_ line: String) -> Bool {
        var count = 0
        for ch in line {
            if ch.isWhitespace { continue }
            guard ch == "-" || ch == "*" || ch == "_" else { return false }
            count += 1
        }
        return count >= 3
    }

    private static func isTableDelimiterLine(_ line: String) -> Bool {
        guard line.contains("-"), line.contains("|") else { return false }
        var trimmed = Substring(line.trimmingCharacters(in: .whitespaces))
        if trimmed.hasPrefix("|") { trimmed = trimmed.dropFirst() }
        if trimmed.hasSuffix("|") { trimmed = trimmed.dropLast() }
        let cells = trimmed.split(separator: "|", omittingEmptySubsequences: false)
        guard !cells.isEmpty else { return false }
        for cell in cells {
            var c = Substring(cell.trimmingCharacters(in: .whitespaces))
            if c.hasPrefix(":") { c = c.dropFirst() }
            if c.hasSuffix(":") { c = c.dropLast() }
            guard !c.isEmpty, c.allSatisfy({ $0 == "-" }) else { return false }
        }
        return true
    }

    private static func stripBlockPrefix(_ line: String) -> String {
        var t = replaceTemplate(blockquoteRe, in: line, with: "")
        t = replaceTemplate(headingOpenRe, in: t, with: "")
        t = replaceTemplate(headingCloseRe, in: t, with: "")
        t = replaceTemplate(listMarkerRe, in: t, with: "")
        return t
    }

    private static func isTableRow(_ line: String) -> Bool {
        line.drop(while: \.isWhitespace).first == "|"
    }

    private static func flattenTableRow(_ line: String) -> String {
        var s = Substring(line.drop(while: \.isWhitespace))
        if s.hasPrefix("|") { s = s.dropFirst() }
        while s.last?.isWhitespace == true { s = s.dropLast() }
        if s.hasSuffix("|") { s = s.dropLast() }
        let cells = s.split(separator: "|", omittingEmptySubsequences: false).map { cell in
            cell.trimmingCharacters(in: .whitespaces)
        }
        return cells.joined(separator: " · ")
    }

    private static func plainLine(_ line: String) -> String {
        var held: [String] = []
        func hold(_ value: String) -> String {
            let idx = held.count
            held.append(value)
            return "\u{E000}\(idx)\u{E001}"
        }
        var t = extractCodeSpans(line, hold: hold)
        t = replaceMatches(autolinkRe, in: t) { match, ns in
            hold(ns.substring(with: match.range(at: 1)))
        }
        t = replaceMatches(literalTokenRe, in: t) { match, ns in
            hold(ns.substring(with: match.range))
        }
        t = replaceTemplate(inlineLinkRe, in: t, with: "$1")
        t = replaceTemplate(refLinkRe, in: t, with: "$1")
        t = replaceTemplate(boldStarRe, in: t, with: "$1")
        t = replaceTemplate(boldUnderRe, in: t, with: "$1$2")
        t = replaceTemplate(strikeRe, in: t, with: "$1$2")
        t = replaceTemplate(italicStarRe, in: t, with: "$1$2")
        t = replaceTemplate(italicUnderRe, in: t, with: "$1$2")
        t = replaceTemplate(unpairedStarTickRe, in: t, with: "")
        t = stripUnpairedUnderTilde(t)
        t = replaceTemplate(htmlTagRe, in: t, with: "")
        t = unescapeBackslashes(t)
        return restoreHeld(t, held: held)
    }

    private static func extractCodeSpans(_ line: String, hold: (String) -> String) -> String {
        guard line.contains("`") else { return line }
        var out = ""
        var i = line.startIndex
        while i < line.endIndex {
            if line[i] != "`" {
                out.append(line[i])
                i = line.index(after: i)
                continue
            }
            var openEnd = i
            while openEnd < line.endIndex, line[openEnd] == "`" {
                openEnd = line.index(after: openEnd)
            }
            let tickCount = line.distance(from: i, to: openEnd)
            var scan = openEnd
            var closeStart: String.Index?
            var closeEnd: String.Index?
            while scan < line.endIndex {
                if line[scan] == "`" {
                    var runEnd = scan
                    while runEnd < line.endIndex, line[runEnd] == "`" {
                        runEnd = line.index(after: runEnd)
                    }
                    if line.distance(from: scan, to: runEnd) == tickCount, scan > openEnd {
                        closeStart = scan
                        closeEnd = runEnd
                        break
                    }
                    scan = runEnd
                } else {
                    scan = line.index(after: scan)
                }
            }
            if let closeStart, let closeEnd {
                let inner = String(line[openEnd..<closeStart]).trimmingCharacters(in: .whitespaces)
                out.append(hold(inner))
                i = closeEnd
            } else if tickCount == 1, !line[openEnd...].contains("`") {
                let inner = String(line[openEnd...]).trimmingCharacters(in: .whitespaces)
                out.append(hold(inner))
                i = line.endIndex
            } else {
                out.append(contentsOf: line[i..<openEnd])
                i = openEnd
            }
        }
        return out
    }

    private static func stripUnpairedUnderTilde(_ text: String) -> String {
        replaceMatches(unpairedUnderTildeRe, in: text) { match, ns in
            let run = ns.substring(with: match.range)
            guard let range = Range(match.range, in: text),
                  range.lowerBound > text.startIndex,
                  range.upperBound < text.endIndex else {
                return ""
            }
            let before = text[text.index(before: range.lowerBound)]
            let after = text[range.upperBound]
            return isASCIIWord(before) && isASCIIWord(after) ? run : ""
        }
    }

    private static func unescapeBackslashes(_ text: String) -> String {
        guard text.contains("\\") else { return text }
        var out = ""
        var i = text.startIndex
        while i < text.endIndex {
            let ch = text[i]
            let next = text.index(after: i)
            if ch == "\\", next < text.endIndex, isASCIIPunctuation(text[next]) {
                out.append(text[next])
                i = text.index(after: next)
            } else {
                out.append(ch)
                i = next
            }
        }
        return out
    }

    private static func restoreHeld(_ text: String, held: [String]) -> String {
        guard !held.isEmpty else { return text }
        var out = ""
        var i = text.startIndex
        while i < text.endIndex {
            if text[i] == "\u{E000}" {
                let digitsStart = text.index(after: i)
                var scan = digitsStart
                while scan < text.endIndex, text[scan].isASCII, text[scan].isNumber {
                    scan = text.index(after: scan)
                }
                if scan > digitsStart, scan < text.endIndex, text[scan] == "\u{E001}",
                   let idx = Int(text[digitsStart..<scan]), held.indices.contains(idx) {
                    out.append(held[idx])
                    i = text.index(after: scan)
                    continue
                }
            }
            out.append(text[i])
            i = text.index(after: i)
        }
        return out
    }

    private static func collapseWhitespace(_ text: String) -> String {
        text.split(whereSeparator: \.isWhitespace).joined(separator: " ")
    }

    private static func isASCIIWord(_ ch: Character) -> Bool {
        guard let scalar = ch.unicodeScalars.first, ch.unicodeScalars.count == 1 else { return false }
        let v = scalar.value
        return (v >= 0x30 && v <= 0x39)
            || (v >= 0x41 && v <= 0x5A)
            || (v >= 0x61 && v <= 0x7A)
            || v == 0x5F
    }

    private static func isASCIIPunctuation(_ ch: Character) -> Bool {
        guard let scalar = ch.unicodeScalars.first, ch.unicodeScalars.count == 1 else { return false }
        let v = scalar.value
        return (v >= 0x21 && v <= 0x2F)
            || (v >= 0x3A && v <= 0x40)
            || (v >= 0x5B && v <= 0x60)
            || (v >= 0x7B && v <= 0x7E)
    }

    private static func replaceTemplate(_ regex: NSRegularExpression, in text: String, with template: String) -> String {
        let ns = text as NSString
        return regex.stringByReplacingMatches(in: text, range: NSRange(location: 0, length: ns.length), withTemplate: template)
    }

    private static func replaceMatches(
        _ regex: NSRegularExpression,
        in text: String,
        _ transform: (NSTextCheckingResult, NSString) -> String
    ) -> String {
        let ns = text as NSString
        let matches = regex.matches(in: text, range: NSRange(location: 0, length: ns.length))
        guard !matches.isEmpty else { return text }
        var out = ""
        var last = 0
        for match in matches {
            let range = match.range
            if range.location > last {
                out.append(ns.substring(with: NSRange(location: last, length: range.location - last)))
            }
            out.append(transform(match, ns))
            last = range.location + range.length
        }
        if last < ns.length {
            out.append(ns.substring(from: last))
        }
        return out
    }
}
