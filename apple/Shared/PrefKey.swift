import CryptoKit
import Foundation
import os
import PersonaWire

/// A strongly typed `UserDefaults` preference key holding its storage key name, default value, and typed codec.
///
/// Centralizing keys as `PrefKey<Value>` definitions eliminates repeated string literals, silent typo risk, and
/// divergent default values across views and services. Use `UserDefaults.pref(_:)`, `UserDefaults.setPref(_:for:)`,
/// `UserDefaults.removePref(_:)`, or `@StoredValue(.someKey)` in SwiftUI views.
nonisolated struct PrefKey<Value: Equatable & Sendable>: Sendable {
    let name: String
    let defaultValue: Value
    let readRaw: @Sendable (UserDefaults) -> Value
    let writeRaw: @Sendable (UserDefaults, Value) -> Void

    init(
        _ name: String,
        default defaultValue: Value,
        read: @escaping @Sendable (UserDefaults) -> Value,
        write: @escaping @Sendable (UserDefaults, Value) -> Void
    ) {
        self.name = name
        self.defaultValue = defaultValue
        self.readRaw = read
        self.writeRaw = write
    }
}

// Booleans and numbers use `bool(forKey:)`, `integer(forKey:)`, and `double(forKey:)` when the key exists, matching
// `@StoredValue`: launch arguments live as strings in `UserDefaults.argumentDomain` ("-flag YES"),
// which `as? Bool` would silently turn into the default (#2147).
nonisolated extension PrefKey where Value == Bool {
    init(_ name: String, default defaultValue: Bool = false) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.bool(forKey: name) },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == Int {
    init(_ name: String, default defaultValue: Int = 0) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.integer(forKey: name) },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == Double {
    init(_ name: String, default defaultValue: Double = 0) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.double(forKey: name) },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == String {
    init(_ name: String, default defaultValue: String = "") {
        self.init(
            name,
            default: defaultValue,
            read: { $0.string(forKey: name) ?? defaultValue },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == [String] {
    init(_ name: String, default defaultValue: [String] = []) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.stringArray(forKey: name) ?? defaultValue },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == [String: String] {
    init(_ name: String, default defaultValue: [String: String] = [:]) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.dictionary(forKey: name)?.compactMapValues { $0 as? String } ?? defaultValue },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == Data {
    init(_ name: String, default defaultValue: Data = Data()) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.data(forKey: name) ?? defaultValue },
            write: { $0.set($1, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value == Bool? {
    init(_ name: String, default defaultValue: Bool? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.bool(forKey: name) },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value == Int? {
    init(_ name: String, default defaultValue: Int? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.integer(forKey: name) },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value == Double? {
    init(_ name: String, default defaultValue: Double? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : $0.double(forKey: name) },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value == String? {
    init(_ name: String, default defaultValue: String? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.string(forKey: name) ?? defaultValue },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value == [String]? {
    init(_ name: String, default defaultValue: [String]? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.stringArray(forKey: name) ?? defaultValue },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value == Data? {
    init(_ name: String, default defaultValue: Data? = nil) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.data(forKey: name) ?? defaultValue },
            write: { store, value in
                if let value { store.set(value, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

nonisolated extension PrefKey where Value: RawRepresentable, Value.RawValue == String {
    init(_ name: String, default defaultValue: Value) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.string(forKey: name).flatMap(Value.init(rawValue:)) ?? defaultValue },
            write: { $0.set($1.rawValue, forKey: name) }
        )
    }
}

nonisolated extension PrefKey where Value: RawRepresentable, Value.RawValue == Int {
    init(_ name: String, default defaultValue: Value) {
        self.init(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : Value(rawValue: $0.integer(forKey: name)) ?? defaultValue },
            write: { $0.set($1.rawValue, forKey: name) }
        )
    }
}

nonisolated extension PrefKey {
    static func optionalRaw<Raw: RawRepresentable & Equatable & Sendable>(
        _ name: String,
        default defaultValue: Raw? = nil
    ) -> PrefKey<Raw?> where Value == Raw?, Raw.RawValue == String {
        PrefKey<Raw?>(
            name,
            default: defaultValue,
            read: { $0.string(forKey: name).flatMap(Raw.init(rawValue:)) ?? defaultValue },
            write: { store, value in
                if let value { store.set(value.rawValue, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }

    static func optionalRaw<Raw: RawRepresentable & Equatable & Sendable>(
        _ name: String,
        default defaultValue: Raw? = nil
    ) -> PrefKey<Raw?> where Value == Raw?, Raw.RawValue == Int {
        PrefKey<Raw?>(
            name,
            default: defaultValue,
            read: { $0.object(forKey: name) == nil ? defaultValue : Raw(rawValue: $0.integer(forKey: name)) ?? defaultValue },
            write: { store, value in
                if let value { store.set(value.rawValue, forKey: name) } else { store.removeObject(forKey: name) }
            }
        )
    }
}

// MARK: - Typed, change-guarded UserDefaults access

private nonisolated enum ArgumentDomainCache {
    /// Launch arguments for `UserDefaults.standard` are fixed at process start; cache their key set once so no-op
    /// `setPref` calls never repeatedly bridge `NSArgumentDomain` from Foundation.
    static let standardKeys: Set<String> = Set(
        UserDefaults.standard.volatileDomain(forName: UserDefaults.argumentDomain).keys
    )
}

nonisolated extension UserDefaults {
    /// Reads the typed preference value or its declared default when unset.
    func pref<Value>(_ key: PrefKey<Value>) -> Value {
        key.readRaw(self)
    }

    /// Returns whether any value is currently stored or overridden for `key`.
    func hasPref<Value>(_ key: PrefKey<Value>) -> Bool {
        object(forKey: key.name) != nil
    }

    /// Writes `value` only when it differs from the current value (or when `UserDefaults.argumentDomain` overrides
    /// `key`, matching `StoredValueBox.set` so UI-test launch arguments do not leave stale persisted values behind,
    /// #4206). Avoiding redundant writes prevents unnecessary `UserDefaults.didChangeNotification` broadcasts and
    /// preferences-daemon IPC (docs/apple/performance.md, P2).
    ///
    /// - Returns: `true` when a write occurred; `false` when the value was already unchanged.
    @discardableResult
    func setPref<Value>(_ value: Value, for key: PrefKey<Value>) -> Bool {
        if key.readRaw(self) != value {
            key.writeRaw(self, value)
            return true
        }
        let overridden = self === UserDefaults.standard
            ? ArgumentDomainCache.standardKeys.contains(key.name)
            : volatileDomain(forName: UserDefaults.argumentDomain)[key.name] != nil
        guard overridden else { return false }
        key.writeRaw(self, value)
        return true
    }

    /// Removes `key` only when it is currently present.
    ///
    /// - Returns: `true` when a removal occurred; `false` when the key was already absent.
    @discardableResult
    func removePref<Value>(_ key: PrefKey<Value>) -> Bool {
        guard object(forKey: key.name) != nil else { return false }
        removeObject(forKey: key.name)
        return true
    }
}

// MARK: - Smooth JSON-blob migration from UserDefaults to StateCache

nonisolated enum StateCacheMigrationError: Error, Equatable, Sendable {
    case corruptData
}

/// Bridges legacy `UserDefaults` JSON blobs (and optional legacy `Caches/state/` entries) into file-backed storage
/// with one-time, crash-safe migration, legacy cleanup, change-guarded writes, and an in-flight write-through buffer
/// so immediate synchronous reads observe queued off-main `CacheWrites` without blocking the main actor
/// (docs/apple/performance.md, P1 & P2).
nonisolated enum StateCacheMigration {
    private static let suiteFolderMarkerKey = "_persona.stateCacheSuiteFolder"
    private static let maxTrackedHashes = 256

    /// `UserDefaults` is documented thread-safe by Foundation; box it explicitly for `@Sendable` `CacheWrites` work.
    private final class SendableDefaultsBox: @unchecked Sendable {
        let defaults: UserDefaults
        init(_ defaults: UserDefaults) { self.defaults = defaults }
    }

    private enum PendingEntry: Sendable {
        case data(Data, generation: UInt64)
        case removed(generation: UInt64)

        var generation: UInt64 {
            switch self {
            case .data(_, let generation), .removed(let generation): generation
            }
        }
    }

    private struct BufferState: Sendable {
        var nextGeneration: UInt64 = 1
        var pending: [String: PendingEntry] = [:]
        var lastSavedHashes: [String: SHA256.Digest] = [:]
        var cleanedLegacyKeys: Set<String> = []
        #if DEBUG
        var legacyCleanupCountsForTests: [String: Int] = [:]
        #endif

        mutating func recordHash(_ hash: SHA256.Digest, for key: String) {
            if lastSavedHashes[key] == nil, lastSavedHashes.count >= StateCacheMigration.maxTrackedHashes {
                lastSavedHashes.removeAll(keepingCapacity: true)
            }
            lastSavedHashes[key] = hash
        }

        mutating func recordCleanedLegacyKey(_ key: String) {
            if !cleanedLegacyKeys.contains(key), cleanedLegacyKeys.count >= StateCacheMigration.maxTrackedHashes {
                cleanedLegacyKeys.removeAll(keepingCapacity: true)
            }
            cleanedLegacyKeys.insert(key)
        }
    }

    private static let buffer = OSAllocatedUnfairLock(initialState: BufferState())

    #if DEBUG
    static func legacyCleanupCountForTests(cacheName: String, in legacyFolder: URL) -> Int {
        let legacyKey = bufferKey(cacheName, in: legacyFolder)
        return buffer.withLock { $0.legacyCleanupCountsForTests[legacyKey, default: 0] }
    }
    #endif

    /// Clears buffered write-through entries and saved content hashes.
    ///
    /// Pass a specific `folder` to clear only entries targeting that directory, or `nil` to clear the entire buffer
    /// (called by `StorageUsage.clear(.pageState)` after `await CacheWrites.drain()`).
    static func resetBuffer(for folder: URL? = nil) {
        let prefix = folder.map { "\($0.standardizedFileURL.path)|" }
        buffer.withLock { state in
            if let prefix {
                state.pending = state.pending.filter { !$0.key.hasPrefix(prefix) }
                state.lastSavedHashes = state.lastSavedHashes.filter { !$0.key.hasPrefix(prefix) }
                state.cleanedLegacyKeys = state.cleanedLegacyKeys.filter { !$0.hasPrefix(prefix) }
            } else {
                state.pending.removeAll()
                state.lastSavedHashes.removeAll()
                state.cleanedLegacyKeys.removeAll()
            }
        }
    }

    /// Resolves the `StateCache` directory:
    /// - Explicit `folder` wins (e.g. `AppModel.stateFolder` in tests).
    /// - `UserDefaults.standard` maps to `nil` (the default `Caches/state/` directory).
    /// - An isolated `UserDefaults(suiteName:)` gets a dedicated per-suite temporary folder so parallel unit tests
    ///   using separate suites never collide or pollute the default cache directory.
    static func resolvedFolder(for defaults: UserDefaults, explicit: URL? = nil) -> URL? {
        if let explicit { return explicit }
        if defaults === UserDefaults.standard { return nil }
        let suiteID: String
        if let existing = defaults.string(forKey: suiteFolderMarkerKey), !existing.isEmpty {
            suiteID = existing
        } else {
            let fresh = UUID().uuidString
            defaults.set(fresh, forKey: suiteFolderMarkerKey)
            suiteID = fresh
        }
        return FileManager.default.temporaryDirectory
            .appending(path: "persona-state-cache-suites", directoryHint: .isDirectory)
            .appending(path: suiteID, directoryHint: .isDirectory)
    }

    private static func normalizedFolderPath(_ folder: URL?) -> String {
        (folder ?? StateCache.defaultDirectory())?.standardizedFileURL.path ?? "<default>"
    }

    private static func bufferKey(_ cacheName: String, in folder: URL?) -> String {
        "\(normalizedFolderPath(folder))|\(cacheName)"
    }

    private static func hasDistinctLegacyCache(targetFolder: URL?, legacyCacheFolder: URL?, cacheName: String, legacyCacheName: String) -> Bool {
        guard let legacyCacheFolder else { return false }
        return normalizedFolderPath(targetFolder) != normalizedFolderPath(legacyCacheFolder) || cacheName != legacyCacheName
    }

    private static func contentHash(_ data: Data) -> SHA256.Digest {
        SHA256.hash(data: data)
    }

    private static func removeLegacyKeys(_ legacyKeys: [String], from defaults: UserDefaults) {
        for key in legacyKeys where defaults.object(forKey: key) != nil {
            defaults.removeObject(forKey: key)
        }
    }

    /// Claims one-time per-process cleanup of a legacy cache file in `legacyFolder`, returning `true` only the first
    /// time (or after a newer buffered write targets that key) so repeated hits do not re-dispatch `FileManager` I/O.
    static func claimLegacyCleanupOnce(cacheName: String, in legacyFolder: URL) -> Bool {
        let legacyKey = bufferKey(cacheName, in: legacyFolder)
        return buffer.withLock { state in
            if state.cleanedLegacyKeys.contains(legacyKey) {
                if case .data = state.pending[legacyKey] {
                    // A newer buffered write targeting legacyKey still needs cleanup.
                } else {
                    return false
                }
            }
            state.recordCleanedLegacyKey(legacyKey)
            #if DEBUG
            state.legacyCleanupCountsForTests[legacyKey, default: 0] += 1
            #endif
            return true
        }
    }

    /// Marks a legacy cache key as already cleaned after an off-main migration deleted its legacy file.
    static func markLegacyCleaned(cacheName: String, in legacyFolder: URL) {
        let legacyKey = bufferKey(cacheName, in: legacyFolder)
        buffer.withLock { state in
            if case .data = state.pending[legacyKey] { return }
            state.recordCleanedLegacyKey(legacyKey)
        }
    }

    private static func scheduleLegacyCacheCleanup(
        cacheName: String,
        legacyCacheName: String,
        targetFolder: URL?,
        legacyCacheFolder: URL?,
        synchronous: Bool = false
    ) {
        guard hasDistinctLegacyCache(
            targetFolder: targetFolder,
            legacyCacheFolder: legacyCacheFolder,
            cacheName: cacheName,
            legacyCacheName: legacyCacheName
        ), let legacyCacheFolder else { return }

        let legacyKey = bufferKey(legacyCacheName, in: legacyCacheFolder)
        let generation: UInt64? = buffer.withLock { state in
            if state.cleanedLegacyKeys.contains(legacyKey) {
                if case .data = state.pending[legacyKey] {
                    // A newer buffered write targeting legacyKey still needs cleanup.
                } else {
                    return nil
                }
            }
            state.recordCleanedLegacyKey(legacyKey)
            #if DEBUG
            state.legacyCleanupCountsForTests[legacyKey, default: 0] += 1
            #endif
            let gen = state.nextGeneration
            state.nextGeneration &+= 1
            state.lastSavedHashes.removeValue(forKey: legacyKey)
            if synchronous {
                state.pending.removeValue(forKey: legacyKey)
            } else {
                state.pending[legacyKey] = .removed(generation: gen)
            }
            return gen
        }
        guard let generation else { return }

        if synchronous {
            if let legacyURL = StateCache.fileURL(legacyCacheName, in: legacyCacheFolder) {
                try? FileManager.default.removeItem(at: legacyURL)
            }
        } else {
            StateCache.removeInWriteOrder(legacyCacheName, in: legacyCacheFolder)
            CacheWrites.enqueue {
                buffer.withLock { state in
                    if state.pending[legacyKey]?.generation == generation {
                        state.pending.removeValue(forKey: legacyKey)
                    }
                }
            }
        }
    }

    /// Loads `cacheName` from `StateCache` (or `folder`), migrating once from an optional legacy `Caches/state/` file
    /// or the first readable legacy `UserDefaults` key when the target store does not yet have a value.
    /// Returns `nil` when no store holds a valid value.
    static func loadOrMigrate<T: Codable & Sendable>(
        cacheName: String,
        as type: T.Type = T.self,
        legacyCacheName: String? = nil,
        legacyKeys: [String],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        legacyCacheFolder: URL? = nil,
        legacyDecoder: JSONDecoder = JSON.decoder
    ) -> T? {
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let resolvedLegacyCacheName = legacyCacheName ?? cacheName
        let key = bufferKey(cacheName, in: targetFolder)

        if let pending = buffer.withLock({ $0.pending[key] }) {
            switch pending {
            case .removed:
                return nil
            case .data(let data, _):
                return try? JSON.decoder.decode(T.self, from: data)
            }
        }

        if let cached = StateCache.load(cacheName, as: T.self, in: targetFolder) {
            removeLegacyKeys(legacyKeys, from: defaults)
            scheduleLegacyCacheCleanup(
                cacheName: cacheName,
                legacyCacheName: resolvedLegacyCacheName,
                targetFolder: targetFolder,
                legacyCacheFolder: legacyCacheFolder
            )
            return cached
        }

        if hasDistinctLegacyCache(
            targetFolder: targetFolder,
            legacyCacheFolder: legacyCacheFolder,
            cacheName: cacheName,
            legacyCacheName: resolvedLegacyCacheName
        ), let legacyCacheFolder {
            let legacyKey = bufferKey(resolvedLegacyCacheName, in: legacyCacheFolder)
            if let legacyPending = buffer.withLock({ $0.pending[legacyKey] }) {
                switch legacyPending {
                case .removed:
                    break
                case .data(let data, _):
                    if let decoded = try? JSON.decoder.decode(T.self, from: data) {
                        persistMigrated(
                            decoded,
                            cacheName: cacheName,
                            legacyCacheName: resolvedLegacyCacheName,
                            legacyKeys: legacyKeys,
                            defaults: defaults,
                            folder: targetFolder,
                            legacyCacheFolder: legacyCacheFolder,
                            key: key
                        )
                        return decoded
                    }
                }
            } else if let legacyCached = StateCache.load(resolvedLegacyCacheName, as: T.self, in: legacyCacheFolder) {
                persistMigrated(
                    legacyCached,
                    cacheName: cacheName,
                    legacyCacheName: resolvedLegacyCacheName,
                    legacyKeys: legacyKeys,
                    defaults: defaults,
                    folder: targetFolder,
                    legacyCacheFolder: legacyCacheFolder,
                    key: key
                )
                return legacyCached
            }
        }

        for legacyKey in legacyKeys {
            guard let data = defaults.data(forKey: legacyKey),
                  let decoded = try? legacyDecoder.decode(T.self, from: data) else { continue }
            persistMigrated(
                decoded,
                cacheName: cacheName,
                legacyCacheName: resolvedLegacyCacheName,
                legacyKeys: legacyKeys,
                defaults: defaults,
                folder: targetFolder,
                legacyCacheFolder: legacyCacheFolder,
                key: key
            )
            return decoded
        }
        return nil
    }

    /// Throwing variant of `loadOrMigrate` for callers where unreadable/corrupt stored data must surface an error
    /// rather than silently falling back to an empty default (for example `InboxHandOffMemory.readEntries()`).
    static func loadOrMigrateThrowing<T: Codable & Sendable>(
        cacheName: String,
        as type: T.Type = T.self,
        legacyCacheName: String? = nil,
        legacyKeys: [String],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        legacyCacheFolder: URL? = nil,
        legacyDecoder: JSONDecoder = JSON.decoder
    ) throws -> T? {
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let resolvedLegacyCacheName = legacyCacheName ?? cacheName
        let key = bufferKey(cacheName, in: targetFolder)

        if let pending = buffer.withLock({ $0.pending[key] }) {
            switch pending {
            case .removed:
                return nil
            case .data(let data, _):
                return try JSON.decoder.decode(T.self, from: data)
            }
        }

        if let cached = StateCache.load(cacheName, as: T.self, in: targetFolder) {
            removeLegacyKeys(legacyKeys, from: defaults)
            scheduleLegacyCacheCleanup(
                cacheName: cacheName,
                legacyCacheName: resolvedLegacyCacheName,
                targetFolder: targetFolder,
                legacyCacheFolder: legacyCacheFolder
            )
            return cached
        }

        if let url = StateCache.fileURL(cacheName, in: targetFolder), FileManager.default.fileExists(atPath: url.path) {
            throw StateCacheMigrationError.corruptData
        }

        if hasDistinctLegacyCache(
            targetFolder: targetFolder,
            legacyCacheFolder: legacyCacheFolder,
            cacheName: cacheName,
            legacyCacheName: resolvedLegacyCacheName
        ), let legacyCacheFolder {
            let legacyKey = bufferKey(resolvedLegacyCacheName, in: legacyCacheFolder)
            if let legacyPending = buffer.withLock({ $0.pending[legacyKey] }) {
                switch legacyPending {
                case .removed:
                    break
                case .data(let data, _):
                    let decoded: T
                    do {
                        decoded = try JSON.decoder.decode(T.self, from: data)
                    } catch {
                        throw StateCacheMigrationError.corruptData
                    }
                    persistMigrated(
                        decoded,
                        cacheName: cacheName,
                        legacyCacheName: resolvedLegacyCacheName,
                        legacyKeys: legacyKeys,
                        defaults: defaults,
                        folder: targetFolder,
                        legacyCacheFolder: legacyCacheFolder,
                        key: key
                    )
                    return decoded
                }
            } else if let legacyCached = StateCache.load(resolvedLegacyCacheName, as: T.self, in: legacyCacheFolder) {
                persistMigrated(
                    legacyCached,
                    cacheName: cacheName,
                    legacyCacheName: resolvedLegacyCacheName,
                    legacyKeys: legacyKeys,
                    defaults: defaults,
                    folder: targetFolder,
                    legacyCacheFolder: legacyCacheFolder,
                    key: key
                )
                return legacyCached
            } else if let legacyURL = StateCache.fileURL(resolvedLegacyCacheName, in: legacyCacheFolder),
                      FileManager.default.fileExists(atPath: legacyURL.path) {
                throw StateCacheMigrationError.corruptData
            }
        }

        for legacyKey in legacyKeys where defaults.object(forKey: legacyKey) != nil {
            guard let data = defaults.data(forKey: legacyKey) else {
                throw StateCacheMigrationError.corruptData
            }
            let decoded: T
            do {
                decoded = try legacyDecoder.decode(T.self, from: data)
            } catch {
                throw StateCacheMigrationError.corruptData
            }
            persistMigrated(
                decoded,
                cacheName: cacheName,
                legacyCacheName: resolvedLegacyCacheName,
                legacyKeys: legacyKeys,
                defaults: defaults,
                folder: targetFolder,
                legacyCacheFolder: legacyCacheFolder,
                key: key
            )
            return decoded
        }
        return nil
    }

    /// Encodes the migrated payload once, publishes it immediately through the write-through buffer, persists it off
    /// the main actor on `CacheWrites`, and removes legacy `UserDefaults` keys and legacy cache files only after the
    /// atomic disk write succeeds.
    private static func persistMigrated<T: Codable & Sendable>(
        _ value: T,
        cacheName: String,
        legacyCacheName: String,
        legacyKeys: [String],
        defaults: UserDefaults,
        folder: URL?,
        legacyCacheFolder: URL?,
        key: String
    ) {
        guard let encoded = try? CacheWrites.encoder.encode(value) else { return }
        let hash = contentHash(encoded)
        let hasDistinctLegacy = hasDistinctLegacyCache(
            targetFolder: folder,
            legacyCacheFolder: legacyCacheFolder,
            cacheName: cacheName,
            legacyCacheName: legacyCacheName
        )
        let legacyKey = hasDistinctLegacy ? bufferKey(legacyCacheName, in: legacyCacheFolder) : nil

        let (generation, legacyGeneration): (UInt64, UInt64?) = buffer.withLock { state in
            let gen = state.nextGeneration
            state.nextGeneration &+= 1
            state.recordHash(hash, for: key)
            state.pending[key] = .data(encoded, generation: gen)

            var legacyGen: UInt64?
            if let legacyKey {
                let lGen = state.nextGeneration
                state.nextGeneration &+= 1
                state.lastSavedHashes.removeValue(forKey: legacyKey)
                state.pending[legacyKey] = .removed(generation: lGen)
                legacyGen = lGen
            }
            return (gen, legacyGen)
        }

        let defaultsBox = SendableDefaultsBox(defaults)
        CacheWrites.enqueue {
            let written: Bool
            if let url = StateCache.fileURL(cacheName, in: folder) {
                written = CacheWrites.writeIfChanged(encoded, to: url)
            } else {
                written = false
            }
            if written {
                if hasDistinctLegacy, let legacyCacheFolder,
                   let legacyURL = StateCache.fileURL(legacyCacheName, in: legacyCacheFolder) {
                    try? FileManager.default.removeItem(at: legacyURL)
                }
                removeLegacyKeys(legacyKeys, from: defaultsBox.defaults)
            }
            buffer.withLock { state in
                if written, let legacyKey {
                    if case .data = state.pending[legacyKey] {
                        // A newer buffered write arrived while migrating.
                    } else {
                        state.recordCleanedLegacyKey(legacyKey)
                    }
                }
                if state.pending[key]?.generation == generation {
                    state.pending.removeValue(forKey: key)
                }
                if let legacyKey, let legacyGeneration, state.pending[legacyKey]?.generation == legacyGeneration {
                    state.pending.removeValue(forKey: legacyKey)
                }
            }
        }
    }

    /// Saves `value` to `StateCache` (or `folder`), encoding once, skipping identical JSON payloads via content hash,
    /// and removing any remaining legacy `UserDefaults` keys or legacy cache files. Writes run asynchronously on
    /// `CacheWrites` by default while remaining immediately visible to subsequent `loadOrMigrate` calls through the
    /// in-flight write-through buffer.
    ///
    /// - Returns: `true` when a new payload was written/queued; `false` when the encoded payload was unchanged.
    @discardableResult
    static func save<T: Encodable & Sendable>(
        _ value: T,
        cacheName: String,
        legacyCacheName: String? = nil,
        legacyKeys: [String] = [],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        legacyCacheFolder: URL? = nil,
        synchronous: Bool = false
    ) -> Bool {
        guard let encoded = try? CacheWrites.encoder.encode(value) else { return false }
        let hash = contentHash(encoded)
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let resolvedLegacyCacheName = legacyCacheName ?? cacheName
        let key = bufferKey(cacheName, in: targetFolder)

        let writeToken: UInt64? = buffer.withLock { state in
            if state.lastSavedHashes[key] == hash {
                if case .removed = state.pending[key] {
                    // A remove was queued since the last identical save; must re-save.
                } else {
                    return nil
                }
            }
            let gen = state.nextGeneration
            state.nextGeneration &+= 1
            state.recordHash(hash, for: key)
            state.cleanedLegacyKeys.remove(key)
            if !synchronous {
                state.pending[key] = .data(encoded, generation: gen)
            } else {
                state.pending.removeValue(forKey: key)
            }
            return gen
        }

        guard let generation = writeToken else {
            removeLegacyKeys(legacyKeys, from: defaults)
            scheduleLegacyCacheCleanup(
                cacheName: cacheName,
                legacyCacheName: resolvedLegacyCacheName,
                targetFolder: targetFolder,
                legacyCacheFolder: legacyCacheFolder,
                synchronous: synchronous
            )
            return false
        }

        let hasDistinctLegacy = hasDistinctLegacyCache(
            targetFolder: targetFolder,
            legacyCacheFolder: legacyCacheFolder,
            cacheName: cacheName,
            legacyCacheName: resolvedLegacyCacheName
        )

        if synchronous {
            let written = StateCache.saveEncodedNow(cacheName, data: encoded, in: targetFolder)
            if written {
                removeLegacyKeys(legacyKeys, from: defaults)
                if hasDistinctLegacy {
                    scheduleLegacyCacheCleanup(
                        cacheName: cacheName,
                        legacyCacheName: resolvedLegacyCacheName,
                        targetFolder: targetFolder,
                        legacyCacheFolder: legacyCacheFolder,
                        synchronous: true
                    )
                }
            }
        } else {
            let defaultsBox = SendableDefaultsBox(defaults)
            let legacyKey = hasDistinctLegacy ? bufferKey(resolvedLegacyCacheName, in: legacyCacheFolder) : nil
            let (shouldCleanLegacy, legacyGeneration): (Bool, UInt64?) = if let lKey = legacyKey {
                buffer.withLock { state in
                    if state.cleanedLegacyKeys.contains(lKey) {
                        if case .data = state.pending[lKey] {
                            // Newer buffered write targeting legacy key must still be cleaned.
                        } else {
                            return (false, nil)
                        }
                    }
                    state.recordCleanedLegacyKey(lKey)
                    #if DEBUG
                    state.legacyCleanupCountsForTests[lKey, default: 0] += 1
                    #endif
                    let lGen = state.nextGeneration
                    state.nextGeneration &+= 1
                    state.lastSavedHashes.removeValue(forKey: lKey)
                    state.pending[lKey] = .removed(generation: lGen)
                    return (true, lGen)
                }
            } else {
                (false, nil)
            }
            StateCache.saveEncodedIfChanged(cacheName, data: encoded, in: targetFolder)
            CacheWrites.enqueue {
                if shouldCleanLegacy, let legacyCacheFolder,
                   let legacyURL = StateCache.fileURL(resolvedLegacyCacheName, in: legacyCacheFolder) {
                    try? FileManager.default.removeItem(at: legacyURL)
                }
                removeLegacyKeys(legacyKeys, from: defaultsBox.defaults)
                buffer.withLock { state in
                    if state.pending[key]?.generation == generation {
                        state.pending.removeValue(forKey: key)
                    }
                    if let legacyKey, let legacyGeneration, state.pending[legacyKey]?.generation == legacyGeneration {
                        state.pending.removeValue(forKey: legacyKey)
                    }
                }
            }
        }
        return true
    }

    /// Removes `cacheName` from `StateCache` (or `folder`) and deletes any legacy `UserDefaults` keys and legacy
    /// cache files.
    static func remove(
        cacheName: String,
        legacyCacheName: String? = nil,
        legacyKeys: [String] = [],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        legacyCacheFolder: URL? = nil,
        synchronous: Bool = false
    ) {
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let resolvedLegacyCacheName = legacyCacheName ?? cacheName
        let key = bufferKey(cacheName, in: targetFolder)
        removeLegacyKeys(legacyKeys, from: defaults)

        let generation: UInt64 = buffer.withLock { state in
            let gen = state.nextGeneration
            state.nextGeneration &+= 1
            state.lastSavedHashes.removeValue(forKey: key)
            if synchronous {
                state.pending.removeValue(forKey: key)
            } else {
                state.pending[key] = .removed(generation: gen)
            }
            return gen
        }

        if synchronous {
            if let url = StateCache.fileURL(cacheName, in: targetFolder) {
                try? FileManager.default.removeItem(at: url)
            }
        } else {
            StateCache.removeInWriteOrder(cacheName, in: targetFolder)
            CacheWrites.enqueue {
                buffer.withLock { state in
                    if state.pending[key]?.generation == generation {
                        state.pending.removeValue(forKey: key)
                    }
                }
            }
        }

        scheduleLegacyCacheCleanup(
            cacheName: cacheName,
            legacyCacheName: resolvedLegacyCacheName,
            targetFolder: targetFolder,
            legacyCacheFolder: legacyCacheFolder,
            synchronous: synchronous
        )
    }
}
