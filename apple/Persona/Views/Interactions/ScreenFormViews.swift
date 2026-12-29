import BeautifulUI
import PersonaKit
import SwiftUI
import PersonaWire

/// Shared resolution builder and review block used by both `ScreenForm` and `BUIScreenForm`.
enum ScreenDialogResolution {
    static func answer(_ opt: ScreenParser.Dialog.Option, hasDialog: Bool, text: String? = nil) -> Resolution {
        if hasDialog { return Resolution(text: text, option: opt.key) }
        if let text { return Resolution(keys: ["enter"], text: text, preKeys: [opt.key]) }
        return Resolution(keys: [opt.key])
    }
}

struct ScreenReviewSection: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardLocked) private var cardLocked
    var interaction: Interaction
    var dialog: ScreenParser.Dialog
    var moving: Bool
    @Binding var holding: Resolution?
    @Binding var answerState: InteractionAnswerState

    var body: some View {
        if moving {
            ScreenMoving()
        } else if let held = holding {
            let last = ScreenAnswerRoute.summary(dialog, keys: held.options ?? [], text: held.text ?? "")
            ScreenReview(
                rows: ScreenStepsLogic.heldRows(dialog, trail: model.screenTrails[interaction.sessionKey], last: last),
                sending: answerState.sendingKey == nil ? nil : "submit",
                back: { withAnimation(Theme.Motion.standard) { holding = nil } },
                submit: {
                    InteractionAnswerState.answerScreen(
                        $answerState, interaction: interaction, resolution: held, in: model,
                        key: "multi", answer: last, waits: false, cardLocked: cardLocked
                    )
                }
            )
        } else {
            ScreenReview(
                rows: ScreenStepsLogic.reviewRows(dialog),
                sending: answerState.sendingKey == "walk" ? "walk" : answerState.sendingKey == nil ? nil : "submit",
                back: {
                    InteractionAnswerState.answerScreen(
                        $answerState, interaction: interaction, resolution: Resolution(keys: ["left"]), in: model,
                        key: "back", answer: nil, move: -1, cardLocked: cardLocked
                    )
                },
                submit: {
                    if let o = dialog.options.first {
                        let r = ScreenDialogResolution.answer(o, hasDialog: interaction.dialog != nil)
                        InteractionAnswerState.answerScreen(
                            $answerState, interaction: interaction, resolution: r, in: model,
                            key: "submit", answer: nil, waits: false, cardLocked: cardLocked
                        )
                    }
                },
                answer: dialog.incomplete ? { (row: ScreenReviewRow) in
                    InteractionAnswerState.walkScreen(
                        $answerState, interaction: interaction, to: row.index, in: model, cardLocked: cardLocked
                    )
                } : nil
            )
        }
    }
}

// MARK: - ScreenForm layout & logic

extension ScreenForm {
    var sending: String? { answerState.sendingKey }
    var isSending: Bool { answerState.context(for: interaction, in: model, cardLocked: cardLocked).isSending }

    @ViewBuilder var body: some View {
        if let held = interaction.heldMessage {
            HeldMessageForm(interaction: interaction, held: held)
        } else {
            StyleAdaptiveView {
                BUIScreenForm(interaction: interaction)
            } plain: {
                plain.terminalCover($showTerminal, for: interaction)
            }
        }
    }

    @ViewBuilder var plain: some View {
        let screen = interaction.screen ?? ""
        if let d = interaction.screenDialog {
            dialog(d, screen: screen)
        } else {
            ScreenTerminalFallback(interaction: interaction, screen: screen)
        }
    }

