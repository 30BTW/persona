import BeautifulUI
import PersonaKit
import SwiftUI
import PersonaWire

extension InteractionKind {
    var title: String {
        switch self {
        case .question: String(localized: "Persona Has a Question")
        case .plan: String(localized: "Plan Awaiting Approval")
        case .permission: String(localized: "Waiting for Your Approval")
        case .screen: String(localized: "Needs Your Answer")
        case .elicitation: String(localized: "MCP Request")
        }
    }

    var symbol: String {
        switch self {
        case .question: Theme.Icon.questionFilled
        case .plan: Theme.Icon.planFilled
        case .permission: Theme.Icon.waitsForYou
        case .screen: Theme.Icon.terminalFilled
        case .elicitation: Theme.Icon.mcpForm
        }
    }
}

extension Interaction {
    /// The one post-plan mode the card may approve (#3784). Absent, empty, `plan`, and unknown modes keep the legacy choices.
    var recordedPlanThen: String? {
        switch planThen {
        case "default", "acceptEdits", "auto", "bypassPermissions": planThen
        default: nil
        }
    }

    /// Whether the card offers Always: as the manager says where it does (`alwaysHonored`, #3590: its own cards keep
    /// nothing), else on a conversation's card, and on another agent's (Codex) only when it says what always allows.
    /// Outbound cards with sender options or voice-lint hard blocks never offer Always.
    var offersAlways: Bool {
        if hasSenderOptions || hasVoiceLintHardBlocks { return false }
        if let alwaysHonored { return alwaysHonored }
        if agentName != nil { return !(alwaysLabel ?? "").isEmpty }
        return sessionID != ""
    }

    /// The card's symbol: its kind's, a link for an MCP link, or a globe for web publishing.
    var symbol: String {
        if isWebPublish { return Theme.Icon.web }
        return kind == .elicitation && elicitation?.isURL == true ? Theme.Icon.link : kind.symbol
    }

    /// Describe the actual remembered rule, not just the command or file in this request.
    var alwaysScopeDetail: String? {
        if let alwaysLabel, !alwaysLabel.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { return alwaysLabel }
        let keys = alwaysKeys ?? []
        guard agentName == nil || !keys.isEmpty else { return nil }
        if !keys.isEmpty, keys.allSatisfy({ $0.hasPrefix("tool:Read(") && $0.hasSuffix("/**)") }) {
            return String(localized: "All reads in this directory in this conversation")
        }
        if !keys.isEmpty, keys.allSatisfy({ $0.hasPrefix("tool:Edit(") && $0.hasSuffix("/**)") }) {
            return String(localized: "All file edits in this directory in this conversation")
        }
        if keys.isEmpty || keys.allSatisfy({ $0 == "tool:" + (toolName ?? "") }) {
            if toolName == "Bash" {
                return String(localized: "Every shell command in this conversation, not only this one — including later commands that change or delete files")
            }
            return String(localized: "All uses of this tool in this conversation")
        }
        return String(localized: "The approved scope remains allowed in this conversation")
    }

    /// The agent's name on a card not from Claude Code.
    var agentName: String? {
        switch agent {
        case "codex": "Codex"
        case "traex", "traecli", "trae-cli": Session.traeCLIName
        case MachineEngine.paseo.rawValue where agentLabelHint.map(Session.isTraeCLIName) == true: Session.traeCLIName
        case nil, "", "claude": nil
        default: agentLabelHint ?? agent
        }
    }

    /// The card names only the engine that runs its agent, not the provider (`Session.namesOnlyEngine`).
    var namesOnlyEngine: Bool { Session.namesOnlyEngine(agent: agent, label: agentLabelHint) }

    /// `agentName`, with the provider's name from `session`'s row where the card names only the engine (#8144).
    func agentName(session: Session?) -> String? {
        guard let name = agentName else { return nil }
        guard namesOnlyEngine, let session else { return name }
        return session.agentLabel
    }

