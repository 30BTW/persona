import BeautifulUI
import PersonaKit
import SwiftUI
import PersonaWire

extension Interaction {
    /// The assistant asks through its ask_user tool: it is Persona asking, not a Claude Code agent; a Codex card names
    /// Codex.
    var title: String { title(session: nil) }

    /// `title`, its agent named as `session`'s row names it where the card names only the engine that runs it
    /// (`agentName(session:)`, #8144).
    func title(session: Session?) -> String {
        // Its task's supervisor holds it (`supervisorHeld`): not the user's to answer yet, so not "waiting for you" (#38758).
        if supervisorHeld { return String(localized: "The Supervisor Is Handling This Request [Supervisor Held]") }
        if isWebPublish {
            return webPublishPayload?.targetArtifactID != nil
                ? String(localized: "Update Published Page [Web Publishing]")
                : String(localized: "Publish Web Page [Web Publishing]")
        }
        if isSessionReview { return String(localized: "Independent Review") }
        if Supervision.tool(toolName, input: toolInput) == "ask_user" { return String(localized: "Persona Has a Question") }
        if isSecretRun { return secretRunTitle }
        if isSecretHandoff {
            let request = SecretHandoffRequest(toolInput)
            if request.isAppFill { return String(localized: "Fill Passwords Into an App?") }
            if request.isFill { return String(localized: "Fill Passwords Into a Website?") }
        }
        if kind == .elicitation {
            return elicitation?.isURL == true ? String(localized: "MCP Link Needs You") : String(localized: "MCP Form Needs You")
        }
        if let name = agentName(session: session) {
            switch kind {
            case .question: return String(localized: "\(name) Has a Question")
            case .permission: return String(localized: "\(name) Is Waiting for Your Approval")
            default: break
            }
        }
        // Claude Code's own question tool, from a card that names no other agent (#24745): Claude asks, not Persona,
        // whose questions are its ask_user and its manager's cards (persona_triage, persona_tool_loop, a follow-up).
        if kind == .question, agent == "claude" || toolName == Self.claudeQuestionTool {
            return String(localized: "Claude Has a Question")
        }
        return kind.title
    }

    /// Claude Code's tool for asking the user (`AskUserQuestion`).
    static let claudeQuestionTool = "AskUserQuestion"
}

// MARK: - Governed interactive host views
//
// Core UI Governance anchors interactive controls (`Button`, `onTapGesture`, custom action buttons) and visibility
// sources in `InteractionViews.swift`. Non-action layout, presentation, BUI `ApprovalCard` forms, `InteractionAnswerState`,
// and pure helpers live in `InteractionPreviewAndPanel.swift`, `QuestionFormViews.swift`, `PlanAndPermissionForms.swift`,
// and `ScreenFormViews.swift`.

/// Compact card on the chat list: enough context plus one-tap answers for simple questions. A terminal dialog
/// reads like the chat's panel: its question, the command it is about, its options as quick answers.
struct InteractionPreviewCard: View {
    @Environment(AppModel.self) var model
    var interaction: Interaction
    /// Its machine's name and its agent's label ("Claude", "Codex"): given, not read here. The Agents list holds what
    /// it shows still while it is scrolled (`AgentsFeed`); a card reading them itself was drawn again with every
    /// push, measured itself anew, and the list moved under the finger.
    var machine: String?
    var agentLabel = "Claude"
    /// The list's cell is the card (same width and corners as the agents' rows): no chrome of its own.
    var inCell = false
    /// Under its session's first card in the Agents list (`AgentsNeedsYou`), a card does not repeat the session's place.
    var showsPlace = true
    /// Optional promoted herdr tab name override when `use_herdr_tab_name` is on (#13899).
    var sessionTitleOverride: String? = nil
    /// Why this card cannot be answered from here (`Interaction.answerBlock`), when known by the caller.
    var blocked: AnswerBlock? = nil
    @State var interruptingUID: String? = nil
    var open: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            if interaction.contextView != nil || interaction.hasQuestionBody {
                Button(action: open) { previewHeader }
                    .buttonStyle(.plain)
            } else {
                previewHeader
            }
            if interaction.kind == .question, let question = interaction.questions?.first,
               let preview = QuestionBodyPreview(question: question) {
                preview.id(question.id)
            }
            if let context = interaction.contextView {
                QuestionContextEvidence(context: context).id(interaction.uid)
            }
            quickActions.disabled(interaction.answerDeliveryState?.blocksAnswer == true)
            if interaction.answerDeliveryState != nil {
                AnswerDeliveryRow(
                    interaction: interaction,
                    canInterrupt: canInterruptQueuedAnswer,
                    interrupting: isInterruptingQueuedAnswer,
                    onSend: { sendQueuedInterrupt() }
                )
            }
        }
        .modifier(PreviewChrome(on: !inCell))
        .contentShape(.rect)
        .gesture(TapGesture().onEnded { _ in open() }, isEnabled: interaction.contextView == nil && !interaction.hasQuestionBody)
    }

    @ViewBuilder private var quickActions: some View {
        // A card its task's supervisor holds is not the user's to answer: no buttons, a line saying who has it.
        if !interaction.answerableHere {
            SupervisorHeldNote(compact: true).modifier(UnderTitle())
        } else if let block = blocked ?? interaction.codexSourceBlock {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                if block.isAnswerInApp {
                    ThemedIcon(Theme.Icon.machine)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                }
                Text(block.message)
                    .font(Theme.Font.caption)
                    .foregroundStyle(block.isAnswerInApp ? AnyShapeStyle(.secondary) : AnyShapeStyle(Theme.cautionText))
                    .fixedSize(horizontal: false, vertical: true)
            }
            .modifier(UnderTitle())
            .accessibilityIdentifier("interaction-preview-blocked")
        } else {
            quickAnswers
        }
    }

    @ViewBuilder private func openButton(_ title: String) -> some View {
        Button { open() } label: {
            Text(title).lineLimit(1)
        }
        .themedButton(prominent: true)
    }

    @ViewBuilder private var quickAnswers: some View {
        switch interaction.kind {
        case .question:
            if interaction.isWebPublish || interaction.hasQuestionBody || interaction.requiresFullCardReview {
                openButton(String(localized: "Open to Review"))
            } else if !interaction.isSessionReview, let qs = interaction.questions, qs.count == 1, let q = qs.first, !q.multiSelect, q.options.count <= 4 {
                FlowButtons(labels: q.options.map(\.label)) { label in
                    Task { await model.resolve(interaction, Resolution(answers: [q.question: label])) }
                }
            }
        case .permission:
            switch Self.permissionPresentation(for: interaction) {
            case .openToFillIn:
                openButton(String(localized: "Open to Fill In"))
            case .openToReview:
                openButton(String(localized: "Open to Review"))
            case .quickAllowDeny:
                HStack {
                    Button(interaction.agentName == nil ? String(localized: "Allow [Notification Actions ce7ef2]") : String(localized: "Approve [Interaction Views 905819]")) { Task { await model.resolve(interaction, Resolution(allow: true)) } }
                        .themedButton(prominent: true)
                    Button("Deny") { Task { await model.resolve(interaction, Resolution(allow: false)) } }
                        .themedButton()
                }
                .controlSize(.small)
            }
        case .screen:
            if interaction.requiresFullCardReview {
                openButton(String(localized: "Open to Review"))
            } else if let held = interaction.heldMessage {
                if held.pressable, let deliver = held.held.deliver, let deny = held.held.deny {
                    HStack {
                        Button(String(localized: "Deliver [Held Message]")) { Task { await model.resolve(interaction, Resolution(option: deliver)) } }
                            .themedButton(prominent: true)
                        Button(String(localized: "Don't Deliver [Held Message]")) { Task { await model.resolve(interaction, Resolution(option: deny)) } }
                            .themedButton()
                    }
                    .controlSize(.small)
                }
            } else if interaction.dialog != nil, let d = interaction.screenDialog, let pair = d.allowDeny {
                HStack {
                    Button(String(localized: "Allow [Notification Actions ce7ef2]")) { Task { await model.resolve(interaction, Resolution(option: pair.allow.key)) } }
                        .themedButton(prominent: true)
                    Button("Deny") { Task { await model.resolve(interaction, Resolution(option: pair.deny.key)) } }
                        .themedButton()
                }
                .controlSize(.small)
            } else if interaction.dialog != nil, let d = interaction.screenDialog {
                let plain = d.options.filter { $0.kind == .plain }
                if !d.multi, (1...4).contains(plain.count) {
                    FlowButtons(labels: plain.map(\.label)) { label in
                        guard let opt = plain.first(where: { $0.label == label }) else { return }
                        Task { await model.resolve(interaction, Resolution(option: opt.key)) }
                    }
                }
            }
        default:
            EmptyView()
        }
    }
}

