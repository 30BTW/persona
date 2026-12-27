#if os(iOS)
import SwiftUI

/// Web-aligned Project Lessons section on a Knowledge Base project page (`GET/PUT/DELETE /api/v1/kb/projects/{id}/lessons`).
/// Silently stays hidden when a project has no lessons or when talking to an older hub that returns 404/405/501.
struct KBProjectLessonsSection: View {
    @Environment(AppModel.self) private var model
    @Environment(\.knowledgeSettingsAPI) private var api
    var projectID: String

    @State private var list: KBProjectLessonsList?
    @State private var showAll = false
    @State private var editing: KBProjectLesson?
    @State private var draft = ""
    @State private var saving = false
    @State private var deleting: KBProjectLesson?

    /// Mirrors Web `ProjectLessons.tsx` (`LESSONS_SHOWN = 5`, `LESSON_TEXT_MAX = 200`).
    static let initialLimit = 5
    static let maxLength = 200

    var body: some View {
        Group {
            if let lessons = list?.lessons, !lessons.isEmpty {
                let visible = showAll ? lessons : Array(lessons.prefix(Self.initialLimit))
                Section {
                    ForEach(visible) { lesson in
                        lessonRow(lesson)
                            .swipeActions(edge: .trailing) {
                                Button(role: .destructive) {
                                    deleting = lesson
                                } label: {
                                    Label("Delete", systemImage: Theme.Icon.delete)
                                }
                                Button {
                                    draft = lesson.text
                                    editing = lesson
                                } label: {
                                    Label("Edit", systemImage: Theme.Icon.edit)
                                }
                                .tint(Theme.accent)
                            }
                            .contextMenu {
                                Button {
                                    draft = lesson.text
                                    editing = lesson
                                } label: {
                                    Label("Edit", systemImage: Theme.Icon.edit)
                                }
                                Button(role: .destructive) {
                                    deleting = lesson
                                } label: {
                                    Label("Delete", systemImage: Theme.Icon.delete)
                                }
                            }
                    }
                    if lessons.count > Self.initialLimit {
                        Button {
                            withAnimation(Theme.Motion.standard) { showAll.toggle() }
                        } label: {
                            DisclosureLabel(kind: .all(lessons.count), open: showAll)
                        }
                    }
                } header: {
                    HStack(spacing: Theme.Space.sm) {
                        Text("Project Lessons")
                        Text("\(lessons.count)")
                            .foregroundStyle(Color.secondary.opacity(0.7))
                            .monospacedDigit()
                    }
                } footer: {
                    Text("Lessons learned from accepted tasks are handed to new Agents on this project. Swipe a lesson to edit or delete it.")
                }
            }
        }
        .task(id: projectID) { await load() }
        .sheet(item: $editing) { lesson in
            editSheet(lesson)
        }
        .accessibleConfirmationDialog(
            String(localized: "Delete This Lesson?"),
            isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }),
            titleVisibility: .visible,
            hasCancel: true
        ) {
            if let lesson = deleting {
                Button(String(localized: "Delete"), role: .destructive) {
                    Task { await delete(lesson) }
                }
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("Persona will stop passing this lesson to future Agents on this project.")
        }
    }

    private func lessonRow(_ lesson: KBProjectLesson) -> some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            Text(lesson.text)
                .font(Theme.Font.body)
                .foregroundStyle(lesson.stale ? .secondary : .primary)
                .fixedSize(horizontal: false, vertical: true)
            HStack(spacing: Theme.Space.sm) {
                KBPill(text: Self.kindLabel(lesson.kind), tint: lesson.stale ? nil : Theme.accent)
                if lesson.seen > 1 {
                    KBPill(text: String(localized: "Seen \(lesson.seen)×"))
                }
                if lesson.edited {
                    KBPill(text: String(localized: "Edited"))
                }
                if lesson.stale {
                    KBPill(text: String(localized: "Stale"))
                }
                Spacer(minLength: 0)
            }
            if let first = lesson.sources?.first, let title = first.title, !title.isEmpty {
                let extra = max(0, (lesson.sources?.count ?? 1) - 1)
                Text(extra > 0 ? String(localized: "From: \(title) +\(extra)") : String(localized: "From: \(title)"))
                    .font(Theme.Font.caption)
                    .foregroundStyle(.tertiary)
                    .lineLimit(1)
            }
        }
        .padding(.vertical, Theme.Space.xxs)
    }

    private func editSheet(_ lesson: KBProjectLesson) -> some View {
        let trimmed = draft.trimmingCharacters(in: .whitespacesAndNewlines)
        let overLimit = trimmed.count > Self.maxLength
        return NavigationStack {
            Form {
                Section {
                    TextField("Lesson text", text: $draft, axis: .vertical)
                        .lineLimit(3...8)
                } footer: {
                    HStack {
                        Text(overLimit ? String(localized: "Keep lessons within \(Self.maxLength) characters.") : String(localized: "Handed to new Agents started on this project."))
                            .foregroundStyle(overLimit ? Theme.danger : Color.secondary)
                        Spacer()
                        Text("\(trimmed.count)/\(Self.maxLength)")
                            .monospacedDigit()
                            .foregroundStyle(overLimit ? Theme.danger : Color.secondary)
                    }
                }
            }
            .navigationTitle("Edit Lesson")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                SheetClose { editing = nil }
                ToolbarItem(placement: .confirmationAction) {
                    Button("Save") {
                        Task { await save(lesson, text: trimmed) }
                    }
                    .disabled(saving || trimmed.isEmpty || overLimit)
                }
            }
        }
    }

    private func load() async {
        guard let client = api ?? model.api?.currentAssistantSettings() else { return }
        do {
            let loaded = try await client.kbProjectLessons(projectID)
            guard !Task.isCancelled else { return }
            list = loaded
        } catch let err as APIError where err.status == 404 || err.status == 405 || err.status == 501 {
            // Older hub without project lessons endpoint — stay silent.
            list = nil
        } catch {
            // Non-blocking secondary section.
        }
    }

    private func save(_ lesson: KBProjectLesson, text: String) async {
        guard let client = api ?? model.api?.currentAssistantSettings(), !saving else { return }
        saving = true
        defer { saving = false }
        do {
            list = try await client.kbUpdateProjectLesson(projectID: projectID, lessonID: lesson.id, text: text)
            editing = nil
            Haptics.success()
            model.toast = Toast(String(localized: "Lesson updated"), style: .success)
        } catch let err as APIError where err.status == 409 {
            await load()
            editing = nil
            model.toast = Toast(String(localized: "Lesson changed on another device — refreshed."), style: .info)
        } catch {
            Haptics.error()
            model.toast = Toast(error.shown ?? error.localizedDescription, style: .error)
        }
    }

    private func delete(_ lesson: KBProjectLesson) async {
        guard let client = api ?? model.api?.currentAssistantSettings() else { return }
        deleting = nil
        do {
            list = try await client.kbDeleteProjectLesson(projectID: projectID, lessonID: lesson.id)
            Haptics.success()
            model.toast = Toast(String(localized: "Lesson deleted"), style: .success)
        } catch let err as APIError where err.status == 409 {
            await load()
            model.toast = Toast(String(localized: "Lesson changed on another device — refreshed."), style: .info)
        } catch {
            Haptics.error()
            model.toast = Toast(error.shown ?? error.localizedDescription, style: .error)
        }
    }

    nonisolated static func kindLabel(_ kind: String) -> String {
        switch kind {
        case "repeated_mistake": String(localized: "Repeated mistake")
        case "missing_context": String(localized: "Missing context")
        case "wasted_step": String(localized: "Wasted step")
        case "improvement": String(localized: "Improvement")
        default: kind.replacingOccurrences(of: "_", with: " ").capitalized
        }
    }
}
#endif
