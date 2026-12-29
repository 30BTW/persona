import BeautifulUI
import PersonaModuleAPI
import PersonaWire
import SwiftUI

// MARK: ChatsView navigation, search, and lifecycle helpers

extension ChatsView {
    /// `path` became empty, or not (`listColumnProbes`).
    func backAtList(_ atList: Bool) {
        // Back at the list: the field shows what the results are for again (set it anew, the field is empty).
        guard atList, let q = searchedBeforePush else { return }
        searchedBeforePush = nil
        query = ""
        DispatchQueue.main.async { query = q }
    }

    /// New Session's sheet started an agent: the sheet closes and that agent's chat opens (`listColumnBar`).
    func newSessionStarted(_ session: Session) {
        showNew = false
        openFromList(session.key)
    }

    /// The stack's path changed to `p` (`listColumnFollowing`).
    func stackPathChanged(to p: NavigationPath) {
        #if os(iOS)
        // The Sidebar layout on a phone: what the drawer's list opened is in front, the drawer goes (#6332).
        if let unified, widthClass != .regular, !p.isEmpty { unified.drawer.close() }
        #endif
        spaceAt = spaceAt.filter { $0.key < p.count }
        // Back at the list: next launch starts here. Not the Persona tab's page (#4206): its path is Persona's.
        if p.isEmpty, !agentsRootInFront, !leaving, takesAgents { model.rememberAgentVisit(nil); model.chatSwitched = [:] }
    }

    /// The sidebar picked another root, or none (`listColumnFollowing`).
    func sidebarRootPicked(_ root: SidebarPageRoot?) {
        guard let root else { return }
        #if os(iOS)
        // A phone's drawer: the page under it was replaced, the drawer goes (#6332).
        if let unified, widthClass != .regular, root.value != nil { unified.drawer.close() }
        if !leaving, unified?.part == .whole {
            foldNav?.recordSidebarAgent(root.value?.base as? SessionKey, tree: builtTree, shown: shownTree)
        }
        #endif
        // Back at the conversation or a place: no Agent's page in front, the next launch starts at the conversation.
        if path.isEmpty, !agentsRootInFront, !leaving, takesAgents { model.rememberAgentVisit(nil); model.chatSwitched = [:] }
    }

    /// An explicit Agents-tab selection asked for the list (`AppModel.agentsListReveal`, `listColumnFollowing`).
    func revealAgentsList(_ request: Int) {
        // The Sidebar layout: Agents is a part of the sidebar, not a page: choosing it shows that part, and
        // the page beside it stays (#6332). The Persona tab's page leaves it to the Agents tab's (#4206), which
        // goes back to its list as the Separate layout's did.
        if unified?.part == .persona { return }
        if let unified, unified.part == .whole {
            #if os(iOS)
            if widthClass != .regular { unified.drawer.open() } // on a phone the sidebar is the drawer
            #endif
            unified.scrollToAgents?()
            return
        }
        let previousPath = path
        let previousRoot = unified?.root
        stackStill.whenStill {
            // A newer targeted open wins, even if the stable-stack opener already consumed it (with roots, an
            // Agent picked meanwhile changes the root, not the path).
            guard !leaving, model.agentsNavigationRevision == request, path == previousPath, unified?.root == previousRoot,
                  model.openChat == nil, model.openPersonalAgent == nil else { return }
            spaceAt = [:]
            if rootsMode, let unified { unified.forget(path: $path) } else if !path.isEmpty { path = NavigationPath() }
        }
    }

    /// `model.openChat` changed, or is there as the list comes in (`listColumnOpening`).
    func openChatAsked() {
        // Not before the list is on screen: a push into a stack whose root has not appeared yet built the
        // chat three times (a TabView launch onto a chat, `-openSession` / a notification: items
        // read three times, `-openUploadDemo` uploading twice, #2061). The list's appearing opens it.
        if rootShown { takeOpenChat() }
    }