struct FlowButtons: View {
    var labels: [String]
    var action: (String) -> Void

    var body: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                ForEach(labels, id: \.self) { label in
                    let (text, recommended) = QuestionForm.display(label)
                    Button { action(label) } label: {
                        HStack(spacing: Theme.Space.sm) {
                            Text(text).lineLimit(1)
                            if recommended { RecommendedTag() }
                        }
                    }
                    .themedButton()
                    .controlSize(.small)
                    .accessibilityLabel(text + (recommended ? String(localized: ", recommended", comment: "Accessibility suffix: the recommended option") : ""))
                }
            }
        }
        .scrollClipDisabled()
    }
}

/// Full interaction UI pinned above the composer in a chat. Capped in height (scrolls inside) and collapsible,
/// so a long question never hides the conversation it is about.
struct InteractionPanel: View {
    @Environment(AppModel.self) var model
    var interaction: Interaction
    /// Whose card it is when it is not the chat's own session's: a side session's card in its parent's chat (#7944).
    var from: String? = nil
    /// True when the card cannot be answered from here (`!card.enabled`, #41220): answer controls are disabled while
    /// reading controls (full plan, full command, diffs, Details, question paging, text selection) stay usable.
    var locked = false
    @Environment(\.cardLocalOnly) var localOnly
    #if os(iOS)
    @Environment(\.horizontalSizeClass) var horizontalSizeClass
    #endif
    @State var collapsed = false
    @State var formHeight: CGFloat = 0
    @Environment(\.cardRoom) var room
    @Environment(\.cardFits) var fits
    @Environment(\.cardArea) var area
    @Environment(\.cardTakesArea) var takesArea
    @State var headerHeight: CGFloat = 0
    @State var showFullPlan = false
    @State var keepsEnd = false
    @State var formPosition = ScrollPosition(edge: .top)
    @State var suggestionHeight: CGFloat = 0
    @State var deliveryHeight: CGFloat = 0
    @State var questionsLeft: Int?
    @Environment(\.cardSources) var sources
    @Environment(\.cardResize) var resize
    @State var headerSkip: HeaderSkip?
    @Environment(\.cardDock) var dock
    @State var handBackHeight: CGFloat = 0
    @State var handingBack = false
    @State var interruptingUID: String? = nil

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if let grabber { CardGrabber(resize: grabber) }
            if !headerAway { header }
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                if ownsScroll {
                    form.environment(\.cardFormCap, formCap)
                        .environment(\.cardHeaderTakesSkip, !headerAway)
                        .transition(.opacity)
                } else {
                    ScrollView {
                        form.onGeometryChange(for: CGFloat.self) { $0.size.height } action: { formHeight = $0 }
                    }
                    .scrollBounceBehavior(.basedOnSize)
                    .scrollPosition($formPosition)
                    .defaultScrollAnchor(keepsEnd ? .bottom : nil, for: .sizeChanges)
                    .onPreferenceChange(CardFormKeepsEnd.self) { keep in
                        keepsEnd = keep
                        if keep { withAnimation(Theme.Motion.standard) { formPosition.scrollTo(edge: .bottom) } }
                    }
                    .onDisappear {
                        keepsEnd = false
                        formPosition = ScrollPosition(edge: .top)
                    }
                    .frame(height: room > 0 ? min(formHeight == 0 ? room : formHeight, formCap) : nil)
                    .transition(.opacity)
                }
                if let back = handBackUnderBody {
                    HandBackButton(sending: handingBack) { handBack() }
                        .disabled(back.disabled || answerLocked || handingBack)
                        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { handBackHeight = $0 }
                }
                if delivery != nil {
                    AnswerDeliveryRow(
                        interaction: interaction,
                        canInterrupt: canInterruptQueuedAnswer,
                        interrupting: isInterruptingQueuedAnswer,
                        onSend: { sendQueuedInterrupt() }
                    )
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { deliveryHeight = $0 }
                }
                RuleSuggestionLine(suggestion: interaction.suggestion,
                                   card: .interaction(uid: interaction.uid, manager: interaction.manager),
                                   group: interaction.group, height: $suggestionHeight)
                    .disabled(isLocked || !model.canActOnCard(interaction))
            }
            .padding(.top, headerAway || collapsed ? 0 : Theme.Space.m)
            .frame(height: collapsed ? 0 : nil, alignment: .top)
            .clipped()
            .opacity(collapsed ? 0 : 1)
            .allowsHitTesting(!collapsed)
            .accessibilityHidden(collapsed)
        }
        .onPreferenceChange(QuestionsLeft.self) { questionsLeft = $0 }
        .onPreferenceChange(HeaderSkipKey.self) { headerSkip = $0 }
        .padding(.horizontal, Theme.Space.l)
        .padding(.top, grabber == nil ? Theme.Space.m : Theme.Space.flush)
        .padding(.bottom, Theme.Space.l)
        .foregroundStyle(Theme.primaryText)
        .surface(in: .rect(cornerRadius: Theme.Radius.panel, style: .continuous))
        .transition(.move(edge: .bottom).combined(with: .opacity))
    }

    /// The title, ⋯ and fold; a tap anywhere on it folds the card.
    private var header: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(spacing: Theme.Space.sm) {
                ThemedIcon(interaction.symbol)
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(StatusPalette.needsYou.dot)
                Text(panelTitle).font(Theme.Font.labelStrong).foregroundStyle(StatusPalette.needsYou.text)
                    .lineLimit(1)
                AppModel.shared.voice?.askMark(interaction)
                if collapsed {
                    Text(previewText).font(Theme.Font.secondary).foregroundStyle(.primary).lineLimit(1)
                        .layoutPriority(-1)
                    if let left = foldedQuestionsLeft {
                        Text("\(left) left [Question Card]")
                            .font(Theme.Font.captionMedium).foregroundStyle(.secondary).lineLimit(1).fixedSize()
                            .accessibilityIdentifier("interaction-questions-left")
                    }
                }
                Spacer(minLength: 4)
                let inChat = sources?.opener(for: interaction.id)
                if !collapsed, let open = inChat ?? dock?.source {
                    Button {
                        Haptics.tap()
                        if inChat != nil {
                            if let dock { dock.collapse() } else { withAnimation(Theme.Motion.standard) { collapsed = true } }
                        }
                        open()
                    } label: {
                        Text("View in Chat [Question Card]").lineLimit(1).fixedSize()
                            .contentShape(.rect.inset(by: -Theme.Space.s))
                    }
                    .buttonStyle(.plain)
                    .font(Theme.Font.captionMedium)
                    .foregroundStyle(Theme.accent)
                    .accessibilityIdentifier("interaction-source")
                }
                if !collapsed, !isLocked, !isCardToRead, interaction.kind == .question, let back = actions.handBack {
                    HandBackButton(inHeader: true, sending: handingBack) { handBack() }
                        .disabled(back.disabled || answerLocked || handingBack)
                }
                if interaction.kind == .plan && !collapsed {
                    Button { showFullPlan = true } label: {
                        ThemedIcon(Theme.Icon.enlarge)
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.secondary)
                            .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                            .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("View plan full screen")
                }
                if !collapsed, !isLocked, !isCardToRead, let skip = headerSkip {
                    if skip.skipping { SendingMark() }
                    Menu {
                        Button { skip.action() } label: { Text(String(localized: "Skip [Question Card]")) }
                            .disabled(skip.sending || answerLocked)
                    } label: {
                        ThemedIcon(Theme.Icon.more)
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.secondary)
                            .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                            .contentShape(.rect)
                    }
                    .labelOnlyMenu()
                    .accessibilityLabel(Text("More"))
                    .accessibilityIdentifier("interaction-menu")
                }
                Button(action: toggleFold) {
                    ThemedIcon(Theme.Icon.expand)
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                        .rotationEffect(.degrees(collapsed ? 180 : 0))
                        .scaledFrame(width: Theme.Size.wellXS, height: Theme.Size.wellXS)
                        .background(Theme.Fill.chip, in: .circle)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityLabel(collapsed ? Text("Expand [Question Card]") : Text("Collapse [Question Card]"))
                .accessibilityIdentifier(dock == nil ? "interaction-fold" : "question-dock.collapse")
            }
            if let from {
                Text(from).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            if let noSkip, !collapsed {
                Text(Self.noSkipReason(noSkip)).font(Theme.Font.caption).foregroundStyle(Theme.cautionText)
                    .fixedSize(horizontal: false, vertical: true)
                    .accessibilityIdentifier("interaction-no-skip")
            }
            if localOnly {
                Text("This Agent has stopped. You can put this off or dismiss it.")
                    .font(Theme.Font.caption).foregroundStyle(.secondary)
                    .accessibilityIdentifier("interaction-local-only")
            }
        }
        .contentShape(.rect)
        .onTapGesture(perform: toggleFold)
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { headerHeight = $0 }
    }
}

