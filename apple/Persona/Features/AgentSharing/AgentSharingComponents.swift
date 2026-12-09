import SwiftUI
#if canImport(UIKit)
import UIKit
#endif

/// Localized display strings for Agent sharing enums and metadata.
enum AgentSharingCopy {
    static func status(_ status: AgentShareMetadata.Status) -> String {
        switch status {
        case .active: String(localized: "Active [Agent Sharing]")
        case .revoked: String(localized: "Revoked [Agent Sharing]")
        case .expired: String(localized: "Expired [Agent Sharing]")
        }
    }

    static func publicationStatus(_ status: AgentShareMetadata.PublicationStatus) -> String {
        switch status {
        case .frozen: String(localized: "Future messages off [Agent Sharing]")
        case .live: String(localized: "Future messages on [Agent Sharing]")
        case .paused: String(localized: "Future sharing paused [Agent Sharing]")
        }
    }

    static func role(_ role: String) -> String {
        role == "user"
            ? String(localized: "User [Agent Sharing]")
            : String(localized: "Assistant [Agent Sharing]")
    }

    static func selectionMode(_ mode: AgentShareSelection.Mode) -> String {
        switch mode {
        case .all: String(localized: "All messages [Agent Sharing]")
        case .from: String(localized: "From a message [Agent Sharing]")
        case .individual: String(localized: "Choose messages [Agent Sharing]")
        }
    }

    static func openAt(_ value: AgentShareOpenAt) -> String {
        switch value {
        case .start: String(localized: "Start of conversation [Agent Sharing]")
        case .latest: String(localized: "Latest message [Agent Sharing]")
        }
    }

    static func lifetime(_ value: AgentShareLifetime) -> String {
        if value == .oneDay {
            return String(localized: "1 day [Agent Sharing]")
        }
        let count = value.rawValue
        return String(localized: "\(count) days [Agent Sharing]")
    }

    static func toolsState(_ enabled: Bool) -> String {
        enabled
            ? String(localized: "Work details shown [Agent Sharing]")
            : String(localized: "Work details hidden [Agent Sharing]")
    }
}

/// Active-share link display with Copy / ShareLink actions and one-tap legacy link recovery.
/// Never renders for revoked or expired shares.
struct AgentSharingLinkControl: View {
    let share: AgentShareMetadata
    let model: AgentSharingModel

    var body: some View {
        if share.status == .active {
            if let urlString = share.publicURL {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Text(verbatim: urlString)
                        .font(Theme.Font.code)
                        .foregroundStyle(.primary)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(Theme.Space.s)
                        .background(Theme.Fill.well, in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
                        .accessibilityIdentifier("agentSharing.link.\(share.shareID)")

                    HStack(spacing: Theme.Space.s) {
                        Button {
                            copyLink(urlString)
                        } label: {
                            Label { Text("Copy link [Agent Sharing]").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.copy) }
                                .frame(maxWidth: .infinity)
                        }
                        .themedButton()
                        .disabled(model.busy)
                        .accessibilityIdentifier("agentSharing.copy.\(share.shareID)")

                        if let shareURL = URL(string: urlString) {
                            ShareLink(item: shareURL) {
                                Label { Text("Share").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.share) }
                                    .frame(maxWidth: .infinity)
                            }
                            .themedButton()
                            .disabled(model.busy)
                            .accessibilityIdentifier("agentSharing.share.\(share.shareID)")
                        }
                    }

                    if model.copiedShareID == share.shareID {
                        HStack(spacing: Theme.Space.xs) {
                            ThemedIcon(Theme.Icon.success)
                                .font(Theme.Font.captionStrong)
                                .foregroundStyle(Theme.accent)
                            Text("Link copied [Agent Sharing]")
                                .font(Theme.Font.captionStrong)
                                .foregroundStyle(.secondary)
                        }
                        .accessibilityIdentifier("agentSharing.copied.\(share.shareID)")
                    }

                    if model.issuedLinkIDs.contains(share.shareID) {
                        Text("Copyable link ready. Your previous link keeps working until this share expires or is revoked. [Agent Sharing]")
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                            .accessibilityIdentifier("agentSharing.legacyIssued.\(share.shareID)")
                    }
                }
            } else if !model.linkRecoveryUnavailable {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Text("Created before link recovery was added. Get a copyable link—your existing link keeps working until this share expires or is revoked. [Agent Sharing]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("agentSharing.legacyHelp.\(share.shareID)")

                    Button {
                        Task { await model.issueLink(shareID: share.shareID) }
                    } label: {
                        HStack(spacing: Theme.Space.xs) {
                            if model.issuingLinkID == share.shareID {
                                ProgressView()
                            } else {
                                ThemedIcon(Theme.Icon.link)
                            }
                            Text("Get copyable link [Agent Sharing]")
                                .lineLimit(1)
                        }
                        .frame(maxWidth: .infinity)
                    }
                    .themedButton()
                    .disabled(model.busy || model.issuingLinkID != nil)
                    .accessibilityIdentifier("agentSharing.issueLink.\(share.shareID)")
                }
            }
        }
    }

    private func copyLink(_ urlString: String) {
        #if canImport(UIKit)
        let ok = model.copyShareURL(urlString, shareID: share.shareID) { UIPasteboard.general.string = $0 }
        #else
        let ok = model.copyShareURL(urlString, shareID: share.shareID) { _ in }
        #endif
        #if os(iOS)
        if ok { Haptics.success() } else { Haptics.error() }
        #else
        _ = ok
        #endif
    }
}

