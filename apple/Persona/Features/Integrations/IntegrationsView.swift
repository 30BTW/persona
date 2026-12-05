#if os(iOS) && canImport(PersonaIntegrations)
import PersonaIntegrations
import PersonaWire
import SwiftUI

/// Unified GA Settings › Integrations page (#18024, #23381).
///
/// Consumes `PersonaIntegrations.IntegrationsStore` through the Settings-owned `IntegrationsHost` adapter:
/// - Renders the server-authoritative catalog and capability filter counts when `integrations_projection_v1` is advertised.
/// - Seamlessly falls back to independent legacy domain collections and existing Settings domain pages on older assistants.
struct IntegrationsView: View {
    @Environment(AppModel.self) private var model
    @State private var host = IntegrationsHost()
    @State private var selectedFilter: IntegrationCatalogFilter = .all
    @State private var selectedDetail: SelectedDetail?

    private struct SelectedDetail: Hashable {
        var ref: IntegrationRef
        var title: String
    }

    private struct SyncKey: Equatable {
        var scope: IntegrationsHubScope?
        var manager: IntegrationManagerID
        var managersRevision: Int
    }

    private var syncKey: SyncKey {
        SyncKey(
            scope: IntegrationsHubScope.current(from: model),
            manager: IntegrationsHost.selectedManagerID(in: model),
            managersRevision: model.managersRevision
        )
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("IntegrationsView")
        #endif
        Group {
            if let store = host.store {
                IntegrationsCatalogContent(
                    store: store,
                    selectedFilter: $selectedFilter,
                    onSelectItem: { item in
                        selectedDetail = SelectedDetail(ref: item.ref, title: item.name)
                    }
                )
            } else if model.hub == nil {
                EmptyStateView(
                    symbol: Theme.Icon.integrations,
                    title: String(localized: "No Hub Connected [Integrations]"),
                    message: String(localized: "Connect a hub to view and manage integrations for this assistant. [Integrations]")
                )
            } else {
                ProgressView()
            }
        }
        .themedPage()
        .detailTitle(String(localized: "Integrations [Settings Entry]"))
        .navigationBarTitleDisplayMode(.inline)
        .task(id: syncKey) {
            await host.sync(model: model)
        }
        .navigationDestination(item: $selectedDetail) { target in
            if let store = host.store {
                IntegrationDetailView(store: store, ref: target.ref, fallbackTitle: target.title)
            }
        }
        .onChange(of: selectedDetail) { old, new in
            if let old, new != old, let store = host.store {
                Task { await store.send(.closeDetail(old.ref)) }
            }
        }
        .sheet(isPresented: editorSheetPresented) {
            if let store = host.store, let editor = store.viewState.editor {
                IntegrationEditorSheet(store: store, editor: editor) {
                    if let manager = store.viewState.manager {
                        await store.send(.refreshCatalog(manager))
                    }
                    if let detailRef = store.viewState.detail?.ref {
                        await store.send(.openDetail(detailRef))
                    }
                }
            }
        }
    }

    private var editorSheetPresented: Binding<Bool> {
        Binding(
            get: { host.store?.viewState.editor != nil && selectedDetail == nil },
            set: { presented in
                if !presented, let store = host.store, let ref = store.viewState.editor?.ref {
                    Task { await store.send(.closeEditor(ref)) }
                }
            }
        )
    }
}

/// Observes `IntegrationsStore.viewState` narrowly for the catalog list.
private struct IntegrationsCatalogContent: View {
    let store: IntegrationsStore
    @Binding var selectedFilter: IntegrationCatalogFilter
    let onSelectItem: (IntegrationCatalogItem) -> Void
    @State private var filteredRows: [IntegrationCatalogItem] = []

    private var viewState: IntegrationsViewState { store.viewState }

