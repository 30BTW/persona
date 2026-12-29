import PersonaKit
import PersonaWire
import PersonaExtensionWire
import SwiftUI

// MARK: - Flat Action Tray Views (avoids deep nested SwiftUI mangled types in Debug builds)

/// Shared formatting and action helpers for the flat tray row views.
private enum ActionTrayFormatting {
    static func detail(_ todo: TodoItem, status: AssistantEntries.Status, agents: Int, starting: Bool, store: TasksStore) -> String {
        let review = todo.reviewState
        let resting = status == .followUp || status == .unread || status == .notStarted
        let label = status == .notStarted && !starting ? status.taskState.todoLabel : status.taskState.label
        var parts: [String]
        if status == .interrupted, TurnErrorReason.invalid(store.leadSession(todo)) {
            parts = [String(localized: "Invalid conversation")]
        }
        else if status == .interrupted { parts = [String(localized: "Interrupted [Chat Layout]")] }
        else if status == .usageLimit { parts = [String(localized: "Usage Limit")] }
        else if AssistantEntries.saysSupervisorReview(todo, status: status, now: .now) { parts = [ReviewBadge.supervisorReview] }
        else if resting, review == .pendingReview || review == .needsUser { parts = [todo.reviewBadge?.label ?? label] }
        else { parts = [label] }
        if status == .waiting, let waits = store.waitLine(todo) { parts.append(waits) }
        if agents > 1 { parts.append(String(localized: "\(agents) agents")) }
        return parts.joined(separator: " · ")
    }

    static func tint(_ status: AssistantEntries.Status, open: ActionTray?) -> Color? {
        switch status {
        case .failed, .interrupted: Theme.danger
        case .usageLimit: Theme.cautionText
        case .needsYou: AgentState.needsYou.tone.text
        default: open == .needsYou ? AgentState.needsYou.tone.text : nil
        }
    }

