#if os(iOS)
import PersonaModuleAPI
import PersonaWire
#endif
import SwiftUI

/// The Assistant stack's conversation-selection rules, pure so every launch and reconnect case can be tested.
nonisolated enum AssistantCurrentNavigation {
    /// An automatic nil-to-main selection leaves every page already pushed over the conversation alone.
    static func keepsPushedPages(old: SessionKey?, new: SessionKey?, main: SessionKey?) -> Bool {
        old == nil && new != nil && new == main
    }

    /// A real hub-group change clears pages belonging to the old hub; initial pairing and reconnects do not.
    static func clearsPushedPages(oldHub: String?, newHub: String?) -> Bool {
        oldHub != nil && newHub != nil && oldHub != newHub
    }
}

/// Registers the Assistant stack's pushed destinations as a concrete `ViewModifier` so `AssistantView` stays flat
/// without wrapping its root in `AnyView`.
struct AssistantRootDestinationsModifier<HealthPage: View, SpacePage: View, SidebarPage: View>: ViewModifier {
    #if os(iOS)
    var directionChat: Binding<SessionKey?>
    #endif
    @Binding var showKnowledge: Bool
    @Binding var showRecordings: Bool
    @Binding var showRoutines: Bool
    @Binding var showTodos: Bool
    @Binding var openedExtension: ExtensionNavRoute?
    @Binding var showHealth: Bool
    @Binding var openedSpace: DomainSpacePage?
    @Binding var path: NavigationPath
    var navPath: Binding<NavigationPath>
    var placesByValue: Bool
    var embedded: Bool
    var enablesClassicAgentDestinations: Bool
    var inboxChatPush: ((InboxChatRoute) -> Void)?
    @ViewBuilder var healthPage: () -> HealthPage
    @ViewBuilder var spacePage: (DomainSpacePage) -> SpacePage
    @ViewBuilder var sidebarPage: (SidebarRoute) -> SidebarPage

    func body(content: Content) -> some View {
        content
            #if os(iOS)
            .pushedAgentChat(directionChat)
            #endif
            .navigationDestination(isPresented: $showKnowledge) { KnowledgeView() }
            .navigationDestination(isPresented: $showRecordings) { RecordingsPage() }
            .navigationDestination(isPresented: $showRoutines) { AssistantRoutinesView() }
            .navigationDestination(isPresented: $showTodos) {
                #if os(iOS)
                TodosPlacePage(openDetail: { navPath.wrappedValue.append($0) }) // V1 where the hub sends the view (#10465)
                #else
                TodosView(openDetail: { navPath.wrappedValue.append($0) })
                #endif
            }
            .navigationDestination(item: $openedExtension) { ExtensionNavPage(route: $0) }
            // A destination does not get what the stack's root was given in a split (iPad): the page's chats are pushed
            // over it only with the push passed here, as the Inbox's pages get it, never opened as a sidebar pick (3.5).
            .navigationDestination(for: DirectionPageRoute.self) {
                DirectionPage(id: $0.id)
                    .modifier(InboxDestinationEnvironment(chat: inboxChatPush, openFeishu: { navPath.wrappedValue.append($0) }))
            }
            .navigationDestination(for: HubLinkSheet.self) { $0.destination.environment(\.detailPushed, true) }
            .navigationDestination(isPresented: $showHealth) { healthPage() }
            .navigationDestination(item: $openedSpace) { spacePage($0) }
            .modifier(ShellDestinations(path: $path, enabled: placesByValue && !embedded, inboxChat: inboxChatPush))
            .modifier(AgentRouteDestinations(
                path: $path,
                enabled: enablesClassicAgentDestinations,
                style: .plain,
                includesAssistantProfile: true
            ))
            #if os(iOS)
            .modifier(SidebarRouteDestinations(enabled: embedded, page: sidebarPage))
            #endif
    }
}

/// Observes `TaskNavigationRouter` for task-detail and full-screen agent drill-downs without waking `AssistantView`
/// on unrelated `TasksStore` updates (P5).
struct AssistantTaskRoutesModifier: ViewModifier {
    var navPath: Binding<NavigationPath>
    var taskDetailByValue: Bool
    var leaving: Bool
    var foldNav: FoldNavigationState?
    var builtTree: BuiltTree?
    var shownTree: ShownTree?