    var body: some View {
        SettingsForm {
            switch viewState.catalog {
            case .idle, .loading:
                Section {
                    HStack(spacing: Theme.Space.m) {
                        ProgressView()
                        Text("Loading integrations… [Integrations]")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                    .padding(.vertical, Theme.Space.s)
                }
            case .failed(let failure):
                Section {
                    IntegrationsErrorCard(
                        title: String(localized: "Couldn't Load Integrations [Integrations]"),
                        message: IntegrationsPresentation.failureMessage(failure),
                        retryID: "integrations-catalog-retry"
                    ) {
                        if let manager = viewState.manager {
                            Task { await store.send(.refreshCatalog(manager)) }
                        }
                    }
                }
            case .loaded(.projection(let catalog)):
                IntegrationsProjectionSections(
                    catalog: catalog,
                    rows: filteredRows,
                    selectedFilter: $selectedFilter,
                    onRetry: {
                        if let manager = viewState.manager {
                            Task { await store.send(.refreshCatalog(manager)) }
                        }
                    },
                    onSelectItem: onSelectItem
                )
            case .loaded(.legacy(let legacy)):
                IntegrationsLegacySections(
                    legacy: legacy,
                    onRefresh: {
                        if let manager = viewState.manager {
                            Task { await store.send(.refreshCatalog(manager)) }
                        }
                    },
                    onOpenEditor: { ref in
                        Task { await store.send(.showEditor(ref)) }
                    }
                )
            }
        }
        .accessibilityIdentifier("integrations-list")
        .refreshable {
            if let manager = viewState.manager {
                await store.send(.refreshCatalog(manager))
            }
        }
        .onAppear(perform: updateFilteredRows)
        .onChange(of: viewState.catalog) { updateFilteredRows() }
        .onChange(of: selectedFilter) { updateFilteredRows() }
    }

    private func updateFilteredRows() {
        if case .loaded(.projection(let catalog)) = viewState.catalog {
            filteredRows = IntegrationsPresentation.filteredItems(from: catalog, filter: selectedFilter)
        } else {
            filteredRows = []
        }
    }
}

/// Projected catalog list: server-counted capability filter chips, partial-source warnings, and unified rows.
private struct IntegrationsProjectionSections: View {
    @Environment(AppModel.self) private var model
    let catalog: IntegrationCatalog
    let rows: [IntegrationCatalogItem]
    @Binding var selectedFilter: IntegrationCatalogFilter
    let onRetry: () -> Void
    let onSelectItem: (IntegrationCatalogItem) -> Void

    var body: some View {
        Section {
            IntegrationsFilterBar(counts: catalog.counts, selected: $selectedFilter)
                .listRowInsets(EdgeInsets(top: Theme.Space.s, leading: Theme.Space.l, bottom: Theme.Space.s, trailing: Theme.Space.l))
        }
        let failedSources = IntegrationsPresentation.sourceErrors(in: catalog.availability)
        if !failedSources.isEmpty {
            Section {
                IntegrationsPartialFailureBanner(
                    sources: failedSources,
                    onRetry: onRetry
                )
            }
        }
        Section {
            if rows.isEmpty {
                EmptyStateView(
                    symbol: Theme.Icon.integrations,
                    title: String(localized: "No Matching Integrations [Integrations]"),
                    message: String(localized: "No integrations match this category on the current assistant. [Integrations]")
                )
                .listRowBackground(Color.clear)
            } else {
                ForEach(rows, id: \.ref) { item in
                    Button { onSelectItem(item) } label: {
                        IntegrationCatalogRow(item: item)
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("integration-row-\(item.ref.kind.rawValue)-\(item.ref.id.rawValue)")
                }
            }
        } header: {
            SettingsHeading(selectedFilter.title)
        }
        IntegrationsShortcutsSection(model: model)
    }
}

/// Capability filter strip driven by authoritative server counts (`IntegrationCounts`).
private struct IntegrationsFilterBar: View {
    let counts: IntegrationCounts
    @Binding var selected: IntegrationCatalogFilter

    var body: some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: Theme.Space.s) {
                ForEach(IntegrationCatalogFilter.allCases) { filter in
                    let isSelected = selected == filter
                    let count = filter.count(in: counts)
                    Button { selected = filter } label: {
                        HStack(spacing: Theme.Space.xs) {
                            Text(filter.title).font(Theme.Font.labelStrong).lineLimit(1)
                            Text(verbatim: "\(count)")
                                .font(Theme.Font.label.monospacedDigit())
                                .foregroundStyle(isSelected ? Theme.onSolid : .secondary)
                                .lineLimit(1)
                        }
                        .padding(.horizontal, Theme.Space.m)
                        .padding(.vertical, Theme.Space.sm)
                        .foregroundStyle(isSelected ? Theme.onSolid : Color.primary)
                        .background(
                            Capsule().fill(isSelected ? Theme.accent : Theme.Fill.chip)
                        )
                    }
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("integrations-filter-\(filter.id)")
                    .accessibilityAddTraits(isSelected ? .isSelected : [])
                    .accessibilityValue("\(count)")
                }
            }
        }
    }
}

