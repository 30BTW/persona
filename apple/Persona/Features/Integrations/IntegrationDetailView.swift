#if os(iOS) && canImport(PersonaIntegrations)
import PersonaIntegrations
import SwiftUI

/// Capability-composed Integration detail page driven by `IntegrationsStore.viewState.detail`
/// (`docs/apple/integrations.md`, `docs/design/DESIGN_SYSTEM.md`).
struct IntegrationDetailView: View {
    @Environment(AppModel.self) private var model
    let store: IntegrationsStore
    let ref: IntegrationRef
    let fallbackTitle: String

    private var detailState: IntegrationDetailState? {
        guard let current = store.viewState.detail, current.ref == ref else { return nil }
        return current
    }

    private var title: String {
        if case .loaded(let detail) = detailState?.content {
            return detail.item.name
        }
        return fallbackTitle
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("IntegrationDetailView")
        #endif
        SettingsForm {
            switch detailState?.content {
            case .none, .idle, .loading:
                Section {
                    HStack(spacing: Theme.Space.m) {
                        ProgressView()
                        Text("Loading details… [Integrations]")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                    .padding(.vertical, Theme.Space.s)
                }
            case .failed(let failure):
                Section {
                    IntegrationsErrorCard(
                        title: String(localized: "Couldn't Load Details [Integrations]"),
                        message: IntegrationsPresentation.failureMessage(failure),
                        retryID: "integration-detail-retry"
                    ) {
                        Task { await store.send(.openDetail(ref)) }
                    }
                }
            case .loaded(let detail):
                IntegrationDetailHeroSection(item: detail.item)
                let failedSources = IntegrationsPresentation.sourceErrors(in: detail.availability)
                if !failedSources.isEmpty {
                    Section {
                        IntegrationsPartialFailureBanner(sources: failedSources) {
                            Task { await store.send(.openDetail(ref)) }
                        }
                    }
                }
                if detail.sections.isEmpty {
                    Section {
                        Text("No additional settings are exposed for this integration. [Integrations]")
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                } else {
                    ForEach(detail.sections, id: \.stableKey) { section in
                        if let heading = IntegrationsPresentation.sectionTitle(section.kind) {
                            IntegrationSectionCard(
                                heading: heading,
                                section: section,
                                managerRoute: model.settingsRoute(section.ref.manager.rawValue),
                                onOpenEditor: { targetRef in
                                    Task { await store.send(.showEditor(targetRef)) }
                                },
                                onRetry: {
                                    Task { await store.send(.openDetail(ref)) }
                                }
                            )
                        }
                    }
                }
            }
        }
        .accessibilityIdentifier("integration-detail-list")
        .themedPage()
        .detailTitle(title)
        .navigationBarTitleDisplayMode(.inline)
        .task(id: ref) {
            await store.send(.openDetail(ref))
        }
        .refreshable {
            await store.send(.openDetail(ref))
        }
        .sheet(isPresented: editorPresented) {
            if let editor = store.viewState.editor {
                IntegrationEditorSheet(store: store, editor: editor) {
                    await store.send(.openDetail(ref))
                    if let manager = store.viewState.manager {
                        await store.send(.refreshCatalog(manager))
                    }
                }
            }
        }
    }

    private var editorPresented: Binding<Bool> {
        Binding(
            get: { store.viewState.editor != nil },
            set: { presented in
                if !presented, let activeRef = store.viewState.editor?.ref {
                    Task { await store.send(.closeEditor(activeRef)) }
                }
            }
        )
    }
}

private extension IntegrationSection {
    nonisolated var stableKey: String {
        "\(kind.rawValue)|\(ref.manager.rawValue)|\(ref.kind.rawValue)|\(ref.id.rawValue)"
    }
}

/// L1 Hero section showing identity, origin badge, live availability, and alerts.
private struct IntegrationDetailHeroSection: View {
    let item: IntegrationCatalogItem

    var body: some View {
        let status = IntegrationsPresentation.status(for: item.availability, ref: item.ref)
        Section {
            HStack(spacing: Theme.Space.m) {
                IntegrationMark(item: item)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    HStack(spacing: Theme.Space.xs) {
                        Text(item.name).font(Theme.Font.heading).lineLimit(2)
                        if let origin = IntegrationsPresentation.originLabel(item.origin) {
                            Chip(text: origin, look: .neutral)
                        }
                    }
                    HStack(spacing: Theme.Space.xs) {
                        Circle()
                            .fill(status.tone.color)
                            .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                        Text(status.text)
                            .font(Theme.Font.label)
                            .foregroundStyle(status.tone.textColor)
                    }
                }
                Spacer(minLength: Theme.Space.s)
            }
            .padding(.vertical, Theme.Space.xs)
            .accessibilityElement(children: .combine)
            .accessibilityIdentifier("integration-detail-hero")

            let capabilities = item.capabilities.compactMap(IntegrationsPresentation.capabilityLabel)
            if !capabilities.isEmpty {
                LabeledContent(String(localized: "Capabilities [Integrations]")) {
                    Text(capabilities.joined(separator: " · "))
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(.trailing)
                }
            }

            if let alert = item.subscriptionAlert {
                let info = IntegrationsPresentation.subscriptionAlertText(alert)
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.error)
                        .foregroundStyle(info.tone.color)
                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                        Text(info.badge).font(Theme.Font.labelStrong).foregroundStyle(info.tone.textColor)
                        Text(info.detail).font(Theme.Font.label).foregroundStyle(.secondary)
                    }
                }
                .accessibilityIdentifier("integration-detail-subscription-alert")
            }

