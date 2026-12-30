import Foundation
import PersonaWire

/// Durable on-device state stored in `Library/Application Support/persona-local-state/` rather than
/// `Library/Caches/state/`, which `StorageUsage.clear(.pageState)` and iOS storage pressure may empty.
///
/// Classified under `StorageKind.appData` (never cleared by cache-clearing controls), matching `ShortcutOutbox`
/// (`HandleNotificationIntent.swift`). Use `LocalStateStore` for local-only preferences, allowlists, redaction
/// rules, routing memory, and offline durable queues that cannot be rebuilt from the hub.
nonisolated enum LocalStateStore {
    static let directoryName = "persona-local-state"
    private static let suiteFolderMarkerKey = "_persona.localStateSuiteFolder"

    /// Default durable folder (`Library/Application Support/persona-local-state/`).
    static func defaultDirectory(fileManager: FileManager = .default) -> URL? {
        fileManager.urls(for: .applicationSupportDirectory, in: .userDomainMask)
            .first?
            .appending(path: directoryName, directoryHint: .isDirectory)
    }

    /// Resolves the JSON file URL for `name` inside `folder` (or `defaultDirectory()` when `folder` is `nil`).
    static func fileURL(_ name: String, in folder: URL? = nil) -> URL? {
        guard let dir = folder ?? defaultDirectory() else { return nil }
        return StateCache.fileURL(name, in: dir)
    }

    /// Resolves the durable folder for `defaults`:
    /// - Explicit `folder` wins (used by isolated unit tests).
    /// - `UserDefaults.standard` maps to `defaultDirectory()` (`Library/Application Support/persona-local-state/`).
    /// - An isolated `UserDefaults(suiteName:)` gets a dedicated per-suite temp directory separate from
    ///   `StateCacheMigration`'s cache-suite directory so clearing cache folders never affects durable local state.
    static func resolvedFolder(for defaults: UserDefaults, explicit: URL? = nil) -> URL? {
        if let explicit { return explicit }
        if defaults === UserDefaults.standard { return defaultDirectory() }
        let suiteID: String
        if let existing = defaults.string(forKey: suiteFolderMarkerKey), !existing.isEmpty {
            suiteID = existing
        } else {
            let fresh = UUID().uuidString
            defaults.set(fresh, forKey: suiteFolderMarkerKey)
            suiteID = fresh
        }
        return FileManager.default.temporaryDirectory
            .appending(path: "persona-local-state-suites", directoryHint: .isDirectory)
            .appending(path: suiteID, directoryHint: .isDirectory)
    }

    /// Resolves the legacy `Caches/state/` folder paired with `defaults` when migrating existing entries.
    ///
    /// When an explicit `folder` is supplied without an explicit `legacyCacheFolder`, returns `nil` so isolated
    /// folder-based unit tests never read from the shared simulator cache directory.
    static func resolvedLegacyCacheFolder(
        for defaults: UserDefaults,
        explicitFolder: URL? = nil,
        explicitLegacyCacheFolder: URL? = nil
    ) -> URL? {
        if let explicitLegacyCacheFolder { return explicitLegacyCacheFolder }
        if explicitFolder != nil { return nil }
        return StateCacheMigration.resolvedFolder(for: defaults, explicit: nil) ?? StateCache.defaultDirectory()
    }

    // MARK: - Migrating JSON-blob access

    /// Loads `name` from `LocalStateStore`, migrating once from a legacy `Caches/state/` entry or legacy `UserDefaults`
    /// key when the durable file does not yet exist.
    static func loadOrMigrate<T: Codable & Sendable>(
        name: String,
        as type: T.Type = T.self,
        legacyCacheName: String? = nil,
        legacyKeys: [String] = [],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        legacyCacheFolder: URL? = nil,
        legacyDecoder: JSONDecoder = JSON.decoder
    ) -> T? {
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let resolvedLegacyFolder = resolvedLegacyCacheFolder(
            for: defaults,
            explicitFolder: folder,
            explicitLegacyCacheFolder: legacyCacheFolder
        )
        return StateCacheMigration.loadOrMigrate(
            cacheName: name,
            as: type,
            legacyCacheName: legacyCacheName ?? name,
            legacyKeys: legacyKeys,
            defaults: defaults,
            folder: targetFolder,
            legacyCacheFolder: resolvedLegacyFolder,
            legacyDecoder: legacyDecoder
        )
    }

    /// Throwing variant of `loadOrMigrate` that surfaces `StateCacheMigrationError.corruptData` when durable,
    /// legacy-cache, or legacy `UserDefaults` data cannot be decoded.
    static func loadOrMigrateThrowing<T: Codable & Sendable>(
        name: String,
        as type: T.Type = T.self,
        legacyCacheName: String? = nil,
        legacyKeys: [String] = [],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        legacyCacheFolder: URL? = nil,
        legacyDecoder: JSONDecoder = JSON.decoder
    ) throws -> T? {
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let resolvedLegacyFolder = resolvedLegacyCacheFolder(
            for: defaults,
            explicitFolder: folder,
            explicitLegacyCacheFolder: legacyCacheFolder
        )
        return try StateCacheMigration.loadOrMigrateThrowing(
            cacheName: name,
            as: type,
            legacyCacheName: legacyCacheName ?? name,
            legacyKeys: legacyKeys,
            defaults: defaults,
            folder: targetFolder,
            legacyCacheFolder: resolvedLegacyFolder,
            legacyDecoder: legacyDecoder
        )
    }

    /// Saves `value` to `LocalStateStore`, skipping identical payloads and cleaning up any legacy `Caches/state/`
    /// file and legacy `UserDefaults` keys.
    @discardableResult
    static func save<T: Encodable & Sendable>(
        _ value: T,
        name: String,
        legacyCacheName: String? = nil,
        legacyKeys: [String] = [],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        legacyCacheFolder: URL? = nil,
        synchronous: Bool = false
    ) -> Bool {
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let resolvedLegacyFolder = resolvedLegacyCacheFolder(
            for: defaults,
            explicitFolder: folder,
            explicitLegacyCacheFolder: legacyCacheFolder
        )
        return StateCacheMigration.save(
            value,
            cacheName: name,
            legacyCacheName: legacyCacheName ?? name,
            legacyKeys: legacyKeys,
            defaults: defaults,
            folder: targetFolder,
            legacyCacheFolder: resolvedLegacyFolder,
            synchronous: synchronous
        )
    }

    /// Removes `name` from `LocalStateStore` along with any legacy `Caches/state/` file and legacy `UserDefaults` keys.
    static func remove(
        name: String,
        legacyCacheName: String? = nil,
        legacyKeys: [String] = [],
        defaults: UserDefaults = .standard,
        folder: URL? = nil,
        legacyCacheFolder: URL? = nil,
        synchronous: Bool = false
    ) {
        let targetFolder = resolvedFolder(for: defaults, explicit: folder)
        let resolvedLegacyFolder = resolvedLegacyCacheFolder(
            for: defaults,
            explicitFolder: folder,
            explicitLegacyCacheFolder: legacyCacheFolder
        )
        StateCacheMigration.remove(
            cacheName: name,
            legacyCacheName: legacyCacheName ?? name,
            legacyKeys: legacyKeys,
            defaults: defaults,
            folder: targetFolder,
            legacyCacheFolder: resolvedLegacyFolder,
            synchronous: synchronous
        )
    }

    // MARK: - Direct durable file access (off-main queues & RevisionFile)

    static func load<T: Decodable>(_ name: String, as type: T.Type = T.self, in folder: URL? = nil) -> T? {
        guard let dir = folder ?? defaultDirectory() else { return nil }
        return StateCache.load(name, as: type, in: dir)
    }

    /// Loads `name` from `LocalStateStore` (or `folder` when explicitly supplied), migrating once from
    /// `Caches/state/` (or `legacyCacheFolder`) when missing in the durable folder.
    ///
    /// When `folder != nil` and `legacyCacheFolder == nil`, reads strictly from `folder` without touching the shared
    /// `Caches/state/` directory so isolated tests remain hermetic.
    static func loadMigratingFromStateCache<T: Codable & Sendable>(
        _ name: String,
        as type: T.Type = T.self,
        in folder: URL? = nil,
        legacyCacheFolder: URL? = nil
    ) -> T? {
        guard let targetDir = folder ?? defaultDirectory() else { return nil }
        let legacyDir = legacyCacheFolder ?? (folder == nil ? StateCache.defaultDirectory() : nil)
        let hasDistinctLegacy = legacyDir.map { $0.standardizedFileURL != targetDir.standardizedFileURL } ?? false

        if let existing = StateCache.load(name, as: type, in: targetDir) {
            if hasDistinctLegacy, let legacyDir,
               StateCacheMigration.claimLegacyCleanupOnce(cacheName: name, in: legacyDir) {
                StateCache.removeInWriteOrder(name, in: legacyDir)
            }
            return existing
        }
        guard hasDistinctLegacy, let legacyDir,
              let legacy = StateCache.load(name, as: type, in: legacyDir) else { return nil }
        CacheWrites.enqueue {
            guard let targetURL = StateCache.fileURL(name, in: targetDir),
                  let data = try? CacheWrites.encoder.encode(legacy) else { return }
            if CacheWrites.writeIfChanged(data, to: targetURL),
               let legacyURL = StateCache.fileURL(name, in: legacyDir) {
                try? FileManager.default.removeItem(at: legacyURL)
                StateCacheMigration.markLegacyCleaned(cacheName: name, in: legacyDir)
            }
        }
        return legacy
    }

    /// Queues an off-main write to `LocalStateStore` (encoding on `CacheWrites`, never on the main actor), leaving
    /// identical JSON on disk untouched and removing any leftover legacy file in `legacyCacheFolder` after writing.
    static func saveIfChanged<T: Encodable & Sendable>(
        _ name: String,
        _ value: T,
        in folder: URL? = nil,
        cleanupLegacyCacheFolder legacyCacheFolder: URL? = nil
    ) {
        guard let targetDir = folder ?? defaultDirectory() else { return }
        let legacyDir = legacyCacheFolder ?? (folder == nil ? StateCache.defaultDirectory() : nil)
        let hasDistinctLegacy = legacyDir.map { $0.standardizedFileURL != targetDir.standardizedFileURL } ?? false

        CacheWrites.enqueue {
            guard let targetURL = StateCache.fileURL(name, in: targetDir),
                  let data = try? CacheWrites.encoder.encode(value) else { return }
            if CacheWrites.writeIfChanged(data, to: targetURL),
               hasDistinctLegacy,
               let legacyDir,
               StateCacheMigration.claimLegacyCleanupOnce(cacheName: name, in: legacyDir),
               let legacyURL = StateCache.fileURL(name, in: legacyDir) {
                try? FileManager.default.removeItem(at: legacyURL)
            }
        }
    }

    static func saveEncodedIfChanged(_ name: String, data: Data, in folder: URL? = nil) {
        guard let dir = folder ?? defaultDirectory() else { return }
        StateCache.saveEncodedIfChanged(name, data: data, in: dir)
    }

    /// Writes before returning, for a background actor which serializes its own writes. Never call on the main actor.
    static func saveNow<T: Encodable & Sendable>(_ name: String, _ value: T, in folder: URL? = nil) {
        guard let dir = folder ?? defaultDirectory() else { return }
        StateCache.saveNow(name, value, in: dir)
    }

    @discardableResult
    static func saveEncodedNow(_ name: String, data: Data, in folder: URL? = nil) -> Bool {
        guard let dir = folder ?? defaultDirectory() else { return false }
        return StateCache.saveEncodedNow(name, data: data, in: dir)
    }

    static func remove(_ name: String, in folder: URL? = nil) {
        guard let dir = folder ?? defaultDirectory() else { return }
        StateCache.removeInWriteOrder(name, in: dir)
    }
}