    func dialog(_ d: ScreenParser.Dialog, screen: String) -> some View {
        let stepping = ScreenStepsLogic.enabled && d.steps.count > 1
        let step = stepping ? model.screenStep(interaction, d) : nil
        let moving = stepping && model.isMoving(interaction)
        let reviewing = stepping && (d.review || holding != nil)
        let pinned = !reviewing && Self.pinsChoices(d)
        return CardForm {
            if !d.steps.isEmpty {
                ScreenSteps(steps: d.steps, current: step)
            }
            if reviewing {
                ScreenReviewSection(interaction: interaction, dialog: d, moving: moving, holding: $holding, answerState: $answerState)
                    .disabled(cardLocked)
            } else {
                question(d)
                if !pinned { choices(d, step: step).disabled(cardLocked) }
            }
        } answers: {
            InteractionFailureSection(interaction: interaction, state: $answerState)
            if !reviewing {
                if pinned { choices(d, step: step) }
                footer(d, stepping: stepping, step: step, moving: moving)
            }
        } bar: {
            ScreenOtherWaysBar(dialog: d, stepping: stepping, showCancel: holding == nil, locked: cardLocked, showTerminal: terminalShown) { opt in
                send(opt.key, answer(opt))
            }
        }
    }

    nonisolated static func pinsChoices(_ d: ScreenParser.Dialog) -> Bool {
        if d.allowDeny != nil { return true }
        let choices = d.options.filter { $0.kind != .chat }
        return !d.multi && choices.count <= 4 && choices.allSatisfy { $0.detail == nil }
    }

    @ViewBuilder func question(_ d: ScreenParser.Dialog) -> some View {
        if let eyebrow = Self.eyebrow(d) {
            Text(eyebrow).font(Theme.Font.labelStrong).foregroundStyle(.secondary)
        }
        if let ask = d.commandAsk {
            Text(CommandAsk.title(agent: agentLabel)).font(Theme.Font.heading).fixedSize(horizontal: false, vertical: true)
            ScreenCommandAskBody(ask: ask, agent: agentLabel)
        } else {
            if !d.question.isEmpty {
                Text(d.question).font(Theme.Font.heading).fixedSize(horizontal: false, vertical: true)
            }
            if let detail = d.detail {
                CardCode(text: detail, title: d.question.isEmpty ? panelTitle : d.question, box: .well, secondary: true,
                         id: "screen-detail")
            }
            if let notice = d.notice {
                ScreenNoticeBody(notice: notice)
            }
        }
        if d.review && d.incomplete {
            Label("Some questions are unanswered", systemImage: Theme.Icon.error)
                .font(Theme.Font.captionMedium)
                .foregroundStyle(Theme.caution)
        }
    }

    @ViewBuilder func choices(_ d: ScreenParser.Dialog, step: Int?) -> some View {
        if let pair = d.allowDeny {
            allowDeny(pair, d)
        } else {
            choiceRows(d, step: step)
        }
    }

    @ViewBuilder func footer(_ d: ScreenParser.Dialog, stepping: Bool, step: Int?, moving: Bool) -> some View {
        if moving {
            ScreenMoving()
        } else if d.multi {
            multiFooter(d, stepping: stepping, step: step)
        } else if stepping {
            stepFooter(d, step)
        }
    }

    var panelTitle: String { String(localized: "\(agentLabel) Has a Question") }
    var agentLabel: String { model.session(interaction.sessionKey)?.agentLabel ?? "Claude" }

    func answerLabel(_ title: String, sending: Bool) -> some View {
        ZStack {
            Text(title).lineLimit(1).minimumScaleFactor(0.8).opacity(sending ? 0 : 1)
            if sending { ProgressView().controlSize(.small) }
        }
        .frame(maxWidth: .infinity)
    }

    static let choiceDividerInset: CGFloat = Theme.Space.l + Theme.Size.icon + Theme.Space.m

    func choiceRows(_ d: ScreenParser.Dialog, step: Int?) -> some View {
        let choices = d.options.filter { $0.kind != .chat }
        return VStack(spacing: 0) {
            ForEach(Array(choices.enumerated()), id: \.element.key) { i, opt in
                if i > 0 { Divider().padding(.leading, Self.choiceDividerInset) }
                switch (opt.kind, d.multi) {
                case (.typeSomething, true): freeTextRow(opt)
                case (.typeSomething, false): typeRow(opt, d, step)
                case (_, true): check(opt, d)
                default: choice(opt, d, step)
                }
            }
        }
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
    }

