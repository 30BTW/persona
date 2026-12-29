import Foundation
import PersonaWire
import Testing
import UIKit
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
        #expect(StorageUsage.kind(cachesEntry: "file-thumbnails") == .other)
        #expect(StorageUsage.kind(cachesEntry: "markdown-render") == .other)
        #expect(StorageUsage.kind(cachesEntry: "WebKit") == .web)
        #expect(StorageUsage.kind(cachesEntry: "com.apple.WebKit.Networking") == .web)
        #expect(StorageUsage.owned(cachesEntry: "file-thumbnails", sandboxed: false, bundleID: "test.bundle"))
        #expect(StorageUsage.owned(cachesEntry: "markdown-render", sandboxed: false, bundleID: "test.bundle"))
    }

    @MainActor @Test func clearMemoryDropsThumbnailAndMarkdownCaches() async throws {
        let png = try #require(UIGraphicsImageRenderer(size: CGSize(width: 2, height: 2)).image { ctx in
            UIColor.systemBlue.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: 2, height: 2))
        }.pngData())

        let token = UUID().uuidString
        let root = URL.temporaryDirectory.appending(path: "storage-cache-test-\(token)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }

        let markdownSource = "graph TD; A\(token)-->B"
        let markdownKey = MarkdownRenderer.key(.mermaid, markdownSource, dark: false, points: 14)
        let markdownDir = root.appending(path: "markdown-render", directoryHint: .isDirectory)
        let markdownFile = markdownDir.appending(path: markdownKey + ".png")
        try FileManager.default.createDirectory(at: markdownDir, withIntermediateDirectories: true)
        try png.write(to: markdownFile, options: .atomic)
        let markdown = MarkdownRenderer(cacheDirectory: markdownDir)

        _ = try await markdown.image(.mermaid, markdownSource, dark: false, points: 14)
        #expect(markdown.cached(.mermaid, markdownSource, dark: false, points: 14) != nil)

        let thumbRef = FileRef(group: "storage-test", machineID: "m1", path: "/tmp/\(token).png", cwd: nil)
        let thumbKey = FileThumbnails.key(group: thumbRef.group, machine: thumbRef.machineID, path: thumbRef.path, size: 64, modified: nil)
        let thumbDir = root.appending(path: "file-thumbnails", directoryHint: .isDirectory)
        let thumbFile = thumbDir.appending(path: thumbKey)
        try FileManager.default.createDirectory(at: thumbDir, withIntermediateDirectories: true)
        try png.write(to: thumbFile, options: .atomic)
        let thumbnails = FileThumbnails(directory: thumbDir)

        let hub = FakeHub()
        let cancelled = Task<UIImage?, Never> {
            await thumbnails.thumbnail(
                thumbRef,
                size: 64,
                modified: nil,
                side: 64,
                scale: 2,
                api: hub.client
            )
        }
        cancelled.cancel()
        _ = await cancelled.value
        #expect(thumbnails.cached(thumbKey) != nil)

        markdown.clearMemory()
        thumbnails.clearMemory()

        #expect(markdown.cached(.mermaid, markdownSource, dark: false, points: 14) == nil)
        #expect(thumbnails.cached(thumbKey) == nil)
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
