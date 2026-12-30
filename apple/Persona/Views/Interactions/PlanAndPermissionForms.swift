import BeautifulUI
import MarkdownUI
import PersonaKit
import SwiftUI
import PersonaWire
#if canImport(UIKit)
import UIKit
#endif

/// How the interaction forms fit BeautifulUI's approval card into the panel.
extension ApprovalCardOptions {
    static func panel(sending: Bool = false, autoAdvance: Bool = true, maxHeight: CGFloat? = nil,
                      rejectsDraggedPicks: Bool = false, locksAnswers: Bool = false) -> ApprovalCardOptions {
        var o = ApprovalCardOptions()
        o.drawsSurface = false
        o.maxWidth = nil
        o.maxHeight = maxHeight
        o.rejectsDraggedPicks = rejectsDraggedPicks
        o.showsDismiss = false
        o.allowsStartOver = false
        o.autoAdvance = autoAdvance
        o.isSending = sending
        o.locksAnswers = locksAnswers
        return o
    }
}

// MARK: - Plan forms

extension PlanForm {
    var body: some View {
        StyleAdaptiveView { BUIPlanForm(interaction: interaction, showFull: $showFull) } plain: { plain }
    }

    var agentName: String? {
        interaction.agentName(session: interaction.namesOnlyEngine ? model.session(interaction.sessionKey) : nil)
    }

    var answerContext: InteractionAnswerState.Context {
        answerState.context(for: interaction, in: model, cardLocked: cardLocked)
    }

    @ViewBuilder var plain: some View {
        CardForm {
            CardPlan(plan: interaction.plan ?? "") { showFull = true }
        } answers: {
            InteractionFailureSection(interaction: interaction, state: $answerState)
            answers.disabled(cardLocked || answerContext.isSending || answerContext.answerLocked)
        }
        .sheet(isPresented: $showFull) { PlanTextSheet(plan: interaction.plan ?? "") { showFull = false } }
    }

    func send(_ resolution: Resolution) {
        InteractionAnswerState.resolve($answerState, interaction: interaction, resolution: resolution,
                                       in: model, cardLocked: cardLocked)
    }
}

