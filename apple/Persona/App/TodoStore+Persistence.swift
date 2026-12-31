import Foundation
import PersonaWire

// MARK: - Persistence & Disk Hydration

extension TodoStore {
    nonisolated struct PreparedDiskCache: Sendable {
        let todos: [TodoItem]
        let index: [String: TodoItem]
        let quiet: QuietTasks
        let taskFollowers: Set<String>
        let viewCache: TodoViewCache?
        let changes: [Date]
    }

    /// Awaits completion of the off-main-actor cold-start `todo-items.json` and `todo-view.json` hydration.
    func waitForDiskCacheLoad() async {
        await diskLoadTask?.value
    }

    func startAsyncDiskLoad(folder: URL?) {
        let expectedGeneration = generation
        let expectedMutationRevision = mutationRevision
        let shouldLoadViews = v1.isOn()
        let loadViewCache = v1.loadCacheAsync
        diskLoadTask = Task { [weak self] in
            let prepared = await Task.detached(priority: .userInitiated) {
                let items = StateCache.load(TodoStore.stateName, as: [TodoItem].self, in: folder) ?? []
                let index = TodoStore.index(items)
                let viewCache = shouldLoadViews
                    ? (loadViewCache?(folder) ?? StateCache.load(TodoStore.viewStateName, as: TodoViewCache.self, in: folder))
                    : nil
                let changes = viewCache.map { TodoStore.changeMoments($0.views) { index[$0]?.corePhase == nil } } ?? []
                return PreparedDiskCache(
                    todos: items,
                    index: index,
                    quiet: QuietTasks(items),
                    taskFollowers: TodoStore.taskFollowers(items),
                    viewCache: viewCache,
                    changes: changes
                )
            }.value
            self?.applyDiskCache(prepared, expectedGeneration: expectedGeneration, expectedMutationRevision: expectedMutationRevision)
        }
    }

    func applyDiskCache(_ prepared: PreparedDiskCache, expectedGeneration: Int, expectedMutationRevision: Int) {
        isDiskCacheLoaded = true
        guard generation == expectedGeneration, mutationRevision == expectedMutationRevision, lastLanded == 0 else { return }
        if !prepared.todos.isEmpty {
            applyingPreparedDiskCache = true
            todos = prepared.todos
            applyingPreparedDiskCache = false
            byID = prepared.index
            listsEachTodoOnce = prepared.index.count == prepared.todos.count
            if prepared.quiet != quiet {
                quiet = prepared.quiet
                if Self.sceneStore === self, Self.quietObserver.quiet != prepared.quiet {
                    Self.quietObserver.quiet = prepared.quiet
                }
            }
            if prepared.taskFollowers != taskFollowers {
                taskFollowers = prepared.taskFollowers
            }
            lastPushed = prepared.index
        }
        if v1.isOn(), let kept = prepared.viewCache {
            applyKeptViewCache(kept, matching: prepared.index, isEmptyList: prepared.todos.isEmpty, precomputedChanges: prepared.changes)
        }
        if viewsRead {
            holdTimer?.cancel()
            holdTimer = nil
        }
        armTimer()
        recount()
    }

    func applyKeptViewCache(_ kept: TodoViewCache, matching index: [String: TodoItem], isEmptyList: Bool,
                                    precomputedChanges: [Date]? = nil) {
        // The views kept with the rows they were read with. When none of them is for these rows (another hub's, or the
        // rows were forgotten and the views not yet), nothing of the entry is used.
        let mine = kept.views.filter { index[$0.key] != nil }
        guard !mine.isEmpty || (kept.views.isEmpty && isEmptyList) else { return }
        views = mine
        counts = kept.counts
        places = kept.places
        readAt = kept.readAt
        readAtKept = kept.readAt
        changes = mine.count == kept.views.count ? (precomputedChanges ?? timedMoments(mine)) : timedMoments(mine)
        viewsRead = true
        // The numbers the last run showed, until this one counts (the current assistant is the app model's).
        countsSource.seed(kept.shownCounts, places: kept.shownPlaces)
    }

    nonisolated static func index(_ list: [TodoItem]) -> [String: TodoItem] {
        var result: [String: TodoItem] = [:]
        for todo in list { result[todo.id] = todo }
        return result
    }

    static func samePushedFacts(_ lhs: [String: TodoItem], _ rhs: [String: TodoItem]) -> Bool {
        guard lhs.count == rhs.count else { return false }
        for (id, left) in lhs {
            guard let right = rhs[id] else { return false }
            var left = left, rightValue = right
            left.usesLegacyTodoRoutes = false
            rightValue.usesLegacyTodoRoutes = false
            left.usesStrictTaskPlan = false
            rightValue.usesStrictTaskPlan = false
            if left != rightValue { return false }
        }
        return true
    }

    /// `taskFollowers` of `list`: the hub's `openSupervisedTask` (not done, a supervisor named) and its active Agents.
    nonisolated static func taskFollowers(_ list: [TodoItem]) -> Set<String> {
        var out: Set<String> = []
        for todo in list where todo.effectiveDoneAt == nil && !(todo.supervision?.supervisor ?? "").isEmpty {
            for agent in todo.agents where agent.isActive { out.insert(agent.machineID + "/" + agent.sessionID) }
        }
        return out
    }

    /// Read when the write is made, so a burst of reads is written once, with the numbers they ended on.
    func persistView() {
        guard v1.isOn(), let save = v1.saveCache else { return }
        readAtKept = readAt
        viewSaver.run { [weak self] in
            guard let self else { return }
            save(TodoViewCache(views: views, counts: counts, places: places, shownCounts: countsSource.counts,
                               shownPlaces: countsSource.places, readAt: readAt))
        }
    }

    static func flushSharedCache() { sceneStore?.flushCache() }

    func flushCache() { saver.flush() }

    func persist(_ list: [TodoItem]) {
        guard let cacheWriter else { return }
        saver.run { cacheWriter(list) }
    }
}

/// What the V1 list draws besides the rows, kept on disk beside them (`TodoStore.viewStateName`, written only while V1
/// is on): a launch draws the list filed as the hub filed it, with its numbers, before the first read.
nonisolated struct TodoViewCache: Codable, Equatable, Sendable {
    var views: [String: TodoSummary] = [:]
    var counts: TodoCounts?
    var places: TodoPlaces?
    /// The numbers and places the pages showed (`TodoCountsSource`, the current assistant's), drawn in the first frame.
    var shownCounts: TodoCounts?
    var shownPlaces: [TodoPlace]?
    /// When the hub last answered a read of the list (`TodoStore.readAt`).
    var readAt: Date?
}
