import Foundation
import PersonaWire

// MARK: Assistant schedule, saved places, memory & grants

nonisolated extension APIClient {
    // MARK: Assistant schedule, memory (docs/assistant/assistant.md)

    /// Something the assistant does on its own (docs/assistant/assistant.md「Scheduled tasks」): once (a follow-up it scheduled), every
    /// day at a time (a morning briefing), every N minutes (a patrol), or on a cron expression (hubs with task_cron). Runs go into the conversation it came from, else into the
    /// task's own one (the first run starts it, the next ones continue it), with its own launcher / permission mode /
    /// effort (nil = the assistant's defaults); pushed when done.
    struct ScheduledTask: Codable, Identifiable, Hashable, Sendable {
        enum Repeat: String, Codable, Sendable, CaseIterable { case once, daily, interval, cron }
        var id: String
        var title: String
        var prompt: String
        var repeats: Repeat
        var at: Date?             // once: when; interval: the next run
        var time: String          // daily: "HH:MM" in the phone's time zone
        var weekdays: [Int]       // daily: 1 = Monday … 7 = Sunday; empty = every day
        var everyMinutes: Int     // interval
        /// cron: "minute hour day-of-month month day-of-week" (or @daily…) in the user's time zone; sent back as it is, so the
        /// hub keeps it (the app shows it, the web edits it).
        var cron: String = ""
        var cronText: String?     // read-only: the expression in words in the app's language, nil when the hub has none
        var nextRuns: [Date] = [] // read-only: a cron task's next runs
        var enabled: Bool
        var machineID: String?
        var sessionID: String?    // the conversation it came from, runs go into it; nil = the task's own one
        var runMachineID: String? // read-only: the task's own conversation; nil = the next run starts one
        var runSessionID: String?
        var launcher: String?
        var permissionMode: String?
        var effort: String?
        var includesModelSettings = true
        /// Whether `encode(to:)` writes `push`. On PUT, editors and models set this to `false` when `push` is
        /// unchanged from the hub's saved task so existing tasks keep their stored setting untouched.
        var includesPush = true
        /// Push When Done (hubs with the task_push feature, docs/assistant/assistant.md「Push after running」): nil or "" every run's answer is pushed,
        /// "asked" only what a run sends with notify_user. Such a task always runs in its own conversation.
        /// Newly created recurring tasks default to "asked" and always send `push` explicitly on POST (including "" for Every Run);
        /// new one-offs omit "" on POST, and PUT sends `push` only when changed.
        var push: String?
        /// When Done, Put It in the Inbox (hubs with the task_inbox feature, docs/assistant/assistant.md「Put it in the Inbox when done」): nil or ""
        /// nothing, "worthy" a row only when a run finds something worth a look, "every" a row after every run. Independent of `push`.
        /// Sent only when set: a hub keeps it when left out, and an older hub never gets it.
        var inbox: String?
        var createdBy: String?    // "assistant": Persona set it up from a conversation
        var lastRun: Date?        // read-only, set by the hub
        var lastSessionID: String?
        var lastStatus: String?   // of the last run: ok / failed / skipped
        var lastPhase: String?    // read-only execution phase: accepted / running / unconfirmed / succeeded / failed / skipped
        var lastPhaseAt: Date?    // read-only timestamp of lastPhase while a run is unresolved
        var lastError: String?
        var nextRun: Date?
        /// Raw RFC3339 timestamp string for `next_run` preserving fractional seconds verbatim for `POST .../skip-next`
        /// compare-and-write (`server/internal/assistant/schedule/schedule_skip_next.go:129-131`, P0-6 #1).
        var nextRunRaw: String? = nil
        /// Whether the next scheduled run can be skipped (`can_skip_next`, matching Web `lib/routines.ts`).
        var canSkipNext: Bool? = nil
        /// ISO timestamp of the currently skipped next run (`skip_next_at`), if scheduled to skip.
        var skipNextAt: String? = nil
        /// Cancellation token for an active skip-next (`skip_next_token`).
        var skipNextToken: String? = nil
        /// Optional user tags on a scheduled task (`tags`), backward-compatible with older hubs.
        var tags: [String]? = nil
        /// Read-only (#8045): the kinds of task this task's own runs start without the plan card. Only the owner adds to it,
        /// on one of its runs' cards; the editor shows it and removes kinds (`revokeStartGrant`), and never sends it.
        var startGrant: StartGrant?
        enum CodingKeys: String, CodingKey {
            case id, title, prompt, at, time, weekdays, enabled, launcher, effort, push, inbox, startGrant = "start_grant"
            case repeats = "repeat", everyMinutes = "every_minutes", machineID = "machine_id", sessionID = "session_id"
            case permissionMode = "permission_mode", createdBy = "created_by"
            case lastRun = "last_run", lastSessionID = "last_session_id", nextRun = "next_run"
            case lastStatus = "last_status", lastPhase = "last_phase", lastPhaseAt = "last_phase_at", lastError = "last_error"
            case runMachineID = "run_machine_id", runSessionID = "run_session_id"
            case cron, cronText = "cron_text", nextRuns = "next_runs"
            case canSkipNext = "can_skip_next", skipNextAt = "skip_next_at", skipNextToken = "skip_next_token", tags
        }
        /// Push When Done is Only Its Alerts: a run's answer is not pushed, only what it sends with notify_user.
        var pushesOnlyAsked: Bool { push == Self.pushAsked }
        static let pushAsked = "asked"
        /// Default push mode for a newly created task: recurring tasks (daily, interval, cron) push only what a run
        /// sends with notify_user ("asked"), while one-shot follow-ups keep pushing every run ("").
        static func defaultNewTaskPush(for repeats: Repeat) -> String {
            repeats == .once ? "" : pushAsked
        }
        /// The hub feature that says it takes `push`; without it the editor leaves the setting out.
        static let pushFeature = "task_push"
        /// The hub feature that says it takes `inbox`; without it the editor leaves the setting out.
        static let inboxFeature = "task_inbox"
        /// The hub feature that says it takes `repeat: "cron"` authoring and `GET /api/v1/assistant/tasks/cron`.
        static let cronFeature = "task_cron"
        static let inboxWorthy = "worthy", inboxEvery = "every"
        /// Where the next run goes when the task isn't continuing the conversation it came from.
        var ownConversation: SessionKey? {
            guard let m = runMachineID, !m.isEmpty, let s = runSessionID, !s.isEmpty else { return nil }
            return SessionKey(machineID: m, sessionID: s)
        }
        /// The explicitly identified source conversation this task came from, when both machine and session IDs are present.
        var originConversation: SessionKey? {
            guard let m = machineID, !m.isEmpty, let s = sessionID, !s.isEmpty else { return nil }
            return SessionKey(machineID: m, sessionID: s)
        }
        /// Timestamp of the latest run summary; prefers `last_phase_at` while a run is unresolved.
        var effectiveLastRunAt: Date? { lastPhaseAt ?? lastRun }
        /// Resolved execution phase of the latest run summary (`last_phase` / `last_status`).
        var resolvedLastPhase: ScheduledRunPhase {
            ScheduledRunPhase.resolve(phase: lastPhase, status: lastStatus)
        }
        init(id: String = "", title: String, prompt: String, repeats: Repeat = .daily, at: Date? = nil, time: String = "09:00",
             weekdays: [Int] = [], everyMinutes: Int = 30, enabled: Bool = true, push: String? = nil) {
            self.id = id; self.title = title; self.prompt = prompt; self.repeats = repeats; self.at = at; self.time = time
            self.weekdays = weekdays; self.everyMinutes = everyMinutes; self.enabled = enabled
            self.push = push ?? (id.isEmpty && repeats != .once ? Self.pushAsked : nil)
        }
        init(from d: Decoder) throws {
            let c = try d.container(keyedBy: CodingKeys.self)
            func text(_ k: CodingKeys) -> String? { (try? c.decodeIfPresent(String.self, forKey: k)).flatMap { $0?.isEmpty == false ? $0 : nil } }
            func date(_ k: CodingKeys) -> Date? { (try? c.decodeIfPresent(Date.self, forKey: k)).flatMap { $0?.realDate } }
            id = try c.decode(String.self, forKey: .id)
            title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
            prompt = try c.decode(String.self, forKey: .prompt)
            repeats = text(.repeats).flatMap(Repeat.init(rawValue:)) ?? .once
            at = date(.at)
            time = text(.time) ?? "09:00"
            weekdays = try c.decodeIfPresent([Int].self, forKey: .weekdays) ?? []
            everyMinutes = try c.decodeIfPresent(Int.self, forKey: .everyMinutes) ?? 0
            cron = text(.cron) ?? ""
            cronText = text(.cronText)
            nextRuns = ((try? c.decodeIfPresent([Date].self, forKey: .nextRuns)) ?? nil)?.compactMap(\.realDate) ?? []
            enabled = try c.decodeIfPresent(Bool.self, forKey: .enabled) ?? false
            machineID = text(.machineID); sessionID = text(.sessionID)
            launcher = text(.launcher); permissionMode = text(.permissionMode); effort = text(.effort)
            createdBy = text(.createdBy)
            push = text(.push)
            inbox = text(.inbox)
            lastRun = date(.lastRun); lastSessionID = text(.lastSessionID); lastStatus = text(.lastStatus)
            lastPhase = text(.lastPhase); lastPhaseAt = date(.lastPhaseAt); lastError = text(.lastError)
            nextRun = date(.nextRun)
            nextRunRaw = text(.nextRun)
            canSkipNext = try? c.decodeIfPresent(Bool.self, forKey: .canSkipNext)
            skipNextAt = text(.skipNextAt)
            skipNextToken = text(.skipNextToken)
            tags = try? c.decodeIfPresent([String].self, forKey: .tags)
            runMachineID = text(.runMachineID); runSessionID = text(.runSessionID)
            startGrant = (try? c.decodeIfPresent(StartGrant.self, forKey: .startGrant)) ?? nil
        }
        func encode(to e: Encoder) throws { // only what the user edits; "" = the default
            var c = e.container(keyedBy: CodingKeys.self)
            try c.encode(id, forKey: .id); try c.encode(title, forKey: .title); try c.encode(prompt, forKey: .prompt)
            try c.encode(repeats, forKey: .repeats); try c.encodeIfPresent(at, forKey: .at)
            try c.encode(time, forKey: .time); try c.encode(weekdays, forKey: .weekdays); try c.encode(everyMinutes, forKey: .everyMinutes)
            if !cron.isEmpty { try c.encode(cron, forKey: .cron) } // only a cron task has one: an older hub never gets it
            try c.encode(enabled, forKey: .enabled); try c.encode(sessionID ?? "", forKey: .sessionID)
            try c.encode(permissionMode ?? "", forKey: .permissionMode)
            if includesPush {
                if id.isEmpty {
                    // Creating (POST): recurring tasks always send push explicitly (including "" for Every Run so it
                    // overrides the hub's "asked" default); one-offs omit "" and send push only when set to "asked".
                    if repeats != .once {
                        try c.encode(push ?? "", forKey: .push)
                    } else if let push, !push.isEmpty {
                        try c.encode(push, forKey: .push)
                    }
                } else {
                    try c.encodeIfPresent(push, forKey: .push)
                }
            }
            try c.encodeIfPresent(inbox, forKey: .inbox)
            if let tags {
                try c.encode(tags, forKey: .tags)
            }
            if includesModelSettings {
                try c.encode(launcher ?? "", forKey: .launcher)
                try c.encode(effort ?? "", forKey: .effort)
            }
        }
    }
    /// A scheduled task's own start grant (#8045): the kinds of task its runs start without the plan card, each a trust key
    /// ("machine|folder|read" or "…|edit", as Auto-Start Tasks' kinds), read into `kinds` once, as it is decoded.
    struct StartGrant: Decodable, Hashable, Sendable {
        /// One kind as the page names it: the computer, the folder (it covers the folders under it), whether the tasks only
        /// read. A key whose computer and folder can't be told apart (one of them holds "|") keeps it whole as the folder.
        struct Kind: Hashable, Sendable {
            var key: String
            var machine: String
            var folder: String
            var readonly: Bool

            init(key: String) {
                self.key = key
                let parts = key.components(separatedBy: "|")
                let mode = parts.count > 1 ? parts[parts.count - 1] : ""
                readonly = mode == "read"
                if parts.count == 3, mode == "read" || mode == "edit" {
                    machine = parts[0]; folder = parts[1]
                } else {
                    machine = ""
                    folder = mode == "read" || mode == "edit" ? parts.dropLast().joined(separator: "|") : key
                }
            }
        }
        var kinds: [Kind]
        var grantedAt: Date?
        enum CodingKeys: String, CodingKey { case kinds, grantedAt = "granted_at" }

        init(keys: [String], grantedAt: Date? = nil) {
            kinds = keys.filter { !$0.isEmpty }.map(Kind.init(key:))
            self.grantedAt = grantedAt
        }
        init(from d: Decoder) throws {
            let c = try d.container(keyedBy: CodingKeys.self)
            self.init(keys: (try? c.decodeIfPresent([String].self, forKey: .kinds)) ?? [],
                      grantedAt: (try? c.decodeIfPresent(Date.self, forKey: .grantedAt)) ?? nil)
        }
    }
    struct TasksBody: Decodable { var tasks: [ScheduledTask] }
    struct TaskBody: Codable { var task: ScheduledTask }
    func scheduledTasks() async throws -> [ScheduledTask] { try await get("/api/v1/assistant/tasks", as: TasksBody.self).tasks }
    /// Creates `t` (no id yet) or saves the user's changes to it; returns it as the hub has it.
    func saveTask(_ t: ScheduledTask, includesModelSettings: Bool = true) async throws -> ScheduledTask {
        var t = t
        t.includesModelSettings = includesModelSettings
        let reply: TaskBody = t.id.isEmpty
            ? try await post("/api/v1/assistant/tasks", body: t)
            : try await put("/api/v1/assistant/tasks/\(t.id)", body: t)
        return reply.task
    }
    func deleteTask(_ id: String) async throws { try await delete("/api/v1/assistant/tasks/\(id)") }

    /// Skips the next scheduled run of a routine (`POST /api/v1/assistant/tasks/{id}/skip-next`, matching Web `Routines.tsx`).
    func skipNextTask(_ id: String, at: String) async throws -> ScheduledTask {
        struct Body: Encodable { var at: String }
        return try await post("/api/v1/assistant/tasks/\(Self.kbID(id))/skip-next", body: Body(at: at), as: TaskBody.self).task
    }

    /// Cancels a pending skip-next on a routine (`DELETE /api/v1/assistant/tasks/{id}/skip-next?at=...&token=...`).
    func cancelSkipNextTask(_ id: String, at: String, token: String) async throws -> ScheduledTask {
        try await delete("/api/v1/assistant/tasks/\(Self.kbID(id))/skip-next", query: ["at": at, "token": token], as: TaskBody.self).task
    }

    /// Hot-swaps the active role of a running role-orchestration pipeline (`POST /api/v1/tasks/{id}/pipeline/hot-swap`,
    /// falling back to the legacy `/todos/{id}/pipeline/hot-swap` twin only via `TaskRouteFallback.twinWrite`).
    func hotSwapRolePipeline(todoID: String, manager: String?, role: String, reason: String? = nil,
                             expectedRevision: Int? = nil, idempotencyKey: String? = nil) async throws {
        struct Body: Encodable {
            let role: String
            let reason: String?
            let expected_revision: Int?
            let idempotency_key: String?
        }
        let payload = Body(role: role, reason: reason, expected_revision: expectedRevision, idempotency_key: idempotencyKey)
        try await pipelineWrite(todoID: todoID, manager: manager, tail: "hot-swap", payload: payload)
    }

    /// Applies one server-recommended recovery action (`POST /api/v1/tasks/{id}/pipeline/recover`, with the legacy
    /// `/todos/{id}/pipeline/recover` twin), carrying the optimistic revision and idempotency key when known.
    func recoverRolePipeline(todoID: String, manager: String?, action: RolePipelineRecoveryKind,
                             expectedRevision: Int? = nil, idempotencyKey: String? = nil, note: String? = nil) async throws {
        struct Body: Encodable {
            let action: String
            let expected_revision: Int?
            let idempotency_key: String?
            let note: String?
        }
        let payload = Body(action: action.rawValue, expected_revision: expectedRevision, idempotency_key: idempotencyKey, note: note)
        try await pipelineWrite(todoID: todoID, manager: manager, tail: "recover", payload: payload)
    }

    /// Cancels a pipeline (`POST /api/v1/tasks/{id}/pipeline/cancel`, with the legacy twin).
    func cancelRolePipeline(todoID: String, manager: String?, expectedRevision: Int? = nil, idempotencyKey: String? = nil) async throws {
        struct Body: Encodable {
            let expected_revision: Int?
            let idempotency_key: String?
        }
        let payload = Body(expected_revision: expectedRevision, idempotency_key: idempotencyKey)
        try await pipelineWrite(todoID: todoID, manager: manager, tail: "cancel", payload: payload)
    }

    /// Continues a blocked pipeline whose rework budget ran out (`POST /api/v1/tasks/{id}/pipeline/resume`, with the legacy twin).
    func resumeRolePipeline(todoID: String, manager: String?) async throws {
        struct Body: Encodable {}
        try await pipelineWrite(todoID: todoID, manager: manager, tail: "resume", payload: Body())
    }

    private func pipelineWrite<Body: Encodable>(todoID: String, manager: String?, tail: String, payload: Body) async throws {
        let encoded = HubPath.segment(todoID)
        let extra = manager.flatMap { $0.isEmpty ? nil : [Self.managerHeader: $0] } ?? [:]
        _ = try await TaskRouteFallback.twinWrite(canonical: taskWriteCanonical) {
            try await self.request("POST", "/api/v1/tasks/\(encoded)/pipeline/\(tail)", body: payload, extraHeaders: extra)
        } legacy: {
            try await self.request("POST", "/api/v1/todos/\(encoded)/pipeline/\(tail)", body: payload, extraHeaders: extra)
        }
    }
    /// Stops one kind (a trust key) from starting without asking in task `id`'s runs (#8045); returns the task as the hub
    /// then has it.
    func revokeStartGrant(task id: String, kind: String) async throws -> ScheduledTask {
        try await delete("/api/v1/assistant/tasks/\(TodosLogic.pathComponent(id))/start-grant", body: ["kind": kind], as: TaskBody.self).task
    }

    /// A saved place (Settings › Assistant › Saved Places, #1598): what a reminder by place goes off at when the user says
    /// "home" or "the office". The hub keeps them; the assistant reads them (`list_places`).
    struct SavedPlace: Codable, Identifiable, Hashable, Sendable {
        /// The reminder's circle: 150 m by default, 100–2000 m (the hub and `PlaceTrigger` clamp to the same).
        static let defaultRadius = 150
        static let radiusRange = 100...2000

        var id: String = ""          // "" until the hub has it
        var name: String = ""
        var address: String = ""
        var latitude: Double = 0
        var longitude: Double = 0
        var radiusMeters: Int = SavedPlace.defaultRadius
        enum CodingKeys: String, CodingKey { case id, name, address, latitude, longitude, radiusMeters = "radius_meters" }

        init(id: String = "", name: String = "", address: String = "", latitude: Double = 0, longitude: Double = 0,
             radiusMeters: Int = SavedPlace.defaultRadius) {
            self.id = id; self.name = name; self.address = address
            self.latitude = latitude; self.longitude = longitude; self.radiusMeters = radiusMeters
        }
        init(from d: Decoder) throws {
            let c = try d.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            name = try c.decode(String.self, forKey: .name)
            address = try c.decodeIfPresent(String.self, forKey: .address) ?? ""
            latitude = try c.decode(Double.self, forKey: .latitude)
            longitude = try c.decode(Double.self, forKey: .longitude)
            radiusMeters = try c.decodeIfPresent(Int.self, forKey: .radiusMeters) ?? SavedPlace.defaultRadius
        }
    }
    struct PlacesBody: Decodable { var places: [SavedPlace] }
    struct PlaceBody: Decodable { var place: SavedPlace }
    func savedPlaces() async throws -> [SavedPlace] { try await get("/api/v1/assistant/places", as: PlacesBody.self).places }
    /// Adds `p` (no id yet) or saves the user's changes to it; returns it as the hub has it.
    func savePlace(_ p: SavedPlace) async throws -> SavedPlace {
        let reply: PlaceBody = p.id.isEmpty
            ? try await post("/api/v1/assistant/places", body: p)
            : try await put("/api/v1/assistant/places/\(p.id)", body: p)
        return reply.place
    }
    func deletePlace(_ id: String) async throws { try await delete("/api/v1/assistant/places/\(id)") }
    struct TaskRun: Decodable {
        var sessionID: String
        var machineID: String
        enum CodingKeys: String, CodingKey { case sessionID = "session_id", machineID = "machine_id" }
    }
    /// New Chat Next Time: the task's next run starts a new conversation of its own (the old one stays in Chat).
    func freshTaskConversation(_ id: String) async throws -> ScheduledTask {
        try await post("/api/v1/assistant/tasks/\(id)/fresh", body: [String: String](), as: TaskBody.self).task
    }
    /// Runs a task now instead of at its time; returns the conversation it went to.
    func runTask(_ id: String) async throws -> SessionKey {
        let r = try await post("/api/v1/assistant/tasks/\(id)/run", body: [String: String](), timeout: 130, as: TaskRun.self)
        return SessionKey(group: group, machineID: r.machineID, sessionID: r.sessionID)
    }

    /// One entry of the schedule's history: a routine or follow-up that ran, failed to start, was skipped, or is in progress.
    struct ScheduleRun: Decodable, Identifiable, Hashable, Sendable {
        /// Where tapping a run opens: its execution chat (`isSource == false`) or its explicitly identified source chat.
        struct ChatTarget: Equatable, Hashable, Sendable {
            var key: SessionKey
            var isSource: Bool
        }

        var id: String
        var kind: String          // routine / followup
        var refID: String
        var title: String
        var due: Date
        var at: Date
        var status: String        // ok / failed / skipped
        var error: String?
        var manual: Bool?
        var machineID: String?
        var sessionID: String?
        var phase: String?
        var deliveryUnknown: Bool?
        var originMachineID: String?
        var originSessionID: String?
        var ownerSkipped: Bool?
        var quiet: Bool?
        var summary: String?

        enum CodingKeys: String, CodingKey {
            case id, kind, title, due, at, status, error, manual, phase, quiet, summary
            case refID = "ref_id", machineID = "machine_id", sessionID = "session_id"
            case deliveryUnknown = "delivery_unknown"
            case originMachineID = "origin_machine_id", originSessionID = "origin_session_id"
            case ownerSkipped = "owner_skipped"
        }

        init(id: String, kind: String, refID: String, title: String, due: Date, at: Date, status: String,
             error: String? = nil, manual: Bool? = nil, machineID: String? = nil, sessionID: String? = nil,
             phase: String? = nil, deliveryUnknown: Bool? = nil, originMachineID: String? = nil,
             originSessionID: String? = nil, ownerSkipped: Bool? = nil, quiet: Bool? = nil, summary: String? = nil) {
            self.id = id
            self.kind = kind
            self.refID = refID
            self.title = title
            self.due = due
            self.at = at
            self.status = status
            self.error = error
            self.manual = manual
            self.machineID = machineID
            self.sessionID = sessionID
            self.phase = phase
            self.deliveryUnknown = deliveryUnknown
            self.originMachineID = originMachineID
            self.originSessionID = originSessionID
            self.ownerSkipped = ownerSkipped
            self.quiet = quiet
            self.summary = summary
        }

        /// Resolved execution phase; unknown future wire phases map to `.unknown`, never `.succeeded`.
        var resolvedPhase: ScheduledRunPhase {
            ScheduledRunPhase.resolve(phase: phase, status: status, deliveryUnknown: deliveryUnknown == true, quiet: quiet == true)
        }

        /// The recorded execution chat of this run, when both machine and session IDs are present.
        var key: SessionKey? {
            guard let machineID, !machineID.isEmpty, let sessionID, !sessionID.isEmpty else { return nil }
            return SessionKey(machineID: machineID, sessionID: sessionID)
        }

        /// Execution chat when recorded, otherwise the explicitly identified source chat (`origin_machine_id` + `origin_session_id`).
        /// Never guesses a machine ID for a source chat link.
        func chatTarget(fallbackMachine: String? = nil) -> ChatTarget? {
            if let sid = sessionID?.trimmingCharacters(in: .whitespacesAndNewlines), !sid.isEmpty {
                let mid = machineID?.trimmingCharacters(in: .whitespacesAndNewlines)
                let fallback = fallbackMachine?.trimmingCharacters(in: .whitespacesAndNewlines)
                guard let resolvedMachine = (mid?.isEmpty == false ? mid : nil) ?? (fallback?.isEmpty == false ? fallback : nil) else {
                    return nil
                }
                return ChatTarget(key: SessionKey(machineID: resolvedMachine, sessionID: sid), isSource: false)
            }
            guard let origSession = originSessionID?.trimmingCharacters(in: .whitespacesAndNewlines), !origSession.isEmpty,
                  let origMachine = originMachineID?.trimmingCharacters(in: .whitespacesAndNewlines), !origMachine.isEmpty else {
                return nil
            }
            return ChatTarget(key: SessionKey(machineID: origMachine, sessionID: origSession), isSource: true)
        }
    }
    struct RunsBody: Decodable {
        var runs: [ScheduleRun]
        var runStates: [ScheduleRun]?

        enum CodingKeys: String, CodingKey {
            case runs
            case runStates = "run_states"
        }

        init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            runs = try c.decodeIfPresent([ScheduleRun].self, forKey: .runs) ?? []
            runStates = try c.decodeIfPresent([ScheduleRun].self, forKey: .runStates)
        }

        /// Complete run list (newest first): prefers `run_states` when present, falling back to legacy `runs` on older hubs.
        var effectiveRuns: [ScheduleRun] { runStates ?? runs }
    }
    /// Newest first; `ref` limits it to one routine or follow-up.
    func scheduleRuns(ref: String? = nil) async throws -> [ScheduleRun] {
        try await get("/api/v1/assistant/runs", query: ["ref": ref ?? ""], as: RunsBody.self).effectiveRuns
    }

    /// One file of the assistant's memory (Claude Code auto-memory): frontmatter (name / description / type) + body.
    /// MEMORY.md is the index the assistant keeps itself.
    struct MemoryFile: Decodable, Identifiable, Hashable, Sendable {
        var name: String
        var content: String
        var updatedAt: Date?
        var card: MemoryCard?
        var id: String { name }
        enum CodingKeys: String, CodingKey { case name, content, card; case updatedAt = "updated_at" }
    }
    struct MemoryCard: Decodable, Hashable, Sendable {
        var title: String
        var category: String?
        var description: String?
        var body: String
        var revision: String?
        var editMetadata: Bool?
        enum CodingKeys: String, CodingKey {
            case title, category, description, body, revision
            case editMetadata = "edit_metadata"
        }
    }
    struct MemoryEdit: Encodable, Equatable, Sendable {
        var revision: String
        var title: String?
        var category: String?
        var body: String?
    }
    struct MemoryBody: Decodable { var files: [MemoryFile] }
    /// One report in the health space's reports/ (docs/assistant/health.md「Checkup reports」): an original, its record, or both.
    struct HealthReport: Decodable, Identifiable, Hashable, Sendable {
        var name: String
        var title: String
        var path: String?
        var recordPath: String?
        var size: Int64
        var modifiedAt: Date?
        var id: String { name }
        enum CodingKeys: String, CodingKey { case name, title, path, size; case recordPath = "record_path", modifiedAt = "modified_at" }
    }
    struct HealthReportsBody: Decodable { var reports: [HealthReport] }
    func healthReports(machine: String) async throws -> [HealthReport] {
        try await get("/api/v1/machines/\(machine)/health/reports", as: HealthReportsBody.self).reports
    }
    /// `name` is a file name: anything may be in it, so it is escaped here (`encodedPath` leaves a path with escapes alone).
    func deleteHealthReport(name: String, machine: String) async throws {
        let escaped = HubPath.segment(name)
        try await delete("/api/v1/machines/\(machine)/health/reports/\(escaped)")
    }
    /// One "always allow" remembered for an assistant conversation (docs/assistant/assistant.md「Always allow in this session」). The
    /// hub keeps a hash of what was allowed and the tool's name, so the exact command or folder can't be shown.
    struct AlwaysGrant: Decodable, Identifiable, Hashable, Sendable {
        var keyHash: String
        var toolName: String
        var createdAt: Date?
        var id: String { keyHash }
        enum CodingKeys: String, CodingKey { case keyHash = "key_hash", toolName = "tool_name", createdAt = "created_at" }
    }
    struct AlwaysGrantsBody: Decodable { var grants: [AlwaysGrant] }
    struct AlwaysRevoked: Decodable { var restartRequired: Bool?; enum CodingKeys: String, CodingKey { case restartRequired = "restart_required" } }
    private func alwaysPath(_ conversation: String) -> String {
        let escaped = HubPath.segment(conversation)
        return "/api/v1/assistant/conversations/\(escaped)/always"
    }
    func alwaysGrants(conversation: String) async throws -> [AlwaysGrant] {
        try await get(alwaysPath(conversation), as: AlwaysGrantsBody.self).grants
    }
    /// Whether the conversation still has to be restarted: the grant is gone, but the running process could not be reset.
    func revokeAlwaysGrant(hash: String, conversation: String) async throws -> Bool {
        try await delete(alwaysPath(conversation) + "/\(hash)", as: AlwaysRevoked.self).restartRequired ?? false
    }
    /// `space`: nil for the assistant's own memory, `Session.healthSpace` for the health space's (docs/assistant/health.md).
    func assistantMemory(space: String? = nil, cards: Bool = false) async throws -> [MemoryFile] {
        var query = ["space": space ?? ""]
        if cards { query["view"] = "cards" }
        return try await get("/api/v1/assistant/memory", query: query, as: MemoryBody.self).files
    }
    func editMemory(name: String, edit: MemoryEdit, space: String? = nil) async throws -> MemoryFile {
        try await patch("/api/v1/assistant/memory/\(name)", query: ["space": space ?? ""], body: edit)
    }
    func deleteMemory(name: String, space: String? = nil) async throws {
        try await delete("/api/v1/assistant/memory/\(name)", query: ["space": space ?? ""])
    }
}

