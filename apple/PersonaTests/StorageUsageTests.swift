import Foundation
import PersonaWire
import Testing
@testable import Persona

/// Settings › Storage: which caches folder counts as which kind.
@Suite(.serialized)
struct StorageUsageTests {
    /// ChatCache's folder goes up a version whenever its items change; every version is the Agents' chats.
    @Test func everyChatCacheVersionIsAgentChats() {
        for name in ["chats", "chats-v2", "chats-v3", "chats-v9", "chats-v12", ChatCache.folder] {
            #expect(StorageUsage.kind(cachesEntry: name) == .agentChats, "\(name)")
        }
    }

    /// Only "chats-v" followed by digits is a ChatCache folder.
    @Test func lookalikesAreNotAgentChats() {
        for name in ["chats-v", "chats-vx", "chats-v3.bak", "chatsv3", "other"] {
            #expect(StorageUsage.kind(cachesEntry: name) != .agentChats, "\(name)")
        }
    }

    @Test func otherFolders() {
        #expect(StorageUsage.kind(cachesEntry: "chat-images") == .chatImages)
        #expect(StorageUsage.kind(cachesEntry: "lark-media") == .feishuMedia)
        #expect(StorageUsage.kind(cachesEntry: "state") == .pageState)
        #expect(StorageUsage.kind(cachesEntry: "WebKit") == .web)
        #expect(StorageUsage.kind(cachesEntry: "com.apple.WebKit.Networking") == .web)
    }

    @Test func clearingPageStateDrainsWritesResetsMigrationBufferAndPreservesLocalStateStore() async throws {
        let token = UUID().uuidString
        let cacheEntry = "storage-clear-cache-\(token)"
        let durableEntry = "storage-clear-durable-\(token)"

        defer {
            StateCache.remove(cacheEntry)
            LocalStateStore.remove(durableEntry)
        }

        // Queue both a clearable StateCacheMigration entry and a durable LocalStateStore entry without draining first.
        #expect(StateCacheMigration.save(["cached": token], cacheName: cacheEntry))
        #expect(LocalStateStore.save(["durable": token], name: durableEntry))

        // Clearing .pageState drains in-flight CacheWrites, removes Caches/state files, and resets the migration buffer.
        await StorageUsage.clear(.pageState)
        await CacheWrites.drain()

        // The clearable Caches/state entry is gone and did not get resurrected by an in-flight write.
        #expect(StateCache.load(cacheEntry, as: [String: String].self) == nil)
        #expect(StateCacheMigration.loadOrMigrate(cacheName: cacheEntry, as: [String: String].self, legacyKeys: []) == nil)

        // Saving the identical cache value again succeeds because resetBuffer() cleared the stale saved hash.
        #expect(StateCacheMigration.save(["cached": token], cacheName: cacheEntry))
        await CacheWrites.drain()
        #expect(StateCache.load(cacheEntry, as: [String: String].self) == ["cached": token])

        // The durable LocalStateStore entry under Application Support/persona-local-state survived completely intact.
        #expect(LocalStateStore.load(durableEntry, as: [String: String].self) == ["durable": token])
        #expect(LocalStateStore.loadOrMigrate(name: durableEntry, as: [String: String].self) == ["durable": token])
        #expect((StorageUsage.scan()[.appData] ?? 0) > 0)
    }
}