    func body(content: Content) -> some View {
        let router = TaskNavigationRouter.shared
        // Observe the dedicated navigation router instead of TasksStore so feed/data changes do not wake routing (P5).
        let observedTasks = (fullAgent: router.fullAgent, hasDetail: taskDetailByValue && router.hasPendingDetail)
        return content
            // A task's card in the conversation, or Full Screen in an agent's sheet (TaskNavigationRouter.expand): its
            // page pushed here, a drill-down from the conversation in every layout (#9971). In the Sidebar layout too it
            // is pushed, not made a root (a root is what the sidebar picks, #8359): it has Back to the conversation, and
            // the sidebar's selection stays on the conversation.
            .onChange(of: observedTasks.fullAgent, initial: true) { _, _ in
                guard let key = router.takeFullAgent() else { return }
                navPath.wrappedValue.append(key)
                if !leaving {
                    foldNav?.recordAssistantAgent(key: key, manager: nil, depth: navPath.wrappedValue.count,
                                                  tree: builtTree, shown: shownTree)
                }
            }
            // A task's detail asked for (a "Sent to" line, a card's task, a dispatch link): in the Sidebar layout's page a
            // value on its path, so it belongs to the root it was opened on (#13156). Pushed by view from the conversation
            // (`detailPresentation`), a pick in the sidebar replaced the root under it and the page stayed in front.
            .onChange(of: observedTasks.hasDetail, initial: true) { _, asked in
                guard asked, let route = router.takeDetail() else { return }
                navPath.wrappedValue.append(route)
            }
            .environment(\.taskDetailByValue, taskDetailByValue)
    }
}

/// Observes shell/sidebar/direction/space requests and current-conversation selection changes as a concrete `ViewModifier`.
struct AssistantRequestRoutesModifier: ViewModifier {
    @Environment(AppModel.self) private var model
    var shell: ShellState?
    #if os(iOS)
    var padRouter: PadRouter?
    #endif
    var request: (page: ShellPage, serial: Int)?
    var sidebarDirectionAgent: SessionKey?
    var pendingActive: Bool
    var atRoot: Bool
    @Binding var places: ShellPlaces
    @Binding var handledRequest: Int
    #if os(iOS)
    @Binding var handledDirectionTodo: Int
    @Binding var handledDirectionTaskAgent: Int
    #endif
    @Binding var handledSpaceStart: Int
    @Binding var directionLanding: SessionKey?
    var onShow: (ShellPage?) -> Void
    var onOpenSidebarDirectionAgent: (SessionKey) -> Void
    #if os(iOS)
    var onOpenSidebarDirectionTodo: (String, String?) -> Void
    var onOpenSidebarDirectionTaskAgent: (PadRouter.DirectionTaskAgentRequest) -> Void
    #endif
    var onResend: (FailedStart.Message?) -> Void
    var onStartInSpace: (String, [ImagePayload], String?) -> Void
    var onLeavePlace: () -> Void
    var onOpenDirectionPage: (DirectionPages.Ask) -> Void

    func body(content: Content) -> some View {
        content
            // On appear too (a cold launch onto Inbox asks before this page exists), but each request once: the root
            // appears again after every pop, and replaying the last request pushed the inbox right back.
            .onChange(of: request?.serial, initial: true) { _, serial in
                guard let serial, serial > handledRequest else { return }
                handledRequest = serial
                onShow(request?.page)
            }
            .onChange(of: sidebarDirectionAgent, initial: true) { _, key in
                guard let key else { return }
                shell?.sidebarDirectionAgent = nil
                #if os(iOS)
                padRouter?.sidebarDirectionAgent = nil
                #endif
                onOpenSidebarDirectionAgent(key)
            }
            #if os(iOS)
            .onChange(of: padRouter?.directionTodoRequest?.serial, initial: true) { _, serial in
                guard let serial, serial > handledDirectionTodo, let req = padRouter?.directionTodoRequest else { return }
                handledDirectionTodo = serial
                onOpenSidebarDirectionTodo(req.todoID, req.directionID)
            }
            .onChange(of: padRouter?.directionTaskAgentRequest?.serial, initial: true) { _, serial in
                guard let serial, serial > handledDirectionTaskAgent, let req = padRouter?.directionTaskAgentRequest else { return }
                handledDirectionTaskAgent = serial
                onOpenSidebarDirectionTaskAgent(req)
            }
            #endif
            // A space's own place (Health's, #24916) handed its first message over: the start, the message coming and
            // a failure all belong here. Each ask once, as the requests above.
            .onChange(of: shell?.spaceStart?.serial) { _, serial in
                guard let serial, serial > handledSpaceStart, let ask = shell?.spaceStart?.ask else { return }
                handledSpaceStart = serial
                if let again = ask.resending {
                    onResend(again)
                } else {
                    onStartInSpace(ask.text, ask.images, ask.space)
                }
            }
            // A space's place holds its composer while a start runs, as this page holds its own.
            .onChange(of: pendingActive, initial: true) { _, running in shell?.starting = running }
            .onChange(of: atRoot, initial: true) { _, root in
                shell?.chatAtRoot = root
                // Back out of a place by the user: it starts at its root next time.
                if root { places.backedOut() }
            }
            // Opening a conversation from the profile (a run, a follow-up) shows it: back to the root. So does Ask Persona
            // from the knowledge base, even when its conversation is the one already open.
            // A start error belongs to the home page it failed on: another conversation (from any menu, the Mac's
            // ⇧⌘N, a quick action) leaves it behind.
            .onChange(of: model.assistantCurrent) { old, new in
                // The app picking the main conversation by itself once the hub answers (none was open) is not the user
                // opening one: any page already pushed at launch stays. User-driven changes leave the conversation but
                // keep the place's stack for a later return (`ShellPlaces`).
                if let landing = directionLanding, landing == new {
                    directionLanding = nil
                    return // a direction's page was put over it already (`openDirectionPage`)
                }
                if AssistantCurrentNavigation.keepsPushedPages(old: old, new: new, main: model.assistantMain) { return }
                onLeavePlace()
            }
            // A direction's page, from its sidebar row's All › or its leader conversation's title menu (#11516).
            .onChange(of: DirectionPages.shared.ask?.serial, initial: true) { _, serial in
                guard let serial, let ask = DirectionPages.shared.take(serial) else { return }
                onOpenDirectionPage(ask)
            }
    }
}

