import PersonaKit
import SwiftUI

/// A queued message moved one place (#6088): the `keep` of `/queue` that re-queues them in the new order.
nonisolated enum QueueOrder {
    /// The original indexes in their new order with the one at `index` moved `step` places (-1 up, 1 down); nil when
    /// that is past either end.
    static func moved(count: Int, index: Int, by step: Int) -> [Int]? {
        let to = index + step
        guard step != 0, (0..<count).contains(index), (0..<count).contains(to) else { return nil }
        var order = Array(0..<count)
        order.remove(at: index)
        order.insert(index, at: to)
        return order
    }
}

/// Shared Send Now VoiceOver hint text for both `QueueStrip` and `ComposerQueuedTop`.
nonisolated enum QueueStripHint {
    static func sendNow(persona: String?) -> Text {
        if let persona {
            return Text("\(persona) gets them right away instead of at its next step. What it is doing now stops, or goes on in the background when it can, and it starts again with your messages. [Queue Strip]")
        }
        return Text("Sends the queued messages to the agent now. A command it is running keeps running in the background; a reply it is writing starts again with your message. [Queue Strip]")
    }
}

/// Input typed while Claude works and not yet taken, shown above the composer instead of in the chat.
/// Folded to its one-line summary by default; opened, it shows about three rows and scrolls past them.
/// Editing pulls it back (like ↑ in the terminal); the other queued messages are re-queued in order.
/// A Claude in a terminal (`Session.steersQueue`, #6088) also takes them now (Send Now, at one tap since #7169; its
/// VoiceOver hint says what happens to what it is doing), and each moves up or down.
struct QueueStrip: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    var queued: [String]
    /// The user's own messages come first; relayed ones are only shown and copied.
    var own: Int
    /// Messages sent from this phone while the agent worked that Claude has not reported queued yet (#1461): drawn
    /// after the queued ones as sending, waiting for the network or failed, with the actions each state has.
    var sending: [PendingMessage] = []
    private var total: Int { queued.count + sending.count }
    /// Local photo counts derived by `ChatStore` for the own rows; Agent attachment marks come from `QueuedDraft`.
    var photoMarks: [Int] = []
    var steers = false
    /// A Persona chat names the persona; an Agent chat names its agent (`agentName`).
    var persona: String? = nil
    /// The Agent chat's agent as its row names it (`Session.agentLabel`): Claude, Codex, a Paseo provider such as Grok
    /// (#8144).
    var agentName = "Claude"
    private var agent: String { persona ?? agentName }
    private let relays: [QueuedRelay?]
    @State private var busy = false
    @State private var expanded = false
    /// Messages from other conversations collapse into one line until the owner opens them (#6394).
    @State private var relayedExpanded = false
    /// One row's height with its spacing, as drawn (it follows the text size and the rows' line counts).
    @State private var rowHeight: CGFloat = 0
    @Environment(\.dynamicTypeSize) private var typeSize
    private static let visibleRows: CGFloat = 3

    init(key: SessionKey, queued: [String], own: Int, sending: [PendingMessage] = [], photoMarks: [Int] = [],
         steers: Bool = false, persona: String? = nil, agentName: String = "Claude") {
        self.key = key
        self.queued = queued
        self.own = own
        self.sending = sending
        self.photoMarks = photoMarks
        self.steers = steers
        self.persona = persona
        self.agentName = agentName
        relays = queued.dropFirst(own).map { QueuedRelay($0) }
    }

    var body: some View {
        DisclosureSection(isExpanded: $expanded) {
            ScrollView {
                QueueRowsView(
                    key: key,
                    queued: queued,
                    own: own,
                    relays: relays,
                    sending: sending,
                    photoMarks: photoMarks,
                    steers: steers,
                    relayedCount: relayedCount,
                    drawnCount: drawnCount,
                    relayedExpanded: $relayedExpanded,
                    rowHeight: $rowHeight,
                    busy: $busy
                )
            }
            .scrollBounceBehavior(.basedOnSize)
            // Its rows' own height until one is measured, not what it is offered: the footer is laid out first (#3703).
            .fixedSize(horizontal: false, vertical: rowHeight == 0)
            .frame(height: rowHeight > 0 ? rowHeight * min(CGFloat(drawnCount), Self.visibleRows) : nil)
            .padding(.top, Theme.Space.sm)
        } label: {
            Group {
                if typeSize >= Theme.interfaceLargestTypeSize {
                    // At the interface's largest size, where the accessibility sizes land too, Send Now (which keeps its
                    // width) left the title a few characters and took the tap that opens the strip (#4846, #7730):
                    // unless both fit on one line, the title wraps and Send Now has the line under it. Smaller sizes
                    // keep the one line, the title cut short where it must be.
                    ViewThatFits(in: .horizontal) {
                        oneLine
                        VStack(alignment: .leading, spacing: Theme.Space.sm) {
                            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.sm) {
                                tray
                                title.multilineTextAlignment(.leading) // the label centers wrapped lines
                            }
                            sendNowButton
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                    }
                } else {
                    oneLine
                }
            }
            .font(Theme.Font.labelStrong)
            .foregroundStyle(.secondary)
            .contentShape(.rect)
        }
        .tint(.secondary)
        .padding(Theme.Space.m)
        .surface(in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
        .transition(.move(edge: .bottom).combined(with: .opacity))
        .accessibilityIdentifier("queue-strip")
    }

    private var tray: some View { ThemedIcon("tray.and.arrow.down").accessibilityHidden(true) }
    private var title: Text {
        if relays.contains(where: { $0?.noWake == true }) { return Text("\(total) queued [Queue Strip]") }
        return Text("\(total) queued · \(agent) will handle them in order [Queue Strip]")
    }

    /// The tray, the title on one line and Send Now at the end.
    private var oneLine: some View {
        HStack(spacing: Theme.Space.sm) {
            tray
            title.lineLimit(1)
            Spacer(minLength: 0)
            sendNowButton
        }
    }

    /// Send Now when a Claude in a terminal has the user's own messages queued, or the spinner while the queue is being
    /// handed over. It sends at one tap, as on the web (#7169, #7154): nothing is lost, the messages only go now rather
    /// than at the next step, and Delete and Stop act at one tap too (`docs/design/DESIGN_SYSTEM.md` 4.4).
    @ViewBuilder private var sendNowButton: some View {
        if busy {
            ProgressView().controlSize(.mini)
        } else if steers, own > 0 {
            Button(action: sendNow) {
                Label("Send Now [Queue Strip]", systemImage: Theme.Icon.sendNow).lineLimit(1).fixedSize()
            }
            .buttonStyle(.plain)
            .foregroundStyle(Theme.accent)
            .accessibilityHint(QueueStripHint.sendNow(persona: persona))
            .accessibilityIdentifier("queue-send-now")
        }
    }

    /// Messages other conversations sent in, behind the owner's own in the queue (#4342).
    private var relayedCount: Int { max(queued.count - own, 0) }
    /// How many rows the opened strip actually draws, for measuring one row's height (a folded relayed block is one line).
    private var drawnCount: Int {
        own + sending.count + (relayedCount > 0 ? (relayedExpanded ? relayedCount : 1) : 0)
    }

    private func sendNow() {
        busy = true
        Task {
            await model.sendQueuedNow(key)
            busy = false
        }
    }
}

