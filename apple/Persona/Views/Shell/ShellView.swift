import BeautifulUI
import SwiftUI

/// The iPhone's ChatGPT-style shell (docs/apple/ios.md「New shell」): no tab bar. Assistant (the Persona assistant) and Agents (the Agents
/// list) are two pages under the top switch, both kept alive like tabs (switching keeps each one's place); the drawer
/// slides both aside; Inbox / Scheduled Tasks / Knowledge / Machines push onto Assistant; Settings is a sheet.
///
/// Every route in the app still goes through `AppModel.selectedTab` (notifications, Siri, Hand to Persona, the inbox's
/// rows…): `.assistant` / `.chats` pick the page, `.mail` opens the inbox on Assistant, `.settings` the sheet.
struct ShellView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.foldNavigation) private var foldNav
    @Environment(\.builtTree) private var builtTree
    @Environment(\.shownTree) private var shownTree
    /// Opens on the app's tab: the page behind is built when it is first selected or dragged in. `selectedTabNow`: this
    /// runs each time `RootView`'s body builds the struct, and reading the observed tab there made that body follow it.
    @State private var shell = ShellState(page: ShellState.index(for: AppModel.shared.selectedTabNow),
                                          pageCount: MessagesPreference.shared.shows ? 3 : 2)
    /// Where the system puts its bars down the side (iPhone Duo's outer display, the inner one on its side): the top
    /// bars are the side rail there (`ShellSideRail`); nil on every other iPhone.
    @State private var railEdge: HorizontalEdge?
    /// Settings › Appearance › Sidebar (#24480): the Tab Bar layout lays the places along the foot. Nothing picked is
    /// the Tab Bar at this width (`NavigationLayout.effective`).
    @StoredValue(NavigationLayout.key) private var navigation = ""
    /// The room the strip keeps for the bar, in points (`barRoom`). Held rather than computed so it can be taken and
    /// given back outside any animation; see `pages`.
    @State private var room: CGFloat = 0

    /// The Tab Bar layout, and so the bar along the foot: never where the system draws its bars down the side (the
    /// iPhone Duo keeps the rail it was given, #4231).
    private var tabBar: Bool { railEdge == nil && NavigationLayout.effective(picked: navigation, regular: false) == .tabs }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("ShellView")
        #endif
        @Bindable var model = model
        AssistantDrawerLayout(drawer: shell.drawer, enabled: shell.atRoot,
                              backdrop: Theme.Shell.drawer, pager: shell.pager, edgeOpens: tabBar,
                              sidebar: { sidebar }, page: pages)
            // on the window, whose foot is the screen's: the bar keeps its own clearance above the home indicator
            .overlay(alignment: .bottom) { footBar }
            .environment(\.shell, shell)
            .environment(\.shellRailEdge, railEdge)
            .readsVerticalBarEdge($railEdge)
            .sheet(isPresented: $model.shellSettings, onDismiss: { model.consumePendingLinkSheet() }) {
                // The sheet outlives RootView's rebuild for a new look: it takes the look as its identity too, or Appearance's
                // sample and everything else drawn with the static tokens keeps the old colors.
                SettingsView()
                    .environment(\.shell, shell)
                    .id(model.look)
            }
            .onChange(of: MessagesPreference.shared.shows, initial: true) { _, enabled in
                shell.setPageCount(enabled ? 3 : 2)
            }
            .onChange(of: tabBar, initial: true) { _, on in shell.tabBar = on }
            // The shell takes the app's tab as it is set (`ShellState.route`): not an onChange here, which was skipped now
            // and then (docs/apple/shell.md).
            .onAppear {
                shell.attach(to: model)
                if let agent = foldNav?.consumeSidebarAgent(tree: builtTree, shown: shownTree),
                   model.openChat == nil, model.openPersonalAgent == nil {
                    shell.select(1, animated: false)
                    model.openChat = agent
                } else if MessagesPreference.shared.shows,
                          foldNav?.pendingMessagesPlace(tree: builtTree, shown: shownTree) == true {
                    foldNav?.claimAssistantWithoutRestore(tree: builtTree, shown: shownTree)
                    shell.select(2, animated: false)
                }
                #if DEBUG
                // `-showToasts "<at>:<info|success|error>:<words>;…"`: toasts at those seconds after launch (UI tests of the
                // status row: one after another, over the link's state).
                for part in (UserDefaults.standard.string(forKey: "showToasts") ?? "").split(separator: ";") {
                    let f = part.split(separator: ":", maxSplits: 2).map(String.init)
                    guard f.count == 3, let at = Double(f[0]) else { continue }
                    let style: Toast.Style = f[1] == "error" ? .error : f[1] == "success" ? .success : .info
                    DispatchQueue.main.asyncAfter(deadline: .now() + at) { model.toast = Toast(f[2], style: style) }
                }
                let at = UserDefaults.standard.double(forKey: "showShellPagerAt")
                if at > 0 {
                    shell.select(1, animated: false)
                    DispatchQueue.main.asyncAfter(deadline: .now() + 1) { shell.pager.hold(at: at) }
                }
                #endif
            }
            .onDisappear { shell.detach(from: model) }
            // Waiting for Network / Connecting… / Updating… and the toasts float in a window of their own above the shell's, moving nothing
            // (docs/apple/shell.md「Connection status and toasts」).
            .background { ShellWindowHooks(notices: shell.notices, pager: shell.pager) }
    }

    /// The two pages on one strip, Assistant on the left (`ShellPager`): at rest only the selected one is on screen.
    private var pages: some View {
        GeometryReader { g in
            ZStack {
                if shell.assistantBuilt {
                    AssistantView()
                        .modifier(ShellPageSlide(shell: shell, index: 0))
                }
                if shell.agentsBuilt {
                    ChatsView()
                        .modifier(ShellPageSlide(shell: shell, index: 1))
                        // A chat under the Agents page's rail keeps its buttons clear of the tab bar (iPhone Duo, #9837).
                        .modifier(SideColumnScope(own: true))
                }
                if MessagesPreference.shared.shows, shell.messagesBuilt {
                    MessagesView()
                        .modifier(ShellPageSlide(shell: shell, index: 2))
                }
            }
            // The page stands that much shorter to give the bar its room, so the composer and the lists end above it.
            // The room is the page's own height, and it changes without animation (`room`): nothing else reaches the
            // composer, which each page hangs in a bottom safe-area inset of its own, inside its stack
            // (`AssistantView`). An inset here instead left the composer under the bar (measured 12-07: the bar at
            // 788…840 over a composer at 813…834), and padding around the frame took the whole page down past the
            // screen's foot. What a page may not do is change this height *while* something moves: animated from
            // `height - tabBarHeight` to the full height as a chat was pushed, the page's content laid out for the
            // height it was heading to while its frame was still short, so the composer hung below the screen's foot
            // behind a bare band for the length of the push (beta 343, #24480).
            .frame(width: g.size.width, height: max(0, g.size.height - room), alignment: .top)
            // The Tab Bar layout's last place (#24480) lies over the strip, which keeps its own state and comes back
            // as it was. An overlay, not another page of the strip: the Agents list is UIKit's, and inside the stack
            // it drew over a later sibling, so the cards took its rows' taps.
            // The pins (#24480's third batch) the same way, each on its slot between the last page and More.
            .overlay { pinOverlays(width: g.size.width) }
            .overlay { moreOverlay(width: g.size.width) }
            // Which pins this phone shows, from the list and More's cards. A modifier, not a view: a view in this
            // chain — even an empty background — stood in front of the pages for accessibility, so VoiceOver and
            // XCUI could no longer reach the Agents rows or More's cards (#24480's third batch).
            .onChange(of: TabPins.shownKeys(model: model), initial: true) { _, keys in shell.setPins(keys) }
            // Nothing stands in for the pages' own bars in the Tab Bar layout: each one slides with its page
            // (`ShellBarAtRest`). Drawn there, this is the old Assistant | Agents switch over a page that already has
            // the bar along its foot — two navigations at once, which is what a real phone showed (beta 343).
            .overlay(alignment: .top) {
                if !shell.moreShown, !shell.tabBar { ShellMovingBar(pager: shell.pager) }
            }
            // The room is taken and given back at once, never over a spring: see the frame above.
            .onChange(of: barRoom, initial: true) { _, wants in
                var t = Transaction()
                t.disablesAnimations = true
                withTransaction(t) { room = wants ? Theme.Shell.tabBarHeight : 0 }
                #if DEBUG
                ShellTrace.shared.note("room \(Int(room)) of \(Int(g.size.height))")
                #endif
            }
            #if DEBUG
            .overlay(alignment: .bottomTrailing) { ShellPagerProbe(shell: shell, room: room, height: g.size.height - room) }
            #endif
            .onAppear { shell.pager.width = g.size.width }
            .onChange(of: g.size.width) { _, w in shell.pager.width = w }
        }
    }

    /// More over the strip. In the Tab Bar layout it is also a place *of* the strip (`ShellState.moreSlot`, #25697):
    /// it slides with the pager as a page does, so a drag across the middle of the place before it reaches it and one
    /// the other way comes back — the bar reads Assistant · Agents · More and the strip moves the same way.
    ///
    /// Drawn over the strip rather than in it all the same: as a page of the stack it drew under the Agents list,
    /// which is UIKit's, and the list's rows took the cards' taps (#24480).
    @ViewBuilder private func moreOverlay(width: CGFloat) -> some View {
        let pager = shell.pager
        if let slot = shell.moreSlot {
            // One screen to the right of its slot at rest, exactly over the strip when the strip rests on it.
            let delta = CGFloat(slot) - pager.position
            if shell.moreShown || abs(delta) < 1 {
                MoreTab()
                    .offset(x: pager.moving ? delta * width : 0)
                    .allowsHitTesting(!pager.moving && shell.moreShown)
                    .accessibilityHidden(pager.moving || !shell.moreShown)
            }
        } else if shell.moreShown {
            // The Separate layout has no More place; the drawer can still put it over the strip.
            MoreTab().transition(.opacity)
        }
    }

    /// The pinned pages over the strip (#24480's third batch): each rides the drag by the distance left to its slot, as
    /// More does, and only the one in front takes taps.
    /// Nothing at all unless a pin is on screen — in front, or sliding through — as More's overlay: an overlay that is
    /// there with nothing in it still stood in front of the pages for accessibility.
    @ViewBuilder private func pinOverlays(width: CGFloat) -> some View {
        let pager = shell.pager
        let drawn = shell.pins.compactMap { key -> (key: String, delta: CGFloat)? in
            guard let slot = shell.pinSlot(of: key) else { return nil }
            let delta = CGFloat(slot) - pager.position
            return shell.pinShown == key || (pager.moving && abs(delta) < 1) ? (key, delta) : nil
        }
        if !drawn.isEmpty {
            ForEach(drawn, id: \.key) { pin in
                let front = shell.pinShown == pin.key
                PinnedPlaceHost(key: pin.key)
                    .offset(x: pager.moving ? pin.delta * width : 0)
                    .allowsHitTesting(!pager.moving && front)
                    .accessibilityHidden(pager.moving || !front)
            }
        }
    }

    /// The room the pages give the bar in the Tab Bar layout (#24480), out of their own height (`room`). Kept for as
    /// long as the layout is on, whatever is in front: a page pushed over a place has no bar, but it keeps the room
    /// (the owner's pick, 2026-12-08, #25538). Taking it back at the push laid the pushed page out for a height it
    /// was heading to — the composer hung below the screen's foot behind a bare band for the length of every push,
    /// and the same is true of the drawer, which must not change the room as it slides.
    ///
    /// The keyboard is the one thing that still takes it back, since the bar goes away then and the composer needs
    /// the room; that change happens with the keyboard, not under a page being pushed.
    private var barRoom: Bool { shell.tabBar && !KeyboardState.shared.isUp }

    /// Whether the bar is drawn: on each place's own root only — More keeps the bar through its own stack, whose
    /// pages are lists with a Back — and never while the drawer is out, since the drawer is the navigation then and
    /// the bar stood over its New Chat and its Settings (12-07). An Agent's chat pushed over Agents shows it too
    /// (`agentChatInFront`, #26673); any other pushed page has its own way back and no bar, and keeps the room all the
    /// same (`barRoom`).
    private var barShows: Bool {
        barRoom && (shell.moreShown || shell.pinShown != nil || shell.atRoot || agentChatInFront) && !shell.drawer.isOut
    }

    /// An Agent's chat is the page in front of the Agents place (#26673, the owner's pick on 2026-12-08 of the two
    /// drafts): the bar is drawn over it, so the foot switches places from the chat as from a root, and the composer
    /// stands above it in the room the pages keep for the bar through a push (#25538). Other pushed pages keep none.
    private var agentChatInFront: Bool {
        !shell.moreShown && shell.pinShown == nil && shell.page == 1 && !shell.workAtRoot && shell.agentChatsShown > 0
    }

    @ViewBuilder private var footBar: some View {
        if barShows {
            TabBarHost(shell: shell, items: tabBarItems, chosen: tabBarChosen, moreWaits: moreWaits)
                .transition(.opacity)
        }
    }

    /// The dot on More: a page under it waits on the owner. Every card that draws a needs-you count is counted here,
    /// or the dot told the owner about the Inbox and said nothing about the to-dos waiting one tap away (#24865's
    /// review); `MorePage.card` is where a card's count is marked needs-you.
    private var moreWaits: Bool { InboxStore.shared.unreadCount > 0 || (model.todoNavigationCount ?? 0) > 0 }

    private var tabBarItems: [ShellTabBar.Item] { ShellTabBar.Item.places(messages: MessagesPreference.shared.shows) }

    /// Nil while a pin is in front: the bar marks the pin itself (`ShellTabBar.chosenPin`).
    private var tabBarChosen: ShellTabBar.Item? {
        if shell.pinShown != nil { return nil }
        if shell.moreShown { return .more }
        return shell.page == 1 ? .agents : shell.page == 2 ? .messages : .assistant
    }

    private var sidebar: some View {
        AssistantSidebar(current: model.assistantCurrent,
                         open: { key in
                             // Under the open drawer: no slide; the page switches, then closes the drawer (AssistantView).
                             shell.select(0, animated: false)
                             model.assistantCurrent = key
                             model.assistantReveal += 1
                             closeIfLeftOpen()
                         },
                         openDirectionAgent: { key in
                             shell.select(0, animated: false)
                             shell.sidebarDirectionAgent = key
                         },
                         newConversation: { go(.newConversation) },
                         openProfile: { go(.profile) },
                         openRoutines: { go(.routines) },
                         openKnowledge: { go(.knowledge) },
                         // A task: over the open drawer, which is where Done comes back to (docs/design/sidebar-navigation.md).
                         openSettings: { model.shellSettings = true },
                         drawer: shell.drawer,
                         openInbox: { go(.inbox) },
                         openTodos: { go(.todos) },
                         onOverview: { go(.overview) },
                         onMachines: { go(.machines) },
                         openTerminal: { go(.terminal) },
                         onOpenExtension: { go(.extensionPage($0)) },
                         openHealth: { go(.health) },
                         openSpace: { go(.space($0)) },
                         openNewSpace: { go(.newSpace) },
                         openRecordingsPage: openRecordingsPage,
                         openStarred: openStarredPage,
                         openPublishedPages: { go(.publishedPages) })
            // Keep the drawer's route closures out of the page strip's opaque type (#6735, #12249).
            .stackSegment()
    }

    private var openStarredPage: (() -> Void)? {
        #if os(iOS)
        { go(.starred) }
        #else
        nil
        #endif
    }


    /// The drawer's Recordings: the page, which shows the recording running, else Record to start one.
    private var openRecordingsPage: (() -> Void)? {
        #if os(iOS)
        return { go(.recordings) }
        #else
        return nil
        #endif
    }

    /// A place from the drawer (docs/design/sidebar-navigation.md): the strip snaps to Assistant under the open drawer, the page
    /// switches there without animation and then closes the drawer (`AssistantView.show`). Before, the strip slid, the stack
    /// pushed and the drawer closed in the same moment (#6599).
    private func go(_ page: ShellPage) {
        shell.select(0, animated: false)
        shell.show(page)
        closeIfLeftOpen()
    }

    /// The Assistant page closes the drawer once it has switched; should nothing have taken the request, this still does.
    private func closeIfLeftOpen() {
        DispatchQueue.main.async { if shell.drawer.isOut { shell.drawer.close() } }
    }
}

