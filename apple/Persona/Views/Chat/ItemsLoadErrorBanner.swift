import SwiftUI

/// Pinned transcript load-error banner shown above the chat scroller whenever `GET /items` fails or times out while
/// the chat is empty or not yet anchored to an authoritative tail page (#22336). Mirrors `ItemsLoadErrorNotice.tsx`.
struct ItemsLoadErrorBanner: View {
    var kind: ItemsLoadErrorKind
    var detail: String?
    var retrying: Bool
    var autoRetryPending: Bool
    var onRetry: () -> Void

    private var icon: String {
        switch kind {
        case .timeout: Theme.Icon.time
        case .failed: Theme.Icon.offline
        case .unavailable: Theme.Icon.error
        }
    }

    private var tint: Color {
        kind == .timeout ? Theme.caution : Theme.danger
    }

    var body: some View {
        HStack(alignment: .top, spacing: Theme.Space.s) {
            ThemedIcon(icon)
                .font(Theme.Font.secondaryStrong)
                .foregroundStyle(tint)
                .padding(.top, Theme.Space.xxs)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                Text(ItemsLoadErrorClassifier.headline(for: kind))
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.primary)
                    .fixedSize(horizontal: false, vertical: true)
                if let detail = detail?.trimmingCharacters(in: .whitespacesAndNewlines), !detail.isEmpty {
                    Text(detail)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if autoRetryPending && !retrying {
                    Text("Retrying automatically…")
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: Theme.Space.xs)
            Button(action: onRetry) {
                HStack(spacing: Theme.Space.xs) {
                    if retrying { ProgressView().controlSize(.mini) }
                    Text(retrying ? String(localized: "Retrying…") : String(localized: "Retry"))
                        .lineLimit(1)
                }
            }
            .themedButton()
            .controlSize(.small)
            .disabled(retrying)
            .accessibilityIdentifier("chat.items-load-error.retry")
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.vertical, Theme.Space.s)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(tint.opacity(0.1))
        .overlay(alignment: .bottom) { Divider() }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.items-load-error")
    }
}

/// Middle-of-transcript hint shown when initial history fails with `historyNotFound` and the chat has no visible
/// messages (#28506). Mirrors `ItemsLoadErrorHint` in `web/src/views/chat/ItemsLoadErrorNotice.tsx`.
struct ItemsLoadErrorHintView: View {
    var canCompose: Bool
    var retrying: Bool
    var onRetry: () -> Void

    static func message(canCompose: Bool) -> String {
        canCompose
            ? String(localized: "The earlier messages didn't load. You can still send a message below.")
            : String(localized: "The earlier messages didn't load.")
    }

    static func canCompose(
        backgroundActivity: Bool,
        viewingSubagent: Bool,
        viewingHistory: Bool,
        session: Session?,
        canAutoResumeStopped: Bool,
        offlineManager: Bool = false,
        offlineCannotHold: Bool = false,
        healthWritable: Bool = true
    ) -> Bool {
        guard !backgroundActivity, !viewingSubagent, !viewingHistory,
              let session, !session.unlisted, !session.isArchivedAgent,
              !session.isTerminalOnly, !offlineManager else {
            return false
        }
        if session.isHealth && !healthWritable { return false }
        if session.isStopped { return canAutoResumeStopped }
        if session.canSend { return !offlineCannotHold }
        return canAutoResumeStopped
    }

    var body: some View {
        VStack(spacing: Theme.Space.m) {
            Text(Self.message(canCompose: canCompose))
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .fixedSize(horizontal: false, vertical: true)
            Button(action: onRetry) {
                HStack(spacing: Theme.Space.xs) {
                    if retrying { ProgressView().controlSize(.mini) }
                    Text(retrying ? String(localized: "Retrying…") : String(localized: "Retry"))
                        .lineLimit(1)
                }
            }
            .themedButton()
            .disabled(retrying)
            .accessibilityIdentifier("chat.items-load-hint.retry")
        }
        .padding(.horizontal, Theme.Space.xxl)
        .padding(.vertical, Theme.Space.xxl)
        .frame(maxWidth: .infinity)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("chat.items-load-hint")
    }
}
