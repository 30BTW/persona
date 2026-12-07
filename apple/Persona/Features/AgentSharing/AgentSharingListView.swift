import SwiftUI

/// Lists existing sharing links for the current conversation and provides the New link entry point.
struct AgentSharingListView: View {
    let model: AgentSharingModel

    var body: some View {
        if model.errorCode == AgentSharingGuidance.Code.hubOutdated.rawValue, model.shares.isEmpty {
            EmptyView()
        } else {
            VStack(alignment: .leading, spacing: Theme.Space.block) {
                VStack(alignment: .leading, spacing: Theme.Space.m) {
                    Text("Existing links [Agent Sharing]")
                        .font(Theme.Font.sectionHeader)
                        .foregroundStyle(.secondary)

                    if model.shares.isEmpty, !model.busy {
                        Text("No sharing links yet. [Agent Sharing]")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .padding(Theme.Space.l)
                            .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
                            .accessibilityIdentifier("agentSharing.list.empty")
                    } else {
                        ForEach(model.shares) { share in
                            AgentSharingListRow(
                                share: share,
                                model: model,
                                showsToolsState: !model.isAssistant,
                                disabled: model.busy
                            ) {
                                Task { await model.edit(shareID: share.shareID) }
                            }
                        }
                    }
                }

                VStack(spacing: Theme.Space.s) {
                    Button {
                        Task { await model.beginCreate() }
                    } label: {
                        Label { Text("New link [Agent Sharing]").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.add) }
                            .frame(maxWidth: .infinity)
                    }
                    .themedButton(prominent: true)
                    .disabled(model.busy)
                    .accessibilityIdentifier("agentSharing.newLink")

                    Button {
                        Task { await model.list() }
                    } label: {
                        Label { Text("Refresh [Agent Sharing]").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.retry) }
                            .frame(maxWidth: .infinity)
                    }
                    .themedButton()
                    .disabled(model.busy)
                    .accessibilityIdentifier("agentSharing.refresh")
                }
            }
        }
    }
}

private struct AgentSharingListRow: View {
    let share: AgentShareMetadata
    let model: AgentSharingModel
    let showsToolsState: Bool
    let disabled: Bool
    let onEdit: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            HStack(alignment: .center, spacing: Theme.Space.m) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(AgentSharingCopy.status(share.status))
                        .font(Theme.Font.bodyStrong)
                        .foregroundStyle(statusColor)
                    Text(verbatim: "\(AgentSharingCopy.publicationStatus(share.publicationStatus)) · \(String(localized: "Expires [Agent Sharing]")) \(AgentShareDates.displayTime(share.expiresAt))")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                    if showsToolsState {
                        Text(verbatim: "\(String(localized: "\(share.selection.count) messages shared [Agent Sharing]")) · \(AgentSharingCopy.toolsState(share.showTools))")
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    } else {
                        Text("\(share.selection.count) messages shared [Agent Sharing]")
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)

                Button {
                    onEdit()
                } label: {
                    Text("Edit [Agent Sharing]").lineLimit(1)
                }
                .themedButton()
                .disabled(disabled)
                .accessibilityIdentifier("agentSharing.edit.\(share.shareID)")
            }

            AgentSharingLinkControl(share: share, model: model)
        }
        .padding(Theme.Space.l)
        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("agentSharing.row.\(share.shareID)")
    }

    private var statusColor: Color {
        switch share.status {
        case .active: .primary
        case .revoked: Theme.danger
        case .expired: .secondary
        }
    }
}
