import Foundation
import PersonaWire

// MARK: - Mutations & Outbox Write Execution

extension TodoStore {
    /// A new to-do is the current assistant's (or `owner`'s): its manager is named, and the answer stamped with it.
    func create(title: String, notes: String? = nil, due: APIClient.TodoPlanChange.Due? = nil, owner: Owner = .current,
                api injected: APIClient? = nil) async throws -> TodoItem {
        let made = manager(of: owner)
        guard let api = (injected ?? AppModel.shared.api)?.manager(managers.naming(made)) else { throw Self.notConnectedError() }
        let targetGeneration = generation
        let created = try await stamped(api.createTodo(title: title, notes: notes, due: due, domain: .personal), as: made,
                                        routes: api.taskRouteFeatures)
        guard generation == targetGeneration else { return created }
        replace(created)
        return created
    }

    /// `notice`: closing it says what its Agent still runs, as the hub answers (#25811, `StillRunningNotice`).
    func update(id: String, title: String? = nil, notes: String? = nil, done: Bool? = nil, api injected: APIClient? = nil,
                notice: Bool = true) async throws -> TodoItem {
        let api = try requireClient(for: id, api: injected)
        let targetGeneration = generation
        let owner = byID[id]?.manager
        let domain: TodoDomain
        if let knownDomain = byID[id]?.domain {
            domain = knownDomain
        } else {
            domain = try await api.resolveTodoWriteDomain(id: id)
        }
        let reply = try await api.updateTodoReply(id: id, title: title, notes: notes, done: done, domain: domain)
        let res = stamped(reply.todo, as: owner, routes: api.taskRouteFeatures)
        if notice, done == true, let work = reply.stillRunning {
            StillRunningNotice.show(work, title: res.title, todoID: id, passed: StillRunningContext.passing, group: AppModel.shared.hub?.group ?? "")
        }
        guard generation == targetGeneration else { return res }
        replace(res)
        return res
    }

    /// Changes a todo's due date, reminder or priority (#1683).
    @discardableResult
    func updatePlan(id: String, _ change: APIClient.TodoPlanChange, api injected: APIClient? = nil) async throws -> TodoItem {
        let api = try requireClient(for: id, api: injected)
        let targetGeneration = generation
        let owner = byID[id]?.manager
        let domain: TodoDomain
        if let knownDomain = byID[id]?.domain {
            domain = knownDomain
        } else {
            domain = try await api.resolveTodoWriteDomain(id: id)
        }
        let res = try await stamped(api.updateTodoPlan(id: id, change, domain: domain), as: owner,
                                    routes: api.taskRouteFeatures)
        var resolved = res
        // The Core boundary rejects `due_date`, but a `due_at` edit rewrites both stored fields: a new moment replaces
        // the legacy day and `due_at: null` clears both. The narrow write receipt may omit the day, so fold that local
        // effect here; a priority-only patch (no `due` field) leaves both untouched. `remind_at` is independent.
        if domain == .task {
            switch change.due {
            case .some(.at(let at)):
                resolved.dueAt = at
                resolved.dueDate = nil
            case .some(.none):
                resolved.dueAt = nil
                resolved.dueDate = nil
            default:
                break
            }
        }
        guard generation == targetGeneration else { return resolved }
        replace(resolved)
        return resolved
    }

    private func optimisticPlanEdit(
        _ id: String,
        allowing predicate: (TodoItem) -> Bool = { _ in true },
        applyLocal: (inout TodoItem) -> Void,
        change: APIClient.TodoPlanChange,
        api: APIClient?
    ) -> Task<Bool, Never> {
        guard let before = todo(id: id), predicate(before) else { return Task { false } }
        let targetGeneration = generation
        // Optimistic, as toggleDone: a read already in flight cannot replace it.
        mutationRevision += 1
        var updated = todos
        if let idx = updated.firstIndex(where: { $0.id == id }) {
            applyLocal(&updated[idx])
            apply(updated)
        }
        return Task {
            guard generation == targetGeneration else { return false }
            do {
                try await updatePlan(id: id, change, api: api)
                return true
            } catch {
                putBack(before, generation: targetGeneration, error)
                return false
            }
        }
    }