/// Close a supported question without answering. A text action with a finger-sized target, not the card's fold mark.
struct QuestionSkipButton: View {
    var action: () -> Void

    var body: some View {
        Button(action: action) {
            Text(String(localized: "Skip [Question Card]"))
                .lineLimit(1)
                .minimumScaleFactor(0.8)
                .scaledFrame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget)
                .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget)
                .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .font(Theme.Font.captionMedium)
        .foregroundStyle(Theme.accent)
        .accessibilityIdentifier("question-skip")
    }
}

/// Hand back to the computer (#24224): the card is answered there instead, and goes from here.
struct HandBackButton: View {
    var inHeader = false
    var sending = false
    var action: () -> Void

    var body: some View {
        HStack(spacing: Theme.Space.xs) {
            Button(action: action) {
                Text("Hand Back to Computer").lineLimit(1).minimumScaleFactor(0.8)
                    .contentShape(.rect.inset(by: -Theme.Space.s))
            }
            .buttonStyle(.plain)
            .font(Theme.Font.captionMedium)
            .foregroundStyle(Theme.accent)
            .fixedSize(horizontal: inHeader, vertical: false)
            .tapTargetOutset()
            .accessibilityIdentifier("interaction-handback")
            if sending { SendingMark() }
        }
        .frame(maxWidth: inHeader ? nil : .infinity, alignment: .leading)
    }
}

