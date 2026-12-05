#if os(iOS)
import Foundation
import Observation
import PersonaWire
import SwiftUI
import TasksKernel

/// View model for the `tasks_kernel` switch in **Settings › Advanced › Labs** (#23382, Refs #19908).
/// Reads and writes via `CoreTasksClient.settings(for:)` / `setExperiment(enabled:for:)` without
/// coupling to `AppModel.swift` or `Shared/APIClient.swift`.
///
/// P3 compliance: all stored property defaults and `init()` are trivial.
@Observable
@MainActor
final class TasksKernelLabModel {
    struct Deps {
        var managerID: () -> TaskManagerID?
        var makeTransport: () -> TaskTransport?
        var toast: (Toast) -> Void
    }

    private(set) var experiment: TaskKernelSettings.Experiment = .unsupported
    private(set) var loaded = false
    private(set) var loading = false
    private(set) var saving = false
    private(set) var savedNotice = false
    private(set) var errorMessage: String? = nil

    @ObservationIgnored private var deps: Deps? = nil
    @ObservationIgnored private var loadGeneration = 0

    init() {}

    func configure(_ deps: Deps) {
        self.deps = deps
    }

    var isSupported: Bool {
        experiment != .unsupported
    }

    var isEnabled: Bool {
        experiment == .enabled
    }

    func load() async {
        guard let deps, let manager = deps.managerID(), let transport = deps.makeTransport() else {
            experiment = .unsupported
            loaded = true
            loading = false
            return
        }
        loadGeneration &+= 1
        let gen = loadGeneration
        if !loaded { loading = true }
        let client = CoreTasksClient(transport: transport)
        do {
            let settings = try await client.settings(for: manager)
            guard gen == loadGeneration else { return }
            experiment = settings.experiment
            errorMessage = nil
            loaded = true
            loading = false
        } catch {
            guard gen == loadGeneration, !(Task.isCancelled || error is CancellationError) else { return }
            loading = false
            loaded = true
            errorMessage = TasksKernelFormat.errorMessage(error)
        }
    }

    func setEnabled(_ enabled: Bool) async {
        guard !saving, isSupported, isEnabled != enabled else { return }
        guard let deps, let manager = deps.managerID(), let transport = deps.makeTransport() else { return }

        let previous = experiment
        experiment = enabled ? .enabled : .disabled
        saving = true
        savedNotice = false
        defer { saving = false }

        let client = CoreTasksClient(transport: transport)
        do {
            let updated = try await client.setExperiment(enabled: enabled, for: manager)
            experiment = updated.experiment
            errorMessage = nil
            savedNotice = true
        } catch {
            experiment = previous
            let text = TasksKernelFormat.errorMessage(error)
            deps.toast(Toast(String(localized: "Couldn't save: \(text) [Tasks Kernel]"), style: .error))
        }
    }
}

/// Independent **Settings › Advanced › Labs** section for `tasks_kernel`.
struct TasksKernelLabSection: View {
    @Environment(AppModel.self) private var app
    @State private var model = TasksKernelLabModel()

    var body: some View {
        Section {
            if !model.loaded && model.loading {
                HStack(spacing: Theme.Space.s) {
                    RowProgress()
                    Text("Loading… [Tasks Kernel]")
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                }
            } else {
                let binding = Binding<Bool>(
                    get: { model.isEnabled },
                    set: { next in
                        guard next != model.isEnabled else { return }
                        Haptics.tap()
                        Task { await model.setEnabled(next) }
                    }
                )
                SettingsSwitchRow(
                    title: String(localized: "Tasks Kernel & Personal To-dos [Tasks Kernel]"),
                    detail: String(localized: "Off by default. Splits Core Tasks and Personal To-dos into separate views using server-authoritative lists and capability discovery. [Tasks Kernel]"),
                    symbol: Theme.Icon.todo,
                    accessibilityID: "settings.labs.tasksKernel",
                    isOn: binding
                )
                .disabled(!model.isSupported || model.saving)
                .trailingProgress(model.saving)

                if let error = model.errorMessage {
                    LoadProblem(text: error)
                } else if !model.isSupported {
                    Label(String(localized: "Update this assistant to change this setting. [Tasks Kernel]"), systemImage: Theme.Icon.info)
                        .font(Theme.Font.caption)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("settings.labs.tasksKernel.unsupported")
                }

                if model.savedNotice {
                    NoticeBanner(
                        text: String(localized: "Saved. Built-in module changes take effect after the assistant restarts. [Tasks Kernel]"),
                        tone: .neutral,
                        symbol: Theme.Icon.info
                    )
                    .listRowInsets(EdgeInsets())
                    .listRowBackground(Color.clear)
                    .accessibilityIdentifier("settings.labs.tasksKernel.saved")
                }

                VStack(alignment: .leading, spacing: Theme.Space.xs) {
                    detailLine(
                        label: String(localized: "Applies to [Tasks Kernel]"),
                        value: String(localized: "This assistant, across your devices. [Tasks Kernel]")
                    )
                    detailLine(
                        label: String(localized: "Takes effect [Tasks Kernel]"),
                        value: String(localized: "Preference saves right away. New routes activate once the assistant advertises Tasks Kernel capabilities. [Tasks Kernel]")
                    )
                    detailLine(
                        label: String(localized: "Going back [Tasks Kernel]"),
                        value: String(localized: "Turn this off anytime to return to the previous To-dos view. Your existing items and notes are kept. [Tasks Kernel]")
                    )
                }
                .padding(.vertical, Theme.Space.xxs)
            }
        } header: {
            SettingsHeading(String(localized: "Tasks [Tasks Kernel]"))
        }
        .task(id: scopeToken) {
            configureLiveDeps()
            await model.load()
        }
    }

    private var scopeToken: String {
        let group = app.hub?.group ?? ""
        let manager = app.currentAssistant?.id ?? app.assistantManagerID ?? ManagerRoster.assistant
        return "\(group)|\(manager)|\(app.assistantSettingsRevision)|\(app.assistantSwitches)"
    }

    private func configureLiveDeps() {
        model.configure(.init(
            managerID: {
                let id = app.currentAssistant?.id ?? app.assistantManagerID ?? app.managerRoster?.defaultID ?? ManagerRoster.assistant
                return id.isEmpty ? nil : TaskManagerID(id)
            },
            makeTransport: {
                guard let api = app.api else { return nil }
                return TasksKernelTransportAdapter.make(api: api)
            },
            toast: { app.toast = $0 }
        ))
    }

    private func detailLine(label: String, value: String) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.flush) {
            Text(label)
                .font(Theme.Font.captionStrong)
                .foregroundStyle(.secondary)
            Text(value)
                .font(Theme.Font.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}
#endif
