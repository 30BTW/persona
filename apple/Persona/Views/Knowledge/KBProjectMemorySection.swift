#if os(iOS)
import SwiftUI

/// Project memory section on a Knowledge Base project page (#33599, #44155), aligned with Web and Android.
/// It stays hidden on old hubs whose GET route is absent; load failures stay visible with a retry action.
@MainActor
@Observable
final class KBProjectMemoryModel {
    enum Phase: Equatable {
        case loading
        case ready
        case error
        case unavailable
    }

    static let shownLimit = 5
    static let reasonLimit = 500

    private(set) var phase: Phase = .loading
    private(set) var entries: [KBProjectMemoryEntry] = [] {
        didSet { updateShownEntries() }
    }
    var showAll = false {
        didSet { updateShownEntries() }
    }
    private(set) var shownEntries: [KBProjectMemoryEntry] = []
    private(set) var loadError: String?
    private(set) var refreshError: String?
    fileprivate(set) var retiring: KBProjectMemoryEntry?
    var reason = ""
    private(set) var retireBusy = false
    private(set) var retireError: String?

    private var generation = 0
    private var projectID = ""
    private var api: APIClient?

    var reasonCount: Int { reason.unicodeScalars.count }
    var reasonOverLimit: Bool { reasonCount > Self.reasonLimit }
    var canConfirmRetire: Bool {
        retiring != nil && !retireBusy && !reasonOverLimit
    }

    var isVisible: Bool {
        switch phase {
        case .unavailable:
            return false
        case .loading, .ready, .error:
            return true
        }
    }

    func load(projectID: String, api: APIClient?) async {
        self.projectID = projectID
        self.api = api
        guard let api else { return }

        let generation = nextGeneration()
        if phase != .ready {
            phase = .loading
        }

        do {
            let list = try await api.kbProjectMemory(projectID)
            guard generation == self.generation else { return }
            entries = list.records.map(Self.entry)
            phase = .ready
            loadError = nil
            refreshError = nil
        } catch {
            guard generation == self.generation else { return }
            if Self.isUnavailable(error) {
                phase = .unavailable
                entries = []
                loadError = nil
                refreshError = nil
            } else if phase == .ready {
                refreshError = Self.loadErrorMessage(error)
            } else {
                phase = .error
                loadError = Self.loadErrorMessage(error)
            }
        }
    }

    func retry() async {
        await load(projectID: projectID, api: api)
    }

    func toggleExpanded() {
        showAll.toggle()
    }

    func confirm(_ entry: KBProjectMemoryEntry) {
        guard !retireBusy else { return }
        retiring = entry
        reason = ""
        retireError = nil
    }

    func cancelRetire() {
        guard !retireBusy else { return }
        retiring = nil
        reason = ""
        retireError = nil
    }

    func confirm() async {
        guard let target = retiring, !retireBusy, !reasonOverLimit else { return }
        guard let api, !projectID.isEmpty else { return }

        let generation = nextGeneration()
        retireBusy = true
        retireError = nil
        refreshError = nil

        let snapshot = entries
        entries.removeAll { $0.id == target.id }

        do {
            let response = try await api.kbRetireProjectMemory(
                projectID: projectID,
                recordID: target.id,
                reason: reason
            )
            guard generation == self.generation else { return }
            entries = (response.records ?? []).map(Self.entry)
            phase = .ready
            retiring = nil
            reason = ""
            retireBusy = false
        } catch {
            guard generation == self.generation else { return }
            entries = snapshot
            retireBusy = false
            retireError = Self.retireErrorMessage(error)
        }
    }

    private func nextGeneration() -> Int {
        generation += 1
        return generation
    }

    private func updateShownEntries() {
        shownEntries = showAll ? entries : Array(entries.prefix(Self.shownLimit))
    }

    private static func entry(_ record: KBProjectMemoryRecord) -> KBProjectMemoryEntry {
        KBProjectMemoryEntry(record: record, dateText: dateText(record.recordedAt))
    }

    nonisolated static func isUnavailable(_ error: Error) -> Bool {
        guard let apiError = error as? APIError else { return false }
        return [404, 405, 501].contains(apiError.status)
    }

