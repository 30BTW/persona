import MarkdownUI
import os
import PersonaKit
import SwiftUI
import PersonaWire

/// A long finished answer's parts (#4970, `ChatAnswerParts`), worked out once per text: the chat's lines ask on every
/// rebuild, and the rows' memos are prewarmed with them off the main thread (`RowMemo.prewarm`).
nonisolated enum AnswerPartMemo {
    /// Every long answer of a long chat. `TextMemo` empties itself when it is full: at 64, a chat with more long
    /// answers than that emptied it part of the way through each projection and split every one of them again on the
    /// main thread, on each page of older history and each change while a reply streamed.
    static let capacity = 1_024
    private static let memo = TextMemo<[ChatAnswerParts.Part]>(limit: capacity)

    #if DEBUG
    /// While set (tests): how many answers starting with `prefix` were split. Projecting the same answers again splits
    /// none of them.
    nonisolated struct SplitLog: Sendable {
        var prefix: String
        var count = 0
    }
    static let splitLog = OSAllocatedUnfairLock<SplitLog?>(initialState: nil)
    #endif

    /// Below this many bytes an answer is never cut (`ChatAnswerParts` thresholds decide above it);
    /// it saves hashing every short answer's text.
    static let floor = 1_500

    /// DEBUG `-showAnswerPartLines <n>`: parts of about n lines (and n × 125 bytes), to compare sizes in one build.
    private static let target: (lines: Int, bytes: Int, visualLines: Int) = {
        #if DEBUG
        let n = UserDefaults.standard.integer(forKey: "showAnswerPartLines")
        if n > 0 { return (n, n * 125, n) }
        #endif
        return (ChatAnswerParts.targetLines, ChatAnswerParts.targetBytes, ChatAnswerParts.targetVisualLines)
    }()

    /// DEBUG `-showAnswerWhole YES`: every answer one row, as before parts, to measure against in the same build.
    private static let whole: Bool = {
        #if DEBUG
        UserDefaults.standard.bool(forKey: "showAnswerWhole")
        #else
        false
        #endif
    }()

    static func parts(_ text: String) -> [ChatAnswerParts.Part] {
        guard !whole, text.utf8.count >= floor else { return [] }
        return memo(text) { text in
            #if DEBUG
            splitLog.withLock { log in
                if let prefix = log?.prefix, text.hasPrefix(prefix) { log?.count += 1 }
            }
            #endif
            return ChatAnswerParts.split(text, lines: target.lines, bytes: target.bytes, visualLines: target.visualLines)
        }
    }

    /// The row memo key of part `index` of the message whose key is `message` (`RowMemo.renderKey`).
    static func key(_ message: String, _ index: Int) -> String { message + "\u{1}part\(index)" }
}

extension ChatLines {
    /// The chat's long finished answers as their parts (`ChatAnswerParts`), each a line of its own; everything else as it is.
    static func splitAnswers(_ lines: [ChatLine], skipBotmuxDecoded: Bool = false) -> [ChatLine] {
        var out: [ChatLine]?
        #if os(iOS)
        var remappedLastID: [String: String] = [:]
        #endif
        for (n, line) in lines.enumerated() {
            guard case .row(.assistant(let item)) = line.content,
                  canSplitAssistantLine(line, item: item, skipBotmuxDecoded: skipBotmuxDecoded) else {
                out?.append(line)
                continue
            }
            let parts = AnswerPartMemo.parts(item.text ?? "")
            guard parts.count > 1 else {
                out?.append(line)
                continue
            }
            if out == nil { out = Array(lines[..<n]) }
            #if os(iOS)
            if line.questionReadSpan?.lastID == item.id {
                remappedLastID[item.id] = ChatLine.answerPartID(item.id, index: parts.count - 1)
            }
            #endif
            for (index, part) in parts.enumerated() {
                var row = ChatLine.answerPart(item: item, part: part, index: index, count: parts.count)
                #if os(iOS)
                row.questionRead = line.questionRead
                row.questionReadSpan = line.questionReadSpan
                #endif
                if index == parts.count - 1 { row.replyModel = line.replyModel }
                out?.append(row)
            }
        }
        #if os(iOS)
        guard var result = out else { return lines }
        if !remappedLastID.isEmpty {
            for index in result.indices {
                if let oldLast = result[index].questionReadSpan?.lastID, let newLast = remappedLastID[oldLast] {
                    result[index].questionReadSpan?.lastID = newLast
                }
            }
        }
        return result
        #else
        return out ?? lines
        #endif
    }

