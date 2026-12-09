import SwiftUI

/// The phone's tab bar in the Tab Bar layout (#24480, `NavigationLayout.tabs`): the places along the foot, Assistant,
/// Agents, Messages when it is on (or the pins), then More, each its symbol only in a fixed slot, the row centred and
/// narrower than the screen, the chosen one in the text color on a button's capsule and the others in the quiet one
/// (the owner, 2026-12-08, #26731; docs/apple/ios.md "Tab Bar layout"). The chosen
/// Assistant shows the persona's face, as the iPhone Duo's tab bar does. Counts rest at the symbol's top trailing corner
/// (`TabBarCount`): the Agents that need the user and Persona's own; More shows a dot while a page under it waits on the
/// user (`ShellTabBar.moreWaits`).
///
/// A bar of fixed items (docs/design/DESIGN_SYSTEM.md 6.2): the default text size at every size, each item's name shown
/// large on a long press, one container VoiceOver reads as a tab bar with each item's name and whether it is chosen.
struct ShellTabBar: View {
    enum Item: Hashable, CaseIterable {
        case agents, assistant, messages, more

        /// The places, in the owner's order (2026-12-08, #25980): Assistant, Agents, Messages while it is on, then
        /// More — the Persona conversation on the left and Agents beside it, the habit of the old Assistant | Agents
        /// switch. It replaced 2026-12-06's Agents first. Pinned pages go between Agents and More.
        /// One list, because the drawer shows the same places over its chats and the two must not drift (#24480).
        static func places(messages: Bool) -> [Item] {
            messages ? [.assistant, .agents, .messages, .more] : [.assistant, .agents, .more]
        }
    }

    /// A page pinned to the bar (#24480's third batch): one of More's cards, by its key.
    struct Pin: Hashable, Identifiable {
        let id: String
        let title: String
        let symbol: String
        /// What waits on the user there (a needs-you count), drawn at the symbol's corner as the places' are.
        var count = 0
    }

    let items: [Item]
    /// The place in front; nil while a pin is (`chosenPin`).
    let chosen: Item?
    /// A page under More waits on the user (its count is a needs-you one): a dot on More.
    var moreWaits = false
    /// The pins this phone shows, between the places and More.
    var pins: [Pin] = []
    var chosenPin: String? = nil
    var selectPin: (String) -> Void = { _ in }
    /// Touch and hold on a pin takes it off the bar.
    var unpin: (String) -> Void = { _ in }
    var select: (Item) -> Void

    var body: some View {
        HStack(spacing: Theme.Space.flush) {
            ForEach(items.filter { $0 != .more }, id: \.self) { item in
                button(item)
            }
            ForEach(pins) { pin in
                pinButton(pin)
            }
            if items.contains(.more) { button(.more) }
        }
        // The bar's own height and no more: it is drawn on the shell, whose foot already stands clear of the home
        // indicator, so asking for that room again left the symbols a whole indicator's height too high (12-07).
        .frame(height: Theme.Shell.tabBarHeight)
        // The row in its slots, centred: narrower than the screen (the owner, 2026-12-08, #26731).
        .frame(maxWidth: .infinity)
        .background(alignment: .top) {
            // The page fades in under the bar, so a row scrolled behind it never meets the symbols (it has no bar of
            // its own). It keeps to the bar's own room: ignoring the bottom safe area here took the row down into the
            // home indicator, where the symbols were cut off.
            LinearGradient(colors: [Color.clear, Theme.pageBackground], startPoint: .top, endPoint: .center)
                .allowsHitTesting(false)
        }
        .dynamicTypeSize(Theme.Shell.switchTypeSize)
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(.isTabBar)
        .accessibilityIdentifier("shell-tab-bar")
    }

    private func button(_ item: Item) -> some View {
        let selected = item == chosen
        return Button {
            Haptics.tap()
            select(item)
        } label: {
            glyph(item, selected: selected)
                .overlay(alignment: .topTrailing) { badge(item) }
                .modifier(TabBarSlot(selected: selected))
        }
        .buttonStyle(.plain)
        .accessibilityLabel(Self.title(item))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityShowsLargeContentViewer { ThemedIcon(Self.symbol(item)); Text(Self.title(item)) }
        .accessibilityIdentifier("shell-tab-" + Self.id(item))
    }

