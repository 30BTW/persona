import PersonaKit
import PersonaWire
import PersonaExtensionWire
import SwiftUI

/// The bar and the tray open over it.
struct AssistantActionBar: View {
    var conversation: String
    /// The conversation's own session: its cards (Persona asking, an approval) wait in Needs You.
    var key: SessionKey? = nil
    /// The manager this conversation was opened for before its session is listed (`ChatView.itemManager`).
    var itemManager: String? = nil
    /// The conversation's model operating a Mac (#1343): its pill after the entries.
    var computer: ComputerActivity? = nil
    /// The pager over the composer (#12831): its To Decide entry comes first, and one of it and a tray shows at a time.
    var dock: QuestionDockState? = nil
    /// The conversation's own cards the pager holds (with its tasks' questions, read here).
    var dockOwn: [DockCard] = []
    /// Optional inline Steer / Queue toggle merged into the same single horizontal chip row while the assistant works.
    var steerMode: Bool? = nil
    var onToggleSteer: (() -> Void)? = nil
    /// True while the composer is focused / keyboard is up: hides non-essential summary chips to preserve scroll room.
    var composerTyping: Bool = false

    /// Pure rule deciding whether non-essential summary chips (`Needs You`, `In Progress`, `To Verify`, `Wrap Up`,
    /// `Summary`, pipeline) show on the action bar: hidden while typing unless the user explicitly opened a tray.
    nonisolated static func showsSummaryChips(composerTyping: Bool, hasOpenTray: Bool) -> Bool {
        !composerTyping || hasOpenTray
    }
    @State private var open: ActionTray?
    /// The open tray's rows, measured: the tray is as tall as they are, up to its cap.
    @State private var listHeight: CGFloat = 0
    @State private var removing: TodoItem?
    @State private var acceptAllConfirmation: AcceptAllVerifications.Request?
    @State private var acceptingAll: AcceptAllVerifications.Request?
    /// Needs You's rows opened in place into their answerable card (`Row.id`), and the ones whose card was drawn once:
    /// a card stays in the tree (folded to nothing) after it closes, so a PlanCard's remember choice and a MessageCard's
    /// edit are still there when the row opens again.
    @State private var expanded: Set<String> = []
    @State private var drawn: Set<String> = []
    /// What the user picked on each plan row's card; the tray draws Start, Edit and Don't Start of the open one under its
    /// list (`PlanActions`), so a tall card never scrolls them away.
    @State private var planChoices: [String: PlanChoices] = [:]
    /// Bumped once a minute while the bar is in front, so the split reads the clock again: a supervisor's review turns
    /// the owner's at the hour while nothing else changes (`AssistantEntries.reviewOverdueAfter`; the web and Android
    /// tick the same way). An open tray redraws for it; the closed bar's model works it out again (`ActionBarModel.tick`).
    @State private var minute = 0
    /// Whether the main conversation's Inbox wrap-up tray is open in the shared tray slot (mutually exclusive with
    /// `open` and `dock`).
    @State private var wrapUpOpen = false
    /// Whether the role-pipeline dock card is open in the shared tray slot (mutually exclusive with `open`, `wrapUpOpen`, and `dock`).
    @State private var pipelineOpen = false
    @State private var pipelineSelectedID: String?
    private var store: TasksStore { .shared }

    @Environment(\.chatLayout) private var layout
    private var entryRow: AnyLayout { AnyLayout(HStackLayout(spacing: Theme.Space.s)) }

