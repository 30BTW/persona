import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Backward-compatible one-time migration and idempotency tests for standalone JSON blobs moved from `UserDefaults`
/// to `StateCache` (#48987) and durable local-only state moved to `LocalStateStore` (#49401).
@MainActor
@Suite(.serialized)
struct StateCacheBlobMigrationTests {
    private func makeSuite(_ prefix: String) -> (UserDefaults, String) {
        let name = "\(prefix).\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return (defaults, name)
    }

    private func makeTempFolder(_ prefix: String) throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "\(prefix)-\(UUID().uuidString)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    // MARK: - PinsStore

    @Test func pinsStoreMigratesLegacyUserDefaultsOnceAndCleansUpKeys() async throws {
        let (defaults, suite) = makeSuite("PinsMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        var legacyPins = Pins()
        legacyPins.spaces = ["m/app"]
        legacyPins.sessions = ["m/s1"]
        var legacyMutes = Pins()
        legacyMutes.spaces = ["m/quiet"]
        legacyMutes.sessions = ["m/s2"]
        defaults.set(try JSON.encoder.encode(legacyPins), forKey: "dev.pins.work")
        defaults.set(try JSON.encoder.encode(legacyMutes), forKey: "dev.mutes.work")

        // First load migrates both blobs to StateCache and removes the legacy UserDefaults keys
        let first = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: defaults, suffix: "work"))
        #expect(first.pins == legacyPins)
        #expect(first.mutes == legacyMutes)
        await CacheWrites.drain()
        #expect(defaults.object(forKey: "dev.pins.work") == nil)
        #expect(defaults.object(forKey: "dev.mutes.work") == nil)