    static func subtitle(_ todo: TodoItem, status: AssistantEntries.Status, lead: Session?, activity: AssistantTrayActivity, starting: Bool, store: TasksStore) -> String? {
        func one(_ text: String?) -> String? {
            let t = Fmt.plain(text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            return t.isEmpty ? nil : t
        }
        switch status {
        case .usageLimit:
            let reason = one(lead?.turnError)
            let when = lead?.usageLimitWhen()
            return [reason, when].compactMap { $0 }.joined(separator: " · ").nilIfEmpty
        case .interrupted:
            return one(TurnErrorReason.of(lead) ?? lead?.turnError)
        case .notStarted:
            return starting ? String(localized: "Starting the agent") : nil
        case .failed:
            // in plain words; the raw error is the task's details' (#8237)
            return store.startFailureRow(todo)
        case .needsYou:
            // what it asks; else, finished work held for the owner, what holds it (the web's gate line); else the generic word
            let interactions = store.interactions(todo)
            return TaskAsk.line(interactions) ?? (todo.delivery?.waitsForOwner == true ? one(todo.delivery?.gate) : nil)
                ?? TaskAsk.waitingLine(interactions)
        case .working, .waiting:
            return activity.isActive ? nil : one(TaskNow(lead: lead, working: status == .working)?.text)
        case .unread, .followUp:
            // stopped short of done: what the completion check said is missing (#3180), else the Agent's last words
            if let why = todo.stoppedReason(working: false) {
                return why.isEmpty ? String(localized: "Stopped, not done yet") : String(localized: "Stopped, not done yet · \(why)")
            }
            return one(lead?.lastText)
        case .done:
            return one(lead?.lastText)
        }
    }

    static func finishedLine(_ todo: TodoItem, conversation: String, store: TasksStore) -> String? {
        let receipt = store.feed(todo.origin ?? conversation).last { $0.kind == .receipt && $0.ref == todo.id && !$0.failed }?.summary
        for text in [todo.supervision?.latestReview?.note, todo.doneReason, receipt, store.leadSession(todo)?.lastText] {
            let t = Fmt.plain(text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            if !t.isEmpty { return t }
        }
        return nil
    }

    static func see(_ todo: TodoItem, store: TasksStore) {
        guard AppModel.shared.hubFeatures.contains(TodoSeen.feature) else { return }
        // the task's own Agents, as the row has them: the bar never reads every session (AllSessionsReadersTests)
        let t = TodoTriageLogic.triage(todo, lookup: TodosLogic.makeSessionLookup(store.sessions(todo)), now: .now)
        guard AssistantEntries.showsJustFinished(todo, t, now: .now) else { return }
        Task { try? await TodoStore.shared.setSeen(id: todo.id, true, after: t.last) }
    }
}

private enum ActionTrayMark {
    case ask
    case verifyDot
    case needsYou
    case task(inNeedsYou: Bool, status: AssistantEntries.Status, state: TaskState, activityActive: Bool, starting: Bool)
    case agent(isWaiting: Bool, activityActive: Bool, backgroundWaiting: Bool, state: AgentState)
    case plan
    case message(isMail: Bool)
    case finished(fresh: Bool)
    case shelved
}

private struct ActionTrayMarkView: View {
    let kind: ActionTrayMark

    var body: some View {
        switch kind {
        case .ask:
            ThemedIcon(Theme.Icon.askFirst).font(Theme.Font.labelStrong).foregroundStyle(AgentState.needsYou.tone.text)
        case .verifyDot:
            Circle()
                .fill(Theme.caution)
                .scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
                .accessibilityIdentifier("action-tray.verify-mark")
        case .needsYou:
            TaskMark(state: .needsYou)
        case .task(let inNeedsYou, let status, let state, let activityActive, let starting):
            if !inNeedsYou && (activityActive || status == .working) {
                WorkingIndicator().accessibilityIdentifier("action-tray.working-mark")
            } else if status == .waiting {
                ThemedIcon(Theme.Icon.backgroundWaiting).font(Theme.Font.labelStrong)
                    .foregroundStyle(StatusPalette.backgroundWaiting.dot)
                    .accessibilityIdentifier("action-tray.waiting-mark")
            } else if status == .usageLimit {
                ThemedIcon(Theme.Icon.backgroundWaiting).font(Theme.Font.labelStrong).foregroundStyle(Theme.caution)
                    .accessibilityIdentifier("action-tray.limit-mark")
            } else if status == .interrupted {
                ThemedIcon(Theme.Icon.infoFilled).font(Theme.Font.labelStrong).foregroundStyle(Theme.danger)
                    .accessibilityIdentifier("action-tray.interrupted-mark")
            } else if status == .notStarted, starting {
                StartingMark().accessibilityIdentifier("action-tray.starting-mark")
            } else if status == .notStarted {
                StatusDot(state: .offline, size: Theme.Size.dotL)
                    .accessibilityIdentifier("action-tray.not-started-mark")
            } else {
                TaskMark(state: state)
            }
        case .agent(let isWaiting, let activityActive, let backgroundWaiting, let state):
            if !isWaiting && (activityActive || !backgroundWaiting) {
                WorkingIndicator().accessibilityIdentifier("action-tray.working-mark")
            } else {
                StatusDot(state: state, size: Theme.Size.dotL, waiting: backgroundWaiting)
                    .accessibilityIdentifier(backgroundWaiting ? "action-tray.waiting-mark" : "action-tray.state-mark")
            }
        case .plan:
            ThemedIcon(Theme.Icon.taskPlan).font(Theme.Font.labelStrong).foregroundStyle(Theme.accent)
        case .message(let isMail):
            ThemedIcon(isMail ? Theme.Icon.mail : Theme.Icon.groupChat).font(Theme.Font.labelStrong).foregroundStyle(Theme.loop)
        case .finished(let fresh):
            if fresh {
                StatusDot(state: .unread, size: Theme.Size.dotL).accessibilityIdentifier("action-tray.new-mark")
            } else {
                TaskMark(state: .done)
            }
        case .shelved:
            ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
        }
    }
}

/// Non-generic wrapper around `TaskRowLine` so tray rows never leak nested mark generics into parent types.
private struct ActionTrayLineView: View {
    let title: String
    let detail: String
    var tint: Color? = nil
    var subtitle: String? = nil
    var subtitleTint: Color? = nil
    var subtitleLines: Int? = 1
    var trail: TaskRowTrail = .open
    var activity: AssistantTrayActivity = .init()
    let mark: ActionTrayMark

    var body: some View {
        TaskRowLine(
            title: title,
            detail: detail,
            tint: tint,
            subtitle: subtitle,
            subtitleTint: subtitleTint,
            subtitleLines: subtitleLines,
            trail: trail,
            activity: activity,
            mark: { ActionTrayMarkView(kind: mark) }
        )
    }
}

/// Non-generic fold/expand header view shared by all expandable tray rows (extracts existing `opening` header).
private struct ActionTrayOpeningHeader: View {
    let id: String
    let title: String
    let detail: String
    var tint: Color? = AgentState.needsYou.tone.text
    let subtitle: String?
    var subtitleTint: Color? = nil
    var subtitleLines: Int? = 1
    var keepsSubtitle: Bool = false
    let mark: ActionTrayMark
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        let isOpen = expanded.contains(id)
        Button {
            Haptics.tap()
            if !isOpen {
                drawn.insert(id)
                if id.hasPrefix("plan:"), planChoices[id] == nil { planChoices[id] = PlanChoices() }
            }
            withAnimation(Theme.Motion.state) {
                if isOpen {
                    expanded.remove(id)
                    // a plan card is not kept: its choices are in `planChoices`, and a folded card would go on reading the stores
                    if id.hasPrefix("plan:") { drawn.remove(id) }
                } else {
                    // one plan at a time: its Start / Edit / Don't Start are the bar under the list, and there is one bar
                    if id.hasPrefix("plan:") {
                        for other in expanded where other.hasPrefix("plan:") { expanded.remove(other); drawn.remove(other) }
                    }
                    expanded.insert(id)
                }
            }
        } label: {
            ActionTrayLineView(
                title: title,
                detail: detail,
                tint: tint,
                subtitle: isOpen && !keepsSubtitle ? nil : subtitle,
                subtitleTint: subtitleTint,
                subtitleLines: subtitleLines,
                trail: isOpen ? .expanded : .folded,
                mark: mark
            )
        }
        .buttonStyle(.plain)
        .accessibilityValue(isOpen ? String(localized: "Expanded") : String(localized: "Collapsed"))
        .accessibilityIdentifier(isOpen ? "action-tray.row.open" : "action-tray.row")
    }
}

/// Flat concrete view for Retry / Continue / Remove actions under a task tray row (#8237).
private struct ActionTrayActionsView: View {
    let todo: TodoItem
    let status: AssistantEntries.Status
    let lead: Session?
    @Binding var removing: TodoItem?

    private var store: TasksStore { .shared }