    nonisolated static func loadErrorMessage(_ error: Error) -> String {
        if let apiError = error as? APIError {
            switch apiError.status {
            case 401:
                return String(localized: "Your pairing expired. Connect to the Persona server again.")
            case 403:
                return String(localized: "You don't have access to this project's memory.")
            case 500..<600:
                return String(localized: "The service couldn't load project memory. Try again later.")
            default:
                break
            }
        }
        if error is URLError {
            return String(localized: "Network problem. Check your connection and try again.")
        }
        return String(localized: "Couldn't load project memory. Try again.")
    }

    nonisolated static func retireErrorMessage(_ error: Error) -> String {
        if let apiError = error as? APIError {
            switch apiError.status {
            case 401:
                return String(localized: "Your pairing expired. Connect to the Persona server again.")
            case 403:
                return String(localized: "You don't have permission to retire this memory.")
            case 500..<600:
                return String(localized: "The service couldn't retire this memory. Try again later.")
            default:
                break
            }
        }
        if error is URLError {
            return String(localized: "Couldn't retire this memory. Check your connection and try again.")
        }
        return String(localized: "Couldn't retire this memory. Try again.")
    }

    nonisolated static func kindLabel(_ type: String) -> String {
        switch type {
        case "outcome":
            return String(localized: "Outcome [Project Memory]")
        case "decision":
            return String(localized: "Decision [Project Memory]")
        case "pitfall":
            return String(localized: "Pitfall [Project Memory]")
        default:
            return String(localized: "Memory [Project Memory]")
        }
    }

    nonisolated static func kindTint(_ type: String) -> Color? {
        type == "pitfall" ? Theme.needsYou : Theme.accent
    }

    private static let dateParser: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter
    }()

    private static let fallbackDateParser: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime]
        return formatter
    }()

    static func dateText(_ raw: String?) -> String {
        guard let raw else { return "" }
        guard let date = dateParser.date(from: raw) ?? fallbackDateParser.date(from: raw) else {
            return ""
        }
        return date.formatted(date: .abbreviated, time: .omitted)
    }
}

nonisolated struct KBProjectMemoryEntry: Identifiable, Hashable, Sendable {
    let record: KBProjectMemoryRecord
    let dateText: String

    var id: String { record.id }
    var type: String { record.type }
    var text: String { record.text }
}

struct KBProjectMemorySection: View {
    @Environment(AppModel.self) private var appModel
    @Environment(\.knowledgeSettingsAPI) private var inheritedAPI
    let projectID: String

    @State private var model = KBProjectMemoryModel()

    var body: some View {
        Group {
            if model.isVisible {
                section
            }
        }
        .task(id: projectID) {
            await model.load(
                projectID: projectID,
                api: inheritedAPI ?? appModel.api?.currentAssistantSettings()
            )
        }
        .sheet(item: $model.retiring) { _ in
            KBProjectMemoryRetireSheet(model: model)
        }
    }

    private var section: some View {
        Section {
            if model.phase == .loading {
                ProgressView()
                    .padding(.vertical, Theme.Space.sm)
            } else if model.phase == .error {
                errorView(model.loadError ?? KBProjectMemoryModel.loadErrorMessage(URLError(.unknown)))
            } else {
                if let refreshError = model.refreshError {
                    errorView(refreshError)
                }
                if model.entries.isEmpty {
                    emptyView
                } else {
                    ForEach(model.shownEntries) { entry in
                        memoryRow(entry)
                    }
                    if model.entries.count > KBProjectMemoryModel.shownLimit {
                        Button {
                            model.toggleExpanded()
                        } label: {
                            DisclosureLabel(kind: .all(model.entries.count), open: model.showAll)
                        }
                    }
                }
            }
        } header: {
            HStack(spacing: Theme.Space.sm) {
                Text("Project Memory")
                Text("\(model.entries.count)")
                    .foregroundStyle(Color.secondary.opacity(0.7))
                    .monospacedDigit()
            }
        } footer: {
            Text("Persona keeps outcomes, decisions and pitfalls from this project's work and gives them to new Agents and later tasks. Retire one that is no longer true; it stops being used but stays on file.")
        }
    }

