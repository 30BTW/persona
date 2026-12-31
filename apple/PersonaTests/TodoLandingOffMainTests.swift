import Foundation
import Observation
import Testing
@testable import Persona
import PersonaWire

/// The to-do list's reads while the Persona page stays open: a list of a thousand rows lands with its index, quiet set,
/// followers and superseded starts worked out off the main actor; a Core Task's view never sets the timer reading the
/// whole list again; and a large list's pushed reads are spaced further apart than a small one's.
@MainActor
struct TodoLandingOffMainTests {
    private let now = Date()
    private let api = APIClient(config: ServerConfig(url: URL(string: "http://127.0.0.1:9")!, token: "t"))

    private func ago(_ minutes: Double) -> Date { now.addingTimeInterval(-minutes * 60) }

    private func todo(_ id: String, _ title: String, done: Double? = nil, failed: Bool = false) -> TodoItem {
        var t = TodoItem(id: id, title: title, doneAt: done.map(ago), createdAt: ago(300), updatedAt: ago(done ?? 2), origin: "conv")
        if failed { t.startError = "computer offline" }
        return t
    }

    /// A failed start a finished to-do covers, and many unrelated to-dos.
    private func rows(_ count: Int = 1200) -> [TodoItem] {
        [todo("f-notes", "Ship the release notes", done: 3, failed: true), todo("done-notes", "Ship the release notes", done: 2)]
            + (0..<count).map { todo("t\($0)", "Unrelated \($0)", done: $0.isMultiple(of: 3) ? Double($0 % 50) : nil) }
    }

    @MainActor private final class Box<Value> {
        var value: Value
        init(_ value: Value) { self.value = value }
    }

    private final class Told: @unchecked Sendable {
        private let lock = NSLock()
        private var names: [String] = []
        func add(_ name: String) { lock.withLock { names.append(name) } }
        var all: [String] { lock.withLock { names.sorted() } }
    }

    // MARK: Prepared landing

    @Test func aLargeListLandsWithItsSetsWorkedOutOffTheMainActor() async {
        let page = Box(TodosPage(list: rows()))
        let store = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {}, read: { _, _ in page.value },
                              v1: .on(features: TodoFeatures()), pushes: .immediate)
        defer { store.forget() }
        await store.refresh(api: api)

