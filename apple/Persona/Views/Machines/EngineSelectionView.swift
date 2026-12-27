import SwiftUI

/// Pairing uses the same picker as Settings, with an always-available way to continue without saving.
struct PairingEngineView: View {
    var ref: MachineRef

    var body: some View {
        NavigationStack {
            EngineSelectionView(ref: ref, pairing: true)
        }
    }
}

struct EngineSelectionView: View {
    @Environment(AppModel.self) private var app
    @Environment(\.dismiss) private var dismiss
    var ref: MachineRef
    var pairing = false
    @State private var selection: EngineSelectionModel?
    @State private var botmux: BotmuxSwitchModel?
    private var machineID: String { ref.id }

    var body: some View {
        let machine = app.machine(ref)
        Form {
            if let machine, let selection {
                #if os(iOS) || os(visionOS)
                if pairing {
                    Section {
                        Text("Which engine does this computer use?").font(Theme.Font.title)
                        Text(machine.name).font(Theme.Font.secondary).foregroundStyle(.secondary)
                    }
                }
                #endif
                if EngineSelectionModel.supportsMultiHost(machine, pairing: pairing) {
                    Section {
                        Toggle(isOn: Binding(get: { selection.multiMode }, set: { selection.setMultiMode($0) })) {
                            VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                Text("Use Multiple Engines").font(Theme.Font.body)
                                Text("Run several terminal engines together and choose which one starts new sessions.")
                                    .font(Theme.Font.caption)
                                    .foregroundStyle(.secondary)
                            }
                        }
                        .disabled(selection.saving)
                        .accessibilityIdentifier("engine.multiMode")
                    }
                }
                if selection.multiMode && EngineSelectionModel.supportsMultiHost(machine, pairing: pairing) {
                    Section {
                        ForEach(EngineSelectionModel.multiHostOptions(machine)) { found in
                            let engine = MachineEngine(rawValue: found.id)
                            let checked = selection.selectedHosts.contains(found.id)
                            let isDefault = checked && (selection.defaultHost == found.id || (selection.selectedHosts.count == 1))
                            HStack(spacing: Theme.Space.m) {
                                Button {
                                    Haptics.tap()
                                    selection.toggleHost(found.id)
                                } label: {
                                    HStack(spacing: Theme.Space.m) {
                                        ThemedIcon(checked ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                                            .font(Theme.Font.heading)
                                            .foregroundStyle(checked ? Theme.accent : Color.secondary)
                                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                            Text(found.name).font(Theme.Font.heading).foregroundStyle(.primary).lineLimit(1)
                                            Text(EngineSelectionModel.detection(engine, on: machine))
                                                .font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                                        }
                                    }
                                    .frame(maxWidth: .infinity, alignment: .leading)
                                    .contentShape(.rect)
                                }
                                .buttonStyle(.plain)
                                .disabled(selection.saving)
                                if checked {
                                    if isDefault {
                                        Chip(text: String(localized: "Default"), look: .tint(Theme.accent), compact: true)
                                    } else {
                                        Button(String(localized: "Make Default")) {
                                            Haptics.tap()
                                            selection.setDefaultHost(found.id)
                                        }
                                        .font(Theme.Font.captionStrong)
                                        .buttonStyle(.borderless)
                                        .disabled(selection.saving)
                                    }
                                }
                            }
                            .padding(.vertical, Theme.Space.xs)
                            .accessibilityIdentifier("engine.multi.\(found.id)")
                        }
                    } header: {
                        Text("Active Engines")
                    } footer: {
                        Text(selection.selectedHosts.isEmpty
                             ? String(localized: "No terminal engine selected — only desktop app sessions will be shown.")
                             : String(localized: "Sessions from all checked engines are shown. New sessions open in the default engine."))
                    }
                } else {
                // A set of several engines set up on the web (#17052): which, the default, and where the set is edited.
                if let notice = EngineSelectionModel.setNotice(machine) {
                    Section {
                        NoticeBanner(text: notice, tone: .neutral, lineLimit: nil)
                            .listRowBackground(Color.clear)
                            .listRowInsets(EdgeInsets())
                            .accessibilityIdentifier("engine.setNotice")
                    }
                }
                Section {
                    ForEach(EngineSelectionModel.options(machine)) { found in
                        let engine = MachineEngine(rawValue: found.id)
                        Button { selection.choose(engine) } label: {
                            HStack(spacing: Theme.Space.m) {
                                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                                    Text(found.name).font(Theme.Font.heading).foregroundStyle(.primary).lineLimit(1)
                                    if let detail = engine.detail {
                                        Text(detail).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(1)
                                    }
                                    // Nothing to detect for no engine: it is there whenever the hub takes host sets.
                                    if engine != .noEngine {
                                        Text(EngineSelectionModel.detection(engine, on: machine)).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                                    }
                                    if let note = found.note, !note.isEmpty {
                                        Text(note).font(Theme.Font.caption).foregroundStyle(.secondary).lineLimit(1)
                                            .minimumScaleFactor(0.8)
                                    }
                                }
                                Spacer(minLength: Theme.Space.s)
                                ThemedIcon(selection.selected == engine ? Theme.Icon.successFilled : Theme.Icon.unchecked)
                                    .font(Theme.Font.heading)
                                    .accessibilityHidden(true)
                                    .foregroundStyle(selection.selected == engine ? Theme.accent : Color.secondary)
                            }
                            .padding(.vertical, Theme.Space.s)
                            .contentShape(.rect)
                        }
                        .buttonStyle(.plain)
                        .accessibilityIdentifier("engine.option.\(engine.rawValue)")
                        .accessibilityAddTraits(selection.selected == engine ? .isSelected : [])
                        .disabled(selection.saving || !EngineSelectionModel.canSelect(engine, on: machine))
                    }
                } header: {
                    Text("Engine")
                } footer: {
                    Text(EngineSelectionModel.footer(machine, selected: selection.selected))
                }
                }
                if let error = selection.error {
                    Section {
                        Text(error).font(Theme.Font.secondary).foregroundStyle(Theme.danger)
                        if pairing { Text("Choose an engine to continue. Check your network and tap Confirm again.").font(Theme.Font.secondary) }
                    }
                }
                #if os(iOS) || os(visionOS)
                Section {
                    Button { save(selection) } label: {
                        HStack {
                            Text(pairing ? String(localized: "Confirm and Continue") : String(localized: "Save")).lineLimit(1)
                            Spacer()
                            if selection.saving { ProgressView() }
                        }
                    }
                    // Off until the choice changes (#17052): opening the page and saving never rewrites what was set
                    // elsewhere. Pairing confirms the engine shown.
                    .disabled(selection.saving || (selection.multiMode
                        ? !selection.canSaveMultiHost(on: machine)
                        : !EngineSelectionModel.canSave(selection.selected, on: machine, pairing: pairing)))
                    .accessibilityIdentifier("engine.save")
                }
                #endif
                if !pairing, let botmux, let on = botmux.on {
                    // Saved as soon as it is flipped, not with Save: it is not part of the engine choice (#2575).
                    Section {
                        Toggle(isOn: Binding(get: { on }, set: { next in Task { await botmux.set(next) } })) {
                            Text("Also show chat app sessions (BotMux)").font(Theme.Font.body)
                        }
                        .disabled(botmux.saving)
                        .accessibilityIdentifier("engine.botmux")
                        if let error = botmux.error {
                            Text(error).font(Theme.Font.secondary).foregroundStyle(Theme.danger)
                        }
                    } footer: {
                        Text("Includes chat app sessions started through BotMux on this computer. Turning this off stops showing and running those sessions here.")
                    }
                }
            } else {
                Section {
                    Text("Can't read this machine right now")
                    if pairing { Button { finish() } label: { Text("Continue Anyway").lineLimit(1) } }
                }
            }
        }
        .themedPage()
        .detailTitle(String(localized: "Choose Engine"))
        .navigationBarTitleDisplayMode(.inline)
        .task(id: ref) {
            guard let machine else { return }
            selection = EngineSelectionModel(machine: machine, pairing: pairing, deps: .init(api: { [ref] in app.api(ref.group) }, updated: { app.applyMachine($0) }))
            guard !pairing else { return }
            let api = { [ref] in app.api(ref.group) }
            let model = BotmuxSwitchModel(deps: .init(
                load: { [ref] in
                    guard let api = api() else { throw APIError(status: 0, message: String(localized: "Not connected to the hub yet")) }
                    return try await api.botmux(machine: ref.id)
                },
                save: { [ref] on in
                    guard let api = api() else { throw APIError(status: 0, message: String(localized: "Not connected to the hub yet")) }
                    return try await api.setBotmux(machine: ref.id, on: on)
                }))
            botmux = model
            await model.load()
        }
        .onChange(of: machine) { _, updated in
            if let updated { selection?.synchronize(updated, pairing: pairing) }
        }
    }

    private func save(_ selection: EngineSelectionModel) {
        Task {
            let ok = selection.multiMode
                ? await selection.saveMultiHost(machineID: machineID)
                : await selection.save(machineID: machineID)
            if ok { finish() }
        }
    }

    private func finish() {
        if pairing { app.pairingEngineMachine = nil } else { dismiss() }
    }
}
