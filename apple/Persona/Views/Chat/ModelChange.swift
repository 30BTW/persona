import SwiftUI

/// Where the visible replies' models change (#5055), projected after folded rounds are resolved and before work opens.
/// Only loaded lines participate: prepending an older page rebuilds the first newer exchange with its new predecessor.
/// An upstream refusal's fallback notice in an exchange whose divider names the same switch puts its reason on that
/// divider and leaves the chat, so the switch is said once (#24333, the web's `markModelChanges`); one with no such
/// divider is the switch's mark itself (`RefusalNotice` draws it), so the next reply on its model gets none.
struct ModelChanges {
    private struct Reply {
        let id: String
        let name: String
        let canonical: String

        static func normalized(_ raw: String?) -> String? {
            guard let raw else { return nil }
            let id = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            return id.isEmpty || id == "<synthetic>" ? nil : id
        }

        static func known(_ raw: String?) -> Bool { normalized(raw) != nil }

        init?(_ raw: String?) {
            guard let id = Self.normalized(raw) else { return nil }
            self.id = id
            name = replyModelName(id)
            canonical = bareModel(id).lowercased()
        }

        func equals(_ other: Self) -> Bool { canonical == other.canonical || name == other.name }
    }

    private struct Mark {
        let index: Int
        let before: Bool
        let id: String
        let from: Reply
        let to: Reply
        /// The refusal's reason when an upstream refusal's fallback names this switch.
        var reason: String?
    }

    static func mark(_ lines: [ChatLine]) -> [ChatLine] {
        var previous: Reply?
        var marks: [Mark] = []
        /// Refusal notices whose reason went onto their exchange's divider: left out of the chat.
        var onDivider: Set<Int> = []
        var start = 0
        var boundary: Int?
        var before = false

        /// The exchange's divider, when its reply's model differs from the previous visible reply's: its index in `marks`.
        func markChange(to current: Reply) -> Int? {
            guard let from = previous, !from.equals(current), let boundary else { return nil }
            #if canImport(PersonaAgentSwitch)
            if case .row(.user(let item)) = lines[boundary].content, EngineHandoffExtract.handoff(in: item.text) != nil {
                return nil
            }
            #endif
            marks.append(Mark(index: boundary, before: before, id: "mc-" + lines[boundary].id, from: from, to: current))
            return marks.count - 1
        }

        func finish(_ end: Int) {
            defer { start = end }
            guard end > start else { return }
            var latest: Item?
            var latestLine = -1
            var refusals: [(index: Int, refusal: ModelRefusal, to: Reply)] = []
            for index in start..<end {
                let line = lines[index]
                // Open or closed, quiet rounds and recaps are not visible replies. Everything in a work line,
                // including a fallback's later tool call, counts beside the final answer.
                if line.inFoldedRound { continue }
                switch line.content {
                case .supervision, .recaps, .row(.recap): continue
                case .row(.notice(let item)):
                    if let r = item.modelRefusal, r.isFallback, let to = Reply(r.fallbackModel) {
                        refusals.append((index, r, to))
                    }
                    continue
                default: break
                }
                for item in ChatLines.lineItems(line) where item.role == "assistant" && Reply.known(item.model) {
                    if let current = latest {
                        if (item.seq, item.part) >= (current.seq, current.part) { latest = item; latestLine = index }
                    } else {
                        latest = item
                        latestLine = index
                    }
                }
            }
            var marked: Int?
            if let latest, let current = Reply(latest.model) {
                marked = markChange(to: current)
                previous = current
            }
            for refused in refusals {
                if let m = marked, marks[m].reason == nil, marks[m].to.equals(refused.to) {
                    marks[m].reason = ModelFallbackText.reason(refused.refusal)
                    onDivider.insert(refused.index)
                } else if refused.index > latestLine {
                    // The notice draws the switch itself: the next reply on its model is no change.
                    previous = refused.to
                }
            }
        }

        for index in lines.indices {
            let line = lines[index]
            if line.inFoldedRound { continue }
            var opening = false
            if case .row(.user) = line.content { opening = true }
            if opening || line.startsExchange {
                finish(index)
                boundary = index
                if opening {
                    before = false
                } else {
                    switch line.content {
                    case .userImages, .row(.notice): before = false // photos / a visible wake, then the divider
                    default: before = true // a wake with no visible notice: before its first work or reply
                    }
                }
            }
        }
        finish(lines.count)
        guard !marks.isEmpty else { return lines }

        var out: [ChatLine] = []
        out.reserveCapacity(lines.count + marks.count)
        var next = marks.makeIterator()
        var mark = next.next()
        for (index, line) in lines.enumerated() {
            if let change = mark, change.before, change.index == index {
                out.append(.modelChange(id: change.id, from: change.from.id, to: change.to.id, reason: change.reason))
                mark = next.next()
            }
            if !onDivider.contains(index) { out.append(line) }
            if let change = mark, !change.before, change.index == index {
                out.append(.modelChange(id: change.id, from: change.from.id, to: change.to.id, reason: change.reason))
                mark = next.next()
            }
        }
        return out
    }
}