/// One projected integration row; `Equatable` so unrelated updates skip redraws (P6).
private struct IntegrationCatalogRow: View, Equatable {
    let item: IntegrationCatalogItem

    var body: some View {
        let status = IntegrationsPresentation.status(for: item.availability, ref: item.ref)
        let subtitle = IntegrationsPresentation.subtitle(for: item)
        HStack(spacing: Theme.Space.m) {
            IntegrationMark(item: item)
            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                HStack(spacing: Theme.Space.xs) {
                    Text(item.name).font(Theme.Font.body).foregroundStyle(.primary).lineLimit(1)
                    if let origin = IntegrationsPresentation.originLabel(item.origin) {
                        Chip(text: origin, look: .neutral)
                    }
                }
                if !subtitle.isEmpty {
                    Text(subtitle)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                }
                if let alert = item.subscriptionAlert {
                    let info = IntegrationsPresentation.subscriptionAlertText(alert)
                    HStack(spacing: Theme.Space.xs) {
                        ThemedIcon(Theme.Icon.error)
                            .font(Theme.Font.label)
                            .foregroundStyle(info.tone.textColor)
                        Text(info.detail)
                            .font(Theme.Font.label)
                            .foregroundStyle(info.tone.textColor)
                            .lineLimit(1)
                    }
                }
            }
            Spacer(minLength: Theme.Space.s)
            VStack(alignment: .trailing, spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.xs) {
                    Circle()
                        .fill(status.tone.color)
                        .scaledFrame(width: Theme.Size.dotS, height: Theme.Size.dotS)
                    Text(status.text)
                        .font(Theme.Font.label)
                        .foregroundStyle(status.tone.textColor)
                        .lineLimit(1)
                }
                if let alert = item.subscriptionAlert {
                    let info = IntegrationsPresentation.subscriptionAlertText(alert)
                    Chip(text: info.badge, look: .tint(info.tone.color, text: info.tone.textColor))
                }
            }
            ThemedIcon(Theme.Icon.disclosure)
                .font(Theme.Font.label)
                .foregroundStyle(.tertiary)
        }
        .padding(.vertical, Theme.Space.xs)
        .contentShape(.rect)
    }
}

/// Brand mark or semantic icon tile for a projected integration.
struct IntegrationMark: View, Equatable {
    let item: IntegrationCatalogItem

    var body: some View {
        if let brand = IntegrationsPresentation.brand(for: item.ref) {
            BrandMark(brand, side: Theme.Size.wellM)
        } else {
            IconTile(IntegrationsPresentation.symbol(for: item), tint: Theme.accent)
        }
    }
}

/// Seamless fallback when the selected assistant does not advertise `integrations_projection_v1`.
/// Preserves per-domain independent failures and opens existing domain pages or revision-checked editors.
private struct IntegrationsLegacySections: View {
    @Environment(AppModel.self) private var model
    let legacy: LegacyIntegrationsCatalog
    let onRefresh: () -> Void
    let onOpenEditor: (IntegrationRef) -> Void

    private static let domainOrder: [LegacyIntegrationDomain] = [.channels, .connectors, .subscriptions, .extensions]