    /// Moves a to-do to another due date (#2045: dragged on the calendar, or its "Change Due Date…"): drawn there at
    /// once, before the hub answers; a failed save puts it back and says why. The task ends with whether it was saved.
    /// A strict Core Task has no all-day `due_date`: a day drop becomes that day's last second (`due_at`, the same
    /// convention as Android, PR #49511), the only due field `/api/v1/tasks` accepts. A timed drop already carries
    /// `.at` and keeps its time. Personal rows and legacy hubs keep the day field.
    @discardableResult
    func reschedule(_ id: String, to due: APIClient.TodoPlanChange.Due, api: APIClient? = nil) -> Task<Bool, Never> {
        let effective = Self.taskSafeDue(due, todo: todo(id: id))
        return optimisticPlanEdit(id, applyLocal: { $0 = TodoCalendar.moved($0, to: effective) },
                           change: APIClient.TodoPlanChange(due: effective), api: api)
    }

    /// Map an all-day day key onto the last second of that day, the moment a strict Core Task can store. Take the next
    /// day's real start with `startOfDay` and subtract one second: on a zone where local midnight does not exist
    /// (`Asia/Beirut`, `America/Havana` on their spring-forward days), a key parsed at the skipped midnight and day
    /// arithmetic can land at 01:00, making the old result the next day's 00:59:59. Other domains and moment edits
    /// pass through unchanged.
    nonisolated static func taskSafeDue(_ due: APIClient.TodoPlanChange.Due, todo: TodoItem?,
                                        calendar: Calendar = .current) -> APIClient.TodoPlanChange.Due {
        guard let todo, todo.isStrictCoreTask,
              case .day(let key) = due, let day = TodosLogic.dayKeyDate(key, calendar: calendar),
              let nextDay = calendar.date(byAdding: .day, value: 1, to: day) else {
            return due
        }
        return .at(calendar.startOfDay(for: nextDay).addingTimeInterval(-1))
    }

    /// Files to-do `id` under a knowledge-base project (its slug, "" for none; the To-dos list's menu, #10465): drawn there
    /// at once, as `reschedule` moves a due date; a failed save puts it back and says why. The task ends with whether it
    /// was saved. Projects belong to Core Tasks only: a Personal row refuses before touching the row or the hub.
    @discardableResult
    func refile(_ id: String, project: String, api: APIClient? = nil) -> Task<Bool, Never> {
        optimisticPlanEdit(id, allowing: \.allowsProjectEdit,
                           applyLocal: { $0.project = project.isEmpty ? nil : project },
                           change: APIClient.TodoPlanChange(project: project), api: api)
    }

    /// Surfaces a failed explicit to-do write (`toggleDone`, `reschedule`, `refile`, `delete`): `AppModel.show`
    /// silences timeouts under `isQuiet` (intended for retried background reads), so a timed-out write that rolled
    /// back instead shows an explicit error toast.
    static func reportWriteFailure(_ error: Error,
                                   show: @MainActor (Error) -> Void = { AppModel.shared.show($0) },
                                   toast: @MainActor (Toast) -> Void = { AppModel.shared.toast = $0 }) {
        if error.isTimeout {
            let message = if let api = error as? APIError, api.userMessage != nil {
                api.localizedDescription
            } else {
                (error as? APIError)?.businessMessage
                    ?? String(localized: "The request timed out. Try again later.")
            }
            toast(Toast(message, style: .error))
            Haptics.error()
            return
        }
        show(error)
    }

    /// Reverts a single optimistic row edit without disturbing concurrent changes to other rows.
    private func revert(_ before: TodoItem, generation targetGeneration: Int) -> Bool {
        guard generation == targetGeneration else { return false }
        mutationRevision += 1
        var back = todos
        if let idx = back.firstIndex(where: { $0.id == before.id }) {
            back[idx] = before
            apply(back)
        }
        return true
    }

