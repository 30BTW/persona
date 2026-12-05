import PersonaWire
import SwiftUI

// First-screen overview cards for the unified Resources page (#21802, aligned with web's ResourcesSummary.tsx #21789):
// - ResourcesTodayCard: today's tokens used so far, daily projection and pace vs usual at this time of day (gracefully
//   degrading to today's tokens alone when the hub omits `pace`), 24-hour cumulative curve, and live rate / cache hits / requests.
// - ResourcesComputersCard: online computers' core-weighted CPU and used/total memory rings, with ONLY exceptions
//   (busy or offline computers) listed underneath, tapping opens that computer.
// - ResourcesQuotasCard: tightest subscription accounts first (up to 4, then "+N more accounts"), remaining bars in
//   protection-relative tones, reset countdown shown only when a window is running low.
//
// Each card is an independent view slice (docs/apple/performance.md P4/P5/P9): it reads only what it draws,
// precomputes derived values outside `Canvas`/layout loops, and uses DesignSystem tokens exclusively.

// MARK: - Overview container

/// The three overview cards at the top of Resources.
struct ResourcesOverviewSection: View {
    var hours: UsageHours?
    var cards: [UsageCard]
    var fleet: ResourcesFleetSummary
    var machineRefs: [String: MachineRef]
    var onSection: (ResourcesSection) -> Void

    var body: some View {
        let today = ResourcesTodaySummary.compute(hours: hours, cards: cards)
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            ResourcesTodayCard(summary: today, hours: hours, onDetails: { onSection(.tokens) })
            if fleet.total > 0 {
                ResourcesComputersCard(fleet: fleet, machineRefs: machineRefs, onSection: { onSection(.computers) })
            }
            ResourcesQuotasCard(onSection: { onSection(.quotas) })
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("resources.summary")
    }
}

// MARK: - Section Heading

/// Section heading dividing the detail areas below the overview cards.
struct ResourcesSectionHeading<Trailing: View>: View {
    var title: String
    var subtitle: String? = nil
    @ViewBuilder var trailing: Trailing

    init(_ title: String, subtitle: String? = nil, @ViewBuilder trailing: () -> Trailing = { EmptyView() }) {
        self.title = title
        self.subtitle = subtitle
        self.trailing = trailing()
    }

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
            Text(title)
                .font(Theme.Font.title)
                .foregroundStyle(Color.primary)
                .lineLimit(1)
                .accessibilityAddTraits(.isHeader)
            if let subtitle, !subtitle.isEmpty {
                Text(subtitle)
                    .font(Theme.Font.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
            Spacer(minLength: Theme.Space.s)
            trailing
        }
        .padding(.horizontal, Theme.Space.xs)
        .padding(.top, Theme.Space.m)
    }
}

// MARK: - Today's Tokens Card

struct ResourcesTodayCard: View {
    var summary: ResourcesTodaySummary
    var hours: UsageHours?
    var onDetails: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                Button(action: onDetails) {
                    Text("Today's Tokens")
                        .font(Theme.Font.heading)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                }
                .buttonStyle(.plain)
                Spacer(minLength: Theme.Space.s)
                Button(action: onDetails) {
                    HStack(spacing: Theme.Space.xxs) {
                        Text(String(localized: "resources.today.details", defaultValue: "Details", comment: "Resources overview: jump to Token Usage section"))
                            .font(Theme.Font.captionMedium)
                            .lineLimit(1)
                        ThemedIcon(Theme.Icon.disclosure)
                            .font(Theme.Font.labelStrong)
                    }
                    .foregroundStyle(Theme.accent)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityIdentifier("resources.today.details")
            }

            kpis

            if let hours {
                ResourcesTodayChart(curve: ResourcesTodayCurve.build(hours: hours, used: summary.used))
            }

            Divider()