    /// `model.openPersonalAgent` changed (`listColumnOpening`).
    func openPersonalAgentAsked() {
        if rootShown { takeOpenPersonalAgent() } // held back as `openChat` is (above)
    }

    /// The list column appeared (`listColumnOpening`).
    func listAppeared() {
        if !rootShown {
            rootShown = true
            // Asked for before the list was there (above): a turn later, as the remembered chat below.
            if model.openChat != nil { DispatchQueue.main.async { takeOpenChat() } }
            if model.openPersonalAgent != nil { DispatchQueue.main.async { takeOpenPersonalAgent() } }
        }
        // A new tree (RootView swaps the shell and the tabs when the width class changes while the app is
        // active: iPhone Duo folded or opened; iOS's snapshots on the way to the background did it too
        // until #2836, 2026-11-04) starts at the list: open the chat that was open, as a launch does
        // (AppModel.init). Back at the list it is forgotten (rememberChat(nil) above). A turn later: the
        // split of the tree going away empties the paths as it goes, and a push made in the same update
        // did not show. The old tree's page, living on a moment, leaves it to this one (`leaving`).
        // Still the same chat a turn later: going back runs onAppear before onChange(path) forgets it (#1868).
        // Not over a personal agent's conversation asked for (#4519): that one is what the app came up for.
        if takesAgents, path.isEmpty, model.openChat == nil, model.openPersonalAgent == nil, model.selectedTab == .chats,
           (!rootsMode || unified?.root == .conversation),
           let v = model.agentVisit {
            let request = model.agentsNavigationRevision
            DispatchQueue.main.async {
                if path.isEmpty, model.openChat == nil, model.openPersonalAgent == nil,
                   model.selectedTab == .chats, (!rootsMode || unified?.root == .conversation),
                   model.agentsNavigationRevision == request,
                   model.agentVisit == v, !leaving {
                    model.openChat = SessionKey(path: v)
                }
            }
        }
        if model.debugShowNewChat { model.debugShowNewChat = false; newSession.wrappedValue = true }
        #if DEBUG
        // `-openMachinePage <machine id>` (with `-tab dev`): that machine's projects.
        if path.isEmpty, let m = UserDefaults.standard.string(forKey: "openMachinePage") { openFromList(MachineRoute(id: m)) }
        // `-openTerminalsPage all|<machine path>` (with `-tab dev`): Terminals (#4754), every computer's or one's.
        if path.isEmpty, let m = UserDefaults.standard.string(forKey: "openTerminalsPage") {
            openFromList(TerminalsRoute(machine: m == "all" ? nil : m))
        }
        // `-openMonitor all|<machine id>` (with `-tab dev`): Machines, or one machine's page.
        if path.isEmpty, let m = UserDefaults.standard.string(forKey: "openMonitor") {
            if m == "all" { openFromList(MachineListRoute(section: .computers)) } else { openFromList(MachineDetailRoute(id: m)) }
        }
        #endif
        if !machineFilter.isEmpty, !model.machines.isEmpty, model.machine(MachineRef(path: machineFilter)) == nil { machineFilter = "" }
    }

    /// Another assistant is current, and the list is its agents now: a computer picked in the menu that is
    /// not one of its own would leave the list empty, and what was pushed from the list (a chat, a space, a
    /// computer) is the assistant before's (`listColumnOpening`).
    func assistantSwitched() {
        if !machineFilter.isEmpty, !model.scopedMachines(inFront: false).contains(where: { $0.ref.path == machineFilter }) { machineFilter = "" }
        // The Agents tab's root was the assistant before's too (the other pages forget theirs in `AssistantView`),
        // unless it is one of this assistant's: a chat asked for at launch is opened before the demo or the paired
        // assistant is set, and the first switch took it away again.
        if rootsMode, unified?.part == .agents, let unified {
            if !rootIsCurrentAssistants(unified.root) { unified.forget(path: $path, keepingAsked: true) }
        } else if !path.isEmpty { path = NavigationPath() }
    }