    /// A change drawn before the hub answered failed: the to-do back as it was (only it, so what else changed meanwhile
    /// stays), and why, felt as well as shown (offline has its own haptic, in `notDone`).
    private func putBack(_ before: TodoItem, generation targetGeneration: Int, _ error: Error) {
        guard revert(before, generation: targetGeneration) else { return }
        Self.reportWriteFailure(error)
    }

    /// `api` is the client to write through (tests pass a fake hub's); the app uses the current hub connection.
    /// Closes an open to-do or reopens a closed one. `done` says which when the row knows better than `doneAt`: a failed
    /// start waiting on the owner reads open and is closed for good (#3713, `TodoTriageLogic.checksAsOpen`).
    @discardableResult
    func toggleDone(_ todo: TodoItem, done: Bool? = nil, api: APIClient? = nil,
                    onFailure: (@MainActor (Error) -> Void)? = nil) -> Task<Bool, Never> {
        let targetGeneration = generation
        let newDone = done ?? !todo.isDone
        let before = byID[todo.id] ?? todo
        // Optimistic update; a read already in flight cannot replace it.
        mutationRevision += 1
        var updated = todos
        if let idx = updated.firstIndex(where: { $0.id == todo.id }) {
            updated[idx].doneAt = newDone ? Date() : nil
            updated[idx].startError = nil // closed by the owner, or reopened: no longer failed (the hub does the same)
            apply(updated)
        }
        return Task {
            guard generation == targetGeneration else { return false }
            do {
                _ = try await update(id: todo.id, done: newDone, api: api)
                return generation == targetGeneration
            } catch {
                // Revert only this to-do on failure so concurrent updates to other to-dos during a long confirmation
                // wait stay intact.
                guard revert(before, generation: targetGeneration) else { return false }
                if let onFailure { onFailure(error) } else { Self.reportWriteFailure(error) }
                return false
            }
        }
    }

    /// Marks a to-do seen (Got It, or opening it: #5707, docs/assistant/todo-status-sop.md "Seen") or, with `seen` false,
    /// takes the mark off (Undo). The list moves it at once (principle 7); the hub's mark takes the place of the local
    /// one, and a failure puts back the mark it had and throws. `after`: the moment that put it in Just finished, so the
    /// mark shown before the hub answers is not earlier than it on a clock behind the hub's. Only the mark is taken from
    /// the answer: the list's own fields (its ask) are not in it.
    func setSeen(id: String, _ seen: Bool, after: Date = .distantPast, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        let targetGeneration = generation
        let before = byID[id]?.seenAt
        markSeen(id, seen ? max(Date(), after) : nil)
        do {
            let res = try await api.setTodoSeen(id: id, seen: seen)
            guard generation == targetGeneration else { return }
            markSeen(id, res.seenAt)
        } catch {
            if generation == targetGeneration { markSeen(id, before) }
            throw error
        }
    }

    /// Sets to-do `id`'s seen mark in the list; a read already in flight cannot put the old one back.
    private func markSeen(_ id: String, _ at: Date?) {
        guard let idx = todos.firstIndex(where: { $0.id == id }) else { return }
        mutationRevision += 1
        var updated = todos
        updated[idx].seenAt = at
        apply(updated)
    }

    func delete(id: String, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        let targetGeneration = generation
        let domain: TodoDomain
        if let knownDomain = byID[id]?.domain {
            domain = knownDomain
        } else {
            domain = try await api.resolveTodoWriteDomain(id: id)
        }
        try await api.deleteTodo(id: id, domain: domain)
        guard generation == targetGeneration else { return }
        mutationRevision += 1
        var updated = todos
        updated.removeAll { $0.id == id }
        apply(updated)
    }

    private func validateSomedayDomain(id: String, on: Bool, domain: TodoDomain, api: APIClient) throws {
        let legacyRoutes = api.taskRouteFeatures.personalTodosRoute == .legacy
            || api.taskRouteFeatures.personalTodosRoute == .unknown
        if on {
            guard domain == .personal || legacyRoutes else { throw TodoDomainUnsupportedError(operation: "someday") }
        } else {
            guard domain == .personal || legacyRoutes || byID[id]?.hasActiveSomeday() == true else {
                throw TodoDomainUnsupportedError(operation: "someday")
            }
        }
    }

