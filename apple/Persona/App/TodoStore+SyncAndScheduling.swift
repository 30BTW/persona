import Foundation
import PersonaWire

private nonisolated struct CoreDetailTarget: Sendable {
    var item: TodoItem
    var client: APIClient
    var version: CoreDetailVersion
}

/// The version a Core detail row was fetched at. `updatedAt` can stay frozen while a supervisor raises a decision, so
/// the waiting-state scalars that move with that transition are part of the key (#42750).
nonisolated struct CoreDetailVersion: Hashable, Sendable {
    var updatedAt: Date?
    var phase: String?
    var askPending: Bool
    var needs: CoreTaskNeeds?
}

private nonisolated struct CoreDetailOutcome: Sendable {
    var item: TodoItem? = nil
    var permanentlyMissing = false
}

// MARK: - Sync, Core Detail Fetch & Scheduled Refresh

extension TodoStore {
    /// The hub's merged list, every manager's: read with none named, also after a change that named one.
    func fetch(api injected: APIClient? = nil) async {
        guard let api = (injected ?? AppModel.shared.api)?.manager(nil) else { return }
        let requestedGeneration = generation
        let requestedRevision = mutationRevision
        readsBegun += 1
        let readNumber = readsBegun
        // An answer thrown away (the owner changed something meanwhile, or the store moved on) did not read a push
        // this read took over: it goes again (`coveredPushSettled`).
        func discarded() {
            if generation == requestedGeneration { coveredPushSettled(by: readNumber, succeeded: false) }
            if generation == requestedGeneration, mutationRevision != requestedRevision {
                lastThrownByChange = max(lastThrownByChange, readNumber)
            }
        }
        activeReadRevision = requestedRevision
        loading = true
        defer {
            if generation == requestedGeneration {
                loading = false
                activeReadRevision = nil
            }
        }
        do {
            let answer = try await read(api, lastRead?.etag)
            guard generation == requestedGeneration, mutationRevision == requestedRevision, !Task.isCancelled else { discarded(); return }
            let page: TodosPage
            if answer.list != nil {
                page = answer
                lastRead = answer.etag.map { ($0, answer) }
            } else if let personal = answer.personalItems, let kept = lastRead?.page {
                // Core answered 304: reuse its snapshot and refresh only the Personal side (#34278).
                var merged = kept
                let core = (kept.list ?? []).filter { $0.isAgentTask }
                var seen = Set(core.map(\.id))
                merged.list = core + personal.filter { $0.scheduleOnly != true && seen.insert($0.id).inserted }
                merged.due = answer.due ?? kept.due
                merged.revision = answer.revision ?? kept.revision
                if let etag = answer.etag ?? kept.etag { lastRead = (etag, merged) }
                page = merged
            } else if let kept = lastRead?.page {
                page = kept
            } else {
                discarded()
                return // a 304 to a tag this store did not send
            }
            // The revision these rows are current at: the answer's own, else one asked before this read began; none
            // when neither (the next push reads the list).
            let asked = revisionAsked.flatMap { readNumber > $0.readsBefore ? $0.tag : nil }
            revision = answer.revision ?? page.revision ?? asked
            if let writeSeq = answer.writeSeq { syncedWriteSeq = writeSeq }
            if asked != nil { revisionAsked = nil }
            let list = page.list ?? []
            for row in list {
                missingFirstSeen.removeValue(forKey: row.id)
                legacyRefetchDone.remove(row.id)
            }
            let previousByID = byID
            let previousViews = views
            let interactions = v1.interactions()
            runtimeInteractions = interactions
            var routesByID: [String: TaskRouteFeatures] = [:]
            for row in list {
                routesByID[row.id] = api.manager(managers.naming(row.manager)).taskRouteFeatures
            }
            let landing = SDKOperations.beginLanding("read", "todos")
            let revisionsBefore = (todosRevision, viewsRevision)
            let prepared = Self.prepareCoreRows(list, previousByID: previousByID, previousViews: previousViews,
                                                pageViews: page.views, routesByID: routesByID,
                                                interactions: interactions)
            let rows = prepared.rows
            let mergedViews = prepared.views
            isSupported = true
            spacesSupported = TodosLogic.supportsSpaces(rows)
            let at = v1.now()
            readAt = at
            apply(rows, recounting: false)
            applyView(mergedViews, page.counts)
            if page.due != due { due = page.due }
            // When it was read is kept with the views, at least once a minute when nothing else changed: a relaunch while
            // offline says the time the hub last answered, not the last time a view changed.
            if readAtKept.map({ at.timeIntervalSince($0) >= 60 }) ?? true { persistView() }
            recount()
            SDKOperations.endLanding(landing, changed: Set([todosRevision != revisionsBefore.0 ? "todos" : nil,
                                                            viewsRevision != revisionsBefore.1 ? "views" : nil].compactMap { $0 }),
                                     rows: rows.count)
            error = nil
            viewsRead = true
            answered(api)
            lastLanded = max(lastLanded, readNumber)
            coveredPushSettled(by: readNumber, succeeded: true)
            // The Core list carries narrow summaries. Active and pending-review rows get their rich detail row on first
            // load or when `updatedAt` changes, fetched off the main actor with bounded concurrency and cached by version.
            let targets = coreDetailTargets(rows, api: api)
            if !targets.isEmpty {
                let outcomes = await Self.fetchCoreDetails(targets)
                if generation == requestedGeneration, mutationRevision == requestedRevision, !Task.isCancelled {
                    var updated = todos
                    var updatedViews = mergedViews
                    var changed = false
                    for target in targets {
                        guard let outcome = outcomes[target.item.id] else { continue }
                        // Only a successful read or a definitive missing-row 404 completes this version. A transient
                        // network/5xx failure stays unmarked so the next refresh retries the same `updatedAt`.
                        if outcome.item != nil || outcome.permanentlyMissing {
                            coreDetailVersions[target.item.id] = target.version
                        }
                        guard let detail = outcome.item,
                              let idx = updated.firstIndex(where: { $0.id == target.item.id }),
                              Self.coreDetailVersion(updated[idx]) == target.version else { continue }
                        let merged = updated[idx].mergingCoreDetail(detail, routes: target.client.taskRouteFeatures)
                        updated[idx] = merged
                        let previousView = updatedViews[merged.id] ?? previousViews[merged.id]
                        updatedViews[merged.id] = CoreTaskViewBuilder.view(for: merged, previous: previousView,
                                                                           interactions: interactions)
                        changed = true
                    }
                    if changed {
                        apply(updated, recounting: false)
                        applyView(updatedViews, page.counts)
                        recount()
                    }
                }
            }
            let liveIDs = Set(rows.filter { $0.corePhase != nil }.map(\.id))
            coreDetailVersions = coreDetailVersions.filter { liveIDs.contains($0.key) }
            // Facts only: a view's change alone is no news for the watch and the widgets.
            // The route capability is request context, not a user-visible fact: learning it for an unchanged cached
            // row must not tell the watch and widgets that the to-do changed.
            if !Self.samePushedFacts(byID, lastPushed) {
                lastPushed = byID
                hubListChanged()
            }
            await readPlaces(api, listChanged: answer.list != nil, generation: requestedGeneration)
            if v1.isOn(), generation == requestedGeneration { v1.answered(readNumber) }
        } catch let apiErr where TodosLogic.isOldHub(apiErr) {
            guard generation == requestedGeneration, mutationRevision == requestedRevision, !Task.isCancelled else { discarded(); return }
            // Older hub without todos: hide entrance without error
            isSupported = false
            spacesSupported = false
            if due != nil { due = nil }
            error = nil
            viewsRead = true
            lastLanded = max(lastLanded, readNumber)
            coveredPushSettled(by: readNumber, succeeded: true)
        } catch {
            guard generation == requestedGeneration, mutationRevision == requestedRevision, !Task.isCancelled else { discarded(); return }
            if let shown = error.shown { self.error = shown }
            viewsRead = true
            lastReadFailed = true
            coveredPushSettled(by: readNumber, succeeded: false) // a push it took over is read again
        }
    }