    /// The chat asked for from outside the list (a notification, a launch onto it): open, and the request taken.
    /// Not while the stack is still moving (a back swipe under the finger or let go, a pop or push on its way): set then,
    /// the path and the stack fell apart, the stack left with a page of nothing over the list under the shell's bar,
    /// which shows at the root only (#1941, AgentsPushPopRaceTests). Once it is still, at once.
    func takeOpenChat() {
        guard model.openChat != nil, takesAgents else { return }
        stackStill.whenStill { pushOpenChat() }
    }

    func pushOpenChat() {
        guard let key = model.openChat, !leaving else { return }
        spaceAt = [:] // the chat is the first page now, no space page under anything (as `openFromList`)
        if rootsMode, let unified {
            unified.select(.page(AnyHashable(key)), path: $path)
            unified.askedFromOutside = .page(AnyHashable(key)) // what the app came up for: kept through an assistant switch
        } else {
            listPushPath.wrappedValue = NavigationPath([key])
        }
        #if DEBUG
        // `-openOverSpace YES` with `-openSession`: the chat on its space's page, a page under it (its ‹, #1337).
        if UserDefaults.standard.bool(forKey: "openOverSpace") {
            Task {
                try? await Task.sleep(for: .seconds(3)) // the session list may not be in yet
                guard let space = model.session(key)?.spaceKey else { return }
                var under = NavigationPath()
                under.append(SpaceRoute(id: space))
                under.append(key)
                path = under
                spaceAt = [0: space]
            }
        }
        #endif
        model.openChat = nil
    }

    /// A tap on the field in the list's row: the floating field takes its place and the keyboard, then comes up into
    /// the bar's row (`riseSearch`): the first keyboard of a launch takes a moment to load, and an animation started
    /// before it jumped by what that moment would have shown. Never stuck below if the keyboard does not come.
    func beginSearch() {
        guard !searching, !header.floating else { return }
        header.measureListTop()
        #if DEBUG
        SearchTrace.shared.note("begin listTop=\(header.listTop) scrolled=\(header.scrolled)")
        #endif
        header.motion = 0
        header.rising = true
        let start = header.startSearch()
        DispatchQueue.main.asyncAfter(deadline: .now() + 1) { riseSearch(start) } // no keyboard came
    }

    /// The floating field has the keyboard: up into the bar's row.
    func riseSearch(_ start: UUID?) {
        let listInFront = path.isEmpty && ownsTop && !leaving && model.selectedTabNow == .chats
        guard !searching, header.completeSearchStart(start, listInFront: listInFront) else { return }
        var still = Transaction()
        still.disablesAnimations = true
        withTransaction(still) { searching = true }
        // Laid out for searching once the list has slid up with it (`ListShift.arrived`).
        header.rising = true
        withAnimation(Theme.Motion.state) { header.up = true }
    }

    /// 「取消」: the whole list again, at once (results and list drawn together ghosted), from its top with the field out;
    /// the field goes back down into the row, the shell's bar fading back as it goes.
    func endSearch() {
        var still = Transaction()
        still.disablesAnimations = true
        withTransaction(still) { query = "" }
        if header.cancelPendingSearch() { return }
        // Laid out at rest again, drawn where it is (shifted up by the difference), then down with the field.
        header.setCompact(false)
        // A turn later, once the whole list is in and laid out again.
        DispatchQueue.main.async {
            header.showField()
            header.measureListTop()
            #if DEBUG
            SearchTrace.shared.note("end listTop=\(header.listTop) scrolled=\(header.scrolled)")
            #endif
            withTransaction(still) { searching = false }
            withAnimation(Theme.Motion.state) { header.up = false } completion: { if !searching { header.floating = false } }
        }
    }

    /// A space page from a page already open (a chat's Space menu): on top of it.
    func pushSpace(_ id: String) {
        path.append(SpaceRoute(id: id))
        spaceAt[path.count - 1] = id
    }

