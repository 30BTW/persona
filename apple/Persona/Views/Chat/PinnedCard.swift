import PersonaWire
import SwiftUI

extension EnvironmentValues {
    /// The page draws its conversation's pinned card under its top bar (#23000): the transcript leaves it out.
    @Entry var pinnedCardShown: Bool = false
}

/// The conversation's pinned card: the newest card the hub marks pinned to the top (it keeps at most one).
func pinnedAssistantView(_ views: [String: ExtensionAssistantView]) -> ExtensionAssistantView? {
    views.values.filter { $0.pin == .top }.max { ($0.createdAt, $0.id) < ($1.createdAt, $1.id) }
}

/// What a pinned card says under its title: the text of its leading section keyed `status` (the progress card's update
/// time), which its open body leaves out (`withoutLeadingStatus`); "" without one. The hub's words, never the fallback's.
func pinnedCardStatus(_ view: ExtensionView) -> String {
    guard let s = view.sections.first, s.key == "status" else { return "" }
    for item in s.items {
        if case .text(let t) = item, !t.text.isEmpty { return t.text }
    }
    return ""
}

/// A count's or a pinned section title's ink: its named color, or the quiet ink for gray and a name this app does not
/// know. The named colors here are the darker text hues (`Theme.Hue`), which hold their contrast on the card's gray.
func pinnedInk(_ name: String?) -> Color {
    name == "gray" ? .secondary : ExtensionUIStyle.color(name) ?? .secondary
}

/// Where the open pinned card's body may stop: below each block of its card (`pinnedCardBreak()`), in the body's own
/// coordinates, so the open card's height ends between two rows and never cuts one in half.
struct PinnedCardBreaks: PreferenceKey {
    static let space = "pinned-card-body"
    static let defaultValue: [CGFloat] = []
    static func reduce(value: inout [CGFloat], nextValue: () -> [CGFloat]) { value += nextValue() }
}

/// Where the open pinned card's own scroll may also rest: below each row of a block of rows (`pinnedCardRowEnd()`), in
/// the body's coordinates. Its height still stops only at a block's end (`PinnedCardBreaks`).
struct PinnedCardRowEnds: PreferenceKey {
    static let defaultValue: [CGFloat] = []
    static func reduce(value: inout [CGFloat], nextValue: () -> [CGFloat]) { value += nextValue() }
}

extension View {
    /// Inside an open pinned card (`assistantCardPinned`), says where this block of the card ends (`PinnedCardBreaks`);
    /// anywhere else nothing.
    func pinnedCardBreak() -> some View { modifier(PinnedCardBreak(row: false)) }
    /// Inside an open pinned card, says where this row of a block of rows ends (`PinnedCardRowEnds`); anywhere else
    /// nothing.
    func pinnedCardRowEnd() -> some View { modifier(PinnedCardBreak(row: true)) }
}

private struct PinnedCardBreak: ViewModifier {
    var row: Bool
    @Environment(\.assistantCardPinned) private var pinned

    func body(content: Content) -> some View {
        if pinned {
            content.background {
                GeometryReader { g in
                    let end = g.frame(in: .named(PinnedCardBreaks.space)).maxY
                    if row {
                        Color.clear.preference(key: PinnedCardRowEnds.self, value: [end])
                    } else {
                        Color.clear.preference(key: PinnedCardBreaks.self, value: [end])
                    }
                }
            }
        } else {
            content
        }
    }
}

extension View {
    /// Inside an open pinned card (`assistantCardPinned`), a card's button as the owner chose it (#23000): a tinted
    /// capsule the card's width (its label takes the width), the accent's words on a wash of it; anywhere else the button
    /// as it is.
    func pinnedCardButton() -> some View { modifier(PinnedCardButton()) }
}

private struct PinnedCardButton: ViewModifier {
    @Environment(\.assistantCardPinned) private var pinned

    func body(content: Content) -> some View {
        if pinned {
            content
                .buttonStyle(PinnedTintedButtonStyle())
                .padding(.top, Theme.Space.xs)
        } else {
            content
        }
    }
}

/// The pinned card's tinted capsule: the accent's words (semibold) on the accent's soft ground (`Theme.accentTint`),
/// dimmed while pressed, at least a finger tall. The system's bordered style draws a gray fill here, not the tint the
/// owner chose.
private struct PinnedTintedButtonStyle: ButtonStyle {
    @Environment(\.isEnabled) private var enabled

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .font(Theme.Font.bodyStrong)
            .foregroundStyle(Theme.accent)
            .padding(.horizontal, Theme.Space.m)
            .frame(maxWidth: .infinity)
            .scaledFrame(minHeight: Theme.Size.tapTarget)
            .background(Theme.accentTint, in: Capsule())
            .contentShape(Capsule())
            .opacity((enabled ? 1 : 0.45) * (configuration.isPressed ? 0.7 : 1))
    }
}

