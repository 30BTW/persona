import BeautifulUI
import SwiftUI
import PersonaWire

/// Inbox row presentation: avatar, title/summary/state lines, draft well, waiting-agent row, and adaptive row styling.
/// Governed badge/button action builders live in `InboxView.swift` extensions on `InboxRow` and `InboxDraftCard`.
struct InboxRow: View {
    var item: InboxItem
    var showAccount = false
    /// Active folder filter when folders are shown (nil when folder UI is hidden).
    var activeFolder: String? = nil
    var sending = false
    /// Send / Edit on the AI twin's draft (the list only).
    var send: ((String) -> Void)?
    var edit: (() -> Void)?

    @StoredValue(.translationTarget) private var translateTarget
    @StoredValue(.translationEnabled) private var translating

    /// Settings › Translation: the hub's translation of foreign mail, done as it came in (subject and preview).
    private var translated: InboxItem.Translated? { translating && TranslationPrefs.mail ? item.translated(translateTarget) : nil }

    /// Where the text column starts inside the row (40 avatar + 12): the separator lines up with it.
    static let textColumn: CGFloat = 52

    var body: some View {
        let now = self.now
        HStack(alignment: .top, spacing: Theme.Space.m) {
            avatar
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.sm) {
                    Text(translated.map(\.subject).flatMap { $0.isEmpty ? nil : $0 } ?? item.title).font(item.isDone ? Theme.Font.body : Theme.Font.heading).foregroundStyle(item.isDone ? .secondary : .primary).lineLimit(1)
                    if translated != nil {
                        ThemedIcon(Theme.Icon.translate).font(Theme.Font.label).foregroundStyle(.tertiary)
                            .accessibilityLabel("Translated")
                    }
                    if let label = item.displaySourceLabel ?? item.kindLabel ?? (item.isAssistantRow ? item.accountName : nil) {
                        Chip(text: label, look: item.kind == "mention" || item.kind == "doc" && label == String(localized: "@Me") ? .tone(StatusPalette.needsYou) : .neutral)
                    }
                    if let threadChip = InboxTaskProgressPresentation.threadStateChip(for: item.connector?.parsedThreadState) {
                        Chip(text: threadChip.text, look: threadChip.look, compact: true)
                    }
                    Spacer(minLength: 4)
                    Text(WhenText.text(of: item.updatedAt)).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize()
                }
                HStack(alignment: .top, spacing: Theme.Space.sm) {
                    if let summary = item.lineSummary, !summary.isEmpty {
                        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
                                ThemedIcon(Theme.Icon.ai)
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(Theme.ai)
                                    .accessibilityHidden(true)
                                Text(summary)
                                    .font(Theme.Font.secondary)
                                    .foregroundStyle(item.isDone ? AnyShapeStyle(.secondary) : AnyShapeStyle(.primary.opacity(0.9)))
                                    .lineLimit(2)
                            }
                            if !item.repeatsSummary { Text(from).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1) }
                        }
                    } else {
                        Text(from).font(Theme.Font.secondary).lineHeight(.secondary).foregroundStyle(.secondary).lineLimit(2)
                    }
                    Spacer(minLength: 0)
                    if item.count > 1 && !item.isDone {
                        // @Me is the accent (it is about you); any other count is neutral.
                        countBadge
                    }
                }
                if item.doc != nil && !item.isDone {
                    InboxDocRowsPreview(item: item).padding(.top, Theme.Space.xxs)
                }
                if showAccount && !item.isLark {
                    Text(item.accountName.isEmpty ? item.source : item.accountName)
                        .font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                }
                if let activeFolder, let path = item.folder, !path.isEmpty, path != activeFolder {
                    Chip(text: InboxFolders.folderName(path), symbol: Theme.Icon.folder, look: .neutral, shrinks: true, compact: true)
                        .accessibilityLabel(String(localized: "Folder: \(path)"))
                        .accessibilityIdentifier("inbox.row.folder")
                }
                if let merged = item.mergedFrom?.count, merged > 0 {
                    // Rows merged into this one (#6480): plain grey small text
                    Text("Merged from \(merged + 1) rows").font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                        .accessibilityIdentifier("inbox.mergedFrom")
                }
                if let now, !item.isDone {
                    nowLine(now)
                } else if item.isDone, let now, item.now == "done_superseded" || item.now == "done_aged_out" {
                    nowLine(now)
                } else if let mark = InboxEventText.mark(item) {
                    // Inbox phase 1: the suggestion (it replaces the AI agent's draft card, which a hub mirrors it
                    // into), In Progress's state, the 'preparing a suggestion' line; its buttons are in the detail.
                    InboxEventMarkLine(mark: mark).padding(.top, Theme.Space.xxs)
                } else if !item.isDone && item.suggestion == nil && item.handling == nil {
                    // A mail's reply goes out through the hub's mail module: no Send while it is off (#15995).
                    if let draft = item.agentDraft, let send, MailModule.access.offersReply(to: item) {
                        InboxDraftCard(draft: draft, changes: (item.agent?.changes ?? []).map { DocChangeText.line($0, in: item.doc) },
                                       sending: sending, send: { send(draft) }, edit: edit)
                            .padding(.top, Theme.Space.sm)
                    } else if item.agentWorking {
                        HStack(spacing: Theme.Space.sm) {
                            InboxSpinner()
                            Text(item.agent?.state == "queued" ? String(localized: "AI twin is queued") : item.agent?.task.map { String(localized: "AI twin is working: \($0)") } ?? String(localized: "AI twin is working"))
                                .font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                        }
                        .padding(.top, Theme.Space.xxs)
                    }
                }
                if let linkedRow = InboxProjectionLogic.rowLinkedTaskStatusLine(
                    linkedTasks: item.linkedTasks ?? [],
                    isDone: item.isDone,
                    renderedNow: item.isDone ? nil : now,
                    renderedFollow: nil
                ) {
                    linkedTaskRowLine(linkedRow.task, statusLine: linkedRow.statusLine)
                }
            }
        }
        .padding(.vertical, Theme.Space.m)
        .contentShape(.rect)
    }

    /// The shared state key wins over the old mark.
    private var now: String? {
        InboxNow.text(for: item)
    }

    /// The same state line as the other clients: waiting has a still clock, only AI work spins, and anything that
    /// needs the owner carries the existing Needs you mark. FYI and folded states do not spin.
    private func nowLine(_ words: String) -> some View {
        let symbol = InboxNow.symbol(for: item)
        return HStack(spacing: Theme.Space.sm) {
            InboxNowSymbol(symbol: symbol)
            Text(words).font(Theme.Font.label)
                .foregroundStyle(symbol == .failed ? AnyShapeStyle(Theme.danger) : AnyShapeStyle(.secondary))
                .lineLimit(1)
        }
        .padding(.top, Theme.Space.xxs)
    }

    /// Lightweight single-line primary confirmed linked-task progress summary on open rows.
    private func linkedTaskRowLine(_ task: InboxLinkedTask, statusLine: String) -> some View {
        let tone = InboxTaskProgressPresentation.tone(for: task.progressState)
        return HStack(spacing: Theme.Space.sm) {
            if let tone {
                Circle()
                    .fill(tone.dot)
                    .scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
                    .accessibilityHidden(true)
            } else {
                ThemedIcon(Theme.Icon.todo)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .accessibilityHidden(true)
            }
            Text(statusLine)
                .font(Theme.Font.caption)
                .foregroundStyle(tone.map { AnyShapeStyle($0.text) } ?? AnyShapeStyle(.secondary))
                .lineLimit(1)
        }
        .padding(.top, Theme.Space.xxs)
        .accessibilityIdentifier("inbox.row.linkedTaskStatus")
    }

    /// Who wrote what (under the AI's summary once it has one).
    private var from: String {
        if item.isAssistantRow { return item.linePreview } // the tag says who: no "Assistant:" in front
        if let meta = InboxNow.meta(item, lang: interfaceTextLocale.identifier, translatedPreview: translated?.preview) { return meta }
        if let doc = item.doc { return doc.typeName + " · " + item.preview } // the preview names who: Li Lei mentioned you
        if item.moment != nil { return String(localized: "\(item.sender ?? ""): \(item.preview)", comment: "Who wrote it: what they wrote") } // who commented, on the post in the title
        if let c = item.connector { // example-org/example-repo#12 · bob: please take a look
            let who = [item.sender ?? "", item.preview].filter { !$0.isEmpty }.joined(separator: String(localized: ": ", comment: "Separator between a label and its value"))
            return [c.reference ?? "", who].filter { !$0.isEmpty }.joined(separator: " · ")
        }
        if let t = translated?.preview, !t.isEmpty, let sender = item.sender, !sender.isEmpty { return String(localized: "\(sender): \(t)", comment: "Who wrote it: what they wrote") }
        guard let sender = item.sender, !sender.isEmpty, item.lark?.isGroup != false || !item.isLark else { return item.preview }
        return String(localized: "\(sender): \(item.preview)", comment: "Who wrote it: what they wrote")
    }

    private var avatar: some View {
        Group {
            if item.isAssistantRow {
                // The assistant's own row wears the assistant's avatar, with no source badge.
                PersonaAvatar(size: Theme.Size.avatar).opacity(item.isDone ? 0.6 : 1)
            } else {
                sourceAvatar
            }
        }
    }

    private var sourceAvatar: some View {
        ZStack(alignment: .bottomTrailing) {
            Group {
            if let doc = item.doc {
                InboxDocIcon(doc: doc)
            } else if item.moment != nil {
                RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
                    .fill((LarkColor.text("orange") ?? Theme.accent).opacity(0.15))
                    .scaledFrame(width: Theme.Size.avatar, height: Theme.Size.avatar)
                    .overlay(ThemedIcon(Theme.Icon.moments).font(Theme.Font.bodyStrong).foregroundStyle(LarkColor.text("orange") ?? Theme.accent))
            } else if item.isLark {
                LarkAvatarImage(name: item.title, url: item.avatarURL ?? item.avatar, account: item.lark?.olAccount, size: Theme.Size.avatar)
                    .environment(\.larkManager, AppModel.shared.linkManager(item.manager))
            } else {
                // A connector's thread picture (the other person, a group's own) over the initial; the initial alone
                // without one, mail's included.
                ChatAvatar(url: item.connector?.avatarURL, name: item.sender ?? "")
            }
            }
            .opacity(item.isDone ? 0.6 : 1)
            // The source: Lark's (or a connector's: GitHub's, a template image, in black) own mark on white; mail, or a
            // connector without a mark, a neutral gray, not the accent.
            Group {
                if let brand = item.isLark ? Theme.Brand.lark : item.connector != nil ? ConnectorText.brand(item.source) : nil {
                    sourceBrandBadge(brand)
                } else {
                    ThemedIcon(item.connector != nil ? Theme.Icon.connectors : Theme.Icon.mailFilled)
                        .font(Theme.Font.labelHeavy).imageScale(.small).dynamicTypeSize(...DynamicTypeSize.large)
                        .foregroundStyle(.white)
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .background(Color(uiColor: .systemGray), in: .circle)
                }
            }
            .scaledFrame(width: Theme.Size.badge, height: Theme.Size.badge)
            .overlay(Circle().stroke(Theme.pageBackground, lineWidth: 1.5))
            .offset(x: 4, y: 4)
        }
        .scaledFrame(width: Theme.Size.avatar, height: Theme.Size.avatar)
    }
}