            footer
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("resources.today")
    }

    private var kpis: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .lastTextBaseline, spacing: Theme.Space.l) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(String(localized: "resources.today.used", defaultValue: "Used", comment: "Resources today card: tokens used so far today"))
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                    Text(TokenFormat.count(summary.used))
                        .font(Theme.Font.display.monospacedDigit())
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                        .minimumScaleFactor(0.7)
                        .contentTransition(.numericText())
                        .accessibilityIdentifier("resources.today.used")
                }
                if let projected = summary.projected {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(String(localized: "resources.today.projected", defaultValue: "Projected today", comment: "Resources today card: projected end-of-day tokens"))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                        Text("≈ \(TokenFormat.count(projected))")
                            .font(Theme.Font.title.monospacedDigit())
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                            .minimumScaleFactor(0.7)
                            .contentTransition(.numericText())
                            .accessibilityIdentifier("resources.today.projected")
                    }
                }
                Spacer(minLength: 0)
            }

            if let ahead = summary.aheadPercent, ahead != 0 {
                let more = ahead > 0
                let pct = (Double(abs(ahead)) / 100.0).formatted(.percent.precision(.fractionLength(0)))
                HStack(spacing: Theme.Space.xs) {
                    ThemedIcon(more ? Theme.Icon.up : Theme.Icon.down)
                        .font(Theme.Font.labelHeavy)
                        .foregroundStyle(more ? Theme.cautionText : Theme.positive)
                    Text(more
                         ? String(localized: "resources.today.moreThanUsual", defaultValue: "\(pct) more than usual by now", comment: "Resources today pace badge: higher than usual")
                         : String(localized: "resources.today.lessThanUsual", defaultValue: "\(pct) less than usual by now", comment: "Resources today pace badge: lower than usual"))
                        .font(Theme.Font.labelStrong.monospacedDigit())
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                        .minimumScaleFactor(0.8)
                }
                .padding(.horizontal, Theme.Space.s)
                .padding(.vertical, Theme.Space.xs)
                .background(Theme.Fill.chip, in: .capsule)
                .accessibilityIdentifier("resources.today.pace")
            }
        }
    }

    private var footer: some View {
        EqualColumns(spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(spacing: Theme.Space.xs) {
                    if summary.cardsKnown {
                        Circle().fill(Theme.positive).scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                    }
                    Text(summary.cardsKnown ? TokenFormat.count(summary.perMinute) : "—")
                        .font(Theme.Font.secondaryStrong.monospacedDigit())
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                        .minimumScaleFactor(0.7)
                }
                Text(String(localized: "resources.today.perMinute", defaultValue: "Per minute now", comment: "Resources today card footer: current tokens per minute"))
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.7)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .accessibilityElement(children: .combine)

            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(summary.hitRate.map { $0.formatted(.percent.precision(.fractionLength(0))) } ?? "—")
                    .font(Theme.Font.secondaryStrong.monospacedDigit())
                    .foregroundStyle(Color.primary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.7)
                Text(String(localized: "resources.today.cacheHits", defaultValue: "Cache hits", comment: "Resources today card footer: prompt cache hit rate"))
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.7)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .accessibilityElement(children: .combine)

            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(summary.cardsKnown ? summary.requests.formatted() : "—")
                    .font(Theme.Font.secondaryStrong.monospacedDigit())
                    .foregroundStyle(Color.primary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.7)
                Text(String(localized: "resources.today.requests", defaultValue: "Requests", comment: "Resources today card footer: request count today"))
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.7)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .accessibilityElement(children: .combine)
        }
    }
}

/// 24-hour cumulative curve of today's tokens, with optional dotted usual-day curve and dashed projection curve.
struct ResourcesTodayChart: View {
    var curve: ResourcesTodayCurve

    private static let axisHours = ["0:00", "6:00", "12:00", "18:00", "24:00"]