    /// The line under a card's title in a list: its session's title; a sessionless card says where it comes from.
    func placeLine(machine: String?, sessionTitleOverride: String? = nil) -> String {
        if requestHomeKey != sessionKey {
            let title = sessionTitle?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            if foldedAs == SideFold.side || foldedSide != nil, !title.isEmpty {
                return String(localized: "From Side Session · \(title)")
            }
            if isConversationReplyFallback, !title.isEmpty {
                return String(localized: "From conversation “\(title)” [Message Source]")
            }
            let name = title.isEmpty ? String(localized: "Subagent task [Child Session]") : title
            return String(localized: "From subagent · \(name)")
        }
        let mark = (agentLabelHint ?? "").isEmpty ? String(localized: "Script") : nil
        let parts: [String?] = isSessionless ? [mark, sessionlessPlace, machine] : [sessionTitleOverride ?? sessionTitle, machine]
        return parts.compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
    }
}

// MARK: - Shared form answer state

/// Shared answer-submission state, delivery-lock / failure derivation, and skip/retry coordination across Classic and
/// BeautifulUI Question, Plan, Permission, and Screen forms. Kept as a value type so `@State` initialization stays free.
@MainActor
struct InteractionAnswerState {
    struct Context {
        let answerLocked: Bool
        let isSending: Bool
        let failure: String?
        let actions: CardActions.AgentCard
        let canSkip: Bool
        let showsDelegateNotes: Bool
        let sendingKey: String?
        let isSkipping: Bool

        var canSend: Bool { !cardLocked && !answerLocked && !isSending }
        var showsFailure: Bool { failure != nil && !isSending }
        fileprivate let cardLocked: Bool
    }

    /// Active local submission key (`"submit"`, `"skip"`, `"retry"`, or a screen option key).
    var sendingKey: String?
    /// True while a Skip (`.cancelled`) request started by this form is in flight.
    var isSkipping = false
    /// Measured height of `AnswerFailureRow` while visible, used to bound scrollable form height.
    var failureHeight: CGFloat = 0
    /// Measured height of `DelegateNotes` while visible inside a form.
    var notesHeight: CGFloat = 0

    var localSending: Bool { sendingKey != nil }

    func context(for interaction: Interaction, in model: AppModel, localOnly: Bool = false, cardLocked: Bool = false) -> Context {
        let answerLocked = interaction.answerDeliveryState?.blocksAnswer == true
        let isSending = !answerLocked && (localSending || model.answerProgress(interaction.uid) == .sending)
        let failure = answerLocked ? nil : model.answerFailure(interaction.uid)
        let actions = CardActions.agentCard(interaction, localOnly: localOnly)
        let canSkip = !cardLocked && actions.skip != nil
        let showsDelegateNotes = interaction.isDelegating || interaction.delegate != nil
        return Context(
            answerLocked: answerLocked,
            isSending: isSending,
            failure: failure,
            actions: actions,
            canSkip: canSkip,
            showsDelegateNotes: showsDelegateNotes,
            sendingKey: sendingKey,
            isSkipping: isSkipping,
            cardLocked: cardLocked
        )
    }

    @discardableResult
    static func resolve(
        _ state: Binding<InteractionAnswerState>,
        interaction: Interaction,
        resolution: Resolution,
        in model: AppModel,
        key: String = "submit",
        cardLocked: Bool = false,
        haptic: Bool = false,
        beforeSend: (() -> Void)? = nil
    ) -> Task<Void, Never>? {
        let ctx = state.wrappedValue.context(for: interaction, in: model, cardLocked: cardLocked)
        guard ctx.canSend else { return nil }
        if haptic { Haptics.tap() }
        beforeSend?()
        state.wrappedValue.sendingKey = key
        return Task { @MainActor in
            await model.resolve(interaction, resolution)
            state.wrappedValue.sendingKey = nil
        }
    }

    @discardableResult
    static func skip(
        _ state: Binding<InteractionAnswerState>,
        interaction: Interaction,
        in model: AppModel,
        localOnly: Bool,
        cardLocked: Bool,
        beforeSend: (() -> Void)? = nil
    ) -> Task<Void, Never>? {
        let ctx = state.wrappedValue.context(for: interaction, in: model, localOnly: localOnly, cardLocked: cardLocked)
        guard ctx.canSkip, !ctx.isSending, !ctx.answerLocked else { return nil }
        beforeSend?()
        state.wrappedValue.sendingKey = "skip"
        state.wrappedValue.isSkipping = true
        return Task { @MainActor in
            await model.resolve(interaction, .cancelled)
            state.wrappedValue.isSkipping = false
            state.wrappedValue.sendingKey = nil
        }
    }

