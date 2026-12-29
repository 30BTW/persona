import Foundation
import Testing
@testable import Persona
import PersonaWire

/// The strict Tasks/Personal split on Apple (#34278): a Core Task writes only the fields its `/tasks` boundary accepts
/// (`due_at`, priority, project). `due_date` and `remind_at` are rejected even as JSON null, so the detail draft and the
/// calendar/bulk reschedule paths must not send them for a strict task. Personal to-dos and legacy hubs keep the old
/// full plan payload.
@MainActor
struct TodoTaskPlanFieldsTests {
    private let writes = TaskRouteCapabilities.writeRoutesFeature
    private let personal = TaskRouteCapabilities.personalTodosFeature
    private let modules = TaskRouteCapabilities.modulesMarker

    private var calendar: Calendar {
        var c = Calendar(identifier: .gregorian)
        c.timeZone = TimeZone(identifier: "Asia/Shanghai")!
        return c
    }

    private func strictTask(
        id: String = "t1",
        dueAt: Date? = nil,
        dueDate: String? = nil,
        remindAt: Date? = nil,
        priority: String? = nil
    ) -> TodoItem {
        var item = TodoItem(id: id, title: "Task", dueAt: dueAt, dueDate: dueDate,
                            remindAt: remindAt, priority: priority)
        item.itemType = .task
        item.applyTaskRouteFeatures(TaskRouteFeatures([writes, personal, modules]))
        return item
    }

    private func personalTodo(id: String = "p1") -> TodoItem {
        var item = TodoItem(id: id, title: "Personal")
        item.itemType = .personal
        item.applyTaskRouteFeatures(TaskRouteFeatures([personal, modules]))
        return item
    }

    private func legacyTask(id: String = "l1") -> TodoItem {
        var item = TodoItem(id: id, title: "Legacy")
        item.itemType = .task
        // An old hub: no capability flags, so personalTodosRoute is .legacy and the row keeps the old controls.
        item.applyTaskRouteFeatures(TaskRouteFeatures())
        return item
    }

    private func body(_ request: LocalRequest) throws -> [String: Any] {
        try JSONSerialization.jsonObject(with: request.body ?? Data()) as? [String: Any] ?? [:]
    }

    // MARK: Draft

    @Test func strictTaskPriorityOnlySendsOnlyPriority() {
        let task = strictTask(priority: "low")
        var draft = TodoPlanDraft(task, calendar: calendar)
        #expect(draft.strictTask)
        draft.priority = "high"

        let change = draft.taskChange(from: TodoPlanDraft(task, calendar: calendar))
        let encoded = try! JSONSerialization.jsonObject(with: JSON.encoder.encode(change)) as! [String: Any]
        #expect(encoded.keys.sorted() == ["priority"])
        #expect(encoded["priority"] as? String == "high")
        #expect(encoded["due_at"] == nil && encoded["due_date"] == nil && encoded["remind_at"] == nil)
    }

    @Test func strictTaskChangingDueSendsOnlyDueAt() {
        let due = calendar.date(from: DateComponents(year: 2026, month: 12, day: 20, hour: 18, minute: 0))!
        let task = strictTask(dueAt: due, priority: "high")
        var draft = TodoPlanDraft(task, calendar: calendar)
        draft.due = calendar.date(from: DateComponents(year: 2026, month: 12, day: 21, hour: 9, minute: 30))!

        let encoded = try! JSONSerialization.jsonObject(with: JSON.encoder.encode(draft.taskChange(from: TodoPlanDraft(task, calendar: calendar)))) as! [String: Any]
        #expect(encoded.keys.sorted() == ["due_at"])
        #expect(encoded["due_at"] is String)
        #expect(encoded["due_date"] == nil && encoded["remind_at"] == nil && encoded["priority"] == nil)
    }