        // Second load reads idempotently from StateCache
        let second = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: defaults, suffix: "work"))
        #expect(second.pins == legacyPins)
        #expect(second.mutes == legacyMutes)

        // Forget clears StateCache and any residual legacy keys
        PinsStore.forget(suffix: "work", defaults: defaults)
        await CacheWrites.drain()
        let afterForget = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: defaults, suffix: "work"))
        #expect(afterForget.pins == Pins())
        #expect(afterForget.mutes == Pins())
    }

    // MARK: - InboxHandOffMemory

    @Test func inboxHandOffMemoryMigratesLegacyEntriesAndPreservesCorruptError() async throws {
        let (defaults, suite) = makeSuite("HandOffMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        let key = PinsStore.name(InboxHandOffMemory.base, "work")
        let legacyEntries = [
            InboxHandOffMemory.Entry(source: "github|repo:example/app", target: "main"),
            InboxHandOffMemory.Entry(source: "mail|sender:alice@example.com", target: "new"),
        ]
        defaults.set(try JSON.encoder.encode(legacyEntries), forKey: key)

        let memory = InboxHandOffMemory(group: "work", defaults: defaults)
        #expect(try memory.readEntries() == legacyEntries)
        await CacheWrites.drain()
        #expect(defaults.object(forKey: key) == nil, "legacy UserDefaults blob removed after migration")
        #expect(memory.recall("github|repo:example/app") == "main")

        // Corrupt legacy UserDefaults entry still fails closed in readEntries()
        let (corruptDefaults, corruptSuite) = makeSuite("HandOffCorrupt")
        defer { corruptDefaults.removePersistentDomain(forName: corruptSuite) }
        corruptDefaults.set(Data("{broken".utf8), forKey: InboxHandOffMemory.base)
        let corruptMemory = InboxHandOffMemory(group: "", defaults: corruptDefaults)
        #expect(throws: Error.self) {
            _ = try corruptMemory.readEntries()
        }
        #expect(corruptDefaults.data(forKey: InboxHandOffMemory.base) != nil)
    }

    // MARK: - PersonalAgentPrefsStore

    @Test func personalAgentPrefsStoreMigratesLocalAndLegacyMigrationBlobs() async throws {
        let (defaults, suite) = makeSuite("PersonalAgentPrefsMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        var cached = PersonalAgentPrefs()
        cached.pins = ["pin-a"]
        var legacyMig = PersonalAgentPrefs()
        legacyMig.pins = ["pin-legacy"]
        var localOnly = PersonalAgentPrefs()
        localOnly.pins = ["pin-local"]

        defaults.set(try JSON.plainEncoder.encode(cached), forKey: NativeStateMigration.prefsKey)
        defaults.set("https://hub.example.invalid\n", forKey: "persona.personalAgentPrefs.owner")
        defaults.set(try JSON.plainEncoder.encode(legacyMig), forKey: "persona.personalAgentPrefs.legacyMigration")
        defaults.set(
            try JSON.plainEncoder.encode(["https://old.example.invalid\n": localOnly]),
            forKey: "persona.personalAgentPrefs.localByOwner"
        )

        let store1 = PersonalAgentPrefsStore(defaults: defaults)
        #expect(store1.prefs.pins == ["pin-a"])
        await CacheWrites.drain()
        // Main rolling-upgrade bridge key stays untouched for NativeStateMigration compatibility
        #expect(defaults.object(forKey: NativeStateMigration.prefsKey) != nil)
        // Secondary JSON blobs migrated to StateCache and cleaned up from UserDefaults
        #expect(defaults.object(forKey: "persona.personalAgentPrefs.legacyMigration") == nil)
        #expect(defaults.object(forKey: "persona.personalAgentPrefs.localByOwner") == nil)
        // Scalar owner key stays in UserDefaults
        #expect(defaults.string(forKey: "persona.personalAgentPrefs.owner") == "https://hub.example.invalid\n")

        // Second init reads idempotently from StateCache
        let store2 = PersonalAgentPrefsStore(defaults: defaults)
        #expect(store2.prefs.pins == ["pin-a"])
    }

    // MARK: - SendSafety / HeldRetryOffer

    @Test func heldRetryOfferMigratesLegacyUserDefaultsBlobAndCleansUp() async throws {
        let (defaults, suite) = makeSuite("HeldRetryMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        let target = HeldActionTarget(
            session: SessionKey(machineID: "mac", sessionID: "s1"),
            id: "u1",
            manager: nil,
            pairing: "pair-1",
            credential: "cred-1"
        )
        let msg = UndeliveredMessage(
            id: "u1",
            text: "hi",
            at: Date(timeIntervalSince1970: 1_700_000_000),
            state: "failed",
            error: "clear draft",
            computer: "mac"
        )
        let offer = try #require(HeldRetryOffer(target, msg))
        let legacyData = try JSONEncoder().encode(Set<HeldRetryOffer>([offer]))
        defaults.set(legacyData, forKey: HeldRetryOffer.name)

        // First read migrates from legacy UserDefaults into StateCache and removes the legacy key
        let first = HeldRetryOffer.read(in: nil, defaults: defaults)
        #expect(first == [offer])
        await CacheWrites.drain()
        #expect(defaults.object(forKey: HeldRetryOffer.name) == nil)

        // Second read is idempotent from StateCache
        #expect(HeldRetryOffer.read(in: nil, defaults: defaults) == [offer])

        // Saving empty clears StateCache cleanly
        HeldRetryOffer.save([], in: nil, defaults: defaults)
        await CacheWrites.drain()
        #expect(HeldRetryOffer.read(in: nil, defaults: defaults).isEmpty)
    }

    // MARK: - ManagerRosterStore

    @Test func managerRosterStoreMigratesLegacyUserDefaultsBlob() async throws {
        let (defaults, suite) = makeSuite("ManagerRosterMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        let manager = HubManager(id: "assistant", name: "Persona", online: true, isDefault: true, builtin: true)
        let expected: [String: ManagerRosterStore.Record] = [
            "": .init(managers: [manager], defaultID: "assistant"),
        ]
        defaults.set(try CacheWrites.encoder.encode(expected), forKey: ManagerRosterStore.legacyKey)

        let loaded = ManagerRosterStore.load(folder: nil, defaults: defaults)
        #expect(loaded == expected)
        await CacheWrites.drain()
        #expect(defaults.object(forKey: ManagerRosterStore.legacyKey) == nil)

        // Second read is idempotent
        #expect(ManagerRosterStore.load(folder: nil, defaults: defaults) == expected)

        // removeAll clears the cache cleanly
        ManagerRosterStore.removeAll(folder: nil, defaults: defaults)
        await CacheWrites.drain()
        #expect(ManagerRosterStore.load(folder: nil, defaults: defaults).isEmpty)
    }

    // MARK: - LiveActivityController IslandPrefs

    #if os(iOS)
    @Test func liveActivityIslandPrefsMigratesLegacyUserDefaultsBlob() async throws {
        let (defaults, suite) = makeSuite("LiveActivityIslandMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        var expected = IslandPrefs()
        expected.preset = .custom
        expected.left = .assistant
        expected.right = .load
        defaults.set(try JSONEncoder().encode(expected), forKey: LiveActivityController.islandKey)

        let first = LiveActivityController.loadIsland(from: defaults)
        #expect(first == expected)
        await CacheWrites.drain()
        #expect(defaults.object(forKey: LiveActivityController.islandKey) == nil)
        #expect(LiveActivityController.loadIsland(from: defaults) == expected)

        var updated = expected
        updated.preset = .b
        LiveActivityController.saveIsland(updated, defaults: defaults)
        await CacheWrites.drain()
        #expect(LiveActivityController.loadIsland(from: defaults) == updated)
        #expect(defaults.object(forKey: LiveActivityController.islandKey) == nil)
    }

    @Test func liveActivityIslandCachesInMemoryAndUpdatesOnSave() async throws {
        let (defaults, suite) = makeSuite("LiveActivityIslandCache")
        defer { defaults.removePersistentDomain(forName: suite) }
        let folder = try makeTempFolder("LiveActivityIslandCache")
        defer { try? FileManager.default.removeItem(at: folder) }

        var initial = IslandPrefs()
        initial.preset = .custom
        initial.left = .assistant
        initial.right = .load
        LiveActivityController.saveIsland(initial, defaults: defaults, folder: folder)
        await CacheWrites.drain()

        let controller = LiveActivityController(islandDefaults: defaults, islandFolder: folder)
        #expect(controller.island == initial)

        // Mutate the on-disk cache behind the controller's back: `island` must serve its in-memory copy without re-reading disk.
        var diskOnly = IslandPrefs()
        diskOnly.preset = .c
        StateCache.saveNow(LiveActivityController.islandCacheName, diskOnly, in: folder)
        #expect(controller.island == initial)

        // Updating through the controller refreshes both memory cache and disk persistence.
        var updated = initial
        updated.preset = .b
        controller.updateIsland(updated)
        #expect(controller.island == updated)
        await CacheWrites.drain()
        #expect(LiveActivityController.loadIsland(from: defaults, folder: folder) == updated)
    }

    // MARK: - ChatExport ExportPreferences

    @Test func exportPreferencesMigratesLegacyUserDefaultsBlobAndResets() async throws {
        let (defaults, suite) = makeSuite("ChatExportMigration")
        defer { defaults.removePersistentDomain(forName: suite) }

        var expected = ExportPreferences.default
        expected.mode = .solidMask
        expected.watermark = true
        _ = expected.addCustomTerms("AcmeCorp")
        defaults.set(try JSONEncoder().encode(expected), forKey: ExportPreferences.storageKey)

        let first = ExportPreferences.load(from: defaults)
        #expect(first == expected)
        await CacheWrites.drain()
        #expect(defaults.object(forKey: ExportPreferences.storageKey) == nil)
        #expect(ExportPreferences.load(from: defaults) == expected)

        ExportPreferences.reset(in: defaults)
        await CacheWrites.drain()
        #expect(ExportPreferences.load(from: defaults) == .default)
    }
    #endif

    // MARK: - ShortcutsTool.Allowlist

    @Test func shortcutsAllowlistMigratesLegacyUserDefaultsBlob() async throws {
        let (defaults, suite) = makeSuite("ShortcutsMigration")
        let folder = try makeTempFolder("ShortcutsMigration")
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: folder)
        }

        let expected = [ShortcutsTool.Allowed(name: "Morning Brief", purpose: "Daily summary")]
        defaults.set(try JSONEncoder().encode(expected), forKey: ShortcutsTool.Allowlist.key)

        let first = ShortcutsTool.Allowlist.load(defaults: defaults, folder: folder)
        #expect(first == expected)
        await CacheWrites.drain()
        #expect(defaults.object(forKey: ShortcutsTool.Allowlist.key) == nil)
        #expect(ShortcutsTool.Allowlist.load(defaults: defaults, folder: folder) == expected)

        let next = expected + [ShortcutsTool.Allowed(name: "Log Water", purpose: nil)]
        ShortcutsTool.Allowlist.save(next, defaults: defaults, folder: folder)
        await CacheWrites.drain()
        #expect(ShortcutsTool.Allowlist.load(defaults: defaults, folder: folder) == next)
        #expect(defaults.object(forKey: ShortcutsTool.Allowlist.key) == nil)
    }

    // MARK: - Durable LocalStateStore migration from Caches/state & survival across .pageState clear (#49401)

    @Test func durableLocalStoresMigrateFromLegacyCachesStateAndCleanUpOldFiles() async throws {
        let (defaults, suite) = makeSuite("DurableCacheMig")
        let durableFolder = try makeTempFolder("DurableCacheMig-dst")
        let legacyCacheFolder = try makeTempFolder("DurableCacheMig-src")
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: durableFolder)
            try? FileManager.default.removeItem(at: legacyCacheFolder)
        }

        // 1. ShortcutsTool.Allowlist migrates from legacy Caches/state file
        let shortcuts = [ShortcutsTool.Allowed(name: "Morning Brief", purpose: "Daily summary")]
        StateCache.saveNow(ShortcutsTool.Allowlist.cacheName, shortcuts, in: legacyCacheFolder)
        #expect(ShortcutsTool.Allowlist.load(defaults: defaults, folder: durableFolder, legacyCacheFolder: legacyCacheFolder) == shortcuts)
        await CacheWrites.drain()
        #expect(LocalStateStore.load(ShortcutsTool.Allowlist.cacheName, as: [ShortcutsTool.Allowed].self, in: durableFolder) == shortcuts)
        #expect(StateCache.load(ShortcutsTool.Allowlist.cacheName, as: [ShortcutsTool.Allowed].self, in: legacyCacheFolder) == nil)

        #if os(iOS)
        // 2. ChatExport.ExportPreferences migrates from legacy Caches/state file
        var exportPrefs = ExportPreferences.default
        exportPrefs.mode = .solidMask
        _ = exportPrefs.addCustomTerms("SecretProject")
        StateCache.saveNow(ExportPreferences.cacheName, exportPrefs, in: legacyCacheFolder)
        #expect(ExportPreferences.load(from: defaults, folder: durableFolder, legacyCacheFolder: legacyCacheFolder) == exportPrefs)
        await CacheWrites.drain()
        #expect(LocalStateStore.load(ExportPreferences.cacheName, as: ExportPreferences.self, in: durableFolder) == exportPrefs)
        #expect(StateCache.load(ExportPreferences.cacheName, as: ExportPreferences.self, in: legacyCacheFolder) == nil)
        #endif

        // 3. SendSafety.HeldRetryOffer migrates from legacy Caches/state file
        let target = HeldActionTarget(
            session: SessionKey(machineID: "mac", sessionID: "s-mig"),
            id: "u-mig",
            manager: nil,
            pairing: "pair-mig",
            credential: "cred-mig"
        )
        let msg = UndeliveredMessage(
            id: "u-mig",
            text: "hello",
            at: Date(timeIntervalSince1970: 1_700_000_000),
            state: "failed",
            error: "clear draft",
            computer: "mac"
        )
        let offer = try #require(HeldRetryOffer(target, msg))
        StateCache.saveNow(HeldRetryOffer.name, Set<HeldRetryOffer>([offer]), in: legacyCacheFolder)
        #expect(HeldRetryOffer.read(in: durableFolder, defaults: defaults, legacyCacheFolder: legacyCacheFolder) == [offer])
        await CacheWrites.drain()
        #expect(LocalStateStore.load(HeldRetryOffer.name, as: Set<HeldRetryOffer>.self, in: durableFolder) == [offer])
        #expect(StateCache.load(HeldRetryOffer.name, as: Set<HeldRetryOffer>.self, in: legacyCacheFolder) == nil)

        // 4. InboxHandOffMemory migrates from suite's legacy StateCache folder into suite's LocalStateStore folder
        let handOffKey = PinsStore.name(InboxHandOffMemory.base, "durable-group")
        let handOffEntries = [InboxHandOffMemory.Entry(source: "github|repo:example/durable", target: "main")]
        StateCacheMigration.save(handOffEntries, cacheName: handOffKey, defaults: defaults)
        await CacheWrites.drain()
        let memory = InboxHandOffMemory(group: "durable-group", defaults: defaults)
        #expect(try memory.readEntries() == handOffEntries)
        await CacheWrites.drain()
        let suiteLocalFolder = LocalStateStore.resolvedFolder(for: defaults)
        let suiteCacheFolder = StateCacheMigration.resolvedFolder(for: defaults)
        #expect(LocalStateStore.load(handOffKey, as: [InboxHandOffMemory.Entry].self, in: suiteLocalFolder) == handOffEntries)
        #expect(StateCache.load(handOffKey, as: [InboxHandOffMemory.Entry].self, in: suiteCacheFolder) == nil)
    }

    @Test func personalAgentPrefsRemovesLegacyMigrationFileAfterConsumption() async throws {
        let (defaults, suite) = makeSuite("PersonalAgentLegacyCleanup")
        defer { defaults.removePersistentDomain(forName: suite) }

        var unowned = PersonalAgentPrefs()
        unowned.pins = ["legacy-pin"]
        // Seed unowned legacy prefs so init creates personal-agent-prefs-legacy-migration in LocalStateStore
        NativeStateMigration.writePrefs(try JSON.plainEncoder.encode(unowned), defaults: defaults)
        let store = PersonalAgentPrefsStore(defaults: defaults)
        await CacheWrites.drain()

        let suiteLocalFolder = LocalStateStore.resolvedFolder(for: defaults)
        #expect(
            LocalStateStore.load("personal-agent-prefs-legacy-migration", as: PersonalAgentPrefs.self, in: suiteLocalFolder)?.pins
                == ["legacy-pin"]
        )

        // Loading against an older 404 hub consumes legacyMigrationCache and must remove its on-disk file
        let legacyHub = FakeHub(url: "https://legacy-cleanup.invalid")
        legacyHub.on("GET", "/api/v1/agents/prefs") { _ in throw APIError(status: 404, message: "not found") }
        await store.load(legacyHub.client)
        await CacheWrites.drain()

        #expect(store.prefs.pins == ["legacy-pin"])
        #expect(
            LocalStateStore.load("personal-agent-prefs-legacy-migration", as: PersonalAgentPrefs.self, in: suiteLocalFolder) == nil,
            "consumed legacy migration file must be removed from disk with no residue"
        )
        let persistedLocal = LocalStateStore.load(
            "personal-agent-prefs-local-by-owner",
            as: [String: PersonalAgentPrefs].self,
            in: suiteLocalFolder
        )
        #expect(persistedLocal?["https://legacy-cleanup.invalid\n"]?.pins == ["legacy-pin"])
    }

    @Test func clearingPageStatePreservesDurableLocalStoresAndClearsRebuildableCaches() async throws {
        let token = UUID().uuidString
        let handOffGroup = "clear-survive-\(token)"
        let pinsSuffix = "clear-pins-\(token)"
        let savedShortcuts = ShortcutsTool.Allowlist.all
        #if os(iOS)
        let savedExport = ExportPreferences.load()
        #endif
        let savedReceipts = HeldRetryOffer.read(in: nil)

        defer {
            ShortcutsTool.Allowlist.save(savedShortcuts)
            #if os(iOS)
            ExportPreferences.save(savedExport)
            #endif
            HeldRetryOffer.save(savedReceipts, in: nil)
            InboxHandOffMemory.forget(group: handOffGroup)
            PinsStore.forget(suffix: pinsSuffix)
        }

        // Write durable local-only stores
        let shortcut = ShortcutsTool.Allowed(name: "Durable-\(token)", purpose: "Keep across clear")
        ShortcutsTool.Allowlist.save([shortcut])

        #if os(iOS)
        var exportPrefs = ExportPreferences.default
        exportPrefs.mode = .solidMask
        _ = exportPrefs.addCustomTerms("Redact-\(token)")
        ExportPreferences.save(exportPrefs)
        #endif

        let handOff = InboxHandOffMemory(group: handOffGroup)
        handOff.remember("github|repo:example/\(token)", target: .main)

        let target = HeldActionTarget(
            session: SessionKey(machineID: "mac", sessionID: "s-\(token)"),
            id: "u-\(token)",
            manager: nil,
            pairing: "pair-\(token)",
            credential: "cred-\(token)"
        )
        let msg = UndeliveredMessage(
            id: "u-\(token)",
            text: "hi",
            at: Date(timeIntervalSince1970: 1_700_000_000),
            state: "failed",
            error: "clear draft",
            computer: "mac"
        )
        let offer = try #require(HeldRetryOffer(target, msg))
        HeldRetryOffer.save([offer], in: nil)

        // Write a rebuildable cache (PinsStore) that must remain in Caches/state
        let pins = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: .standard, suffix: pinsSuffix))
        var samplePins = Pins()
        samplePins.sessions = ["m/\(token)"]
        pins.pins = samplePins

        // Clear Settings > Storage > Page State (.pageState)
        await StorageUsage.clear(.pageState)
        await CacheWrites.drain()

        // All durable local-only stores survive intact
        #expect(ShortcutsTool.Allowlist.load() == [shortcut])
        #if os(iOS)
        #expect(ExportPreferences.load() == exportPrefs)
        #endif
        #expect(handOff.recall("github|repo:example/\(token)") == "main")
        #expect(HeldRetryOffer.read(in: nil) == [offer])

        // Rebuildable cache in Caches/state was cleared as intended
        let pinsAfterClear = PinsStore(deps: .init(api: { nil }, report: { _ in }, defaults: .standard, suffix: pinsSuffix))
        #expect(pinsAfterClear.pins == Pins())
    }

    @Test func localStateStoreDispatchesLegacyCleanupOncePerProcess() async throws {
        let (defaults, suite) = makeSuite("LegacyCleanupOnce")
        let durableFolder = try makeTempFolder("LegacyCleanupOnce-dst")
        let legacyCacheFolder = try makeTempFolder("LegacyCleanupOnce-src")
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: durableFolder)
            try? FileManager.default.removeItem(at: legacyCacheFolder)
        }

        struct Entry: Codable, Equatable, Sendable {
            var label: String
        }

        let name = "cleanup-once-entry"
        let v1 = Entry(label: "v1")
        let v2 = Entry(label: "v2")
        StateCache.saveNow(name, v1, in: durableFolder)
        StateCache.saveNow(name, v1, in: legacyCacheFolder)

        // Repeated loads, throwing loads, no-op saves, changed saves, and direct loads dispatch cleanup exactly once.
        for _ in 0..<5 {
            #expect(
                LocalStateStore.loadOrMigrate(
                    name: name,
                    as: Entry.self,
                    defaults: defaults,
                    folder: durableFolder,
                    legacyCacheFolder: legacyCacheFolder
                ) == v1
            )
        }
        await CacheWrites.drain()
        #expect(StateCache.load(name, as: Entry.self, in: legacyCacheFolder) == nil)
        #expect(StateCacheMigration.legacyCleanupCountForTests(cacheName: name, in: legacyCacheFolder) == 1)

        for _ in 0..<3 {
            #expect(
                try LocalStateStore.loadOrMigrateThrowing(
                    name: name,
                    as: Entry.self,
                    defaults: defaults,
                    folder: durableFolder,
                    legacyCacheFolder: legacyCacheFolder
                ) == v1
            )
        }
        #expect(LocalStateStore.save(v1, name: name, defaults: defaults, folder: durableFolder, legacyCacheFolder: legacyCacheFolder))
        for _ in 0..<5 {
            #expect(!LocalStateStore.save(v1, name: name, defaults: defaults, folder: durableFolder, legacyCacheFolder: legacyCacheFolder))
        }
        #expect(LocalStateStore.save(v2, name: name, defaults: defaults, folder: durableFolder, legacyCacheFolder: legacyCacheFolder))
        await CacheWrites.drain()

        for _ in 0..<5 {
            #expect(
                LocalStateStore.loadMigratingFromStateCache(
                    name,
                    as: Entry.self,
                    in: durableFolder,
                    legacyCacheFolder: legacyCacheFolder
                ) == v2
            )
        }
        await CacheWrites.drain()
        #expect(StateCacheMigration.legacyCleanupCountForTests(cacheName: name, in: legacyCacheFolder) == 1)

        // Explicit buffer reset for the legacy folder allows a subsequent cleanup pass.
        StateCacheMigration.resetBuffer(for: legacyCacheFolder)
        #expect(
            LocalStateStore.loadOrMigrate(
                name: name,
                as: Entry.self,
                defaults: defaults,
                folder: durableFolder,
                legacyCacheFolder: legacyCacheFolder
            ) == v2
        )
        await CacheWrites.drain()
        #expect(StateCacheMigration.legacyCleanupCountForTests(cacheName: name, in: legacyCacheFolder) == 2)
    }

    @Test func inboxHandOffMemoryCachesEntriesInMemoryAndUpdatesOnRememberAndForget() async throws {
        let (defaults, suite) = makeSuite("HandOffMemoryCache")
        defer { defaults.removePersistentDomain(forName: suite) }

        let group = "mem-cache"
        let key = PinsStore.name(InboxHandOffMemory.base, group)
        let first = InboxHandOffMemory(group: group, defaults: defaults)
        first.remember("github|repo:example/one", target: .main)
        await CacheWrites.drain()

        // Mutate the on-disk file behind InboxHandOffMemory's back: a new struct instance must serve the in-memory cache.
        let localFolder = try #require(LocalStateStore.resolvedFolder(for: defaults))
        let diskOnly = [InboxHandOffMemory.Entry(source: "github|repo:example/disk-only", target: "new")]
        StateCache.saveNow(key, diskOnly, in: localFolder)

        let second = InboxHandOffMemory(group: group, defaults: defaults)
        #expect(second.recall("github|repo:example/one") == "main")
        #expect(second.recall("github|repo:example/disk-only") == nil)
        #if os(iOS)
        #expect(try second.readEntries().map(\.source) == ["github|repo:example/one"])
        #endif

        // remember updates both the in-memory cache and disk.
        second.remember("github|repo:example/two", target: .newChat)
        #expect(second.recall("github|repo:example/two") == "new")
        await CacheWrites.drain()
        let persisted = LocalStateStore.load(key, as: [InboxHandOffMemory.Entry].self, in: localFolder)
        #expect(persisted?.map(\.source) == ["github|repo:example/two", "github|repo:example/one"])

        // forget clears both in-memory cache and disk.
        InboxHandOffMemory.forget(group: group, defaults: defaults)
        await CacheWrites.drain()
        #expect(InboxHandOffMemory(group: group, defaults: defaults).entries.isEmpty)
        #expect(LocalStateStore.load(key, as: [InboxHandOffMemory.Entry].self, in: localFolder) == nil)
    }
}