    var body: some View {
        let accent = Theme.accent
        let gridColor = Theme.Fill.chip
        let cardColor = Theme.groupedCard
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Canvas { context, size in
                guard size.width > 0, size.height > 0 else { return }
                let pad = Theme.Size.barWide + Theme.Size.rule
                let h = max(1, size.height - pad)
                let plotW = max(1, size.width - pad * 2)
                let top = max(curve.maxY, 1)

                func pt(_ p: ResourcesTodayCurve.Point) -> CGPoint {
                    CGPoint(x: pad + CGFloat(p.hour / 24.0) * plotW, y: pad + h - CGFloat(p.value / top) * h)
                }

                func linePath(_ pts: [ResourcesTodayCurve.Point]) -> Path {
                    var path = Path()
                    for (i, p) in pts.enumerated() {
                        let c = pt(p)
                        if i == 0 { path.move(to: c) } else { path.addLine(to: c) }
                    }
                    return path
                }

                // Mid and baseline grid lines
                let bottomY = pad + h
                var grid = Path()
                grid.move(to: CGPoint(x: pad, y: pad + h / 2))
                grid.addLine(to: CGPoint(x: pad + plotW, y: pad + h / 2))
                grid.move(to: CGPoint(x: pad, y: bottomY - Theme.Size.hairline))
                grid.addLine(to: CGPoint(x: pad + plotW, y: bottomY - Theme.Size.hairline))
                context.stroke(grid, with: .color(gridColor), lineWidth: Theme.Size.line)

                // Usual day (dotted)
                if curve.usualPoints.count > 1 {
                    context.stroke(
                        linePath(curve.usualPoints),
                        with: .color(Color.secondary.opacity(0.55)),
                        style: StrokeStyle(lineWidth: Theme.Size.lineMedium, lineCap: .round, lineJoin: .round, dash: [2, 3])
                    )
                }

                // Today's area fill + curve
                if curve.todayPoints.count > 1 {
                    let todayPath = linePath(curve.todayPoints)
                    var area = todayPath
                    let nowPt = pt(ResourcesTodayCurve.Point(hour: curve.nowHour, value: curve.used))
                    area.addLine(to: CGPoint(x: nowPt.x, y: bottomY))
                    area.addLine(to: CGPoint(x: pad, y: bottomY))
                    area.closeSubpath()
                    context.fill(
                        area,
                        with: .linearGradient(
                            Gradient(colors: [accent.opacity(0.24), accent.opacity(0)]),
                            startPoint: CGPoint(x: 0, y: pad),
                            endPoint: CGPoint(x: 0, y: bottomY)
                        )
                    )
                    context.stroke(
                        todayPath,
                        with: .color(accent),
                        style: StrokeStyle(lineWidth: Theme.Size.ruleWide, lineCap: .round, lineJoin: .round)
                    )
                }

                // Projection curve (dashed)
                if curve.projectedPoints.count > 1 {
                    context.stroke(
                        linePath(curve.projectedPoints),
                        with: .color(accent.opacity(0.7)),
                        style: StrokeStyle(lineWidth: Theme.Size.rule, lineCap: .round, lineJoin: .round, dash: [4, 4])
                    )
                }

                // Now vertical drop + dot
                let nowPt = pt(ResourcesTodayCurve.Point(hour: curve.nowHour, value: curve.used))
                var drop = Path()
                drop.move(to: nowPt)
                drop.addLine(to: CGPoint(x: nowPt.x, y: bottomY))
                context.stroke(drop, with: .color(accent.opacity(0.35)), lineWidth: Theme.Size.line)

                let nowR = Theme.Size.barWide
                let nowRect = CGRect(x: nowPt.x - nowR, y: nowPt.y - nowR, width: nowR * 2, height: nowR * 2)
                context.fill(Path(ellipseIn: nowRect), with: .color(accent))
                context.stroke(Path(ellipseIn: nowRect), with: .color(cardColor), lineWidth: Theme.Size.rule)

                // Projected end hollow dot
                if let projected = curve.projected {
                    let endPt = pt(ResourcesTodayCurve.Point(hour: 24, value: projected))
                    let endR = Theme.Size.bar
                    let endRect = CGRect(x: endPt.x - endR, y: endPt.y - endR, width: endR * 2, height: endR * 2)
                    context.fill(Path(ellipseIn: endRect), with: .color(cardColor))
                    context.stroke(Path(ellipseIn: endRect), with: .color(accent), lineWidth: Theme.Size.lineMedium)
                }
            }
            .scaledFrame(height: Theme.Size.box110)

            // Direct legend labels for projected and usual totals when pace is available
            if let projected = curve.projected, let usual = curve.usualDay {
                HStack(spacing: Theme.Space.m) {
                    Spacer(minLength: 0)
                    HStack(spacing: Theme.Space.xs) {
                        Circle().stroke(accent, lineWidth: Theme.Size.lineMedium)
                            .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                        Text(String(localized: "resources.today.projectedEnd", defaultValue: "Projected \(TokenFormat.count(Int64(projected.rounded())))", comment: "Resources today chart label: projected total at 24:00"))
                            .foregroundStyle(accent)
                    }
                    HStack(spacing: Theme.Space.xs) {
                        Circle().fill(Color.secondary.opacity(0.55))
                            .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                        Text(String(localized: "resources.today.usualEnd", defaultValue: "Usual \(TokenFormat.count(Int64(usual.rounded())))", comment: "Resources today chart label: usual total at 24:00"))
                            .foregroundStyle(.secondary)
                    }
                }
                .font(Theme.Font.label.monospacedDigit())
                .lineLimit(1)
                .minimumScaleFactor(0.75)
            }

            HStack {
                ForEach(Self.axisHours, id: \.self) { label in
                    Text(label)
                    if label != Self.axisHours.last { Spacer(minLength: 0) }
                }
            }
            .font(Theme.Font.label.monospacedDigit())
            .foregroundStyle(.tertiary)
            .accessibilityHidden(true)
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(String(localized: "resources.today.chartLabel", defaultValue: "Today's usage so far, with the projection and a usual day", comment: "VoiceOver label for the 24-hour token usage curve"))
    }
}

