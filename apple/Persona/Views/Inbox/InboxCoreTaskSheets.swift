#if os(iOS)
import PersonaWire
import SwiftUI
import TasksKernel

/// Pure helpers for Inbox stale cleanup and sibling conversation switching (aligned with Web `Inbox.tsx`).
nonisolated enum InboxDuoHelpers {
    /// Open items whose last update is older than `days` days (default 7 days).
    static func staleItems(in items: [InboxItem], now: Date, days: Int = 7) -> [InboxItem] {
        let cutoff = now.addingTimeInterval(-TimeInterval(days * 86_400))
        return items.filter { item in
            guard !item.isDone, let updated = item.updatedAt else { return false }
            return updated <= cutoff
        }
    }

    /// Sibling open items in the same conversation/channel as `item`, preserving list order.
    static func chatSiblings(of item: InboxItem, in items: [InboxItem]) -> [InboxItem] {
        let key = InboxGroups.channelKey(item)
        return items.filter { !$0.isDone && InboxGroups.channelKey($0) == key }
    }
}

/// Compact switcher bar at the top of `InboxDetailView` when multiple open Inbox items belong to the same
/// chat/channel (aligned with Web `ChatItemSwitcher`).
struct InboxChatItemSwitcher: View {
    let current: InboxItem
    let siblings: [InboxItem]
    let onSelect: (InboxItem) -> Void