    /// Something opened from here (a new chat, a debug page): it replaces the detail column, or pushes onto the list.
    func openFromList(_ value: some Hashable) {
        if rootsMode, let unified {
            // The page's root (#8359): replaced, not pushed. A space at the root is under index -1 (`openSpace`).
            spaceAt = (value as? SpaceRoute).map { [-1: $0.id] } ?? [:]
            unified.select(.page(AnyHashable(value)), path: $path)
            return
        }
        spaceAt = (value as? SpaceRoute).map { [0: $0.id] } ?? [:]
        path = NavigationPath([value])
    }

    /// The Sidebar layout's root is something the Agents list opened (an Agent's chat, a space…), not the conversation
    /// or a place (#8359).
    /// The Agents tab's root may stay with the assistant in front: nothing picked, an Agent's chat on one of its computers,
    /// or one not known yet (asked for at launch, before the session list is in): only a root known to be another
    /// assistant's goes.
    func rootIsCurrentAssistants(_ root: SidebarPageRoot) -> Bool {
        guard let value = root.value else { return true }
        guard let key = value.base as? SessionKey else { return false }
        guard let session = model.session(key) else { return true }
        let machines = model.scopedMachines(inFront: false)
        return machines.isEmpty || machines.contains { $0.ref == session.machineRef }
    }

    var agentsRootInFront: Bool {
        guard rootsMode, let root = unified?.root else { return false }
        return root.value != nil && root.place == nil
    }

    /// A personal agent's conversation asked for from outside (a Spotlight result, #4519): once the stack is still, as
    /// `takeOpenChat`.
    func takeOpenPersonalAgent() {
        guard model.openPersonalAgent != nil, takesAgents else { return }
        stackStill.whenStill { pushOpenPersonalAgent() }
    }

    /// Over the personal agents list, as a tap there opens it: its ‹ goes back to that list. Through `pushing`, so an
    /// open search closes first. The chat the path held is forgotten: the path does not pass through empty on the way,
    /// and a rebuilt list or the next launch would bring that chat back over this conversation.
    func pushOpenPersonalAgent() {
        guard let session = model.openPersonalAgent, !leaving else { return }
        model.rememberAgentVisit(nil)
        spaceAt = [:]
        if rootsMode, let unified {
            // The Bots page is the root (#8359), the conversation pushed on it: its ‹ goes back to that list.
            unified.select(.page(AnyHashable(PersonalAgentsRoute())), path: $path)
            var t = Transaction()
            t.disablesAnimations = true
            withTransaction(t) { path = NavigationPath([session]) }
            model.openPersonalAgent = nil
            return
        }
        var under = NavigationPath()
        under.append(PersonalAgentsRoute())
        under.append(session)
        pushing.wrappedValue = under
        model.openPersonalAgent = nil
    }
}

// MARK: QuickFilterBar

/// All / Needs You / Unread / Working under the search field, each with its count; one tap switches.
/// When the Labs `agents_highlights` toggle is on, Highlights sits at the leading position (#18803, #18885).
struct QuickFilterBar: View, Equatable {
    nonisolated let selection: AgentFilter
    nonisolated let counts: [AgentFilter: Int]
    /// The hub counts the whole transport collection, including assistants, not the exact visible Agents membership.
    nonisolated var countsUnknown = false
    nonisolated var pageAligned = false
    nonisolated var highlightsOffered = false
    nonisolated var highlightsSelected = false
    var choose: (AgentFilter) -> Void
    var chooseHighlights: () -> Void = {}

    nonisolated static func == (a: Self, b: Self) -> Bool {
        a.selection == b.selection && a.counts == b.counts && a.countsUnknown == b.countsUnknown &&
            a.pageAligned == b.pageAligned && a.highlightsOffered == b.highlightsOffered &&
            a.highlightsSelected == b.highlightsSelected
    }

