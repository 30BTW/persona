import SwiftUI

/// Create and edit form aligned with `web/src/sharing/SharingDialog.tsx`.
struct AgentSharingFormView: View {
    let model: AgentSharingModel
    let onRequestRevokeConfirmation: () -> Void

    private var isEditing: Bool { model.stage == .edit }
    private var blocked: Bool { model.busy || !model.isActiveTarget }
    private var disabledWiden: Bool { blocked || !model.canWiden || !model.removedIDs.isEmpty }
    private var futureUnavailable: Bool {
        if model.stage == .create || model.replacing {
            return model.catalog?.canIncludeFuture != true
        }
        return !model.canWiden
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.block) {
            if let target = model.target {
                targetStatusCard(target)
            }

            if model.stage == .create || model.replacing {
                catalogSection
            } else {
                sealedSection
            }

            if showsPolicyControls {
                policySection
                openAtSection
                lifetimeSection
                transportWarningSection
                actionButtons
            } else {
                secondaryNavigationButtons
            }
        }
    }

    private var showsPolicyControls: Bool {
        if model.stage == .create {
            return model.catalog?.canShare == true && !model.isClaimingCandidate
        }
        return true
    }

    // MARK: - Target Status (Edit)

    private func targetStatusCard(_ target: AgentShareMetadata) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            VStack(alignment: .leading, spacing: Theme.Space.xs) {
                Text(AgentSharingCopy.status(target.status))
                    .font(Theme.Font.heading)
                    .foregroundStyle(target.status == .revoked ? Theme.danger : .primary)
                Text(AgentSharingCopy.publicationStatus(target.publicationStatus))
                    .font(Theme.Font.secondary)
                    .foregroundStyle(.secondary)
                if target.publicationStatus == .paused {
                    Text(AgentSharingGuidance.pauseReasonResource(for: target.pauseReason))
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            }

            AgentSharingLinkControl(share: target, model: model)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Theme.Space.l)
        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
    }

    // MARK: - Compact Summary & Catalog Selection (Create / Replace)

    @ViewBuilder private var catalogSection: some View {
        if let catalog = model.catalog {
            if !catalog.canShare {
                if catalog.reason == "empty_after_filter" {
                    AgentSharingEmptyAfterFilterCard(
                        omittedCount: catalog.omittedMessages,
                        omissions: catalog.omissions,
                        omissionCounts: catalog.omissionCounts
                    )
                } else {
                    switch model.ownershipExtensionSlot {
                    case .candidateClaim:
                        AgentSharingCandidateClaimCard(model: model)
                    case .none:
                        if let guidance = AgentSharingGuidance.forCode(catalog.reason) {
                            AgentSharingOwnershipGuidanceCard(
                                guidance: guidance,
                                isAlert: false,
                                extensionSlot: .none,
                                busy: model.busy
                            ) {
                                Task { await model.refreshCatalog() }
                            }
                        } else {
                            NoticeBanner(
                                text: AgentSharingGuidance.errorText(for: catalog.reason ?? "unavailable"),
                                tone: .caution,
                                lineLimit: nil
                            ) {
                                Button("Refresh [Agent Sharing]") {
                                    Task { await model.refreshCatalog() }
                                }
                                .disabled(model.busy)
                            }
                        }
                    }
                }
            } else {
                VStack(alignment: .leading, spacing: Theme.Space.m) {
                    if catalog.automatedSummaryWarning {
                        NoticeBanner(
                            text: String(localized: "This is an automated scheduled summary and may include private facts, schedules, or workspace notes. Review every line carefully before sharing. [Agent Sharing]"),
                            tone: .caution,
                            lineLimit: nil
                        )
                        .accessibilityIdentifier("agentSharing.catalog.automatedSummaryWarning")
                    }

                    Text("Messages to share [Agent Sharing]")
                        .font(Theme.Font.sectionHeader)
                        .foregroundStyle(.secondary)

                    Picker(
                        String(localized: "Messages to share [Agent Sharing]"),
                        selection: Binding(
                            get: { model.selection.mode },
                            set: { model.setSelectionMode($0) }
                        )
                    ) {
                        ForEach(AgentShareSelection.Mode.allCases) { mode in
                            Text(AgentSharingCopy.selectionMode(mode)).tag(mode)
                        }
                    }
                    .pickerStyle(.segmented)
                    .disabled(blocked)
                    .accessibilityIdentifier("agentSharing.selectionMode")

                    compactSummaryCard(catalog)

                    if model.selection.mode != .all {
                        catalogMessagePicker(catalog)
                    }
                }
            }
        }
    }

    private func compactSummaryCard(_ catalog: AgentShareCatalog) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text(verbatim: summaryMetadataLine(catalog))
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.secondary)
                .accessibilityIdentifier("agentSharing.summaryMeta")

            if model.selection.mode != .all, let count = model.selectedCount {
                Text("\(count) messages selected [Agent Sharing]")
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.primary)
                    .accessibilityIdentifier("agentSharing.selectedCount")
            }

            if !catalog.omissions.isEmpty {
                AgentSharingOmissionsBreakdownView(
                    omissions: catalog.omissions,
                    counts: catalog.omissionCounts,
                    nested: true
                )
            }

            if !catalog.complete {
                NoticeBanner(
                    text: String(localized: "The source couldn't be covered completely. Refresh the catalog before sharing. [Agent Sharing]"),
                    tone: .caution,
                    lineLimit: nil
                ) {
                    Button("Refresh [Agent Sharing]") {
                        Task { await model.refreshCatalog() }
                    }
                    .disabled(model.busy)
                }
            }

            if model.selection.mode == .all, !model.recentMessageSummaries.isEmpty {
                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    Text("Latest messages [Agent Sharing]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                    ForEach(model.recentMessageSummaries) { item in
                        HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xs) {
                            Text(AgentSharingCopy.role(item.role))
                                .font(Theme.Font.captionStrong)
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                            Text(verbatim: item.snippet)
                                .font(Theme.Font.caption)
                                .foregroundStyle(.primary)
                                .lineLimit(1)
                                .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    }
                }
                .padding(.top, Theme.Space.xxs)
                .accessibilityIdentifier("agentSharing.recentMessages")
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(Theme.Space.l)
        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("agentSharing.summaryCard")
    }

    private func summaryMetadataLine(_ catalog: AgentShareCatalog) -> String {
        var parts: [String] = [String(localized: "\(model.catalogTotalCount) messages [Agent Sharing]")]
        if let timeRange = model.catalogTimeRange, !timeRange.isEmpty {
            parts.append(timeRange)
        }
        if catalog.omittedMessages > 0 {
            parts.append(String(localized: "\(catalog.omittedMessages) messages omitted [Agent Sharing]"))
        }
        return parts.joined(separator: " · ")
    }

    private func catalogMessagePicker(_ catalog: AgentShareCatalog) -> some View {
        LazyVStack(alignment: .leading, spacing: Theme.Space.s) {
            ForEach(catalog.messages) { message in
                let isSelected = isCatalogMessageSelected(message.messageID)
                let atLimit: Bool = {
                    if case .individual(let ids) = model.selection {
                        return ids.count >= 1000 && !isSelected
                    }
                    return false
                }()
                AgentSharingSelectableRow(
                    id: message.messageID,
                    role: message.role,
                    text: message.text,
                    control: model.selection.mode == .from ? .radio : .checkbox,
                    selected: isSelected,
                    disabled: blocked || !message.selectable || atLimit
                ) {
                    model.toggleIndividualMessage(message.messageID)
                }
                .equatable()
            }

            if catalog.nextCursor != nil {
                if model.loadingMoreCatalog {
                    HStack(spacing: Theme.Space.s) {
                        ProgressView()
                        Text("Loading… [Agent Sharing]")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                    .frame(maxWidth: .infinity, alignment: .center)
                    .padding(.vertical, Theme.Space.s)
                } else {
                    Button {
                        Task { await model.moreCatalog() }
                    } label: {
                        Text("Load more [Agent Sharing]").lineLimit(1)
                            .frame(maxWidth: .infinity)
                    }
                    .themedButton()
                    .disabled(model.busy)
                    .accessibilityIdentifier("agentSharing.catalog.more")
                }
            }
        }
        .accessibilityIdentifier("agentSharing.catalog.picker")
    }

    private func isCatalogMessageSelected(_ id: String) -> Bool {
        switch model.selection {
        case .all:
            true
        case .from(let startID):
            startID == id
        case .individual(let ids):
            ids.contains(id)
        }
    }

    // MARK: - Sealed Messages (Edit)

    private var sealedSection: some View {
        VStack(alignment: .leading, spacing: Theme.Space.m) {
            Text("Shared messages [Agent Sharing]")
                .font(Theme.Font.sectionHeader)
                .foregroundStyle(.secondary)
            Text("Select shared messages to remove. Narrowing and revocation don't need the source computer online. [Agent Sharing]")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)

            if let sealed = model.sealed {
                LazyVStack(alignment: .leading, spacing: Theme.Space.s) {
                    ForEach(sealed.messages) { message in
                        let marked = model.removedIDs.contains(message.messageID)
                        let atLimit = model.removedIDs.count >= 1000 && !marked
                        AgentSharingSelectableRow(
                            id: message.messageID,
                            role: message.role,
                            text: message.text,
                            control: .checkbox,
                            selected: marked,
                            disabled: blocked || atLimit
                        ) {
                            model.toggleRemovedMessage(message.messageID)
                        }
                        .equatable()
                    }
                    if sealed.nextCursor != nil {
                        if model.loadingMoreSealed {
                            HStack(spacing: Theme.Space.s) {
                                ProgressView()
                                Text("Loading… [Agent Sharing]")
                                    .font(Theme.Font.secondary)
                                    .foregroundStyle(.secondary)
                            }
                            .frame(maxWidth: .infinity, alignment: .center)
                            .padding(.vertical, Theme.Space.s)
                        } else {
                            Button {
                                Task { await model.moreSealed() }
                            } label: {
                                Text("Load more [Agent Sharing]").lineLimit(1)
                                    .frame(maxWidth: .infinity)
                            }
                            .themedButton()
                            .disabled(blocked)
                            .accessibilityIdentifier("agentSharing.sealed.more")
                        }
                    }
                }
            }

            HStack(spacing: Theme.Space.s) {
                Button {
                    Task { await model.replaceSelection() }
                } label: {
                    Text("Replace selection… [Agent Sharing]").lineLimit(1)
                        .frame(maxWidth: .infinity)
                }
                .themedButton()
                .disabled(disabledWiden)
                .accessibilityIdentifier("agentSharing.replaceSelection")

                if !model.removedIDs.isEmpty {
                    Button {
                        model.clearRemoved()
                    } label: {
                        Text("Cancel [Agent Sharing]").lineLimit(1)
                    }
                    .themedButton()
                    .disabled(blocked)
                }
            }

            if !model.canWiden {
                Text(AgentSharingGuidance.errorText(for: model.widenReason ?? "authority_unavailable"))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
            }
        }
    }

    // MARK: - Policy Options

    private var policySection: some View {
        VStack(spacing: Theme.Space.flush) {
            Toggle(
                isOn: Binding(
                    get: { model.includeFuture },
                    set: { model.setIncludeFuture($0) }
                )
            ) {
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text("Include future messages [Agent Sharing]")
                        .font(Theme.Font.body)
                    Text("Only new completed messages after creation are included. Re-enabling skips the disabled interval. [Agent Sharing]")
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                }
            }
            .disabled(blocked || (!model.includeFuture && (futureUnavailable || !model.removedIDs.isEmpty)))
            .padding(Theme.Space.l)
            .accessibilityIdentifier("agentSharing.toggle.future")

            if !model.isAssistant {
                Divider()

                Toggle(
                    isOn: Binding(
                        get: { model.showTools },
                        set: { model.setShowTools($0) }
                    )
                ) {
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text("Include work details [Agent Sharing]")
                            .font(Theme.Font.body)
                        Text("Include associated tool calls and intermediate work. Readers expand them manually. [Agent Sharing]")
                            .font(Theme.Font.caption)
                            .foregroundStyle(.secondary)
                    }
                }
                .disabled(blocked || (!model.showTools && isEditing && (!model.canWiden || !model.removedIDs.isEmpty)))
                .padding(Theme.Space.l)
                .accessibilityIdentifier("agentSharing.toggle.tools")
            }
        }
        .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
    }

    // MARK: - Opening Position (`open_at`)

    private var openAtSection: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text("Open at [Agent Sharing]")
                .font(Theme.Font.sectionHeader)
                .foregroundStyle(.secondary)

            Picker(
                String(localized: "Open at [Agent Sharing]"),
                selection: Binding(
                    get: { model.openAt },
                    set: { model.setOpenAt($0) }
                )
            ) {
                ForEach(AgentShareOpenAt.allCases) { option in
                    Text(AgentSharingCopy.openAt(option)).tag(option)
                }
            }
            .pickerStyle(.segmented)
            .disabled(blocked)
            .accessibilityIdentifier("agentSharing.openAtPicker")

            Text("Choose where the shared page opens for readers. [Agent Sharing]")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
        }
        .id("agentSharing.openAtAnchor")
    }

    // MARK: - Lifetime / Expiry

    private var lifetimeSection: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            Text(isEditing
                 ? String(localized: "Expires [Agent Sharing]")
                 : String(localized: "Link lifetime [Agent Sharing]"))
                .font(Theme.Font.sectionHeader)
                .foregroundStyle(.secondary)

            if isEditing {
                DatePicker(
                    String(localized: "Expires [Agent Sharing]"),
                    selection: Binding(
                        get: { model.selectedExpiryDate },
                        set: { model.setExpiryDate($0) }
                    ),
                    in: model.minExpiryDate...(model.maxExpiryDate ?? model.minExpiryDate.addingTimeInterval(30 * 86_400)),
                    displayedComponents: [.date, .hourAndMinute]
                )
                .disabled(blocked)
                .padding(Theme.Space.l)
                .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
                .accessibilityIdentifier("agentSharing.expiryPicker")
            } else {
                Picker(
                    String(localized: "Link lifetime [Agent Sharing]"),
                    selection: Binding(
                        get: { model.lifetime },
                        set: { model.setLifetime($0) }
                    )
                ) {
                    ForEach(AgentShareLifetime.allCases) { option in
                        Text(AgentSharingCopy.lifetime(option)).tag(option)
                    }
                }
                .pickerStyle(.segmented)
                .disabled(blocked)
                .accessibilityIdentifier("agentSharing.lifetimePicker")
            }

            Text("A link can last at most 30 days from its creation. Create a new link for a longer period. [Agent Sharing]")
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
        }
        .id("agentSharing.lifetimeAnchor")
    }

    // MARK: - Plain-HTTP Transport Warning (Shown only when hub requires insecure transport ack)

    @ViewBuilder private var transportWarningSection: some View {
        if model.requiresTransportAck {
            VStack(alignment: .leading, spacing: Theme.Space.m) {
                NoticeBanner(
                    text: AgentSharingGuidance.transportWarning(model.effectiveTransportWarning),
                    tone: .caution,
                    lineLimit: nil
                )
                Toggle(
                    isOn: Binding(
                        get: { model.transportAcknowledged },
                        set: { model.setTransportAcknowledged($0) }
                    )
                ) {
                    Text("I understand the HTTP transport risk and want to create or update this link. [Agent Sharing]")
                        .font(Theme.Font.secondary)
                }
                .disabled(blocked)
                .accessibilityIdentifier("agentSharing.ackTransport")
            }
            .padding(Theme.Space.l)
            .surface(in: RoundedRectangle(cornerRadius: Theme.Radius.card, style: .continuous))
            .accessibilityElement(children: .contain)
            .accessibilityIdentifier("agentSharing.httpWarning")
        }
    }

    // MARK: - Secondary Actions (Primary Create / Save / Preview live in the pinned sheet footer)

    private var actionButtons: some View {
        VStack(spacing: Theme.Space.s) {
            if isEditing, let target = model.target {
                Button(role: .destructive) {
                    onRequestRevokeConfirmation()
                } label: {
                    Label { Text("Revoke link [Agent Sharing]").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.delete) }
                        .frame(maxWidth: .infinity)
                }
                .themedButton()
                .disabled(model.busy || target.status != .active)
                .accessibilityIdentifier("agentSharing.revokeButton")
            }

            if model.replacing {
                Button {
                    model.keepSealedSelection()
                } label: {
                    Text("Cancel [Agent Sharing]").lineLimit(1)
                        .frame(maxWidth: .infinity)
                }
                .themedButton()
                .disabled(model.busy)
            }

            secondaryNavigationButtons
        }
    }

    private var secondaryNavigationButtons: some View {
        Button {
            Task { await model.list() }
        } label: {
            Text("Back [Agent Sharing]").lineLimit(1)
                .frame(maxWidth: .infinity)
        }
        .themedButton()
        .disabled(model.busy)
        .accessibilityIdentifier("agentSharing.backButton")
    }
}
