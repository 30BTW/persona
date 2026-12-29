import Foundation
import PersonaWire

/// Durable state-snapshot persistence and cold-start restoration extracted from `AppModel`.
///
/// Throttles snapshot writes (at most once per minute by default, flushed on background/termination), skips writes
/// while restoring, stamps per-group ownership on load, and computes chat prewarm candidates.
final class SnapshotStore {
    nonisolated struct DevSnapshot: Codable, Sendable {
        var machines: [Machine]
        var sessions: [Session]
        var interactions: [Interaction]
        var assistant: APIClient.AssistantState?
        /// The hub's roster as last read, so a launch shows the current assistant before the hub answers.
        var managers: [HubManager]?
        var defaultManager: String?
        /// The current assistant's Persona settings when it is another than the default (`assistant` is the default's).
        var picked: APIClient.AssistantState?
        var pickedManager: String?

        private enum CodingKeys: String, CodingKey {
            case machines, sessions, interactions, assistant, managers, picked
            case defaultManager = "default_manager", pickedManager = "picked_manager"
        }

        func encode(to encoder: Encoder) throws {
            var values = encoder.container(keyedBy: CodingKeys.self)
            try values.encode(machines, forKey: .machines)
            try values.encode(sessions, forKey: .sessions)
            try values.encode(interactions, forKey: .interactions)
            try values.encodeIfPresent(assistant?.strippingLiveFields(), forKey: .assistant)
            try values.encodeIfPresent(managers, forKey: .managers)
            try values.encodeIfPresent(defaultManager, forKey: .defaultManager)
            try values.encodeIfPresent(picked?.strippingLiveFields(), forKey: .picked)
            try values.encodeIfPresent(pickedManager, forKey: .pickedManager)
        }
    }

    /// Aggregated state loaded across all paired hub groups during cold-start snapshot restoration.
    nonisolated struct Restored: Sendable {
        var machines: [Machine] = []
        var sessions: [Session] = []
        var interactions: [Interaction] = []
        var assistantByGroup: [String: APIClient.AssistantState] = [:]
        var assistantByManager: [String: APIClient.AssistantState] = [:]
        var managerRosters: [String: ManagerRoster] = [:]
        var rostersKept: Set<String> = []
        var restoredAny = false
    }

    /// At most one write a minute (#4684): about 390 KB on a hub with about 230 sessions, which change all the time.
    /// A cold start paints from it, and a minute-old copy paints as well; leaving for background flushes pending work.
    private let writer: Throttle
    private(set) var isRestoring = false
    private(set) var isLoaded = false
    private var loadGeneration: UInt64 = 0
    private var loadTask: Task<Void, Never>?

    init(writeGap: Duration = .seconds(60)) {
        writer = Throttle(gap: writeGap)
    }

    /// Each group's snapshot file name: "dev" for the default group, "dev.<group>" for secondary groups.
    nonisolated static func snapshotName(_ group: String) -> String {
        group.isEmpty ? "dev" : "dev." + group
    }

    /// Composite key matching `AppModel.managerKey(_:_:)` for off-main-actor snapshot hydration.
    nonisolated static func managerKey(_ group: String, _ manager: String) -> String {
        group + "\u{0}" + manager
    }

    /// Loads saved rosters and snapshots for `groups` off `@MainActor`, stamping group IDs and stripping live-only
    /// assistant fields.
    nonisolated static func loadFromDisk(
        groups: [String],
        existingRosterGroups: Set<String>,
        folder: URL?,
        managerKey: @Sendable (String, String) -> String = SnapshotStore.managerKey
    ) -> Restored {
        var result = Restored()
        // The immediate roster store is newer than the throttled snapshot and fills a group even when that group has
        // no snapshot yet (#42652). A legacy snapshot only supplies groups the dedicated store does not know.
        let keptRosters = ManagerRosterStore.load(folder: folder)
        for g in groups {
            let hasExisting = existingRosterGroups.contains(g)
            if !hasExisting, let record = keptRosters[g] {
                result.managerRosters[g] = ManagerRoster(managers: record.managers, defaultID: record.defaultID)
                result.rostersKept.insert(g)
            }
            guard let snap = StateCache.load(Self.snapshotName(g), as: DevSnapshot.self, in: folder) else { continue }
            result.restoredAny = true
            result.machines += snap.machines.map { var m = $0; m.group = g; return m }
            result.sessions += snap.sessions.map { var s = $0; s.group = g; return s }
            result.interactions += snap.interactions.map { var i = $0; i.group = g; return i }
            if let a = snap.assistant {
                result.assistantByGroup[g] = a.strippingLiveFields()
            }
            if !hasExisting, result.managerRosters[g] == nil, let managers = snap.managers {
                result.managerRosters[g] = ManagerRoster(managers: managers, defaultID: snap.defaultManager)
                result.rostersKept.insert(g)
            }
            if let a = snap.picked, let m = snap.pickedManager {
                result.assistantByManager[managerKey(g, m)] = a.strippingLiveFields()
            }
        }
        return result
    }