    /// Only plain rendered `AssistantText` replies split into parts; specialized cards, timeline slices, error cards,
    /// decoded botmux bubbles, and replies with inline `persona-view` cards stay whole so their custom wrappers hold.
    private static func canSplitAssistantLine(_ line: ChatLine, item: Item, skipBotmuxDecoded: Bool) -> Bool {
        guard !item.isWithdrawn,
              line.supervisionActivity == nil,
              line.processSlice == nil,
              line.processParentID == nil,
              ChatLines.apiError(item.text) == nil else {
            return false
        }
        if skipBotmuxDecoded, item.botmux?.kind == "reply" { return false }
        let text = item.text ?? ""
        if text.utf8.count >= AnswerPartMemo.floor, text.contains("persona-view"), !AssistantViewBlocks.parse(text).isEmpty {
            return false
        }
        return true
    }
}

/// A part of a long finished answer (#4970), a row of the chat list: drawn as `AssistantText` draws a whole answer,
/// one part at a time, `ChatAnswerParts.Part.gap` under the part before it, as MarkdownUI would space those two blocks.
/// In the boxed Assistant layout, consecutive parts join seamlessly into one continuous rounded pale gray box.
/// A long press on any part lifts the whole answer (`AnswerPartsLift`), placed where the pressed part is, with the
/// whole answer's actions: Copy, Select Text, Quote and Forward take all of it (#5221). The files and ports the answer
/// names sit under its last part.
struct AssistantTextPart: View, Equatable {
    var item: Item
    var part: ChatAnswerParts.Part
    var index: Int
    var count: Int

    nonisolated static func == (a: Self, b: Self) -> Bool {
        a.item == b.item && a.part == b.part && a.index == b.index && a.count == b.count
    }

    @Environment(\.openFile) private var openFile
    @Environment(\.rowMemoScope) private var memoScope
    @Environment(\.chatLayout) private var layout
    @ScaledMetric(relativeTo: .body) private var listItemGap: CGFloat = Theme.Level.body.size * ReplyMetrics.itemTop

    private var last: Bool { index == count - 1 }
    private var boxed: Bool { layout.on && !layout.reading }

    /// Corner radii for one slice of a continuous boxed Assistant reply (top-rounded first, square middle,
    /// bottom-rounded last).
    nonisolated static func boxRadii(index: Int, count: Int) -> RectangleCornerRadii {
        let top: CGFloat = index == 0 ? Theme.Radius.bubble : 0
        let bottom: CGFloat = index == count - 1 ? Theme.Radius.bubble : 0
        return RectangleCornerRadii(topLeading: top, bottomLeading: bottom, bottomTrailing: bottom, topTrailing: top)
    }

    /// Takes the list's row spacing back to the answer's own block gap (or flush for boxed parts whose block gap sits
    /// inside the continuous grey background fill so no transparent seam ever opens between slices).
    nonisolated static func topPadding(
        index: Int,
        gap: CGFloat,
        rowSpacing: CGFloat = ChatView.rowSpacing,
        boxed: Bool = false
    ) -> CGFloat {
        guard index > 0 else { return 0 }
        return boxed ? -rowSpacing : gap - rowSpacing
    }

