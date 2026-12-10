#if os(iOS)
import PersonaModuleAPI
import PersonaWire
import SwiftUI

struct ConversationLayoutSettingsPage: View {
    @Environment(AppModel.self) private var model
    private let terminal = ConversationHeaderPlacement.terminal

    var body: some View {
        let hub = model.hub
        let reader = hub?.uiPlacementEditor
        let editor = reader?.editor(for: terminal.id)
        let scope = HubLink.placementScope
        let selected = editor?.visibility ?? terminal.defaultVisibility(on: scope)
        let editable = editor?.status == .ready
        let status = statusText(editor)

        SettingsForm {
            Section {
                if let hub, model.isMultiHub {
                    LabeledContent("Hub", value: model.groupName(hub.group))
                }
                Picker("Terminal Shortcut", selection: Binding(get: { selected }, set: { choice in
                    guard let reader, let editor, choice != selected || !editor.hasOverride else { return }
                    Task { await reader.edit(.setVisibility(choice), entry: terminal.id) }
                })) {
                    Text("Show in Menu").tag(UIPlacementVisibility.pinned).accessibilityIdentifier("terminal-placement-pinned")
                    Text("Move to More").tag(UIPlacementVisibility.more).accessibilityIdentifier("terminal-placement-more")
                    Text("Hide").tag(UIPlacementVisibility.hidden).accessibilityIdentifier("terminal-placement-hidden")
                }
                .pickerStyle(.inline)
                .labelsHidden()
                .disabled(!editable)

                Button("Restore Default") {
                    guard let reader else { return }
                    Task { await reader.edit(.restoreDefault, entry: terminal.id) }
                }
                .disabled(!editable || editor?.hasOverride != true)
                .accessibilityIdentifier("terminal-placement-restore")

                if editor?.canRetry == true {
                    Button("Try Again") { reader?.retry() }
                }
            } header: {
                Text("Terminal Shortcut")
            } footer: {
                VStack(alignment: .leading, spacing: Theme.Space.s) {
                    if let status { Text(status).accessibilityIdentifier("terminal-placement-status") }
                    if scope == .iPad {
                        Text("Changes apply to iPads on this hub.")
                    } else {
                        Text("Changes apply to iPhones on this hub.")
                    }
                    if selected == .pinned {
                        Text("When the menu is full, Terminal stays in More.")
                    }
                }
            }
        }
        .themedGroupedPage()
        .detailTitle(String(localized: "Conversation Layout"))
        .navigationBarTitleDisplayMode(.inline)
        .onChange(of: status) { _, message in
            if let message { AccessibilityNotification.Announcement(message).post() }
        }
    }

    private func statusText(_ editor: UIPlacementReader.Editor?) -> String? {
        switch editor?.status {
        case .loading: return String(localized: "Loading layout…")
        case .saving: return String(localized: "Saving layout…")
        case .legacyHub: return String(localized: "Update your hub to edit this layout.")
        case .unavailable, nil: return String(localized: "Layout settings are temporarily unavailable.")
        case .readOnly: return String(localized: "This layout is read-only.")
        case .ready:
            switch editor?.feedback {
            case .conflict: return String(localized: "The layout changed. Review the latest setting and try again.")
            case .saveFailed: return String(localized: "Your change could not be confirmed. Try again.")
            case nil: return nil
            }
        }
    }
}
#endif
