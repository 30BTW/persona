import PersonaModuleAPI
import SwiftUI
import PersonaWire

/// One inbox item opened: on iOS an ordinary native chat or mail stays behind View original until asked for, so the detail
/// alone reports nothing read; an extension's source action opens that native source directly. Other sources keep their
/// existing body (placement inbox_item, `InboxItemSlotContent`). The AI's summary with AI Draft Reply / Hand to AI is on
/// top, Done in the toolbar, whoever draws the body.
///
/// Governed interactive controls and placement-layout projections stay anchored in `extension InboxDetailView` in
/// `InboxView.swift` while state, narrow per-ID observation, and non-action body rendering live here.
struct InboxDetailView: View {
    var item: InboxItem
    var accounts: [MailAccount]
    var onSwitchItem: ((InboxItem) -> Void)? = nil
    @Environment(AppModel.self) var model
    @Environment(\.shell) var shell
    @Environment(\.dismiss) var dismiss
    #if os(iOS)
    @Environment(\.horizontalSizeClass) var horizontalSizeClass
    @Environment(\.inDuoSplitDetail) var inSplitDetail
    @Environment(\.dismissDuoSplitDetail) var dismissSplitDetail
    #endif
    @State var drafting = false
    @State var handingOff = false
    @State var sameMatter = false
    @State var actionSheets = InboxActionSheetsState()
    @State var slot: InboxItemSlotModel
    #if os(iOS)
    /// The expanded item's key; nil keeps every newly opened or reused detail collapsed.
    @State var expandedSourceKey: String?
    #endif

    init(item: InboxItem, accounts: [MailAccount], app: AppModel, onSwitchItem: ((InboxItem) -> Void)? = nil) {
        self.item = item
        self.accounts = accounts
        self.onSwitchItem = onSwitchItem
        _slot = State(initialValue: InboxItemSlotModel(item: item, app: app))
    }

    /// Managers number their own items: a manager-only change opens a fresh detail too.
    nonisolated static func identity(for item: InboxItem) -> String { item.key }

    /// Resolves the freshest projection for a detail page across active `items`, paginated Done `history`, and initial `item`.
    nonisolated static func resolveCurrent(item: InboxItem, items: [InboxItem], history: [InboxItem]) -> InboxItem {
        items.first { $0.key == item.key }
            ?? history.first { $0.key == item.key }
            ?? item
    }

    /// Narrow per-ID observation via `InboxStore.item(for:fallback:)` so unrelated list/history mutations do not redraw this detail page (P5).
    var current: InboxItem {
        InboxStore.shared.item(for: item.key, fallback: item)
    }

    var layout: SecondaryLayout<InboxDetailPlacement> { SecondaryLayout(model.hub) }

    func toggleDetailDone() {
        let wasDone = current.isDone
        InboxStore.shared.setDone(current, !wasDone)
        if !wasDone {
            #if os(iOS)
            if inSplitDetail { dismissSplitDetail?() } else { dismiss() }
            #else
            dismiss()
            #endif
        }
    }

    /// Shared predicate aligning `nonEventBody` and `content` so collapsed native chat/mail embeds task links cleanly
    /// while `slot.showsSource == true` or non-native sources keep task links above the source body.
    nonisolated static func usesCollapsibleSource(
        hasDoc: Bool,
        hasConnector: Bool,
        hasMoment: Bool,
        hasNativeSource: Bool,
        showsSlotSource: Bool
    ) -> Bool {
        !hasDoc && !hasConnector && !hasMoment && hasNativeSource && !showsSlotSource
    }

    #if os(iOS)
    var usesCollapsibleSource: Bool {
        Self.usesCollapsibleSource(
            hasDoc: current.doc != nil,
            hasConnector: current.connector != nil,
            hasMoment: current.moment != nil,
            // Mail reads via BODY.PEEK without marking seen, so only Lark chats collapse to prevent silent read cursors.
            hasNativeSource: current.larkConversation != nil,
            showsSlotSource: slot.showsSource
        )
    }
    #endif

    /// Places non-event task links in a scrollable body region (never in the non-scrolling top inset) so
    /// multiple linked task cards never clip the action bar or obscure the source content on small screens.
    @ViewBuilder var nonEventBody: some View {
        #if os(iOS)
        let embedsLinksInCollapsedSource = usesCollapsibleSource && !showsOriginalSource
        #else
        let embedsLinksInCollapsedSource = false
        #endif
        if current.hasTaskLinksContent && !embedsLinksInCollapsedSource {
            VStack(spacing: Theme.Space.flush) {
                ViewThatFits(in: .vertical) {
                    InboxTaskLinksView(item: current, compact: true)
                        .padding(.horizontal, Theme.Space.page)
                        .padding(.vertical, Theme.Space.s)
                        .fixedSize(horizontal: false, vertical: true)
                    ScrollView {
                        InboxTaskLinksView(item: current, compact: true)
                            .padding(.horizontal, Theme.Space.page)
                            .padding(.vertical, Theme.Space.s)
                    }
                    .frame(maxHeight: Theme.Size.todoAnswerMax)
                }
                .frame(maxHeight: Theme.Size.todoAnswerMax)
                Divider()
                content
            }
        } else {
            content
        }
    }