    var body: some View {
        let retry = status == .failed && store.state(todo) == .failed
        let invalid = TurnErrorReason.invalid(lead)
        let resume = !invalid && (status == .interrupted || status == .usageLimit && lead.map { !$0.usageLimitContinues } == true)
        if retry {
            HStack(spacing: Theme.Space.s) {
                Color.clear.scaledFrame(width: Theme.Size.markM, height: 0).accessibilityHidden(true)
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    if let task = store.planTask(todo) { TaskShellQuestion(todo: todo, task: task) }
                    TaskRetryButtons(todo: todo, idPrefix: "action-tray", remove: { store.askRemove(todo, pending: $removing) })
                }
            }
            .font(Theme.Font.captionStrong)
            .padding(.horizontal, Theme.Space.m)
            .padding(.bottom, Theme.Space.s)
        } else if resume || status == .failed {
            let busy = store.busyRetries.contains(todo.id)
            HStack(spacing: Theme.Space.s) {
                // under the words: as wide as the row's mark and the gap after it
                Color.clear.scaledFrame(width: Theme.Size.markM, height: 0).accessibilityHidden(true)
                if resume {
                    Button { Task { await store.retry(todo) } } label: {
                        Text("Continue").lineLimit(1)
                            .opacity(busy ? 0 : 1).overlay { if busy { ProgressView().controlSize(.small) } }
                    }
                    .themedButton(prominent: true)
                    .disabled(busy)
                    .accessibilityIdentifier("action-tray.continue")
                }
                if status == .failed {
                    Button { store.askRemove(todo, pending: $removing) } label: {
                        Text("Remove [Task Sheets 6135d4]").lineLimit(1)
                    }
                    .themedButton()
                    .accessibilityIdentifier("action-tray.remove")
                }
            }
            .font(Theme.Font.captionStrong)
            .padding(.horizontal, Theme.Space.m)
            .padding(.bottom, Theme.Space.s)
        }
    }
}

private struct ActionTrayHeaderView: View {
    let title: String
    let tray: ActionTray
    let content: ActionTrayContent
    let conversation: String
    let pipelineActiveCount: Int
    let pipelineNeedsCount: Int
    @Binding var open: ActionTray?
    @Binding var acceptAllConfirmation: AcceptAllVerifications.Request?
    let acceptingAll: AcceptAllVerifications.Request?

    private var store: TasksStore { .shared }