    /// Someday on to-do `id`, back on `until` (nil: on no set day); `clearSomeday` brings it back now (#10226,
    /// docs/assistant/todos.md "Restores and Someday"). Strict dual-domain Hubs allow new deferrals only on Personal
    /// rows; clearing an older Core deferral goes through the task Someday route, with the legacy route as fallback.
    func setSomeday(id: String, until: Date?, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        let domain = byID[id]?.domain ?? .personal
        try validateSomedayDomain(id: id, on: true, domain: domain, api: api)
        try await confirmed(id, api: api) { try await $0.setSomeday(id: id, until: until, domain: domain) }
    }

    func clearSomeday(id: String, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        let domain = byID[id]?.domain ?? .personal
        try validateSomedayDomain(id: id, on: false, domain: domain, api: api)
        let targetGeneration = generation
        let res = try await stamped(api.clearSomeday(id: id, domain: domain),
                                     as: byID[id]?.manager, routes: api.taskRouteFeatures)
        // The Core route answers a narrow Task receipt and Core list/detail reads omit `someday_until`, so the generic
        // merge keeps the legacy mark; the successful DELETE is authoritative for it and folds it locally (#34278).
        var resolved = res
        resolved.somedayUntil = nil
        guard generation == targetGeneration else { return }
        replace(resolved)
        await confirmWrite(api: api)
    }

    /// Applies a write's returned to-do immediately, then confirms it with the same list read as other confirmed writes.
    func applyConfirmed(_ result: TodoItem, api: APIClient) async throws {
        try await confirmed(result.id, api: api) { _ in result }
    }

    /// Restore on an inactive to-do: the hub's, so every device sees it (the app's own rules keep theirs on the device,
    /// `TodoRestores`, for hubs without `todo_view`).
    func restore(id: String, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        try await confirmed(id, api: api) { try await $0.restore(id: id) }
    }

    /// A write whose answer is the to-do: it takes the row's place (keeping the list's stamp), and the list is read again
    /// for the view, which the answer does not carry.
    private func confirmed(_ id: String, api: APIClient, _ write: (APIClient) async throws -> TodoItem) async throws {
        let targetGeneration = generation
        let res = try await stamped(write(api), as: byID[id]?.manager, routes: api.taskRouteFeatures)
        guard generation == targetGeneration else { return }
        replace(res)
        await confirmWrite(api: api)
    }