    /// Keeps the row some height after its negative top padding. A part drawn empty (a translation with no words for
    /// it) had none, never reported as drawn, and was taken for a missing row to build the list again for (#38608).
    nonisolated static func minimumHeight(
        index: Int,
        gap: CGFloat,
        rowSpacing: CGFloat = ChatView.rowSpacing,
        boxed: Bool = false
    ) -> CGFloat {
        Theme.Space.xxs - min(0, topPadding(index: index, gap: gap, rowSpacing: rowSpacing, boxed: boxed))
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AssistantTextPart")
        #endif
        let message = RowMemo.renderKey(memoScope, item)
        let key = AnswerPartMemo.key(message, index)
        let text = RowMemo.assistant(key) { _ in AssistantRowText(part.text) } // prewarmed with the message
        let whole = last ? RowMemo.assistant(message) { _ in AssistantRowText(item.text ?? "") } : nil
        let resolvedGap = part.gapKind.resolved(itemGap: listItemGap)
        let boxed = boxed
        VStack(alignment: .leading, spacing: Theme.Space.sm) {
            AnswerPartShown(item: item, text: text, key: key, message: message, index: index)
                .environment(\.pressesLinks, text.pressesLinks) // #26211
                .environment(\.drawsFormulas, text.drawsFormulas) // #36057
                .modifier(AnswerPartBox(boxed: boxed, index: index, count: count, gap: resolvedGap))
                .contentShape(.rect)
                .messageLongPress(id: item.id, card: !boxed, part: index) {
                    AnswerPartsLift(item: item, message: message, pressed: index, boxed: boxed)
                }
            if let whole {
                if let openFile {
                    // Pictures as thumbnails, the other files folded past one (#25541, `AssistantText`).
                    ReplyFileRows(chips: whole.chips, documents: whole.files.filter(DocumentCards.isDocument), open: openFile.open)
                }
                PortChips(text: item.text ?? "")
            }
        }
        .markdownSoftBreakMode(.lineBreak)
        .lookUpFiles(whole.map { PathRefs.unique(text.asked + $0.chips, limit: 40) } ?? text.asked)
        .task(id: message) { if last { await AssistantText.preloadLinks(item) } }
        .messageActionBar(id: item.id, text: item.text ?? "", isUser: false, date: item.ts, starItem: item, showsStar: index == 0,
                          showsShortcuts: last)
        .frame(minHeight: Self.minimumHeight(index: index, gap: resolvedGap, rowSpacing: layout.rowSpacing, boxed: boxed), alignment: .top)
        // The list puts its own spacing between rows; the part sits where the answer's next block would (or flush in boxed mode).
        .padding(.top, Self.topPadding(index: index, gap: resolvedGap, rowSpacing: layout.rowSpacing, boxed: boxed))
    }
}

/// Renders one slice of a continuous boxed Assistant bubble (or passes through unchanged when unboxed).
private struct AnswerPartBox: ViewModifier {
    var boxed: Bool
    var index: Int
    var count: Int
    var gap: CGFloat

    func body(content: Content) -> some View {
        if boxed {
            content
                .padding(.horizontal, Theme.Space.l)
                .padding(.top, index == 0 ? Theme.Space.m : gap)
                .padding(.bottom, index == count - 1 ? Theme.Space.m : 0)
                .background(
                    Theme.ChatBox.persona,
                    in: UnevenRoundedRectangle(cornerRadii: AssistantTextPart.boxRadii(index: index, count: count), style: .continuous)
                )
        } else {
            content
        }
    }
}

/// A part of the answer, or this part of its translation while one shows (#20662), cut where the answer is: in the chat
/// (`AssistantTextPart`) and in the whole answer's lifted copy (`AnswerPartsLift`), which selects what shows (#21598).
private struct AnswerPartShown: View {
    var item: Item
    var text: AssistantRowText
    var key: String
    var message: String
    var index: Int

    var body: some View {
        ReplyTranslationSwitch(row: ReplyTranslations.shared.row(message), text: item.text ?? "") { entry in
            ReplyTranslationWords(entry: entry, itemID: item.id, memoKey: key, part: (AnswerPartMemo.parts(item.text ?? ""), index))
                .readingContent()
                .environment(\.replyKey, message)
                .frame(maxWidth: .infinity, alignment: .leading)
        } original: {
            AnswerPartWords(text: text, key: key, message: message)
        }
        .environment(\.answerFiles, RowMemo.assistant(message) { _ in AssistantRowText(item.text ?? "") }.paths.nameable)
    }
}

/// A part's words as the chat draws them (`AssistantTextPart`), and in the whole answer's lifted copy (`AnswerPartsLift`).
private struct AnswerPartWords: View {
    var text: AssistantRowText
    var key: String
    var message: String