/// The open pinned card's height: all of its body when that fits in `most`, else down to the lowest place between two
/// of its blocks (`breaks`) that does, plus half the gap under it; `most` when no break fits.
func pinnedCardBodyHeight(content: CGFloat, breaks: [CGFloat], most: CGFloat, gap: CGFloat) -> CGFloat {
    guard content > most else { return content }
    guard let stop = breaks.filter({ $0 + gap / 2 <= most }).max() else { return most }
    return stop + gap / 2
}

/// Where the open pinned card's own scroll may rest, as offsets of its top: the start and the end of each of its blocks
/// (`breaks`), so the line under the count row is a whole section title or row, never one cut in half; the last is the
/// first block end from which the rest of the card fits in `visible` (the scroll leaves blank room under the card's end
/// to rest there), or the plain end when that would leave more than half of `visible` blank. None when it all fits.
func pinnedCardScrollStops(content: CGFloat, breaks: [CGFloat], visible: CGFloat) -> [CGFloat] {
    guard visible > 0, content > visible + 0.5 else { return [] }
    let end = content - visible
    let last = breaks.filter { $0 >= end && $0 - end <= visible / 2 }.min() ?? end
    return [0] + breaks.filter { $0 > 0 && $0 < last }.sorted() + [last]
}

/// The open pinned card's scroll comes to rest at the stop nearest where it would have (`pinnedCardScrollStops`).
nonisolated struct PinnedCardScrollStops: ScrollTargetBehavior {
    var stops: [CGFloat]

    func updateTarget(_ target: inout ScrollTarget, context: TargetContext) {
        let y = target.rect.minY
        guard let stop = stops.min(by: { abs($0 - y) < abs($1 - y) }) else { return }
        target.rect.origin.y = stop
    }
}

/// A live card pinned to the top of its conversation (#23000, AssistantView.pin "top"), drawn as the owner chose it
/// (option B, 12-05): a card under the top bar in the assistant's bubble gray and the cards' radius, the card's title
/// with its status under it on the left, its counts on the right (the hub's `View.counts`, at most four, each a number in
/// its color over its label), and a chevron. A tap opens it in place: the card grows, at most
/// `Theme.Size.pinnedCardShare` of the page and ending between two rows, and the conversation leaves the room free (its
/// newest message stays over the composer), so nothing is drawn over the conversation: no dim, no shadow, no line. The
/// count row stays on top as the open card's index and the card scrolls under it, coming to rest with a whole section
/// title or row under the row (`pinnedCardScrollStops`). The count row or the chevron folds it;
/// a newer card (a newer run's) starts folded. The progress summary ("While you were away",
/// docs/assistant/owner-utterances.md "Progress") is the one the hub pins today. Without a pinned card it takes no room.
struct PinnedCard: View {
    var conversation: SessionKey
    /// The page's height under the top bar: the open card takes at most `Theme.Size.pinnedCardShare` of it.
    var page: CGFloat
    /// The room the conversation leaves free under the top bar: the card's, folded or open; 0 without one.
    @Binding var room: CGFloat
    /// How far above the card its page color reaches: up to where the top bar's fog is still solid, so no line of the
    /// conversation shows cut in half between the bar and the card; 0 under other chrome.
    var above: CGFloat = 0
    @State private var open = false
    @State private var bodyHeight: CGFloat = 0
    @State private var breaks: [CGFloat] = []
    @State private var rowEnds: [CGFloat] = []
    @State private var headHeight: CGFloat = 0
    @Environment(AppModel.self) private var app

    private var scope: AssistantViewScope { AssistantViewScope(group: conversation.group, conversation: conversation.sessionID) }

    var body: some View {
        let card = pinnedAssistantView(AssistantViewsStore.shared.snapshots[scope] ?? [:])
        // A stack, not a Group: it is there (and observes the store) while it shows nothing.
        VStack(spacing: 0) {
            if let card { framed(card) }
        }
        // A newer card (a newer run's) starts folded.
        .onChange(of: card?.id) { open = false }
    }

    @ViewBuilder private func framed(_ card: ExtensionAssistantView) -> some View {
        VStack(spacing: 0) {
            head(card)
            if open { openBody(card) }
        }
        .background(Theme.ChatBox.persona, in: .rect(cornerRadius: Theme.Radius.card))
        .clipShape(.rect(cornerRadius: Theme.Radius.card))
        .padding(.horizontal, Theme.Space.page)
        .padding(.top, Theme.Space.xs)
        .padding(.bottom, Theme.Space.s)
        // The page under the card, so the conversation scrolling under it never shows beside it or between it and the
        // bar, fading out under it as the top bar's fog does (shorter: a line half under it dims rather than shows cut).
        .background(alignment: .top) {
            GeometryReader { g in
                let total = above + g.size.height + Theme.Space.xl
                Theme.pageBackground
                    .mask(LinearGradient(stops: EasedFade.stops(.black, from: (above + g.size.height) / total, over: Theme.Space.xl / total),
                                         startPoint: .top, endPoint: .bottom))
                    .frame(height: total)
                    .offset(y: -above)
            }
            .allowsHitTesting(false)
            .accessibilityHidden(true)
        }
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { room = $0 }
        .onDisappear { room = 0 }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("pinned-card")
    }