/// Observes hub/manager switches, hidden navigation pages, sidebar reveals, and fold-navigation tracking.
struct AssistantNavigationRoutesModifier: ViewModifier {
    @Environment(AppModel.self) private var model
    var embedded: Bool
    #if os(iOS)
    var unified: UnifiedSidebar?
    #endif
    var places: ShellPlaces
    @Binding var showTodos: Bool
    @Binding var showRoutines: Bool
    @Binding var pending: PendingStart?
    var activeDrawer: AssistantDrawer
    var activeFoldPlace: ShellPage?
    var agentNavigationDepth: Int
    #if os(iOS)
    var directionChat: SessionKey?
    #endif
    var leaving: Bool
    var foldNav: FoldNavigationState?
    var builtTree: BuiltTree?
    var shownTree: ShownTree?
    var onClearEffort: () -> Void
    var onResetStarterPicks: () -> Void
    var onForgetPlaces: () -> Void
    var onLeavePlace: () -> Void
    var onRestoreFoldNavigation: () -> Void

    func body(content: Content) -> some View {
        content
            .onChange(of: model.hub?.group) { old, new in
                if old != new {
                    onClearEffort()
                    model.forgetMainClear()
                }
                // A pushed inbox and its items belong to the old hub. Initial pairing (nil → a group) and reconnects stay.
                if AssistantCurrentNavigation.clearsPushedPages(oldHub: old, newHub: new) { onForgetPlaces() }
            }
            #if os(iOS)
            .onChange(of: model.hiddenNavigationPages) { _, hidden in
                let current = embedded ? unified?.shownPlace : places.current
                if let page = current?.navigationPage, hidden.contains(page) { onLeavePlace() }
                if hidden.contains(.todos) { showTodos = false }
                if hidden.contains(.routines) { showRoutines = false }
            }
            #endif
            .onChange(of: model.assistantManagerID) {
                onResetStarterPicks()
                model.forgetMainClear() // the empty page belongs to the manager that was cleared
                // A first message still spinning up is the other assistant's: its conversation is listed there when it
                // starts (`start`), and this page shows the one switched to.
                pending = nil
            }
            // A conversation from the sidebar: the place in front is kept, the page switches under the drawer, then it closes.
            .onChange(of: model.assistantReveal) { onLeavePlace(); activeDrawer.close() }
            // Another assistant is current: a pushed page (the profile, scheduled tasks, memory…) read the one before and
            // would write to this one, so it closes.
            .onChange(of: model.assistantSwitches) { onForgetPlaces() }
            .onChange(of: activeFoldPlace) { _, page in
                if !leaving { foldNav?.recordPlace(page, tree: builtTree, shown: shownTree) }
            }
            .onChange(of: agentNavigationDepth) { _, depth in
                if !leaving { foldNav?.assistantPathDepthChanged(depth, tree: builtTree, shown: shownTree) }
            }
            #if os(iOS)
            .onChange(of: directionChat) { old, key in
                if let old, key == nil, !leaving {
                    foldNav?.dismissDirectionAgent(old, tree: builtTree, shown: shownTree)
                }
            }
            #endif
            .onAppear { onRestoreFoldNavigation() }
    }
}