#if DEBUG
/// What the strip shows, for UI tests (`probe.shell`, docs/apple/ios-state.md「Probes and assertions」; read by `ShellPageProbe.swift`): the page
/// the strip rests on (`assistant` / `agents` / `feishu`, `moving` while it slides), the page in front (`ShellState.page`, what the
/// switch shows), the app's tab, the drawer and the pages' roots, the status row, and the latest `ShellTrace`. Pixels
/// told which page was drawn before; both pages stay built, so `exists` cannot.
private struct ShellPagerProbe: View {
    @Environment(AppModel.self) private var model
    let shell: ShellState
    /// The room the strip keeps for the bar and the height the pages are laid out in, so a test can watch the frame
    /// that gives the bar its room change through a push (#25538) rather than guessing from a screenshot.
    let room: CGFloat
    let height: CGFloat

    var body: some View {
        Color.clear
            .frame(width: Theme.Size.line, height: Theme.Size.line)
            .allowsHitTesting(false)
            .screenProbe("shell", ScreenProbe.enabled
                         ? ShellShown(shell, tab: model.selectedTab, room: room, height: height) : ShellShown())
    }
}

/// `probe.shell`'s value.
nonisolated struct ShellShown: Encodable, Equatable {
    var strip = "", selected = "", tab = ""
    var position = 0.0
    /// The room the page gives the bar, and the height the pages are laid out in (`ShellView.room`, `pages`).
    var room = 0.0, pageHeight = 0.0
    /// More is the place in front (the Tab Bar layout's last slot, #25697).
    var more = false
    /// The pin in front, by key (#24480's third batch); empty while a page or More is. `pins` lists those on the bar.
    var pin = "", pins: [String] = []
    var moving = false, lingering = false, drawerOpen = false, chatRoot = true, workRoot = true
    /// The hub's link: `none` or `link` (it floats with the toasts, `ToastWindow`), how many times it came and went.
    var status = "none"
    var opened = 0, folded = 0
    var trace: [String] = []

    init() {}

    @MainActor init(_ shell: ShellState, tab t: AppTab, room: CGFloat = 0, height: CGFloat = 0) {
        let pager = shell.pager, n = shell.notices
        self.room = (room * 100).rounded() / 100
        pageHeight = (height * 100).rounded() / 100
        // The strip is measured in slots, which the Tab Bar layout orders as its bar reads (`ShellState.slot(for:)`);
        // its page is named here, so what a test reads is the same in either layout. `position` stays the slot, which
        // is what decides the direction of a slide.
        strip = pager.moving ? "moving"
            : (pager.page == shell.moreSlot ? "more"
                : shell.pin(atSlot: pager.page).map { "pin:" + $0 } ?? Self.name(shell.page(atSlot: pager.page)))
        selected = Self.name(shell.page)
        more = shell.moreShown
        pin = shell.pinShown ?? ""
        pins = shell.pins
        tab = t == .chats ? "agents" : t == .assistant ? "assistant" : t.rawValue
        position = (pager.position * 100).rounded() / 100
        moving = pager.moving
        lingering = pager.lingering
        drawerOpen = shell.drawer.isOpen
        chatRoot = shell.chatAtRoot
        workRoot = shell.workAtRoot
        status = n.shown == nil ? "none" : "link"
        opened = n.opened
        folded = n.folded
        trace = ShellTrace.shared.events
    }

    /// A page of the strip by name: 0 = Assistant, 1 = Agents, 2 = Lark.
    private static func name(_ page: Int) -> String {
        page == 2 ? "feishu" : page == 1 ? "agents" : "assistant"
    }
}
#endif

