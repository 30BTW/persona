#if os(iOS)
import BeautifulUI
import SwiftUI

/// Native iOS/iPadOS Settings v2 home (#24134), rendered inside `SettingsView`'s `SplitNavigation` when
/// `assistant.settings_v2` is enabled in Labs. Groups existing native destinations into 4 flat sections
/// (`Preferences`, `Intelligence`, `Capabilities`, `System`) without duplicating setting forms.
struct SettingsV2Home: View {
    @Environment(AppModel.self) private var model
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Binding var search: String
    @Binding var showPair: Bool

    @StoredValue(LanguageStore.choiceKey) private var language: AppLanguage = .system
    @StoredValue(TranslationPrefs.enabledKey) private var translationEnabled = false

    @State private var modifiedOnly = false
    @State private var searchResults = SettingsV2Registry.SearchResults(categories: [], entries: [])

    private var trimmedSearch: String {
        search.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private var devicePreferences: SettingsV2Registry.DevicePreferences {
        SettingsV2Registry.DevicePreferences(
            language: language,
            style: model.style,
            color: model.themeColor,
            colorScheme: model.colorScheme,
            textSize: model.textSize,
            translationEnabled: translationEnabled
        )
    }

    var body: some View {
        #if DEBUG || PERF_SIGNPOST
        let _ = PerfTrace.body("SettingsV2Home")
        #endif
        let modified = SettingsV2Registry.modifiedCategories(state: model.assistantConfig, device: devicePreferences)
        let sections = SettingsV2Registry.sections(for: model, modifiedOnly: modifiedOnly, modified: modified)
        let currentAssistant = model.managerRoster?.isMulti == true ? model.currentAssistant : nil
        let firstAssistantGroup = sections.first(where: { $0.group.assistantScoped })?.group
        let lastAssistantGroup = sections.last(where: { $0.group.assistantScoped })?.group

        List {
            if trimmedSearch.isEmpty {
                // The web sign-in QR scanner one tap from the Settings root (#26595); shared with the legacy home.
                ScanWebSignInSection()

                if modifiedOnly {
                    modifiedFilterSection(isEmpty: sections.isEmpty)
                }

                if model.isDemo {
                    demoSection
                }

                ForEach(sections) { section in
                    if section.group == firstAssistantGroup, let manager = currentAssistant {
                        assistantScopeSection(manager: manager)
                    }
                    Section {
                        Group {
                            ForEach(section.categories) { category in
                                categoryRow(category, modified: modified.contains(category))
                            }
                        }
                        .bareListRow()
                    } header: {
                        SettingsV2GroupHeader(
                            group: section.group,
                            assistantName: section.group.assistantScoped ? currentAssistant?.name : nil
                        )
                    } footer: {
                        if section.group == lastAssistantGroup {
                            if let manager = currentAssistant {
                                Text("Applies to \(manager.name). Switch assistants above to configure another. [Settings V2]")
                            } else {
                                Text("Applies to this assistant. [Settings V2]")
                            }
                        }
                    }
                }
            } else {
                searchResultsSections(modified: modified)
            }
        }
        .accessibilityIdentifier("settings-v2-list")
        .themedPage()
        .modifier(SettingsSearchable(text: $search, prompt: String(localized: "Search Settings")))
        .onChange(of: search, initial: true) {
            searchResults = SettingsV2Registry.search(search, for: model)
        }
        .onChange(of: model.hubFeatures) {
            if !trimmedSearch.isEmpty {
                searchResults = SettingsV2Registry.search(search, for: model)
            }
        }
        .pageToolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button {
                    withAnimation(reduceMotion ? nil : Theme.Motion.state) {
                        modifiedOnly.toggle()
                    }
                    Haptics.tap()
                } label: {
                    ThemedIcon(modifiedOnly ? Theme.Icon.filterActive : Theme.Icon.filter)
                        .foregroundStyle(modifiedOnly ? AnyShapeStyle(Theme.accent) : AnyShapeStyle(Color.primary))
                }
                .accessibilityLabel(String(localized: "Modified only [Settings V2]"))
                .accessibilityAddTraits(modifiedOnly ? .isSelected : [])
                .accessibilityIdentifier("settings-v2-modified-filter")
            }
        }
    }

    @ViewBuilder private func modifiedFilterSection(isEmpty: Bool) -> some View {
        Section {
            if isEmpty {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    Label {
                        Text("No modified settings [Settings V2]")
                            .font(Theme.Font.body)
                    } icon: {
                        ThemedIcon(Theme.Icon.filter)
                            .foregroundStyle(.secondary)
                    }
                    Button {
                        withAnimation(reduceMotion ? nil : Theme.Motion.state) {
                            modifiedOnly = false
                        }
                        Haptics.tap()
                    } label: {
                        Text("Show All [Settings V2]")
                            .lineLimit(1)
                    }
                    .themedButton()
                    .accessibilityIdentifier("settings-v2-modified-show-all")
                }
                .padding(.vertical, Theme.Space.xs)
            } else {
                HStack(spacing: Theme.Space.s) {
                    Chip(
                        text: String(localized: "Modified only [Settings V2]"),
                        symbol: Theme.Icon.filterActive,
                        look: .tint(Theme.accent),
                        compact: true
                    )
                    Spacer(minLength: Theme.Space.s)
                    Button {
                        withAnimation(reduceMotion ? nil : Theme.Motion.state) {
                            modifiedOnly = false
                        }
                        Haptics.tap()
                    } label: {
                        Text("Show All [Settings V2]")
                            .font(Theme.Font.captionStrong)
                            .lineLimit(1)
                    }
                    .accessibilityIdentifier("settings-v2-modified-show-all")
                }
            }
        }
    }

    private var demoSection: some View {
        Section {
            Group {
                Button { showPair = true } label: {
                    SettingsRow(title: String(localized: "Connect My Hub"), symbol: Theme.Icon.scanCode, tint: Theme.accent)
                }
                .modifier(SettingsButtonLook())
                Button(role: .destructive) { model.unpair() } label: {
                    SettingsRow(title: String(localized: "Exit Demo Mode"), symbol: Theme.Icon.end, tint: Theme.danger)
                }
                .modifier(SettingsButtonLook())
                .accessibilityIdentifier("settings.leaveDemo")
            }
            .bareListRow()
        }
    }

    private func assistantScopeSection(manager: HubManager) -> some View {
        Section {
            AssistantSwitcherHeader(
                manager: manager,
                nameFont: Theme.Font.labelStrong,
                showsSwitchLabel: true,
                identityStyle: .settings(
                    title: String(localized: "\(manager.name)'s Settings"),
                    defaultID: model.managerRoster?.defaultID ?? manager.id
                ),
                openSettings: {}
            )
            .accessibilityIdentifier("settings-v2-assistant-scope")
        }
    }

    @ViewBuilder private func categoryRow(_ category: SettingsV2Registry.Category, modified: Bool) -> some View {
        let target = SettingsV2Registry.destination(for: category, model: model)
        SettingsListLink(value: target) {
            if category == .hub {
                SettingsV2HubRow(category: category, modified: modified)
            } else {
                SettingsV2CategoryRowLabel(
                    title: category.title,
                    symbol: category.symbol,
                    tint: Theme.accent,
                    modified: modified
                ) {
                    EmptyView()
                }
                .accessibilityValue(modified ? String(localized: "Modified [Settings V2]") : "")
            }
        }
        .settingsListRow(target)
        .accessibilityIdentifier("settings-v2-category-" + category.id)
    }

    @ViewBuilder private func searchResultsSections(modified: Set<SettingsV2Registry.Category>) -> some View {
        if !searchResults.categories.isEmpty {
            Section {
                Group {
                    ForEach(searchResults.categories) { category in
                        let target = SettingsV2Registry.destination(for: category, model: model)
                        SettingsListLink(value: target) {
                            if category == .hub {
                                SettingsV2HubRow(category: category, modified: modified.contains(category))
                            } else {
                                SettingsV2CategoryRowLabel(
                                    title: category.title,
                                    symbol: category.symbol,
                                    tint: Theme.accent,
                                    modified: modified.contains(category)
                                ) {
                                    Text(category.group.title)
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.secondary)
                                        .lineLimit(1)
                                }
                            }
                        }
                        .settingsListRow(target)
                        .accessibilityIdentifier("settings-v2-search-category-" + category.id)
                    }
                }
                .bareListRow()
            } header: {
                SettingsHeading(String(localized: "Categories [Settings V2]"))
            }
        }

        if !searchResults.entries.isEmpty {
            Section {
                Group {
                    ForEach(searchResults.entries) { result in
                        SettingsListLink(value: result.entry.page) {
                            SettingsRow(
                                title: result.entry.title,
                                symbol: result.entry.symbol,
                                tint: Theme.accent,
                                value: result.category.title,
                                look: .oneLine
                            )
                        }
                        .settingsListRow(result.entry.page)
                        .accessibilityIdentifier("settings-v2-search-" + result.id)
                    }
                }
                .bareListRow()
            } header: {
                SettingsHeading(String(localized: "Settings"))
            }
        }

        if searchResults.categories.isEmpty && searchResults.entries.isEmpty {
            Section {
                Text("No settings found")
                    .foregroundStyle(.secondary)
            } header: {
                SettingsHeading(String(localized: "Search Results"))
            }
        }
    }
}