struct BUIPlanForm: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardFormCap) private var formCap
    @Environment(\.cardLocked) private var cardLocked
    var interaction: Interaction
    @Binding var showFull: Bool
    @State private var answerState = InteractionAnswerState()
    @State private var round = 0

    private static let choices = [
        ApprovalQuestion.Choice(String(localized: "Approve & Auto-Run"), detail: String(localized: "No more confirmations after this")),
        ApprovalQuestion.Choice(String(localized: "Approve, Auto-Accept Edits"), detail: String(localized: "File edits go through; other actions still ask")),
    ]

    private var answerContext: InteractionAnswerState.Context {
        answerState.context(for: interaction, in: model, cardLocked: cardLocked)
    }

    private func cardCap(for ctx: InteractionAnswerState.Context) -> CGFloat? {
        guard formCap.isFinite && formCap > 0 else { return nil }
        let failureRoom = ctx.failure != nil ? answerState.failureHeight + Theme.Space.m : 0
        return max(formCap - failureRoom, Theme.Size.tapTarget)
    }

    var body: some View {
        let ctx = answerContext
        let baseChoices = interaction.recordedPlanThen.map { mode in
            [ApprovalQuestion.Choice(String(localized: "Approve [Interaction Views 905819]"), detail: PlanTaskRow.permissionLabel(mode))]
        } ?? Self.choices
        let choices = cardLocked ? baseChoices.map { ApprovalQuestion.Choice($0.label, detail: $0.detail, tag: $0.tag, isEnabled: false) } : baseChoices
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            ApprovalCard(questions: [ApprovalQuestion(String(localized: "Go ahead with this plan?"), choices: choices,
                                                      allowsCustom: !cardLocked,
                                                      customPlaceholder: String(localized: "Send back with what to change…"))],
                         skipLabel: nil, sendLabel: ctx.isSending ? String(localized: "Sending…") : String(localized: "Send"),
                         sentMessage: ctx.isSending ? String(localized: "Sending…") : String(localized: "Sent"),
                         options: .panel(sending: ctx.isSending, maxHeight: cardCap(for: ctx), locksAnswers: cardLocked)) { answers in
                InteractionAnswerState.resolve(
                    $answerState,
                    interaction: interaction,
                    resolution: Self.resolution(answers, recordedMode: interaction.recordedPlanThen),
                    in: model,
                    cardLocked: cardLocked,
                    haptic: true
                )
            } context: { _ in
                CardPlan(plan: interaction.plan ?? "", lines: Self.planLines) { showFull = true }
            }
            .id(round)
            InteractionFailureSection(interaction: interaction, state: $answerState)
        }
        .onChange(of: ctx.failure) { _, now in
            if now != nil { round += 1 }
        }
        .sheet(isPresented: $showFull) { PlanTextSheet(plan: interaction.plan ?? "") { showFull = false } }
    }

    private static let planLines = 6

    static func resolution(_ a: ApprovalAnswers) -> Resolution {
        let feedback = (a.custom[0] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !feedback.isEmpty { return Resolution(approve: false, feedback: feedback) }
        switch a.picks[0]?.first {
        case 0: return Resolution(approve: true, mode: "bypassPermissions")
        case 1: return Resolution(approve: true, mode: "acceptEdits")
        default: return Resolution(approve: false, feedback: "")
        }
    }

    static func resolution(_ a: ApprovalAnswers, recordedMode: String?) -> Resolution {
        guard let recordedMode else { return resolution(a) }
        let feedback = (a.custom[0] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !feedback.isEmpty { return Resolution(approve: false, feedback: feedback) }
        guard a.picks[0]?.first == 0 else { return Resolution(approve: false, feedback: "") }
        return Resolution(approve: true, mode: recordedMode)
    }
}

struct PlanTextSheet: View {
    var plan: String
    var title: String? = nil
    var done: () -> Void

    var body: some View {
        NavigationStack {
            ScrollView {
                Markdown(MarkdownMemo.content(plan)).readingContent().markdownTheme(.persona)
                    .markdownTextStyle { ForegroundColor(Theme.primaryText) }
                    .textSelection(.enabled)
                    .padding()
            }
            .navigationTitle(title ?? PlanText.title(plan))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { done() }
                #if canImport(UIKit)
                ToolbarItem(placement: .primaryAction) {
                    Button(action: copy) {
                        Label("Copy All [Tool Views 1c5144]", systemImage: Theme.Icon.copy)
                    }
                }
                #endif
            }
        }
    }

    #if canImport(UIKit)
    private func copy() {
        UIPasteboard.general.string = plan
    }
    #endif
}

// MARK: - Permission forms

func ownerApprovalReplyLabel(_ phrase: String) -> String {
    String(localized: "Reply “\(phrase)” Once")
}

struct UnconfirmedReadNote: View {
    var interaction: Interaction

    var body: some View {
        if interaction.readPathsUnconfirmed == true {
            Text("May read files outside its working directory")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
                .accessibilityIdentifier("permission-unconfirmed-read")
        }
    }
}

struct PermissionSubjectBody: View {
    var interaction: Interaction
    var tool: String

    var body: some View {
        if let settings = interaction.settingsApprovalDiff {
            CardSettingsDiff(diff: settings, title: tool)
        } else if let review = interaction.outboundMessageReview {
            OutboundMessageSubject(interaction: interaction, review: review)
        } else if let diff = PermissionDiff(interaction) {
            PermissionDiffView(diff: diff, key: interaction.id)
        } else if interaction.format == "markdown" {
            CardMarkdown(text: interaction.permissionSubject ?? "", title: tool)
        } else {
            CardCode(text: interaction.permissionSubject ?? "", title: tool, id: "permission-command")
        }
    }
}

extension PermissionForm {
    var answerContext: InteractionAnswerState.Context {
        answerState.context(for: interaction, in: model, cardLocked: cardLocked)
    }

    @ViewBuilder var body: some View {
        if interaction.isSecretRun { SecretRunForm(interaction: interaction).id(interaction.id) }
        else if interaction.isSecretHandoff { SecretHandoffForm(interaction: interaction).id(interaction.id) }
        else if interaction.requiresFieldInput { PermissionInputForm(interaction: interaction) }
        else if interaction.usesOutboundPermissionForm { OutboundPermissionForm(interaction: interaction).id("\(interaction.uid)|\(interaction.createdAtWire ?? "")") }
        else { StyleAdaptiveView { BUIPermissionForm(interaction: interaction) } plain: { plain } }
    }