/// Shared expanded list of own, relayed, and locally pending queued rows used by both `QueueStrip` and `ComposerQueuedTop`.
struct QueueRowsView: View {
    @Environment(AppModel.self) private var model
    let key: SessionKey
    var queued: [String]
    var own: Int
    var relays: [QueuedRelay?]
    var sending: [PendingMessage]
    var photoMarks: [Int]
    var steers: Bool
    var relayedCount: Int
    var drawnCount: Int
    @Binding var relayedExpanded: Bool
    @Binding var rowHeight: CGFloat
    @Binding var busy: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.sm) {
            ForEach(0..<own, id: \.self) { i in
                ownRow(i)
            }
            if relayedCount > 0 {
                Button {
                    withAnimation(Theme.Motion.state) { relayedExpanded.toggle() }
                } label: {
                    HStack(spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.sendNow).font(Theme.Font.label).foregroundStyle(.secondary)
                        Text("\(relayedCount) messages from other conversations are waiting [Queue Strip]")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                        Spacer(minLength: 0)
                        ThemedIcon(Theme.Icon.expand)
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.secondary)
                            .rotationEffect(.degrees(relayedExpanded ? 180 : 0))
                    }
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.vertical, Theme.Space.s)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("queue-relayed-summary")
                .accessibilityLabel(Text("\(relayedCount) messages from other conversations are waiting [Queue Strip]"))
                if relayedExpanded {
                    ForEach(own..<queued.count, id: \.self) { i in
                        relayedRow(i)
                    }
                }
            }
            ForEach(Array(sending.enumerated()), id: \.element.id) { j, msg in
                sendingRow(msg, number: queued.count + j + 1)
            }
        }
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { h in
            if drawnCount > 0 { rowHeight = h / CGFloat(drawnCount) }
        }
    }

    /// One of the owner's own queued messages: edit, reorder, copy or delete.
    private func ownRow(_ i: Int) -> some View {
        let q = queued[i]
        let photos = photoMarks.indices.contains(i) ? photoMarks[i] : 0
        let draft = QueuedDraft(q, photoCount: photos)
        return Menu {
            Button { act(i, delete: false) } label: { Label("Take Back to Edit", systemImage: Theme.Icon.edit) }
            if steers, own > 1 {
                Button { move(i, by: -1) } label: { Label("Move Up [Queue Strip]", systemImage: Theme.Icon.queueUp) }
                    .disabled(i == 0)
                    .accessibilityIdentifier("queue-move-up")
                Button { move(i, by: 1) } label: { Label("Move Down [Queue Strip]", systemImage: Theme.Icon.queueDown) }
                    .disabled(i == own - 1)
                    .accessibilityIdentifier("queue-move-down")
            }
            Button { UIPasteboard.general.string = draft.text.isEmpty ? q : draft.text } label: { Label("Copy [Readiness Views d37380]", systemImage: Theme.Icon.copy) }
            Button(role: .destructive) { act(i, delete: true) } label: { Label("Delete", systemImage: Theme.Icon.delete) }
        } label: {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                Text("\(i + 1)")
                    .font(Theme.Font.labelHeavy.monospacedDigit())
                    .foregroundStyle(Theme.accent)
                    .scaledFrame(width: Theme.Size.badge, height: Theme.Size.badge)
                    .background(Theme.accent.opacity(0.14), in: .circle)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    QueuedWords(draft: draft)
                    if photos > 0 {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.photo)
                            Text("\(photos) images")
                        }
                        .font(Theme.Font.caption).foregroundStyle(.secondary)
                    }
                }
                Spacer(minLength: 0)
                ThemedIcon(Theme.Icon.more).font(Theme.Font.label).foregroundStyle(.secondary).padding(.top, Theme.Space.xs)
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        }
        .disabled(busy)
        .accessibilityLabel(Text("Item \(i + 1): \(QueuedWords.spoken(draft))"))
        .accessibilityIdentifier("queue-item")
        .accessibilityHint(Text("Edit, copy or delete"))
        .accessibilityValue(photos > 0 ? Text("\(photos) images") : Text(""))
    }

    /// One message relayed from another conversation: shown only, the only action is copy (#4342).
    private func relayedRow(_ i: Int) -> some View {
        let q = queued[i]
        let relay = relays[i - own]
        let draft = QueuedDraft(relay?.text ?? q)
        let source = relay.map { String(localized: "From \($0.source)") }
        let body = QueuedWords.spoken(draft)
        let words = [source, body].compactMap { $0 }.joined(separator: " · ")
        let noWake = relay?.noWake == true
        return Menu {
            Button {
                let copy = QueuedDraft(q).text
                UIPasteboard.general.string = copy.isEmpty ? q : copy
            } label: { Label("Copy [Readiness Views d37380]", systemImage: Theme.Icon.copy) }
        } label: {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                Text("\(i + 1)")
                    .font(Theme.Font.labelHeavy.monospacedDigit())
                    .foregroundStyle(Theme.accent)
                    .scaledFrame(width: Theme.Size.badge, height: Theme.Size.badge)
                    .background(Theme.accent.opacity(0.14), in: .circle)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    if let source { Text(source).font(Theme.Font.labelStrong).lineLimit(1) }
                    QueuedWords(draft: draft)
                    (noWake ? Text("Arrives with the next message [Queue Strip]") : Text("Arrives when this turn ends [Queue Strip]"))
                        .font(Theme.Font.caption).foregroundStyle(.secondary)
                }
                Spacer(minLength: 0)
                ThemedIcon(Theme.Icon.more).font(Theme.Font.label).foregroundStyle(.secondary).padding(.top, Theme.Space.xs)
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        }
        .disabled(busy)
        .accessibilityLabel(noWake
            ? Text("Item \(i + 1): \(words), arrives with the next message [Queue Strip]")
            : Text("Item \(i + 1): \(words), arrives when this turn ends [Queue Strip]"))
        .accessibilityIdentifier("queue-item")
        .accessibilityHint(Text("Copy [Readiness Views d37380]"))
    }

    /// A message of this phone's not yet reported queued (#1461): its words, and what became of the send.
    private func sendingRow(_ msg: PendingMessage, number: Int) -> some View {
        let draft = QueuedDraft(msg.text, photoCount: msg.images.count)
        return Menu {
            switch msg.state {
            case .failed:
                Button { model.retry(key, msg) } label: { Label("Resend", systemImage: Theme.Icon.retry) }
            case .waiting:
                Button { model.retry(key, msg) } label: { Label("Retry Now [Message Views f40f4f]", systemImage: Theme.Icon.retry) }
            case .sending, .sent:
                EmptyView()
            }
            Button { UIPasteboard.general.string = draft.text.isEmpty ? msg.text : draft.text } label: { Label("Copy [Readiness Views d37380]", systemImage: Theme.Icon.copy) }
            if msg.onlyHere {
                if msg.state == .waiting {
                    Button(role: .destructive) { model.discard(key, msg) } label: { Label("Don't Send", systemImage: Theme.Icon.delete) }
                } else {
                    Button(role: .destructive) { model.discard(key, msg) } label: { Label("Delete", systemImage: Theme.Icon.delete) }
                }
            }
        } label: {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                Text("\(number)")
                    .font(Theme.Font.labelHeavy.monospacedDigit())
                    .foregroundStyle(Theme.accent)
                    .scaledFrame(width: Theme.Size.badge, height: Theme.Size.badge)
                    .background(Theme.accent.opacity(0.14), in: .circle)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    QueuedWords(draft: draft)
                    if !msg.images.isEmpty {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.photo)
                            Text("\(msg.images.count) images")
                        }
                        .font(Theme.Font.caption).foregroundStyle(.secondary)
                    }
                    switch msg.state {
                    case .sending:
                        Text("Sending… [Queue Strip]").font(Theme.Font.caption).foregroundStyle(.secondary)
                    case .waiting:
                        Text("Sends when connected").font(Theme.Font.caption).foregroundStyle(.secondary)
                    case .failed:
                        Text("Not sent. Tap to resend [Queue Strip]").font(Theme.Font.caption).foregroundStyle(Theme.danger)
                    case .sent:
                        EmptyView()
                    }
                }
                Spacer(minLength: 0)
                ThemedIcon(msg.state == .failed ? Theme.Icon.errorFilled : Theme.Icon.more).font(Theme.Font.label)
                    .foregroundStyle(msg.state == .failed ? Theme.danger : .secondary).padding(.top, Theme.Space.xs)
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            .opacity(msg.state == .failed || msg.state == .waiting ? 0.8 : 1)
        }
        .accessibilityLabel(Text("Item \(number): \(QueuedWords.spoken(draft))"))
        .accessibilityIdentifier("queue-sending-item")
    }

    private func act(_ i: Int, delete: Bool) {
        busy = true
        Task {
            await model.editQueued(key, index: i, delete: delete)
            busy = false
        }
    }

    private func move(_ i: Int, by step: Int) {
        busy = true
        Task {
            await model.moveQueued(key, index: i, by: step)
            busy = false
        }
    }
}

