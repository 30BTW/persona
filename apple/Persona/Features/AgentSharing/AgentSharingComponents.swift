import SwiftUI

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

/// Plain-language guidance card for `ownership_unbound` and `owner_enrollment_required`,
/// matching Web (#24369) and reserving an explicit slot for upcoming delegated-session claim confirmation.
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

    private var uniqueOmissions: [String] {
        var seen: Set<String> = []
        return omissions.filter { seen.insert($0).inserted }
    }

    var body: some View {
        let items = uniqueOmissions
        if !items.isEmpty {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text("Some content is omitted because its format or authorship can't be verified. Only verified messages can be selected. [Agent Sharing]")
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                ForEach(items, id: \.self) { code in
                    Text(verbatim: "• \(AgentSharingGuidance.omissionLine(for: code, count: counts[code]))")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(Theme.Space.m)
            .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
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

            AgentSharingOmissionsBreakdownView(omissions: omissions, counts: omissionCounts)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Theme.Space.l)
        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("agentSharing.emptyAfterFilter")
    }
}

/// Candidate pending-claim preview and explicit one-step ownership confirmation card,
/// mounted via `AgentSharingOwnershipExtensionSlot.candidateClaim` and aligned with Web's `CandidateClaimPanel`.
struct AgentSharingCandidateClaimCard: View {
    let model: AgentSharingModel

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(alignment: .firstTextBaseline, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.info)
                    .font(Theme.Font.bodyStrong)
                    .foregroundStyle(Theme.accent)
                    .accessibilityHidden(true)
                Text("Confirm ownership before sharing [Agent Sharing]")
                    .font(Theme.Font.heading)
                    .foregroundStyle(.primary)
            }

            Text("This conversation was started on your behalf by an assistant. Review its sanitized preview and confirm it belongs to you before creating a sharing link. [Agent Sharing]")
                .font(Theme.Font.secondary)
                .foregroundStyle(.secondary)

            if let claimPreview = model.claimPreview {
                claimPreviewBody(claimPreview)
            } else {
                Button {
                    Task { await model.loadClaimPreview() }
                } label: {
                    Label {
                        Text("Review & confirm ownership [Agent Sharing]")
                            .multilineTextAlignment(.center)
                    } icon: {
                        ThemedIcon(Theme.Icon.view)
                    }
                    .frame(maxWidth: .infinity)
                }
                .themedButton(prominent: true)
                .disabled(model.busy)
                .accessibilityIdentifier("agentSharing.claim.review")
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Theme.Space.l)
        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("agentSharing.claim.card")
    }

    @ViewBuilder
    private func claimPreviewBody(_ claimPreview: AgentShareOwnershipClaimPreview) -> some View {
        let expired = model.isClaimPreviewExpired
        let sourceLabel = claimPreview.sourceKind.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            ? "—"
            : claimPreview.sourceKind
        let count = claimPreview.messageCount
        let expiresDisplay = AgentShareDates.displayTime(claimPreview.expiresAt)

        VStack(alignment: .leading, spacing: Theme.Space.m) {
            Text("Ownership confirmation preview [Agent Sharing]")
                .font(Theme.Font.bodyStrong)
                .foregroundStyle(.primary)

            Text("Source: \(sourceLabel) · \(count) messages · Valid until \(expiresDisplay) [Agent Sharing]")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .accessibilityIdentifier("agentSharing.claim.meta")

            if !claimPreview.complete {
                NoticeBanner(
                    text: String(localized: "This source is incomplete and cannot be confirmed until its complete transcript can be verified. [Agent Sharing]"),
                    tone: .danger,
                    lineLimit: nil
                )
                .accessibilityIdentifier("agentSharing.claim.incomplete")
            }

            if expired {
                NoticeBanner(
                    text: String(localized: "This preview expired. Refresh the preview before confirming ownership. [Agent Sharing]"),
                    tone: .danger,
                    lineLimit: nil
                )
                .accessibilityIdentifier("agentSharing.claim.expired")
            }

            if claimPreview.preview.isEmpty {
                Text("No displayable messages were found in this preview. [Agent Sharing]")
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                    .accessibilityIdentifier("agentSharing.claim.empty")
            } else {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    ForEach(claimPreview.preview) { message in
                        AgentSharingMessageCard(message: message)
                    }
                }
                .accessibilityIdentifier("agentSharing.claim.messages")
            }

            if claimPreview.nextCursor != nil {
                Button {
                    Task { await model.moreClaimPreview() }
                } label: {
                    Text("Load more [Agent Sharing]")
                        .multilineTextAlignment(.center)
                        .frame(maxWidth: .infinity)
                }
                .themedButton()
                .disabled(model.busy)
                .accessibilityIdentifier("agentSharing.claim.more")
            }

            if claimPreview.complete && !expired {
                Toggle(
                    isOn: Binding(
                        get: { model.claimAcknowledged },
                        set: { model.setClaimAcknowledged($0) }
                    )
                ) {
                    Text("I've reviewed this preview and confirm this conversation belongs to me. [Agent Sharing]")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.primary)
                        .multilineTextAlignment(.leading)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
                .toggleStyle(.tickBox)
                .frame(maxWidth: .infinity, minHeight: Theme.Size.tapTarget, alignment: .leading)
                .padding(Theme.Space.m)
                .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous))
                .disabled(model.busy || !model.claimPreviewValid)
                .accessibilityIdentifier("agentSharing.claim.ack")
            }

            VStack(spacing: Theme.Space.s) {
                Button {
                    Task { await model.confirmClaim() }
                } label: {
                    Text("Confirm ownership [Agent Sharing]")
                        .multilineTextAlignment(.center)
                        .frame(maxWidth: .infinity)
                }
                .themedButton(prominent: true)
                .disabled(!model.canConfirmClaim)
                .accessibilityIdentifier("agentSharing.claim.confirm")

                Button {
                    Task { await model.loadClaimPreview() }
                } label: {
                    Label {
                        Text("Refresh preview [Agent Sharing]")
                            .multilineTextAlignment(.center)
                    } icon: {
                        ThemedIcon(Theme.Icon.retry)
                    }
                    .frame(maxWidth: .infinity)
                }
                .themedButton()
                .disabled(model.busy)
                .accessibilityIdentifier("agentSharing.claim.refresh")
            }
        }
    }
}

/// Read-only preview card for one sanitized shared message; work details stay collapsed by default (Super Rule 2).
struct AgentSharingMessageCard: View {
    let message: AgentSharePublicMessage
    @State private var workExpanded = false

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(AgentSharingCopy.role(message.role))
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.secondary)
            Text(verbatim: message.text)
                .font(Theme.Font.secondary)
                .foregroundStyle(.primary)
                .frame(maxWidth: .infinity, alignment: .leading)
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

private struct AgentSharingExecutionRow: View {
    let item: AgentShareExecution

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            switch item {
            case .text(let text):
                Text(verbatim: text)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            case .agent(_, let text):
                Text("Agent report [Agent Sharing]")
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.primary)
                Text(verbatim: text)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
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
                if !results.isEmpty {
                    Text("Results [Agent Sharing]")
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(.secondary)
                    ForEach(Array(results.enumerated()), id: \.offset) { _, result in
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
                    Text(verbatim: text)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.primary)
                        .multilineTextAlignment(.leading)
                        .frame(maxWidth: .infinity, alignment: .leading)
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