    /// The title and status, the counts and the chevron: one button that opens and folds the card.
    private func head(_ card: ExtensionAssistantView) -> some View {
        let title = card.view.title.flatMap { $0.isEmpty ? nil : $0 } ?? String(localized: "Pinned")
        let status = pinnedCardStatus(card.view)
        let counts = Array((card.view.counts ?? []).prefix(4))
        return Button {
            withAnimation(Theme.Motion.standard) { open.toggle() }
        } label: {
            HStack(spacing: Theme.Space.s) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(title)
                        .font(Theme.Font.secondaryStrong)
                        .foregroundStyle(.primary)
                        .lineLimit(2)
                        .minimumScaleFactor(0.8)
                    if !status.isEmpty {
                        Text(status)
                            .font(Theme.Font.label.monospacedDigit())
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                            .minimumScaleFactor(0.8)
                    }
                }
                .multilineTextAlignment(.leading)
                .scaledFrame(width: counts.isEmpty ? nil : Theme.Size.pinnedCardLead, alignment: .leading)
                if counts.isEmpty { Spacer(minLength: 0) }
                ForEach(Array(counts.enumerated()), id: \.offset) { _, c in
                    VStack(spacing: Theme.Space.xxs) {
                        Text(c.count, format: .number)
                            .font(Theme.Font.title.monospacedDigit())
                            .foregroundStyle(pinnedInk(c.color))
                            .lineLimit(1)
                        Text(c.label)
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                            .minimumScaleFactor(0.7)
                    }
                    .frame(maxWidth: .infinity)
                }
                ThemedIcon(open ? Theme.Icon.collapse : Theme.Icon.expand)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.secondary)
            }
            .padding(.leading, Theme.Space.m + Theme.Space.xxs)
            .padding(.trailing, Theme.Space.m)
            .padding(.vertical, Theme.Space.m)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { headHeight = $0 }
        .accessibilityLabel(title)
        .accessibilityValue(([status] + counts.map { "\($0.count) \($0.label)" }).filter { !$0.isEmpty }.joined(separator: ", "))
        .accessibilityHint(open ? String(localized: "Fold") : String(localized: "Open"))
        .accessibilityIdentifier("pinned-card-toggle")
    }

    /// The card itself under the count row, without the title and status the row says, scrolling inside past its
    /// height.
    private func openBody(_ card: ExtensionAssistantView) -> some View {
        let location = AssistantCardLocation(key: card.id, scope: scope)
        let most = max(page * Theme.Size.pinnedCardShare - headHeight, Theme.Size.tapTarget)
        let visible = pinnedCardBodyHeight(content: bodyHeight, breaks: breaks, most: most, gap: Theme.Space.m)
        let stops = pinnedCardScrollStops(content: bodyHeight, breaks: Array(Set(breaks + rowEnds)), visible: visible)
        return ScrollView {
            InteractiveAssistantViewCard(view: card.view, version: card.version,
                registered: app.features(conversation.group).contains("assistant_views"),
                location: location, deps: .live(location))
                .environment(\.assistantCardPinned, true)
                .padding(.horizontal, Theme.Space.m + Theme.Space.xxs)
                .padding(.bottom, Theme.Space.m + Theme.Space.xxs)
                .coordinateSpace(.named(PinnedCardBreaks.space))
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { bodyHeight = $0 }
                .onPreferenceChange(PinnedCardBreaks.self) { breaks = $0 }
                .onPreferenceChange(PinnedCardRowEnds.self) { rowEnds = $0 }
        }
        .scrollBounceBehavior(.basedOnSize)
        // It rests with its top between two blocks, at its end too: the blank room that takes goes under its end.
        .contentMargins(.bottom, max(0, (stops.last ?? 0) - (bodyHeight - visible)), for: .scrollContent)
        .scrollTargetBehavior(PinnedCardScrollStops(stops: stops))
        // A thin indicator says there is more below as it opens, as a list does: on its first opening the body is
        // measured only after it appears, so it flashes again once its height is known.
        .scrollIndicatorsFlash(onAppear: true)
        .scrollIndicatorsFlash(trigger: visible)
        .frame(height: visible)
        .accessibilityIdentifier("pinned-card-panel")
    }
}