    /// iOS uses the owner-requested scrolling capsule. Other platforms retain their existing controls.
    /// The strip clears vertical content margins so navigation chrome cannot inset its content below search.
    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("QuickFilterBar")
        #endif
        #if os(iOS)
        Group {
            if pageAligned {
                capsule.modifier(AgentsFieldPlace())
            } else {
                capsule.padding(.horizontal, Theme.Space.page)
            }
        }
        .padding(.vertical, Theme.Space.sm)
        #else
        chipsBar
        #endif
    }

    #if os(iOS)
    private var capsuleItems: [CapsuleFilterItemData] {
        var items = availableFilters.map {
            CapsuleFilterItemData(id: $0.rawValue, title: $0.title, count: counts[$0], tone: $0.tone, symbol: $0.symbol)
        }
        if highlightsOffered {
            items.insert(CapsuleFilterItemData(id: AgentHighlightsTab.id, title: AgentHighlightsTab.title,
                                               count: nil, tone: nil, symbol: Theme.Icon.highlights), at: 0)
        }
        return items
    }

    private var capsule: some View {
        CapsuleFilterBar(items: capsuleItems,
                         selection: highlightsSelected ? AgentHighlightsTab.id : selection.rawValue,
                         choose: { id in
                             if id == AgentHighlightsTab.id {
                                 if !highlightsSelected { chooseHighlights() }
                             } else if let filter = AgentFilter(rawValue: id), highlightsSelected || filter != selection {
                                 choose(filter)
                             }
                         },
                         showsTrailing: !highlightsSelected) {
            // In a view graph of its own: the list's updates replaced the open menu and scrolled it to its top (#10738).
            MenuIsland(content: AgentsGroupingMenu(iconOnly: true))
        }
    }
    #endif

    private var chipsBar: some View {
        // Each candidate measured once (`MeasuredOnce`): the row's graph asks for its size again on every frame the page
        // slides, and `ViewThatFits` measured all of them, every chip's text, each time (#5438).
        StyleAdaptiveView {
            ViewThatFits(in: .horizontal) {
                MeasuredOnce { HStack(spacing: Theme.Space.xs) { chips } }
                MeasuredOnce { FlowLayoutRow(spacing: Theme.Space.xs, lineSpacing: Theme.Space.sm) { chips } }
            }
        } plain: {
            ViewThatFits(in: .horizontal) {
                MeasuredOnce { HStack(spacing: Theme.Space.s) { plainChips(padding: Theme.Space.m) } }
                MeasuredOnce { HStack(spacing: Theme.Space.sm) { plainChips(padding: Theme.Space.s) } }
                MeasuredOnce { FlowLayoutRow(spacing: Theme.Space.sm, lineSpacing: Theme.Space.s) { plainChips(padding: Theme.Space.s) } }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, Theme.Space.page)
        .padding(.vertical, Theme.Space.sm)
    }

    /// All, and the states that have agents right now; the chosen one stays while it empties, so it can be left.
    var availableFilters: [AgentFilter] {
        AgentFilter.allCases.filter { countsUnknown || $0 == .all || (!highlightsSelected && $0 == selection) || (counts[$0] ?? 0) > 0 }
    }
    private var shown: [AgentFilter] { availableFilters }

    /// Persona' own chips: the state's dot, the name and the count on a tinted capsule.
    @ViewBuilder private func plainChips(padding: CGFloat) -> some View {
        quickFilterHighlightsTrigger {
            let on = highlightsSelected
            let tint = Theme.accent
            HStack(spacing: Theme.Space.sm) {
                ThemedIcon(Theme.Icon.highlights).font(Theme.Font.label).foregroundStyle(on ? tint : Color.secondary)
                Text(AgentHighlightsTab.title)
            }
            .font(on ? Theme.Font.secondaryStrong : Theme.Font.secondaryMedium)
            .lineLimit(1)
            .fixedSize()
            .foregroundStyle(on ? tint : Color.primary)
            .padding(.horizontal, padding)
            .padding(.vertical, Theme.Space.s)
            .background(Capsule().fill(on ? tint.opacity(0.15) : Color.secondary.opacity(0.1)))
            .overlay(Capsule().strokeBorder(on ? tint.opacity(0.35) : .clear, lineWidth: 1))
            .contentShape(Capsule())
        }
        ForEach(shown) { f in
            let on = !highlightsSelected && f == selection
            let tone = f.tone
            let tint = tone?.text ?? Theme.accent
            quickFilterChoiceTrigger(f, on: on) {
                HStack(spacing: Theme.Space.sm) {
                    if let symbol = f.symbol, let tone {
                        ThemedIcon(symbol).font(Theme.Font.label).foregroundStyle(tone.dot)
                    } else if let tone {
                        Circle().fill(tone.dot).scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                    }
                    Text(f.title)
                    if let n = counts[f] {
                        Text("\(n)").monospacedDigit().foregroundStyle(on ? tint : Color.secondary)
                            .contentTransition(.numericText(value: Double(n)))
                    }
                }
                .font(on ? Theme.Font.secondaryStrong : Theme.Font.secondaryMedium)
                .lineLimit(1)
                .fixedSize()
                .foregroundStyle(on ? tint : Color.primary)
                .padding(.horizontal, padding)
                .padding(.vertical, Theme.Space.s)
                .background(Capsule().fill(on ? tint.opacity(0.15) : Color.secondary.opacity(0.1)))
                .overlay(Capsule().strokeBorder(on ? tint.opacity(0.35) : .clear, lineWidth: 1))
                .contentShape(Capsule())
            }
        }
    }

    /// BeautifulUI's filter chips: the state's dot, the name and the count; the chosen one is the raised capsule.
    @ViewBuilder private var chips: some View {
        if highlightsOffered {
            BUIFilterChip(AgentHighlightsTab.title, dot: nil, count: nil, isActive: highlightsSelected) {
                if !highlightsSelected { chooseHighlights() }
            }
            .accessibilityIdentifier("agents.filter." + AgentHighlightsTab.id)
            .accessibilityLabel(AgentHighlightsTab.title)
        }
        ForEach(shown) { f in
            let on = !highlightsSelected && f == selection
            BUIFilterChip(f.title, dot: f.tone?.dot, count: counts[f], isActive: on) { if !on { choose(f) } }
                .accessibilityIdentifier("agents.filter." + f.rawValue)
                .accessibilityLabel(counts[f].map { "\(f.title) \($0)" } ?? f.title)
        }
    }
}