    var body: some View {
        Section {
            HStack(alignment: .top, spacing: Theme.Space.m) {
                ThemedIcon(Theme.Icon.info)
                    .foregroundStyle(Theme.accent)
                Text("This assistant uses the classic integration domains. Open any category below to manage it. [Integrations Legacy]")
                    .font(Theme.Font.label)
                    .foregroundStyle(.secondary)
            }
            .padding(.vertical, Theme.Space.xs)
        }
        .accessibilityIdentifier("integrations-legacy-banner")

        ForEach(Self.domainOrder, id: \.self) { domain in
            let load = legacy.collections[domain] ?? .idle
            Section {
                NavigationLink(value: IntegrationsPresentation.legacyDomainPage(domain)) {
                    SettingsRow(
                        title: IntegrationsPresentation.legacyDomainTitle(domain),
                        symbol: IntegrationsPresentation.legacyDomainSymbol(domain),
                        tint: Theme.accent,
                        value: legacyCountLabel(load),
                        look: .oneLine
                    )
                }
                .accessibilityIdentifier("integrations-legacy-open-\(domain)")

                switch load {
                case .loaded(let rows):
                    ForEach(rows, id: \.id) { row in
                        let name = IntegrationsPresentation.legacyRowName(row)
                        let managerParam = model.settingsRoute(legacy.manager.rawValue)
                        HStack(spacing: Theme.Space.m) {
                            NavigationLink(value: IntegrationsPresentation.legacyRowDestination(domain, row: row, manager: managerParam)) {
                                Text(name).font(Theme.Font.body).lineLimit(1)
                            }
                            if domain == .channels || domain == .extensions {
                                let kind: IntegrationKind = domain == .channels ? .channel : .extension
                                let ref = IntegrationRef(manager: legacy.manager, kind: kind, id: row.id)
                                Button { onOpenEditor(ref) } label: {
                                    Text("Edit [Integrations]").font(Theme.Font.labelStrong).lineLimit(1)
                                }
                                .buttonStyle(.borderless)
                                .foregroundStyle(Theme.accent)
                                .accessibilityIdentifier("integrations-legacy-edit-\(kind.rawValue)-\(row.id.rawValue)")
                            }
                        }
                    }
                case .failed(let failure):
                    let domainTitle = IntegrationsPresentation.legacyDomainTitle(domain)
                    IntegrationsErrorCard(
                        title: String(localized: "Couldn't load \(domainTitle) [Integrations Legacy]"),
                        message: IntegrationsPresentation.failureMessage(failure),
                        retryID: "integrations-legacy-retry-\(domain)",
                        onRetry: onRefresh
                    )
                case .idle, .loading:
                    ProgressView()
                }
            } header: {
                SettingsHeading(IntegrationsPresentation.legacyDomainTitle(domain))
            }
        }
    }

    private func legacyCountLabel(_ load: IntegrationLoad<[LegacyIntegrationRow]>) -> String {
        switch load {
        case .loaded(let rows): "\(rows.count)"
        case .failed: String(localized: "Error [Integrations]")
        case .idle, .loading: ""
        }
    }
}

/// Secondary shortcuts for Extension Market and Inbox Data Flow when supported by the hub.
private struct IntegrationsShortcutsSection: View {
    let model: AppModel

    var body: some View {
        let hasMarket = model.hubFeatures.hasExtensionFeature("manager")
        let hasSources = model.hubFeatures.contains(SubscriptionsUI.sourcesFeature)
        if hasMarket || hasSources {
            Section {
                if hasMarket {
                    NavigationLink(value: SettingsPage.pluginMarket) {
                        SettingsRow(
                            title: String(localized: "Extension Market"),
                            symbol: Theme.Icon.pluginMarket,
                            tint: Theme.accent,
                            look: .oneLine
                        )
                    }
                    .accessibilityIdentifier("integrations-shortcut-market")
                }
                if hasSources {
                    NavigationLink(value: SettingsPage.sourcesGraph) {
                        SettingsRow(
                            title: String(localized: "Source Relationships"),
                            symbol: Theme.Icon.subscriptions,
                            tint: Theme.accent,
                            look: .oneLine
                        )
                    }
                    .accessibilityIdentifier("integrations-shortcut-flow")
                }
            } header: {
                SettingsHeading(String(localized: "Explore & Data Flow [Integrations]"))
            }
        }
    }
}

/// Reusable warning card when one or more integration sources failed while others loaded.
struct IntegrationsPartialFailureBanner: View {
    let sources: [String]
    let onRetry: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.error)
                    .foregroundStyle(Theme.caution)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(sources.joined(separator: " · "))
                        .font(Theme.Font.labelStrong)
                        .foregroundStyle(Theme.cautionText)
                    Text("Some sections couldn't be read. Loaded items remain available below. [Integrations]")
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                }
            }
            Button(action: onRetry) {
                Label { Text("Retry").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.retry) }
            }
            .themedButton()
            .accessibilityIdentifier("integrations-partial-retry")
        }
        .padding(.vertical, Theme.Space.xs)
    }
}

/// Reusable failure card with retry action.
struct IntegrationsErrorCard: View {
    let title: String
    let message: String
    let retryID: String
    let onRetry: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            HStack(alignment: .top, spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.error)
                    .foregroundStyle(Theme.danger)
                VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                    Text(title).font(Theme.Font.bodyStrong)
                    Text(message)
                        .font(Theme.Font.label)
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                }
            }
            Button(action: onRetry) {
                Label { Text("Retry").lineLimit(1) } icon: { ThemedIcon(Theme.Icon.retry) }
            }
            .themedButton()
            .accessibilityIdentifier(retryID)
        }
        .padding(.vertical, Theme.Space.xs)
    }
}
#endif
