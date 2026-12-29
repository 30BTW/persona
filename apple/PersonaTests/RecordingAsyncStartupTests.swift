import Foundation
import Testing
@testable import Persona

/// Verifies off-main-actor cold-start hydration and pre-load mutation safety for `RecordingLibrary` and `RecordingSync`.
@MainActor struct RecordingAsyncStartupTests {
    @Test func libraryHydratesAsynchronouslyAndPreservesPreLoadMutations() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }

        let seed = RecordingLibrary(root: root)
        await seed.waitForLoad()
        let kept = try seed.create(source: .phone, title: "Kept")
        let removedBeforeHydrate = try seed.create(source: .phone, title: "Removed early")
        let tombstoned = try seed.create(source: .watch, title: "Already deleted")
        try seed.remove(tombstoned.id)

        // Fresh launch: init returns immediately without synchronously scanning disk.
        let fresh = RecordingLibrary(root: root)
        #expect(!fresh.isLoaded)
        var callbackFired = false
        fresh.whenLoaded { callbackFired = true }

        // Local mutations before background hydration completes must survive merge.
        let createdEarly = try fresh.create(source: .phone, title: "Created early")
        try fresh.remove(removedBeforeHydrate.id)

        await fresh.waitForLoad()
        #expect(fresh.isLoaded)
        #expect(callbackFired)
        #expect(fresh.entry(kept.id)?.title == "Kept")
        #expect(fresh.entry(createdEarly.id)?.title == "Created early")
        #expect(fresh.entry(removedBeforeHydrate.id) == nil)
        #expect(fresh.isDeleted(removedBeforeHydrate.id))
        #expect(fresh.isDeleted(tombstoned.id))
        #expect(fresh.isDeletedSnapshot(tombstoned.id))

        // Once loaded, `whenLoaded` runs synchronously.
        var immediate = false
        fresh.whenLoaded { immediate = true }
        #expect(immediate)
    }

    @Test func syncHydratesAsynchronouslyAndMergesPreLoadDeleteWithoutLosingSyncedMap() async throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: root) }

        let lib = RecordingLibrary(root: root)
        await lib.waitForLoad()
        let syncedEntry = try lib.create(source: .phone, title: "Synced")
        let deletedEntry = try lib.create(source: .phone, title: "To delete")

        var initialStore = RecordingSync.Store()
        initialStore.synced[syncedEntry.id] = syncedEntry.revision
        initialStore.days = 30
        initialStore.daysKnown = true
        try JSONEncoder().encode(initialStore).write(to: root.appendingPathComponent("sync.json"), options: .atomic)

        // Fresh sync instance starts without blocking @MainActor on sync.json.
        let sync = RecordingSync(library: lib, api: { nil }, audioDaysChanged: { _ in })
        #expect(!sync.isLoaded)

        // Deleting an entry before sync.json finishes loading must merge with disk state instead of clobbering it.
        try sync.delete(deletedEntry.id)
        await sync.waitForLoad()

        #expect(sync.isLoaded)
        #expect(sync.store.synced[syncedEntry.id] == syncedEntry.revision)
        #expect(sync.store.deletes.contains(deletedEntry.id))
        #expect(sync.store.days == 30 && sync.store.daysKnown)

        // Persisted sync.json must reflect the merged result on a subsequent relaunch.
        let reopened = RecordingSync(library: lib, api: { nil }, audioDaysChanged: { _ in })
        await reopened.waitForLoad()
        #expect(reopened.store.synced[syncedEntry.id] == syncedEntry.revision)
        #expect(reopened.store.deletes.contains(deletedEntry.id))
    }
}