// MARK: - Question form interactive host

struct QuestionForm: View {
    @Environment(AppModel.self) var model
    @Environment(\.cardFormCap) var formCap
    @Environment(\.cardLocalOnly) var localOnly
    @Environment(\.cardLocked) var cardLocked
    @Environment(\.cardHeaderTakesSkip) var headerTakesSkip
    #if os(iOS)
    @Environment(\.horizontalSizeClass) var horizontalSizeClass
    #endif
    var interaction: Interaction
    @State var contentHeight: CGFloat = 0
    @State var footerHeight: CGFloat = 0
    @State var dragged = false
    @State var picks: [String: Set<String>] = [:]
    @State var other: [String: String] = [:]
    @State var page = 0
    @State var answerState = InteractionAnswerState()
    @State var writing = false
    @State var reviewing = false
    @State var pendingStep: Task<Void, Never>?
    @FocusState var otherFocused: Bool

    var body: some View {
        StyleAdaptiveView {
            BUIQuestionForm(interaction: interaction)
        } plain: {
            plainLayout
                .onAppear {
                    guard let kept = QuestionFormMemory.shared.take(interaction.uid) else { return }
                    picks = kept.picks
                    other = kept.other
                    page = min(kept.page, max(questions.count - 1, 0))
                    reviewing = kept.reviewing
                }
                .onDisappear {
                    QuestionFormMemory.shared.keep(interaction.uid, .init(picks: picks, other: other, page: page, reviewing: reviewing))
                }
        }
    }

    func option(_ q: Question, _ opt: QuestionOption, number: Int, isSending: Bool) -> some View {
        let selected = picks[q.question, default: []].contains(opt.label)
        let (label, recommended) = Self.display(opt.label)
        let assistantPick = assistantPicks(q).contains(opt.label)
        let blocked = localOnly && !interaction.isLocalChoice(opt, in: q)
        return Button { if !dragged { pick(q, opt) } } label: {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ZStack {
                    Circle().fill(selected ? Theme.accent : Theme.Fill.chip)
                    if selected {
                        ThemedIcon(Theme.Icon.done).font(Theme.Font.labelHeavy).dynamicTypeSize(...DynamicTypeSize.xxLarge).foregroundStyle(.white)
                    } else {
                        Text("\(number)").font(Theme.Font.labelStrong.monospacedDigit()).foregroundStyle(.secondary)
                    }
                }
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(spacing: Theme.Space.sm) {
                        Text(label).font(Theme.Font.heading).foregroundStyle(blocked ? .tertiary : .primary)
                        if recommended { RecommendedTag() }
                        if assistantPick { AssistantPickTag() }
                    }
                    if let d = opt.description, !d.isEmpty {
                        Text(d).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    }
                    if let preview = QuestionOption.previewText(opt.preview) {
                        QuestionOptionPreviewBox(text: preview)
                    }
                }
                Spacer(minLength: 0)
                if isSending, selected, !needsFooter { SendingMark() }
            }
            .multilineTextAlignment(.leading)
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.m)
            .background(selected ? Theme.Fill.chip : .clear)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(isSending || blocked || cardLocked)
        .accessibilityLabel(label + (recommended ? String(localized: ", recommended", comment: "Accessibility suffix: the recommended option") : "")
                            + (assistantPick ? String(localized: ", the assistant's pick", comment: "Accessibility suffix: the option the assistant recommends") : "")
                            + (selected ? String(localized: ", selected", comment: "Accessibility suffix: a selected option") : ""))
    }

    /// Bounded monospace preview well for `QuestionOption.preview`.
    struct QuestionOptionPreviewBox: View {
        let text: String
        @State private var expanded = false

        private static let collapsedLineLimit = 3
        private var lines: [String] { text.components(separatedBy: .newlines) }
        private var truncates: Bool { lines.count > Self.collapsedLineLimit || text.count > 360 }

        var body: some View {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                ScrollView(.horizontal, showsIndicators: false) {
                    Text(expanded ? text : lines.prefix(Self.collapsedLineLimit).joined(separator: "\n"))
                        .font(Theme.Font.code)
                        .foregroundStyle(Color.primary)
                        .fixedSize(horizontal: true, vertical: true)
                        .padding(.vertical, Theme.Space.xxs)
                }
                .fixedSize(horizontal: false, vertical: true)
                if truncates {
                    Button(expanded ? String(localized: "Show less") : String(localized: "Show full preview"), action: toggleExpanded)
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(Theme.accent)
                        .buttonStyle(.plain)
                }
            }
            .padding(Theme.Space.s)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.pageBackground.opacity(0.7), in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
            .overlay(RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous).strokeBorder(Theme.cardStroke, lineWidth: Theme.Size.hairline))
            .accessibilityIdentifier("question-option-preview")
        }

        private func toggleExpanded() {
            withAnimation(Theme.Motion.standard) { expanded.toggle() }
        }
    }

    @ViewBuilder func otherRow(_ q: Question, ctx: InteractionAnswerState.Context) -> some View {
        let text = Binding(get: { other[q.question] ?? "" }, set: { other[q.question] = $0 })
        HStack(alignment: .center, spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.edit)
                .font(Theme.Font.labelStrong).dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                .background(Theme.Fill.chip, in: .circle)
            if writing {
                TextField(String(localized: "Write your answer"), text: text, axis: .vertical)
                    .lineLimit(1...4)
                    .focused($otherFocused)
                    .onChange(of: text.wrappedValue) { _, v in
                        if !v.trimmingCharacters(in: .whitespaces).isEmpty, !q.multiSelect { picks[q.question] = [] }
                    }
                if !needsFooter, !text.wrappedValue.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    if ctx.isSending {
                        SendingMark()
                    } else {
                        Button { submit() } label: {
                            ThemedIcon(Theme.Icon.submit).font(Theme.Font.title).foregroundStyle(Theme.accent)
                        }
                        .buttonStyle(.plain)
                        .accessibilityLabel("Send answer")
                    }
                }
            } else {
                Text("Other answer…").foregroundStyle(.secondary)
                Spacer(minLength: 0)
            }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.m)
        .contentShape(.rect)
        .onTapGesture {
            guard !writing, !ctx.answerLocked, !cardLocked else { return }
            withAnimation(Theme.Motion.standard) { writing = true }
            otherFocused = true
        }
    }

    func footer(_ ctx: InteractionAnswerState.Context) -> some View {
        HStack(spacing: Theme.Space.m) {
            if ctx.canSkip && !skipInHeader {
                QuestionSkipButton { skip() }
                    .disabled(ctx.isSending)
            }
            if page > 0 {
                Button { pendingStep?.cancel(); withAnimation(Theme.Motion.standard) { page -= 1 } } label: { Text("Previous [Interaction Views 39b1c2]").lineLimit(1) }
                    .themedButton()
            }
            Spacer(minLength: 0)
            if needsFooter {
                let lockedLast = cardLocked && page >= questions.count - 1
                let showsSubmit = cardLocked ? lockedLast : isLast
                Button { advance() } label: {
                    HStack(spacing: Theme.Space.sm) {
                        if ctx.isSending { ProgressView().controlSize(.small).tint(.white) }
                        Text(ctx.isSending ? String(localized: "Sending…") : showsSubmit ? String(localized: "Submit") : String(localized: "Next [Interaction Views f82c68]")).lineLimit(1)
                    }
                    .padding(.horizontal, Theme.Space.s)
                }
                .themedButton(prominent: true)
                .disabled(cardLocked ? lockedLast : (!canAdvance || ctx.isSending))
            } else if ctx.isSkipping && !skipInHeader {
                SendingMark()
            }
        }
        .controlSize(.regular)
    }
}

