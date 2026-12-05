import SwiftUI

/// Agent tools and automation retain their existing routes for saved links and launch arguments.
struct SettingsAgentView: View {
    var body: some View {
        SettingsForm {
            DefaultPermissionsSettingsSection()
            Section {
                NavigationLink { HiddenAgentDirsView() } label: {
                    SettingsRow(title: String(localized: "agentDirs.title", defaultValue: "Agent Folders"), symbol: Theme.Icon.options, tint: Theme.ai)
                }
                .lineLimit(1)
                NavigationLink(value: SettingsPage.claude) {
                    SettingsRow(title: String(localized: "Claude Code Settings"), symbol: Theme.Icon.options, tint: Theme.Hue.orange)
                }
                .lineLimit(1)
                .accessibilityIdentifier("settings-agent-claude")
                NavigationLink(value: SettingsPage.codex) {
                    SettingsRow(title: String(localized: "Codex Settings"), symbol: Theme.Icon.options, tint: Theme.Hue.gray)
                }
                .lineLimit(1)
                .accessibilityIdentifier("settings-agent-codex")
                NavigationLink(value: SettingsPage.agy) {
                    SettingsRow(title: String(localized: "Antigravity Settings"), symbol: Theme.Icon.options, tint: Theme.Hue.blue)
                }
                .lineLimit(1)
                .accessibilityIdentifier("settings-agent-agy")
                NavigationLink(value: SettingsPage.triage) {
                    SettingsRow(title: String(localized: "Session Triage"), symbol: Theme.Icon.triage, tint: Theme.ai)
                }
                .lineLimit(1)
                .accessibilityIdentifier("settings-triage")
            } footer: {
                Text("Agent tools and automation for this assistant's computers.")
            }
            AgentTurnChangesSection()
            AgentHerdrTabNameSection()
            AgentQuietIntroducedUnreadSection()
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Agent"))
        .navigationBarTitleDisplayMode(.inline)
    }
}

/// Settings › Agent › "Use the tab name as the session name" (#13899): mirrors Web `AgentsDisplayRow` and
/// Android `AgentHerdrTabNameSetting`. Hidden on older hubs (when `use_herdr_tab_name` is absent) and in Demo Mode,
/// unless `unavailable` says the hub has no such switch: then it shows off and disabled, with `unavailableFooter`.
private struct AgentDisplaySwitchSection: View {
    @Environment(AppModel.self) private var model
    let title: String, symbol: String, accessibilityID: String, savingText: String, savingID: String, retryID: String, footer: String
    let refreshOnAppear: Bool
    let value: (AgentsDisplayStore) -> Bool?, saving: (AgentsDisplayStore) -> Bool, error: (AgentsDisplayStore) -> String?
    let set: (AgentsDisplayStore, Bool) async -> Void, retry: (AgentsDisplayStore) async -> Void
    var unavailable: (AgentsDisplayStore) -> Bool = { _ in false }
    var unavailableFooter: String? = nil
    var editable: (AgentsDisplayStore) -> Bool = { _ in true }
    private var store: AgentsDisplayStore? { model.isDemo ? nil : model.hub?.agentsDisplay }
    var body: some View {
        Group {
            if let store, let enabled = value(store) ?? (unavailable(store) ? false : nil) {
                let off = value(store) == nil
                Section {
                    SettingsSwitchRow(title: title, symbol: symbol, tint: Theme.accent, accessibilityID: accessibilityID, isOn: Binding(get: { enabled }, set: { next in Task { await set(store, next) } })).disabled(saving(store) || off || !editable(store))
                    if saving(store) { HStack(spacing: Theme.Space.s) { ProgressView(); Text(savingText).font(Theme.Font.caption).foregroundStyle(.secondary) }.accessibilityIdentifier(savingID) }
                    if let err = error(store) {
                        Label(err, systemImage: Theme.Icon.error).font(Theme.Font.caption).foregroundStyle(Theme.danger)
                        Button("Retry [Components b8784c]") { Task { await retry(store) } }.formButton().lineLimit(1).disabled(saving(store)).accessibilityIdentifier(retryID)
                    }
                } footer: { Text(off ? unavailableFooter ?? footer : footer) }
            }
        }.task(id: refreshOnAppear ? model.hub?.group : nil) { if refreshOnAppear { await store?.refresh() } }
    }
}

/// Settings › Agent › "Changed files after each reply" (#23287): mirrors Web `AgentsDisplayRow`. The hub's switch, every
/// device's, off by default; on a hub without it the card stays off and the switch shows off and unavailable, so it
/// never looks saved when nothing was.
struct AgentTurnChangesSection: View {
    var body: some View {
        AgentDisplaySwitchSection(title: String(localized: "Changed files after each reply"), symbol: Theme.Icon.reviewChanges, accessibilityID: "settings-turn-changes-card", savingText: String(localized: "Saving Changed files setting…"), savingID: "settings-turn-changes-card-saving", retryID: "settings-turn-changes-card-retry", footer: String(localized: "After each finished Agent reply, a card lists the files it changed, with Review. Syncs across your devices."), refreshOnAppear: false, value: \.turnChangesShown, saving: \.savingTurnChanges, error: \.turnChangesError, set: { await $0.setTurnChangesShown($1) }, retry: { await $0.retryTurnChanges() }, unavailable: \.turnChangesUnsupported, unavailableFooter: String(localized: "Update the hub to turn this on. Until then, the card stays off."), editable: \.turnChangesCanWrite)
    }
}

struct AgentHerdrTabNameSection: View {
    var body: some View {
        AgentDisplaySwitchSection(title: String(localized: "Use the tab name as the session name"), symbol: Theme.Icon.terminal, accessibilityID: "settings-use-herdr-tab-name", savingText: String(localized: "Saving session naming preference…"), savingID: "settings-herdr-tab-name-saving", retryID: "settings-herdr-tab-name-retry", footer: String(localized: "Shows the name of the tab the agent runs in. Syncs across your devices."), refreshOnAppear: true, value: \.useHerdrTabName, saving: \.saving, error: \.error, set: { await $0.setUseHerdrTabName($1) }, retry: { await $0.retry() })
    }
}

struct AgentQuietIntroducedUnreadSection: View {
    var body: some View {
        AgentDisplaySwitchSection(title: String(localized: "Quiet Agent-introduced sessions"), symbol: Theme.Icon.mute, accessibilityID: "settings-hide-agent-introduced-unread", savingText: String(localized: "Saving Unread noise setting…"), savingID: "settings-hide-agent-introduced-unread-saving", retryID: "settings-hide-agent-introduced-unread-retry", footer: String(localized: "Skip finished notifications and hide sessions introduced by Agents (Codex, Antigravity, Claude, or Persona) from Unread by default. Approvals and questions always stay visible. Syncs across your devices."), refreshOnAppear: false, value: \.hideAgentIntroducedUnread, saving: \.savingHideAgentIntroducedUnread, error: \.hideAgentIntroducedUnreadError, set: { await $0.setHideAgentIntroducedUnread($1) }, retry: { await $0.retryHideAgentIntroducedUnread() })
    }
}

/// A settings page keeps the assistant and hub it opened for, even while a request is suspended.
/// This is only request routing and list ownership; the existing models still own all data and saves.
nonisolated struct AssistantSettingsRequestScope: Equatable, Sendable {
    var group: String
    var manager: String?
    var roster: ManagerRoster?

    @MainActor init(_ app: AppModel) {
        group = app.hub?.group ?? ""
        manager = app.assistantManagerID
        roster = app.managerRoster
    }

    init(group: String, manager: String?, roster: ManagerRoster? = nil) {
        self.group = group
        self.manager = manager
        self.roster = roster
    }

    @MainActor func api(_ app: AppModel) -> APIClient? { app.api(group)?.manager(manager) }

    func machines(_ all: [Machine]) -> [Machine] {
        all.filter { machine in
            guard machine.ref.group == group else { return false }
            guard let roster else { return manager == nil || machine.manager == manager }
            return roster.owner(machine.manager) == roster.owner(manager)
        }
    }

    @MainActor func machines(_ app: AppModel) -> [Machine] { machines(app.machines) }
}