    /// One of the list's writes held on the device (`TodoOutbox`), sent with its op id through the to-do's own assistant
    /// (`manager`, its stamp when the list no longer has it; a new one's, the assistant it is made for). Its answer takes
    /// the row's place, and the list is read again for the view. Answers the new to-do's id for a create.
    /// `answered`: told as the hub answers, before the row is put in its place, with the new to-do's id and how many reads
    /// had begun: the outbox keeps it on disk as answered (never sent again), and lets it go once a later read lands.
    func write(_ write: TodoOutbox.Write, todo id: String, manager stamp: String?, opID: UUID,
               answered: @MainActor (TodoOutbox.Answer) -> Void = { _ in }, api injected: APIClient? = nil) async throws -> TodoWritten {
        let owner = byID[id]?.manager ?? stamp
        guard let api = (injected ?? AppModel.shared.api)?.manager(managers.naming(owner)) else {
            throw Self.notConnectedError()
        }
        let targetGeneration = generation
        var created: String?
        var delivered: String?
        let rowDomain: TodoDomain
        if let knownDomain = byID[id]?.domain {
            rowDomain = knownDomain
        } else if case .create(_, _, _, _, let project) = write {
            rowDomain = project?.isEmpty == false ? .task : .personal
        } else if case .answer = write {
            // The answer branch chooses the ask/accept route itself and never reads rowDomain; skip the detail
            // probe so a transient detail failure cannot block an answer whose POST was never sent yet.
            rowDomain = .personal
        } else {
            // An offline/outbox row missing from the list has no classification: read detail on an unknown
            // target first (as Android does); a failed read throws so the write stays not-sent.
            rowDomain = try await api.resolveTodoWriteDomain(id: id)
        }
        switch write {
        case .done(let done):
            let reply = try await api.setTodoDoneReply(id: id, done: done, opID: opID, domain: rowDomain)
            let res = stamped(reply.todo, as: owner, routes: api.taskRouteFeatures)
            answered(.init(read: readsBegun))
            guard generation == targetGeneration else { return TodoWritten(delivered: delivered) }
            replace(res)
            // closed while its Agent still runs something (#25811): say so, with View and Undo
            if done, let work = reply.stillRunning {
                StillRunningNotice.show(work, title: res.title, todoID: id, passed: false, group: AppModel.shared.hub?.group ?? "")
            }
        case .someday(let on):
            try validateSomedayDomain(id: id, on: on, domain: rowDomain, api: api)
            let res = try await stamped(on ? api.setSomeday(id: id, until: nil, opID: opID, domain: rowDomain)
                                           : api.clearSomeday(id: id, opID: opID, domain: rowDomain),
                                        as: owner, routes: api.taskRouteFeatures)
            answered(.init(read: readsBegun))
            guard generation == targetGeneration else { return TodoWritten(delivered: delivered) }
            replace(res)
        case .delete:
            do {
                try await api.deleteTodo(id: id, opID: opID, domain: rowDomain)
            } catch where TodoNotThere.deleted(error) {
                // Gone already (deleted on another device, or a repeat whose first answer was lost): what this one asked for.
            }
            answered(.init(read: readsBegun))
            guard generation == targetGeneration else { return TodoWritten(delivered: delivered) }
            mutationRevision += 1
            apply(todos.filter { $0.id != id })
        case .create(let title, let notes, let dueAt, let dueDate, let project):
            let createDomain: TodoDomain = (project?.isEmpty == false) ? .task : .personal
            let res = try await stamped(api.createTodo(title: title, notes: notes, dueAt: dueAt, dueDate: dueDate, project: project,
                                                       opID: opID, domain: createDomain), as: stamp,
                                        routes: api.taskRouteFeatures)
            // Before its row is put in: the one recount that follows sees the hub's row and no longer the drawn one.
            answered(.init(created: res.id, read: readsBegun))
            guard generation == targetGeneration else { return TodoWritten(created: res.id) }
            created = res.id
            replace(res)
        case .answer(let a):
            delivered = try await answer(a, todo: id, opID: opID, api: api)
            answered(.init(read: readsBegun))
            guard generation == targetGeneration else { return TodoWritten(delivered: delivered) }
        }
        await confirmWrite(api: api)
        return TodoWritten(created: created, delivered: delivered)
    }

    /// An answer to one of to-do `id`'s own asks (#10465; proposal 3.7): through the asks route while the hub lists
    /// `todo_asks`, else today's accept route (a decision, by its round) or retry route. A manager that reconnected at an
    /// older version answers the asks route 404 or 405 without the route's codes (`TodoAskRefusal.routeMissing`): today's
    /// routes then, which take no op id. A step's ask lifted onto its parent's row goes to the asks route on the parent,
    /// which names it, and to today's routes on the step itself. The view that shows it comes with the read after it.
    /// Returns the asks route's `delivered` (#25289): "pending" while the answer is recorded and on its way to the Agent,
    /// "none" when the supervisor has it instead; nil from today's routes, which say neither.
    @discardableResult
    private func answer(_ a: TodoOutbox.AskAnswer, todo id: String, opID: UUID, api: APIClient) async throws -> String? {
        if v1.features().asks, !a.ask.isEmpty {
            do {
                // What a closed task's Agent still runs comes back from the routes that close it (PATCH done, the
                // accept route), not from this one (#25811)
                return try await api.answerAsk(todo: id, ask: a.ask, a.body, opID: opID).delivered
            } catch where TodoAskRefusal.routeMissing(error) {}
        }
        let target = a.step ?? id
        if a.kind == OwnerAskKind.retry {
            _ = try await api.retryTodo(target)
            return nil
        }
        guard let round = a.round else {
            // No round to answer by (an ask from a newer manager the accept route cannot name): nothing went.
            throw APIError(status: 409, message: String(localized: "Already handled"), fields: ["code": TodoAskRefusal.stale])
        }
        let work = try await api.acceptTodo(target, askedAt: round, option: a.option, response: a.response,
                                            executionMode: a.executionMode, executionRevision: a.executionRevision)
        // it passed it while its Agent still runs something (#25811): the hub says so only then
        if let work {
            StillRunningNotice.show(work, title: byID[target]?.title ?? "", todoID: target, passed: true, group: AppModel.shared.hub?.group ?? "")
        }
        return nil
    }

