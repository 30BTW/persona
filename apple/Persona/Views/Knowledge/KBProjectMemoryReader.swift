#if os(iOS)
import SwiftUI
import PersonaWire

/// Full text of one project memory record, with its type, recorded date, source note and retire action.
struct KBProjectMemoryReader: View {
    @Bindable var model: KBProjectMemoryModel

    private var retireBinding: Binding<KBProjectMemoryEntry?> {
        Binding(
            get: { model.retiring },
            set: { newValue in
                if newValue == nil {
                    model.cancelRetire()
                }
            }
        )
    }

    var body: some View {
        NavigationStack {
            ScrollView {
                if let entry = model.selected {
                    VStack(alignment: .leading, spacing: Theme.Space.m) {
                        HStack(spacing: Theme.Space.sm) {
                            KBPill(
                                text: KBProjectMemoryModel.kindLabel(entry.type),
                                tint: KBProjectMemoryModel.kindTint(entry.type)
                            )
                            if !entry.dateText.isEmpty {
                                Text(entry.dateText)
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(.tertiary)
                                    .lineLimit(1)
                            }
                        }
                        Text(entry.text)
                            .font(Theme.Font.body)
                            .foregroundStyle(.primary)
                            .fixedSize(horizontal: false, vertical: true)
                            .textSelection(.enabled)
                            .readingContent()
                        Text("Persona keeps outcomes, decisions and pitfalls from this project's work and gives them to new Agents and later tasks. Retire one that is no longer true; it stops being used but stays on file.")
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        Button(role: .destructive) {
                            model.confirm(entry)
                        } label: {
                            Label("Retire", systemImage: Theme.Icon.delete)
                                .font(Theme.Font.label)
                                .tapTargetOutset()
                        }
                        .buttonStyle(.borderless)
                        .disabled(model.retireBusy)
                    }
                    .padding(Theme.Space.m)
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            .navigationTitle("Project Memory")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(disabled: model.retireBusy) {
                    model.close()
                }
            }
            .interactiveDismissDisabled(model.retireBusy)
        }
        .sheet(item: retireBinding) { _ in
            KBProjectMemoryRetireSheet(model: model)
        }
        .interactiveDismissDisabled(model.retireBusy)
    }
}
#endif