            if let issue = item.relationshipIssue, let text = IntegrationsPresentation.relationshipIssueText(issue) {
                HStack(alignment: .top, spacing: Theme.Space.s) {
                    ThemedIcon(Theme.Icon.info)
                        .foregroundStyle(Theme.caution)
                    Text(text).font(Theme.Font.label).foregroundStyle(.secondary)
                }
                .accessibilityIdentifier("integration-detail-relationship-issue")
            }
        }
    }
}

/// Renders one server-described capability section with its availability, edit affordance and owning domain link.
private struct IntegrationSectionCard: View {
    let heading: String
    let section: IntegrationSection
    let managerRoute: String?
    let onOpenEditor: (IntegrationRef) -> Void
    let onRetry: () -> Void

    var body: some View {
        let status = IntegrationsPresentation.status(for: section.availability, ref: section.ref)
        let readable = IntegrationsPresentation.isSectionReadable(section)
        let editable = IntegrationsPresentation.isSectionEditable(section)
        Section {
            LabeledContent {
                HStack(spacing: Theme.Space.xs) {
                    Circle()
                        .fill(status.tone.color)
                        .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                    Text(status.text)
                        .font(Theme.Font.label)
                        .foregroundStyle(status.tone.textColor)
                        .lineLimit(1)
                }
            } label: {
                Label {
                    Text(section.ref.id.rawValue).lineLimit(1)
                } icon: {
                    ThemedIcon(IntegrationsPresentation.sectionSymbol(section.kind))
                }
            }

            if section.availability.reason == .readFailed {
                IntegrationsErrorCard(
                    title: String(localized: "Section Unavailable [Integrations]"),
                    message: String(localized: "Couldn't read this section right now. [Integrations]"),
                    retryID: "integration-section-retry-\(section.kind.rawValue)",
                    onRetry: onRetry
                )
            } else if section.availability.state == .moduleOff {
                Text("This module is turned off on the hub. [Integrations]")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
            } else {
                if section.credentialsReadOnly == true {
                    HStack(alignment: .top, spacing: Theme.Space.s) {
                        ThemedIcon(Theme.Icon.permissions)
                            .foregroundStyle(.secondary)
                        Text("Active credentials are file-managed on the hub. Service controls below follow this section's edit permissions. [Integrations]")
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                    .accessibilityIdentifier("integration-section-credentials-readonly")
                }

                if let groups = section.configurationGroups, !groups.isEmpty {
                    let labels = groups.compactMap(IntegrationsPresentation.configurationGroupTitle)
                    if !labels.isEmpty {
                        LabeledContent(String(localized: "Configuration Groups [Integrations]")) {
                            Text(labels.joined(separator: " · "))
                                .font(Theme.Font.label)
                                .foregroundStyle(.secondary)
                                .multilineTextAlignment(.trailing)
                        }
                    }
                }

                // Channel routing editor affordance
                if section.kind == .conversationAndPush, section.ref.kind == .channel, readable {
                    if editable {
                        Button { onOpenEditor(section.ref) } label: {
                            Label {
                                Text("Edit Channel Routing [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.edit)
                            }
                        }
                        .themedButton()
                        .accessibilityIdentifier("integration-edit-channel-\(section.ref.id.rawValue)")
                    } else {
                        Button { onOpenEditor(section.ref) } label: {
                            Label {
                                Text("View Channel Routing [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.info)
                            }
                        }
                        .accessibilityIdentifier("integration-view-channel-\(section.ref.id.rawValue)")
                    }
                }

                // Full extension configuration editor affordance
                if section.kind == .extensionConfiguration, section.ref.kind == .extension, readable {
                    if editable {
                        Button { onOpenEditor(section.ref) } label: {
                            Label {
                                Text("Edit Configuration [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.options)
                            }
                        }
                        .themedButton()
                        .accessibilityIdentifier("integration-edit-config-\(section.ref.id.rawValue)")
                    } else {
                        Button { onOpenEditor(section.ref) } label: {
                            Label {
                                Text("View Configuration [Integrations]").lineLimit(1)
                            } icon: {
                                ThemedIcon(Theme.Icon.info)
                            }
                        }
                        .accessibilityIdentifier("integration-view-config-\(section.ref.id.rawValue)")
                    }
                }

                // Owning domain contract page link for connection/sign-in, external sources, info access & lifecycle
                if let page = IntegrationsPresentation.owningPage(for: section.ref, sectionKind: section.kind, manager: managerRoute) {
                    NavigationLink(value: page) {
                        Label {
                            Text(owningLinkTitle(for: section.kind)).lineLimit(1)
                        } icon: {
                            ThemedIcon(Theme.Icon.openExternal)
                        }
                    }
                    .accessibilityIdentifier("integration-section-open-\(section.kind.rawValue)")
                }
            }
        } header: {
            SettingsHeading(heading)
        } footer: {
            if section.edit == .readOnly || section.availability.state == .readOnly {
                Text("This section is read-only on this assistant. [Integrations]")
            }
        }
        .accessibilityIdentifier("integration-section-\(section.kind.rawValue)")
    }

    private func owningLinkTitle(for kind: IntegrationSectionKind) -> String {
        switch kind {
        case .connection: String(localized: "Manage Connection & Sign-In [Integrations]")
        case .conversationAndPush: String(localized: "Open Full Channel Page [Integrations]")
        case .inboxAndSync: String(localized: "Open Inbox & Sync Settings [Integrations]")
        case .externalSources: String(localized: "Open Subscriptions & Sources [Integrations]")
        case .extensionConfiguration: String(localized: "Open Full Extension Page [Integrations]")
        case .informationAccess: String(localized: "Manage Information Access [Integrations]")
        case .lifecycle: String(localized: "Manage Updates & Lifecycle [Integrations]")
        case .unknown: String(localized: "Open Settings [Integrations]")
        }
    }
}
#endif
