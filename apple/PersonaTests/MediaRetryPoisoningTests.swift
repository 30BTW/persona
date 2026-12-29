import Foundation
import Observation
import os
import Testing
import UIKit
@testable import Persona

/// Covers Wave 5 Track 5C PR 1: `ImageRetries` change guard / cleanup / cap and `LarkMedia` emoji retry recovery.
@MainActor
struct MediaRetryPoisoningTests {
    private static let tinyPNG = Data(
        base64Encoded: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAAC0lEQVR4nGP4DwQACfsD/fteaysAAAAASUVORK5CYII="
    )!

    private static func payload(ref: String) -> ImagePayload {
        var p = ImagePayload(mime: "image/png", data: "")
        p.ref = ref
        return p
    }

    // MARK: - ImageRetries

    @Test func loadedFileRefNoOpDoesNotTriggerObservation() {
        let retries = ImageRetries()
        let file = FileRef(machineID: "box", path: "a.png", cwd: "/w")
        let invalidated = OSAllocatedUnfairLock(initialState: false)

        withObservationTracking {
            _ = retries.didFail(file)
            _ = retries.failure(file)
            _ = retries.attempt(file)
        } onChange: {
            invalidated.withLock { $0 = true }
        }

        // Normal load succeeds without prior failure: must not broadcast an @Observable write.
        retries.loaded(file, reason: nil)
        #expect(!invalidated.withLock { $0 })

        // First failure notifies observers.
        retries.loaded(file, reason: "offline")
        #expect(invalidated.withLock { $0 })
        #expect(retries.didFail(file))
        #expect(retries.failure(file) == "offline")

        // Repeated identical failure reason must also be a no-op.
        invalidated.withLock { $0 = false }
        withObservationTracking {
            _ = retries.didFail(file)
            _ = retries.failure(file)
        } onChange: {
            invalidated.withLock { $0 = true }
        }
        retries.loaded(file, reason: "offline")
        #expect(!invalidated.withLock { $0 })
    }

    @Test func successfulLoadClearsAttemptsAndReasons() {
        let retries = ImageRetries()
        let file = FileRef(machineID: "box", path: "shot.png", cwd: "/w")
        let p = Self.payload(ref: "box/s1/item-1")

        retries.loaded(file, reason: "timed out")
        #expect(retries.retry(file))
        #expect(retries.attempt(file) == 1)
        retries.loaded(file, reason: nil)
        #expect(!retries.didFail(file))
        #expect(retries.failure(file) == nil)
        #expect(retries.attempt(file) == 0)

        retries.loaded(p, ok: false)
        #expect(retries.retry(p))
        #expect(retries.attempt(p) == 1)
        retries.loaded(p, ok: true)
        #expect(!retries.didFail(p))
        #expect(retries.attempt(p) == 0)
    }

    @Test func imageRetriesRespectsBoundedEntryLimit() {
        let retries = ImageRetries(maxEntries: 3)
        let files = (0..<5).map { FileRef(machineID: "box", path: "f\($0).png", cwd: "/w") }
        for (idx, f) in files.enumerated() {
            retries.loaded(f, reason: "err-\(idx)")
        }

        // Oldest two entries were evicted; newest three remain.
        #expect(!retries.didFail(files[0]))
        #expect(retries.failure(files[0]) == nil)
        #expect(!retries.didFail(files[1]))
        #expect(retries.failure(files[1]) == nil)
        for idx in 2..<5 {
            #expect(retries.didFail(files[idx]))
            #expect(retries.failure(files[idx]) == "err-\(idx)")
        }
    }

    @Test func clearMemoryResetsImageRetriesState() {
        let file = FileRef(machineID: "box", path: "clear-\(UUID().uuidString).png", cwd: "/w")
        let p = Self.payload(ref: "box/s1/clear-\(UUID().uuidString)")
        ImageRetries.shared.loaded(file, reason: "missing")
        ImageRetries.shared.loaded(p, ok: false)
        #expect(ImageRetries.shared.retry(p))
        #expect(ImageRetries.shared.didFail(file))
        #expect(ImageRetries.shared.attempt(p) == 1)

        ChatImageLoader.clearMemory()

        #expect(!ImageRetries.shared.didFail(file))
        #expect(ImageRetries.shared.failure(file) == nil)
        #expect(!ImageRetries.shared.didFail(p))
        #expect(ImageRetries.shared.attempt(p) == 0)
    }

    // MARK: - LarkMedia emoji retry & bounded cache

    @Test func larkEmojiRecoversAfterTransientFailure() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("lark-emoji-retry-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }

        let hub = FakeHub()
        hub.on("GET", "/api/v1/lark/emojis", json: #"{"emojis":{"spark":{"label":"Spark","url":"/api/v1/lark/raw/emoji/spark"}},"groups":[]}"#)
        hub.on("GET", "/api/v1/lark/reactions/quick", json: #"{"keys":[]}"#)

        var attempts = 0
        hub.on("GET", "/api/v1/lark/raw/emoji/spark") { _ in
            attempts += 1
            if attempts == 1 {
                throw URLError(.timedOut)
            }
            return Self.tinyPNG
        }

        let media = LarkMedia(directory: dir)
        await media.loadEmojiCatalog(using: hub.client)?.value
        #expect(media.emoji("spark") != nil)

        // First call fails transiently; defer must release emojiLoading so retry is not poisoned.
        #expect(media.emojiImage("spark", points: 24, using: hub.client) == nil)
        for _ in 0..<40 where attempts < 1 {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(attempts == 1)
        // Give the failed task's defer a turn on MainActor to remove the key from emojiLoading.
        await Task.yield()
        try await Task.sleep(for: .milliseconds(20))

        // Second call must retry and populate the bounded NSCache.
        let versionBeforeRetry = media.emojiVersion
        #expect(media.emojiImage("spark", points: 24, using: hub.client) == nil)
        for _ in 0..<60 where media.emojiVersion == versionBeforeRetry {
            try await Task.sleep(for: .milliseconds(15))
        }

        #expect(attempts == 2)
        #expect(media.emojiVersion > versionBeforeRetry)
        let cached = media.emojiImage("spark", points: 24, using: hub.client)
        #expect(cached != nil)
        #expect(media.emojiCacheCountLimit > 0)
        #expect(media.emojiCacheTotalCostLimit > 0)
    }
}