// MARK: AgentsTopBar

/// The Agents page's top bar in the shell (docs/apple/ios.md「New shell」): the same face and switch as Assistant's, in the same places,
/// over the navigation bar (kept for its search field), New Session on the right; tapping the selected Agents opens the list's
/// options (Group By, Display, Machines…).
struct AgentsTopBar: View, Equatable {
    @Environment(AppModel.self) var model
    /// iPhone Duo's bars down the side: the bar is the side rail there (`ShellSideRail`).
    @Environment(\.shellRailEdge) private var railEdge
    let shell: ShellState
    var menuActions: AgentsListMenu.Actions
    var newSession: () -> Void // sets the page's state: the same each time

    /// The bar holds the list's options menu: built again with the page (a new `newSession` each time), an open menu
    /// went back to its top (see `ShellSwitch`).
    nonisolated static func == (a: Self, b: Self) -> Bool { a.shell === b.shell && a.menuActions === b.menuActions }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("AgentsTopBar")
        #endif
        @Bindable var model = model
        if let railEdge {
            ShellSideRail(edge: railEdge) {
                topBarDrawerTrigger
                topBarNewTrigger
            } switcher: {
                ShellSwitch(tab: $model.selectedTab, axis: .vertical) { EmptyView() } workMenu: {
                    AgentsListMenu(actions: menuActions, inline: true)
                }
            }
            .shellTopBarScaled()
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("agents-top-bar")
            .modifier(ShellBarAtRest(page: 1)) // ShellMovingBar stands in while the strip slides
        } else if shell.tabBar {
            // The Tab Bar layout (#24480): no switch, the places are along the foot. ⋯ and New Session stay.
            HStack(alignment: .top, spacing: Theme.Space.s) {
                topBarDrawerTrigger
                Spacer(minLength: 0)
                Menu { AgentsListMenu(actions: menuActions, inline: true) } label: {
                    ShellCircleLabel(symbol: Theme.Icon.more)
                }
                .menuStyle(.button)
                .buttonStyle(.plain)
                .accessibilityLabel(String(localized: "agents.options", defaultValue: "Display", comment: "The Agents list's options on the tab bar layout: grouping, what it shows, the computers"))
                .accessibilityIdentifier("agents-options")
                topBarNewTrigger
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.top, Theme.Space.xxs)
            .shellTopBarScaled()
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("agents-top-bar")
            .modifier(ShellBarAtRest(page: 1))
        } else {
            row($model.selectedTab)
        }
    }

    private func row(_ tab: Binding<AppTab>) -> some View {
        HStack(alignment: .top, spacing: Theme.Space.s) {
            topBarDrawerTrigger
            Spacer(minLength: 0)
            topBarNewTrigger
        }
        .overlay(alignment: .top) {
            ShellSwitch(tab: tab) { EmptyView() } workMenu: {
                AgentsListMenu(actions: menuActions, inline: true)
            }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.top, Theme.Space.xxs)
        .shellTopBarScaled()
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("agents-top-bar") // ShellSearchTests: nothing of it over the search field
        .modifier(ShellBarAtRest(page: 1)) // ShellMovingBar stands in while the strip slides
    }
}