    var body: some View {
        // The count uses the quiet ink that still reads at 4.5:1 (#25573).
        let heading = HStack(spacing: Theme.Space.xs) {
            (Text(title).foregroundStyle(.primary)
                + Text(CountBadge.text(content.count(tray)).map { " · \($0)" } ?? "").foregroundStyle(Theme.Reply.secondaryInk))
                .font(Theme.Font.sectionHeader).monospacedDigit().lineLimit(1)
                .accessibilityAddTraits(.isHeader)
                .accessibilityIdentifier("action-tray.title")
            if tray == .running, pipelineActiveCount > 0 {
                Text(pipelineNeedsCount > 0
                     ? String(localized: "\(pipelineActiveCount) pipelines · \(pipelineNeedsCount) need action")
                     : String(localized: "\(pipelineActiveCount) pipelines"))
                    .font(Theme.Font.label)
                    .foregroundStyle(pipelineNeedsCount > 0 ? Theme.cautionText : Theme.accent)
                    .monospacedDigit()
                    .lineLimit(1)
                    .padding(.horizontal, Theme.Space.xs)
                    .padding(.vertical, Theme.Space.xxs)
                    .background(Theme.Fill.chip, in: .capsule)
                    .accessibilityIdentifier("action-tray.pipeline-pulse")
            }
        }
        let finished = finishedLink
        let board = Button {
            open = nil
            TaskNavigationRouter.shared.showBoard = true
        } label: {
            HStack(spacing: Theme.Space.xxs) {
                Text("All Tasks [Action Tray]").lineLimit(1)
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.caption)
            }
            .font(Theme.Font.captionMedium).foregroundStyle(.secondary).fixedSize()
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("action-tray.board")
        let close = Button {
            withAnimation(Theme.Motion.state) { open = nil }
        } label: {
            ThemedIcon(Theme.Icon.close).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                .contentShape(.rect)
                .tapTargetOutset(.all)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Close")
        .accessibilityIdentifier("action-tray.close")

        let batch = acceptingAll?.conversation == conversation ? acceptingAll : content.verificationBatch
        if tray == .verify, let batch {
            let accept = acceptAllButton(batch)
            ViewThatFits(in: .horizontal) {
                HStack(spacing: Theme.Space.s) {
                    heading.fixedSize()
                    Spacer(minLength: Theme.Space.s)
                    finished
                    accept
                    board
                    close
                }
                VStack(alignment: .trailing, spacing: Theme.Space.flush) {
                    HStack(spacing: Theme.Space.s) {
                        heading
                        Spacer(minLength: Theme.Space.s)
                        finished
                        close
                    }
                    HStack(spacing: Theme.Space.s) {
                        accept
                        board
                    }
                }
            }
        } else {
            HStack(spacing: Theme.Space.s) {
                heading
                Spacer(minLength: Theme.Space.s)
                finished
                if tray != .summary { board }
                close
            }
        }
    }

    @ViewBuilder private var finishedLink: some View {
        if content.offersFinishedLink(for: tray) {
            Button {
                Haptics.tap()
                withAnimation(Theme.Motion.state) { open = .finished }
            } label: {
                HStack(spacing: Theme.Space.xs) {
                    if content.finished.contains(where: \.fresh) {
                        StatusDot(state: .unread, size: Theme.Size.dot)
                    }
                    Text(ActionTray.finished.title)
                    if let text = CountBadge.text(content.count(.finished)) { Text(text).monospacedDigit() }
                }
                .dockCapsule()
                .fixedSize()
                .tapTargetHeight()
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("action-tray.finished-link")
        }
    }

    private func acceptAllButton(_ request: AcceptAllVerifications.Request) -> some View {
        Button {
            Haptics.tap()
            acceptAllConfirmation = request
        } label: {
            HStack(spacing: Theme.Space.xs) {
                if acceptingAll != nil {
                    ProgressView().controlSize(.mini).tint(Theme.onSolid).accessibilityHidden(true)
                }
                Text("Accept All \(request.items.count)")
            }
            .dockCapsule(.selected)
            .fixedSize()
            .tapTargetHeight()
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(acceptingAll != nil)
        .accessibilityValue(acceptingAll == nil ? Text(verbatim: "") : Text("Working"))
        .accessibilityIdentifier("action-tray.accept-all")
    }
}

struct ActionTrayPanelView: View {
    let tray: ActionTray
    let content: ActionTrayContent
    let conversation: String
    let key: SessionKey?
    let dock: QuestionDockState?
    let pipelineActiveCount: Int
    let pipelineNeedsCount: Int
    @Binding var open: ActionTray?
    @Binding var listHeight: CGFloat
    @Binding var removing: TodoItem?
    @Binding var acceptAllConfirmation: AcceptAllVerifications.Request?
    let acceptingAll: AcceptAllVerifications.Request?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    private var store: TasksStore { .shared }

    var body: some View {
        let rows = content.rows(tray)
        // Summary's tray is named by its card (#25535): "While you were away · 3".
        let title = tray == .summary ? content.summary?.view.title.flatMap { $0.isEmpty ? nil : $0 } ?? tray.title : tray.title
        let empty = tray == .summary ? content.summary == nil : rows.isEmpty && (tray != .running || content.shelved.isEmpty)
        let pinned = tray == .needsYou ? pinnedPlan(rows) : nil
        VStack(alignment: .leading, spacing: 0) {
            ActionTrayHeaderView(
                title: title,
                tray: tray,
                content: content,
                conversation: conversation,
                pipelineActiveCount: pipelineActiveCount,
                pipelineNeedsCount: pipelineNeedsCount,
                open: $open,
                acceptAllConfirmation: $acceptAllConfirmation,
                acceptingAll: acceptingAll
            )
            .tapTargetHeight()
            .padding(.leading, Theme.Space.m)
            .padding(.trailing, Theme.Space.s)
            if empty {
                Text(tray.empty).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(2)
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.bottom, Theme.Space.m)
                    .accessibilityIdentifier("action-tray.empty")
            } else {
                let cap = min(listHeight, tray == .summary ? Theme.Size.box380 : listCap(pinned: pinned != nil))
                ActionTrayListView(
                    tray: tray,
                    content: content,
                    rows: rows,
                    cap: cap,
                    conversation: conversation,
                    key: key,
                    dock: dock,
                    open: $open,
                    listHeight: $listHeight,
                    removing: $removing,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
                .padding(.bottom, Theme.Space.xs)
                if let (plan, choices) = pinned {
                    Divider().padding(.horizontal, Theme.Space.m)
                    PlanActions(plan: plan, choices: choices)
                        .padding(.horizontal, Theme.Space.l)
                        .padding(.vertical, Theme.Space.s)
                        .accessibilityIdentifier("action-tray.plan-actions")
                }
            }
        }
        .surface(in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("action-tray.\(tray.rawValue)")
    }

    private func listCap(pinned: Bool) -> CGFloat {
        expanded.isEmpty ? Theme.Size.box280 : Theme.Size.box380 + (pinned ? Theme.Size.box56 : 0)
    }

    private func pinnedPlan(_ rows: [ActionTrayContent.Row]) -> (TaskPlan, PlanChoices)? {
        for row in rows {
            guard case .entry(.plan(let id)) = row, expanded.contains("plan:" + id), let choices = planChoices["plan:" + id],
                  let plan = store.plans[id], plan.isPendingStart else { continue }
            return (plan, choices)
        }
        return nil
    }
}

private struct ActionTrayListView: View {
    let tray: ActionTray
    let content: ActionTrayContent
    let rows: [ActionTrayContent.Row]
    let cap: CGFloat
    let conversation: String
    let key: SessionKey?
    let dock: QuestionDockState?
    @Binding var open: ActionTray?
    @Binding var listHeight: CGFloat
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        // As tall as its rows; past the cap they scroll inside the tray, the bar stays where it is.
        ScrollViewReader { proxy in
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    if tray == .needsYou, !content.needsYouGroups.isEmpty {
                        ForEach(content.needsYouGroups) { group in
                            if let title = group.title {
                                // The tray's own header style: a group reads as a section of the tray.
                                Text(title).font(Theme.Font.sectionHeader).foregroundStyle(.secondary).lineLimit(1)
                                    .padding(.horizontal, Theme.Space.m)
                                    .padding(.top, Theme.Space.s)
                                    .accessibilityAddTraits(.isHeader)
                                    .accessibilityIdentifier("action-tray.group")
                            }
                            ForEach(group.rows) { item in
                                ActionTrayRowView(
                                    row: item,
                                    starting: content.starting,
                                    placementWaits: content.placementWaits,
                                    conversation: conversation,
                                    dock: dock,
                                    open: $open,
                                    removing: $removing,
                                    expanded: $expanded,
                                    drawn: $drawn,
                                    planChoices: $planChoices
                                )
                            }
                        }
                    } else if tray == .finished {
                        ForEach(content.finished) { item in
                            ActionTrayFinishedRowView(item: item, conversation: conversation, open: $open, removing: $removing)
                        }
                    } else if tray == .summary, let card = content.summary {
                        ActionTraySummaryBodyView(card: card, conversation: conversation, key: key)
                    } else {
                        ForEach(rows) { item in
                            ActionTrayRowView(
                                row: item,
                                starting: content.starting,
                                placementWaits: content.placementWaits,
                                conversation: conversation,
                                dock: dock,
                                open: $open,
                                removing: $removing,
                                expanded: $expanded,
                                drawn: $drawn,
                                planChoices: $planChoices
                            )
                        }
                    }
                    if tray == .running, !content.shelved.isEmpty {
                        ActionTrayShelvedLineView(count: content.shelved.count, open: $open)
                    }
                }
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { listHeight = $0 }
            }
            .scrollBounceBehavior(.basedOnSize)
            // A row that opened in place scrolls to the top of the tray: its card is taller than the tray.
            .onChange(of: expanded) { old, new in
                guard let id = new.subtracting(old).first else { return }
                withAnimation(Theme.Motion.state) { proxy.scrollTo(id, anchor: .top) }
            }
            .frame(height: cap)
            // a row the cap cuts fades out above the bar instead of being sliced
            .mask {
                let fade = listHeight > cap && cap > 0 ? min(1, Theme.Space.xxl / cap) : 0
                LinearGradient(stops: [.init(color: .black, location: 1 - fade), .init(color: .black.opacity(fade == 0 ? 1 : 0), location: 1)],
                               startPoint: .top, endPoint: .bottom)
            }
        }
    }
}

private struct ActionTraySummaryBodyView: View {
    let card: ExtensionAssistantView
    let conversation: String
    let key: SessionKey?

