import Foundation
import PersonaWire

/// Display data for the supervision prompt envelope shared with the Web client in Phase 1.
nonisolated final class SupervisionActivity: Sendable {
    enum Status: Equatable, Sendable {
        case processing, handled, stopped
    }

    struct Task: Equatable, Sendable {
        var title: String
        var id: String?
        var url: URL?
        var signal: String
        var estimatedMinutes: Int?
        var machine: String?
        var session: String?
        var originID: String?
        var originTitle: String?
        var originURL: URL?
        var sections: [Section]

        var trigger: String {
            if let estimatedMinutes {
                return String(localized: "Estimated check-in reached (\(estimatedMinutes) min)")
            }
            return Self.signals[signal] ?? String(localized: "Task update [Supervision Activity]")
        }

        // The signal strings belong to the hub prompt envelope. Localize their display labels independently.
        private static let signals: [String: String] = [
            "all_stopped": String(localized: "All agents stopped [Supervision Trigger]"),
            "ask": String(localized: "Agent asked a question [Supervision Trigger]"),
            "check": String(localized: "Scheduled check [Supervision Trigger]"),
            "decision_reply": String(localized: "You replied to the Agent [Supervision Trigger]"),
            "estimate_due": String(localized: "Estimated check-in reached [Supervision Trigger]"),
            "failed": String(localized: "Agent couldn’t start [Supervision Trigger]"),
            "idle": String(localized: "Agent stopped before finishing [Supervision Trigger]"),
            "inbox": String(localized: "New message about this task [Supervision Trigger]"),
            "interrupted": String(localized: "Agent was interrupted [Supervision Trigger]"),
            "needs_you": String(localized: "Waiting for an answer [Supervision Trigger]"),
            "no_progress": String(localized: "No progress [Supervision Trigger]"),
            "orphaned": String(localized: "No Agent is working on this [Supervision Trigger]"),
            "overdue": String(localized: "Past the agreed time [Supervision Trigger]"),
            "park_decided": String(localized: "Decision received while on hold [Supervision Trigger]"),
            "parked_due": String(localized: "Time to check a task on hold [Supervision Trigger]"),
            "parked_summary": String(localized: "Tasks still on hold [Supervision Trigger]"),
            "pr_conflict": String(localized: "Pull request has a merge conflict [Supervision Trigger]"),
            "pr_event": String(localized: "Pull request updated [Supervision Trigger]"),
            "pr_merged": String(localized: "Pull request merged [Supervision Trigger]"),
            "report": String(localized: "Agent sent an update [Supervision Trigger]"),
            "review": String(localized: "Ready for review [Supervision Trigger]"),
            "review_nudge": String(localized: "Still waiting for review [Supervision Trigger]"),
            "stalled": String(localized: "No recent progress [Supervision Trigger]"),
            "started": String(localized: "Agent started after a retry [Supervision Trigger]"),
            "stuck": String(localized: "Agent needs help [Supervision Trigger]"),
            "timed_out": String(localized: "Agent stopped after a timeout [Supervision Trigger]"),
            "todo_ready": String(localized: "Ready to start [Supervision Trigger]"),
            "unjudged": String(localized: "Agent stopped, result unconfirmed [Supervision Trigger]"),
        ]
    }

    struct Section: Equatable, Sendable {
        enum Kind: Equatable, Sendable {
            case report, latest, question, evidence

            var title: LocalizedStringResource {
                switch self {
                case .report: "Agent report [Supervision Activity]"
                case .latest: "Last message from the Agent [Supervision Activity]"
                case .question: "Waiting for an answer [Supervision Activity]"
                case .evidence: "Evidence [Supervision Activity]"
                }
            }
        }

        var kind: Kind
        var text: String
    }

    let item: Item
    let status: Status
    let tasks: [Task]?
    let modelName: String?
    let title: String
    let sourceConversation: String?
    let rawText: String
    let contexts: [ContextRef]

    init(item: Item, status: Status, modelName: String?, sourceConversation: String?) {
        self.item = item
        self.status = status
        self.sourceConversation = sourceConversation
        self.modelName = modelName
        let injected = Injected.of(item)
        let raw = injected?.detail.flatMap { $0.isEmpty ? nil : $0 } ?? item.text ?? injected?.line ?? ""
        tasks = Self.parse(raw)
        let context = ContextRef.parse(raw)
        rawText = context.rest
        contexts = context.refs
        if let tasks, tasks.count > 1 {
            title = String(localized: "Check \(tasks.count) tasks")
        } else if let task = tasks?.first {
            title = task.signal == "review"
                ? String(localized: "Review “\(task.title)” [Supervision Activity]")
                : "\(task.title) · \(task.trigger)"
        } else {
            title = String(localized: "Check progress [Supervision Activity]")
        }
    }

    init(round input: SupervisionActivity, status: Status, modelName: String?, summary: String?) {
        item = input.item
        self.status = status
        tasks = input.tasks
        self.modelName = modelName ?? input.modelName
        title = summary ?? input.title
        sourceConversation = input.sourceConversation
        rawText = input.rawText
        contexts = input.contexts
    }

    private static let memo = TextMemo<[Task]?>(limit: 128)

    static func parse(_ raw: String) -> [Task]? {
        memo(raw) { parseFrame($0) }
    }

    // Older hubs persist the same Chinese frame. These literals are provenance/field markers from the wire.
    private static let header = try! NSRegularExpression(pattern: #"^📋 督办：你派出去的任务有 (\d+) 个要你处理$"#) // i18n-ignore
    private static let intro = "（这是 Persona 的督办消息，不是用户发的。" // i18n-ignore
    private static let marker = try! NSRegularExpression(pattern: #"^<persona-supervision level="(?:info|triage|user)"\s*/>$"#)
    private static let entry = try! NSRegularExpression(pattern: #"^(?<index>\d+)\. (?:任务)?「(?<title>.+?)」（(?:(?<id>[\w:-]+)，)?signal=(?<signal>[a-z][a-z0-9_]*)(?:\+report)?(?:，链接 (?<url>[^\s，]+?))?(?:，来源对话：(?:「(?<originTitle>.*?)」（(?<namedOrigin>[\w.:-]+)）|(?<origin>[\w.:-]+))(?:，链接 (?<originURL>[^\s，]+?))?)?）：(?<reason>.*)$"#) // i18n-ignore
    private static let agent = try! NSRegularExpression(pattern: #"(?:；在 (?<machine>[^；\n]+?))?(?: session_id=(?<session>[\w.:-]+))?(?:；已返工 \d+ 轮)?$"#) // i18n-ignore
    private static let estimate = try! NSRegularExpression(pattern: #"预估 (\d+) 分钟|\bexpected (\d+) minutes?\b|見積もりは (\d+) 分"#) // i18n-ignore
    private static let promptMarkers = try! NSRegularExpression(pattern: #"(?m)^<persona-supervision(?:-round)?(?: [^>\n]+)?\s*/>$"#)
    private static let prURL = try! NSRegularExpression(pattern: #"https?://[^\s、，（）()<>]+/pull/\d+\b"#, options: .caseInsensitive) // i18n-ignore

    /// Hidden context lines also delimit the visible fields so their payload doesn't leak into a report.
    private static let sections: [(NSRegularExpression, Section.Kind?, Int)] = [
        (try! NSRegularExpression(pattern: #"^最初的要求（[^）]* 用户原话）："#), nil, 3), // i18n-ignore
        (try! NSRegularExpression(pattern: #"^它说："#), .report, 3), // i18n-ignore
        (try! NSRegularExpression(pattern: #"^Agent 最后说的："#), .latest, 3), // i18n-ignore
        (try! NSRegularExpression(pattern: #"^它在问："#), .question, 3), // i18n-ignore
        (try! NSRegularExpression(pattern: #"^- 卡片 interaction_id=[^\s（]+（.*）："#), .question, 5), // i18n-ignore
        (try! NSRegularExpression(pattern: #"^它给的证据："#), .evidence, 3), // i18n-ignore
        (try! NSRegularExpression(pattern: #"^它交回的文件（.*）："#), nil, 3), // i18n-ignore
        (try! NSRegularExpression(pattern: #"^它自己填的收尾记录（.*?）："#), .report, 3), // i18n-ignore
        (try! NSRegularExpression(pattern: #"^(?:验收标准用 todo_get|验收标准：|所属需求：|已满足前置：|待办备注|这件事的由来|范围调整时已去掉的标准|上次结论|收件箱事件|后台督办对话推荐|leader 推荐|当时发给用户的决定|这个任务已经定下的事|启动标签最后几行|还能重试|独立评审|只读漂移检查参考)"#), nil, 3), // i18n-ignore
    ]

    private static func parseFrame(_ raw: String) -> [Task]? {
        guard MessageSource.permitsSupervisionFrame(raw) else { return nil }
        let lines = HubNaming.stripLeadingContextBlocks(raw).trimmingCharacters(in: .whitespacesAndNewlines)
            .replacingOccurrences(of: "\r\n", with: "\n").components(separatedBy: "\n")
        guard lines.count > 2, lines[1].hasPrefix(intro), let head = match(header, lines[0]),
              let number = capture(head.range(at: 1), in: lines[0]), let count = Int(number), count > 0 else { return nil }
        let entries = lines.indices.dropFirst(2).compactMap { index in match(entry, lines[index]).map { (index, $0) } }
        guard entries.count == count, let first = entries.first?.0,
              lines[2..<first].contains(where: { match(marker, $0) != nil }) else { return nil }

        var tasks: [Task] = []
        for (offset, entry) in entries.enumerated() {
            let (index, fields) = entry
            func value(_ name: String) -> String? { capture(fields.range(withName: name), in: lines[index]) }
            guard value("index").flatMap(Int.init) == offset + 1, let title = value("title"), let signal = value("signal") else { return nil }
            let end = offset + 1 < count ? entries[offset + 1].0 : lines.count
            let body = lines[(index + 1)..<end]
            let marks = body.indices.compactMap { sectionStart(body[$0], index: $0) }
            let reasonLines = [value("reason") ?? ""] + body.prefix(upTo: marks.first?.index ?? body.endIndex)
            let summary = reasonLines.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
            let location = match(agent, summary)
            let minutes = (signal == "estimate_due" ? match(estimate, summary) : nil).flatMap { match in
                (1...3).lazy.compactMap { capture(match.range(at: $0), in: summary).flatMap(Int.init) }.first
            }
            var details = readSections(body, marks: marks)
            if signal == "pr_merged" {
                let urls = prURL.matches(in: summary, range: NSRange(summary.startIndex..., in: summary))
                    .compactMap { webURL(capture($0.range, in: summary)) }
                var seen: Set<URL> = []
                let links = urls.filter { seen.insert($0).inserted }.map { "- " + $0.absoluteString }
                if !links.isEmpty { details.append(Section(kind: .evidence, text: links.joined(separator: "\n"))) }
            }
            tasks.append(Task(title: title, id: value("id"), url: webURL(value("url")), signal: signal, estimatedMinutes: minutes,
                              machine: location.flatMap { capture($0.range(withName: "machine"), in: summary) },
                              session: location.flatMap { capture($0.range(withName: "session"), in: summary) },
                              originID: value("namedOrigin") ?? value("origin"), originTitle: value("originTitle"),
                              originURL: webURL(value("originURL")), sections: details))
        }
        return tasks
    }

    private struct SectionStart {
        var index: Int
        var kind: Section.Kind?
        var indent: Int
        var firstLine: String
    }

    private static func sectionStart(_ line: String, index: Int) -> SectionStart? {
        guard line.hasPrefix("   ") else { return nil }
        let content = String(line.dropFirst(3))
        for (pattern, kind, indent) in sections {
            if let result = match(pattern, content), let prefix = Range(result.range, in: content) {
                return SectionStart(index: index, kind: kind, indent: indent, firstLine: String(content[prefix.upperBound...]))
            }
        }
        return nil
    }

    private static func readSections(_ body: ArraySlice<String>, marks: [SectionStart]) -> [Section] {
        marks.enumerated().compactMap { offset, mark in
            guard let kind = mark.kind else { return nil }
            let end = offset + 1 < marks.count ? marks[offset + 1].index : body.endIndex
            let pad = String(repeating: " ", count: mark.indent)
            let rest = body[(mark.index + 1)..<end].map { $0.hasPrefix(pad) ? String($0.dropFirst(mark.indent)) : $0 }
            let raw = HubNaming.stripContextBlocks(([mark.firstLine] + rest).joined(separator: "\n"))
            let text = promptMarkers.stringByReplacingMatches(in: raw, range: NSRange(raw.startIndex..., in: raw), withTemplate: "")
                .trimmingCharacters(in: .whitespacesAndNewlines)
            return text.isEmpty ? nil : Section(kind: kind, text: text)
        }
    }

    private static func match(_ regex: NSRegularExpression, _ text: String) -> NSTextCheckingResult? {
        regex.firstMatch(in: text, range: NSRange(text.startIndex..., in: text))
    }

    private static func capture(_ range: NSRange, in text: String) -> String? {
        Range(range, in: text).map { String(text[$0]) }
    }

    private static func webURL(_ text: String?) -> URL? {
        guard let text, let url = URL(string: text), url.host?.isEmpty == false,
              url.scheme == "https" || url.scheme == "http" else { return nil }
        return url
    }
}
