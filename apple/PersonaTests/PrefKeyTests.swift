import Foundation
import os
import PersonaWire
import Testing
@testable import Persona

@MainActor
struct PrefKeyTests {
    private enum SampleMode: String, Equatable, Sendable {
        case auto
        case compact
        case full
    }

    private enum SampleLevel: Int, Equatable, Sendable {
        case low = 1
        case high = 2
    }

    private struct SampleBlob: Codable, Equatable, Sendable {
        var id: String
        var count: Int
        var updatedAt: Date
    }

    private func makeSuite() -> (UserDefaults, String) {
        let name = "PrefKeyTests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defaults.removePersistentDomain(forName: name)
        return (defaults, name)
    }

    private func makeTempFolder() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "PrefKeyTests-\(UUID().uuidString)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    // MARK: - PrefKey typed defaults & round-trips

    @Test func typedDefaultsAndRoundTripsWorkForAllSupportedValueTypes() {
        let (defaults, suite) = makeSuite()
        defer { defaults.removePersistentDomain(forName: suite) }

        let boolKey = PrefKey<Bool>("test.bool", default: true)
        let intKey = PrefKey<Int>("test.int", default: 7)
        let doubleKey = PrefKey<Double>("test.double", default: 2.5)
        let stringKey = PrefKey<String>("test.string", default: "fallback")
        let arrayKey = PrefKey<[String]>("test.array", default: ["a"])
        let dataKey = PrefKey<Data>("test.data", default: Data([1, 2]))
        let modeKey = PrefKey<SampleMode>("test.mode", default: .auto)
        let levelKey = PrefKey<SampleLevel>("test.level", default: .low)
        let optStringKey = PrefKey<String?>("test.optString")
        let optIntKey = PrefKey<Int?>("test.optInt")
        let optDoubleKey = PrefKey<Double?>("test.optDouble")
        let optBoolKey = PrefKey<Bool?>("test.optBool")
        let optModeKey = PrefKey<SampleMode?>.optionalRaw("test.optMode")
        let optLevelKey = PrefKey<SampleLevel?>.optionalRaw("test.optLevel")

        // Defaults when absent
        #expect(defaults.pref(boolKey) == true)
        #expect(defaults.pref(intKey) == 7)
        #expect(defaults.pref(doubleKey) == 2.5)
        #expect(defaults.pref(stringKey) == "fallback")
        #expect(defaults.pref(arrayKey) == ["a"])
        #expect(defaults.pref(dataKey) == Data([1, 2]))
        #expect(defaults.pref(modeKey) == .auto)
        #expect(defaults.pref(levelKey) == .low)
        #expect(defaults.pref(optStringKey) == nil)
        #expect(defaults.pref(optIntKey) == nil)
        #expect(defaults.pref(optDoubleKey) == nil)
        #expect(defaults.pref(optBoolKey) == nil)
        #expect(defaults.pref(optModeKey) == nil)
        #expect(defaults.pref(optLevelKey) == nil)
        #expect(!defaults.hasPref(boolKey))

        // Writes and reads
        #expect(defaults.setPref(false, for: boolKey))
        #expect(defaults.setPref(42, for: intKey))
        #expect(defaults.setPref(9.25, for: doubleKey))
        #expect(defaults.setPref("custom", for: stringKey))
        #expect(defaults.setPref(["x", "y"], for: arrayKey))
        #expect(defaults.setPref(Data([9, 8, 7]), for: dataKey))
        #expect(defaults.setPref(.full, for: modeKey))
        #expect(defaults.setPref(.high, for: levelKey))
        #expect(defaults.setPref("note", for: optStringKey))
        #expect(defaults.setPref(0, for: optIntKey))
        #expect(defaults.setPref(0.0, for: optDoubleKey))
        #expect(defaults.setPref(false, for: optBoolKey))
        #expect(defaults.setPref(.compact, for: optModeKey))
        #expect(defaults.setPref(.high, for: optLevelKey))

        #expect(defaults.hasPref(boolKey))
        #expect(defaults.pref(boolKey) == false)
        #expect(defaults.pref(intKey) == 42)
        #expect(defaults.pref(doubleKey) == 9.25)
        #expect(defaults.pref(stringKey) == "custom")
        #expect(defaults.pref(arrayKey) == ["x", "y"])
        #expect(defaults.pref(dataKey) == Data([9, 8, 7]))
        #expect(defaults.pref(modeKey) == .full)
        #expect(defaults.pref(levelKey) == .high)
        #expect(defaults.pref(optStringKey) == "note")
        #expect(defaults.pref(optIntKey) == 0)
        #expect(defaults.pref(optDoubleKey) == 0.0)
        #expect(defaults.pref(optBoolKey) == false)
        #expect(defaults.pref(optModeKey) == .compact)
        #expect(defaults.pref(optLevelKey) == .high)

        // Setting optional to nil removes the key cleanly
        #expect(defaults.setPref(nil, for: optStringKey))
        #expect(!defaults.hasPref(optStringKey))
        #expect(defaults.pref(optStringKey) == nil)
        // Redundant nil write is suppressed
        #expect(!defaults.setPref(nil, for: optStringKey))

        // Invalid raw values fall back to default
        defaults.set("unknown", forKey: modeKey.name)
        defaults.set(999, forKey: levelKey.name)
        #expect(defaults.pref(modeKey) == .auto)
        #expect(defaults.pref(levelKey) == .low)
    }