    @discardableResult
    static func retry(
        _ state: Binding<InteractionAnswerState>,
        interaction: Interaction,
        in model: AppModel,
        cardLocked: Bool
    ) -> Task<Void, Never>? {
        let ctx = state.wrappedValue.context(for: interaction, in: model, cardLocked: cardLocked)
        guard !cardLocked, !ctx.isSending, !ctx.answerLocked else { return nil }
        state.wrappedValue.sendingKey = "retry"
        return Task { @MainActor in
            await model.retryAnswer(interaction)
            state.wrappedValue.sendingKey = nil
        }
    }

    @discardableResult
    static func answerScreen(
        _ state: Binding<InteractionAnswerState>,
        interaction: Interaction,
        resolution: Resolution,
        in model: AppModel,
        key: String,
        answer: String?,
        move: Int = 1,
        waits: Bool = true,
        cardLocked: Bool
    ) -> Task<Void, Never>? {
        let ctx = state.wrappedValue.context(for: interaction, in: model, cardLocked: cardLocked)
        guard ctx.canSend else { return nil }
        Haptics.tap()
        state.wrappedValue.sendingKey = key
        return Task { @MainActor in
            await model.answerScreen(interaction, resolution, move: move, answer: answer, waits: waits)
            state.wrappedValue.sendingKey = nil
        }
    }

    @discardableResult
    static func walkScreen(
        _ state: Binding<InteractionAnswerState>,
        interaction: Interaction,
        to step: Int,
        in model: AppModel,
        cardLocked: Bool
    ) -> Task<Void, Never>? {
        let ctx = state.wrappedValue.context(for: interaction, in: model, cardLocked: cardLocked)
        guard ctx.canSend else { return nil }
        Haptics.tap()
        state.wrappedValue.sendingKey = "walk"
        return Task { @MainActor in
            await model.walkScreen(interaction, to: step)
            state.wrappedValue.sendingKey = nil
        }
    }
}

/// Renders `DelegateNotes` when the interaction carries delegation state and reports its height into `InteractionAnswerState`.
struct InteractionDelegateNotesRow: View {
    var interaction: Interaction
    @Binding var state: InteractionAnswerState

    var body: some View {
        if interaction.isDelegating || interaction.delegate != nil {
            DelegateNotes(interaction: interaction)
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { state.notesHeight = $0 }
        }
    }
}

/// Renders `AnswerFailureRow` when an answer attempt failed and is not currently retrying, wiring Retry through
/// `InteractionAnswerState` and reporting height for scroll capping.
struct InteractionFailureSection: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardLocked) private var cardLocked
    var interaction: Interaction
    @Binding var state: InteractionAnswerState

    var body: some View {
        let ctx = state.context(for: interaction, in: model, cardLocked: cardLocked)
        if let failure = ctx.failure, !ctx.isSending {
            AnswerFailureRow(message: failure) {
                InteractionAnswerState.retry($state, interaction: interaction, in: model, cardLocked: cardLocked)
            }
            .disabled(cardLocked)
            .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { state.failureHeight = $0 }
        }
    }
}

/// "Sending…" on the row (or the button) whose answer is on its way (#6279).
struct SendingMark: View {
    var body: some View {
        HStack(spacing: Theme.Space.sm) {
            ProgressView().controlSize(.small)
            Text("Sending…").font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
        }
        .accessibilityElement(children: .combine)
    }
}

/// What the hub says about delivery while it still holds the question (#18270, #19397).
struct AnswerDeliveryRow: View {
    var interaction: Interaction
    var canInterrupt = false
    var interrupting = false
    var onSend: () -> Void = {}

    private var queuedAt: Date? {
        guard interaction.answerDeliveryState == .queued,
              let at = interaction.answerQueuedAt, at.isMeaningful else { return nil }
        return at
    }