    /// A fixed answer from the Needs You tray ("You Decide", …) to to-do `id`'s decision asked at `round`, which is not
    /// held: through the asks route with an op id of its own while the hub lists `todo_asks` and the view names the
    /// decision, else (or where the manager lacks the route) today's accept route.
    func respond(todo id: String, round: String, response: String, api injected: APIClient? = nil) async throws {
        let api = try requireClient(for: id, api: injected)
        let ask = askID(todo: id, round: round)
        if v1.features().asks, !ask.isEmpty {
            do {
                _ = try await api.answerAsk(todo: id, ask: ask, TodoAskAnswer(response: response), opID: UUID())
                return
            } catch where TodoAskRefusal.routeMissing(error) {}
        }
        try await api.acceptTodo(id, askedAt: round, response: response)
    }

    /// Where to-do `todo`'s decision asked at `round` takes an answer in the owner's own words (#24485): the decision
    /// its view lists, else its routed conversation, else (while the hub lists `todo_asks`) the round's own ask; nil:
    /// none, and Other… opens the to-do as before.
    func replyTarget(todo: TodoItem, round: String) -> DecisionReplies.Target? {
        DecisionReplies.target(viewAsk: askID(todo: todo.id, round: round), origin: todo.origin, round: round,
                               asks: v1.features().asks)
    }

    /// A decision answered in the owner's own words (#24485): through the asks route with `text`, or the routed
    /// conversation with its round, either with `opID`. True when it reached the Agent; false: recorded, and the
    /// to-do's supervisor passes it on (`delivered: none`).
    func answerInWords(todo id: String, round: String, _ target: DecisionReplies.Target, text: String, opID: UUID,
                       api injected: APIClient? = nil) async throws -> Bool {
        let api = try requireClient(for: id, api: injected)
        switch target {
        case .ask(let ask):
            return try await api.answerAsk(todo: id, ask: ask, TodoAskAnswer(text: text), opID: opID).delivered != "none"
        case .conversation(let conversation):
            _ = try await api.route(conversation: conversation, todoID: id, text: text, askedAt: round, opID: opID)
            return true
        }
    }

    /// `item` in its row's place, a new one first; a read already in flight cannot put the old one back.
    private func replace(_ item: TodoItem) {
        mutationRevision += 1
        var updated = todos
        if let idx = updated.firstIndex(where: { $0.id == item.id }) { updated[idx] = item } else { updated.insert(item, at: 0) }
        apply(updated)
    }

    private func setAgentLink(todoID: String, machineID: String, sessionID: String, linked: Bool, api injected: APIClient?) async throws {
        let api = try requireClient(for: todoID, api: injected)
        let targetGeneration = generation
        do {
            if linked {
                try await api.linkTodoAgent(todoID: todoID, machineID: machineID, sessionID: sessionID)
            } else {
                try await api.unlinkTodoAgent(todoID: todoID, machineID: machineID, sessionID: sessionID)
            }
        } catch {
            if generation == targetGeneration { await confirmWrite(api: api) }
            throw error
        }
        if generation == targetGeneration { await confirmWrite(api: api) }
    }