    func pick(_ opt: ScreenParser.Dialog.Option, _ d: ScreenParser.Dialog, _ step: Int?) {
        guard ScreenStepsLogic.enabled, d.steps.count > 1 else { return send(opt.key, answer(opt)) }
        sendStep(opt.key, ScreenAnswerRoute.choice(opt, d, step: step, hubRead: interaction.dialog != nil), answer: QuestionForm.display(opt.label).0)
    }

    nonisolated static func eyebrow(_ d: ScreenParser.Dialog) -> String? {
        let parts = [d.steps.isEmpty ? d.header.flatMap { $0.isEmpty ? nil : $0 } : nil, d.multi ? String(localized: "Select multiple") : nil].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    func picked(_ d: ScreenParser.Dialog) -> Set<String> {
        picks ?? Set(d.options.filter { $0.kind == .plain && $0.checked }.map(\.key))
    }

    func typed(_ d: ScreenParser.Dialog) -> String {
        (freeText ?? d.options.first { $0.kind == .typeSomething }?.text ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
    }

    func freeTextRow(_ opt: ScreenParser.Dialog.Option) -> some View {
        HStack(alignment: .center, spacing: Theme.Space.m) {
            ThemedIcon(Theme.Icon.edit)
                .font(Theme.Font.labelStrong).dynamicTypeSize(...DynamicTypeSize.xxLarge)
                .foregroundStyle(.secondary)
                .scaledFrame(width: Theme.Size.icon, height: Theme.Size.icon)
                .background(Theme.Fill.chip, in: .circle)
            TextField(String(localized: "Other answer (optional)"), text: Binding(get: { freeText ?? opt.text ?? "" }, set: { freeText = $0 }), axis: .vertical)
                .lineLimit(1...4)
                .focused($focused)
                .disabled(isSending)
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.m)
    }

    func answer(_ opt: ScreenParser.Dialog.Option, text: String? = nil) -> Resolution {
        ScreenDialogResolution.answer(opt, hasDialog: interaction.dialog != nil, text: text)
    }

    func send(_ key: String, _ r: Resolution) {
        InteractionAnswerState.resolve($answerState, interaction: interaction, resolution: r,
                                       in: model, key: key, cardLocked: cardLocked, haptic: true)
    }

    func sendStep(_ key: String, _ r: Resolution, answer: String?, move: Int = 1, waits: Bool = true) {
        InteractionAnswerState.answerScreen($answerState, interaction: interaction, resolution: r,
                                            in: model, key: key, answer: answer, move: move, waits: waits, cardLocked: cardLocked)
    }
}

// MARK: - BUIScreenForm layout & logic

extension BUIScreenForm {
    var answerContext: InteractionAnswerState.Context {
        answerState.context(for: interaction, in: model, cardLocked: cardLocked)
    }

    @ViewBuilder var body: some View {
        let screen = interaction.screen ?? ""
        if let d = interaction.screenDialog {
            dialog(d, screen: screen).terminalCover($showTerminal, for: interaction)
        } else {
            ScreenTerminalFallback(interaction: interaction, screen: screen)
        }
    }

    func dialog(_ d: ScreenParser.Dialog, screen: String) -> some View {
        let ctx = answerContext
        let choices = d.options.filter { $0.kind != .chat && $0.kind != .typeSomething }
        let typing = d.options.first { $0.kind == .typeSomething }
        let stepping = ScreenStepsLogic.enabled && d.steps.count > 1
        let step = stepping ? model.screenStep(interaction, d) : nil
        let moving = stepping && model.isMoving(interaction)
        let shown = d.multi || stepping
            ? ApprovalAnswers(picks: [0: choices.indices.filter { choices[$0].checked }], custom: typing?.text.map { [0: $0] } ?? [:])
            : ApprovalAnswers()
        return VStack(alignment: .leading, spacing: Theme.Space.m) {
            if !d.steps.isEmpty { BUIScreenSteps(steps: d.steps, current: step) }
            if stepping, d.review || holding != nil {
                ScreenReviewSection(interaction: interaction, dialog: d, moving: moving, holding: $holding, answerState: $answerState)
                    .disabled(cardLocked)
            } else {
                card(d, choices: choices, typing: typing, shown: shown, stepping: stepping, step: step, ctx: ctx)
                    .id(round)
                if moving {
                    ScreenMoving()
                } else if stepping {
                    steps(d, step, isSending: ctx.isSending).disabled(cardLocked)
                }
            }
            InteractionFailureSection(interaction: interaction, state: $answerState)
            ScreenOtherWaysBar(dialog: d, stepping: stepping, showCancel: holding == nil, locked: cardLocked, showTerminal: terminalShown) { opt in
                send(opt.key, answer(opt))
            }
        }
        .onChange(of: ctx.failure) { _, now in
            if now != nil { round += 1 }
        }
    }

    func card(_ d: ScreenParser.Dialog, choices: [ScreenParser.Dialog.Option], typing: ScreenParser.Dialog.Option?,
              shown: ApprovalAnswers, stepping: Bool, step: Int?, ctx: InteractionAnswerState.Context) -> some View {
        let allowDeny = d.allowDeny
        return ApprovalCard(
            questions: [ApprovalQuestion(
                d.commandAsk != nil ? CommandAsk.title(agent: model.session(interaction.sessionKey)?.agentLabel ?? "Claude")
                    : d.question.isEmpty ? (d.header ?? "") : d.question,
                kind: d.multi ? .multiple : .single,
                choices: choices.map { o in
                    if let allowDeny {
                        return ApprovalQuestion.Choice(o.key == allowDeny.allow.key ? String(localized: "Allow [Notification Actions ce7ef2]")
                                                       : String(localized: "Deny"), isEnabled: !cardLocked)
                    }
                    let (label, recommended) = QuestionForm.display(o.label)
                    return ApprovalQuestion.Choice(label, detail: o.detail, tag: recommended ? String(localized: "Recommended") : nil, isEnabled: !cardLocked)
                },
                eyebrow: d.question.isEmpty ? nil : ScreenForm.eyebrow(d),
                allowsCustom: !cardLocked && typing != nil, customPlaceholder: String(localized: "Other answer…"))],
            answers: shown,
            skipLabel: nil,
            sendLabel: d.multi ? (d.submit == "Next" ? String(localized: "Next [Interaction Views f82c68]") : String(localized: "Submit"))
                : stepping ? String(localized: "Next [Interaction Views f82c68]") : String(localized: "Send"),
            sentMessage: ctx.isSending ? String(localized: "Sending…") : String(localized: "Sent"),
            options: .panel(sending: ctx.isSending, locksAnswers: cardLocked)
        ) { answers in
            guard !cardLocked else { return }
            let text = (answers.custom[0] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            let hubRead = interaction.dialog != nil
            if d.multi {
                let picked = Set(answers.picks[0] ?? [])
                let keys = choices.enumerated().filter { picked.contains($0.offset) }.map(\.element.key)
                let r = Resolution(text: text.isEmpty ? nil : text, options: keys)
                if stepping, ScreenStepsLogic.submitsAll(d, current: step) {
                    withAnimation(Theme.Motion.standard) { holding = r }
                } else if stepping {
                    sendStep("multi", r, answer: ScreenAnswerRoute.summary(d, keys: keys, text: text))
                } else {
                    send("multi", r)
                }
            } else if let typing, !text.isEmpty, text != typing.text {
                if stepping {
                    sendStep(typing.key, ScreenAnswerRoute.typed(typing, text: text, d, step: step, hubRead: hubRead), answer: text)
                } else {
                    send(typing.key, answer(typing, text: text))
                }
            } else if let n = answers.picks[0]?.first, choices.indices.contains(n) {
                if stepping {
                    sendStep(choices[n].key, ScreenAnswerRoute.choice(choices[n], d, step: step, hubRead: hubRead),
                             answer: QuestionForm.display(choices[n].label).0)
                } else {
                    send(choices[n].key, answer(choices[n]))
                }
            } else if stepping, ScreenStepsLogic.hasAnswer(d) {
                sendStep("next", Resolution(keys: ["right"]), answer: nil)
            }
        } context: { _ in
            if d.review && d.incomplete {
                Label("Some questions are unanswered", systemImage: Theme.Icon.error)
                    .font(Theme.Font.captionMedium)
                    .foregroundStyle(Theme.caution)
            }
            if let ask = d.commandAsk {
                ScreenCommandAskBody(ask: ask, agent: model.session(interaction.sessionKey)?.agentLabel ?? "Claude", compact: true)
            } else {
                if let detail = d.detail {
                    CardCode(text: detail, title: d.question.isEmpty ? (d.header ?? "") : d.question,
                             lines: CommandAsk.compactFoldedLines, secondary: true, id: "screen-detail")
                }
                if let notice = d.notice {
                    ScreenNoticeBody(notice: notice, compact: true)
                }
            }
        }
    }

    func answer(_ opt: ScreenParser.Dialog.Option, text: String? = nil) -> Resolution {
        ScreenDialogResolution.answer(opt, hasDialog: interaction.dialog != nil, text: text)
    }

    func send(_ key: String, _ r: Resolution) {
        InteractionAnswerState.resolve($answerState, interaction: interaction, resolution: r,
                                       in: model, key: key, cardLocked: cardLocked, haptic: true)
    }

    func sendStep(_ key: String, _ r: Resolution, answer: String?, move: Int = 1, waits: Bool = true) {
        InteractionAnswerState.answerScreen($answerState, interaction: interaction, resolution: r,
                                            in: model, key: key, answer: answer, move: move, waits: waits, cardLocked: cardLocked)
    }
}

// MARK: - Step pills & helpers

struct ScreenSteps: View {
    var steps: [ScreenParser.Dialog.Step]
    var current: Int?

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Theme.Space.sm) {
                    ForEach(Array(steps.enumerated()), id: \.offset) { i, s in
                        let now = i == current
                        HStack(spacing: Theme.Space.xs) {
                            Group {
                                if s.done { ThemedIcon(Theme.Icon.done).font(.system(size: 8, weight: .bold)) }
                                else { Text("\(i + 1)").font(.system(size: 9, weight: .bold).monospacedDigit()) } // type-scale: glyph (a step number in a 16 pt circle)
                            }
                            .foregroundStyle(s.done || now ? .white : .secondary)
                            .scaledFrame(width: Theme.Size.mark, height: Theme.Size.mark)
                            .background(now ? Theme.accent : s.done ? Theme.positive : Color.primary.opacity(0.1), in: .circle)
                            Text(s.label).lineLimit(1)
                        }
                        .font(now ? Theme.Font.labelStrong : Theme.Font.labelMedium)
                        .foregroundStyle(s.done && !now ? .secondary : .primary)
                        .padding(.leading, Theme.Space.xs).padding(.trailing, Theme.Space.s).padding(.vertical, Theme.Space.xs)
                        .background(now ? Theme.Fill.chip : Color.primary.opacity(0.05), in: .capsule)
                        .id(i)
                    }
                }
            }
            .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
            .stepInSight(current, proxy)
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel(current.map { String(localized: "\(steps.count) questions, \(steps.filter(\.done).count) answered, on question \($0 + 1)") }
                            ?? String(localized: "\(steps.count) questions, \(steps.filter(\.done).count) answered"))
    }
}