    var body: some View {
        if siblings.count > 1, let idx = siblings.firstIndex(where: { $0.key == current.key }) {
            HStack(spacing: Theme.Space.s) {
                ThemedIcon(Theme.Icon.conversation)
                    .font(Theme.Font.caption)
                    .foregroundStyle(Theme.accent)
                Text(String(localized: "\(idx + 1) of \(siblings.count) in this chat"))
                    .font(Theme.Font.captionStrong)
                    .foregroundStyle(.secondary)
                    .monospacedDigit()
                    .lineLimit(1)
                Spacer(minLength: Theme.Space.xs)
                Button {
                    guard idx > 0 else { return }
                    Haptics.tap()
                    onSelect(siblings[idx - 1])
                } label: {
                    ThemedIcon(Theme.Icon.up)
                        .font(Theme.Font.captionStrong)
                        .scaledFrame(width: Theme.Size.wellS, height: Theme.Size.wellS)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .disabled(idx == 0)
                .accessibilityLabel(String(localized: "Previous Item in Chat"))
                .accessibilityIdentifier("inbox.chatSwitcher.prev")

                Button {
                    guard idx + 1 < siblings.count else { return }
                    Haptics.tap()
                    onSelect(siblings[idx + 1])
                } label: {
                    ThemedIcon(Theme.Icon.down)
                        .font(Theme.Font.captionStrong)
                        .scaledFrame(width: Theme.Size.wellS, height: Theme.Size.wellS)
                        .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .disabled(idx + 1 >= siblings.count)
                .accessibilityLabel(String(localized: "Next Item in Chat"))
                .accessibilityIdentifier("inbox.chatSwitcher.next")
            }
            .padding(.horizontal, Theme.Space.page)
            .padding(.vertical, Theme.Space.xs)
            .background(Theme.Fill.well)
            .overlay(alignment: .bottom) { Divider() }
            .accessibilityIdentifier("inbox.chatSwitcher")
        }
    }
}

/// Sheet to link one or more Inbox items directly to an existing active Core Task (aligned with Web `InboxLinkTaskModal`).
struct InboxLinkTaskSheet: View {
    let items: [InboxItem]
    var onLinked: () -> Void = {}

    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var candidates: [InboxRebindCandidate] = []
    @State private var query = ""
    @State private var loading = true
    @State private var saving = false
    @State private var markDone = false
    @State private var error: String?

    private var filtered: [InboxRebindCandidate] {
        let q = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !q.isEmpty else { return candidates }
        return candidates.filter {
            $0.title.localizedCaseInsensitiveContains(q)
                || ($0.subtitle?.localizedCaseInsensitiveContains(q) == true)
        }
    }

    var body: some View {
        NavigationStack {
            List {
                Section {
                    Toggle(String(localized: "Mark inbox item done after linking"), isOn: $markDone)
                        .disabled(saving)
                }
                if loading {
                    Section {
                        HStack(spacing: Theme.Space.s) {
                            ProgressView()
                            Text(String(localized: "Loading tasks…"))
                                .font(Theme.Font.secondary)
                                .foregroundStyle(.secondary)
                        }
                    }
                } else if let error {
                    Section {
                        Label(error, systemImage: Theme.Icon.error)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.danger)
                        Button(String(localized: "Try Again"), action: retry)
                    }
                } else if filtered.isEmpty {
                    Section {
                        Text(String(localized: "No active tasks found."))
                            .font(Theme.Font.secondary)
                            .foregroundStyle(.secondary)
                    }
                } else {
                    Section(String(localized: "Active Tasks")) {
                        ForEach(filtered) { task in
                            Button {
                                Task { await link(to: task) }
                            } label: {
                                HStack(spacing: Theme.Space.s) {
                                    ThemedIcon(Theme.Icon.goal)
                                        .foregroundStyle(Theme.accent)
                                    VStack(alignment: .leading, spacing: Theme.Space.xxs) {
                                        Text(task.title)
                                            .font(Theme.Font.body)
                                            .foregroundStyle(.primary)
                                            .lineLimit(2)
                                        if let subtitle = task.subtitle, !subtitle.isEmpty {
                                            Text(subtitle)
                                                .font(Theme.Font.caption)
                                                .foregroundStyle(.secondary)
                                                .lineLimit(1)
                                        }
                                    }
                                    Spacer(minLength: Theme.Space.xs)
                                    if saving { ProgressView().controlSize(.small) }
                                }
                                .contentShape(.rect)
                            }
                            .buttonStyle(.plain)
                            .disabled(saving)
                        }
                    }
                }
            }
            .searchable(text: $query, prompt: Text(String(localized: "Search tasks")))
            .navigationTitle(String(localized: "Link to Task"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { dismiss() }
            }
            .task { await load() }
        }
        .accessibilityIdentifier("inbox.linkTaskSheet")
    }

    private func retry() {
        Task { await load() }
    }

    private func load() async {
        loading = true
        error = nil
        defer { loading = false }
        let manager = items.first?.manager
        let target = InboxLinkedWorkRouting.rebindTargetManager(
            itemManager: manager,
            roster: model.managerRoster,
            currentAssistantID: model.assistantManagerID
        )
        guard let api = model.api else {
            error = String(localized: "Not connected to the hub yet")
            return
        }
        do {
            let client = CoreTasksClient(transport: TasksKernelTransportAdapter.make(api: api))
            if case .updated(let page, _) = try await client.list(scope: .manager(target), filter: .active, limit: 100) {
                let active = page.tasks.filter { !TasksKernelFormat.isTerminal($0.phase) }
                candidates = active.map {
                    InboxRebindCandidate(
                        id: $0.id.rawValue,
                        title: $0.title.rawValue,
                        subtitle: TasksKernelFormat.scopeLabel($0)
                    )
                }
            }
        } catch {
            if InboxLinkedWorkRouting.shouldFallbackToLegacyRebindList(for: error) {
                candidates = InboxLinkedWorkRouting.legacyRebindCandidates(
                    from: TodoStore.shared.todos,
                    itemManager: manager,
                    excludingTaskID: "",
                    sameManager: { model.sameManager($0, $1) }
                )
            } else {
                self.error = InboxLinkedWorkRouting.rebindLoadErrorMessage(for: error)
            }
        }
    }

    private func link(to task: InboxRebindCandidate) async {
        guard !saving, let api = model.api else { return }
        saving = true
        error = nil
        defer { saving = false }
        do {
            try await api.linkInboxItemsToTask(
                taskID: task.id,
                inboxIDs: items.map(\.id),
                markDone: markDone,
                manager: items.first?.manager
            )
            Haptics.success()
            model.toast = Toast(String(localized: "Linked to “\(task.title)”"), style: .success)
            InboxStore.shared.reload()
            onLinked()
            dismiss()
        } catch {
            Haptics.error()
            self.error = InboxStore.preservedTaskLinkErrorMessage(for: error)
        }
    }
}

/// Sheet to create a new Core Task directly from one or more Inbox items (aligned with Web `InboxCreateTaskModal`).
struct InboxCreateTaskSheet: View {
    let items: [InboxItem]
    var onCreated: () -> Void = {}

    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var title: String
    @State private var notes: String
    @State private var markDone = false
    @State private var saving = false
    @State private var error: String?

    init(items: [InboxItem], onCreated: @escaping () -> Void = {}) {
        self.items = items
        self.onCreated = onCreated
        _title = State(initialValue: items.first?.title ?? "")
        let summary = items.first?.lineSummary ?? items.first?.preview ?? ""
        _notes = State(initialValue: summary)
    }

    var body: some View {
        NavigationStack {
            Form {
                Section(String(localized: "Task")) {
                    TextField(String(localized: "Title"), text: $title)
                        .accessibilityIdentifier("inbox.createTask.title")
                    TextField(String(localized: "Notes (optional)"), text: $notes, axis: .vertical)
                        .lineLimit(3...8)
                        .accessibilityIdentifier("inbox.createTask.notes")
                }
                Section {
                    Toggle(String(localized: "Mark inbox item done after creating"), isOn: $markDone)
                        .disabled(saving)
                } footer: {
                    if items.count > 1 {
                        Text(String(localized: "Links all \(items.count) selected inbox items to the new task."))
                    } else if let first = items.first {
                        Text(String(localized: "Links “\(first.title)” directly to the new task."))
                    }
                }
                if let error {
                    Section {
                        Label(error, systemImage: Theme.Icon.error)
                            .font(Theme.Font.caption)
                            .foregroundStyle(Theme.danger)
                    }
                }
            }
            .navigationTitle(String(localized: "Create Task"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { dismiss() }
                ToolbarItem(placement: .confirmationAction) {
                    Button(String(localized: "Create")) {
                        Task { await create() }
                    }
                    .disabled(saving || title.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                    .accessibilityIdentifier("inbox.createTask.submit")
                }
            }
        }
        .accessibilityIdentifier("inbox.createTaskSheet")
    }

    private func create() async {
        let trimmedTitle = title.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !saving, !trimmedTitle.isEmpty, let api = model.api else { return }
        saving = true
        error = nil
        defer { saving = false }
        let trimmedNotes = notes.trimmingCharacters(in: .whitespacesAndNewlines)
        do {
            try await api.createTaskFromInbox(
                inboxIDs: items.map(\.id),
                title: trimmedTitle,
                notes: trimmedNotes.isEmpty ? nil : trimmedNotes,
                markDone: markDone,
                manager: items.first?.manager
            )
            Haptics.success()
            model.toast = Toast(String(localized: "Created task “\(trimmedTitle)”"), style: .success)
            InboxStore.shared.reload()
            onCreated()
            dismiss()
        } catch {
            Haptics.error()
            self.error = InboxStore.preservedTaskLinkErrorMessage(for: error)
        }
    }
}
#endif
