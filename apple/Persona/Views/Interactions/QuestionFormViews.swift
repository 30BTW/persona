import BeautifulUI
import MarkdownUI
import PersonaKit
import SwiftUI
import PersonaWire

// MARK: - QuestionForm layout & logic

extension QuestionForm {
    var questions: [Question] { interaction.questions ?? [] }
    var stepped: Bool { QuestionSteps.enabled(questions) }
    var answerContext: InteractionAnswerState.Context {
        answerState.context(for: interaction, in: model, localOnly: localOnly, cardLocked: cardLocked)
    }
    var skipInHeader: Bool { answerContext.canSkip && headerTakesSkip }

    /// The options (or the review) scroll; Previous / Next / Submit are outside that scroll and stay in the panel.
    var plainLayout: some View {
        let ctx = answerContext
        #if os(iOS)
        let regularWide = horizontalSizeClass == .regular
        #else
        let regularWide = false
        #endif
        let cap = contentCap(for: ctx)
        let overflowsVertically = regularWide && cap.map { contentHeight > $0 + 1 } == true
        return VStack(alignment: .leading, spacing: Theme.Space.m) {
            ScrollView {
                plain(ctx)
                    .padding(.bottom, regularWide ? Theme.Space.xs : Theme.Space.s)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { contentHeight = $0 }
            }
            .scrollIndicators(.visible)
            .scrollBounceBehavior(.basedOnSize)
            .frame(height: cap)
            .mask {
                if overflowsVertically {
                    LinearGradient(stops: [
                        .init(color: .black, location: 0),
                        .init(color: .black, location: 0.96),
                        .init(color: .clear, location: 1)
                    ], startPoint: .top, endPoint: .bottom)
                } else {
                    Rectangle()
                }
            }
            InteractionFailureSection(interaction: interaction, state: $answerState)
            if showsReviewFooter {
                ScreenReviewFooter(rows: QuestionSteps.rows(questions, answers: shownAnswers), sending: ctx.isSending ? "submit" : nil,
                                   back: { withAnimation(Theme.Motion.standard) { reviewing = false } }, submit: { send() }, answer: nil,
                                   skip: ctx.canSkip && !skipInHeader ? { skip() } : nil)
                    .disabled(cardLocked)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { footerHeight = $0 }
            } else if showsFooter(for: ctx) {
                footer(ctx).onGeometryChange(for: CGFloat.self) { $0.size.height } action: { footerHeight = $0 }
            }
        }
        .deliberateTap($dragged)
        .onChange(of: ctx.answerLocked) { _, locked in
            if locked {
                pendingStep?.cancel()
                otherFocused = false
            }
        }
        .preference(key: QuestionsLeft.self, value: questions.filter { answer($0) == nil }.count)
        .preference(key: HeaderSkipKey.self,
                    value: skipInHeader ? HeaderSkip(id: interaction.uid, occurrence: interaction.createdAtWire ?? interaction.createdAt?.description,
                                                     sending: ctx.isSending, skipping: ctx.isSkipping) { skip() } : nil)
    }

    func showsFooter(for ctx: InteractionAnswerState.Context) -> Bool {
        (needsFooter || (ctx.canSkip && !skipInHeader)) && !(stepped && reviewing)
    }
    var showsReviewFooter: Bool { stepped && reviewing }

    func contentCap(for ctx: InteractionAnswerState.Context) -> CGFloat? {
        guard formCap > 0, formCap.isFinite else { return nil }
        let fixed = (showsFooter(for: ctx) || showsReviewFooter ? footerHeight + Theme.Space.m : 0)
            + (ctx.failure != nil ? answerState.failureHeight + Theme.Space.m : 0)
        let available = max(formCap - fixed, Theme.Size.tapTarget)
        return min(contentHeight == 0 ? available : contentHeight, available)
    }

