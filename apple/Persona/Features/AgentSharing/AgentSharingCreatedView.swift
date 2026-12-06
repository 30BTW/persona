import SwiftUI
#if canImport(UIKit)
import UIKit
#endif

/// Displays the one-time bearer share link immediately after creation with Copy and system Share actions.
/// The link is held only in memory for this screen and cleared when navigating away or dismissing the sheet.
struct AgentSharingCreatedView: View {
    let model: AgentSharingModel

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.block) {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                HStack(spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.successFilled)
                        .font(Theme.Font.title)
                        .foregroundStyle(Theme.accent)
                    Text("Link created [Agent Sharing]")
                        .font(Theme.Font.title)
                }

                NoticeBanner(
                    text: String(localized: "Copy this link now. It's shown only once and can't be recovered. If you lose it, revoke it and create a new one. [Agent Sharing]"),
                    tone: .caution,
                    lineLimit: nil
                )

                if let urlString = model.publicURL {
                    Text(verbatim: urlString)
                        .font(Theme.Font.code)
                        .foregroundStyle(.primary)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(Theme.Space.m)
                        .background(Theme.Fill.well, in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
                        .accessibilityIdentifier("agentSharing.created.link")
                }

                if model.copied {
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.success)
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(Theme.accent)
                        Text("Link copied [Agent Sharing]")
                            .font(Theme.Font.captionStrong)
                            .foregroundStyle(.secondary)
                    }
                    .accessibilityIdentifier("agentSharing.created.copied")
                }

                VStack(spacing: Theme.Space.s) {
                    Button {
                        copyLink()
                    } label: {
                        Label { Text("Copy link [Agent Sharing]").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.copy) }
                            .frame(maxWidth: .infinity)
                    }
                    .themedButton(prominent: true)
                    .disabled(model.publicURL == nil || model.busy)
                    .accessibilityIdentifier("agentSharing.created.copy")

                    if let urlString = model.publicURL, let shareURL = URL(string: urlString) {
                        ShareLink(item: shareURL) {
                            Label { Text("Share").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.share) }
                                .frame(maxWidth: .infinity)
                        }
                        .themedButton()
                        .disabled(model.busy)
                        .accessibilityIdentifier("agentSharing.created.systemShare")
                    }

                    Button {
                        Task { await model.list() }
                    } label: {
                        Text("Existing links [Agent Sharing]").lineLimit(1)
                            .frame(maxWidth: .infinity)
                    }
                    .themedButton()
                    .disabled(model.busy)
                    .accessibilityIdentifier("agentSharing.created.existingLinks")
                }
            }
            .padding(Theme.Space.l)
            .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
        }
    }

    private func copyLink() {
        #if canImport(UIKit)
        let ok = model.copyPublicURL { UIPasteboard.general.string = $0 }
        #else
        let ok = model.copyPublicURL { _ in }
        #endif
        #if os(iOS)
        if ok { Haptics.success() } else { Haptics.error() }
        #else
        _ = ok
        #endif
    }
}