    @ViewBuilder var content: some View {
        if current.doc != nil {
            InboxDocDetailView(item: current)
        } else if current.connector != nil {
            InboxConnectorDetailView(item: current, manager: model.itemManager(current.manager))
        } else if let m = current.moment {
            LarkMomentsPostView(postID: m.postID, pushed: true, manager: model.linkManager(current.manager)) // the post and its comments, as a shared Moments card opens
        } else if current.larkConversation != nil || current.mailSummary != nil {
            #if os(iOS)
            if usesCollapsibleSource {
                collapsibleSource
            } else {
                originalSource
            }
            #else
            originalSource
            #endif
        } else {
            EmptyStateView(symbol: "questionmark", title: current.title, message: current.preview)
        }
    }

    /// The unchanged source, opened directly on other platforms and by an extension, or explicitly expanded on iOS.
    @ViewBuilder var originalSource: some View {
        if let c = current.larkConversation {
            LarkChatView(conversation: c, manager: model.linkManager(current.manager))
        } else if let m = current.mailSummary {
            MailReaderView(item: current, summary: m, accounts: accounts)
                .navigationTitle(current.title)
                .navigationBarTitleDisplayMode(.inline)
        }
    }

    #if os(iOS)
    var showsOriginalSource: Bool {
        expandedSourceKey == item.key
    }

    var sourcePreview: String {
        if let meta = InboxNow.meta(item, lang: interfaceTextLocale.identifier) { return meta }
        guard let sender = item.sender, !sender.isEmpty, item.lark?.isGroup != false || !item.isLark else { return item.preview }
        return String(localized: "\(sender): \(item.preview)", comment: "Who wrote it: what they wrote")
    }

    func toggleOriginalSource() {
        withAnimation(Theme.Motion.standard) {
            expandedSourceKey = showsOriginalSource ? nil : item.key
        }
    }
    #endif
}

#if os(iOS)
/// Isolates Duo split chat-sibling observation into a small child view so `InboxDetailView.body` stays narrowly
/// subscribed only to its own per-ID `ItemCell` rather than the entire inbox list (P5).
struct InboxChatSiblingBar: View {
    var current: InboxItem
    var onSelect: (InboxItem) -> Void

    var body: some View {
        let siblings = InboxDuoHelpers.chatSiblings(of: current, in: InboxStore.shared.scopedItems)
        if siblings.count > 1 {
            InboxChatItemSwitcher(current: current, siblings: siblings, onSelect: onSelect)
        }
    }
}
#endif

/// Values a destination needs directly: an outer NavigationStack / NavigationSplitView does not reliably forward them
/// to pushed pages on iPad. Both are optional on Mac, Vision and the classic layouts, preserving their fallbacks.
struct InboxDestinationEnvironment: ViewModifier {
    var chat: ((InboxChatRoute) -> Void)? = nil
    var openFeishu: ((FeishuRoute) -> Void)? = nil

    func body(content: Content) -> some View {
        content
            .environment(\.pushInboxChat, chat)
            .environment(\.feishuOpen, openFeishu)
    }
}

/// The pages the inbox opens, in either layout (`SplitNavigation`).
struct InboxDestinations: ViewModifier {
    var accounts: [MailAccount]
    var inboxChat: ((InboxChatRoute) -> Void)? = nil
    var openFeishu: ((FeishuRoute) -> Void)? = nil
    @Environment(AppModel.self) private var model
    @Environment(\.feishuOpen) private var inheritedFeishuOpen
    private var routeOpen: ((FeishuRoute) -> Void)? { openFeishu ?? inheritedFeishuOpen }

    // Links on these pages open in the app (feishuHandlesLinks) wherever the stack is: the shell pushes them onto its
    // own stack, where the inbox page's handler does not reach. Those on an item's pages, and on a document or post
    // opened from one, read through the item's manager.
    func body(content: Content) -> some View {
        content
            // Keyed by the item, as on the Mac: in the split the list's links replace the detail column's page, and an
            // unkeyed one is updated in place with the last item's state — a Feishu chat kept the chat before's messages
            // and draft under the new chat's title (#885).
            .navigationDestination(for: InboxItem.self) { item in
                InboxDetailView(item: item, accounts: accounts, app: model).id(InboxDetailView.identity(for: item)).splitDetailPage()
                    .feishuHandlesLinks(routeOpen, manager: model.linkManager(item.manager))
                    .modifier(InboxDestinationEnvironment(chat: inboxChat, openFeishu: routeOpen))
                    // the item in front, for a list put beneath it (#9053, `InboxBarLanding`)
                    .onAppear { InboxBarLanding.shared.appeared(item) }
                    .onDisappear { InboxBarLanding.shared.disappeared(item) }
            }
            .navigationDestination(for: FeishuRoute.self) {
                FeishuRouteView(route: $0).splitDetailPage().feishuHandlesLinks(routeOpen, manager: $0.manager)
                    .modifier(InboxDestinationEnvironment(chat: inboxChat, openFeishu: routeOpen))
            }
            // view original and the chain's links of an event (inbox phase 1).
            .navigationDestination(for: InboxSourceRoute.self) {
                InboxSourcePage(route: $0, accounts: accounts, app: model).splitDetailPage()
                    .feishuHandlesLinks(routeOpen, manager: model.linkManager($0.item.manager))
                    .modifier(InboxDestinationEnvironment(chat: inboxChat, openFeishu: routeOpen))
            }
            .extensionPushDestination()
    }
}