        #expect(store.todos.count == 1202)
        #expect(store.byID == TodoStore.index(store.todos))
        #expect(store.listsEachTodoOnce)
        #expect(store.quiet == QuietTasks(store.todos))
        #expect(store.taskFollowers == TodoStore.taskFollowers(store.todos))
        // The landing brought the superseded set with it: asking for it while the owner types works nothing out.
        for i in 0..<20 {
            #expect(store.supersededFailedStarts(now: now.addingTimeInterval(Double(i))) == ["f-notes"])
        }
        #expect(store.supersededWorkedOut == 0, "worked out off the main actor before the list landed")
        #expect(store.supersededFailedStarts(now: now)
                == TodoTriageLogic.supersededFailedStarts(store.todos, now: now, views: store.views))
    }

    @Test func theSameListAgainSetsNothingAndAChangedOneLandsWhole() async {
        let page = Box(TodosPage(list: rows(600)))
        let store = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {}, read: { _, _ in page.value },
                              v1: .on(features: TodoFeatures()), pushes: .immediate)
        defer { store.forget() }
        await store.refresh(api: api)
        let revisions = (store.todosRevision, store.viewsRevision)

        let told = Told()
        withObservationTracking { _ = store.todos } onChange: { told.add("todos") }
        withObservationTracking { _ = store.byID } onChange: { told.add("byID") }
        withObservationTracking { _ = store.quiet } onChange: { told.add("quiet") }
        withObservationTracking { _ = store.views } onChange: { told.add("views") }
        for _ in 0..<10 { await store.refresh(api: api) }
        #expect(told.all.isEmpty, "the same list read ten times tells no reader")
        #expect(store.todosRevision == revisions.0 && store.viewsRevision == revisions.1)

        var changed = rows(600)
        changed[5].quiet = true
        changed.append(todo("new", "A new one"))
        page.value = TodosPage(list: changed)
        await store.refresh(api: api)
        #expect(store.todos == changed)
        #expect(store.byID["new"]?.title == "A new one" && store.byID.count == changed.count)
        #expect(store.quiet == QuietTasks(changed) && store.quiet.todos.contains(changed[5].id))
        #expect(told.all.contains("todos") && told.all.contains("quiet"))
    }

    // MARK: The views' timer

    /// A Core Task's view is derived here and carries the moment of an earlier view over (`CoreTaskViewBuilder`), so
    /// reading the list again could never move it: before, each such moment, already past, read the whole list three
    /// times, and again after every launch.
    @Test func aCoreTasksCarriedMomentDoesNotReadTheListAgain() async throws {
        var core = todo("core", "Ship it", done: 10)
        core.corePhase = "done"
        let passed = ISO8601DateFormatter().string(from: now.addingTimeInterval(-60))
        let kept = TodoViewCache(views: ["core": TodoSummary(phase: .done, section: .done, reason: .rest, nextChangeAt: passed)])
        let reads = Box(0)
        let store = TodoStore(cachedTodos: [core], cacheWriter: nil, hubListChanged: {},
                              read: { _, _ in reads.value += 1; return TodosPage(list: [core]) },
                              v1: .on(features: TodoFeatures(), cache: kept, api: api), pushes: .immediate)
        defer { store.forget() }
        await store.refresh(api: api)
        #expect(store.views["core"]?.nextChangeAt == passed, "the derived view still carries the old moment")
        #expect(store.changes.isEmpty)
        try await Task.sleep(for: .milliseconds(700))
        #expect(reads.value == 1, "no timer read for a moment no read can move")
    }

    /// A view the hub filed itself (a list without Core Tasks) still reads the list again at its moment.
    @Test func aViewTheHubFiledStillReadsAtItsMoment() async throws {
        let row = todo("legacy", "Plan the trip")
        let passed = ISO8601DateFormatter().string(from: now.addingTimeInterval(-60))
        let view = TodoSummary(phase: .todo, section: .todo, reason: .rest, nextChangeAt: passed)
        let reads = Box(0)
        let store = TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {},
                              read: { _, _ in reads.value += 1; return TodosPage(list: [row], views: ["legacy": view]) },
                              v1: .on(features: TodoFeatures(), api: api), pushes: .immediate)
        defer { store.forget() }
        await store.refresh(api: api)
        #expect(store.changes.count == 1)
        for _ in 0..<100 where reads.value < 2 { try await Task.sleep(for: .milliseconds(20)) }
        #expect(reads.value >= 2, "the hub's own moment is read for")
    }

    // MARK: Pushed reads

    private func pushStore(_ list: [TodoItem], naps: Box<[Duration]>, reads: Box<Int>) -> TodoStore {
        var pushes = TodoStore.Pushes(cooldown: .seconds(10), ownerFloor: .seconds(2), largeRows: 400,
                                      largeCooldown: .seconds(30))
        let start = ContinuousClock.now
        pushes.now = { start } // time stands still: each wait is the whole of its rule
        pushes.sleep = { naps.value.append($0) }
        return TodoStore(cachedTodos: [], cacheWriter: nil, hubListChanged: {},
                         read: { _, _ in reads.value += 1; return TodosPage(list: list) }, pushes: pushes)
    }

    @Test func aLargeListsPushesWaitTheLongerCooldown() async {
        let naps = Box<[Duration]>([]), reads = Box(0)
        let store = pushStore(rows(500), naps: naps, reads: reads)
        defer { store.forget() }
        store.pushed(api: api)
        await store.pushesSettled()
        #expect(reads.value == 1 && naps.value.isEmpty, "the first push reads at once")
        for _ in 0..<5 { store.pushed(api: api) }
        await store.pushesSettled()
        #expect(reads.value == 2, "five pushes inside the cooldown are one read")
        #expect(naps.value == [.seconds(30)], "a list of 500 rows waits 30 s, not 10 s")

        // The owner's own read opens their window: the echo of a write still shows within the short floor.
        await store.refresh(api: api)
        store.pushed(api: api)
        await store.pushesSettled()
        #expect(naps.value.last == .seconds(2))
        // A push that cannot wait never does.
        let waited = naps.value.count
        store.pushed(api: api, now: true)
        await store.pushesSettled()
        #expect(naps.value.count == waited)
    }

    @Test func aSmallListsPushesKeepTheCooldown() async {
        let naps = Box<[Duration]>([]), reads = Box(0)
        let store = pushStore(rows(10), naps: naps, reads: reads)
        defer { store.forget() }
        store.pushed(api: api)
        await store.pushesSettled()
        store.pushed(api: api)
        await store.pushesSettled()
        #expect(reads.value == 2 && naps.value == [.seconds(10)])
    }
}