    @Test func strictTaskClearingDueSendsDueAtNullOnly() {
        let due = calendar.date(from: DateComponents(year: 2026, month: 12, day: 20, hour: 18))!
        let task = strictTask(dueAt: due)
        var draft = TodoPlanDraft(task, calendar: calendar)
        draft.hasDue = false

        let encoded = try! JSONSerialization.jsonObject(with: JSON.encoder.encode(draft.taskChange(from: TodoPlanDraft(task, calendar: calendar)))) as! [String: Any]
        #expect(encoded.keys.sorted() == ["due_at"])
        #expect(encoded["due_at"] is NSNull)
    }

    @Test func strictTaskWithLegacyDayAndReminderKeepsThemOutOfWrites() {
        let remind = calendar.date(from: DateComponents(year: 2026, month: 12, day: 19, hour: 10))!
        let task = strictTask(dueDate: "2026-12-20", remindAt: remind, priority: "high")
        var draft = TodoPlanDraft(task, calendar: calendar)
        // The legacy day does not arm the moment switch and the reminder switch is absent on a strict task.
        #expect(!draft.hasDue)
        #expect(draft.means(TodoPlanDraft(task, calendar: calendar)))
        draft.priority = "low"

        let encoded = try! JSONSerialization.jsonObject(with: JSON.encoder.encode(draft.taskChange(from: TodoPlanDraft(task, calendar: calendar)))) as! [String: Any]
        #expect(encoded.keys.sorted() == ["priority"])
        #expect(encoded["due_date"] == nil && encoded["remind_at"] == nil)
    }

    @Test func personalDraftKeepsTheFullPlanPayload() {
        let item = personalTodo()
        var draft = TodoPlanDraft(item, calendar: calendar)
        draft.hasDue = true
        draft.allDay = true
        draft.hasRemind = false
        draft.priority = "high"

        let encoded = try! JSONSerialization.jsonObject(with: JSON.encoder.encode(draft.change(calendar: calendar))) as! [String: Any]
        #expect(encoded["due_date"] as? String == TodoPlanText.day(draft.due, calendar: calendar))
        // The old draft always carries the reminder field, null when no reminder is armed.
        #expect(encoded["remind_at"] is NSNull)
        #expect(encoded["priority"] as? String == "high")
    }

    @Test func legacyHubDraftKeepsTheFullPlanPayload() {
        let item = legacyTask()
        let draft = TodoPlanDraft(item, calendar: calendar)
        #expect(!draft.strictTask)
        let encoded = try! JSONSerialization.jsonObject(with: JSON.encoder.encode(draft.change(calendar: calendar))) as! [String: Any]
        #expect(encoded["remind_at"] is NSNull)
    }

    // MARK: Store request bodies

    private func taskWriteReply(_ id: String, priority: String? = nil, dueAt: String? = nil) -> Data {
        var task: [String: Any] = [
            "id": id, "manager": "home", "title": "Task", "notes": "",
            "created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z", "quiet": false,
        ]
        if let priority { task["priority"] = priority }
        if let dueAt { task["due_at"] = dueAt }
        return try! JSONSerialization.data(withJSONObject: ["task": task])
    }

    private func makeStore(_ rows: [TodoItem]) -> TodoStore {
        TodoStore(cachedTodos: rows, cacheWriter: nil, hubListChanged: {})
    }

    @Test func strictTaskPriorityWriteGoesToTasksWithOnlyPriority() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [writes, personal, modules]
        hub.on("PATCH", "/api/v1/tasks/t1") { req in
            let b = try self.body(req)
            #expect(b.keys.sorted() == ["priority"])
            return self.taskWriteReply("t1", priority: "high")
        }
        let store = makeStore([strictTask(priority: "low")])

        _ = try await store.updatePlan(id: "t1", APIClient.TodoPlanChange(priority: "high"), api: hub.client)

        let sent = hub.sent("PATCH", "/api/v1/tasks/t1")
        #expect(sent.count == 1)
        #expect(hub.sent("PATCH", "/api/v1/todos/t1").isEmpty)
        #expect(hub.sent("PATCH", "/api/v1/modules/personal-todos/items/t1").isEmpty)
        let b = try body(try #require(sent.first))
        #expect(b.keys.sorted() == ["priority"])
    }