/// Focused native destination for a multi-entry Settings v2 category, reusing existing `SettingsEntryRow` widgets.
struct SettingsV2CategoryView: View {
    @Environment(AppModel.self) private var model
    let category: SettingsV2Registry.Category
    @State private var plugins: [HubExtension]? = nil

    nonisolated private struct SlotsKey: Hashable, Sendable {
        var source: ExtensionSlots.Source
        var revision: Int
    }

    var body: some View {
        let entries = SettingsV2Registry.entries(in: category, for: model)
        let source = ExtensionSlots.source(model)
        let extensions = ExtensionText.listSummary(plugins)
        let currentAssistant = category.assistantScoped && model.managerRoster?.isMulti == true ? model.currentAssistant : nil

        List {
            if let manager = currentAssistant {
                Section {
                    AssistantSwitcherHeader(
                        manager: manager,
                        nameFont: Theme.Font.labelStrong,
                        showsSwitchLabel: true,
                        identityStyle: .settings(
                            title: String(localized: "\(manager.name)'s Settings"),
                            defaultID: model.managerRoster?.defaultID ?? manager.id
                        ),
                        openSettings: {}
                    )
                    .accessibilityIdentifier("settings-v2-category-assistant-scope")
                }
            }

            if category.assistantScoped, let offline = model.assistantManagerOffline {
                Section {
                    ManagerOfflineNote(manager: offline)
                }
            }

            Section {
                Group {
                    if category == .assistant, !model.isDemo {
                        ChecklistSettingsRow(inSection: false)
                    }
                    ForEach(entries) { entry in
                        SettingsEntryRow(entry: entry, extensions: extensions)
                    }
                }
                .bareListRow()
            }
        }
        .accessibilityIdentifier("settings-v2-category-list-" + category.id)
        .themedPage()
        .detailTitle(category.title)
        .task(id: category == .assistant && model.hubFeatures.contains(AssistantReadiness.feature)) {
            if category == .assistant, !model.isDemo {
                await model.refreshReadiness(force: false)
            }
        }
        .task(id: SlotsKey(source: source, revision: model.managersRevision)) {
            guard category == .integrations, !Task.isCancelled, source == ExtensionSlots.source(model), let api = model.api else { return }
            let context = api.currentAssistantSettings()
            let loaded = try? await context.plugins()
            if source == ExtensionSlots.source(model), !Task.isCancelled {
                plugins = loaded.map {
                    ManagerRoster.settingsItems($0, roster: model.managerRoster, manager: context.managerID, stamped: { $0.manager })
                }
            }
        }
    }
}