    /// Merge a freshly read list with the rich rows already loaded and derive the Core Task views. A new Core summary
    /// updates its scalars while keeping the detail fields loaded earlier; a Core Task view is always rebuilt rather
    /// than cleared, and an unchanged row without a view of its own keeps the cached one.
    nonisolated static func prepareCoreRows(_ incoming: [TodoItem], previousByID: [String: TodoItem],
                                                    previousViews: [String: TodoSummary],
                                                    pageViews: [String: TodoSummary],
                                                    routesByID: [String: TaskRouteFeatures],
                                                    interactions: [Interaction]) -> (rows: [TodoItem], views: [String: TodoSummary]) {
        var rows: [TodoItem] = []
        rows.reserveCapacity(incoming.count)
        var advancedWaitingIDs = Set<String>()
        for var item in incoming {
            let routes = routesByID[item.id] ?? TaskRouteFeatures()
            item.applyTaskRouteFeatures(routes)
            if item.corePhase != nil, let previous = previousByID[item.id] {
                // The first Core read after an upgrade meets a legacy cache row (`corePhase == nil`). Merging it keeps
                // the metadata the narrow summary and detail do not carry; later reads keep their loaded rich fields.
                if TodoItem.coreWaitingStateAdvanced(previous: previous, summary: item) {
                    advancedWaitingIDs.insert(item.id)
                }
                rows.append(previous.mergingCoreSummary(item, routes: routes))
            } else {
                rows.append(item)
            }
        }
        var views: [String: TodoSummary] = [:]
        for item in rows where item.corePhase != nil {
            var view = CoreTaskViewBuilder.view(for: item, previous: previousViews[item.id] ?? pageViews[item.id],
                                                interactions: interactions,
                                                waitingRoundAdvanced: advancedWaitingIDs.contains(item.id))
            if let fresh = pageViews[item.id] { view.rank = fresh.rank }
            views[item.id] = view
        }
        for (id, view) in pageViews where views[id] == nil {
            views[id] = view
        }
        for item in rows where views[item.id] == nil {
            if let kept = previousViews[item.id], previousByID[item.id]?.updatedAt == item.updatedAt {
                views[item.id] = kept
            }
        }
        return (rows, views)
    }