/// Plain-language guidance card for `ownership_unbound`, `owner_enrollment_required`, `manager_owner_unbound`, and `hub_outdated`.
struct AgentSharingOwnershipGuidanceCard: View {
    let guidance: AgentSharingGuidance
    var isAlert = false
    var extensionSlot: AgentSharingOwnershipExtensionSlot = .none
    var busy = false
    var onRefresh: (() -> Void)? = nil

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                ThemedIcon(isAlert ? Theme.Icon.errorFilled : Theme.Icon.info)
                    .font(Theme.Font.bodyStrong)
                    .foregroundStyle(isAlert ? Theme.danger : Theme.caution)
                    .accessibilityHidden(true)
                Text(guidance.title)
                    .font(Theme.Font.heading)
                    .foregroundStyle(isAlert ? Theme.danger : .primary)
            }
            Text(guidance.why)
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
            Text(guidance.nextStep)
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)
            reservedExtensionSlot
            if let onRefresh {
                Button {
                    onRefresh()
                } label: {
                    Label { Text("Refresh [Agent Sharing]").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.retry) }
                }
                .themedButton()
                .disabled(busy)
                .accessibilityIdentifier("agentSharing.guidance.refresh")
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Theme.Space.l)
        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("agentSharing.guidance.\(guidance.code.rawValue)")
    }

    /// Extension point for delegated-session pending-claim confirmation; candidate claim mounts `AgentSharingCandidateClaimCard`.
    @ViewBuilder private var reservedExtensionSlot: some View {
        switch extensionSlot {
        case .none, .candidateClaim:
            EmptyView()
        }
    }
}

/// Itemized list of structurally hidden categories and per-category counts, aligned with Web's `OmissionBreakdown`.
struct AgentSharingOmissionsBreakdownView: View {
    let omissions: [String]
    let counts: [String: Int]
    var nested = false

    private var uniqueOmissions: [String] {
        var seen: Set<String> = []
        return omissions.filter { seen.insert($0).inserted }
    }

    var body: some View {
        let items = uniqueOmissions
        if !items.isEmpty {
            let content = VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text("Some records aren't included in shared links: [Agent Sharing]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                ForEach(items, id: \.self) { code in
                    Text(verbatim: "• \(AgentSharingGuidance.omissionLine(for: code, count: counts[code]))")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)

            Group {
                if nested {
                    content
                        .padding(Theme.Space.s)
                        .background(Theme.Fill.well, in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
                } else {
                    content
                        .padding(Theme.Space.m)
                        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
                }
            }
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("agentSharing.omissions")
        }
    }
}

/// Plain-language refusal card when filtering leaves no publishable messages (`empty_after_filter`),
/// aligned with Web's `EmptyAfterFilterNotice`. Creation is never offered when this card is shown.
struct AgentSharingEmptyAfterFilterCard: View {
    let omittedCount: Int
    let omissions: [String]
    let omissionCounts: [String: Int]

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.info)
                    .font(Theme.Font.bodyStrong)
                    .foregroundStyle(Theme.caution)
                    .accessibilityHidden(true)
                Text("Nothing left to share [Agent Sharing]")
                    .font(Theme.Font.heading)
                    .foregroundStyle(.primary)
            }

            Text("Every message in this conversation was hidden by the privacy filter (such as forwarded content, relayed turns, or tool output). No empty link can be created. [Agent Sharing]")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)

            Text(verbatim: "\(String(localized: "\(0) messages selected [Agent Sharing]")) · \(String(localized: "\(omittedCount) messages omitted [Agent Sharing]"))")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)

            AgentSharingOmissionsBreakdownView(omissions: omissions, counts: omissionCounts, nested: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Theme.Space.l)
        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("agentSharing.emptyAfterFilter")
    }
}