struct BUIScreenSteps: View {
    var steps: [ScreenParser.Dialog.Step]
    var current: Int?

    var body: some View {
        ScrollViewReader { proxy in
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: Theme.Space.sm) {
                    ForEach(Array(steps.enumerated()), id: \.offset) { i, s in
                        BUIPill(s.done ? s.label : "\(i + 1) \(s.label)", tone: i == current ? .accent : s.done ? .green : .neutral,
                                icon: s.done ? .symbol(Theme.Icon.done) : nil)
                        .id(i)
                    }
                }
            }
            .scrollBounceBehavior(.basedOnSize, axes: .horizontal)
            .stepInSight(current, proxy)
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel("\(steps.count) questions, \(steps.filter(\.done).count) answered")
    }
}

extension View {
    func terminalCover(_ shown: Binding<Bool>, for ix: Interaction) -> some View {
        fullScreenCover(isPresented: shown) {
            TerminalCover(key: ix.sessionKey).presentationBackground(.clear)
        }
    }

    func stepInSight(_ current: Int?, _ proxy: ScrollViewProxy) -> some View {
        onAppear { if let current { proxy.scrollTo(current, anchor: .center) } }
            .onChange(of: current) { _, now in if let now { proxy.scrollTo(now, anchor: .center) } }
    }
}