    @ViewBuilder var plain: some View {
        let tool = interaction.toolDisplayName ?? String(localized: "Tool")
        CardForm {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(ToolPresentation.symbol(interaction.toolName ?? "")).foregroundStyle(Theme.accent)
                Text(tool).font(Theme.Font.secondaryStrong)
            }
            UnconfirmedReadNote(interaction: interaction)
            PermissionSubjectBody(interaction: interaction, tool: tool)
        } answers: {
            InteractionFailureSection(interaction: interaction, state: $answerState)
            answers.disabled(cardLocked || answerContext.isSending || answerContext.answerLocked)
        }
    }

    func send(_ resolution: Resolution) {
        // The card's one body-completeness judgment: a truncated/missing outbound body never builds an allow answer.
        guard interaction.outboundApprovalAllowed(resolution) else { return }
        InteractionAnswerState.resolve($answerState, interaction: interaction, resolution: resolution,
                                       in: model, cardLocked: cardLocked)
    }
}

extension AgentPermissionForm {
    var name: String {
        interaction.agentName(session: interaction.namesOnlyEngine ? model.session(interaction.sessionKey) : nil) ?? "Codex"
    }

    var answerContext: InteractionAnswerState.Context {
        answerState.context(for: interaction, in: model, cardLocked: cardLocked)
    }

    @ViewBuilder var body: some View {
        if interaction.usesOutboundPermissionForm { OutboundPermissionForm(interaction: interaction).id("\(interaction.uid)|\(interaction.createdAtWire ?? "")") }
        else { StyleAdaptiveView { BUIPermissionForm(interaction: interaction) } plain: { plain } }
    }

    @ViewBuilder var plain: some View {
        let tool = interaction.toolName ?? String(localized: "Tool")
        CardForm {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(ToolPresentation.symbol(interaction.toolName ?? "")).foregroundStyle(Theme.accent)
                Text(tool).font(Theme.Font.secondaryStrong)
            }
            if let reason = interaction.reason, !reason.isEmpty {
                Text(reason)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            UnconfirmedReadNote(interaction: interaction)
            PermissionSubjectBody(interaction: interaction, tool: tool)
        } answers: {
            InteractionFailureSection(interaction: interaction, state: $answerState)
            answers.disabled(cardLocked || answerContext.isSending || answerContext.answerLocked)
        }
    }

    func send(_ resolution: Resolution) {
        guard interaction.outboundApprovalAllowed(resolution) else { return }
        InteractionAnswerState.resolve($answerState, interaction: interaction, resolution: resolution,
                                       in: model, cardLocked: cardLocked)
    }
}