// MARK: Rename alerts, FoldButton, SectionHeader, and SpaceMenuItems

extension View {
    /// The rename prompt for a space (a herdr workspace, a Tern session): one name.
    func renameSpaceAlert(_ group: Binding<SpaceGroup?>) -> some View { modifier(RenameSpaceAlert(group: group)) }
    /// The rename prompt for an agent: its herdr or Tern tab and its Claude session name.
    func renameSessionAlert(_ session: Binding<Session?>) -> some View { modifier(RenameSessionAlert(session: session)) }
}

struct RenameSpaceAlert: ViewModifier {
    @Environment(AppModel.self) var model
    @Binding var group: SpaceGroup?
    @State var name = ""

    func body(content: Content) -> some View {
        content
            .alert("Rename Space", isPresented: Binding(get: { group != nil }, set: { if !$0 { group = nil } })) {
                TextField(String(localized: "Space name"), text: $name)
                renameSpaceAlertActions
            } message: {
                if let note = SpaceRenameForm.note(group) { Text(note) }
            }
            .onChange(of: group?.id) { _, _ in name = group?.name ?? "" }
    }
}

struct RenameSessionAlert: ViewModifier {
    @Environment(AppModel.self) var model
    @Binding var session: Session?
    @State var tab = ""
    @State var title = ""

    var unified: Bool {
        guard let session else { return false }
        return SessionRenameForm.isUnified(session, preferHerdrTabName: model.prefersHerdrTabName(for: session))
    }

    func body(content: Content) -> some View {
        content
            .alert("Rename [Chats View 0d0cba]", isPresented: Binding(get: { session != nil }, set: { if !$0 { session = nil } })) {
                if unified {
                    TextField(SessionRenameForm.unifiedField, text: $tab)
                } else {
                    if let session, SessionRenameForm.showsTab(session) { TextField(SessionRenameForm.tabField(session), text: $tab) }
                    TextField(String(localized: "Session name"), text: $title)
                }
                renameSessionAlertActions
            } message: {
                if let session {
                    if unified {
                        Text(SessionRenameForm.unifiedNote(session))
                    } else if SessionRenameForm.showsTab(session) {
                        Text(SessionRenameForm.tabNote(session))
                    }
                }
            }
            .onChange(of: session?.id) { _, _ in
                tab = session?.slotName ?? ""
                title = session?.title ?? ""
            }
    }
}

/// A section header that folds its section: the header itself plus a chevron, spoken as "name, expanded / collapsed, …".
/// A finger's height whatever the header draws (#3753). Optional vertical padding stays inside the plain button's label so
/// the hit area covers the full height of the header cell (#13575).
struct FoldButton<Content: View, Accessory: View>: View {
    var title: String
    var folded: Bool
    var detail: String
    var identifier: String? = nil
    var topPadding: CGFloat = Theme.Space.flush
    var bottomPadding: CGFloat = Theme.Space.flush
    var action: () -> Void
    @ViewBuilder var label: Content
    @ViewBuilder var accessory: Accessory