    /// Active and pending-review Core Tasks need their detail row (agents, supervision, asks, delivery, origin,
    /// checks); terminal rows do not.
    private nonisolated static func needsCoreDetail(_ item: TodoItem) -> Bool {
        guard let phase = item.corePhase else { return false }
        if phase == "done" || phase == "cancelled" { return false }
        if item.askPending == true { return true }
        if ["working", "waiting", "needs_you", "pending_review"].contains(phase) { return true }
        if item.failedToStart && !item.isCancelled { return true }
        return phase == "idle" && item.effectiveDoneAt == nil && !item.isCancelled
    }

    private nonisolated static let coreDetailConcurrency = 4

    /// The detail-cache version: the row's update time plus its waiting-state fingerprint. A supervision review or a
    /// later decision round advances `phase`/`ask_pending`/`needs.since` without bumping `updated_at`, and the detail
    /// must be fetched again for that transition (#42750). Unchanged waiting state keeps the deduplication.
    private nonisolated static func coreDetailVersion(_ item: TodoItem) -> CoreDetailVersion {
        CoreDetailVersion(updatedAt: item.updatedAt, phase: item.corePhase,
                          askPending: item.askPending ?? false, needs: item.coreNeeds)
    }

    private func coreDetailTargets(_ rows: [TodoItem], api: APIClient) -> [CoreDetailTarget] {
        rows.compactMap { item in
            guard Self.needsCoreDetail(item) else { return nil }
            let version = Self.coreDetailVersion(item)
            guard coreDetailVersions[item.id] != version else { return nil }
            let client = api.manager(managers.naming(item.manager))
            return CoreDetailTarget(item: item, client: client, version: version)
        }
    }

    /// Fetches detail rows with a sliding window of at most `coreDetailConcurrency` requests, running the network and
    /// decoding off the main actor.
    private nonisolated static func fetchCoreDetails(_ targets: [CoreDetailTarget]) async -> [String: CoreDetailOutcome] {
        guard !targets.isEmpty else { return [:] }
        let limit = max(1, min(coreDetailConcurrency, targets.count))
        return await withTaskGroup(of: (String, CoreDetailOutcome).self) { group in
            var next = 0
            var out: [String: CoreDetailOutcome] = [:]
            while next < limit {
                let target = targets[next]
                next += 1
                group.addTask { await fetchCoreDetail(target) }
            }
            while let (id, outcome) = await group.next() {
                out[id] = outcome
                if next < targets.count {
                    let target = targets[next]
                    next += 1
                    group.addTask { await fetchCoreDetail(target) }
                }
            }
            return out
        }
    }

    private nonisolated static func fetchCoreDetail(_ target: CoreDetailTarget) async -> (String, CoreDetailOutcome) {
        guard !Task.isCancelled else { return (target.item.id, CoreDetailOutcome()) }
        do {
            let viewed = try await target.client.todo(id: target.item.id, domain: .task)
            return (target.item.id, CoreDetailOutcome(item: viewed.todo))
        } catch let error as APIError where Self.isPermanentlyMissingCoreDetail(error) {
            return (target.item.id, CoreDetailOutcome(permanentlyMissing: true))
        } catch {
            return (target.item.id, CoreDetailOutcome())
        }
    }

    private nonisolated static func isPermanentlyMissingCoreDetail(_ error: APIError) -> Bool {
        guard error.status == 404, error.code != TodoNotThere.noManager else { return false }
        // A standard router's missing-route answer is not proof that the row is gone; `todo(id:)` has already tried
        // its legacy read fallback for that shape.
        return !TaskRouteFallback.isUnavailable(error)
    }