struct BUIPermissionForm: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardFormCap) private var formCap
    @Environment(\.cardLocked) private var cardLocked
    var interaction: Interaction
    @State private var answerState = InteractionAnswerState()
    @State private var round = 0

    private var choices: [ApprovalQuestion.Choice] { Self.choices(interaction) }
    private var answerContext: InteractionAnswerState.Context {
        answerState.context(for: interaction, in: model, cardLocked: cardLocked)
    }

    private func cardCap(for ctx: InteractionAnswerState.Context) -> CGFloat? {
        guard formCap.isFinite && formCap > 0 else { return nil }
        let failureRoom = ctx.failure != nil ? answerState.failureHeight + Theme.Space.m : 0
        return max(formCap - failureRoom, Theme.Size.tapTarget)
    }

    static func choices(_ interaction: Interaction) -> [ApprovalQuestion.Choice] {
        if interaction.agentName != nil {
            var c = [ApprovalQuestion.Choice(String(localized: "Approve [Interaction Views 905819]"))]
            if interaction.offersAlways {
                c.append(ApprovalQuestion.Choice(String(localized: "Always Approve"), detail: interaction.alwaysScopeDetail))
            }
            c.append(ApprovalQuestion.Choice(String(localized: "Deny")))
            return c
        }
        var c = [ApprovalQuestion.Choice(String(localized: "Allow [Notification Actions ce7ef2]"))]
        if let phrase = interaction.ownerApprovalPhrase {
            c.append(ApprovalQuestion.Choice(ownerApprovalReplyLabel(phrase)))
        }
        if interaction.offersAlways { c.append(ApprovalQuestion.Choice(String(localized: "Always Allow in Session"), detail: interaction.alwaysScopeDetail)) }
        c.append(ApprovalQuestion.Choice(String(localized: "Deny")))
        return c
    }

    var body: some View {
        if interaction.usesOutboundPermissionForm {
            OutboundPermissionForm(interaction: interaction).id("\(interaction.uid)|\(interaction.createdAtWire ?? "")")
        } else {
            standardBody
        }
    }

    @ViewBuilder private var standardBody: some View {
        let ctx = answerContext
        let choices = self.choices.enumerated().map { index, choice in
            // One judgment: an Allow-shaped choice is disabled exactly when the outbound body is incomplete/missing.
            let probe = Self.resolution(ApprovalAnswers(picks: [0: [index]], custom: [:]),
                                       choices: self.choices, interaction: interaction)
            let enabled = !cardLocked && interaction.outboundApprovalAllowed(probe)
            return ApprovalQuestion.Choice(choice.label, detail: choice.detail, tag: choice.tag, isEnabled: enabled)
        }
        let tool = interaction.toolDisplayName ?? String(localized: "this tool")
        let ask = interaction.agentName == nil ? String(localized: "Allow \(tool)?") : String(localized: "Approve \(tool)?")
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            ApprovalCard(questions: [ApprovalQuestion(ask, choices: choices,
                                                      allowsCustom: !cardLocked,
                                                      customPlaceholder: String(localized: "Deny and explain why…"))],
                         skipLabel: nil, sendLabel: ctx.isSending ? String(localized: "Sending…") : String(localized: "Send"),
                         sentMessage: ctx.isSending ? String(localized: "Sending…") : String(localized: "Sent"),
                         options: .panel(sending: ctx.isSending, maxHeight: cardCap(for: ctx), locksAnswers: cardLocked)) { answers in
                let resolution = Self.resolution(answers, choices: choices, interaction: interaction)
                guard interaction.outboundApprovalAllowed(resolution) else { return }
                InteractionAnswerState.resolve(
                    $answerState,
                    interaction: interaction,
                    resolution: resolution,
                    in: model,
                    cardLocked: cardLocked,
                    haptic: true
                )
            } context: { _ in
                if interaction.agentName != nil, let reason = interaction.reason, !reason.isEmpty {
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        Text(reason)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        UnconfirmedReadNote(interaction: interaction)
                        command
                    }
                } else {
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        UnconfirmedReadNote(interaction: interaction)
                        command
                    }
                }
            }
            .id(round)
            InteractionFailureSection(interaction: interaction, state: $answerState)
        }
        .onChange(of: ctx.failure) { _, now in
            if now != nil { round += 1 }
        }
    }

    @ViewBuilder private var command: some View {
        if let review = interaction.outboundMessageReview {
            OutboundMessageSubject(interaction: interaction, review: review)
        } else if let settings = interaction.settingsApprovalDiff {
            CardSettingsDiff(diff: settings, title: interaction.toolDisplayName ?? String(localized: "Tool"))
        } else if let diff = PermissionDiff(interaction) {
            PermissionDiffView(diff: diff, key: interaction.id)
        } else {
            subject
        }
    }

    @ViewBuilder private var subject: some View {
        if interaction.format == "markdown" {
            CardMarkdown(text: interaction.permissionSubject ?? "", title: interaction.toolDisplayName ?? String(localized: "Tool"))
        } else {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(ToolPresentation.symbol(interaction.toolName ?? "")).foregroundStyle(Theme.accent)
                CardCode(text: interaction.permissionSubject ?? "", title: interaction.toolDisplayName ?? String(localized: "Tool"),
                         lines: Self.commandLines, box: .none, id: "permission-command")
            }
            .padding(Theme.Space.m)
            .background(Theme.codeBackground, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))
        }
    }

    private static let commandLines = 4

    static func resolution(_ a: ApprovalAnswers, choices: [ApprovalQuestion.Choice], interaction: Interaction? = nil) -> Resolution {
        let reason = (a.custom[0] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !reason.isEmpty { return Resolution(allow: false, message: reason) }
        if let phrase = interaction?.ownerApprovalPhrase,
           a.picks[0]?.first.map({ choices[$0].label }) == ownerApprovalReplyLabel(phrase) {
            return Resolution(allow: true, ownerApprovalPhrase: phrase)
        }
        switch a.picks[0]?.first.map({ choices[$0].label }) {
        case String(localized: "Allow [Notification Actions ce7ef2]"), String(localized: "Approve [Interaction Views 905819]"): return Resolution(allow: true)
        case String(localized: "Always Allow in Session"), String(localized: "Always Approve"): return Resolution(allow: true, always: true)
        default: return Resolution(allow: false)
        }
    }
}
