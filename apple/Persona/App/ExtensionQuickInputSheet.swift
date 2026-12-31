import SwiftUI
import PersonaExtensionWire

/// One foreground notification. Only a validated value or cancellation may leave the sheet.
@MainActor final class ExtensionQuickPrompt: Identifiable {
    let id = UUID()
    let title: String
    let spec: ExtensionQuickActionSpec
    let options: [ExtensionQuickOption]
    private var reply: ((ExtensionQuickInput?) -> Void)?

    init(title: String, spec: ExtensionQuickActionSpec, options: [ExtensionQuickOption],
         reply: @escaping (ExtensionQuickInput?) -> Void) {
        self.title = title
        self.spec = spec
        self.options = options
        self.reply = reply
    }

    func input(_ raw: String) -> ExtensionQuickInput? {
        let input: ExtensionQuickInput
        switch spec.inputKind {
        case ExtensionQuickInputKind.integer:
            guard let value = Int64(raw) else { return nil }
            input = .init(integer: value)
        case ExtensionQuickInputKind.text:
            input = .init(text: raw)
        case ExtensionQuickInputKind.option:
            guard options.contains(where: { $0.id == raw }) else { return nil }
            input = .init(optionId: raw)
        default:
            return nil
        }
        return ExtensionQuickActionClient.validInput(input, spec: spec) ? input : nil
    }

    func finish(_ raw: String?) {
        let value = raw.flatMap(input)
        guard raw == nil || value != nil else { return }
        let resume = reply
        reply = nil
        resume?(value)
    }
}

struct ExtensionQuickInputSheet: View {
    let prompt: ExtensionQuickPrompt
    @Environment(\.dismiss) private var dismiss
    @State private var draft = ""
    @State private var valid = false

    var body: some View {
        NavigationStack {
            fields
                .navigationTitle(Text(verbatim: prompt.title))
                .navigationBarTitleDisplayMode(.inline)
                .onChange(of: draft) { _, value in valid = prompt.input(value) != nil }
                .toolbar {
                    SheetClose { dismiss() }
                    SheetConfirm(name: String(localized: "Confirm"), disabled: !valid) {
                        prompt.finish(draft)
                        dismiss()
                    }
                }
        }
    }

    @ViewBuilder private var fields: some View {
        if prompt.spec.inputKind == ExtensionQuickInputKind.option {
            let selection = Binding<String?>(get: { draft.isEmpty ? nil : draft }, set: { draft = $0 ?? "" })
            List(selection: selection) {
                Section("Choose an Option") {
                    ForEach(prompt.options, id: \.id) { option in
                        Text(verbatim: option.label).tag(option.id)
                    }
                }
            }
        } else {
            Form {
                Section {
                    if prompt.spec.inputKind == ExtensionQuickInputKind.integer {
                        TextField("Type here", text: $draft)
                            #if os(iOS)
                            .keyboardType((prompt.spec.min ?? -1) < 0 ? .numbersAndPunctuation : .numberPad)
                            #endif
                    } else {
                        TextField("Type here", text: $draft, axis: .vertical)
                    }
                } footer: {
                    if prompt.spec.inputKind == ExtensionQuickInputKind.integer {
                        Text("A whole number from \(prompt.spec.min ?? -1_000_000_000) to \(prompt.spec.max ?? 1_000_000_000).")
                    } else if let limit = prompt.spec.maxTextBytes {
                        Text("\(draft.utf8.count) of \(limit) bytes")
                    }
                }
            }
        }
    }
}