// MARK: - Computers Overview Card

struct ResourcesComputersCard: View {
    var fleet: ResourcesFleetSummary
    var machineRefs: [String: MachineRef]
    var onSection: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                Button(action: onSection) {
                    Text("Computers")
                        .font(Theme.Font.heading)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                }
                .buttonStyle(.plain)
                Spacer(minLength: Theme.Space.s)
                Text(String(localized: "resources.computers.online", defaultValue: "\(fleet.online) of \(fleet.total) online", comment: "Resources computers card: online of total count"))
                    .font(Theme.Font.label.monospacedDigit())
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .accessibilityIdentifier("resources.computers.online")
            }

            if fleet.cpuPercent != nil || fleet.memPercent != nil {
                HStack(spacing: Theme.Space.m) {
                    GaugeRing(
                        title: "CPU",
                        value: fleet.cpuPercent.map { "\(Int($0.rounded()))%" } ?? "—",
                        subtitle: fleet.cores.map { String(localized: "\($0) cores") },
                        ratio: (fleet.cpuPercent ?? 0) / 100.0,
                        color: Self.ringColor(fleet.cpuPercent, warn: 75, crit: 90, normal: Theme.accent),
                        compact: true
                    )
                    .frame(maxWidth: .infinity)
                    .accessibilityElement(children: .combine)
                    .accessibilityIdentifier("resources.computers.cpu")

                    GaugeRing(
                        title: String(localized: "Memory [Machine Detail View 7d8f8c]"),
                        value: fleet.memPercent.map { "\(Int($0.rounded()))%" } ?? "—",
                        subtitle: memorySubtitle,
                        ratio: (fleet.memPercent ?? 0) / 100.0,
                        color: Self.ringColor(fleet.memPercent, warn: 80, crit: 90, normal: Theme.positive),
                        compact: true
                    )
                    .frame(maxWidth: .infinity)
                    .accessibilityElement(children: .combine)
                    .accessibilityIdentifier("resources.computers.memory")
                }
            } else {
                Text(String(localized: "resources.computers.noNumbers", defaultValue: "No numbers from an online computer yet", comment: "Resources computers card: no online machine has reported metrics yet"))
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.vertical, Theme.Space.s)
            }

            if !fleet.exceptions.isEmpty {
                Divider()
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    ForEach(fleet.exceptions) { item in
                        exceptionRow(item)
                    }
                }
                .accessibilityIdentifier("resources.computers.exceptions")
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("resources.computers")
    }

    private var memorySubtitle: String? {
        guard let used = fleet.memUsed, let total = fleet.memTotal else { return nil }
        return "\(MetricFormat.bytes(used)) / \(MetricFormat.bytes(total))"
    }

    @ViewBuilder
    private func exceptionRow(_ item: ResourcesFleetException) -> some View {
        let dot = Self.dotColor(item.level)
        let ink = Self.textColor(item.level)
        let detail = Self.exceptionDetail(item)
        let label = Self.exceptionLabel(item.level)
        let rowContent = HStack(spacing: Theme.Space.s) {
            Circle().fill(dot).scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
            Text(item.name)
                .font(Theme.Font.secondaryStrong)
                .foregroundStyle(item.level == .offline ? Color.secondary : Color.primary)
                .lineLimit(1)
            if !detail.isEmpty {
                Text(detail)
                    .font(Theme.Font.label.monospacedDigit())
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
            Spacer(minLength: Theme.Space.xs)
            Text(label)
                .font(Theme.Font.labelStrong)
                .foregroundStyle(ink)
                .lineLimit(1)
                .fixedSize()
            ThemedIcon(Theme.Icon.disclosure)
                .font(Theme.Font.label)
                .foregroundStyle(.tertiary)
        }
        .padding(.vertical, Theme.Space.xs)
        .contentShape(.rect)
        .accessibilityElement(children: .combine)

        if let ref = machineRefs[item.id] {
            NavigationLink(value: MachineDetailRoute(ref)) { rowContent }
                .buttonStyle(.plain)
                .accessibilityIdentifier("resources.exception.\(item.id)")
        } else {
            rowContent
        }
    }

    private static func ringColor(_ percent: Double?, warn: Double, crit: Double, normal: Color) -> Color {
        switch MetricLevel.of(percent, warn: warn, crit: crit) {
        case .critical: Theme.danger
        case .warning: Theme.caution
        case .normal: normal
        }
    }

    private static func dotColor(_ level: ResourcesFleetException.Level) -> Color {
        switch level {
        case .critical: Theme.danger
        case .warning: Theme.caution
        case .offline: Color.secondary
        }
    }

    private static func textColor(_ level: ResourcesFleetException.Level) -> Color {
        switch level {
        case .critical: Theme.danger
        case .warning: Theme.cautionText
        case .offline: Color.secondary
        }
    }

    private static func exceptionDetail(_ item: ResourcesFleetException) -> String {
        var parts: [String] = []
        if let cpu = item.cpuPercent { parts.append("CPU \(cpu)%") }
        if let mem = item.memPercent { parts.append("\(String(localized: "Memory [Machine Detail View 7d8f8c]")) \(mem)%") }
        return parts.joined(separator: " · ")
    }

    private static func exceptionLabel(_ level: ResourcesFleetException.Level) -> String {
        switch level {
        case .critical: String(localized: "resources.computers.busy", defaultValue: "Busy", comment: "Resources exception status: critical CPU or memory")
        case .warning: String(localized: "resources.computers.high", defaultValue: "High", comment: "Resources exception status: elevated CPU or memory")
        case .offline: String(localized: "Offline [Machine Entity be1b4f]")
        }
    }
}

