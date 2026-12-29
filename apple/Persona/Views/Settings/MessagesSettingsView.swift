import SwiftUI
import PersonaWire
import PersonaExtensionWire

/// Settings › Messages: vendor-neutral settings for the Messages entry on Home, discovered `contributes.messaging`
/// sources, personal AI assistants, and opt-in coding Agents. Stored per device and independent of any connector.
struct MessagesSettingsView: View {
    @Environment(AppModel.self) private var model
    @Bindable private var prefs = MessagesPreference.shared

    private var sources: [ExtensionMessagingSource] {
        model.hub?.messagingSources ?? []
    }

    var body: some View {
        SettingsForm {
            Section {
                Toggle(String(localized: "messages.settings.showOnHome", defaultValue: "Show Messages on Home",
                              comment: "Settings › Messages toggle: show the Messages entry on Home"),
                       isOn: $prefs.enabled)
                    .accessibilityIdentifier("messages-home-enabled")
            } footer: {
                Text(String(localized: "messages.settings.showOnHomeFooter",
                            defaultValue: "Adds a Messages entry on Home for any installed messaging source, personal AI assistants, or coding Agents. Stored on this device only.",
                            comment: "Footer explaining the independent Messages home toggle"))
            }

            Section {
                if sources.isEmpty {
                    VStack(alignment: .leading, spacing: Theme.Space.xs) {
                        Text(String(localized: "messages.settings.noSources", defaultValue: "No messaging sources installed",
                                    comment: "Empty state in Settings › Messages when no messaging extensions are installed"))
                            .font(Theme.Font.body)
                        Text(String(localized: "messages.settings.noSourcesHint",
                                    defaultValue: "Install a messaging extension to show its conversations here, or use Messages with your AI assistants and coding Agents.",
                                    comment: "Hint under empty messaging sources list"))
                            .font(Theme.Font.label)
                            .foregroundStyle(.secondary)
                    }
                    .padding(.vertical, Theme.Space.xs)
                } else {
                    ForEach(sources, id: \.id) { source in
                        let caps = MessagingCapabilities(source: source)
                        Toggle(isOn: Binding(
                            get: { prefs.isSourceEnabled(source.id) },
                            set: { prefs.setSource(source.id, enabled: $0) }
                        )) {
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text(source.name).lineLimit(1)
                                Text(caps.isReadOnly
                                     ? String(localized: "messages.settings.sourceReadOnly", defaultValue: "Read-only", comment: "Capability badge for a read-only messaging source")
                                     : String(localized: "messages.settings.sourceInteractive", defaultValue: "Read & send", comment: "Capability badge for a messaging source that supports sending"))
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(.secondary)
                            }
                        }
                        .accessibilityIdentifier("messages-source-" + source.id)
                    }
                }
            } header: {
                Text(String(localized: "messages.settings.sourcesHeader", defaultValue: "Messaging Sources",
                            comment: "Section heading for discovered messaging extension sources"))
            } footer: {
                Text(String(localized: "messages.settings.sourcesFooter",
                            defaultValue: "Installed extensions that contribute messaging sources appear here automatically. Turning a source off hides its chats from Messages without disconnecting it.",
                            comment: "Footer explaining per-source switches in Settings › Messages"))
            }

            Section {
                Toggle(String(localized: "lark.messages.agentsToggle", defaultValue: "AI Assistants in Messages",
                              comment: "Settings switch: list personal AI assistants on the Messages page"),
                       isOn: $prefs.agentsInMessages)
                    .accessibilityIdentifier("feishu-home-agents")
                Toggle(String(localized: "lark.messages.codingAgentsToggle", defaultValue: "Coding Agents in Messages",
                              comment: "Settings switch: list active coding Agents on the Messages page"),
                       isOn: $prefs.codingAgentsInMessages)
                    .accessibilityIdentifier("feishu-home-coding-agents")
            } header: {
                Text(String(localized: "messages.settings.agentsHeader", defaultValue: "Agents in Messages",
                            comment: "Section heading for AI assistants and coding Agents in Messages"))
            } footer: {
                Text(String(localized: "messages.settings.agentsFooter",
                            defaultValue: "Mix personal AI assistants and active coding Agents into the same Messages list, ordered by latest activity.",
                            comment: "Footer explaining Agent mixing toggles in Settings › Messages"))
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Messages [Settings Entry]", defaultValue: "Messages", comment: "Settings › Messages page title"))
        .navigationBarTitleDisplayMode(.inline)
        .task { await model.hub?.refreshMessagingSources() }
    }
}
