import SwiftUI

/// The phone's places in the Tab Bar layout (#24480, `NavigationLayout.tabs`): Assistant, Agents, Messages when it is
/// on, the pinned pages, then More. The system draws them (`ShellSystemTabs`, #26754): one list here, because the
/// drawer shows the same places over its chats and the two must not drift.
enum ShellTabBar {
    enum Item: Hashable, CaseIterable {
        case agents, assistant, messages, more

        /// The places, in the owner's order (2026-12-08, #25980): Assistant, Agents, Messages while it is on, then
        /// More — the Persona conversation on the left and Agents beside it. Pinned pages go between Agents and More.
        static func places(messages: Bool) -> [Item] {
            messages ? [.assistant, .agents, .messages, .more] : [.assistant, .agents, .more]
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

    /// A place's stable name for accessibility identifiers (the drawer writes `shell-tab-<id>`, #24480).
    static func id(_ item: Item) -> String {
        switch item {
        case .agents: "agents"
        case .assistant: "assistant"
        case .messages: "messages"
        case .more: "more"
        }
    }
}

/// What the system tab bar has chosen (`ShellSystemTabs`): a page of the shell, a pin by key, or More.
enum ShellTabChoice: Hashable {
    case page(Int)
    case pin(String)
    case more

    /// What `shell` has in front.
    @MainActor init(_ shell: ShellState) {
        if shell.moreShown { self = .more } else if let pin = shell.pinShown { self = .pin(pin) } else { self = .page(shell.page) }
    }

    /// Puts it in front: the shell stays the one answer to what is in front (`ShellState.page`, docs/apple/shell.md).
    @MainActor func apply(to shell: ShellState) {
        switch self {
        case .page(let p): shell.select(p, animated: false)
        case .pin(let key): shell.showPin(key)
        case .more: shell.showMore()
        }
    }
}

/// The Tab Bar layout on an iPhone (#26754, the owner's decision of 2026-12-09): the system `TabView` and its tab bar —
/// Liquid Glass floating over the content on iOS 26 and later, minimised as a list scrolls down, the overflow the
/// system's — as the open iPhone Duo keeps it (#10362). The chats show no bar: the Assistant conversation hides it on
/// its tab, and an Agent's chat pushed over Agents takes it away with the push (`hidesTabBarWhenShown`), so the composer
/// stands alone at the foot. From a chat the drawer (the avatar, the screen's left edge) is the way to another place.
struct ShellSystemTabs: View {
    let shell: ShellState
    @Environment(AppModel.self) private var model

    var body: some View {
        let pins = TabPins.shown(model: model)
        TabView(selection: Binding(get: { ShellTabChoice(shell) }, set: { $0.apply(to: shell) })) {
            Tab(ShellTabBar.title(.assistant), systemImage: ShellTabBar.symbol(.assistant), value: ShellTabChoice.page(0)) {
                AssistantView()
                    // A chat: only its composer at the foot (#26754). The tab is a root, never pushed, so the bar is
                    // simply away while it is chosen and never toggled under a drag (`test_apple_compiler_traps.py`
                    // bans `toolbarVisibility` for the tab bar for that reason).
                    .toolbar(.hidden, for: .tabBar)
            }
            .badge(model.badges.assistant ?? 0)
            Tab(ShellTabBar.title(.agents), systemImage: ShellTabBar.symbol(.agents), value: ShellTabChoice.page(1)) {
                ChatsView()
            }
            .badge(model.agentsWaiting ?? 0)
            if MessagesPreference.shared.shows {
                Tab(ShellTabBar.title(.messages), systemImage: ShellTabBar.symbol(.messages), value: ShellTabChoice.page(2)) {
                    MessagesView()
                }
            }
            ForEach(pins) { card in
                Tab(card.title, systemImage: card.symbol, value: ShellTabChoice.pin(card.id)) {
                    PinnedPlace(card: card)
                }
                .badge(card.needs ? card.count : 0)
            }
            Tab(ShellTabBar.title(.more), systemImage: ShellTabBar.symbol(.more), value: ShellTabChoice.more) {
                MoreTab()
            }
            .badge(moreWaits ? Text("•") : nil)
        }
        .modifier(MinimizesOnScroll())
        // Which pins this phone shows, from the list and More's cards.
        .onChange(of: pins.map(\.id), initial: true) { _, keys in shell.setPins(keys) }
    }

    /// The dot on More: a page under it waits on the owner. Every card that draws a needs-you count is counted here,
    /// or the dot told the owner about the Inbox and said nothing about the to-dos waiting one tap away (#24865's
    /// review); `MorePage.card` is where a card's count is marked needs-you.
    private var moreWaits: Bool { InboxStore.shared.unreadCount > 0 || (model.todoNavigationCount ?? 0) > 0 }
}

/// The bar minimises as a list scrolls down (iOS 26 and later, the system's behaviour); earlier it stays as it is.
private struct MinimizesOnScroll: ViewModifier {
    func body(content: Content) -> some View {
        if #available(iOS 26.0, *) {
            content.tabBarMinimizeBehavior(.onScrollDown)
        } else {
            content
        }
    }
}