// MARK: - Subscription Quotas Overview Card

/// Reads `UsageWindowsStore.shared` in isolation (P5) so quota refreshes and periodic age ticks redraw only this card.
struct ResourcesQuotasCard: View {
    var store = UsageWindowsStore.shared
    var filter = UsageProviderFilter.shared
    var onSection: () -> Void

    private static let maxAccounts = 4

    var body: some View {
        TimelineView(.periodic(from: .now, by: 30)) { ctx in
            let visible = UsageWindows.live(store.accounts, now: ctx.date)
                .filter { !filter.hidden.contains($0.provider.lowercased()) }
            let ordered = UsageWindows.sortedByTightest(visible)
            if !ordered.isEmpty {
                cardContent(ordered, now: ctx.date)
            }
        }
    }

    private func cardContent(_ accounts: [UsageAccount], now: Date) -> some View {
        let shown = Array(accounts.prefix(Self.maxAccounts))
        return VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                Button(action: onSection) {
                    Text(String(localized: "resources.quotas.title", defaultValue: "Subscription Quotas", comment: "Resources section & card title for subscription rate-limit windows"))
                        .font(Theme.Font.heading)
                        .foregroundStyle(Color.primary)
                        .lineLimit(1)
                }
                .buttonStyle(.plain)
                Spacer(minLength: Theme.Space.s)
                Text(String(localized: "resources.quotas.left", defaultValue: "Left", comment: "Resources quotas overview column header: remaining quota"))
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }

            VStack(alignment: .leading, spacing: Theme.Space.m) {
                ForEach(shown) { account in
                    accountSummary(account, now: now)
                }
            }

            if accounts.count > shown.count {
                Button(action: onSection) {
                    HStack(spacing: Theme.Space.xxs) {
                        Text(String(localized: "resources.quotas.moreAccounts", defaultValue: "\(accounts.count - shown.count) more accounts", comment: "Resources quotas overview: jump to see remaining accounts"))
                            .font(Theme.Font.captionMedium)
                            .lineLimit(1)
                        ThemedIcon(Theme.Icon.disclosure)
                            .font(Theme.Font.labelStrong)
                    }
                    .foregroundStyle(Theme.accent)
                }
                .buttonStyle(.plain)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .card()
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("resources.quotas")
    }

    private func accountSummary(_ account: UsageAccount, now: Date) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
                Text(account.name)
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(Color.primary)
                    .lineLimit(1)
                if account.stale {
                    let age = UsageWindows.sampleAge(account.sampledAt, now: now)
                    if !age.isEmpty {
                        Text("· \(age)")
                            .font(Theme.Font.label.monospacedDigit())
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                    }
                }
                Spacer(minLength: 0)
            }
            ForEach(UsageWindows.cardWindows(account), id: \.key) { window in
                windowRow(accountName: account.name, window: window, now: now)
            }
        }
        .opacity(account.stale ? Theme.Fade.offline : 1)
    }

    private func windowRow(accountName: String, window: UsageWindow, now: Date) -> some View {
        let left = UsageWindows.remainingPercent(window.usedPercent)
        let tone = UsageWindows.windowTone(window)
        let barColor: Color = switch tone {
        case .danger: Theme.danger
        case .caution: Theme.caution
        case .calm: Theme.positive
        }
        let inkColor: Color = switch tone {
        case .danger: Theme.danger
        case .caution: Theme.cautionText
        case .calm: Color.primary
        }
        let title = window.model.map { "\(window.label) · \($0)" } ?? window.label
        let percent = UsageWindows.percentText(left)
        let reset = tone != .calm ? UsageWindows.resetLabel(window.resetsAt, now: now) : ""

        return VStack(alignment: .leading, spacing: Theme.Space.xxs) {
            HStack(spacing: Theme.Space.s) {
                Text(title)
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .scaledFrame(minWidth: Theme.Size.box50, alignment: .leading)
                MeterBar(parts: [MeterBar.Part(share: left / 100.0, color: barColor)], thickness: Theme.Size.barWide)
                Text(percent)
                    .font(Theme.Font.labelStrong.monospacedDigit())
                    .foregroundStyle(inkColor)
                    .lineLimit(1)
                    .fixedSize()
            }
            if !reset.isEmpty {
                Text(reset)
                    .font(Theme.Font.label.monospacedDigit())
                    .foregroundStyle(inkColor)
                    .lineLimit(1)
                    .frame(maxWidth: .infinity, alignment: .trailing)
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel([accountName, title, String(localized: "resources.quotas.remainingA11y", defaultValue: "\(percent) left", comment: "VoiceOver label for remaining subscription quota"), reset]
            .filter { !$0.isEmpty }
            .joined(separator: ", "))
    }
}