    @ViewBuilder func plain(_ ctx: InteractionAnswerState.Context) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            DelegateNotes(interaction: interaction)
            if stepped {
                ScreenSteps(steps: QuestionSteps.steps(questions) { answer(questions[$0]) != nil }, current: reviewing ? nil : page)
            }
            if stepped, reviewing {
                ScreenReview(rows: QuestionSteps.rows(questions, answers: shownAnswers), sending: ctx.isSending ? "submit" : nil,
                             back: { withAnimation(Theme.Motion.standard) { reviewing = false } },
                             submit: { send() }, showsFooter: false)
            } else if questions.indices.contains(page) {
                let q = questions[page]
                if stepped {
                    if q.multiSelect {
                        Text("Select multiple").font(Theme.Font.labelStrong).foregroundStyle(.secondary)
                    }
                } else if questions.count > 1 || q.header != nil || q.multiSelect {
                    Text([q.header.flatMap { $0.isEmpty ? nil : $0 },
                          questions.count > 1 ? "\(page + 1)/\(questions.count)" : nil,
                          q.multiSelect ? String(localized: "Select multiple") : nil].compactMap { $0 }.joined(separator: " · "))
                        .monospacedDigit()
                    .font(Theme.Font.labelStrong)
                    .foregroundStyle(.secondary)
                }
                if interaction.format == "markdown" {
                    InteractionMarkdown(text: q.question)
                } else {
                    Text(q.question)
                        .font(Theme.Font.heading)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
                if let preview = QuestionBodyPreview(question: q) {
                    preview.id(q.id)
                }
                if let context = interaction.contextView {
                    QuestionContextEvidence(context: context).id(interaction.uid)
                }
                options(q, ctx: ctx)
                    .id(page)
                    .transition(.asymmetric(insertion: .move(edge: .trailing).combined(with: .opacity), removal: .opacity))
            }
        }
        .onChange(of: page) { _, p in writing = questions.indices.contains(p) && !(other[questions[p].question] ?? "").isEmpty }
    }

    static let optionDividerInset: CGFloat = Theme.Space.l + Theme.Size.icon + Theme.Space.m

    func options(_ q: Question, ctx: InteractionAnswerState.Context) -> some View {
        VStack(spacing: 0) {
            ForEach(Array(q.options.enumerated()), id: \.element.label) { i, opt in
                if i > 0 { Divider().padding(.leading, Self.optionDividerInset) }
                option(q, opt, number: i + 1, isSending: ctx.isSending)
            }
            if !cardLocked && ctx.actions.writeOther != nil {
                Divider().padding(.leading, Self.optionDividerInset)
                otherRow(q, ctx: ctx)
            }
        }
        .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.card, style: .continuous))
    }

    func assistantPicks(_ q: Question) -> [String] {
        let picks = Delegated.recommendedLabels(questions, interaction.delegate?.recommend)
        guard let i = questions.firstIndex(where: { $0.question == q.question }), picks.indices.contains(i) else { return [] }
        return picks[i]
    }

    var needsFooter: Bool { questions.count > 1 || questions.first?.multiSelect == true }

    /// "Take the longest part (Recommended)" → ("Take the longest part", true). The answer sent back keeps the original label.
    static func display(_ label: String) -> (String, Bool) { QuestionOption.display(label) }

    func pick(_ q: Question, _ opt: QuestionOption) {
        Haptics.tap()
        var set = picks[q.question, default: []]
        if q.multiSelect {
            if set.contains(opt.label) { set.remove(opt.label) } else { set.insert(opt.label) }
        } else {
            set = [opt.label]
            other[q.question] = ""
            writing = false
        }
        withAnimation(Theme.Motion.state) { picks[q.question] = set }
        guard !q.multiSelect else { return }
        if questions.count == 1 {
            submit()
        } else if page < questions.count - 1 {
            let from = page
            pendingStep = QuestionSteps.step(replacing: pendingStep) {
                if let next = QuestionSteps.next(after: from, now: page, count: questions.count) {
                    withAnimation(Theme.Motion.standard) { page = next }
                }
            }
        }
    }

    var isLast: Bool { page >= questions.count - 1 || allAnswered }

    func advance() {
        pendingStep?.cancel()
        if cardLocked {
            if page < questions.count - 1 { withAnimation(Theme.Motion.standard) { page += 1 } }
            return
        }
        if isLast { submit() } else { withAnimation(Theme.Motion.standard) { page += 1 } }
    }

    func answer(_ q: Question) -> String? {
        let custom = (other[q.question] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !custom.isEmpty { return custom }
        let set = picks[q.question, default: []]
        guard !set.isEmpty else { return nil }
        return q.options.map(\.label).filter(set.contains).joined(separator: ", ")
    }

    var allAnswered: Bool { questions.allSatisfy { answer($0) != nil } }
    var canAdvance: Bool { questions.indices.contains(page) && answer(questions[page]) != nil && allowed(questions[page]) }

    func allowed(_ q: Question) -> Bool {
        guard localOnly else { return true }
        let set = picks[q.question, default: []]
        return !set.isEmpty && (other[q.question] ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && q.options.filter { set.contains($0.label) }.allSatisfy { interaction.isLocalChoice($0, in: q) }
    }

    func dropRefused() {
        let first = questions.firstIndex { !allowed($0) }
        for q in questions {
            picks[q.question] = picks[q.question, default: []].filter { label in
                q.options.contains { $0.label == label && interaction.isLocalChoice($0, in: q) }
            }
            other[q.question] = nil
        }
        withAnimation(Theme.Motion.standard) {
            reviewing = false
            if let first { page = first }
        }
    }

    var shownAnswers: [Int: String] {
        var out: [Int: String] = [:]
        for (i, q) in questions.enumerated() {
            out[i] = QuestionSteps.shown(q, picked: picks[q.question, default: []], typed: other[q.question] ?? "")
        }
        return out
    }

    func submit() {
        guard questions.allSatisfy(allowed) else { dropRefused(); return }
        if !allAnswered {
            if let next = questions.firstIndex(where: { answer($0) == nil }) { withAnimation(Theme.Motion.standard) { page = next } }
            return
        }
        if stepped, !reviewing {
            otherFocused = false
            withAnimation(Theme.Motion.standard) { reviewing = true }
            return
        }
        send()
    }

    func send() {
        var answers: [String: String] = [:]
        for q in questions { answers[q.question] = answer(q) }
        let resolution = Resolution(answers: answers)
        if localOnly, !interaction.isLocalResolution(resolution) {
            dropRefused()
            return
        }
        InteractionAnswerState.resolve($answerState, interaction: interaction, resolution: resolution,
                                       in: model, cardLocked: cardLocked) {
            otherFocused = false
        }
    }

    func skip() {
        InteractionAnswerState.skip($answerState, interaction: interaction, in: model,
                                    localOnly: localOnly, cardLocked: cardLocked) {
            otherFocused = false
        }
    }
}

// MARK: - BeautifulUI Question Form

struct BUIQuestionForm: View {
    @Environment(AppModel.self) private var model
    @Environment(\.cardFormCap) private var formCap
    @Environment(\.cardLocalOnly) private var localOnly
    @Environment(\.cardLocked) private var cardLocked
    var interaction: Interaction
    @State private var held: ApprovalAnswers?
    @State private var kept = ApprovalAnswers()
    @State private var startAt = 0
    @State private var round = 0
    @State private var answerState = InteractionAnswerState()
    @State private var reviewHeight: CGFloat = 0
    @State private var reviewFooterHeight: CGFloat = 0

    private var questions: [Question] { interaction.questions ?? [] }
    private var answerContext: InteractionAnswerState.Context {
        answerState.context(for: interaction, in: model, localOnly: localOnly, cardLocked: cardLocked)
    }

    private func cardOptions(for ctx: InteractionAnswerState.Context) -> ApprovalCardOptions {
        var options = ApprovalCardOptions.panel(sending: ctx.isSending, maxHeight: cardCap(for: ctx), rejectsDraggedPicks: true, locksAnswers: cardLocked)
        options.keepsQuestions = interaction.canQueueAnswer == true || interaction.answerDeliveryState != nil
        return options
    }

    private func skipCard(for ctx: InteractionAnswerState.Context) -> ((ApprovalAnswers) -> Void)? {
        guard ctx.canSkip else { return nil }
        return { answers in skip(answers) }
    }

    var body: some View {
        let ctx = answerContext
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            InteractionDelegateNotesRow(interaction: interaction, state: $answerState)
            card(ctx)
            InteractionFailureSection(interaction: interaction, state: $answerState)
        }
        .onChange(of: ctx.failure) { _, now in
            if now != nil { round += 1 }
        }
    }

    private func cardCap(for ctx: InteractionAnswerState.Context) -> CGFloat? {
        guard formCap > 0, formCap.isFinite else { return nil }
        let notes = (ctx.showsDelegateNotes ? answerState.notesHeight + Theme.Space.m : 0)
            + (ctx.failure != nil ? answerState.failureHeight + Theme.Space.m : 0)
        return max(formCap - notes, Theme.Size.tapTarget)
    }

    private func reviewCap(for ctx: InteractionAnswerState.Context) -> CGFloat? {
        guard let cardCap = cardCap(for: ctx) else { return nil }
        let available = max(cardCap - reviewFooterHeight - Theme.Space.m, Theme.Size.tapTarget)
        return min(reviewHeight == 0 ? available : reviewHeight, available)
    }

    @ViewBuilder private func card(_ ctx: InteractionAnswerState.Context) -> some View {
        if QuestionSteps.enabled(questions), let held {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                ScrollView {
                    ScreenReview(rows: QuestionSteps.rows(questions, answers: Self.shown(held, questions)), sending: ctx.isSending ? "submit" : nil,
                                 back: { reopen(at: questions.count - 1) },
                                 submit: { send(held) },
                                 answer: { (row: ScreenReviewRow) in reopen(at: row.index) }, showsFooter: false)
                        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { reviewHeight = $0 }
                }
                .scrollBounceBehavior(.basedOnSize)
                .frame(height: reviewCap(for: ctx))
                ScreenReviewFooter(rows: QuestionSteps.rows(questions, answers: Self.shown(held, questions)), sending: ctx.isSending ? "submit" : nil,
                                   back: { reopen(at: questions.count - 1) }, submit: { send(held) },
                                   answer: { (row: ScreenReviewRow) in reopen(at: row.index) },
                                   skip: ctx.canSkip ? { skip(kept) } : nil)
                    .disabled(cardLocked)
                    .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { reviewFooterHeight = $0 }
            }
        } else {
            let picks = Delegated.recommendedLabels(questions, interaction.delegate?.recommend)
            let submit: (ApprovalAnswers) -> Void = { answers in
                guard !ctx.answerLocked, !cardLocked else { return }
                Haptics.tap()
                if QuestionSteps.enabled(questions) {
                    withAnimation(Theme.Motion.standard) { held = answers; kept = answers }
                } else {
                    kept = answers
                    send(answers)
                }
            }
            let markdown = interaction.format == "markdown"
            ApprovalCard(questions: zip(questions, picks).map { Self.card($0, picks: $1, localOnly: localOnly ? interaction : nil,
                                                                          markdown: markdown, custom: ctx.actions.writeOther != nil, locked: cardLocked) },
                         startAt: startAt, answers: kept,
                         skipLabel: !markdown && ctx.canSkip ? String(localized: "Skip [Question Card]") : nil,
                         continueLabel: String(localized: "Next [Interaction Views f82c68]"), sendLabel: ctx.isSending ? String(localized: "Sending…") : String(localized: "Submit"),
                         customPlaceholder: String(localized: "Other answer…"),
                         sentMessage: ctx.isSending ? String(localized: "Sending…") : String(localized: "Sent"),
                         options: cardOptions(for: ctx),
                         onSkip: markdown ? nil : skipCard(for: ctx), onSubmit: submit) { qIndex in
                if questions.indices.contains(qIndex) {
                    let question = questions[qIndex]
                    if markdown {
                        InteractionMarkdown(text: question.question)
                    }
                    if let preview = QuestionBodyPreview(question: question) {
                        preview.id(question.id)
                    }
                }
                if let context = interaction.contextView {
                    QuestionContextEvidence(context: context).id(interaction.uid)
                }
            }
            .id(round)
        }
    }

    private func reopen(at index: Int) {
        startAt = index
        round += 1
        withAnimation(Theme.Motion.standard) { held = nil }
    }

    private func send(_ answers: ApprovalAnswers) {
        let resolution = Resolution(answers: Self.answers(answers, questions))
        if localOnly, !interaction.isLocalResolution(resolution) {
            kept = ApprovalAnswers()
            reopen(at: 0)
            return
        }
        InteractionAnswerState.resolve($answerState, interaction: interaction, resolution: resolution,
                                       in: model, cardLocked: cardLocked)
    }

    private func skip(_ answers: ApprovalAnswers) {
        InteractionAnswerState.skip($answerState, interaction: interaction, in: model,
                                    localOnly: localOnly, cardLocked: cardLocked) {
            kept = answers
        }
    }

    static func shown(_ a: ApprovalAnswers, _ questions: [Question]) -> [Int: String] {
        var out: [Int: String] = [:]
        for (n, q) in questions.enumerated() {
            let picked = Set(q.options.indices.filter { (a.picks[n] ?? []).contains($0) }.map { q.options[$0].label })
            out[n] = QuestionSteps.shown(q, picked: picked, typed: a.custom[n] ?? "")
        }
        return out
    }

    static func card(_ q: Question, picks: [String] = [], localOnly: Interaction? = nil, markdown: Bool = false, custom: Bool = true, locked: Bool = false) -> ApprovalQuestion {
        ApprovalQuestion(
            id: q.question, markdown ? "" : q.question, kind: q.multiSelect ? .multiple : .single,
            choices: q.options.map { o in
                let (label, recommended) = display(o.label)
                let tag = recommended ? String(localized: "Recommended") : picks.contains(o.label) ? String(localized: "Assistant's pick") : nil
                return ApprovalQuestion.Choice(label, detail: o.description, tag: tag,
                                               isEnabled: !locked && (localOnly.map { $0.isLocalChoice(o, in: q) } ?? true))
            },
            eyebrow: eyebrow(q),
            allowsCustom: !locked && localOnly == nil && custom
        )
    }

    private static func eyebrow(_ q: Question) -> String? {
        let parts = [q.header.flatMap { $0.isEmpty ? nil : $0 }, q.multiSelect ? String(localized: "Select multiple") : nil].compactMap { $0 }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    static func answers(_ a: ApprovalAnswers, _ questions: [Question]) -> [String: String] {
        var out: [String: String] = [:]
        for (n, q) in questions.enumerated() {
            let custom = (a.custom[n] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            if !custom.isEmpty { out[q.question] = custom; continue }
            let picked = Set(a.picks[n] ?? [])
            let labels = q.options.enumerated().filter { picked.contains($0.offset) }.map(\.element.label)
            if !labels.isEmpty { out[q.question] = labels.joined(separator: ", ") }
        }
        return out
    }

    static func display(_ label: String) -> (String, Bool) { QuestionOption.display(label) }
}

// MARK: - QuestionBodyPreview disclosure & Markdown

extension QuestionBodyPreview {
    struct Disclosure {
        private(set) var isExpanded = false
        var contentHeight: CGFloat = 0

        var canExpand: Bool { contentHeight > Theme.Size.quoteFold }
        var isClipped: Bool { canExpand && !isExpanded }
        var heightLimit: CGFloat? { isExpanded ? nil : Theme.Size.quoteFold }

        mutating func toggle() {
            if canExpand || isExpanded { isExpanded.toggle() }
        }
    }

    @ViewBuilder func words(_ text: String) -> some View {
        if usesMarkdown {
            InteractionMarkdown(text: text, displayOnly: true)
        } else {
            Text(verbatim: text)
                .font(Theme.Font.body)
                .lineHeight(.body)
                .foregroundStyle(Theme.primaryText)
        }
    }
}

/// An opt-in Markdown interaction headline or a display-only question body.
struct InteractionMarkdown: View {
    var text: String
    var displayOnly = false
    @Environment(\.openURL) private var openURL

    private static let displayContent = TextMemo<MarkdownContent>(limit: 128)
    private static let displayTheme = PerTextScale { makeDisplayTheme() }

    var body: some View {
        Group {
            if displayOnly {
                Markdown(Self.displayContent(text) { MarkdownContent(SingleTildeEscape.apply($0)) })
                    .markdownTheme(Self.displayTheme.value)
                    .markdownInlineImageProvider(NoInlineImages())
                    .environment(\.openURL, OpenURLAction { url in
                        guard Self.isSafeDisplayLink(url) else { return .discarded }
                        openURL(url)
                        return .handled
                    })
            } else {
                Markdown(MarkdownMemo.content(text))
                    .markdownTheme(.persona)
            }
        }
        .readingContent()
        .markdownTextStyle { ForegroundColor(Theme.primaryText) }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityIdentifier("interaction-markdown")
    }

    static func isSafeDisplayLink(_ url: URL) -> Bool {
        guard let scheme = url.scheme?.lowercased(), scheme == "https" || scheme == "http",
              url.host?.isEmpty == false else { return false }
        return url.user == nil && url.password == nil
    }

    private struct NoInlineImages: InlineImageProvider {
        func image(with url: URL, label: String) async throws -> Image { throw URLError(.unsupportedURL) }
    }

    private static func makeDisplayTheme() -> MarkdownUI.Theme {
        MarkdownUI.Theme()
            .text {
                FontSize(Theme.Level.body.size * Theme.Font.scale)
                FontWeight(.regular)
            }
            .link { ForegroundColor(Theme.accent) }
            .paragraph { config in
                config.label.runFonts().relativeLineSpacing(.em(ReplyMetrics.lineSpacing))
                    .markdownMargin(top: 0, bottom: Theme.Space.s)
            }
            .heading1 { displayHeading($0) }
            .heading2 { displayHeading($0) }
            .heading3 { displayHeading($0) }
            .heading4 { displayHeading($0) }
            .heading5 { displayHeading($0) }
            .heading6 { displayHeading($0) }
            .blockquote { config in
                config.label.padding(.leading, Theme.Space.s)
                    .overlay(alignment: .leading) { Rectangle().fill(Theme.accent).frame(width: Theme.Size.rule) }
            }
            .codeBlock { config in
                Text(verbatim: config.content)
                    .font(Theme.Font.code)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(Theme.Space.s)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(Theme.codeBackground, in: .rect(cornerRadius: Theme.Radius.control))
                    .markdownMargin(top: Theme.Space.xs, bottom: Theme.Space.s)
            }
            .image { (_: BlockConfiguration) in EmptyView() }
    }

    private static func displayHeading(_ config: BlockConfiguration) -> some View {
        config.label.runFonts().markdownTextStyle { FontWeight(.semibold) }
            .markdownMargin(top: Theme.Space.s, bottom: Theme.Space.xs)
    }
}