    private var showsInterruptButton: Bool {
        canInterrupt && interaction.canInterruptQueuedAnswer
    }

    var body: some View {
        if showsInterruptButton {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                statusText
                Button(action: onSend) {
                    HStack(spacing: Theme.Space.xs) {
                        if interrupting {
                            ProgressView().controlSize(.mini)
                        }
                        Text("Interrupt and deliver")
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .themedButton()
                .controlSize(.small)
                .disabled(interrupting)
                .accessibilityIdentifier("answer-delivery-interrupt")
            }
        } else {
            statusText
        }
    }

    @ViewBuilder private var statusText: some View {
        if queuedAt != nil {
            VisibleTimelineView(interval: 1) { now in
                statusLabel(now: now)
            }
        } else {
            statusLabel(now: .now)
        }
    }

    private func statusLabel(now: Date) -> some View {
        Text(AnswerDelivery.statusLine(for: interaction, now: now) ?? "")
            .font(Theme.Font.caption)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityIdentifier("answer-delivery")
    }
}

/// A question whose answer failed: the error and Retry, under the card's options, which keep what was picked (#6279).
struct AnswerFailureRow: View {
    var message: String
    var retry: () -> Void

    var body: some View {
        HStack(alignment: .center, spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.errorFilled).font(Theme.Font.labelStrong).foregroundStyle(Theme.danger)
            Text("Couldn't send: \(message)")
                .font(Theme.Font.caption).foregroundStyle(Theme.danger)
                .lineLimit(2).fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            Button { retry() } label: { Text("Retry").lineLimit(1) }
                .themedButton(prominent: true)
                .controlSize(.regular)
        }
        .accessibilityElement(children: .contain)
    }
}

// MARK: - InteractionPreviewCard presentation & logic

extension InteractionPreviewCard {
    var previewHeader: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(interaction.symbol)
                    .foregroundStyle(StatusPalette.needsYou.dot)
                    .scaledFrame(width: Theme.Size.icon)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(title).font(Theme.Font.heading).lineLimit(2)
                    if showsPlace {
                        Text(interaction.placeLine(machine: machine, sessionTitleOverride: sessionTitleOverride))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                Spacer()
                ThemedIcon(Theme.Icon.disclosure).font(Theme.Font.labelStrong).foregroundStyle(.tertiary)
            }
            if !summary.isEmpty {
                Text(summary)
                    .font(Theme.Font.body).lineHeight(.body)
                    .lineLimit(3)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .modifier(UnderTitle())
            }
            if let detail, !detail.isEmpty {
                Text(detail)
                    .font(Theme.Font.code)
                    .foregroundStyle(.secondary)
                    .lineLimit(3)
                    .padding(Theme.Space.s)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
                    .modifier(UnderTitle())
            }
        }
        .contentShape(.rect)
    }

    struct UnderTitle: ViewModifier {
        func body(content: Content) -> some View {
            content
        }
    }

    struct PreviewChrome: ViewModifier {
        var on: Bool
        func body(content: Content) -> some View {
            if on { content.card() } else { content.padding(.vertical, Theme.Space.xs) }
        }
    }

    var title: String {
        if interaction.heldMessage != nil { return HeldMessage.kicker }
        if interaction.kind == .screen, let d = interaction.screenDialog {
            return d.commandAsk != nil ? String(localized: "\(agentLabel) Is Waiting for Your Approval") : String(localized: "\(agentLabel) Has a Question")
        }
        return interaction.title
    }

    var detail: String? {
        guard interaction.kind == .screen else { return nil }
        if let held = interaction.heldMessage { return held.text.isEmpty ? nil : held.text }
        if let d = interaction.screenDialog {
            if let ask = d.commandAsk { return ask.command }
            return d.detail.map { ScreenParser.plainLines($0, max: 3) }
        }
        return ScreenParser.waitingOn(interaction.screen ?? "")
    }

    var summary: String { interaction.heldMessage?.title ?? interaction.askLine(includeToolName: true) ?? "" }

    enum QuickPermissionPresentation: Equatable, Sendable {
        case openToFillIn
        case openToReview
        case quickAllowDeny
    }

    nonisolated static func permissionPresentation(for interaction: Interaction) -> QuickPermissionPresentation {
        guard interaction.requiresInput else { return .quickAllowDeny }
        return interaction.requiresFieldInput ? .openToFillIn : .openToReview
    }

    var canInterruptQueuedAnswer: Bool {
        interaction.answerableHere
            && (blocked ?? interaction.codexSourceBlock) == nil
            && interaction.canInterruptQueuedAnswer
            && model.canAnswer(interaction)
    }

    var isInterruptingQueuedAnswer: Bool {
        interruptingUID == interaction.uid || model.isInterruptingAnswer(interaction.uid)
    }

    func sendQueuedInterrupt() {
        guard canInterruptQueuedAnswer, !isInterruptingQueuedAnswer else { return }
        Haptics.tap()
        let uid = interaction.uid
        interruptingUID = uid
        Task {
            defer {
                if interruptingUID == uid { interruptingUID = nil }
            }
            await model.interruptQueuedAnswer(interaction)
        }
    }
}