    private var emptyView: some View {
        Text("No active project memory yet. Outcomes, decisions and pitfalls from this project's work will appear here.")
            .font(Theme.Font.body)
            .foregroundStyle(.secondary)
            .padding(.vertical, Theme.Space.sm)
    }

    private func errorView(_ message: String) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.sm) {
            HStack(alignment: .top, spacing: Theme.Space.sm) {
                Image(systemName: Theme.Icon.error)
                    .foregroundStyle(Theme.danger)
                Text(message)
                    .font(Theme.Font.secondary)
                    .foregroundStyle(Theme.danger)
            }
            Button {
                Task { await model.retry() }
            } label: {
                Label("Retry", systemImage: Theme.Icon.retry)
                    .font(Theme.Font.label)
                    .lineLimit(1)
                    .fixedSize()
            }
            .buttonStyle(.borderless)
            .tint(Theme.accent)
        }
        .padding(.vertical, Theme.Space.xs)
    }

    private func memoryRow(_ entry: KBProjectMemoryEntry) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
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
                Spacer(minLength: 0)
                Button(role: .destructive) {
                    model.confirm(entry)
                } label: {
                    Label("Retire", systemImage: Theme.Icon.delete)
                        .font(Theme.Font.captionStrong)
                        .lineLimit(1)
                        .fixedSize()
                }
                .buttonStyle(.borderless)
            }
            Text(entry.text)
                .font(Theme.Font.body)
                .foregroundStyle(.primary)
                .fixedSize(horizontal: false, vertical: true)
                .textSelection(.enabled)
        }
        .padding(.vertical, Theme.Space.xxs)
    }
}

private struct KBProjectMemoryRetireSheet: View {
    @Bindable var model: KBProjectMemoryModel

    var body: some View {
        NavigationStack {
            Form {
                if let entry = model.retiring {
                    Section {
                        VStack(alignment: .leading, spacing: Theme.Space.xs) {
                            HStack(spacing: Theme.Space.sm) {
                                KBPill(
                                    text: KBProjectMemoryModel.kindLabel(entry.type),
                                    tint: KBProjectMemoryModel.kindTint(entry.type)
                                )
                                if !entry.dateText.isEmpty {
                                    Text(entry.dateText)
                                        .font(Theme.Font.caption)
                                        .foregroundStyle(.tertiary)
                                }
                            }
                            Text(entry.text)
                                .font(Theme.Font.body)
                                                                .textSelection(.enabled)
                        }
                    }
                }

                Section {
                    TextField(
                        "Why is this outdated? Saved with the retirement note.",
                        text: $model.reason,
                        axis: .vertical
                    )
                    .lineLimit(2...4)
                    .disabled(model.retireBusy)
                } header: {
                    Text("Reason (optional)")
                } footer: {
                    HStack(spacing: Theme.Space.sm) {
                        Text(model.reasonOverLimit
                            ? "Keep the reason within 500 characters."
                            : "One line, up to 500 characters.")
                            .foregroundStyle(model.reasonOverLimit ? Theme.danger : .secondary)
                        Spacer(minLength: 0)
                        Text("\(model.reasonCount)/\(KBProjectMemoryModel.reasonLimit)")
                            .monospacedDigit()
                            .foregroundStyle(model.reasonOverLimit ? Theme.danger : .secondary)
                    }
                }

                if let retireError = model.retireError {
                    Section {
                        Label(retireError, systemImage: Theme.Icon.error)
                            .font(Theme.Font.secondary)
                            .foregroundStyle(Theme.danger)
                    }
                }
            }
            .navigationTitle("Retire This Memory?")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose(disabled: model.retireBusy) {
                    model.cancelRetire()
                }
                ToolbarItem(placement: .confirmationAction) {
                    if model.retireBusy {
                        ProgressView()
                    } else {
                        Button(role: .destructive) {
                            Task { await model.confirm() }
                        } label: {
                            Text("Retire")
                        }
                        .disabled(!model.canConfirmRetire)
                    }
                }
            }
            .interactiveDismissDisabled(model.retireBusy)
        }
    }
}
#endif