#if DEBUG
extension Interaction {
    static func sampleScreen(_ key: SessionKey) -> Interaction? {
        let screen = [
            " Ran 1 shell command",
            "────────────────────────────────────────────────",
            " ←  ☐ 取消部署  ☐ 推送代码  ✔ Submit  →", // i18n-ignore
            "",
            " │预览环境第一次构建失败：我加的图片压缩库要更新的 Node，", // i18n-ignore
            " │换版本后构建通过，修复也已推送（3f2a9c1）。但失败的那次部署 #128", // i18n-ignore
            " │卡在构建阶段，没法重新构建。要取消它吗？", // i18n-ignore
            "",
            "❯ 1. 同意取消 #128 (Recommended)", // i18n-ignore
            "     用 deploy cancel 128 取消，然后用修复后的 commit 重新部署一次。", // i18n-ignore
            "  2. 先不取消", // i18n-ignore
            "     我停在这里；预览环境和 e2e 都先不动，上一个版本也暂时保留。", // i18n-ignore
            "  3. Type something.",
            "────────────────────────────────────────────────",
            "  4. Chat about this",
            "",
            " Enter to select · ↑/↓ to navigate · Esc to cancel",
        ].joined(separator: "\n")
        let payload: [String: Any] = ["id": "sample-s", "machine_id": key.machineID, "session_id": key.sessionID, "kind": "screen", "screen": screen]
        guard let data = try? JSONSerialization.data(withJSONObject: payload) else { return nil }
        return try? JSON.decoder.decode(Interaction.self, from: data)
    }