    /// Loads saved rosters and snapshots off `@MainActor` using `Task.detached(priority: .userInitiated)` (P1 / P10).
    func loadAsync(
        groups: [String],
        existingRosters: [String: ManagerRoster],
        folder: URL?,
        managerKey: @escaping @Sendable (String, String) -> String = SnapshotStore.managerKey
    ) async -> Restored {
        let existingKeys = Set(existingRosters.keys)
        return await Task.detached(priority: .userInitiated) {
            Self.loadFromDisk(groups: groups, existingRosterGroups: existingKeys, folder: folder, managerKey: managerKey)
        }.value
    }

    /// Schedules an off-main-actor snapshot load and invokes `apply` on `@MainActor` unless cancelled or superseded.
    func startAsyncLoad(
        groups: [String],
        existingRosters: [String: ManagerRoster],
        folder: URL?,
        managerKey: @escaping @Sendable (String, String) -> String = SnapshotStore.managerKey,
        apply: @escaping @MainActor (Restored) -> Void
    ) {
        loadTask?.cancel()
        loadGeneration &+= 1
        let expected = loadGeneration
        let existingKeys = Set(existingRosters.keys)
        isLoaded = false
        loadTask = Task { [weak self] in
            let restored = await Task.detached(priority: .userInitiated) {
                Self.loadFromDisk(groups: groups, existingRosterGroups: existingKeys, folder: folder, managerKey: managerKey)
            }.value
            guard !Task.isCancelled, let self, self.loadGeneration == expected else { return }
            self.isLoaded = true
            self.withRestoring {
                apply(restored)
            }
        }
    }

    /// Awaits any in-flight off-main-actor cold-start snapshot load.
    func waitForLoad() async {
        await loadTask?.value
    }

    /// Cancels any pending cold-start snapshot load so stale disk state never lands after unpair or hub removal.
    func cancelPendingLoad() {
        loadGeneration &+= 1
        loadTask?.cancel()
        loadTask = nil
    }

    /// Runs `body` with `isRestoring` set so snapshot restoration never triggers redundant saves.
    func withRestoring(_ body: () -> Void) {
        isRestoring = true
        defer { isRestoring = false }
        body()
    }

    /// Schedules a throttled snapshot write across paired groups using `StateCache.saveIfChanged`.
    func scheduleSave(
        folder: URL?,
        canSave: @escaping () -> Bool,
        groups: @escaping () -> [String],
        build: @escaping (String) -> DevSnapshot
    ) {
        guard !isRestoring else { return }
        writer.run { [weak self] in
            guard let self, !self.isRestoring, canSave() else { return }
            for g in groups() {
                let name = Self.snapshotName(g)
                let snapshot = build(g)
                // In write order with the other disk caches (#28517): Disconnect's delete comes after any write queued
                // before it, and leaving for the background drains the queue (`CacheWrites.drain`).
                // `saveIfChanged` skips identical JSON so idle or unchanged snapshots never amplify disk writes.
                StateCache.saveIfChanged(name, snapshot, in: folder)
            }
        }
    }

    /// Writes any pending throttled snapshot immediately (app entering background or terminating).
    func flush() {
        writer.flush()
    }

    /// Removes persisted snapshots for `groups`.
    func remove(groups: some Sequence<String>, folder: URL?, inWriteOrder: Bool = false) {
        cancelPendingLoad()
        for g in groups {
            let name = Self.snapshotName(g)
            if inWriteOrder {
                StateCache.removeInWriteOrder(name, in: folder)
            } else {
                StateCache.remove(name, in: folder)
            }
        }
    }