/// What a card its task's supervisor holds shows in place of its answers (`Interaction.supervisorHeld`).
struct SupervisorHeldNote: View {
    var compact = false
    var request: String?

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if !compact, let request, !request.isEmpty {
                Text(request)
                    .font(Theme.Font.body)
                    .lineLimit(4)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("interaction.supervisor-held.request")
            }
            note
        }
    }

    private var note: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            ThemedIcon(Theme.Icon.view)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text("Supervisor is handling this")
                    .font(Theme.Font.captionStrong)
                if !compact {
                    Text("This went to its task's supervisor first. It comes to you only if the supervisor passes it up.")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            Spacer(minLength: 0)
        }
        .padding(compact ? Theme.Space.s : Theme.Space.m)
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("interaction.supervisor-held")
    }
}

struct RecommendedTag: View {
    var body: some View { Chip(text: String(localized: "Recommended"), look: .tint(Theme.ai)) }
}

struct QuestionsLeft: PreferenceKey {
    static let defaultValue: Int? = nil
    static func reduce(value: inout Int?, nextValue: () -> Int?) { value = nextValue() ?? value }
}

@Observable final class CardSources {
    var items: [String: String] = [:]
    @ObservationIgnored var open: ((String) -> Void)?

    func opener(for interaction: String) -> (() -> Void)? {
        guard let item = items[interaction], let open else { return nil }
        return { open(item) }
    }
}

extension EnvironmentValues {
    @Entry var cardSources: CardSources? = nil
}

struct CardFormKeepsEnd: PreferenceKey {
    static let defaultValue = false
    static func reduce(value: inout Bool, nextValue: () -> Bool) { value = value || nextValue() }
}

// MARK: - InteractionPanel sizing, routing & helpers

extension InteractionPanel {
    var delivery: AnswerDelivery? { interaction.answerDeliveryState }
    var answerLocked: Bool { delivery?.blocksAnswer == true }
    var isCardToRead: Bool { interaction.codexSourceBlock?.isAnswerInApp == true }
    var isLocked: Bool { locked || interaction.codexSourceBlock != nil }

    var separatesReadingFromAnswering: Bool {
        switch interaction.kind {
        case .question, .plan, .screen:
            return true
        case .permission:
            return interaction.agentName != nil
                || (!interaction.isSecretRun && !interaction.isSecretHandoff && !interaction.requiresFieldInput)
        case .elicitation:
            return false
        }
    }

    var actions: CardActions.AgentCard { CardActions.agentCard(interaction, localOnly: localOnly) }

    var handBackUnderBody: CardActions.Drawn? {
        guard !isLocked, !isCardToRead, interaction.kind != .question, !ElicitationForm.handsBackInPlace(interaction) else { return nil }
        return actions.handBack
    }