    var body: some View {
        let scope = AssistantActionBar.summaryScope(conversation, key: key)
        let location = AssistantCardLocation(key: card.id, scope: scope)
        let status = SummaryCard.status(card.view)
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if !status.isEmpty {
                Text(status).font(Theme.Font.label.monospacedDigit()).foregroundStyle(.secondary).lineLimit(1)
                    .accessibilityIdentifier("action-tray.summary-status")
            }
            InteractiveAssistantViewCard(
                view: card.view,
                version: card.version,
                registered: AppModel.shared.features(scope.group).contains("assistant_views"),
                location: location,
                deps: .live(location)
            )
            .environment(\.assistantCardPinned, true)
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.bottom, Theme.Space.s)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("action-tray.summary-card")
    }
}

private struct ActionTrayShelvedLineView: View {
    let count: Int
    @Binding var open: ActionTray?

    var body: some View {
        Button {
            open = nil
            TaskNavigationRouter.shared.showBoard = true
        } label: {
            ActionTrayLineView(title: StateName.todoInactive, detail: "\(count)", trail: .none, mark: .shelved)
                .foregroundStyle(.secondary)
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("action-tray.shelved")
    }
}

private struct ActionTrayFinishedRowView: View {
    let item: AssistantEntries.Finished
    let conversation: String
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?

    private var store: TasksStore { .shared }

    var body: some View {
        if case .task(let id, _, _) = item.row, let todo = store.todos[id] {
            Button {
                open = nil
                TaskNavigationRouter.shared.detailTask = id
                if item.fresh { ActionTrayFormatting.see(todo, store: store) }
            } label: {
                ActionTrayLineView(
                    title: todo.title,
                    detail: item.fresh ? TodoSection.justDone.title : TaskState.done.label,
                    tint: item.fresh ? AgentState.unread.tone.text : nil,
                    subtitle: ActionTrayFormatting.finishedLine(todo, conversation: conversation, store: store),
                    trail: .open,
                    mark: .finished(fresh: item.fresh)
                )
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier(item.fresh ? "action-tray.finished-row.new" : "action-tray.finished-row")
            .contextMenu { TaskRemoveMenuItem(todo: todo, state: .done, pending: $removing) }
        }
    }
}

private struct ActionTrayRowView: View {
    let row: ActionTrayContent.Row
    let starting: Set<String>
    let placementWaits: [String: String]
    let conversation: String
    let dock: QuestionDockState?
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        switch row {
        case .ask(let ask):
            ActionTrayAskRowView(ask: ask, dock: dock, open: $open)
        case .entry(let entry):
            ActionTrayEntryView(
                entry: entry,
                starting: starting,
                placementWaits: placementWaits,
                conversation: conversation,
                open: $open,
                removing: $removing,
                expanded: $expanded,
                drawn: $drawn,
                planChoices: $planChoices
            )
        }
    }
}

private struct ActionTrayAskRowView: View {
    let ask: ActionTrayContent.Ask
    let dock: QuestionDockState?
    @Binding var open: ActionTray?

    var body: some View {
        // The card itself is right below the bar: the row closes the tray to show it.
        Button {
            withAnimation(Theme.Motion.state) {
                open = nil
                dock?.show(ask.id) // the pager, on that card (#12831)
            }
        } label: {
            ActionTrayLineView(
                title: ask.title,
                detail: StateName.needsYou.text,
                tint: AgentState.needsYou.tone.text,
                trail: .open,
                mark: .ask
            )
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("action-tray.ask")
    }
}

private struct ActionTrayEntryView: View {
    let entry: AssistantEntries.Row
    let starting: Set<String>
    let placementWaits: [String: String]
    let conversation: String
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        switch entry {
        case .task(let id, let status, let agents):
            ActionTrayTaskEntryView(
                rowID: entry.id,
                todoID: id,
                status: status,
                agents: agents,
                starting: starting,
                placementWaits: placementWaits,
                open: $open,
                removing: $removing,
                expanded: $expanded,
                drawn: $drawn,
                planChoices: $planChoices
            )
        case .agent(let agent):
            ActionTrayAgentRowView(agent: agent, open: $open)
        case .plan(let id):
            ActionTrayPlanRowView(rowID: entry.id, planID: id, expanded: $expanded, drawn: $drawn, planChoices: $planChoices)
        case .message(let feedID, let itemID):
            ActionTrayMessageRowView(rowID: entry.id, feedID: feedID, itemID: itemID, conversation: conversation,
                                     expanded: $expanded, drawn: $drawn, planChoices: $planChoices)
        }
    }
}

private struct ActionTrayTaskEntryView: View {
    let rowID: String
    let todoID: String
    let status: AssistantEntries.Status
    let agents: Int
    let starting: Set<String>
    let placementWaits: [String: String]
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    private var store: TasksStore { .shared }