    var body: some View {
        // The minute's tick redraws an open tray (worked out at each draw); a closed bar's model works it out (`tick`).
        let _ = open != nil ? minute : 0
        // Closed, the bar draws what `ActionBarModel` worked out off the main thread (#40471); an open tray observes
        // live inputs while caching `work` + verification batch on `ActionBarModel` across identical redraws.
        let model = AppModel.shared
        let shown = model.assistantShown(for: key, itemManager: itemManager)
        let barScope = ActionBarModel.Scope(conversation: conversation, group: key?.group ?? model.hub?.group ?? "",
                                            machine: key?.machineID, manager: shown?.manager)
        let barResetKey = "\(conversation)\u{0}\(shown?.manager ?? "")"
        let bar = ActionBarModel.model(for: barScope, key: key, itemManager: itemManager)
        let content = open == nil
            ? bar.current()
            : bar.openContent(includeVerificationBatch: open == .verify, clockTick: minute)
        let row = entryRow
        let samePageManager = shown == nil || shown?.manager == model.assistantShown?.manager
        let inMain = samePageManager && conversation == model.assistantMain?.sessionID && model.api != nil
        let pipeline = content.pipeline
        let pipelineItems = pipeline.items
        let pipelineActiveCount = pipeline.activeCount
        let pipelineNeedsCount = pipeline.needsCount
        let dockIDs = dock != nil ? QuestionDock.mergedIDs(own: dockOwn, taskCards: content.taskDockCards) : []
        let hasOpenTray = open != nil || (pipelineOpen && !pipelineItems.isEmpty) || (wrapUpOpen && inMain)
        let showsSummary = Self.showsSummaryChips(composerTyping: composerTyping, hasOpenTray: hasOpenTray)
        let entries = showsSummary ? content.entries(open: open, reading: layout.reading) : []
        let showsSteer = steerMode != nil && onToggleSteer != nil
        let footerModules = showsSummary
            ? Modules.registry.views(at: .chatFooter).filter { $0.shows(.init(activity: computer)) }
            : []
        let hasWrapUp = showsSummary && inMain && (wrapUpOpen || content.hasWrapUp)
        let showsDockChip = showsSummary && dock != nil && !dockIDs.isEmpty
        let showsPipelineChip = showsSummary && !pipelineItems.isEmpty
        let hasAnyChip = showsSteer || showsDockChip || showsPipelineChip || !entries.isEmpty || hasWrapUp || !footerModules.isEmpty
        VStack(alignment: .leading, spacing: hasOpenTray ? Theme.Space.s : Theme.Space.flush) {
            if let open {
                ActionTrayPanelView(
                    tray: open,
                    content: content,
                    conversation: conversation,
                    key: key,
                    dock: dock,
                    pipelineActiveCount: pipelineActiveCount,
                    pipelineNeedsCount: pipelineNeedsCount,
                    open: $open,
                    listHeight: $listHeight,
                    removing: $removing,
                    acceptAllConfirmation: $acceptAllConfirmation,
                    acceptingAll: acceptingAll,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
                .transition(.move(edge: .bottom).combined(with: .opacity))
            } else if pipelineOpen, !pipelineItems.isEmpty {
                MainPipelineDockCard(
                    items: pipelineItems,
                    selectedID: pipelineSelectedID,
                    onSelect: { id in withAnimation(Theme.Motion.state) { pipelineSelectedID = id } },
                    onOpenTask: { id in
                        pipelineOpen = false
                        pipelineSelectedID = nil
                        TaskNavigationRouter.shared.openTask(id)
                    },
                    onSwapRole: { todo, role in await swapPipelineRole(todo: todo, role: role) },
                    onRecover: { todo, action in await recoverPipeline(todo: todo, action: action) },
                    onCancel: { todo in await cancelPipeline(todo: todo) },
                    onResume: { todo in await resumePipeline(todo: todo) },
                    onCollapse: { withAnimation(Theme.Motion.state) { pipelineOpen = false } }
                )
                .transition(.move(edge: .bottom).combined(with: .opacity))
            } else if wrapUpOpen, inMain {
                WrapUpTray(conversation: conversation) { withAnimation(Theme.Motion.state) { wrapUpOpen = false } }
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
            if hasAnyChip {
                // Single merged horizontal scroll row: inline Steer/Queue toggle (when working) + non-zero summary chips.
                ScrollView(.horizontal, showsIndicators: false) {
                    row {
                        if let steerMode, let onToggleSteer {
                            inlineSteerChip(steerMode: steerMode, action: onToggleSteer)
                        }
                        if showsDockChip, let dock {
                            QuestionDockEntry(count: dockIDs.count, arrived: QuestionDockLogic.arrived(dockIDs, seen: dock.seen),
                                              open: dock.showing(dockIDs)) {
                                Haptics.tap()
                                withAnimation(Theme.Motion.state) {
                                    if dock.showing(dockIDs) {
                                        dock.fold(dockIDs)
                                    } else {
                                        open = nil
                                        wrapUpOpen = false
                                        pipelineOpen = false
                                        dock.show()
                                    }
                                }
                            }
                        }
                        if showsPipelineChip {
                            MainPipelineDockEntry(
                                items: pipelineItems,
                                expanded: pipelineOpen,
                                handoffFlash: bar.pipelineHandoffFlash
                            ) {
                                withAnimation(Theme.Motion.state) {
                                    open = nil
                                    wrapUpOpen = false
                                    pipelineOpen.toggle()
                                    if pipelineOpen, pipelineItems.count == 1 {
                                        pipelineSelectedID = pipelineItems[0].id
                                    }
                                }
                            }
                        }
                        ForEach(entries.filter { $0 != .summary }) { entry($0, count: content.count($0)) }
                        if hasWrapUp {
                            WrapUpEntry(conversation: conversation, open: wrapUpOpen) {
                                withAnimation(Theme.Motion.state) {
                                    open = nil
                                    pipelineOpen = false
                                    wrapUpOpen.toggle()
                                }
                            }
                        }
                        // The progress summary, last, so the row's places never move for it (#25535).
                        if entries.contains(.summary) { entry(.summary, count: content.count(.summary), new: SummaryCard.isNew(content.summary)) }
                        // A Mac the model operates (the screen-share module's pill), as the entries.
                        ForEach(footerModules) {
                            $0.view(.init(activity: computer)).background(Theme.pageBackground, in: .capsule)
                        }
                    }
                    .padding(.horizontal, Theme.Space.xs)
                }
                .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
                .padding(.top, composerTyping ? Theme.Space.xxs : Theme.Space.xs)
                .padding(.bottom, composerTyping ? Theme.Space.xs : Theme.Space.s)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        // The capsules and tray carry their own backgrounds when the chat scrolls behind them.
        .onAppear { bar.appeared() }
        .onDisappear { bar.disappeared() }
        // The bar moved to another scope in place: another conversation, or the same one on another computer, hub group
        // or manager (#41247 review). The one it left stops counting it shown; the one it shows now starts.
        .onChange(of: barScope) { old, new in
            ActionBarModel.moved(from: old, to: new, key: key, itemManager: itemManager)
        }
        .onChange(of: barResetKey) {
            open = nil; wrapUpOpen = false; pipelineOpen = false; pipelineSelectedID = nil
            expanded = []; drawn = []; planChoices = [:]
            acceptAllConfirmation = nil
        }
        // One tray at a time: Needs You's, In Progress' or Finished's opening closes Wrap Up and the pipeline card.
        .onChange(of: open) { if open == nil { expanded = []; drawn = []; planChoices = [:] } else { wrapUpOpen = false; pipelineOpen = false } }
        // The owner opened the summary (its entry, or its line in the transcript): what it shows no longer needs their look,
        // on every device (#24076); sent only while the hub says it is new.
        .onChange(of: open) { _, tray in
            guard tray == .summary else { return }
            SummaryCard.opened(Self.summary(conversation, key: key), scope: Self.summaryScope(conversation, key: key))
        }
        // The pager steps aside while a tray is open (#12831).
        .onChange(of: open != nil || wrapUpOpen || pipelineOpen, initial: true) { _, tray in dock?.trayOpen = tray }
        .onChange(of: pipelineItems.isEmpty) { _, empty in if empty { pipelineOpen = false; pipelineSelectedID = nil } }
        // Keeps QuestionDockState synchronized for scroll-collapse and non-occlusion without making ChatView observe TasksStore (#22140).
        .onChange(of: dockIDs, initial: true) { _, ids in dock?.syncCards(ids, conversation: conversation) }
        .onChange(of: inMain) { _, inMain in if !inMain { wrapUpOpen = false } }
        // A card asked for a tray of this conversation (the Today card's "N tasks in progress").
        .onChange(of: TaskNavigationRouter.shared.trayRequest, initial: true) { _, _ in
            guard let tray = TaskNavigationRouter.shared.takeTrayRequest(for: conversation) else { return }
            withAnimation(Theme.Motion.state) { open = tray } // as its capsule's tap
        }
        #if DEBUG
        .onAppear {
            if let value = UserDefaults.standard.string(forKey: "showActionTray"), let tray = ActionTray(rawValue: value) {
                open = tray
            }
        }
        // -openNeedsRow <Row.id prefix, e.g. plan: or task:>: opens the tray's first row of that kind in place, once the
        // tasks and plans it lists have come in.
        .task {
            guard let prefix = UserDefaults.standard.string(forKey: "openNeedsRow") else { return }
            for _ in 0..<60 {
                if let first = Self.content(conversation, key: key, itemManager: itemManager).needsYou.map(\.id).first(where: { $0.hasPrefix(prefix) }) {
                    open = .needsYou
                    drawn.insert(first)
                    expanded.insert(first)
                    planChoices[first] = PlanChoices()
                    return
                }
                try? await Task.sleep(for: .milliseconds(500))
            }
        }
        #endif
        .confirmTaskRemoval($removing)
        .accessibleConfirmationDialog(
            Text("Accept \(acceptAllConfirmation?.items.count ?? 0) tasks?"),
            isPresented: Binding(get: { acceptAllConfirmation != nil }, set: { if !$0 { acceptAllConfirmation = nil } }),
            titleVisibility: .visible, hasCancel: true, requiresVisibleCancel: true, presenting: acceptAllConfirmation
        ) { request in
            Button("Accept All", role: .destructive) { Task { await acceptAll(request) } }
                .accessibilityIdentifier("action-tray.accept-all.confirm")
            Button("Cancel", role: .cancel) {}
        } message: { _ in
            Text("Questions, decisions, and approvals still need individual attention.")
        }
        .tabActiveTask(id: barScope) {
            // In front again (the tab, the app), or another scope: what turned with the clock meanwhile is worked out now,
            // not a minute on. Restarted for each scope, so it ticks only the bar shown.
            ActionBarModel.model(for: barScope, key: key, itemManager: itemManager).tick()
            while !Task.isCancelled {
                do { try await Task.sleep(for: .seconds(60)) } catch { return }
                minute &+= 1
                ActionBarModel.model(for: barScope, key: key, itemManager: itemManager).tick()
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("action-bar")
        .onAppear { SDKOperations.barShown(1) } // whether a data landing came with the bar on screen (#40918)
        .onDisappear { SDKOperations.barShown(-1) }
    }

    /// What the bar lists and counts for `conversation`, worked out here at once: a tray that is open, the first draw, tests
    /// (`ActionBarModel` keeps it off the main thread otherwise). The inputs are read here (`inputs`), the work is
    /// `work`, the same both ways.
    static func content(_ conversation: String, key: SessionKey? = nil, itemManager: String? = nil, includeVerificationBatch: Bool = false) -> ActionTrayContent {
        let barInputs = inputs(conversation, key: key, itemManager: itemManager)
        var content = work(barInputs)
        let model = AppModel.shared
        if includeVerificationBatch, model.api != nil {
            content.verificationBatch = AcceptAllVerifications.request(conversation: conversation, main: barInputs.main,
                group: barInputs.group, rows: content.verify, todos: barInputs.todos,
                interactions: barInputs.interactions, shown: barInputs.shown)
        }
        return content
    }

    /// Everything `work` reads, read from the stores (#40471): values only, so the work can run anywhere. The stores'
    /// lookups the split used to call back into are answered here, as sets.
    static func inputs(_ conversation: String, key: SessionKey?, itemManager: String? = nil, now: Date = .now) -> ActionBarInputs {
        let store = TasksStore.shared
        let model = AppModel.shared
        let shown = model.assistantShown(for: key, itemManager: itemManager)
        let group = key?.group ?? model.hub?.group ?? ""
        let samePageManager = shown == nil || shown?.manager == model.assistantShown?.manager
        let main = samePageManager ? model.assistantMain?.sessionID : nil
        let isMain = !(main ?? "").isEmpty && conversation == main
        let todos: [String: TodoItem] = shown.map { s in store.todos.filter { s.owns($0.value.manager) } } ?? store.todos
        let allViews = TodoStore.shared.views
        let views: [String: TodoSummary] = shown != nil ? allViews.filter { todos[$0.key] != nil } : allViews
        let rolesEnabled = model.collaborationRolesEnabled
        let pipelineManager = model.collaborationRolesManager
        let taskCards = rolesEnabled ? (store.taskCards[conversation] ?? []) : []
        // Only the tasks' own agents, which is all a task's status reads, and the agents going on as the dock had them: the
        // bar must not follow every agent's push (AllSessionsReadersTests, #3446).
        var sessions: [String: [Session]] = [:]
        for todo in todos.values where todo.effectiveDoneAt(view: views[todo.id]) == nil || todo.failedToStart(view: views[todo.id]) || (rolesEnabled && todo.rolePipeline != nil && RolePipelineDockLogic.visibleInDock(todo)) {
            let linked = store.sessions(todo)
            sessions[todo.id] = shown.map { s in linked.filter { $0.group != group || s.owns($0.manager) } } ?? linked
        }
        let interactions: [Interaction]
        if let shown {
            interactions = model.aggregatePendingInteractions.filter { ix in
                guard ix.group == group else { return true }
                let owner = ix.manager.flatMap { $0.isEmpty ? nil : $0 } ?? model.session(ix.sessionKey)?.manager
                return shown.owns(owner)
            }
        } else {
            interactions = model.aggregatePendingInteractions
        }
        var interactionSessions: [SessionKey: Session] = [:]
        if !interactions.isEmpty {
            for ix in interactions where interactionSessions[ix.sessionKey] == nil {
                if let session = model.session(ix.sessionKey) {
                    interactionSessions[ix.sessionKey] = session
                }
            }
        }
        let plans: [String: TaskPlan] = shown.map { s in store.plans.filter { s.owns($0.value.manager) } } ?? store.plans
        let going: [DockAgent] = shown.map { s in model.goingAgents.filter { $0.key.group != group || s.owns($0.manager) } } ?? model.goingAgents
        let feed = store.feed(conversation)
        // the hub's fields, the inbox's word on the item, and Later
        let waiting = Set(feed.filter { item in
            guard item.kind == .message, let id = item.ref, !store.isLater(item) else { return false }
            return store.messageState(item, itemID: id) == .open
        }.map(\.id))
        let asks = (key.map { model.interactions(for: $0) } ?? [])
            .filter { ix in
                guard ix.answerableHere && (!isMain || Supervision.directUserRequest(ix)) else { return false } // a held card is not the user's yet (#38758)
                guard let shown, ix.group == group else { return true }
                let owner = ix.manager.flatMap { $0.isEmpty ? nil : $0 } ?? model.session(ix.sessionKey)?.manager
                return shown.owns(owner)
            }
            .sorted { ($0.createdAt ?? .distantPast) < ($1.createdAt ?? .distantPast) }
        // The main conversation, while it folds background rounds, groups Needs You by supervising conversation.
        let grouped = isMain && model.mainBackgroundFolded
        var titles: [String: String] = [:]
        if grouped {
            for c in model.assistantConfig?.conversations ?? [] where titles[c.sessionID] == nil && c.title != "Claude Code" {
                titles[c.sessionID] = c.title
            }
            for (id, name) in model.directionNames { titles[id] = name }
        }
        let hiddenDecisions = Set(todos.values.filter { store.decisionHidden($0) }.map(\.id))
        let pipelineDeferred = rolesEnabled
            ? Set(todos.values.filter { $0.rolePipeline != nil }.filter { store.decisionHidden($0) }.map(\.id))
            : Set<String>()
        let hasWrapUp = isMain && model.api != nil ? HandoffWrapUp.hasItems(InboxStore.shared.scopedHandedOff, sessionID: conversation) : false
        return ActionBarInputs(
            conversation: conversation, main: main, group: group, isMain: isMain, todos: todos,
            sessions: sessions, interactions: interactions, interactionSessions: interactionSessions,
            plans: plans, feed: feed, now: now,
            restored: TodoRestores.load(), going: going, views: views,
            superseded: shown == nil ? store.supersededFailedStarts(now: now) : nil,
            waitingMessages: waiting, hiddenDecisions: hiddenDecisions,
            asks: asks.map { .init(id: $0.id, title: $0.askLine(includeToolName: false) ?? $0.title) },
            groupsNeedsYou: grouped, titles: titles, summary: summary(conversation, key: key), shown: shown,
            rolesEnabled: rolesEnabled, pipelineManager: pipelineManager, taskCards: taskCards,
            pipelineDeferredDecisions: pipelineDeferred, hasWrapUp: hasWrapUp)
    }

    /// The bar's lists and counts from `inputs`: no store, no main actor.
    nonisolated static func work(_ inputs: ActionBarInputs) -> ActionTrayContent {
        let todos = inputs.todos.values.sorted { ($0.createdAt ?? .distantPast, $0.id) > ($1.createdAt ?? .distantPast, $1.id) }
        let entries = AssistantEntries.entries(
            conversation: inputs.conversation, main: inputs.main, group: inputs.group, todos: todos,
            sessions: todos.flatMap { inputs.sessions[$0.id] ?? [] },
            interactions: inputs.interactions, plans: inputs.plans, feed: inputs.feed, now: inputs.now, restored: inputs.restored,
            going: inputs.going, views: inputs.views, superseded: inputs.superseded,
            messageWaits: { inputs.waitingMessages.contains($0.id) }, decisionHidden: { inputs.hiddenDecisions.contains($0.id) },
            directUserOnly: inputs.isMain, shown: inputs.shown)
        var content = ActionTrayContent(entries, asks: inputs.asks)
        content.groupNeedsYou(inputs.groupsNeedsYou, conversation: inputs.conversation, origin: { inputs.todos[$0]?.origin },
                              title: { inputs.titles[$0] })
        content.summary = inputs.summary
        content.foldRunning { inputs.todos[$0]?.partOf }
        content.pipeline = pipelineSnapshot(inputs, todos: todos)
        content.taskDockCards = taskDockCards(inputs, todos: todos)
        content.hasWrapUp = inputs.hasWrapUp
        return content
    }

    /// Precomputes task-sourced pager cards off the main actor so `AssistantActionBar.body` and `QuestionDock.body`
    /// never scan `TodoStore` or duplicate card resolution on `@MainActor`.
    private nonisolated static func taskDockCards(_ inputs: ActionBarInputs, todos: [TodoItem]) -> [DockCard] {
        guard !inputs.interactions.isEmpty else { return [] }
        var pendingByKey: [SessionKey: [Interaction]] = [:]
        for ix in inputs.interactions where ix.answerableHere && ix.group == inputs.group {
            pendingByKey[ix.sessionKey, default: []].append(ix)
        }
        guard !pendingByKey.isEmpty else { return [] }
        var cardsByID: [String: DockCard] = [:]
        var items: [QuestionDockLogic.Item] = []
        for todo in todos where !todo.activeAgents.isEmpty && AssistantEntries.belongsToConversation(todo, conversation: inputs.conversation, everyTodo: false) {
            for agent in todo.activeAgents {
                let key = SessionKey(group: inputs.group, machineID: agent.machineID, sessionID: agent.sessionID)
                guard let candidates = pendingByKey[key] else { continue }
                for ix in candidates where cardsByID[ix.id] == nil {
                    let session = inputs.interactionSessions[ix.sessionKey]
                        ?? inputs.sessions[todo.id]?.first { $0.key == ix.sessionKey }
                    cardsByID[ix.id] = DockCard.resolve(interaction: ix, session: session, from: todo.title, task: true)
                    items.append(.init(id: ix.id, createdAt: ix.createdAt))
                }
            }
        }
        guard !items.isEmpty else { return [] }
        let order = QuestionDockLogic.order(own: [], tasks: items)
        return order.compactMap { cardsByID[$0] }
    }

    /// Precomputes role-pipeline dock items, counts, linger candidates, and stage snapshots off the main actor.
    private nonisolated static func pipelineSnapshot(_ inputs: ActionBarInputs, todos: [TodoItem]) -> ActionBarPipelineSnapshot {
        guard inputs.rolesEnabled else { return .empty }
        let handedOut = RolePipelineDockLogic.conversationHandedOutIDs(
            conversation: inputs.conversation,
            cards: inputs.taskCards,
            feed: inputs.feed,
            plans: inputs.plans
        )
        let canWait = RolePipelineDockLogic.canWaitIDs(views: inputs.views)
        let statusOf: (TodoItem) -> AssistantEntries.Status? = { todo in
            let lookup = TodosLogic.makeSessionLookup(inputs.sessions[todo.id] ?? [])
            return AssistantEntries.status(todo, lookup: lookup, plans: inputs.plans, view: inputs.views[todo.id])
        }
        let deferredDecisions = inputs.pipelineDeferredDecisions.isEmpty ? inputs.hiddenDecisions : inputs.pipelineDeferredDecisions
        let items = RolePipelineDockLogic.visiblePipelines(
            todos: todos,
            conversation: inputs.conversation,
            isMain: inputs.isMain,
            manager: inputs.pipelineManager,
            lingerIDs: [],
            deferredDecisions: deferredDecisions,
            canWaitIDs: canWait,
            handedOut: handedOut,
            shown: inputs.shown,
            statusOf: statusOf
        )
        let activeCount = RolePipelineDockLogic.activeCount(
            todos: todos,
            conversation: inputs.conversation,
            isMain: inputs.isMain,
            manager: inputs.pipelineManager,
            handedOut: handedOut,
            shown: inputs.shown
        )
        let needsCount = items.filter { RolePipelineDockLogic.needsOwner($0) }.count

        var completedCandidates: [RolePipelineDockItem] = []
        var stageSnapshots: [ActionBarPipelineSnapshot.StageSnapshot] = []
        for todo in todos {
            guard let rp = todo.rolePipeline else { continue }
            guard RolePipelineDockLogic.belongsToConversation(
                todo,
                conversation: inputs.conversation,
                isMain: inputs.isMain,
                manager: inputs.pipelineManager,
                handedOut: handedOut,
                shown: inputs.shown
            ) else { continue }
            let state = RolePipelineDockLogic.effectiveState(rp)
            if RolePipelineDockLogic.isOpenEffectiveState(state), RolePipelineDockLogic.visibleInDock(todo) {
                let kind = RolePipelineDockLogic.currentStage(rp)?.kind ?? .unknown("")
                stageSnapshots.append(.init(id: todo.id, current: rp.current, kind: kind))
            } else if state == .completed, todo.cancelledAt == nil, todo.failedStartSuperseded != true {
                let stopped = RolePipelineDockLogic.stoppedState(summary: rp, taskStatus: statusOf(todo))
                completedCandidates.append(
                    RolePipelineDockItem(
                        todo: todo,
                        summary: rp,
                        stopped: stopped,
                        deferredDecision: deferredDecisions.contains(todo.id),
                        canWait: canWait.contains(todo.id)
                    )
                )
            }
        }
        return ActionBarPipelineSnapshot(
            items: items,
            activeCount: activeCount,
            needsCount: needsCount,
            completedCandidates: completedCandidates,
            stageSnapshots: stageSnapshots
        )
    }

    /// Where the conversation's live cards are kept (`AssistantViewsStore`): its own hub group's.
    static func summaryScope(_ conversation: String, key: SessionKey?) -> AssistantViewScope {
        AssistantViewScope(group: key?.group ?? AppModel.shared.hub?.group ?? "", conversation: conversation)
    }

    /// The conversation's progress summary (#25535), the card the hub pins.
    static func summary(_ conversation: String, key: SessionKey?) -> ExtensionAssistantView? {
        SummaryCard.card(AssistantViewsStore.shared.snapshots[summaryScope(conversation, key: key)] ?? [:])
    }

    /// Compact Steer / Queue toggle pill merged inline into `AssistantActionBar`'s horizontal scroll row.
    private func inlineSteerChip(steerMode: Bool, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            HStack(spacing: Theme.Space.xxs) {
                ThemedIcon(steerMode ? Theme.Icon.sendMail : Theme.Icon.time)
                Text(steerMode ? String(localized: "Steer") : String(localized: "Queue"))
                    .lineLimit(1)
                    .fixedSize(horizontal: true, vertical: false)
            }
            .font(Theme.Font.labelStrong)
            .padding(.horizontal, Theme.Space.s)
            .padding(.vertical, Theme.Space.xs)
            .foregroundStyle(steerMode ? Color.white : Theme.accent)
            .background(steerMode ? AnyShapeStyle(Theme.accent) : AnyShapeStyle(Theme.accentTint), in: Capsule())
            .background(Theme.pageBackground, in: Capsule())
        }
        .buttonStyle(.plain)
        .fixedSize(horizontal: true, vertical: false)
        .accessibilityIdentifier("status-bar-steer-toggle")
    }

    /// `new`: Summary's card still needs the owner's look (`needs_look`, #24076): a purple ring inside the capsule and a
    /// dot after its number, nothing breathing; VoiceOver says New.
    private func entry(_ tray: ActionTray, count: Int, new: Bool = false) -> some View {
        let selected = open == tray
        // As the web's entries (#24551; #26826, the owner's 7a): the open one is the segmented control's raised segment,
        // each leads with its mark (faded while empty), and what waits on the owner or runs is in the ink. Needs You stands
        // out by its blue mark and its count, on the same fill as the rest (it was the only blue capsule, #16165).
        let quiet = count == 0
        let look: DockCapsule.Look = selected ? .selected : (!quiet && (tray == .needsYou || tray == .running) ? .active : .plain)
        return Button {
            Haptics.tap()
            withAnimation(Theme.Motion.state) {
                pipelineOpen = false
                open = selected ? nil : tray
            }
        } label: {
            HStack(spacing: Theme.Space.xs) {
                ActionBarEntryMark(kind: Self.mark(tray), quiet: quiet)
                Text(tray.title)
                if let text = CountBadge.text(count) {
                    Text(text).monospacedDigit()
                        .font(tray == .needsYou ? Theme.Font.captionStrong : Theme.Font.captionMedium)
                        .foregroundStyle(tray == .needsYou ? AnyShapeStyle(AgentState.needsYou.tone.text) : AnyShapeStyle(.secondary))
                }
                if new, !selected {
                    Circle()
                        .fill(Theme.accent)
                        .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                        .accessibilityHidden(true)
                }
            }
            .dockCapsule(look)
            .overlay {
                if new, !selected {
                    Capsule().strokeBorder(Theme.Hue.purple, lineWidth: Theme.Size.lineMedium)
                }
            }
            // On the page under its see-through fill: the chat fading out behind the row does not read through the
            // words (#3696); with nothing behind, the same pixels as before.
            .background(Theme.pageBackground, in: .capsule)
            .fixedSize()
        }
        .buttonStyle(.plain)
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityValue(new ? String(localized: "New [Summary]") : "")
        .accessibilityIdentifier("action-bar.\(tray.rawValue)")
    }

    /// An entry's mark, the web's `TRAY_DOT`: Needs You blue, In Progress the Working mark, To Verify orange, Finished green
    /// and Summary purple.
    static func mark(_ tray: ActionTray) -> ActionBarEntryMark.Kind {
        switch tray {
        case .needsYou: .dot(StatusPalette.needsYou.dot)
        case .running: .working
        case .verify: .dot(Theme.caution)
        case .canWait: .clock
        case .finished: .dot(Theme.positive)
        case .summary: .dot(Theme.Hue.purple)
        }
    }

    private func swapPipelineRole(todo: TodoItem, role: String) async {
        guard let api = AppModel.shared.api else { return }
        do {
            try await api.hotSwapRolePipeline(todoID: todo.id, manager: todo.manager ?? AppModel.shared.collaborationRolesManager,
                                              role: role, expectedRevision: todo.rolePipeline?.revision,
                                              idempotencyKey: UUID().uuidString)
            await TodoStore.shared.refresh()
        } catch {
            await showPipelineFailure(error)
        }
    }

    private func recoverPipeline(todo: TodoItem, action: RolePipelineRecoveryKind) async {
        guard let api = AppModel.shared.api else { return }
        do {
            try await api.recoverRolePipeline(todoID: todo.id, manager: todo.manager ?? AppModel.shared.collaborationRolesManager,
                                              action: action, expectedRevision: todo.rolePipeline?.revision,
                                              idempotencyKey: UUID().uuidString)
            await TodoStore.shared.refresh()
            AppModel.shared.toast = Toast(String(localized: "Action sent"), style: .success)
        } catch {
            await showPipelineFailure(error)
        }
    }

    private func cancelPipeline(todo: TodoItem) async {
        guard let api = AppModel.shared.api else { return }
        do {
            try await api.cancelRolePipeline(todoID: todo.id, manager: todo.manager ?? AppModel.shared.collaborationRolesManager,
                                             expectedRevision: todo.rolePipeline?.revision,
                                             idempotencyKey: UUID().uuidString)
            await TodoStore.shared.refresh()
        } catch {
            await showPipelineFailure(error)
        }
    }

    private func resumePipeline(todo: TodoItem) async {
        guard let api = AppModel.shared.api else { return }
        do {
            try await api.resumeRolePipeline(todoID: todo.id, manager: todo.manager ?? AppModel.shared.collaborationRolesManager)
            await TodoStore.shared.refresh()
        } catch {
            await showPipelineFailure(error)
        }
    }

    private func showPipelineFailure(_ error: Error) async {
        let status = (error as? APIError)?.status ?? 0
        let outcome = RolePipelineDockLogic.recoveryFailure(status: status)
        if outcome.refresh { await TodoStore.shared.refresh() }
        AppModel.shared.toast = Toast(outcome.message, style: .error)
    }

    private func acceptAll(_ request: AcceptAllVerifications.Request) async {
        guard acceptingAll == nil else { return }
        let model = AppModel.shared
        guard let api = model.api else {
            model.toast = Toast(String(localized: "Not connected to a hub [Todo Store 04f822]"), style: .error)
            return
        }
        acceptingAll = request
        defer {
            acceptingAll = nil
            store.reloadTodos()
        }
        do {
            let reply = try await api.acceptVerifications(conversation: request.conversation, items: request.items)
            if reply.remaining == 0 {
                model.toast = Toast(String(localized: "\(reply.verified) verified"), style: .success)
            } else {
                model.toast = Toast(String(localized: "\(reply.verified) verified · \(reply.remaining) still to review"))
            }
        } catch let error as APIError where error.status == 404 {
            model.toast = Toast(String(localized: "Accept All needs a hub update. You can still accept tasks one by one."))
        } catch {
            model.toast = Toast(String(localized: "Couldn't accept tasks. Try again or accept them one by one."), style: .error)
        }
    }
}