    var body: some View {
        LinkedMarkdown(plain: text.markdown, paths: text.paths, key: key)
            .markdownTheme(.persona)
            .readingContent()
            .environment(\.replyKey, message) // its quotes' folds, the lifted copy's too (as `AssistantText`)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// The lifted copy of a long answer drawn in parts (#5221): all of its parts again, each `Part.gap` under the one
/// before, as the chat stacks them (so it looks as the answer did whole, `AnswerPartsLookTests`), the pressed part
/// marked for the lift to put it where it was (`MessageLift.part`). It is a lazy stack: only the parts near the screen
/// are laid out, the others as the copy scrolls to them (laying out all of a long report at once is the cost #4970 took
/// out of the chat). Its first frame lays out the pressed part and what shows under it, as lifting one part did
/// (#5291): the parts above it hold their place until the frame after, since a lazy stack opened at a part lays out its
/// first parts and walks through those above it to reach it. Selected, it stays lazy: the text view over it holds all
/// of the words, its lines on the chat's in each part laid out (`ShownWords.segments`).
struct AnswerPartsLift: View {
    var item: Item
    /// The answer's row memo key (`RowMemo.renderKey`).
    var message: String
    var pressed: Int
    var boxed = false
    @Environment(\.liftPartRoom) private var room
    @ScaledMetric(relativeTo: .body) private var listItemGap: CGFloat = Theme.Level.body.size * ReplyMetrics.itemTop
    /// The first frame is drawn: the parts above the pressed one are themselves.
    @State private var grown = false
    @State private var frames = LiftFrames()

    var body: some View {
        let parts = AnswerPartMemo.parts(item.text ?? "")
        if parts.isEmpty { // not in parts after all: the answer as one
            AnswerPartWords(text: RowMemo.assistant(message) { _ in AssistantRowText(item.text ?? "") }, key: message, message: message)
                .liftPressedPart(true)
                .markdownSoftBreakMode(.lineBreak)
                .selectableInLift(item.text ?? "", as: .reply(quiet: false))
                .chatBoxed(Theme.ChatBox.persona, on: boxed)
        } else {
            let waits = !grown && pressed > 0 && tallerThanTheScreen(parts)
            LazyVStack(alignment: .leading, spacing: 0) {
                ForEach(parts.indices, id: \.self) { n in
                    if waits && n < pressed { held(parts, n) } else { words(parts, n) }
                }
            }
            .scrollTargetLayout()
            .markdownSoftBreakMode(.lineBreak)
            .selectableInLift(item.text ?? "", as: .reply(quiet: false), parts: parts.map(\.line),
                              translation: ReplyTranslations.shared.row(message))
            .chatBoxed(Theme.ChatBox.persona, on: boxed)
            .onAppear {
                if waits { frames.run { grown = true; return false } }
            }
        }
    }

    @ViewBuilder private func words(_ parts: [ChatAnswerParts.Part], _ n: Int) -> some View {
        let key = AnswerPartMemo.key(message, n)
        let text = RowMemo.assistant(key) { _ in AssistantRowText(parts[n].text) }
        AnswerPartShown(item: item, text: text, key: key, message: message, index: n)
            .liftPressedPart(n == pressed)
            .liftPartBox(n)
            .padding(.top, n == 0 ? 0 : parts[n].gapKind.resolved(itemGap: listItemGap))
    }

    /// A part not laid out yet, holding its place: as tall as the pressed part was in the chat for its length.
    private func held(_ parts: [ChatAnswerParts.Part], _ n: Int) -> some View {
        Color.clear
            .frame(height: CGFloat(parts[n].text.utf8.count) * height(perByteOf: parts))
            .padding(.top, n == 0 ? 0 : parts[n].gapKind.resolved(itemGap: listItemGap))
    }

    private func height(perByteOf parts: [ChatAnswerParts.Part]) -> CGFloat {
        guard let room, room.part > 0 else { return 0.7 } // about a line of the body's for each of its ~30 bytes
        return room.part / CGFloat(max(parts[pressed].text.utf8.count, 1))
    }

    /// Surely taller than the screen: the card shows from the pressed part on, wherever the parts above it end. One that
    /// may fit shows whole, as tall as it is, its parts all themselves from the first frame.
    private func tallerThanTheScreen(_ parts: [ChatAnswerParts.Part]) -> Bool {
        guard let room else { return false }
        return CGFloat(parts.reduce(0) { $0 + $1.text.utf8.count }) * height(perByteOf: parts) > room.screen * 2
    }
}