    private func pinButton(_ pin: Pin) -> some View {
        let selected = pin.id == chosenPin
        return Button {
            Haptics.tap()
            selectPin(pin.id)
        } label: {
            ThemedIcon(pin.symbol)
                .font(Theme.Font.heading)
                .foregroundStyle(selected ? Color.primary : Color.secondary)
                .frame(width: Theme.Size.well, height: Theme.Size.well)
                .overlay(alignment: .topTrailing) {
                    if pin.count > 0 {
                        TabBarCount(count: pin.count, label: StateName.count(.needsYou, pin.count))
                            .tabBarBadgeSpot()
                            .allowsHitTesting(false)
                    }
                }
                .modifier(TabBarSlot(selected: selected))
        }
        .buttonStyle(.plain)
        .contextMenu {
            Button { unpin(pin.id) } label: {
                Label(String(localized: "shell.pins.unpin", defaultValue: "Unpin from Tab Bar",
                             comment: "Menu item: take this page off the tab bar"), systemImage: Theme.Icon.unpin)
            }
            .accessibilityIdentifier("shell-tab-unpin")
        }
        .accessibilityLabel(pin.title)
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityShowsLargeContentViewer { ThemedIcon(pin.symbol); Text(pin.title) }
        .accessibilityIdentifier("shell-tab-pin-" + pin.id)
    }

    @ViewBuilder private func glyph(_ item: Item, selected: Bool) -> some View {
        if selected, item == .assistant {
            TabBarPersonaFace()
        } else {
            ThemedIcon(Self.symbol(item))
                .font(Theme.Font.heading)
                .foregroundStyle(selected ? Color.primary : Color.secondary)
                .frame(width: Theme.Size.well, height: Theme.Size.well)
        }
    }

    @ViewBuilder private func badge(_ item: Item) -> some View {
        switch item {
        case .agents, .assistant:
            TabBarBadge(tab: item == .agents ? .chats : .assistant)
        case .more:
            if moreWaits {
                Circle()
                    .fill(Theme.tabBarBadge)
                    .frame(width: Theme.Size.dot, height: Theme.Size.dot)
                    .tabBarBadgeSpot()
                    .accessibilityLabel(String(localized: "shell.tabs.more.waits", defaultValue: "Something here needs you",
                                               comment: "VoiceOver: a dot on the More tab, a page under it waits on the user"))
            }
        case .messages:
            EmptyView()
        }
    }

    static func symbol(_ item: Item) -> String {
        switch item {
        case .agents: Theme.Icon.agents
        case .assistant: Theme.Icon.ai
        case .messages: Theme.Icon.messages
        case .more: Theme.Icon.more
        }
    }

    static func title(_ item: Item) -> String {
        switch item {
        case .agents: String(localized: "Agents")
        case .assistant: String(localized: "shell.assistant", defaultValue: "Assistant", comment: "The chat side of the top switch (72 pt wide)")
        case .messages: String(localized: "Messages [Quote Views 4da199]")
        case .more: String(localized: "shell.tabs.more", defaultValue: "More", comment: "The tab bar's last tab: every page, as the web's More")
        }
    }

    /// A place's stable name for accessibility identifiers (the drawer writes the same ones, #24480).
    static func id(_ item: Item) -> String {
        switch item {
        case .agents: "agents"
        case .assistant: "assistant"
        case .messages: "messages"
        case .more: "more"
        }
    }
}

/// A place's slot on the bar (#26731): a fixed width, the whole slot the tap target, and for the chosen place a
/// button's capsule behind its symbol in the design system's selected fill (`Theme.Fill.pressed`, the system's
/// secondary fill), which reads in both modes. The symbol itself stays in the text color, as before.
private struct TabBarSlot: ViewModifier {
    let selected: Bool

    func body(content: Content) -> some View {
        content
            .frame(width: Theme.Shell.tabBarSlot, height: Theme.Size.tapTarget)
            .background {
                if selected {
                    Capsule(style: .continuous)
                        .fill(Theme.Fill.pressed)
                        .frame(width: Theme.Shell.tabBarBackingWidth, height: Theme.Shell.tabBarBackingHeight)
                }
            }
            .contentShape(.rect)
    }
}
