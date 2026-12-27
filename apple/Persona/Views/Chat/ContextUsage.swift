import SwiftUI
import PersonaWire

/// How much of the model's window the agent's latest reply used (#3289, the web's #2430 `lib/context-usage.ts`): the
/// node reads it off the transcript (`Session.contextTokens` / `contextWindow`), the app works out the share.
nonisolated struct ContextUsage: Equatable, Sendable {
    /// At or past this share of the window used, the bar turns to the warning colour (the web's `CONTEXT_WARN_USED`).
    static let warnUsed = 80

    /// Whole percent of the window used, 0–100.
    var used: Int
    var tokens: Int
    var window: Int

    /// Whole percent left.
    var left: Int { 100 - used }
    var warns: Bool { used >= Self.warnUsed }
    /// 0…1 for the bar: what is left, like the web's header.
    var fractionLeft: Double { Double(left) / 100 }

    init?(tokens: Int?, window: Int?) {
        guard let tokens, let window, tokens > 0, window > 0 else { return nil }
        self.tokens = tokens
        self.window = window
        used = min(100, max(0, Int((Double(tokens) / Double(window) * 100).rounded())))
    }

    init?(_ session: Session?) { self.init(tokens: session?.contextTokens, window: session?.contextWindow) }

    /// 「还剩 61%」.
    var label: String { String(localized: "\(left)% left") }
    /// Pure remaining percentage for floating conversation top bar subtitles (e.g. `89%`, no prefix/suffix).
    var percentLabel: String { "\(left)%" }
    /// 「172K / 200K」 (for VoiceOver).
    var detail: String { "\(TokenFormat.count(tokens)) / \(TokenFormat.count(window))" }
}

/// Session Info's context row, under the tokens: the share left in words and a thin bar; the warning colour from 80% used.
struct ContextUsageRow: View {
    let usage: ContextUsage
    var onInspect: (() -> Void)? = nil

    var body: some View {
        let content = VStack(alignment: .leading, spacing: Theme.Space.s) {
            LabeledContent {
                HStack(spacing: Theme.Space.xs) {
                    Text(usage.label)
                        .font(Theme.Font.secondaryMedium)
                        .monospacedDigit()
                        .foregroundStyle(usage.warns ? Theme.caution : Color.secondary)
                    if onInspect != nil {
                        ThemedIcon(Theme.Icon.disclosure)
                            .font(Theme.Font.label)
                            .foregroundStyle(.tertiary)
                    }
                }
            } label: {
                Label("Context Remaining", systemImage: Theme.Icon.context).lineLimit(1)
            }
            ProgressView(value: usage.fractionLeft)
                .tint(usage.warns ? Theme.caution : Theme.accent)
                .accessibilityHidden(true)
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel("Context \(usage.label), \(usage.used)% used, window \(usage.detail)")
        if let onInspect {
            Button(action: onInspect) { content }
                .buttonStyle(.plain)
                .accessibilityIdentifier("context-usage-inspect")
        } else {
            content
        }
    }
}