    @Test func changeGuardSuppressesRedundantWritesAndNotifications() {
        let (defaults, suite) = makeSuite()
        defer { defaults.removePersistentDomain(forName: suite) }

        let key = PrefKey<String>("test.guarded", default: "initial")
        let notifications = OSAllocatedUnfairLock(initialState: 0)
        let token = NotificationCenter.default.addObserver(
            forName: UserDefaults.didChangeNotification,
            object: defaults,
            queue: nil
        ) { _ in
            notifications.withLock { $0 += 1 }
        }
        defer { NotificationCenter.default.removeObserver(token) }

        // Writing the default value when absent is suppressed
        #expect(!defaults.setPref("initial", for: key))
        #expect(notifications.withLock { $0 } == 0)

        // Writing a changed value writes once
        #expect(defaults.setPref("updated", for: key))
        let countAfterFirstWrite = notifications.withLock { $0 }
        #expect(countAfterFirstWrite >= 1)

        // Writing the identical value again is suppressed
        #expect(!defaults.setPref("updated", for: key))
        #expect(notifications.withLock { $0 } == countAfterFirstWrite)

        // Removing a present key succeeds once; second removal is suppressed
        #expect(defaults.removePref(key))
        let countAfterRemove = notifications.withLock { $0 }
        #expect(countAfterRemove > countAfterFirstWrite)
        #expect(!defaults.removePref(key))
        #expect(notifications.withLock { $0 } == countAfterRemove)
    }

    @Test func launchArgumentStringValuesCoerceAndStillPersistOnSetPref() {
        let (defaults, suite) = makeSuite()
        defer {
            defaults.removeVolatileDomain(forName: UserDefaults.argumentDomain)
            defaults.removePersistentDomain(forName: suite)
        }

        let flagKey = PrefKey<Bool>("test.arg.flag", default: false)
        let countKey = PrefKey<Int?>("test.arg.count")
        let waitKey = PrefKey<Double?>("test.arg.wait")

        defaults.setVolatileDomain(
            [flagKey.name: "YES", countKey.name: "5", waitKey.name: "1.5"],
            forName: UserDefaults.argumentDomain
        )

        #expect(defaults.pref(flagKey) == true)
        #expect(defaults.pref(countKey) == 5)
        #expect(defaults.pref(waitKey) == 1.5)

        // Even though reading returns true from argumentDomain, setPref persists because argumentDomain overrides it.
        #expect(defaults.setPref(true, for: flagKey))
        defaults.removeVolatileDomain(forName: UserDefaults.argumentDomain)
        #expect(defaults.pref(flagKey) == true)
    }