struct QuestionBodyPreview: View {
    var text: String?
    var format: String?

    init?(question: Question) {
        self.init(text: question.body, format: question.bodyFormat)
        guard text != nil else { return nil }
    }

    init(text: String?, format: String?) {
        self.text = Question.hasBody(text) ? text : nil
        self.format = format
    }

    var usesMarkdown: Bool { format?.trimmingCharacters(in: .whitespacesAndNewlines) == "markdown" }
    @State var disclosure = Disclosure()
    @Environment(\.accessibilityReduceMotion) var reduceMotion

    var body: some View {
        if let text {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                words(text)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .fixedSize(horizontal: false, vertical: true)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { disclosure.contentHeight = $0 }
                    .frame(maxHeight: disclosure.heightLimit, alignment: .topLeading)
                    .clipped()
                    .contentShape(.rect)
                    .mask {
                        if disclosure.isClipped {
                            FoldFadeMask(line: Theme.Level.body.size)
                        } else {
                            Rectangle()
                        }
                    }
                    .allowsHitTesting(!disclosure.isClipped)
                    .accessibilityHidden(disclosure.isClipped)
                if disclosure.canExpand || disclosure.isExpanded {
                    Button {
                        disclosure.toggle()
                    } label: {
                        HStack(spacing: Theme.Space.xs) {
                            DisclosureChevron(open: disclosure.isExpanded)
                                .transaction { if reduceMotion { $0.disablesAnimations = true } }
                            Text(DisclosureKind.full.words(open: disclosure.isExpanded))
                                .lineLimit(1)
                                .minimumScaleFactor(0.8)
                        }
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(Theme.accent)
                        .frame(minWidth: Theme.Size.tapTarget, minHeight: Theme.Size.tapTarget, alignment: .leading)
                        .contentShape(.rect)
                    }
                    .buttonStyle(.plain)
                    .accessibilityValue(disclosure.isExpanded ? String(localized: "Expanded") : String(localized: "Collapsed [Readiness Card ee6046]"))
                    .accessibilityIdentifier("question-body-toggle")
                }
            }
            .environment(\.isEnabled, true)
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("question-body")
        }
    }
}

// MARK: - Plan & Permission interactive hosts

struct PlanForm: View {
    @Environment(AppModel.self) var model
    @Environment(\.cardLocked) var cardLocked
    var interaction: Interaction
    @Binding var showFull: Bool
    @State var feedback = ""
    @State var rejecting = false
    @State var answerState = InteractionAnswerState()