    func cap(for available: CGFloat) -> CGFloat {
        guard available > 0, headerHeight > 0 else { return .infinity }
        let row = headerAway ? 0 : headerHeight + Theme.Space.m
        let line = suggestionHeight > 0 ? suggestionHeight + Theme.Space.m : 0
        let back = handBackUnderBody != nil && handBackHeight > 0 ? handBackHeight + Theme.Space.m : 0
        let deliveryLine = delivery != nil ? deliveryHeight + Theme.Space.m : 0
        let top = grabber == nil ? Theme.Space.m : Theme.Space.l
        return max(available - row - line - back - deliveryLine - top - Theme.Space.l, Theme.Size.tapTarget)
    }

    var fitsCap: CGFloat { cap(for: fits) }
    var areaCap: CGFloat { cap(for: area) }

    var formCap: CGFloat {
        #if os(iOS)
        let ratio: CGFloat = (horizontalSizeClass == .regular && interaction.kind == .question) ? 0.72 : 0.55
        #else
        let ratio: CGFloat = 0.55
        #endif
        return min(room > 0 && !takesArea ? room * ratio : .infinity, fitsCap, areaCap)
    }

    var ownsScroll: Bool {
        if isCardToRead { return true }
        return switch interaction.kind {
        case .question, .plan: true
        case .permission: !interaction.requiresFieldInput && !interaction.isSecretHandoff
        case .screen: interaction.heldMessage != nil || (StyleSpec.current.components != .beautiful && interaction.screenDialog != nil)
        case .elicitation: false
        }
    }

    var headerAway: Bool {
        guard fits > 0, headerHeight > 0, !collapsed else { return false }
        return fits - headerHeight - Theme.Space.m - Theme.Space.m - Theme.Space.l < Theme.Size.box120
    }

    var grabber: CardResize? { collapsed || headerAway ? nil : resize }

    func handBack() {
        guard !isLocked, !isCardToRead, !handingBack else { return }
        Haptics.tap()
        handingBack = true
        Task {
            await model.resolve(interaction, .dismissed)
            handingBack = false
        }
    }

    var canInterruptQueuedAnswer: Bool {
        interaction.answerableHere
            && !isLocked
            && !isCardToRead
            && interaction.canInterruptQueuedAnswer
            && model.canAnswer(interaction)
    }

    var isInterruptingQueuedAnswer: Bool {
        interruptingUID == interaction.uid || model.isInterruptingAnswer(interaction.uid)
    }

    func sendQueuedInterrupt() {
        guard canInterruptQueuedAnswer, !isInterruptingQueuedAnswer else { return }
        Haptics.tap()
        let uid = interaction.uid
        interruptingUID = uid
        Task {
            defer {
                if interruptingUID == uid { interruptingUID = nil }
            }
            await model.interruptQueuedAnswer(interaction)
        }
    }

    func toggleFold() {
        Haptics.tap()
        if let dock { return dock.collapse() }
        withAnimation(Theme.Motion.standard) { collapsed.toggle() }
    }

    var noSkip: QuestionDockLogic.NoSkip? {
        guard dock != nil, interaction.answerableHere else { return nil }
        return QuestionDockLogic.noSkip(kind: interaction.kind, command: interaction.screenDialog?.commandAsk != nil,
                                        canSkip: headerSkip != nil || interaction.canCancel == true,
                                        terminalOnly: interaction.terminalOnly == true)
    }

    static func noSkipReason(_ reason: QuestionDockLogic.NoSkip) -> String {
        switch reason {
        case .terminal: String(localized: "This request can't be skipped here. Choose Reply in Chat to answer it.")
        case .permission: String(localized: "This request can't be skipped. Choose Deny to stop it.")
        case .plan: String(localized: "This is a plan approval. Send it back to stop it from going ahead.")
        }
    }

    var foldedQuestionsLeft: Int? {
        guard !isCardToRead, interaction.kind == .question, let count = interaction.questions?.count, count > 1 else { return nil }
        let left = questionsLeft ?? count
        return left > 0 ? left : nil
    }