    var body: some View {
        if Accessory.self == EmptyView.self {
            agentsFoldActionTrigger(action: action) {
                HStack(spacing: Theme.Space.sm) {
                    label
                    Spacer(minLength: 4)
                    FoldChevron(folded: folded)
                }
                .modifier(TouchHeight(alignment: .bottom))
                #if os(iOS)
                .padding(.top, topPadding)
                .padding(.bottom, bottomPadding)
                #endif
                .contentShape(.rect)
            }
            .modifier(FoldSpoken(title: title, folded: folded, detail: detail))
        } else {
            HStack(spacing: Theme.Space.sm) {
                agentsFoldActionTrigger(action: action) {
                    label
                        .modifier(TouchHeight(alignment: .bottom))
                        #if os(iOS)
                        .padding(.top, topPadding)
                        .padding(.bottom, bottomPadding)
                        #endif
                        .contentShape(.rect)
                }
                .modifier(FoldSpoken(title: title, folded: folded, detail: detail, identifier: identifier))
                accessory
                    #if os(iOS)
                    .padding(.top, topPadding)
                    .padding(.bottom, bottomPadding)
                    #endif
                agentsFoldActionTrigger(action: action) {
                    FoldChevron(folded: folded)
                        .tapTargetFrame(alignment: .bottomTrailing)
                        #if os(iOS)
                        .padding(.top, topPadding)
                        .padding(.bottom, bottomPadding)
                        #endif
                        .contentShape(.rect)
                }
                .accessibilityHidden(true)
            }
        }
    }
}

extension FoldButton where Accessory == EmptyView {
    init(title: String, folded: Bool, detail: String, topPadding: CGFloat = Theme.Space.flush,
         bottomPadding: CGFloat = Theme.Space.flush, action: @escaping () -> Void, @ViewBuilder label: () -> Content) {
        self.init(title: title, folded: folded, detail: detail, identifier: nil, topPadding: topPadding,
                  bottomPadding: bottomPadding, action: action, label: label, accessory: { EmptyView() })
    }
}

/// How a fold button is spoken: "name, expanded / collapsed, …", one button.
private struct FoldSpoken: ViewModifier {
    var title: String
    var folded: Bool
    var detail: String
    var identifier: String? = nil

    func body(content: Content) -> some View {
        let spoken = content
            .accessibilityElement(children: .ignore)
            .accessibilityLabel([title, folded ? String(localized: "Collapsed [Readiness Card ee6046]") : String(localized: "Expanded"), detail].filter { !$0.isEmpty }
                .joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label")))
            .accessibilityAddTraits(.isButton)
        if let identifier { spoken.accessibilityIdentifier(identifier) } else { spoken }
    }
}

struct SectionHeader: View {
    var title: String
    var count: Int?
    var tone: StatusTone
    var symbol: String? = nil
    @Environment(\.compactList) private var compact

    var body: some View {
        HStack(spacing: Theme.Space.sm) {
            if let symbol { ThemedIcon(symbol).foregroundStyle(tone.dot).accessibilityHidden(true) }
            if compact {
                Text(title).font(CompactList.sectionTitle).foregroundStyle(Color.primary).textCase(nil).lineLimit(1)
            } else {
                Text(title)
            }
            if let count { sectionCountPill(count) }
        }
    }
}

/// Pin / mute a space: the ⋯ on its header in Develop, the menu of its page, the long press on a folded row.
struct SpaceMenuItems: View {
    @Environment(AppModel.self) var model
    var group: SpaceGroup
    var rename: (() -> Void)? = nil
    var open: (() -> Void)? = nil
    var linkTodo: (() -> Void)? = nil

    var body: some View {
        spaceMenuActionItems
    }
}