    @ViewBuilder var answers: some View {
        if rejecting {
            TextField(agentName.map { String(localized: "Tell \($0) what to change…") }
                      ?? String(localized: "Tell the agent what to change…"), text: $feedback, axis: .vertical)
                .lineLimit(2...6)
                .padding(Theme.Space.m)
                .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
            HStack {
                Button("Cancel") { withAnimation { rejecting = false } }.themedButton()
                Button {
                    send(Resolution(approve: false, feedback: feedback))
                } label: { Text("Send Back [Notification Actions cd3150]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity) }
                    .themedButton(prominent: true)
            }
        } else if let mode = interaction.recordedPlanThen {
            Text(PlanTaskRow.permissionLabel(mode))
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
            Button {
                send(Resolution(approve: true, mode: mode))
            } label: {
                Text("Approve [Interaction Views 905819]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
            .controlSize(.large)
            Button { withAnimation { rejecting = true } } label: {
                Text("Send Back [Notification Actions a20f13]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton()
        } else {
            Button {
                send(Resolution(approve: true, mode: "bypassPermissions"))
            } label: {
                Label("Approve & Auto-Run", systemImage: Theme.Icon.run).lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
            .controlSize(.large)
            HStack {
                Button {
                    send(Resolution(approve: true, mode: "acceptEdits"))
                } label: { Text("Auto-Accept Edits").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity) }
                Button { withAnimation { rejecting = true } } label: { Text("Send Back [Notification Actions a20f13]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity) }
            }
            .themedButton()
        }
    }
}

struct PermissionForm: View {
    @Environment(AppModel.self) var model
    @Environment(\.cardLocked) var cardLocked
    var interaction: Interaction
    @State var answerState = InteractionAnswerState()

    @ViewBuilder var answers: some View {
        let bodyBlocked = interaction.outboundMessageReview?.isBlocked == true
        HStack {
            Button { send(Resolution(allow: false)) } label: {
                Text("Deny").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton()
            Button { send(Resolution(allow: true)) } label: {
                Text("Allow [Notification Actions ce7ef2]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
            .disabled(bodyBlocked)
        }
        .controlSize(.large)
        if let phrase = interaction.ownerApprovalPhrase {
            Button {
                send(Resolution(allow: true, ownerApprovalPhrase: phrase))
            } label: {
                Text(ownerApprovalReplyLabel(phrase))
                    .lineLimit(1)
                    .minimumScaleFactor(0.8)
                    .frame(maxWidth: .infinity)
            }
            .themedButton()
            .disabled(bodyBlocked)
            .accessibilityIdentifier("owner-approval-exact-reply")
        }
        if interaction.offersAlways {
            Button("Always Allow in Session") {
                send(Resolution(allow: true, always: true))
            }
            .lineLimit(1)
            .minimumScaleFactor(0.8)
            .font(Theme.Font.caption)
            .frame(maxWidth: .infinity)
            .disabled(bodyBlocked)
            if let scope = interaction.alwaysScopeDetail {
                Text(scope).font(Theme.Font.caption).foregroundStyle(.secondary)
            }
        }
    }
}

struct AgentPermissionForm: View {
    @Environment(AppModel.self) var model
    @Environment(\.cardLocked) var cardLocked
    var interaction: Interaction
    @State var explaining = false
    @State var why = ""
    @State var answerState = InteractionAnswerState()
    @FocusState var whyFocused: Bool

    @ViewBuilder var answers: some View {
        let bodyBlocked = interaction.outboundMessageReview?.isBlocked == true
        HStack {
            Button { send(Resolution(allow: false)) } label: {
                Text("Deny").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton()
            Button { send(Resolution(allow: true)) } label: {
                Text("Approve [Interaction Views 905819]").lineLimit(1).minimumScaleFactor(0.8).frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
            .disabled(bodyBlocked)
        }
        .controlSize(.large)
        if interaction.offersAlways {
            Button {
                send(Resolution(allow: true, always: true))
            } label: {
                if let always = interaction.alwaysLabel, !always.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    Text("Always Approve · \(always)").lineLimit(2).minimumScaleFactor(0.8)
                } else {
                    Text("Always Approve").lineLimit(1).minimumScaleFactor(0.8)
                }
            }
            .font(Theme.Font.caption)
            .frame(maxWidth: .infinity)
            .disabled(bodyBlocked)
            .accessibilityIdentifier("codex-always")
            if (interaction.alwaysLabel ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
               let scope = interaction.alwaysScopeDetail {
                Text(scope)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        reasonRow
    }

    @ViewBuilder private var reasonRow: some View {
        if explaining {
            HStack(alignment: .center, spacing: Theme.Space.m) {
                TextField(String(localized: "Tell \(name) what to do instead"), text: $why, axis: .vertical)
                    .lineLimit(1...4)
                    .focused($whyFocused)
                    .accessibilityIdentifier("codex-deny-reason")
                if !why.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    Button {
                        whyFocused = false
                        send(Resolution(allow: false, message: why))
                    } label: {
                        ThemedIcon(Theme.Icon.send)
                            .font(Theme.Font.labelHeavy)
                            .foregroundStyle(.white)
                            .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                            .background(Theme.accent, in: .circle)
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Deny and send reason")
                }
            }
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.m)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
        } else {
            Button {
                withAnimation(Theme.Motion.standard) { explaining = true }
                whyFocused = true
            } label: {
                Text("Deny and Explain…").lineLimit(1)
            }
            .font(Theme.Font.caption)
            .foregroundStyle(.secondary)
            .frame(maxWidth: .infinity)
            .accessibilityIdentifier("codex-deny-explain")
        }
    }
}

// MARK: - Screen form interactive hosts

struct ScreenOtherWaysBar: View {
    var dialog: ScreenParser.Dialog
    var stepping: Bool
    var showCancel: Bool
    var locked = false
    @Binding var showTerminal: Bool
    var sendOption: (ScreenParser.Dialog.Option) -> Void

    var body: some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: Theme.Space.l) {
                otherWays.disabled(locked)
                Spacer(minLength: 0)
                viewTerminal
            }
            VStack(alignment: .leading, spacing: Theme.Space.s) {
                otherWays.disabled(locked)
                viewTerminal
            }
        }
        .font(Theme.Font.captionMedium)
        .buttonStyle(.plain)
        .foregroundStyle(Theme.accent)
    }

    @ViewBuilder private var otherWays: some View {
        if let chat = dialog.options.first(where: { $0.kind == .chat }) {
            Button { sendOption(chat) } label: {
                Label("Reply in Chat Instead", systemImage: "bubble.left").lineLimit(1).minimumScaleFactor(0.8)
                    .tapTargetOutset()
            }
        }
        if stepping, dialog.review, showCancel, let cancel = dialog.options.dropFirst().first {
            Button { sendOption(cancel) } label: {
                Text("Cancel").lineLimit(1).minimumScaleFactor(0.8).tapTargetOutset()
            }
            .accessibilityIdentifier("screen-review-cancel")
        }
    }

    private var viewTerminal: some View {
        Button { Haptics.tap(); showTerminal = true } label: {
            Label("View Terminal", systemImage: Theme.Icon.terminal).lineLimit(1).minimumScaleFactor(0.8)
                .tapTargetOutset()
        }
        .accessibilityIdentifier("screen-card-terminal")
    }
}

/// The raw screen, its keys, and a single-line input for prompts the dialog parser did not recognize.
struct ScreenTerminalFallback: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardLocked) private var cardLocked
    var interaction: Interaction
    var screen: String
    @State private var text = ""

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            CardTerminal(screen: screen, title: interaction.sessionTitle ?? String(localized: "Terminal"))
            TerminalKeyBar { keys in Task { await model.resolve(interaction, Resolution(keys: keys)) } }
                .disabled(cardLocked)
            HStack {
                Group {
                    if interaction.secret == true {
                        SecretField(String(localized: "Enter password (not saved)"), filled: String(localized: "Filled in, tap Send"), text: $text, identifier: "terminal.secret")
                    } else {
                        TextField(String(localized: "Type text to send to the terminal"), text: $text)
                    }
                }
                .textFieldStyle(.plain)
                .padding(Theme.Space.m)
                .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
                Button {
                    let t = text
                    text = ""
                    Task { await model.resolve(interaction, Resolution(keys: ["enter"], text: t)) }
                } label: { ThemedIcon(Theme.Icon.enter) }
                    .themedButton(prominent: true)
                    .disabled(text.isEmpty)
                    .accessibilityIdentifier("terminal.send")
            }
            .disabled(cardLocked)
        }
    }
}

struct ScreenForm: View {
    @Environment(AppModel.self) var model
    @Environment(\.cardLocked) var cardLocked
    var interaction: Interaction
    @State var text = ""
    @State var writing = false
    @State var answerState = InteractionAnswerState()
    @State var picks: Set<String>?
    @State var freeText: String?
    @State var showTerminal = false
    @Environment(\.cardTerminalPresenter) var cardTerminal
    @State var holding: Resolution?
    @FocusState var focused: Bool

    var terminalShown: Binding<Bool> { cardTerminal?.shows(interaction.sessionKey) ?? $showTerminal }

    func allowDeny(_ pair: (allow: ScreenParser.Dialog.Option, deny: ScreenParser.Dialog.Option), _ d: ScreenParser.Dialog) -> some View {
        HStack {
            Button { send(pair.deny.key, answer(pair.deny)) } label: {
                answerLabel(String(localized: "Deny"), sending: sending == pair.deny.key)
            }
            .themedButton()
            .accessibilityIdentifier("screen-deny")
            Button { send(pair.allow.key, answer(pair.allow)) } label: {
                answerLabel(String(localized: "Allow [Notification Actions ce7ef2]"), sending: sending == pair.allow.key)
            }
            .themedButton(prominent: true)
            .accessibilityIdentifier("screen-allow")
        }
        .controlSize(.large)
        .disabled(isSending)
    }

    func stepFooter(_ d: ScreenParser.Dialog, _ step: Int?) -> some View {
        HStack(spacing: Theme.Space.m) {
            if step.map({ $0 > 0 }) ?? true { previous }
            Spacer(minLength: 0)
            Button { sendStep("next", Resolution(keys: ["right"]), answer: nil) } label: {
                Text("Next [Interaction Views f82c68]").lineLimit(1).padding(.horizontal, Theme.Space.s)
            }
            .themedButton(prominent: true)
            .disabled(!ScreenStepsLogic.hasAnswer(d) || isSending)
            .accessibilityIdentifier("screen-step-next")
        }
        .controlSize(.regular)
    }

    var previous: some View {
        Button { sendStep("back", Resolution(keys: ["left"]), answer: nil, move: -1) } label: {
            Text("Previous [Interaction Views 39b1c2]").lineLimit(1)
        }
        .themedButton()
        .disabled(isSending)
        .accessibilityIdentifier("screen-step-back")
    }

    func choice(_ opt: ScreenParser.Dialog.Option, _ d: ScreenParser.Dialog, _ step: Int?) -> some View {
        let (label, recommended) = QuestionForm.display(opt.label)
        let picked = ScreenStepsLogic.enabled && opt.checked
        return Button { pick(opt, d, step) } label: {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ZStack {
                    Circle().fill(sending == opt.key || picked ? Theme.accent : Theme.Fill.chip)
                    if sending == opt.key {
                        ProgressView().controlSize(.mini).tint(.white)
                    } else if picked {
                        ThemedIcon(Theme.Icon.done).font(Theme.Font.labelHeavy).dynamicTypeSize(...DynamicTypeSize.xxLarge).foregroundStyle(.white)
                    } else {
                        Text(opt.key).font(Theme.Font.labelStrong.monospacedDigit()).foregroundStyle(.secondary)
                    }
                }
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(spacing: Theme.Space.sm) {
                        Text(label).font(Theme.Font.heading).foregroundStyle(.primary)
                        if recommended { RecommendedTag() }
                    }
                    if let d = opt.detail {
                        Text(d).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    }
                }
                Spacer(minLength: 0)
            }
            .multilineTextAlignment(.leading)
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.m)
            .background(sending == opt.key || picked ? Theme.Fill.chip : .clear)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(isSending)
        .accessibilityLabel(label + (recommended ? String(localized: ", recommended", comment: "Accessibility suffix: the recommended option") : "")
                            + (picked ? String(localized: ", selected", comment: "Accessibility suffix: a selected option") : ""))
    }

    func check(_ opt: ScreenParser.Dialog.Option, _ d: ScreenParser.Dialog) -> some View {
        let on = picked(d).contains(opt.key)
        let (label, recommended) = QuestionForm.display(opt.label)
        return Button {
            Haptics.tap()
            var set = picked(d)
            if on { set.remove(opt.key) } else { set.insert(opt.key) }
            withAnimation(Theme.Motion.standard) { picks = set }
        } label: {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ZStack {
                    Circle().fill(on ? Theme.accent : Theme.Fill.chip)
                    if on {
                        ThemedIcon(Theme.Icon.done).font(Theme.Font.labelHeavy).dynamicTypeSize(...DynamicTypeSize.xxLarge).foregroundStyle(.white)
                    } else {
                        Text(opt.key).font(Theme.Font.labelStrong.monospacedDigit()).foregroundStyle(.secondary)
                    }
                }
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    HStack(spacing: Theme.Space.sm) {
                        Text(label).font(Theme.Font.heading).foregroundStyle(.primary)
                        if recommended { RecommendedTag() }
                    }
                    if let detail = opt.detail {
                        Text(detail).font(Theme.Font.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    }
                }
                Spacer(minLength: 0)
            }
            .multilineTextAlignment(.leading)
            .padding(.horizontal, Theme.Space.l)
            .padding(.vertical, Theme.Space.m)
            .background(on ? Theme.Fill.chip : .clear)
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
        .disabled(isSending)
        .accessibilityLabel(label + (recommended ? String(localized: ", recommended", comment: "Accessibility suffix: the recommended option") : "") + (on ? String(localized: ", selected", comment: "Accessibility suffix: a selected option") : ""))
    }

    func multiFooter(_ d: ScreenParser.Dialog, stepping: Bool, step: Int?) -> some View {
        HStack(spacing: Theme.Space.m) {
            if stepping, step.map({ $0 > 0 }) ?? true { previous }
            Spacer(minLength: 0)
            Button {
                focused = false
                let set = picked(d)
                let t = typed(d)
                let r = Resolution(text: t.isEmpty ? nil : t, options: d.options.map(\.key).filter(set.contains))
                if stepping, ScreenStepsLogic.submitsAll(d, current: step) {
                    withAnimation(Theme.Motion.standard) { holding = r }
                } else if stepping {
                    sendStep("multi", r, answer: ScreenAnswerRoute.summary(d, keys: r.options ?? [], text: t))
                } else {
                    send("multi", r)
                }
            } label: {
                HStack(spacing: Theme.Space.sm) {
                    if sending == "multi" { ProgressView().controlSize(.small).tint(.white) }
                    Text(d.submit == "Next" ? String(localized: "Next [Interaction Views f82c68]") : String(localized: "Submit")).lineLimit(1)
                }
                .padding(.horizontal, Theme.Space.s)
            }
            .themedButton(prominent: true)
            .disabled(isSending || (picked(d).isEmpty && typed(d).isEmpty))
        }
        .controlSize(.regular)
    }

    func typeRow(_ opt: ScreenParser.Dialog.Option, _ d: ScreenParser.Dialog, _ step: Int?) -> some View {
        HStack(alignment: .center, spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.edit)
                .font(Theme.Font.labelStrong).dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                .background(Theme.Fill.chip, in: .circle)
            if writing {
                TextField(String(localized: "Write your answer"), text: $text, axis: .vertical)
                    .lineLimit(1...4)
                    .focused($focused)
                    .submitLabel(.send)
                if !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    Button {
                        let t = text.trimmingCharacters(in: .whitespacesAndNewlines)
                        focused = false
                        if ScreenStepsLogic.enabled, d.steps.count > 1 {
                            sendStep(opt.key, ScreenAnswerRoute.typed(opt, text: t, d, step: step, hubRead: interaction.dialog != nil), answer: t)
                        } else {
                            send(opt.key, answer(opt, text: t))
                        }
                    } label: {
                        if sending == opt.key { ProgressView().controlSize(.small) }
                        else { ThemedIcon(Theme.Icon.submit).font(Theme.Font.title).foregroundStyle(Theme.accent) }
                    }
                    .buttonStyle(.plain)
                    .disabled(isSending)
                    .accessibilityLabel("Send answer")
                }
            } else if ScreenStepsLogic.enabled, let typed = opt.text, !typed.isEmpty {
                Text(verbatim: typed).foregroundStyle(.primary)
                Spacer(minLength: 0)
            } else {
                Text("Other answer…").foregroundStyle(.secondary)
                Spacer(minLength: 0)
            }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.m)
        .contentShape(.rect)
        .onTapGesture {
            guard !writing else { return }
            if ScreenStepsLogic.enabled, text.isEmpty, let typed = opt.text { text = typed }
            withAnimation(Theme.Motion.standard) { writing = true }
            focused = true
        }
    }
}

struct BUIScreenForm: View {
    @Environment(AppModel.self) var model
    @Environment(\.cardLocked) var cardLocked
    var interaction: Interaction
    @State var answerState = InteractionAnswerState()
    @State var showTerminal = false
    @Environment(\.cardTerminalPresenter) var cardTerminal
    @State var holding: Resolution?
    @State var round = 0

    var terminalShown: Binding<Bool> { cardTerminal?.shows(interaction.sessionKey) ?? $showTerminal }

    /// Previous under a question of several (←); its own Send goes on to the next.
    func steps(_ d: ScreenParser.Dialog, _ step: Int?, isSending: Bool) -> some View {
        HStack(spacing: Theme.Space.m) {
            if step.map({ $0 > 0 }) ?? true {
                Button { sendStep("back", Resolution(keys: ["left"]), answer: nil, move: -1) } label: {
                    Text("Previous [Interaction Views 39b1c2]").lineLimit(1)
                }
                .themedButton()
                .accessibilityIdentifier("screen-step-back")
            }
            Spacer(minLength: 0)
        }
        .controlSize(.regular)
        .disabled(isSending)
    }
}