    static func samplePermission(_ key: SessionKey) -> Interaction? {
        let payload: [String: Any] = [
            "id": "sample-p", "machine_id": key.machineID, "session_id": key.sessionID, "kind": "permission",
            "tool_name": "Bash", "summary": "xcodebuild test -scheme Weather -destination 'platform=iOS Simulator,name=iPhone 17'",
            "tool_input": ["command": "xcodebuild test -scheme Weather -destination 'platform=iOS Simulator,name=iPhone 17'"],
        ]
        guard let data = try? JSONSerialization.data(withJSONObject: payload) else { return nil }
        return try? JSON.decoder.decode(Interaction.self, from: data)
    }

    static func sampleMarkdownPermission(_ key: SessionKey) -> Interaction? {
        let body = [
            "Decision: a list row shows the picture of the **most recent person other than you**. See [the notes](https://docs.example/rows).",
            "",
            "Reasoning: the row should answer \"who is waiting on me here\", which is the last other person who moved.",
            "",
            "![chart](https://tracker.example/chart.png)",
            "",
            "What changes:",
            "- the row picks the person from the thread's events",
            "- the fallback reads the repository owner from the hub's row",
            "- no new setting",
            "",
            "<!-- sent with the comment, invisible once rendered -->",
            "Open question: should a bot's comment count as a move? We propose it does not.",
        ].joined(separator: "\n")
        let summary = "在 GitHub 上评论 example-org/example-repo#12「Rows show a picture」：\n\n\(body)\n\n谁会看到：example-org/example-repo 仓库能看到的所有人（公开仓库是所有人）" // i18n-ignore
        let payload: [String: Any] = [
            "id": "sample-md", "machine_id": key.machineID, "session_id": key.sessionID, "kind": "permission",
            "tool_name": "github_comment", "format": "markdown", "outward_write": true, "summary": summary,
            "tool_input": ["repo": "example-org/example-repo", "number": 12, "body": body],
        ]
        guard let data = try? JSONSerialization.data(withJSONObject: payload) else { return nil }
        return try? JSON.decoder.decode(Interaction.self, from: data)
    }