/// The web's model-change row in iOS tokens: two hairlines and a non-interactive, page-colored capsule. `reason`: the
/// switch was an upstream refusal's fallback, its reason after the models in the caution color ("Opus 5.5 → Opus 5 ·
/// ⚠ Refused", #24333). `names.from` empty: a refusal record that does not say which model it refused.
struct ModelChangeDivider: View {
    let names: (from: String, to: String)
    let rawFrom: String
    let rawTo: String
    var reason: String? = nil
    var identifier = "chat.modelChange"

    private var models: String { names.from.isEmpty ? names.to : names.from + " → " + names.to }

    /// One of the hairlines either side; the quiet refused line (`RefusalNotice`) draws the same.
    static var rule: some View {
        let beautiful = AppStyle.current.usesBeautifulUI
        return Rectangle().fill(beautiful ? Theme.cardStroke : Color(uiColor: .separator))
            .frame(height: beautiful ? Theme.Size.line : Theme.Size.hairline)
            .frame(minWidth: Theme.Space.l, maxWidth: .infinity)
    }

    @ViewBuilder private func chip(wrapped: Bool) -> some View {
        HStack(spacing: Theme.Space.sm) {
            ThemedIcon(Theme.Icon.switchAgents)
                .scaledFrame(width: Theme.Size.iconXS, height: Theme.Size.iconXS)
            if wrapped {
                Text(verbatim: models)
                    .multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
            } else {
                Text(verbatim: models).lineLimit(1).fixedSize()
            }
            if let reason {
                Text(verbatim: "·").fixedSize()
                ThemedIcon(Theme.Icon.error)
                    .scaledFrame(width: Theme.Size.iconXS, height: Theme.Size.iconXS)
                    .foregroundStyle(Theme.caution)
                Group {
                    if wrapped {
                        Text(reason).multilineTextAlignment(.center).fixedSize(horizontal: false, vertical: true)
                    } else {
                        Text(reason).lineLimit(1).fixedSize()
                    }
                }
                .foregroundStyle(Theme.cautionText)
            }
        }
        .font(Theme.Font.label)
        .foregroundStyle(.secondary)
        .padding(.horizontal, Theme.Space.m)
        .padding(.vertical, Theme.Space.xs)
        .background(Theme.pageBackground.opacity(Theme.Fade.dividerBackground), in: .capsule)
        .overlay(Capsule().strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline))
    }

    var body: some View {
        ViewThatFits(in: .horizontal) {
            MeasuredOnce {
                HStack(spacing: Theme.Space.m) {
                    Self.rule
                    chip(wrapped: false)
                    Self.rule
                }
            }
            MeasuredOnce { chip(wrapped: true) }
        }
        .padding(.vertical, Theme.Space.s)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(spoken)
        .accessibilityIdentifier(identifier)
        .help(rawFrom.isEmpty ? rawTo : rawFrom + " → " + rawTo)
    }

    private var spoken: String {
        let said = names.from.isEmpty ? names.to : String(localized: "Model changed from \(names.from) to \(names.to)")
        return reason.map { said + " · " + $0 } ?? said
    }
}