/// DEBUG launch-argument navigation helpers (`-openAssistantPage`, `-openShellPage`, `-openAssistantSidebar`,
/// `-openDirection*`, `-showDrawerAutoDrag`), isolated in a concrete `ViewModifier` with zero Release overhead.
struct AssistantDebugRoutesModifier: ViewModifier {
    #if DEBUG
    @Environment(AppModel.self) private var model
    @Binding var showAvatars: Bool
    @Binding var showKnowledge: Bool
    @Binding var showTodos: Bool
    @Binding var showHealth: Bool
    var showRecordings: Bool
    var navPath: Binding<NavigationPath>
    var placesByValue: Bool
    var embedded: Bool
    #if os(iOS)
    var unified: UnifiedSidebar?
    #endif
    var activeDrawer: AssistantDrawer
    var onPresent: (SidebarRoute) -> Void
    var onShow: (ShellPage?) -> Void
    var onBackToRoot: () -> Void
    #if os(iOS)
    var onOpenSidebarDirectionTodo: (String, String?) -> Void
    var onOpenSidebarDirectionTaskAgent: (PadRouter.DirectionTaskAgentRequest) -> Void
    #endif
    #endif

    func body(content: Content) -> some View {
        #if DEBUG
        content
            // `-openAssistantPage profile|avatars|routines|runs|…` (with `-tab assistant`): the profile and its pages;
            // `-openAssistantSidebar YES` (or a fraction): the sidebar is out; `-showDrawerAutoDrag <rounds>`: scripted drags, measured
            // (`DrawerProbe`, with `-showDrawerProbe YES`).
            .navigationDestination(isPresented: $showAvatars) { PersonaGallery() }
            .task {
                let d = UserDefaults.standard
                let hasDirectionDebug = d.string(forKey: "openDirectionTodo") != nil
                    || d.string(forKey: "openDirectionTaskAgent") != nil
                    || d.string(forKey: "openDirectionPage") != nil
                guard d.string(forKey: "openAssistantPage") != nil || d.string(forKey: "openShellPage") != nil || hasDirectionDebug else { return }
                // With `-openAssistantManager <id>` the page first switches to that assistant, which closes pushed pages
                // (`assistantSwitches`), and a launch that never chose a conversation picks the main one once the hub
                // answers, which goes back to the root too: open them after those, and only wait for what will happen.
                var mainComing = d.object(forKey: "assistant.current") == nil
                if let id = d.string(forKey: "openAssistantManager") {
                    let switches = model.assistantSwitches
                    for _ in 0..<40 where model.currentAssistant?.id != id { try? await Task.sleep(for: .milliseconds(250)) }
                    if model.assistantSwitches != switches { mainComing = true }
                }
                if mainComing {
                    // Until a conversation is on screen, or the settings are read and there is no main conversation to pick.
                    for _ in 0..<20 where model.assistantCurrent == nil && !(model.assistantConfig != nil && model.assistantMain == nil) {
                        try? await Task.sleep(for: .milliseconds(250))
                    }
                }
                try? await Task.sleep(for: .milliseconds(300)) // after their own going back
                if d.string(forKey: "tab") != "settings" {
                    switch d.string(forKey: "openAssistantPage") {
                    case "avatars": showAvatars = true
                    case "knowledge": showKnowledge = true
                    case "todos": showTodos = true
                    case "health": showHealth = model.showsHealthDestination
                    // `-openAssistantPage space:<slug>`: that space's home; `space-new`: the new space form (screenshots).
                    case .some(let p) where p.hasPrefix("space:"): onPresent(.space(String(p.dropFirst("space:".count))))
                    case "space-new": onPresent(.newSpace)
                    case .some(let p) where p != "assistant":
                        #if os(iOS)
                        if embedded, unified != nil {
                            onShow(.profile)
                            if let sub = AssistantProfileRoute(debugPage: p) { navPath.wrappedValue.append(sub) }
                        } else {
                            var next = navPath.wrappedValue
                            if placesByValue { next.append(ShellRoute.profile) } else { next.append(AssistantProfileRootRoute()) }
                            if let sub = AssistantProfileRoute(debugPage: p) { next.append(sub) }
                            navPath.wrappedValue = next
                        }
                        #else
                        var next = navPath.wrappedValue
                        if placesByValue { next.append(ShellRoute.profile) } else { next.append(AssistantProfileRootRoute()) }
                        if let sub = AssistantProfileRoute(debugPage: p) { next.append(sub) }
                        navPath.wrappedValue = next
                        #endif
                    default: break
                    }
                }
                // `-openShellPage inbox|machines|routines|knowledge|profile` (the new shell): that page pushed.
                let atRoot = (navPath.wrappedValue.count, showRecordings)
                switch UserDefaults.standard.string(forKey: "openShellPage") {
                case "overview": onShow(.overview)
                case "inbox": onShow(.inbox)
                case "todos": onShow(.todos)
                case "machines": onShow(.machines)
                case "routines": onShow(.routines)
                case "knowledge": onShow(.knowledge)
                case "profile": onShow(.profile)
                case "health": onBackToRoot(); showHealth = model.showsHealthDestination // the page itself, for its screenshots
                case "recordings": onShow(.recordings)
                // the former Notifications page: the Inbox's History tab (#22964)
                case "notifications": model.inboxHistory = InboxHistoryRequest(focus: nil); onShow(.inbox)
                default: break
                }
                #if os(iOS)
                if let dirID = d.string(forKey: "openDirectionPage"), !dirID.isEmpty {
                    for _ in 0..<24 where model.directionTree?.leader(dirID) == nil {
                        try? await Task.sleep(for: .milliseconds(250))
                    }
                    let lead = model.assistantConversations.first(where: { $0.sessionID == dirID })?.key
                        ?? model.assistantMain
                    if let lead {
                        DirectionPages.shared.open(dirID, over: lead, fromSidebar: true)
                    }
                } else if let todoID = d.string(forKey: "openDirectionTodo"), !todoID.isEmpty {
                    for _ in 0..<24 where TodoStore.shared.todo(id: todoID) == nil {
                        try? await Task.sleep(for: .milliseconds(250))
                    }
                    let dirID = model.directionTree?.leaders.first(where: { $0.tasks.contains(where: { $0.id == todoID }) })?.id
                    onOpenSidebarDirectionTodo(todoID, dirID)
                } else if let agentSpec = d.string(forKey: "openDirectionTaskAgent"), !agentSpec.isEmpty {
                    for _ in 0..<24 where model.directionTree?.leaders.isEmpty != false {
                        try? await Task.sleep(for: .milliseconds(250))
                    }
                    let parts = agentSpec.split(separator: "/", maxSplits: 1).map(String.init)
                    if parts.count == 2 {
                        let key = model.inHub(SessionKey(machineID: parts[0], sessionID: parts[1]))
                        let match = model.directionTree?.leaders.lazy.compactMap { dir -> (String, DirectionTree.TaskNode)? in
                            dir.tasks.first(where: { $0.agents.contains(where: { $0.machineID == parts[0] && $0.sessionID == parts[1] }) })
                                .map { (dir.id, $0) }
                        }.first
                        let req = PadRouter.DirectionTaskAgentRequest(
                            key: key,
                            todoID: match?.1.id ?? "",
                            todoTitle: match?.1.displayTitle ?? "",
                            directionID: match?.0,
                            serial: 1
                        )
                        onOpenSidebarDirectionTaskAgent(req)
                    }
                }
                #endif
                // A conversation picked after the push (a launch with `-openChatsFresh` reads it from the hub, late on a
                // busy Mac) goes back to the root and takes Recordings with it: pushed again while that can happen. Only
                // where the push shows in this stack's state (the sidebar layout picks a root instead).
                if UserDefaults.standard.string(forKey: "openShellPage") == "recordings",
                   (navPath.wrappedValue.count, showRecordings) != atRoot {
                    for _ in 0..<10 {
                        try? await Task.sleep(for: .milliseconds(500))
                        if (navPath.wrappedValue.count, showRecordings) == atRoot { onShow(.recordings) }
                    }
                }
            }
            .onAppear {
                // `-openAssistantSidebar 0.5`: held part way out, as a drag leaves it (screenshots of its corners).
                let sidebarAt = UserDefaults.standard.double(forKey: "openAssistantSidebar")
                if sidebarAt > 0 { activeDrawer.progress = min(sidebarAt, 1) }
                else if UserDefaults.standard.bool(forKey: "openAssistantSidebar") { activeDrawer.progress = 1 }
                #if os(iOS)
                let rounds = UserDefaults.standard.integer(forKey: "showDrawerAutoDrag")
                if rounds > 0 { Task { await DrawerAutoDrag(drawer: activeDrawer).run(rounds: rounds) } }
                #endif
            }
        #else
        content
        #endif
    }
}