    static func sampleRawScreen(_ key: SessionKey) -> Interaction? {
        let lines = (1...38).map { "[\(String(format: "%02d", $0))] syncing part-\($0) to backup.example:/srv/site … ok" }
            + ["", "Overwrite /srv/site/index.html on backup.example? [y/N/a] "]
        let payload: [String: Any] = [
            "id": "sample-raw", "machine_id": key.machineID, "session_id": key.sessionID, "kind": "screen",
            "screen": lines.joined(separator: "\n"),
        ]
        guard let data = try? JSONSerialization.data(withJSONObject: payload) else { return nil }
        return try? JSON.decoder.decode(Interaction.self, from: data)
    }

    static func sampleCodexApproval(_ key: SessionKey) -> Interaction? {
        let command = "curl -s 'http://localhost:8080/orders?page=1' -o /dev/null -w '%{time_total}'"
        let payload: [String: Any] = [
            "id": "sample-cxa", "machine_id": key.machineID, "session_id": key.sessionID, "kind": "permission", "agent": "codex",
            "tool_name": "Bash", "summary": command, "tool_input": ["command": command],
            "reason": "Allow this command to access localhost:8080 over the network?",
            "always_label": "以后不再问以 curl -s 开头的命令", // i18n-ignore
        ]
        guard let data = try? JSONSerialization.data(withJSONObject: payload) else { return nil }
        return try? JSON.decoder.decode(Interaction.self, from: data)
    }

    static func sampleCodexQuestion(_ key: SessionKey) -> Interaction? {
        // i18n-ignore
        let json = """
        {"id":"sample-cxq","machine_id":"\(key.machineID)","session_id":"\(key.sessionID)","kind":"question","agent":"codex",
         "tool_name":"request_user_input","questions":[
         {"question":"订单列表的索引怎么加？","header":"索引","multi_select":false,"options":[
          {"label":"(user_id, created_at) 联合索引 (Recommended)","description":"覆盖按用户分页的查询，写入稍慢一点。"},
          {"label":"只给 user_id 加索引","description":"改动最小，排序仍要回表。"}]},
         {"question":"改完以后怎么验证？","header":"验证","multi_select":false,"options":[
          {"label":"预发环境压测","description":"用上周的流量回放跑 10 分钟。"},
          {"label":"灰度 10% 上线","description":"看 30 分钟的 p95 再全量。"}]}]}
        """
        return try? JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    static func sampleQuestion(_ key: SessionKey) -> Interaction? {
        // i18n-ignore
        let json = """
        {"id":"sample-q","machine_id":"\(key.machineID)","session_id":"\(key.sessionID)","kind":"question","questions":[
         {"question":"一轮对话里有后台任务把 Claude 唤醒时，哪一段算「真正的回复」？","header":"真正的回复","multi_select":false,"options":[
          {"label":"取最长的那段 (Recommended)","description":"唤醒前后各有一段收尾的话，取最长的作为回复；其余收进工作行和抽屉。"},
          {"label":"永远取最后一段","description":"所有工具合成一行，回复永远是最后一段话。"},
          {"label":"永远取唤醒前那段","description":"唤醒后的工具和回复全部收进「后台任务完成」。"}]},
         {"question":"抽屉里要显示哪些内容？","header":"抽屉内容","multi_select":true,"options":[
          {"label":"工具调用","description":"唤醒后跑的每个工具"},
          {"label":"思考","description":null},
          {"label":"回复","description":"唤醒后 Claude 说的话"}]}]}
        """
        return try? JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }

    static func sampleStoppedWork(_ key: SessionKey) -> Interaction? {
        // i18n-ignore
        let json = """
        {"id":"sample-work","machine_id":"\(key.machineID)","session_id":"\(key.sessionID)","kind":"question","tool_name":"persona_triage","questions":[
         {"question":"模型请求失败了，要怎么处理？","header":"模型错误","multi_select":false,"options":[
          {"label":"继续","description":"让 Agent 接着做"},
          {"label":"稍后再说","description":"先放一放，之后再提醒我","action":"defer"},
          {"label":"不用管了","description":"收起这张卡","action":"defer"}]}]}
        """
        return try? JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
    }
}
#endif