    @Test func setPrefSkipsVolatileDomainCopyOnChangedWritesAndStandardNoOps() {
        final class SpyDefaults: UserDefaults {
            let volatileReads = OSAllocatedUnfairLock(initialState: 0)
            override func volatileDomain(forName domainName: String) -> [String: Any] {
                if domainName == UserDefaults.argumentDomain {
                    volatileReads.withLock { $0 += 1 }
                }
                return super.volatileDomain(forName: domainName)
            }
        }

        let suite = "PrefKeyTests.Spy.\(UUID().uuidString)"
        let spy = SpyDefaults(suiteName: suite)!
        spy.removePersistentDomain(forName: suite)
        defer { spy.removePersistentDomain(forName: suite) }

        let key = PrefKey<String>("test.spy.key", default: "initial")
        // Changed write must NOT copy volatileDomain(forName: argumentDomain).
        #expect(spy.setPref("changed-1", for: key))
        #expect(spy.setPref("changed-2", for: key))
        #expect(spy.volatileReads.withLock { $0 } == 0)

        // Unchanged write on UserDefaults.standard uses the cached launch-argument key set and returns false.
        let standardKey = PrefKey<String>("test.standard.noop.\(UUID().uuidString)", default: "same")
        #expect(!UserDefaults.standard.setPref("same", for: standardKey))
        #expect(UserDefaults.standard.setPref("next", for: standardKey))
        #expect(!UserDefaults.standard.setPref("next", for: standardKey))
        UserDefaults.standard.removePref(standardKey)
    }

    // MARK: - @StoredValue(PrefKey) integration

    @Test func storedValueWithPrefKeySharesBoxAndSyncsWithDefaults() {
        let (defaults, suite) = makeSuite()
        defer { defaults.removePersistentDomain(forName: suite) }

        let key = PrefKey<String>("test.stored.shared", default: "default-val")
        let typed = StoredValue(key, store: defaults)
        let raw = StoredValue(wrappedValue: "default-val", key.name, store: defaults)

        #expect(typed.wrappedValue == "default-val")
        #expect(raw.wrappedValue == "default-val")

        typed.wrappedValue = "from-typed"
        #expect(raw.wrappedValue == "from-typed")
        #expect(defaults.pref(key) == "from-typed")

        // Binding write updates both wrappers and backing defaults
        typed.projectedValue.wrappedValue = "from-binding"
        #expect(raw.wrappedValue == "from-binding")
        #expect(defaults.pref(key) == "from-binding")
    }

    // MARK: - StateCacheMigration