    @ViewBuilder var form: some View {
        if !interaction.answerableHere {
            SupervisorHeldNote(request: interaction.askLine(includeToolName: true))
        } else if isCardToRead {
            if interaction.kind != .question, interaction.delegate != nil { DelegateNotes(interaction: interaction) }
            CardToReadForm(interaction: interaction, showFullPlan: $showFullPlan)
        } else {
            if interaction.kind != .question, interaction.delegate != nil { DelegateNotes(interaction: interaction) }
            answerForm
                .environment(\.cardLocked, isLocked)
                .disabled(answerLocked || (isLocked && !separatesReadingFromAnswering))
        }
    }

    @ViewBuilder var answerForm: some View {
        switch interaction.kind {
        case .question:
            if interaction.isWebPublish {
                WebPublishConfirmCard(interaction: interaction).id(interaction.uid)
            } else if interaction.isSessionReview, let q = interaction.questions?.first, q.options.count == 2 {
                SessionReviewCard(interaction: interaction).id(interaction.uid)
            } else {
                QuestionForm(interaction: interaction)
            }
        case .plan: PlanForm(interaction: interaction, showFull: $showFullPlan)
        case .permission:
            if interaction.agentName != nil { AgentPermissionForm(interaction: interaction) } else { PermissionForm(interaction: interaction) }
        case .screen: ScreenForm(interaction: interaction)
        case .elicitation: ElicitationForm(interaction: interaction).id(interaction.uid)
        }
    }

    var previewText: String {
        switch interaction.kind {
        case .question:
            if interaction.isWebPublish, let title = interaction.webPublishPayload?.title, !title.isEmpty {
                return title
            }
            if isCardToRead {
                return ReadQuestions.parse(interaction).first?.question ?? interaction.questions?.first?.question ?? ""
            }
            return interaction.questions?.first?.question ?? ""
        case .plan: return PlanText.title(interaction.plan ?? "")
        case .permission: return interaction.permissionTarget ?? ""
        case .screen: return interaction.askLine(includeToolName: false) ?? ""
        case .elicitation: return interaction.elicitation?.message ?? ""
        }
    }

    var panelTitle: String {
        if interaction.heldMessage != nil { return HeldMessage.kicker }
        if isCardToRead, interaction.kind == .question, ReadQuestions.isMulti(interaction) {
            return String(localized: "The Agent Has Several Questions")
        }
        if interaction.kind == .screen, let d = interaction.screenDialog {
            let name = model.session(interaction.sessionKey)?.agentLabel ?? "Claude"
            return d.commandAsk != nil ? String(localized: "\(name) Is Waiting for Your Approval") : String(localized: "\(name) Has a Question")
        }
        return interaction.title(session: interaction.namesOnlyEngine ? model.session(interaction.sessionKey) : nil)
    }
}

struct HeaderSkip: Equatable {
    var id: String
    var occurrence: String?
    var sending: Bool
    var skipping: Bool
    var action: @MainActor () -> Void
    static func == (a: Self, b: Self) -> Bool {
        a.id == b.id && a.occurrence == b.occurrence && a.sending == b.sending && a.skipping == b.skipping
    }
}

struct HeaderSkipKey: PreferenceKey {
    static var defaultValue: HeaderSkip? { nil }
    static func reduce(value: inout HeaderSkip?, nextValue: () -> HeaderSkip?) { value = value ?? nextValue() }
}

extension EnvironmentValues {
    @Entry var cardHeaderTakesSkip = false
}

/// A card on no session (`personad ask` outside herdr, #4059), answered where it is listed: there is no chat to open for
/// it. It goes away once answered (here or anywhere else).
struct SessionlessCardSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    var interaction: Interaction

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    InteractionPanel(interaction: interaction, locked: !model.canAnswer(interaction))
                    if let blocked = interaction.answerBlock(session: nil) {
                        CardBlockedLine(block: blocked, key: interaction.sessionKey)
                    }
                }
                .padding(.horizontal, Theme.Space.page)
                .padding(.vertical, Theme.Space.l)
            }
            .themedPage()
            .navigationTitle(interaction.sessionlessPlace ?? String(localized: "Script"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { dismiss() }
            }
        }
        .presentationDetents([.medium, .large])
        .onChange(of: model.interactions[interaction.uid] != nil) { _, pending in
            if !pending { dismiss() }
        }
    }
}