/// The top bar while the strip moves, over both pages and still: the face and the switch where they always are (the switch's
/// pill under the finger), the right-hand button fading from Assistant's New Chat into Agents' New Session, Assistant's fog fading with
/// its page. Only its switch takes taps (one while the strip slides picks where it ends: a tap is never lost to the
/// slide); the pages' own bars (hidden meanwhile, `ShellBarAtRest`) take the taps at rest. Laid out as
/// `AgentsTopBar`, which lines up with Assistant's to the pixel.
private struct ShellMovingBar: View {
    @Environment(AppModel.self) private var model
    @Environment(\.shellRailEdge) private var railEdge
    let pager: ShellPager

    var body: some View {
        if let railEdge, pager.standsIn(rail: true) {
            movingRail(railEdge)
        } else if pager.moving || pager.lingering {
            let p = Double(min(CGFloat(pager.pageCount - 1), max(0, pager.position)))
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ShellPersonaButton(id: "shell-moving-sidebar") {}
                Spacer(minLength: 0)
                ZStack {
                    // New Chat is dimmed on an empty chat (AssistantTopBar).
                    ShellCircleButton(symbol: Theme.Icon.compose, label: String(localized: "New Chat [Quick Actions ea4b29]"), id: "shell-moving-new") {}
                        .opacity(max(0, 1 - p) * (model.assistantCurrent == nil ? 0.4 : 1))
                    ShellCircleButton(symbol: Theme.Icon.compose, label: String(localized: "New Session [Chats View 58e21b]"), id: "shell-moving-agents-new") {}
                        .opacity(max(0, 1 - abs(p - 1)))
                    ShellCircleButton(symbol: Theme.Icon.settings, label: String(localized: "messages.settings.button", defaultValue: "Messages Settings", comment: "Button opening Settings › Messages"), id: "shell-moving-feishu-settings") {}
                        .opacity(max(0, p - 1))
                }
            }
            .allowsHitTesting(false)
            .overlay(alignment: .top) {
                ShellSwitch(tab: .constant(ShellState.tab(for: pager.page))) { EmptyView() } workMenu: { EmptyView() }
                    .environment(\.shellPillFollowsStrip, true)
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.top, Theme.Space.xxs)
            .shellTopBarScaled()
            .background(alignment: .top) {
                BarFog(solid: AssistantTopBar.fogSolid, fade: AssistantTopBar.fade)
                    .opacity(max(0, 1 - p))
                    .allowsHitTesting(false)
            }
            .accessibilityHidden(true)
        }
    }

    /// The side rail while the strip moves (iPhone Duo): still in its column, the pill gliding down the switch with the
    /// strip and the action crossfading, as the top bar above.
    private func movingRail(_ edge: HorizontalEdge) -> some View {
        let p = Double(min(CGFloat(pager.pageCount - 1), max(0, pager.position)))
        return ShellSideRail(edge: edge) {
            Group {
                ShellPersonaButton(id: "shell-moving-sidebar") {}
                ZStack {
                    ShellCircleButton(symbol: Theme.Icon.compose, label: String(localized: "New Chat [Quick Actions ea4b29]"), id: "shell-moving-new") {}
                        .opacity(max(0, 1 - p) * (model.assistantCurrent == nil ? 0.4 : 1))
                    ShellCircleButton(symbol: Theme.Icon.compose, label: String(localized: "New Session [Chats View 58e21b]"), id: "shell-moving-agents-new") {}
                        .opacity(max(0, 1 - abs(p - 1)))
                    // Messages' slot is the system's search; Lark Settings is at the column's top there (#9837).
                }
            }
            .allowsHitTesting(false)
        } switcher: {
            ShellSwitch(tab: .constant(ShellState.tab(for: pager.page)), axis: .vertical) { EmptyView() } workMenu: { EmptyView() }
                .environment(\.shellPillFollowsStrip, true)
        }
        .shellTopBarScaled()
        .accessibilityHidden(true)
    }
}