/// Multi-member candidate ownership claim card with a single confirm button (`POST /ownership-claim` with `{ confirmed: true }`),
/// aligned with Web's `CandidateClaimPanel`. Single-owner sessions auto-bind on `GET /share-catalog`.
struct AgentSharingCandidateClaimCard: View {
    let model: AgentSharingModel

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.info)
                    .font(Theme.Font.bodyStrong)
                    .foregroundStyle(Theme.accent)
                    .accessibilityHidden(true)
                Text("Claim this conversation to share [Agent Sharing]")
                    .font(Theme.Font.heading)
                    .foregroundStyle(.primary)
            }

            Text("This conversation was started on your behalf by an assistant. Claim it under your account to create a sharing link. [Agent Sharing]")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)

            Button {
                Task { await model.confirmClaim() }
            } label: {
                Text("Claim conversation [Agent Sharing]")
                    .lineLimit(1)
                    .frame(maxWidth: .infinity)
            }
            .themedButton(prominent: true)
            .disabled(!model.canConfirmClaim)
            .accessibilityIdentifier("agentSharing.claim.confirm")
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Theme.Space.l)
        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("agentSharing.claim.card")
    }
}

/// Read-only preview card for one sanitized shared message; renders Markdown safely and keeps work details collapsed by default (Super Rule 2).
struct AgentSharingMessageCard: View {
    let message: AgentSharePublicMessage
    @State private var workExpanded = false

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(AgentSharingCopy.role(message.role))
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.secondary)
            AgentSharingMarkdown(text: message.text)
            if let execution = message.execution, !execution.isEmpty {
                DisclosureButton(
                    kind: .details,
                    open: workExpanded,
                    identifier: "agentSharing.work.\(message.messageID)"
                ) {
                    withAnimation(Theme.Motion.standard) { workExpanded.toggle() }
                }
                if workExpanded {
                    VStack(alignment: .leading, spacing: Theme.Space.s) {
                        ForEach(Array(execution.enumerated()), id: \.offset) { _, item in
                            AgentSharingExecutionRow(item: item)
                        }
                    }
                    .padding(.top, Theme.Space.xs)
                }
            }
        }
        .padding(Theme.Space.m)
        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
    }
}

/// One execution step of a shared message (internal so the preview's rendering can be checked in tests).
struct AgentSharingExecutionRow: View {
    let item: AgentShareExecution

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            switch item {
            case .text(let text):
                AgentSharingMarkdown(text: text)
            case .agent(_, let text):
                Text("Agent report [Agent Sharing]")
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.primary)
                AgentSharingMarkdown(text: text)
            case .tool(_, let name, let arguments, let results):
                Text(verbatim: name)
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.primary)
                if !arguments.isEmpty {
                    Text("Arguments [Agent Sharing]")
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(.secondary)
                    Text(verbatim: arguments)
                        .font(Theme.Font.code)
                        .foregroundStyle(.secondary)
                }
                let shown = AgentShareToolResult.shown(results)
                if !shown.isEmpty {
                    Text("Results [Agent Sharing]")
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(.secondary)
                    ForEach(Array(shown.enumerated()), id: \.offset) { _, result in
                        Text(verbatim: result.text)
                            .font(Theme.Font.code)
                            .foregroundStyle(.secondary)
                    }
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Theme.Space.s)
        .background(Theme.Fill.well, in: RoundedRectangle(cornerRadius: Theme.Radius.badge, style: .continuous))
    }
}

/// Selectable row for picking messages from the catalog or marking sealed messages for removal.
/// Renders Markdown safely in compact mode so tapping selects the row reliably.
struct AgentSharingSelectableRow: View, Equatable {
    enum ControlStyle: Equatable { case radio, checkbox }

    let id: String
    let role: String
    let text: String
    let control: ControlStyle
    let selected: Bool
    let disabled: Bool
    let onTap: () -> Void

    static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.id == rhs.id && lhs.role == rhs.role && lhs.text == rhs.text
            && lhs.control == rhs.control && lhs.selected == rhs.selected && lhs.disabled == rhs.disabled
    }

    var body: some View {
        Button {
            onTap()
        } label: {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ThemedIcon(iconName)
                    .font(Theme.Font.body)
                    .foregroundStyle(selected ? Theme.accent : .secondary)
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(AgentSharingCopy.role(role))
                        .font(Theme.Font.captionStrong)
                        .foregroundStyle(.secondary)
                    AgentSharingMarkdown(text: text, compact: true)
                }
            }
            .padding(Theme.Space.m)
            .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
            .opacity(disabled ? 0.5 : 1)
        }
        .buttonStyle(.plain)
        .disabled(disabled)
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier("agentSharing.message.\(id)")
    }

    private var iconName: String {
        switch control {
        case .radio:
            selected ? Theme.Icon.successFilled : Theme.Icon.unchecked
        case .checkbox:
            selected ? Theme.Icon.checkedBox : Theme.Icon.uncheckedBox
        }
    }
}