    func linkAgent(todoID: String, machineID: String, sessionID: String, api injected: APIClient? = nil) async throws {
        try await setAgentLink(todoID: todoID, machineID: machineID, sessionID: sessionID, linked: true, api: injected)
    }

    func unlinkAgent(todoID: String, machineID: String, sessionID: String, api injected: APIClient? = nil) async throws {
        try await setAgentLink(todoID: todoID, machineID: machineID, sessionID: sessionID, linked: false, api: injected)
    }

    /// Membership changes immediately; the hub then supplies the authoritative Agent attachments.
    @discardableResult
    func setSpace(todoID: String, space: TodoItem.Space, linked: Bool, api injected: APIClient? = nil) async throws -> Bool {
        guard !changingSpaces else { throw APIError(status: 409, message: String(localized: "Updating projects. Try again in a moment.")) }
        let api = try requireClient(for: todoID, api: injected)
        let targetGeneration = generation
        changingSpaces = true
        defer { if generation == targetGeneration { changingSpaces = false } }
        mutationRevision += 1
        let original = todos
        let via = "\(space.machineID)/\(space.space)"
        var optimistic = todos
        for index in optimistic.indices {
            guard linked || optimistic[index].id == todoID else { continue }
            optimistic[index].spaces?.removeAll { $0.machineID == space.machineID && $0.space == space.space }
            if !linked || optimistic[index].id != todoID {
                optimistic[index].agents.removeAll { $0.source == "space" && $0.via == via }
            }
            if linked && optimistic[index].id == todoID {
                optimistic[index].spaces = (optimistic[index].spaces ?? []) + [space]
            }
        }
        apply(optimistic)
        do {
            if linked {
                try await api.linkTodoSpace(todoID: todoID, machineID: space.machineID, space: space.space)
            } else {
                try await api.unlinkTodoSpace(todoID: todoID, machineID: space.machineID, space: space.space)
            }
            guard generation == targetGeneration else { return true }
            await confirmWrite(api: api)
            return true
        } catch {
            guard generation == targetGeneration else { throw error }
            mutationRevision += 1
            apply(original)
            if TodosLogic.isLegacySpacesRoute(error) {
                spacesSupported = false
                let upgrade = APIError(status: 404, message: String(localized: "This hub can't attach a whole group yet. Update the hub and try again."))
                self.error = upgrade.message
                throw upgrade
            }
            let message = error.shown
            self.error = message
            await confirmWrite(api: api)
            guard generation == targetGeneration else { throw error }
            self.error = message
            throw error
        }
    }

    func link(_ target: TodoLinkTarget, to todoID: String, api: APIClient? = nil) async throws {
        switch target {
        case .space(let project):
            try await setSpace(todoID: todoID, space: project, linked: true, api: api)
        case .agent(let machine, let session, _):
            try await linkAgent(todoID: todoID, machineID: machine, sessionID: session, api: api)
        }
    }

    func unlink(_ target: TodoLinkTarget, from todoID: String, api: APIClient? = nil) async throws {
        switch target {
        case .space(let project):
            try await setSpace(todoID: todoID, space: project, linked: false, api: api)
        case .agent(let machine, let session, _):
            try await unlinkAgent(todoID: todoID, machineID: machine, sessionID: session, api: api)
        }
    }

    /// Creation failure throws; a later link failure returns a message that preserves the created todo.
    func createAndLink(title: String, target: TodoLinkTarget, owner: Owner = .current, api: APIClient? = nil) async throws -> String? {
        if target.isSpace && changingSpaces {
            throw APIError(status: 409, message: String(localized: "Updating projects. Try again in a moment."))
        }
        let targetGeneration = generation
        let created = try await create(title: title, owner: owner, api: api)
        guard generation == targetGeneration else { return nil }
        do {
            try await link(target, to: created.id, api: api)
            return nil
        } catch {
            return TodosLogic.createdLinkFailure(error, isSpace: target.isSpace)
        }
    }
}