/// The bar with this phone's pins in it (#24480's third batch). A view of its own: the pins are More's cards, whose
/// counts change with the stores, and reading them here keeps that from laying `ShellView` out again.
private struct TabBarHost: View {
    let shell: ShellState
    let items: [ShellTabBar.Item]
    let chosen: ShellTabBar.Item?
    let moreWaits: Bool
    @Environment(AppModel.self) private var model

    var body: some View {
        let pins = TabPins.shown(model: model).map {
            ShellTabBar.Pin(id: $0.id, title: $0.title, symbol: $0.symbol, count: $0.needs ? $0.count : 0)
        }
        ShellTabBar(items: items, chosen: chosen, moreWaits: moreWaits, pins: pins, chosenPin: shell.pinShown,
                    selectPin: { shell.showPin($0) }, unpin: { TabPins.unpin($0, model: model) }) { item in
            switch item {
            case .agents:
                // Chosen again over a page its stack pushed (an Agent's chat, #26673): back to the list, as a tab bar
                // does. From another place it brings the Agents page back as it was, the chat still on it.
                if shell.page == 1, !shell.moreShown, shell.pinShown == nil, !shell.workAtRoot {
                    model.selectHomeTab(.chats)
                }
                shell.leaveMore()
                shell.select(1)
            case .assistant: shell.leaveMore(); shell.select(0)
            case .messages: shell.leaveMore(); shell.select(2)
            case .more: shell.showMore()
            }
        }
    }
}

/// A pin's page, from its card (`PinnedPlace`): resolved here, so the shell only ever holds the pin's key.
private struct PinnedPlaceHost: View {
    let key: String
    @Environment(AppModel.self) private var model

    var body: some View {
        if let card = TabPins.shown(model: model).first(where: { $0.id == key }) {
            PinnedPlace(card: card)
        }
    }
}