/// Closed-set execution phase of a scheduled run (`server/internal/assistantwire/schedule_phase.go`).
///
/// Unknown future wire phases decode to `.unknown(wire)` and are always treated as unresolved/unconfirmed,
/// never misclassified as `.succeeded`.
nonisolated enum ScheduledRunPhase: Hashable, Sendable {
    case accepted
    case running
    case unconfirmed
    case succeeded
    case failed
    case skipped
    /// Legacy hub `status: "ok"` record without a phase (receipt and completion were indistinguishable).
    case legacyRan
    /// Future phase string not yet understood by this client; always unresolved, never success.
    case unknown(String)

    /// True only when the server confirmed execution completed.
    var isConfirmedSuccess: Bool { self == .succeeded }

    /// True only when execution definitely failed (never true for unconfirmed or unknown phases).
    var isDefiniteFailure: Bool { self == .failed }

    /// True when execution is acknowledged, underway, or its outcome has not been confirmed.
    var isUnresolved: Bool {
        switch self {
        case .accepted, .running, .unconfirmed, .unknown: true
        case .succeeded, .failed, .skipped, .legacyRan: false
        }
    }

    /// True when the outcome is unconfirmed or an unknown future phase (never auto-resent, never shown as success).
    var isUncertain: Bool {
        switch self {
        case .unconfirmed, .unknown: true
        case .accepted, .running, .succeeded, .failed, .skipped, .legacyRan: false
        }
    }

    /// Classifies a scheduled run or task summary from wire fields, matching server & Android & Web:
    /// - `deliveryUnknown == true` is always `.unconfirmed`, even if legacy `status` is `"failed"` or `"ok"`.
    /// - Known `phase` wire values map 1:1.
    /// - Unknown non-blank `phase` strings map to `.unknown(normalized)` (unresolved, never `.succeeded`).
    /// - Absent/blank `phase` falls back to legacy `status`: `"failed"` -> `.failed`, `"skipped"` -> `.skipped`,
    ///   `"ok"` -> `.succeeded` when `quiet == true` else `.legacyRan`, anything else -> `.unconfirmed`.
    static func resolve(
        phase: String?,
        status: String?,
        deliveryUnknown: Bool = false,
        quiet: Bool = false
    ) -> ScheduledRunPhase {
        if deliveryUnknown { return .unconfirmed }
        if let normalized = phase?.trimmingCharacters(in: .whitespacesAndNewlines), !normalized.isEmpty {
            switch normalized {
            case "accepted": return .accepted
            case "running": return .running
            case "unconfirmed": return .unconfirmed
            case "succeeded": return .succeeded
            case "failed": return .failed
            case "skipped": return .skipped
            default: return .unknown(normalized)
            }
        }
        switch status?.trimmingCharacters(in: .whitespacesAndNewlines) {
        case "failed": return .failed
        case "skipped": return .skipped
        case "ok": return quiet ? .succeeded : .legacyRan
        default: return .unconfirmed
        }
    }
}
