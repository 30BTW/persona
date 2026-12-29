import SwiftUI

extension TodosV1 {
    /// Legacy V1 UI has been retired (#31885): production and DEBUG builds both route to `TasksKernelPlaceView`.
    nonisolated static var allowedHere: Bool { (released || shownByLaunch) && platform }
    nonisolated static let shownByLaunch = false
}

#if os(iOS)
/// The Tasks / To-dos place page: routes directly to `TasksKernelPlaceView` (#31885).
struct TodosPlacePage: View {
    /// Retained for cross-platform call sites; `TasksKernelPlaceView` routes Core Tasks and Personal To-dos directly.
    var openDetail: (TodoDetailRoute) -> Void
    /// A stored value's read (P3), kept for the page's life.
    @State private var choice = TodosPageChoice()

    var body: some View {
        TasksKernelPlaceView()
            .onAppear { choice.shown() }
            #if DEBUG || PERF_SIGNPOST
            .screenProbe("todos-page", TodosPageProbe(v1: choice.v1, gate: ScreenProbe.enabled && TodosV1.shared.isOn))
            #endif
    }
}

/// Tracks open Tasks / To-dos place pages in `TodoWorkspace.todayPages`.
@MainActor final class TodosPageChoice {
    let v1 = false
    /// What the workspace was told, once the page appeared: SwiftUI makes and drops other choices while it builds the
    /// page, and those tell nothing. Read again only as this one goes, when nothing else holds it.
    nonisolated(unsafe) private var told: UUID?

    func shown() {
        guard !v1, told == nil else { return }
        let id = UUID()
        told = id
        TodoWorkspace.shared.todayPage(id, open: true)
    }

    deinit {
        guard let id = told else { return }
        Task { @MainActor in TodoWorkspace.shared.todayPage(id, open: false) }
    }
}

#if DEBUG || PERF_SIGNPOST
struct TodosPageProbe: Encodable, Equatable {
    var v1: Bool
    var gate: Bool
}
#endif
#endif