    /// Selects up to `limit` most likely next-opened chat keys for off-main-actor cache prewarming.
    static func prewarmKeys(
        openChat: SessionKey?,
        assistantCurrent: SessionKey?,
        retainedChats: Set<SessionKey>,
        sessions: [Session],
        limit: Int = 12
    ) -> [SessionKey] {
        guard limit > 0 else { return [] }
        var keys: [SessionKey] = []
        var seen = retainedChats
        func add(_ key: SessionKey?) {
            guard let key, !seen.contains(key) else { return }
            seen.insert(key)
            keys.append(key)
        }
        add(openChat)
        add(assistantCurrent)
        let recent = sessions
            .filter { $0.deleted != true && $0.archived != true }
            .sorted { ($0.updatedAt ?? .distantPast) > ($1.updatedAt ?? .distantPast) }
        for s in recent.prefix(limit) { add(s.key) }
        return Array(keys.prefix(limit))
    }
}

extension AppModel {
    typealias DevSnapshot = SnapshotStore.DevSnapshot

    /// Each group's snapshot: "dev" for the default group (what it always was), "dev.<group>" for the others.
    static func snapshotName(_ group: String) -> String {
        SnapshotStore.snapshotName(group)
    }

    /// A paired launch: last known machines, agents and pending interactions, so the lists are there offline and on a
    /// cold start, and what was on its way (`restoreOutbox`).
    func restoreSaved() {
        restoreSnapshot()
        restoreOutbox()
        restoreOwnSends()
    }

    func restoreSnapshot() {
        let launchSnapshotStart = stateFolder == nil ? Date() : nil
        snapshots.startAsyncLoad(
            groups: groupIDs,
            existingRosters: managerRosters,
            folder: stateFolder,
            managerKey: SnapshotStore.managerKey
        ) { [weak self] restored in
            guard let self else { return }
            defer {
                if let launchSnapshotStart { SDKTelemetry.noteSnapshotRestore(start: launchSnapshotStart, end: Date()) }
            }
            self.applyRestoredSnapshot(restored)
            self.countBadges()
            self.scheduleChatPrewarm()
            #if DEBUG || PERF_SIGNPOST
            if restored.restoredAny { PerfTrace.event("Snapshot restored") }
            #endif
        }
    }

    /// Awaits completion of the off-main-actor cold-start snapshot restoration.
    func waitForSnapshotRestore() async {
        await snapshots.waitForLoad()
    }

    /// Prewarms disk caches + rows/blocks off the main actor for the most likely next-opened chats so switching
    /// hits the LRU cache in O(1) without blocking the main thread or flashing an empty frame.
    func scheduleChatPrewarm() {
        guard stateFolder == nil else { return }
        let keys = SnapshotStore.prewarmKeys(
            openChat: openChat,
            assistantCurrent: assistantCurrent,
            retainedChats: Set(chats.keys),
            sessions: allSessions
        )
        guard !keys.isEmpty else { return }
        ChatPrewarmCache.shared.prewarm(keys, in: stateFolder)
    }

    /// The snapshot waiting for its turn, written now: the app is going to the background or quitting.
    func flushSnapshot() {
        snapshots.flush()
    }

    func flushChatCaches() {
        for chat in chats.values { chat.flushCache() }
    }

    func saveSnapshot() {
        snapshots.scheduleSave(
            folder: stateFolder,
            canSave: { [weak self] in self?.isPaired == true },
            groups: { [weak self] in self?.groupIDs ?? [] },
            build: { [weak self] g in
                guard let self else {
                    return SnapshotStore.DevSnapshot(machines: [], sessions: [], interactions: [])
                }
                let hubGroup = self.hub?.group
                let assistant = g == hubGroup && self.assistantManagerID == nil ? self.assistantConfig : self.assistantByGroup[g]
                let pick = self.assistantPick(in: g)
                return SnapshotStore.DevSnapshot(
                    machines: self.machines.filter { $0.group == g },
                    sessions: self.sessionsByMachine.filter { $0.key.group == g }.values.flatMap { $0 },
                    interactions: Array(self.interactions.values.filter { $0.group == g }),
                    assistant: assistant,
                    managers: self.managerRosters[g]?.managers,
                    defaultManager: self.managerRosters[g]?.defaultID,
                    picked: pick.flatMap { self.assistantByManager[Self.managerKey(g, $0)] },
                    pickedManager: pick
                )
            }
        )
    }
}