    /// The places, read with the list while V1 is on and the hub has listed them in this run: again only when the list
    /// changed (a 304 changes none of its numbers). A hub or manager without the route ("not there"), or a hub that has
    /// not listed them, has none (All only), and is not asked again until its hello lists them anew; any other failure
    /// keeps the last until the next read.
    private func readPlaces(_ api: APIClient, listChanged: Bool, generation requested: Int) async {
        guard v1.isOn() else { return }
        let listed = v1.features().places
        if listed, !placesFeature { placesRefused = nil }
        placesFeature = listed
        if listed { placesListed = true }
        guard placesListed else {
            guard places != nil else { return }
            places = nil
            persistView()
            recount()
            return
        }
        guard !api.sameSettingsScope(as: placesRefused), listChanged || places == nil else { return }
        // The task-workspace module route answers one manager's places; the legacy route is the hub's merged read.
        // Use the module route only when the roster is read and there is one manager to ask (#34278).
        let singleManager = managers.known() && managers.scope() == nil
        do {
            let read = try await api.todoPlaces(viaTaskWorkspaceModule: singleManager)
            guard generation == requested, !Task.isCancelled, read != places else { return }
            places = read
        } catch let error where TodoNotThere.matches(error) {
            guard generation == requested else { return }
            placesRefused = api
            guard places != nil else { return }
            places = nil
        } catch {
            return
        }
        persistView()
        recount()
    }

    /// The first V1 launch without kept views waits for the first read, so its rows are not filed twice, but no longer
    /// than `Timing.hold` (a hub that does not answer, or no connection yet): then the rows are drawn by the app's own
    /// rules, and filed again when the views come.
    func boundHold() {
        holdTimer?.cancel()
        holdTimer = nil
        guard v1.isOn(), !viewsRead else { return }
        let requested = generation
        holdTimer = Task { [weak self, wait = v1.timing.hold] in
            try? await Task.sleep(for: .seconds(wait))
            guard !Task.isCancelled, let self, generation == requested else { return }
            viewsRead = true
        }
    }

    /// Counts again while V1 is on (nothing reads the numbers before).
    func recount() {
        guard v1.isOn() else { return }
        countsSource.update(.init(rows: todos, views: views, counts: counts, places: places, now: v1.now()))
        armRulesClock()
    }

    /// While a counted row is filed by the app's own rules (an older manager's, or a view this build cannot read), it
    /// is counted again each `Timing.rulesTick` the scene is in front: those rules read the clock, and no
    /// `next_change_at` says when.
    func armRulesClock() {
        let due = v1.isOn() && active && countsSource.byRules
        guard due != (rulesClock != nil) else { return }
        rulesClock?.cancel()
        rulesClock = nil
        guard due else { return }
        rulesClock = Task { [weak self, tick = v1.timing.rulesTick] in
            while !Task.isCancelled {
                try? await Task.sleep(for: .seconds(tick))
                guard !Task.isCancelled, let self else { return }
                countsSource.tick()
            }
        }
    }

    // MARK: Rows that change by time alone (docs/apple/ios.md "The data")

    /// The `next_change_at` moments of `views`, soonest first.
    nonisolated static func changeMoments(_ views: [String: TodoSummary]) -> [Date] {
        views.values.compactMap { $0.nextChangeAt.flatMap(JSON.parseDate) }.sorted()
    }

    /// One timer, to the earliest moment a row's view changes by time alone, then the list is read again (coalesced
    /// with any other read) through the app's hub: only while V1 is on and the scene is in front. A moment already
    /// passed (the scene was away) is read at once. A read that still says it (the hub's clock behind this one) is
    /// tried again after each of `Timing.retries`, then left to the next push; and the timer never reads sooner than
    /// `Timing.floor` after its last read.
    func armTimer() {
        let due = v1.isOn() && active ? changes.first { $0 > firedFor } : nil
        guard due != timedFor else { return }
        changeTimer?.cancel()
        timedFor = due
        guard let due else {
            changeTimer = nil
            return
        }
        let timing = v1.timing
        let tries = timerReads?.moment == due ? timerReads?.count ?? 0 : 0
        var at = due.addingTimeInterval(timing.slack)
        if tries > 0, tries <= timing.retries.count { at = max(at, lastTimerRead.addingTimeInterval(timing.retries[tries - 1])) }
        at = max(at, lastTimerRead.addingTimeInterval(timing.floor))
        let wait = max(0, at.timeIntervalSinceNow)
        changeTimer = Task { [weak self] in
            try? await Task.sleep(for: .seconds(wait))
            guard !Task.isCancelled, let self else { return }
            lastTimerRead = Date()
            if tries >= timing.retries.count {
                firedFor = due
                timerReads = nil
            } else {
                timerReads = (due, tries + 1)
            }
            timedFor = nil
            changeTimer = nil
            automaticReload(api: v1.api())
        }
    }

    /// The scene came to the front or left it: the timer stops while it is away, and the views' cache is written now.
    func sceneActive(_ active: Bool) {
        guard active != self.active else { return }
        self.active = active
        if !active { viewSaver.flush() }
        armTimer()
        armRulesClock()
    }
}