/// A queued message in its row (#3022): a mark for the photos, videos and quotes it carries, then its words; never the
/// text Claude's queue keeps of them (`[Image #n]`, the photos' tag and paths).
struct QueuedWords: View {
    var draft: QueuedDraft

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            if !draft.imagePaths.isEmpty { mark(Theme.Icon.photo, draft.imagePaths.count) }
            if !draft.files.isEmpty { mark(Theme.Icon.video, draft.files.count) }
            if !draft.contexts.isEmpty { mark(Theme.Icon.quote, draft.contexts.count) }
            Text(draft.text.isEmpty ? Self.spoken(draft) : draft.text)
                .font(Theme.Font.secondary)
                .foregroundStyle(draft.text.isEmpty ? Color.secondary : Color.primary)
                .lineLimit(2)
                .multilineTextAlignment(.leading)
        }
        .accessibilityElement(children: .combine)
    }

    /// The count beside the mark only next to words: without them the words' place says it ("3 images").
    private func mark(_ icon: String, _ count: Int) -> some View {
        HStack(spacing: Theme.Space.xxs) {
            ThemedIcon(icon)
            if count > 1, !draft.text.isEmpty { Text(count, format: .number) }
        }
        .font(Theme.Font.label)
        .foregroundStyle(.secondary)
        .fixedSize()
    }

    /// What VoiceOver reads, and the row's words when it has none: what it carries, then its words.
    static func spoken(_ draft: QueuedDraft) -> String {
        var parts: [String] = []
        if !draft.imagePaths.isEmpty { parts.append(String(localized: "\(draft.imagePaths.count) images")) }
        if !draft.files.isEmpty { parts.append(String(localized: "\(draft.files.count) videos [Queue Strip]")) }
        if !draft.contexts.isEmpty { parts.append(ContextRef.summary(draft.contexts)) }
        if !draft.text.isEmpty { parts.append(draft.text) }
        return ListFormatter.localizedString(byJoining: parts)
    }
}