    @Test func strictTaskPriorityOnlyKeepsLegacyDayLocallyAndOmitsDueAt() async throws {
        // The task has only a legacy all-day `due_date`; a priority edit must not carry `due_at` (even null), or the
        // server would replace/clear the stored day.
        let hub = FakeHub()
        hub.taskRouteFeatures = [writes, personal, modules]
        hub.on("PATCH", "/api/v1/tasks/t1") { req in
            let b = try self.body(req)
            #expect(b.keys.sorted() == ["priority"])
            #expect(b["due_at"] == nil)
            return self.taskWriteReply("t1", priority: "high")
        }
        let store = makeStore([strictTask(dueDate: "2026-12-20")])

        _ = try await store.updatePlan(id: "t1", APIClient.TodoPlanChange(priority: "high"), api: hub.client)

        let sent = try #require(hub.sent("PATCH", "/api/v1/tasks/t1").first)
        #expect(try body(sent).keys.sorted() == ["priority"])
        #expect(store.todo(id: "t1")?.dueDate == "2026-12-20")
        #expect(store.todo(id: "t1")?.dueAt == nil)
    }

    @Test func strictTaskMomentEditClearsLegacyDayLocally() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [writes, personal, modules]
        hub.on("PATCH", "/api/v1/tasks/t1") { req in
            let b = try self.body(req)
            #expect(b["due_at"] is String && b["due_date"] == nil)
            // The narrow receipt echoes the moment only; the server also cleared the legacy day.
            return self.taskWriteReply("t1", dueAt: "2026-12-20T10:00:00Z")
        }
        let store = makeStore([strictTask(dueDate: "2026-12-20")])

        _ = try await store.updatePlan(id: "t1",
                                       APIClient.TodoPlanChange(due: .at(Date(timeIntervalSince1970: 1_798_000_000))),
                                       api: hub.client)