/// Group header showing the group title and, for assistant-scoped groups in multi-assistant mode, the active assistant name.
private struct SettingsV2GroupHeader: View {
    let group: SettingsV2Registry.Group
    let assistantName: String?

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            SettingsHeading(group.title)
            if let assistantName, !assistantName.isEmpty {
                Spacer(minLength: Theme.Space.s)
                Text(assistantName)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
        }
        .accessibilityIdentifier("settings-v2-group-" + group.id)
    }
}

/// Hub category row reading hub update & connection status narrowly (P5) so hub state updates redraw only this row.
private struct SettingsV2HubRow: View {
    @Environment(AppModel.self) private var model
    let category: SettingsV2Registry.Category
    let modified: Bool

    var body: some View {
        let badge = SettingsV2Registry.HubBadge.status(for: model)
        SettingsV2CategoryRowLabel(
            title: category.title,
            symbol: category.symbol,
            tint: Theme.accent,
            modified: modified
        ) {
            badgeView(badge)
        }
        .accessibilityValue(accessibilityValue(for: badge))
    }

    @ViewBuilder private func badgeView(_ badge: SettingsV2Registry.HubBadge) -> some View {
        switch badge {
        case .update(let text):
            Chip(text: text, look: .tint(Theme.accent), compact: true)
                .accessibilityIdentifier("settings-v2-hub-badge")
        case .disconnected(let text):
            Chip(text: text, look: .tint(Theme.softTint(Theme.caution), text: Theme.cautionText), compact: true)
                .accessibilityIdentifier("settings-v2-hub-badge")
        case .connected(let text):
            HStack(spacing: Theme.Space.xs) {
                Circle()
                    .fill(Theme.positive)
                    .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                    .accessibilityHidden(true)
                Text(text)
                    .font(Theme.Font.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
            .accessibilityIdentifier("settings-v2-hub-badge")
        }
    }

    private func accessibilityValue(for badge: SettingsV2Registry.HubBadge) -> String {
        if modified {
            return badge.text + ", " + String(localized: "Modified [Settings V2]")
        }
        return badge.text
    }
}

/// Native Settings v2 category row label adapting cleanly between standard styles and BeautifulUI via `StyleSpec.current`.
private struct SettingsV2CategoryRowLabel<Trailing: View>: View {
    let title: String
    let symbol: String
    let tint: Color
    var modified: Bool = false
    @ViewBuilder var trailing: Trailing

    var body: some View {
        if StyleSpec.current.components == .beautiful {
            BUIListRow(title) {
                IconTile(symbol, tint: tint)
            } trailing: {
                trailingContent
            }
        } else {
            HStack(spacing: Theme.Space.s) {
                Label {
                    Text(title)
                } icon: {
                    ThemedIcon(symbol)
                }
                Spacer(minLength: Theme.Space.s)
                trailingContent
            }
        }
    }

    private var trailingContent: some View {
        HStack(spacing: Theme.Space.sm) {
            trailing
            if modified {
                Circle()
                    .fill(Theme.accent)
                    .scaledFrame(width: Theme.Size.dotXS, height: Theme.Size.dotXS)
                    .accessibilityHidden(true)
            }
        }
    }
}
#endif