/// The AI twin's reply under an inbox row: one tap sends it as it is, Edit opens it in the draft sheet.
struct InboxDraftCard: View {
    var draft: String
    /// Status moves made with it (document items), one line each.
    var changes: [String] = []
    var sending: Bool
    var send: () -> Void
    var edit: (() -> Void)?

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Label("AI Twin's Draft Reply", systemImage: Theme.Icon.ai)
                .font(Theme.Font.labelStrong)
                .foregroundStyle(Theme.ai)
                .lineLimit(1)
            Text(draft)
                .font(Theme.Font.secondary)
                .foregroundStyle(.primary)
                .lineLimit(4)
                .frame(maxWidth: .infinity, alignment: .leading)
            ForEach(changes, id: \.self) { c in
                Label(c, systemImage: Theme.Icon.inProgress)
                    .font(Theme.Font.captionMedium).foregroundStyle(.secondary).lineLimit(1)
            }
            StyleAdaptiveView { beautifulActions } plain: { plainActions }
        }
        .padding(Theme.Space.m)
        .modifier(DraftSurface())
    }
}

/// The draft's card: the accent's tint with a hairline; in the BeautifulUI style the field gray (RecommendationCard).
struct DraftSurface: ViewModifier {
    func body(content: Content) -> some View {
        content.draftWellSurface()
    }
}