    @Test func stateCacheMigrationMovesLegacyJSONBlobOnceAndIsIdempotent() async throws {
        let (defaults, suite) = makeSuite()
        let folder = try makeTempFolder()
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: folder)
        }

        let legacyKey = "legacy.sample.blob"
        let cacheName = "sample-blob"
        let expected = SampleBlob(id: "alpha", count: 3, updatedAt: Date(timeIntervalSince1970: 1_700_000_000))

        // Seed legacy blob encoded with plain JSONEncoder (e.g. deferredToDate)
        let legacyData = try JSONEncoder().encode(expected)
        defaults.set(legacyData, forKey: legacyKey)

        // First load migrates asynchronously to StateCache and is immediately readable via the write-through buffer
        let first = StateCacheMigration.loadOrMigrate(
            cacheName: cacheName,
            as: SampleBlob.self,
            legacyKeys: [legacyKey],
            defaults: defaults,
            folder: folder,
            legacyDecoder: JSON.plainDecoder
        )
        #expect(first == expected)
        let beforeDrain = StateCacheMigration.loadOrMigrate(
            cacheName: cacheName,
            as: SampleBlob.self,
            legacyKeys: [legacyKey],
            defaults: defaults,
            folder: folder,
            legacyDecoder: JSON.plainDecoder
        )
        #expect(beforeDrain == expected)

        await CacheWrites.drain()
        #expect(defaults.object(forKey: legacyKey) == nil, "legacy key must be cleaned up after confirmed StateCache write")
        #expect(StateCache.load(cacheName, as: SampleBlob.self, in: folder) == expected)

        // Second load reads directly from StateCache (idempotent)
        let second = StateCacheMigration.loadOrMigrate(
            cacheName: cacheName,
            as: SampleBlob.self,
            legacyKeys: [legacyKey],
            defaults: defaults,
            folder: folder,
            legacyDecoder: JSON.plainDecoder
        )
        #expect(second == expected)

        // Even if a stale value reappears in UserDefaults, StateCache wins and sweeps the stale legacy key
        let stale = SampleBlob(id: "stale", count: 0, updatedAt: Date(timeIntervalSince1970: 1_600_000_000))
        defaults.set(try JSONEncoder().encode(stale), forKey: legacyKey)
        let third = StateCacheMigration.loadOrMigrate(
            cacheName: cacheName,
            as: SampleBlob.self,
            legacyKeys: [legacyKey],
            defaults: defaults,
            folder: folder,
            legacyDecoder: JSON.plainDecoder
        )
        #expect(third == expected)
        #expect(defaults.object(forKey: legacyKey) == nil)
    }

    @Test func stateCacheMigrationSaveReadAfterWriteRemoveAndChangeGuard() async throws {
        let (defaults, suite) = makeSuite()
        let folder = try makeTempFolder()
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: folder)
        }

        let cacheName = "save-cycle"
        let legacyKey = "legacy.save.cycle"
        let v1 = SampleBlob(id: "one", count: 1, updatedAt: Date(timeIntervalSince1970: 1_700_000_100))
        let v2 = SampleBlob(id: "two", count: 2, updatedAt: Date(timeIntervalSince1970: 1_700_000_200))

        // Async save is immediately readable through the in-flight write-through buffer
        #expect(StateCacheMigration.save(v1, cacheName: cacheName, legacyKeys: [legacyKey], defaults: defaults, folder: folder))
        #expect(StateCacheMigration.loadOrMigrate(cacheName: cacheName, as: SampleBlob.self, legacyKeys: [legacyKey], defaults: defaults, folder: folder) == v1)

        // Identical payload is skipped by change guard
        #expect(!StateCacheMigration.save(v1, cacheName: cacheName, legacyKeys: [legacyKey], defaults: defaults, folder: folder))

        // Updated payload queues a new write and is immediately readable
        #expect(StateCacheMigration.save(v2, cacheName: cacheName, legacyKeys: [legacyKey], defaults: defaults, folder: folder))
        #expect(StateCacheMigration.loadOrMigrate(cacheName: cacheName, as: SampleBlob.self, legacyKeys: [legacyKey], defaults: defaults, folder: folder) == v2)

        await CacheWrites.drain()
        #expect(StateCache.load(cacheName, as: SampleBlob.self, in: folder) == v2)

        // Remove immediately hides value and deletes file after drain
        StateCacheMigration.remove(cacheName: cacheName, legacyKeys: [legacyKey], defaults: defaults, folder: folder)
        #expect(StateCacheMigration.loadOrMigrate(cacheName: cacheName, as: SampleBlob.self, legacyKeys: [legacyKey], defaults: defaults, folder: folder) == nil)
        await CacheWrites.drain()
        #expect(StateCache.load(cacheName, as: SampleBlob.self, in: folder) == nil)

        // Saving v2 again after removal succeeds (not suppressed by pre-removal bytes)
        #expect(StateCacheMigration.save(v2, cacheName: cacheName, legacyKeys: [legacyKey], defaults: defaults, folder: folder))
        await CacheWrites.drain()
        #expect(StateCache.load(cacheName, as: SampleBlob.self, in: folder) == v2)
    }

    @Test func stateCacheMigrationThrowingSurfacesCorruptLegacyAndCorruptDiskData() throws {
        let (defaults, suite) = makeSuite()
        let folder = try makeTempFolder()
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: folder)
        }

        let cacheName = "corrupt-check"
        let legacyKey = "legacy.corrupt"

        // Empty store returns nil cleanly
        let empty = try StateCacheMigration.loadOrMigrateThrowing(
            cacheName: cacheName,
            as: SampleBlob.self,
            legacyKeys: [legacyKey],
            defaults: defaults,
            folder: folder
        )
        #expect(empty == nil)

        // Corrupt legacy UserDefaults data throws and preserves the key untouched
        defaults.set(Data("{not-json".utf8), forKey: legacyKey)
        #expect(throws: StateCacheMigrationError.corruptData) {
            _ = try StateCacheMigration.loadOrMigrateThrowing(
                cacheName: cacheName,
                as: SampleBlob.self,
                legacyKeys: [legacyKey],
                defaults: defaults,
                folder: folder
            )
        }
        #expect(defaults.data(forKey: legacyKey) != nil)

        // Wrong legacy type (non-Data) also throws
        defaults.set("wrong-type", forKey: legacyKey)
        #expect(throws: StateCacheMigrationError.corruptData) {
            _ = try StateCacheMigration.loadOrMigrateThrowing(
                cacheName: cacheName,
                as: SampleBlob.self,
                legacyKeys: [legacyKey],
                defaults: defaults,
                folder: folder
            )
        }

        // Corrupt disk file in StateCache throws
        defaults.removeObject(forKey: legacyKey)
        try Data("bad-json".utf8).write(to: folder.appending(path: "\(cacheName).json"))
        #expect(throws: StateCacheMigrationError.corruptData) {
            _ = try StateCacheMigration.loadOrMigrateThrowing(
                cacheName: cacheName,
                as: SampleBlob.self,
                legacyKeys: [legacyKey],
                defaults: defaults,
                folder: folder
            )
        }
    }

    @Test func stateCacheMigrationIsolatesSeparateUserDefaultsSuites() async {
        let (suiteA, nameA) = makeSuite()
        let (suiteB, nameB) = makeSuite()
        defer {
            suiteA.removePersistentDomain(forName: nameA)
            suiteB.removePersistentDomain(forName: nameB)
        }

        let a = SampleBlob(id: "A", count: 1, updatedAt: Date(timeIntervalSince1970: 1_700_000_000))
        let b = SampleBlob(id: "B", count: 2, updatedAt: Date(timeIntervalSince1970: 1_700_000_001))

        StateCacheMigration.save(a, cacheName: "shared-name", defaults: suiteA)
        StateCacheMigration.save(b, cacheName: "shared-name", defaults: suiteB)

        #expect(StateCacheMigration.loadOrMigrate(cacheName: "shared-name", as: SampleBlob.self, legacyKeys: [], defaults: suiteA) == a)
        #expect(StateCacheMigration.loadOrMigrate(cacheName: "shared-name", as: SampleBlob.self, legacyKeys: [], defaults: suiteB) == b)

        await CacheWrites.drain()
        #expect(StateCacheMigration.loadOrMigrate(cacheName: "shared-name", as: SampleBlob.self, legacyKeys: [], defaults: suiteA) == a)
        #expect(StateCacheMigration.loadOrMigrate(cacheName: "shared-name", as: SampleBlob.self, legacyKeys: [], defaults: suiteB) == b)
    }

    @Test func stateCacheMigrationEncodesExactlyOnceOnSaveAndMigration() async throws {
        let (defaults, suite) = makeSuite()
        let durableFolder = try makeTempFolder()
        let legacyCacheFolder = try makeTempFolder()
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: durableFolder)
            try? FileManager.default.removeItem(at: legacyCacheFolder)
        }

        let counter = OSAllocatedUnfairLock(initialState: 0)
        struct CountingPayload: Codable, Equatable, Sendable {
            let value: String
            let onEncode: (@Sendable () -> Void)?

            enum CodingKeys: String, CodingKey { case value }

            init(value: String, onEncode: (@Sendable () -> Void)? = nil) {
                self.value = value
                self.onEncode = onEncode
            }

            init(from decoder: any Decoder) throws {
                let container = try decoder.container(keyedBy: CodingKeys.self)
                value = try container.decode(String.self, forKey: .value)
                onEncode = nil
            }

            func encode(to encoder: any Encoder) throws {
                onEncode?()
                var container = encoder.container(keyedBy: CodingKeys.self)
                try container.encode(value, forKey: .value)
            }

            static func == (lhs: Self, rhs: Self) -> Bool { lhs.value == rhs.value }
        }

        // Async save encodes once
        let asyncPayload = CountingPayload(value: "async-once") { counter.withLock { $0 += 1 } }
        #expect(StateCacheMigration.save(asyncPayload, cacheName: "count-async", defaults: defaults, folder: durableFolder))
        await CacheWrites.drain()
        #expect(counter.withLock { $0 } == 1)
        #expect(StateCache.load("count-async", as: CountingPayload.self, in: durableFolder)?.value == "async-once")

        // Synchronous save encodes once
        counter.withLock { $0 = 0 }
        let syncPayload = CountingPayload(value: "sync-once") { counter.withLock { $0 += 1 } }
        #expect(StateCacheMigration.save(syncPayload, cacheName: "count-sync", defaults: defaults, folder: durableFolder, synchronous: true))
        #expect(counter.withLock { $0 } == 1)
        #expect(StateCache.load("count-sync", as: CountingPayload.self, in: durableFolder)?.value == "sync-once")

        // One-time migration from legacy UserDefaults encodes once
        struct MigrationBlob: Codable, Equatable, Sendable {
            static let encodes = OSAllocatedUnfairLock(initialState: 0)
            let label: String
            enum CodingKeys: String, CodingKey { case label }
            init(label: String) { self.label = label }
            init(from decoder: any Decoder) throws {
                let c = try decoder.container(keyedBy: CodingKeys.self)
                label = try c.decode(String.self, forKey: .label)
            }
            func encode(to encoder: any Encoder) throws {
                Self.encodes.withLock { $0 += 1 }
                var c = encoder.container(keyedBy: CodingKeys.self)
                try c.encode(label, forKey: .label)
            }
        }

        let seedData = try JSONEncoder().encode(["label": "from-defaults"])
        defaults.set(seedData, forKey: "legacy.single-encode")
        MigrationBlob.encodes.withLock { $0 = 0 }
        let migratedFromDefaults = StateCacheMigration.loadOrMigrate(
            cacheName: "single-encode-defaults",
            as: MigrationBlob.self,
            legacyKeys: ["legacy.single-encode"],
            defaults: defaults,
            folder: durableFolder
        )
        await CacheWrites.drain()
        #expect(migratedFromDefaults?.label == "from-defaults")
        #expect(MigrationBlob.encodes.withLock { $0 } == 1)
        #expect(defaults.object(forKey: "legacy.single-encode") == nil)

        // One-time migration from legacy Caches/state folder into LocalStateStore also encodes once
        let cacheSeedData = try JSONEncoder().encode(["label": "from-cache"])
        let legacyFile = try #require(StateCache.fileURL("single-encode-cache", in: legacyCacheFolder))
        try cacheSeedData.write(to: legacyFile, options: .atomic)
        MigrationBlob.encodes.withLock { $0 = 0 }
        let migratedFromCache = LocalStateStore.loadOrMigrate(
            name: "single-encode-cache",
            as: MigrationBlob.self,
            defaults: defaults,
            folder: durableFolder,
            legacyCacheFolder: legacyCacheFolder
        )
        await CacheWrites.drain()
        #expect(migratedFromCache?.label == "from-cache")
        #expect(MigrationBlob.encodes.withLock { $0 } == 1)
        #expect(!FileManager.default.fileExists(atPath: legacyFile.path))
        #expect(StateCache.load("single-encode-cache", as: MigrationBlob.self, in: durableFolder)?.label == "from-cache")
    }

    @Test func stateCacheMigrationResetBufferAllowsRewriteAfterExternalClear() async throws {
        let (defaults, suite) = makeSuite()
        let folder = try makeTempFolder()
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: folder)
        }

        let v1 = SampleBlob(id: "reset-test", count: 1, updatedAt: Date(timeIntervalSince1970: 1_700_000_000))
        #expect(StateCacheMigration.save(v1, cacheName: "reset-entry", defaults: defaults, folder: folder))
        await CacheWrites.drain()

        // Simulate clearing the cache directory externally, followed by resetBuffer()
        let file = try #require(StateCache.fileURL("reset-entry", in: folder))
        try FileManager.default.removeItem(at: file)
        StateCacheMigration.resetBuffer(for: folder)

        // Saving the same value again must not be suppressed by stale hash state
        #expect(StateCacheMigration.save(v1, cacheName: "reset-entry", defaults: defaults, folder: folder))
        await CacheWrites.drain()
        #expect(StateCache.load("reset-entry", as: SampleBlob.self, in: folder) == v1)
    }

    @Test func localStateStoreMigratesFromLegacyCacheAndUserDefaultsAndRejectsCorruptData() async throws {
        let (defaults, suite) = makeSuite()
        let durableFolder = try makeTempFolder()
        let legacyCacheFolder = try makeTempFolder()
        defer {
            defaults.removePersistentDomain(forName: suite)
            try? FileManager.default.removeItem(at: durableFolder)
            try? FileManager.default.removeItem(at: legacyCacheFolder)
        }

        // Default directory lives in Application Support/persona-local-state (not Caches/state)
        let defaultDir = try #require(LocalStateStore.defaultDirectory())
        #expect(defaultDir.lastPathComponent == LocalStateStore.directoryName)
        #expect(defaultDir.path.contains("Application Support"))
        #expect(!defaultDir.path.contains("/Caches/"))

        // 1. Migrates from legacy Caches/state file and deletes the old cache file after durable write
        let fromCache = SampleBlob(id: "cache-mig", count: 5, updatedAt: Date(timeIntervalSince1970: 1_700_000_005))
        StateCache.saveNow("blob-from-cache", fromCache, in: legacyCacheFolder)
        let loadedFromCache = LocalStateStore.loadOrMigrate(
            name: "blob-from-cache",
            as: SampleBlob.self,
            legacyKeys: ["legacy.blob.cache"],
            defaults: defaults,
            folder: durableFolder,
            legacyCacheFolder: legacyCacheFolder
        )
        #expect(loadedFromCache == fromCache)
        await CacheWrites.drain()
        #expect(LocalStateStore.load("blob-from-cache", as: SampleBlob.self, in: durableFolder) == fromCache)
        #expect(StateCache.load("blob-from-cache", as: SampleBlob.self, in: legacyCacheFolder) == nil)

        // 2. Corrupt legacy cache file throws StateCacheMigrationError.corruptData in throwing variant
        let corruptLegacyFile = try #require(StateCache.fileURL("corrupt-cache", in: legacyCacheFolder))
        try Data("{broken".utf8).write(to: corruptLegacyFile, options: .atomic)
        #expect(throws: StateCacheMigrationError.corruptData) {
            _ = try LocalStateStore.loadOrMigrateThrowing(
                name: "corrupt-cache",
                as: SampleBlob.self,
                legacyKeys: [],
                defaults: defaults,
                folder: durableFolder,
                legacyCacheFolder: legacyCacheFolder
            )
        }

        // 3. Direct off-main migration helper moves legacy Caches/state file into durable folder
        let directValue = SampleBlob(id: "direct-mig", count: 9, updatedAt: Date(timeIntervalSince1970: 1_700_000_009))
        StateCache.saveNow("direct-entry", directValue, in: legacyCacheFolder)
        let loadedDirect = LocalStateStore.loadMigratingFromStateCache(
            "direct-entry",
            as: SampleBlob.self,
            in: durableFolder,
            legacyCacheFolder: legacyCacheFolder
        )
        #expect(loadedDirect == directValue)
        await CacheWrites.drain()
        #expect(LocalStateStore.load("direct-entry", as: SampleBlob.self, in: durableFolder) == directValue)
        #expect(StateCache.load("direct-entry", as: SampleBlob.self, in: legacyCacheFolder) == nil)
    }
}