        #expect(store.todo(id: "t1")?.dueDate == nil)
        #expect(store.todo(id: "t1")?.dueAt != nil)
    }

    @Test func strictTaskClearDueClearsBothDayAndMomentLocally() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [writes, personal, modules]
        hub.on("PATCH", "/api/v1/tasks/t1") { req in
            let b = try self.body(req)
            #expect(b["due_at"] is NSNull)
            return self.taskWriteReply("t1")
        }
        let store = makeStore([strictTask(dueAt: Date(timeIntervalSince1970: 1_798_000_000), dueDate: "2026-12-20")])

        _ = try await store.updatePlan(id: "t1",
                                       APIClient.TodoPlanChange(due: APIClient.TodoPlanChange.Due.none),
                                       api: hub.client)

        #expect(store.todo(id: "t1")?.dueDate == nil)
        #expect(store.todo(id: "t1")?.dueAt == nil)
    }

    @Test func strictTaskReminderSurvivesPriorityAndDueEdits() async throws {
        let remind = Date(timeIntervalSince1970: 1_798_000_000)
        let hub = FakeHub()
        hub.taskRouteFeatures = [writes, personal, modules]
        hub.on("PATCH", "/api/v1/tasks/t1") { _ in
            self.taskWriteReply("t1", priority: "high")
        }
        let store = makeStore([strictTask(remindAt: remind)])

        _ = try await store.updatePlan(id: "t1", APIClient.TodoPlanChange(priority: "high"), api: hub.client)

        #expect(store.todo(id: "t1")?.remindAt == remind)
    }

    @Test func strictTaskDueMomentWriteGoesToTasksWithoutPersonalFields() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [writes, personal, modules]
        hub.on("PATCH", "/api/v1/tasks/t1") { req in
            let b = try self.body(req)
            #expect(b["due_at"] is String)
            #expect(b["due_date"] == nil && b["remind_at"] == nil)
            return self.taskWriteReply("t1", dueAt: "2026-12-20T10:00:00Z")
        }
        let store = makeStore([strictTask()])

        _ = try await store.updatePlan(id: "t1",
                                       APIClient.TodoPlanChange(due: .at(Date(timeIntervalSince1970: 1_798_000_000))),
                                       api: hub.client)

        let sent = hub.sent("PATCH", "/api/v1/tasks/t1")
        #expect(sent.count == 1)
        let b = try body(try #require(sent.first))
        #expect(b.keys.sorted() == ["due_at"])
    }

    @Test func strictTaskCalendarDayMoveSendsDueAtNotDueDate() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [writes, personal, modules]
        hub.on("PATCH", "/api/v1/tasks/t1") { req in
            let b = try self.body(req)
            #expect(b["due_at"] is String)
            #expect(b["due_date"] == nil && b["remind_at"] == nil)
            return self.taskWriteReply("t1", dueAt: "2026-12-24T10:00:00Z")
        }
        let store = makeStore([strictTask()])

        let saved = await store.reschedule("t1", to: .day("2026-12-24"), api: hub.client).value
        #expect(saved)
        let sent = hub.sent("PATCH", "/api/v1/tasks/t1")
        #expect(sent.count == 1)
        let b = try body(try #require(sent.first))
        #expect(b.keys.sorted() == ["due_at"])
    }

    @Test func legacyHubTaskKeepsRemindAndDayPayloadOnTodosRoute() async throws {
        let hub = FakeHub()
        hub.on("PATCH", "/api/v1/todos/l1") { req in
            let b = try self.body(req)
            #expect(b["remind_at"] is NSNull)
            #expect(b["due_date"] as? String == "2026-12-24")
            return Data(#"{"todo":{"id":"l1","title":"Legacy"}}"#.utf8)
        }
        let store = makeStore([legacyTask()])

        _ = try await store.updatePlan(id: "l1",
                                       APIClient.TodoPlanChange(due: .day("2026-12-24"),
                                                                 remindAt: .some(nil),
                                                                 priority: "high"),
                                       api: hub.client)

        #expect(hub.sent("PATCH", "/api/v1/todos/l1").count == 1)
        #expect(hub.sent("PATCH", "/api/v1/tasks/l1").isEmpty)
        let sent = try #require(hub.sent("PATCH", "/api/v1/todos/l1").first)
        let b = try body(sent)
        #expect(b["remind_at"] is NSNull)
        #expect(b["due_date"] as? String == "2026-12-24")
    }

    @Test func personalTodoPlanStaysOnModuleRouteWithRemind() async throws {
        let hub = FakeHub()
        hub.taskRouteFeatures = [personal, modules]
        hub.on("PATCH", "/api/v1/modules/personal-todos/items/p1") { req in
            let b = try self.body(req)
            #expect(b["remind_at"] is NSNull)
            return Data(#"{"item":{"id":"p1","title":"Personal","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"}}"#.utf8)
        }
        let store = makeStore([personalTodo()])

        _ = try await store.updatePlan(id: "p1",
                                       APIClient.TodoPlanChange(due: .day("2026-12-24"), remindAt: .some(nil)),
                                       api: hub.client)

        #expect(hub.sent("PATCH", "/api/v1/modules/personal-todos/items/p1").count == 1)
        #expect(hub.sent("PATCH", "/api/v1/tasks/p1").isEmpty)
        let sent = try #require(hub.sent("PATCH", "/api/v1/modules/personal-todos/items/p1").first)
        let b = try body(sent)
        #expect(b["remind_at"] is NSNull)
        #expect(b["due_date"] as? String == "2026-12-24")
    }

    @Test func taskSafeDueConvertsOnlyStrictTaskDaysToDayEnd() {
        let day = "2026-12-24"
        let strict = strictTask()
        let converted = TodoStore.taskSafeDue(.day(day), todo: strict, calendar: calendar)
        guard case .at(let at) = converted else {
            Issue.record("expected .at for a strict task"); return
        }
        let components = calendar.dateComponents([.year, .month, .day, .hour, .minute, .second], from: at)
        #expect((components.year, components.month, components.day,
                 components.hour, components.minute, components.second) == (2026, 12, 24, 23, 59, 59))

        #expect(TodoStore.taskSafeDue(.day(day), todo: legacyTask(), calendar: calendar) == .day(day))
        #expect(TodoStore.taskSafeDue(.day(day), todo: personalTodo(), calendar: calendar) == .day(day))
        #expect(TodoStore.taskSafeDue(.at(Date(timeIntervalSince1970: 1)), todo: strict, calendar: calendar)
                == .at(Date(timeIntervalSince1970: 1)))
        #expect(TodoStore.taskSafeDue(.none, todo: strict, calendar: calendar) == .none)
        #expect(TodoStore.taskSafeDue(.day(day), todo: nil, calendar: calendar) == .day(day))
    }

    @Test func taskSafeDueDayEndIsDSTSafe() {
        // America/New_York springs forward on 2026-03-08: that local day has 23 hours, and the day end is still
        // 23:59:59 local (next midnight minus one second), not a fixed 24-hour offset.
        var newYork = Calendar(identifier: .gregorian)
        newYork.timeZone = TimeZone(identifier: "America/New_York")!
        newYork.firstWeekday = 2
        let converted = TodoStore.taskSafeDue(.day("2026-03-08"), todo: strictTask(), calendar: newYork)
        guard case .at(let at) = converted else {
            Issue.record("expected .at for a strict task"); return
        }
        let c = newYork.dateComponents([.year, .month, .day, .hour, .minute, .second], from: at)
        #expect((c.year, c.month, c.day, c.hour, c.minute, c.second) == (2026, 3, 8, 23, 59, 59))
        let nextMidnight = newYork.date(from: DateComponents(year: 2026, month: 3, day: 9))!
        #expect(nextMidnight.timeIntervalSince(at) == 1)
    }

    @Test func taskSafeDueDayEndSurvivesMissingMidnightInBeirutAndHavana() {
        // On zones whose local midnight does not exist (clocks jump 00:00 -> 01:00), parsing the day key and adding a
        // day can land at 01:00, making the old arithmetic yield the next day's 00:59:59. Start-of-day clamping keeps
        // the current day's 23:59:59. Asia/Beirut jumps on 2026-03-29 and America/Havana on 2026-03-08.
        let cases: [(String, String, Int)] = [
            ("Asia/Beirut", "2026-03-29", 29),
            ("America/Havana", "2026-03-08", 8),
        ]
        for (zone, day, expectedDay) in cases {
            var cal = Calendar(identifier: .gregorian)
            cal.timeZone = TimeZone(identifier: zone)!
            cal.firstWeekday = 2
            let converted = TodoStore.taskSafeDue(.day(day), todo: strictTask(), calendar: cal)
            guard case .at(let at) = converted else {
                Issue.record("expected .at for \(zone) \(day)"); continue
            }
            let c = cal.dateComponents([.year, .month, .day, .hour, .minute, .second], from: at)
            #expect((c.year, c.month, c.day, c.hour, c.minute, c.second)
                    == (2026, c.month, expectedDay, 23, 59, 59),
                    "\(zone) \(day) must end at its own 23:59:59")
        }
    }

    @Test func taskSafeDueNuukShortDayEndsAt225959() {
        // America/Nuuk does not skip midnight: on 2026-03-28 it jumps from 22:59:59 (-02) to 2026-03-29 00:00 (-01), so
        // 28 March has 23 hours and ends at 22:59:59. The result must stay on the 28th and its next second is the 29th.
        var nuuk = Calendar(identifier: .gregorian)
        nuuk.timeZone = TimeZone(identifier: "America/Nuuk")!
        nuuk.firstWeekday = 2
        let converted = TodoStore.taskSafeDue(.day("2026-03-28"), todo: strictTask(), calendar: nuuk)
        guard case .at(let at) = converted else {
            Issue.record("expected .at for Nuuk 2026-03-28"); return
        }
        let c = nuuk.dateComponents([.year, .month, .day, .hour, .minute, .second], from: at)
        #expect((c.year, c.month, c.day, c.hour, c.minute, c.second) == (2026, 3, 28, 22, 59, 59))
        let next = nuuk.dateComponents([.year, .month, .day, .hour, .minute, .second],
                                       from: at.addingTimeInterval(1))
        #expect((next.year, next.month, next.day, next.hour, next.minute, next.second)
                == (2026, 3, 29, 0, 0, 0))
    }
}