/// An agent waiting on the user, among the inbox rows: which agent, what it asks, then what it waits for (red, as
/// Needs You is everywhere) and on which machine. The label sits under the title so the title keeps the width.
struct InboxAgentRow: View {
    var interaction: Interaction
    var machine: Machine?
    var machineName: String

    var body: some View {
        let ix = interaction
        // What it asks, by card kind (the plan's title, the terminal dialog's question); older hubs that filled
        // neither keep the old summary / first-question fallback.
        let asks = ix.askLine(includeToolName: false) ?? ix.summary ?? ix.questions?.first?.question
        HStack(alignment: .top, spacing: Theme.Space.m) {
            // The rounded square of the Agents rows (SessionAvatar), with what kind of request it is.
            SessionAvatar(machine: machine, state: .needsYou, size: 40, symbol: ix.symbol, dot: false)
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.sm) {
                    Text(ix.sessionTitle?.isEmpty == false ? ix.sessionTitle! : (ix.cwd.map { URL(fileURLWithPath: $0).lastPathComponent } ?? "Agent"))
                        .font(Theme.Font.heading).lineLimit(1)
                    Spacer(minLength: 4)
                    Text(WhenText.text(of: ix.createdAt)).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize()
                }
                if let asks, !asks.isEmpty {
                    Text(asks).font(Theme.Font.secondary).foregroundStyle(.primary.opacity(0.9)).lineLimit(2) // see InboxRow
                    (Text(ix.title).fontWeight(.semibold).foregroundStyle(StatusPalette.needsYou.text)
                        + Text(" · " + machineName).foregroundStyle(.secondary))
                        .font(Theme.Font.caption).lineLimit(1)
                } else {
                    Text(ix.title).font(Theme.Font.secondaryStrong).foregroundStyle(StatusPalette.needsYou.text).lineLimit(1)
                    Text(machineName).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                }
            }
        }
        .padding(.vertical, Theme.Space.m)
        .contentShape(.rect)
    }
}

/// An inbox row on the list: in the BeautifulUI style a card of its own on the page (its surface), like the Agents
/// list's capsules, no list background or line; otherwise the plain row with its line from the text's column. The
/// swipe actions stay the list row's either way.
struct InboxRowLook: ViewModifier {
    func body(content: Content) -> some View {
        StyleAdaptiveView {
            content.floatingCardListRow(wrapsInCard: true, cardHorizontalPadding: Theme.Space.m)
        } plain: {
            content
                .listRowInsets(EdgeInsets(top: Theme.Space.flush, leading: Theme.Space.l, bottom: Theme.Space.flush, trailing: Theme.Space.m))
                .themedRow()
                .alignmentGuide(.listRowSeparatorLeading) { _ in InboxRow.textColumn }
        }
    }
}
