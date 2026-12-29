import PersonaWire
import SwiftUI

/// Shared presentation state for the five Inbox item action sheets mounted by both `InboxPage` and `InboxDetailView`:
/// Move to Folder, Policy Rule, To-Do Due Time, Link to Task, and Create Task.
///
/// Kept as an `@Observable` reference object so mounting the coordinator adds a single pointer to the host view's
/// SwiftUI state rather than five separate `@State` slots (preserving `MainPagesStackTests` stack budgets).
@Observable @MainActor
final class InboxActionSheetsState {
    var movingFolder: InboxItem?
    var ruling: InboxPolicyTarget?
    var todoRequest: InboxTodoRequest?
    #if os(iOS)
    var linkingItems: [InboxItem]?
    var creatingTaskItems: [InboxItem]?
    #endif

    init() {}

    /// True while any of the five coordinated Inbox action sheets is presented.
    var hasActiveSheet: Bool {
        if movingFolder != nil || ruling != nil || todoRequest != nil { return true }
        #if os(iOS)
        if linkingItems != nil || creatingTaskItems != nil { return true }
        #endif
        return false
    }

    /// Clears all active sheet targets when the assistant/hub scope changes.
    func resetForScopeChange() {
        movingFolder = nil
        ruling = nil
        todoRequest = nil
        #if os(iOS)
        linkingItems = nil
        creatingTaskItems = nil
        #endif
    }
}

/// Consolidates the five Inbox item action sheets (`InboxMoveFolderSheet`, `InboxPolicySheet`, `InboxDueSheet`,
/// and on iOS `InboxLinkTaskSheet` / `InboxCreateTaskSheet`) shared by `InboxPage` and `InboxDetailView`.
struct InboxSheetsCoordinator: ViewModifier {
    @Bindable var state: InboxActionSheetsState
    var knownFolders: () -> [String]
    var onTaskSheetCompleted: (() -> Void)? = nil

    func body(content: Content) -> some View {
        let base = content
            .sheet(item: $state.movingFolder) { item in
                InboxMoveFolderSheet(item: item, knownFolders: knownFolders())
            }
            .sheet(item: $state.ruling) { target in
                InboxPolicySheet(target: target)
            }
            .sheet(item: $state.todoRequest) { request in
                InboxDueSheet(request: request)
            }
        #if os(iOS)
        base
            .sheet(isPresented: Binding(
                get: { state.linkingItems != nil },
                set: { if !$0 { state.linkingItems = nil } }
            )) {
                if let targetItems = state.linkingItems {
                    InboxLinkTaskSheet(items: targetItems) {
                        state.linkingItems = nil
                        onTaskSheetCompleted?()
                    }
                }
            }
            .sheet(isPresented: Binding(
                get: { state.creatingTaskItems != nil },
                set: { if !$0 { state.creatingTaskItems = nil } }
            )) {
                if let targetItems = state.creatingTaskItems {
                    InboxCreateTaskSheet(items: targetItems) {
                        state.creatingTaskItems = nil
                        onTaskSheetCompleted?()
                    }
                }
            }
        #else
        base
        #endif
    }
}

extension View {
    /// Mounts `InboxSheetsCoordinator` to host the shared Move Folder, Policy, Due, Link Task, and Create Task sheets.
    func inboxActionSheets(
        _ state: InboxActionSheetsState,
        knownFolders: @escaping () -> [String],
        onTaskSheetCompleted: (() -> Void)? = nil
    ) -> some View {
        modifier(InboxSheetsCoordinator(
            state: state,
            knownFolders: knownFolders,
            onTaskSheetCompleted: onTaskSheetCompleted
        ))
    }
}