    var body: some View {
        if let todo = store.todos[todoID] {
            let state = status.taskState
            let isStarting = starting.contains(todoID)
            let activity = AssistantTrayActivity(sessions: store.sessions(todo))
            if AssistantEntries.isCalmUserCheck(todo) {
                ActionTrayCalmVerifyRowView(
                    rowID: rowID,
                    todo: todo,
                    open: $open,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
            } else if let ask = todo.openAsk, todo.effectiveDoneAt == nil {
                ActionTrayTodoAskRowView(
                    rowID: rowID,
                    todo: todo,
                    ask: ask,
                    open: $open,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
            } else if open == .needsYou {
                ActionTrayNeedsYouTaskRowView(
                    rowID: rowID,
                    todo: todo,
                    status: status,
                    state: state,
                    agents: agents,
                    isStarting: isStarting,
                    activity: activity,
                    placementWait: placementWaits[todoID],
                    open: $open,
                    removing: $removing,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
            } else {
                ActionTrayInProgressTaskRowView(
                    rowID: rowID,
                    todo: todo,
                    status: status,
                    state: state,
                    agents: agents,
                    isStarting: isStarting,
                    activity: activity,
                    placementWait: placementWaits[todoID],
                    open: $open,
                    removing: $removing,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
            }
        }
    }
}

private struct ActionTrayCalmVerifyRowView: View {
    let rowID: String
    let todo: TodoItem
    @Binding var open: ActionTray?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        let ask = todo.openAsk
        let recheck = todo.supervision?.acceptanceRecheck
        let summary = recheck?.headline ?? ToVerifyPresentation.summary(todo: todo, ask: ask, row: ask?.row(for: todo)).text
        let rowDetail = recheck != nil ? TaskSupervision.AcceptanceRecheck.waitingBadge : String(localized: "To Verify")
        let isOpen = expanded.contains(rowID)
        VStack(alignment: .leading, spacing: 0) {
            ActionTrayOpeningHeader(
                id: rowID,
                title: todo.title,
                detail: rowDetail,
                tint: nil,
                subtitle: summary,
                mark: .verifyDot,
                expanded: $expanded,
                drawn: $drawn,
                planChoices: $planChoices
            )
            if drawn.contains(rowID) {
                ToVerifyCardView(todo: todo, ask: ask, group: AppModel.shared.hub?.group ?? "", open: {
                    open = nil
                    TaskNavigationRouter.shared.openTask(todo.id)
                }, showsTitle: false)
                .padding(.horizontal, Theme.Space.m)
                .frame(height: isOpen ? nil : 0, alignment: .top)
                .clipped()
                .opacity(isOpen ? 1 : 0)
                .allowsHitTesting(isOpen)
                .accessibilityHidden(!isOpen)
            }
        }
        .id(rowID)
    }
}

private struct ActionTrayTodoAskRowView: View {
    let rowID: String
    let todo: TodoItem
    let ask: TodoAsk
    @Binding var open: ActionTray?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        let brief = ask.row(for: todo)
        let isOpen = expanded.contains(rowID)
        VStack(alignment: .leading, spacing: 0) {
            ActionTrayOpeningHeader(
                id: rowID,
                title: todo.title,
                detail: brief.isDecision ? String(localized: "Decision") : String(localized: "To Verify"),
                subtitle: ask.verdict,
                mark: .needsYou,
                expanded: $expanded,
                drawn: $drawn,
                planChoices: $planChoices
            )
            if drawn.contains(rowID) {
                TodoAskRow(todo: todo, ask: ask, group: AppModel.shared.hub?.group ?? "", deferrable: true, showsTitle: false,
                           openedChat: { open = nil })
                .padding(.horizontal, Theme.Space.m)
                .frame(height: isOpen ? nil : 0, alignment: .top)
                .clipped()
                .opacity(isOpen ? 1 : 0)
                .allowsHitTesting(isOpen)
                .accessibilityHidden(!isOpen)
            }
        }
        .id(rowID)
    }
}

private struct ActionTrayNeedsYouTaskRowView: View {
    let rowID: String
    let todo: TodoItem
    let status: AssistantEntries.Status
    let state: TaskState
    let agents: Int
    let isStarting: Bool
    let activity: AssistantTrayActivity
    let placementWait: String?
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    private var store: TasksStore { .shared }

    var body: some View {
        let lead = store.leadSession(todo)
        let computedSubtitle = ActionTrayFormatting.subtitle(todo, status: status, lead: lead, activity: activity, starting: isStarting, store: store)
        let isOpen = expanded.contains(rowID)
        VStack(alignment: .leading, spacing: 0) {
            ActionTrayOpeningHeader(
                id: rowID,
                title: todo.title,
                detail: activity.isActive && status == .waiting
                    ? StateName.working.text
                    : ActionTrayFormatting.detail(todo, status: status, agents: agents, starting: isStarting, store: store),
                tint: ActionTrayFormatting.tint(status, open: open),
                subtitle: placementWait ?? computedSubtitle,
                subtitleTint: status == .failed || status == .interrupted ? Theme.danger : nil,
                subtitleLines: TurnErrorReason.invalid(lead) ? nil : 1,
                keepsSubtitle: true,
                mark: .task(inNeedsYou: open == .needsYou, status: status, state: state, activityActive: activity.isActive, starting: isStarting),
                expanded: $expanded,
                drawn: $drawn,
                planChoices: $planChoices
            )
            if drawn.contains(rowID) {
                VStack(alignment: .leading, spacing: 0) {
                    if let wait = store.waitLine(todo), status == .waiting, wait != computedSubtitle {
                        Text(wait).font(Theme.Font.caption).foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                            .padding(.leading, Theme.Space.m + Theme.Size.markM + Theme.Space.s)
                            .padding(.trailing, Theme.Space.m)
                            .padding(.bottom, Theme.Space.s)
                            .accessibilityIdentifier("action-tray.wait-line")
                    }
                    ActionTrayActionsView(todo: todo, status: status, lead: lead, removing: $removing)
                    if todo.delivery?.waitsForOwner == true, todo.effectiveDoneAt == nil, status != .interrupted {
                        HStack(spacing: Theme.Space.s) {
                            Color.clear.scaledFrame(width: Theme.Size.markM, height: 0).accessibilityHidden(true)
                            TrayMarkDone(todo: todo)
                        }
                        .font(Theme.Font.captionStrong)
                        .padding(.horizontal, Theme.Space.m)
                        .padding(.bottom, Theme.Space.s)
                    }
                    TrayOpenTaskButton {
                        open = nil
                        TaskNavigationRouter.shared.openTask(todo.id)
                    }
                }
                .frame(height: isOpen ? nil : 0, alignment: .top)
                .clipped()
                .opacity(isOpen ? 1 : 0)
                .allowsHitTesting(isOpen)
                .accessibilityHidden(!isOpen)
            }
        }
        .id(rowID)
        .contextMenu { TaskRemoveMenuItem(todo: todo, state: state, pending: $removing) }
    }
}

private struct ActionTrayInProgressTaskRowView: View {
    let rowID: String
    let todo: TodoItem
    let status: AssistantEntries.Status
    let state: TaskState
    let agents: Int
    let isStarting: Bool
    let activity: AssistantTrayActivity
    let placementWait: String?
    @Binding var open: ActionTray?
    @Binding var removing: TodoItem?
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    private var store: TasksStore { .shared }

    var body: some View {
        let lead = store.leadSession(todo)
        let children = AppModel.shared.assistantShown != nil
            ? store.todos.values.filter { AppModel.shared.sameManager($0.manager, todo.manager) }
            : Array(store.todos.values)
        let steps = RowSteps(todo: todo, lead: lead, children: children, state: { store.state($0) }, usageLimit: status == .usageLimit)
        let said = placementWait ?? ActionTrayFormatting.subtitle(todo, status: status, lead: lead, activity: activity, starting: isStarting, store: store)
        let doing = (status == .working || status == .waiting) && placementWait == nil
            ? steps.summary ?? (steps.opens ? nil : said) : said
        let detailWord = activity.isActive && status == .waiting
            ? StateName.working.text
            : ActionTrayFormatting.detail(todo, status: status, agents: agents, starting: isStarting, store: store)
        let mark = ActionTrayMark.task(inNeedsYou: open == .needsYou, status: status, state: state, activityActive: activity.isActive, starting: isStarting)
        if steps.opens {
            let isOpen = expanded.contains(rowID)
            VStack(alignment: .leading, spacing: 0) {
                ActionTrayOpeningHeader(
                    id: rowID,
                    title: todo.title,
                    detail: detailWord,
                    tint: ActionTrayFormatting.tint(status, open: open),
                    subtitle: steps.line(doing),
                    subtitleTint: status == .failed || status == .interrupted ? Theme.danger : nil,
                    subtitleLines: TurnErrorReason.invalid(lead) ? nil : 1,
                    keepsSubtitle: true,
                    mark: mark,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
                if drawn.contains(rowID) {
                    VStack(alignment: .leading, spacing: 0) {
                        RolePipelineMiniRailIfPresent(todo: todo, status: status)
                        ActionTrayActionsView(todo: todo, status: status, lead: lead, removing: $removing)
                        RowStepsView(steps: steps, onOpenTask: {
                            open = nil
                            TaskNavigationRouter.shared.openTask(todo.id)
                        }, onOpenSubtask: { sub in
                            open = nil
                            TaskNavigationRouter.shared.openTask(sub)
                        })
                    }
                    .padding(.bottom, Theme.Space.xs)
                    .frame(height: isOpen ? nil : 0, alignment: .top)
                    .clipped()
                    .opacity(isOpen ? 1 : 0)
                    .allowsHitTesting(isOpen)
                    .accessibilityHidden(!isOpen)
                }
            }
            .id(rowID)
            .contextMenu { TaskRemoveMenuItem(todo: todo, state: state, pending: $removing) }
        } else {
            VStack(alignment: .leading, spacing: 0) {
                Button {
                    open = nil
                    TaskNavigationRouter.shared.detailTask = todo.id
                } label: {
                    ActionTrayLineView(
                        title: todo.title,
                        detail: detailWord,
                        tint: ActionTrayFormatting.tint(status, open: open),
                        subtitle: steps.line(doing),
                        subtitleTint: status == .failed || status == .interrupted ? Theme.danger : nil,
                        subtitleLines: TurnErrorReason.invalid(lead) ? nil : 1,
                        trail: .open,
                        activity: activity,
                        mark: mark
                    )
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("action-tray.task")
                .contextMenu { TaskRemoveMenuItem(todo: todo, state: state, pending: $removing) }
                RolePipelineMiniRailIfPresent(todo: todo, status: status)
                ActionTrayActionsView(todo: todo, status: status, lead: lead, removing: $removing)
            }
        }
    }
}

private struct ActionTrayAgentRowView: View {
    let agent: DockAgent
    @Binding var open: ActionTray?

    var body: some View {
        Button {
            open = nil
            TaskNavigationRouter.shared.detailAgent = agent.key
        } label: {
            ActionTrayLineView(
                title: agent.title,
                detail: agent.isWaiting ? StateName.needsYou.text : (agent.backgroundWaiting && !agent.activity.isActive ? StateName.taskWaiting.text : StateName.working.text),
                tint: agent.isWaiting ? AgentState.needsYou.tone.text : nil,
                trail: .open,
                activity: agent.activity,
                mark: .agent(isWaiting: agent.isWaiting, activityActive: agent.activity.isActive, backgroundWaiting: agent.backgroundWaiting, state: agent.state)
            )
        }
        .buttonStyle(.plain)
        .accessibilityIdentifier("action-tray.agent")
    }
}

private struct ActionTrayPlanRowView: View {
    let rowID: String
    let planID: String
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        if let plan = TasksStore.shared.plans[planID], let first = plan.tasks.first {
            let isOpen = expanded.contains(rowID)
            VStack(alignment: .leading, spacing: 0) {
                ActionTrayOpeningHeader(
                    id: rowID,
                    title: first.title,
                    detail: plan.tasks.count > 1 ? String(localized: "\(plan.tasks.count) tasks") : String(localized: "Plan"),
                    subtitle: [TaskPlace.machineName(first.machine), first.project].filter { !$0.isEmpty }.joined(separator: " · "),
                    mark: .plan,
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
                if drawn.contains(rowID) {
                    PlanCard(plan: plan, choices: planChoices[rowID], actionsPinned: planChoices[rowID] != nil)
                        .padding(.horizontal, Theme.Space.s)
                        .padding(.bottom, Theme.Space.s)
                        .accessibilityIdentifier("action-tray.plan")
                        .frame(height: isOpen ? nil : 0, alignment: .top)
                        .clipped()
                        .opacity(isOpen ? 1 : 0)
                        .allowsHitTesting(isOpen)
                        .accessibilityHidden(!isOpen)
                }
            }
            .id(rowID)
        }
    }
}

private struct ActionTrayMessageRowView: View {
    let rowID: String
    let feedID: String
    let itemID: String
    let conversation: String
    @Binding var expanded: Set<String>
    @Binding var drawn: Set<String>
    @Binding var planChoices: [String: PlanChoices]

    var body: some View {
        if let item = TasksStore.shared.feed(conversation).first(where: { $0.id == feedID }) {
            let isOpen = expanded.contains(rowID)
            VStack(alignment: .leading, spacing: 0) {
                ActionTrayOpeningHeader(
                    id: rowID,
                    title: [item.sender, item.chat].compactMap { $0?.isEmpty == false ? $0 : nil }.joined(separator: " · "),
                    detail: String(localized: "Draft Reply"),
                    subtitle: (item.text ?? "").split(separator: "\n").first.map(String.init),
                    mark: .message(isMail: item.source == "mail"),
                    expanded: $expanded,
                    drawn: $drawn,
                    planChoices: $planChoices
                )
                if drawn.contains(rowID) {
                    MessageCard(item: item, itemID: itemID)
                        .padding(.horizontal, Theme.Space.s)
                        .padding(.bottom, Theme.Space.s)
                        .accessibilityIdentifier("action-tray.message")
                        .frame(height: isOpen ? nil : 0, alignment: .top)
                        .clipped()
                        .opacity(isOpen ? 1 : 0)
                        .allowsHitTesting(isOpen)
                        .accessibilityHidden(!isOpen)
                }
            }
            .id(rowID)
        }
    }
}

/// A task whose Agent is on its way up: a hollow circle with the caution dot in it.
private struct StartingMark: View {
    var body: some View {
        Circle().strokeBorder(.secondary, lineWidth: Theme.Size.lineMedium)
            .scaledFrame(width: Theme.Size.dotL, height: Theme.Size.dotL)
            .overlay { Circle().fill(Theme.caution).scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS) }
            .accessibilityLabel(String(localized: "Starting [Task Views d14c3a]"))
    }
}

private extension String {
    var nilIfEmpty: String? { isEmpty ? nil : self }
}

extension AssistantTrayActivity {
    /// Workflow phase first, with other work on a separate line when activity is mixed.
    var subtitle: String { [workflowSubtitle, otherSubtitle].filter { !$0.isEmpty }.joined(separator: " · ") }

    var workflowSubtitle: String {
        guard workflowCount > 0 else { return "" }
        return ([String(localized: "Background workflow")] + (workflows.first.map { [$0.phase ?? $0.title] } ?? []))
            .joined(separator: " · ")
    }

    var otherSubtitle: String {
        var parts: [String] = []
        if backgroundTasks > 0 { parts.append(String(localized: "\(backgroundTasks) background tasks running")) }
        if subagents > 0 { parts.append(String(localized: "\(subagents) subagents running")) }
        if parts.isEmpty, workflowCount == 0, reportedBackgroundWork { return String(localized: "Working (Background)") }
        return parts.joined(separator: " · ")
    }
}

/// A tray's activity subtitle: even a long phase cannot cut the workflow's done/started counts.
struct AssistantTrayActivityLine: View {
    var activity: AssistantTrayActivity

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            if activity.workflowCount > 0 {
                HStack(spacing: Theme.Space.xs) {
                    Text(activity.workflowSubtitle).lineLimit(1).truncationMode(.tail)
                    if let counts = activity.workflows.first?.counts {
                        Text("· " + counts).monospacedDigit().lineLimit(1).fixedSize()
                            .layoutPriority(1)
                            .accessibilityIdentifier("action-tray.workflow-progress")
                    }
                    if activity.workflowCount > 1 {
                        Text(String(localized: " · and \(activity.workflowCount - 1) more")).lineLimit(1).fixedSize()
                    }
                }
            }
            if !activity.otherSubtitle.isEmpty {
                Text(activity.otherSubtitle).lineLimit(1)
            }
        }
        .font(Theme.Font.caption)
        .foregroundStyle(.secondary)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("action-tray.activity")
    }
}
