import PersonaKit
import SwiftUI
import UIKit

/// Images in a conversation. Inline ones decode from their base64; lazy ones (history leaves the bytes out) come from
/// the hub the first time they are shown, then from memory and from disk: an item's image never changes.
nonisolated enum ChatImageLoader {
    nonisolated(unsafe) private static let images: NSCache<NSString, UIImage> = { // NSCache is thread-safe
        let c = NSCache<NSString, UIImage>()
        c.totalCostLimit = 96 << 20
        return c
    }()
    private static let fetches = Fetches()

    private static func key(_ p: ImagePayload, _ side: CGFloat?) -> NSString {
        "\(p.identity)@\(side.map { Int($0) } ?? 0)" as NSString
    }

    private static func key(_ f: FileRef, _ side: CGFloat?) -> NSString {
        // A relative path is a different file in another session or after its cwd changes.
        "machine-file:\(f.machineRef.path):\(f.cwd ?? ""):\(f.path)@\(side.map { Int($0) } ?? 0)" as NSString
    }

    /// Settings › Storage cleared the files: drop the decoded copies too.
    static func clearMemory() {
        images.removeAllObjects()
        if Thread.isMainThread {
            MainActor.assumeIsolated { ImageRetries.shared.clearMemory() }
        } else {
            Task { @MainActor in ImageRetries.shared.clearMemory() }
        }
    }

    /// Already decoded: lets a row that scrolls back into view show its image without a placeholder frame.
    static func cached(_ p: ImagePayload, side: CGFloat?) -> UIImage? { images.object(forKey: key(p, side)) }
    static func cached(_ f: FileRef, side: CGFloat?) -> UIImage? { images.object(forKey: key(f, side)) }

    /// Maps a requested thumbnail pixel edge into a small set of cache-friendly hub `?preview=` sizes (up to
    /// `APIClient.imagePreviewMaxPx = 1024`). `nil` (or non-positive) requests full resolution.
    static func previewBucket(for side: CGFloat?) -> Int? {
        guard let side, side.isFinite, side > 0 else { return nil }
        let px = Int(ceil(side))
        if px <= 320 { return 320 }
        if px <= 640 { return 640 }
        if px <= 960 { return 960 }
        return APIClient.imagePreviewMaxPx
    }

    /// The image, scaled down to fit `side` × `side` (nil: full size). Decoding runs off the main thread.
    static func image(_ p: ImagePayload, side: CGFloat?) async -> UIImage? {
        await image(p, side: side, api: nil, fetches: Self.fetches, useMemoryCache: true)
    }

    /// Testable entry point allowing an isolated `Fetches` directory and custom `APIClient`.
    static func image(_ p: ImagePayload, side: CGFloat?, api: APIClient?, fetches: Fetches, useMemoryCache: Bool = false) async -> UIImage? {
        let k = key(p, side)
        if useMemoryCache, let img = images.object(forKey: k) { return img }
        // A Full Page strip waits for this (#1609).
        let fullPageLoad = FullPageLoads.shared.begin()
        defer { FullPageLoads.shared.end(fullPageLoad) }
        let preview = previewBucket(for: side)
        guard let data = await Self.data(p, preview: preview, api: api, fetches: fetches) else { return nil }
        let img = await decode(data, side: side)
        if let img {
            if useMemoryCache {
                images.setObject(img, forKey: k, cost: Int(img.size.width * img.size.height * img.scale * img.scale * 4))
            }
        }
        // Downloaded bytes that are not a picture (a proxy's page, a cut body) must not stay on disk: a retry fetches again.
        else if p.data.isEmpty, let ref = p.ref { await fetches.forget(ref, preview: preview, version: p.version) }
        return img
    }

    /// An image file on the session's machine. The whole path, cwd and hub group identify both the request and its cache entry.
    /// File errors keep their localized reason for the caller; no attachment-image result or retry behavior changes.
    static func image(_ f: FileRef, side: CGFloat?, api client: APIClient? = nil) async throws -> UIImage? {
        let k = key(f, side)
        if let img = images.object(forKey: k) { return img }
        let fullPageLoad = FullPageLoads.shared.begin()
        defer { FullPageLoads.shared.end(fullPageLoad) }
        let api: APIClient?
        if let client {
            api = client
        } else {
            api = await MainActor.run { AppModel.shared.api(f.group) }
        }
        guard let api else { throw URLError(.userAuthenticationRequired) }
        let data = try await api.fileBytes(machine: f.machineID, path: f.path, cwd: f.cwd)
        let img = await decode(data, side: side)
        if let img { images.setObject(img, forKey: k, cost: Int(img.size.width * img.size.height * img.scale * img.scale * 4)) }
        return img
    }

    static func decode(_ data: Data, side: CGFloat?) async -> UIImage? {
        await Task.detached(priority: .userInitiated) {
            guard let full = UIImage(data: data) else { return nil }
            guard let side, max(full.size.width, full.size.height) > side else { return full.preparingForDisplay() ?? full }
            return full.preparingThumbnail(of: ZoomMath.fittedSize(image: full.size, in: CGSize(width: side, height: side))) ?? full
        }.value
    }

    /// The encoded full-resolution bytes (for saving / sharing the original). Never returns a thumbnail preview.
    static func data(_ p: ImagePayload) async -> Data? {
        await data(p, preview: nil, api: nil, fetches: Self.fetches)
    }

    static func data(_ p: ImagePayload, preview: Int?, api: APIClient?, fetches: Fetches) async -> Data? {
        if !p.data.isEmpty {
            let s = p.data
            return await Task.detached { Data(base64Encoded: s) }.value
        }
        guard let ref = p.ref else { return nil }
        return await fetches.data(ref, preview: preview, version: p.version, api: api)
    }

    /// One download per image variant however many views ask for it at once; finished ones are kept on disk.
    /// Preview variants (`preview != nil`) are stored and deduplicated under distinct keys from full-resolution
    /// (`preview == nil`) so a thumbnail can never poison a full-resolution viewer or export request.
    actor Fetches {
        struct FetchKey: Hashable, Sendable {
            var ref: String
            var preview: Int?
            var version: String?
        }

        private var running: [FetchKey: Task<Data?, Never>] = [:]
        private let dir: URL

        init(directory: URL? = nil) {
            let d = directory ?? URL.cachesDirectory.appending(path: "chat-images")
            try? FileManager.default.createDirectory(at: d, withIntermediateDirectories: true)
            self.dir = d
        }

        private static func sanitized(_ raw: String) -> String {
            String(raw.map { $0.isLetter || $0.isNumber || $0 == "-" ? $0 : "_" })
        }

        private func fullFile(_ ref: String) -> URL {
            dir.appending(path: Self.sanitized(ref))
        }

        private func file(_ key: FetchKey) -> URL {
            guard let px = key.preview else { return fullFile(key.ref) }
            var name = Self.sanitized(key.ref) + "-p\(px)"
            if let v = key.version, !v.isEmpty { name += "-v" + Self.sanitized(v) }
            return dir.appending(path: name)
        }

        /// A picture that did not come, in its chat's Copy Diagnostics (`ChatTrace`): which item, which group's hub, why.
        /// What a phone saw can be read from there.
        @MainActor private static func note(_ ref: String, _ why: String) {
            guard let key = ImageRef.session(ref) else { return }
            // The whole item id ("<line>#<block>"): the pictures of one message differ only in their block.
            let item = ref.split(separator: "/").last.map(String.init) ?? ""
            ChatTrace.shared.note(key, "image \(item) not loaded from hub \(key.group.isEmpty ? "default" : key.group): \(why)")
        }

        nonisolated private static func describe(_ error: Error) -> String {
            if let e = error as? APIError { return "HTTP \(e.status)" + (e.message.isEmpty ? "" : " \(e.message.prefix(80))") }
            if let e = error as? URLError { return "URLError \(e.code.rawValue)" }
            return String(describing: type(of: error))
        }

        /// Drops the kept bytes of an image variant that did not decode.
        func forget(_ ref: String, preview: Int? = nil, version: String? = nil) {
            let previewPx = APIClient.clampedImagePreview(preview)
            let normalizedVersion = (previewPx != nil && version?.isEmpty == false) ? version : nil
            let key = FetchKey(ref: ref, preview: previewPx, version: normalizedVersion)
            try? FileManager.default.removeItem(at: file(key))
        }

        func data(_ ref: String, preview: Int? = nil, version: String? = nil, api overrideAPI: APIClient? = nil) async -> Data? {
            let previewPx = APIClient.clampedImagePreview(preview)
            let normalizedVersion = (previewPx != nil && version?.isEmpty == false) ? version : nil
            let key = FetchKey(ref: ref, preview: previewPx, version: normalizedVersion)
            // If full-resolution bytes are already on disk, serve a preview request locally without a network round-trip.
            // The reverse is never allowed: a preview file can never satisfy a full-resolution (`preview == nil`) request.
            if previewPx != nil, let fullBytes = try? Data(contentsOf: fullFile(ref)) { return fullBytes }
            let target = file(key)
            if let d = try? Data(contentsOf: target) { return d }
            if let t = running[key] { return await t.value }
            let t = Task<Data?, Never> {
                // From the hub of the chat's group, not the current one's (#1555).
                let (group, path) = ImageRef.split(ref)
                let api: APIClient?
                if let overrideAPI {
                    api = overrideAPI
                } else {
                    api = await MainActor.run(body: { AppModel.shared.api(group) })
                }
                guard let api else {
                    await Self.note(ref, "no hub for its group")
                    return nil
                }
                do {
                    let d = try await api.image(ref: path, preview: previewPx, version: normalizedVersion)
                    try? d.write(to: target, options: .atomic)
                    return d
                } catch {
                    await Self.note(ref, Self.describe(error))
                    return nil
                }
            }
            running[key] = t
            let d = await t.value
            running[key] = nil
            return d
        }
    }
}

/// Pictures in a chat whose last load gave none, and how often each was asked again, by `ImagePayload.identity` (#559).
/// A thumbnail inside a button that opens the viewer (a sent photo, a viewed image) can't carry a Retry of its own: a
/// button in another's label leaves which one a tap reaches to chance, and VoiceOver hears only the outer one. So the
/// thumbnail records its failure here, and the tile's own button asks again instead of opening the viewer, and says so.
@MainActor @Observable final class ImageRetries {
    static let defaultMaxEntries = 512
    static let shared = ImageRetries()

    private let maxEntries: Int
    private var failures: Set<String> = []
    private var attempts: [String: Int] = [:]
    private var reasons: [String: String] = [:]
    @ObservationIgnored private var entryOrder: [String] = []

    init(maxEntries: Int = defaultMaxEntries) {
        self.maxEntries = max(1, maxEntries)
    }

    private func key(_ f: FileRef) -> String { "machine-file:\(f.machineRef.path):\(f.cwd ?? ""):\(f.path)" }

    func didFail(_ p: ImagePayload) -> Bool { failures.contains(p.identity) }
    func didFail(_ f: FileRef) -> Bool { failures.contains(key(f)) }
    func failure(_ f: FileRef) -> String? { reasons[key(f)] }

    /// A tap on its tile asks it again: one fetched from the hub whose last load failed. Bytes already here that do not
    /// decode would only fail again; the viewer says why.
    func canRetry(_ p: ImagePayload?) -> Bool {
        guard let p, p.ref != nil else { return false }
        return failures.contains(p.identity)
    }

    /// Asks it again when it can (`canRetry`); false leaves the tap to open the viewer.
    @discardableResult func retry(_ p: ImagePayload?) -> Bool {
        guard canRetry(p), let p else { return false }
        let k = p.identity
        failures.remove(k)
        attempts[k, default: 0] += 1
        touch(k)
        return true
    }

    /// A local file's failed load belongs to its full scope, so recreating a tile never refetches it without a tap.
    @discardableResult func retry(_ f: FileRef) -> Bool {
        let k = key(f)
        guard failures.contains(k) else { return false }
        failures.remove(k)
        reasons[k] = nil
        attempts[k, default: 0] += 1
        touch(k)
        return true
    }

    /// How many times it was asked again: keys the thumbnail's load, so a retry runs it once more.
    func attempt(_ p: ImagePayload) -> Int { attempts[p.identity] ?? 0 }
    func attempt(_ f: FileRef) -> Int { attempts[key(f)] ?? 0 }

    /// Only a change is written: every tile on screen reads `failures`, and a write redraws them all.
    func loaded(_ p: ImagePayload, ok: Bool) {
        let k = p.identity
        if ok {
            clearEntryIfPresent(k)
        } else {
            guard !failures.contains(k) else { return }
            failures.insert(k)
            touch(k)
        }
    }

    func loaded(_ f: FileRef, reason: String?) {
        let k = key(f)
        if let reason {
            let hadFailure = failures.contains(k)
            let sameReason = reasons[k] == reason
            guard !hadFailure || !sameReason else { return }
            if !hadFailure { failures.insert(k) }
            if !sameReason { reasons[k] = reason }
            touch(k)
        } else {
            clearEntryIfPresent(k)
        }
    }

    /// Drops remembered failure/retry entries (called when Settings › Storage clears chat images).
    func clearMemory() {
        if !failures.isEmpty { failures.removeAll() }
        if !attempts.isEmpty { attempts.removeAll() }
        if !reasons.isEmpty { reasons.removeAll() }
        entryOrder.removeAll()
    }

    private func clearEntryIfPresent(_ k: String) {
        let hadFailure = failures.contains(k)
        let hadAttempt = attempts[k] != nil
        let hadReason = reasons[k] != nil
        guard hadFailure || hadAttempt || hadReason else { return }
        if hadFailure { failures.remove(k) }
        if hadAttempt { attempts.removeValue(forKey: k) }
        if hadReason { reasons.removeValue(forKey: k) }
        entryOrder.removeAll { $0 == k }
    }

    private func touch(_ k: String) {
        if let idx = entryOrder.firstIndex(of: k) {
            entryOrder.remove(at: idx)
        }
        entryOrder.append(k)
        while entryOrder.count > maxEntries {
            let oldest = entryOrder.removeFirst()
            if failures.contains(oldest) { failures.remove(oldest) }
            if attempts[oldest] != nil { attempts.removeValue(forKey: oldest) }
            if reasons[oldest] != nil { reasons.removeValue(forKey: oldest) }
        }
    }
}

/// A square thumbnail filling its frame (the caller sizes and clips it, and keeps taps and VoiceOver's frame to it with
/// `.contentShape([.interaction, .accessibility], .rect)`: the picture is laid out past the frame, #18234). One that did
/// not load says so; its caller's button asks again (`ImageRetries`).
struct ChatThumbnail: View {
    var payload: ImagePayload
    var side: CGFloat = 360
    @State private var image: UIImage?
    private let retries = ImageRetries.shared

    var body: some View {
        let attempt = retries.attempt(payload)
        Group {
            if let img = image ?? ChatImageLoader.cached(payload, side: side) {
                Image(uiImage: img).resizable().scaledToFill()
            } else if retries.didFail(payload) {
                ImageNotLoaded(canRetry: payload.ref != nil)
            } else if attempt > 0 { // asked again: the tap shows it was taken
                ProgressView().controlSize(.small).frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                Color.clear
            }
        }
        .task(id: "\(payload.identity)#\(attempt)") {
            guard image == nil else { return }
            let loaded = await ChatImageLoader.image(payload, side: side)
            image = loaded
            if !Task.isCancelled { retries.loaded(payload, ok: loaded != nil) }
        }
    }
}

/// Said on an image's placeholder when its picture did not come (`Base64Image`, `ChatThumbnail`, `ViewedImageThumb`).
/// `canRetry`: loading it again can bring it (one fetched from the hub), not bytes already here that do not decode.
/// `retry` makes it a button; a thumbnail inside a tile's button leaves it out, the tile retries (`ImageRetries`).
struct ImageNotLoaded: View {
    var canRetry: Bool
    var retry: (() -> Void)? = nil

    var body: some View {
        if canRetry, let retry {
            Button(action: retry) { words.contentShape(.rect) }
                .buttonStyle(.plain)
                .accessibilityLabel("Image didn't load. Tap to retry")
        } else {
            words
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(canRetry ? Text("Image didn't load. Tap to retry") : Text("Can't show this image"))
        }
    }

    /// A narrow placeholder (a portrait screenshot, a small photo): the sentence, else Retry, else the symbol alone.
    private var words: some View {
        Group {
            if canRetry {
                ViewThatFits(in: .horizontal) {
                    Label("Image didn't load. Tap to retry", systemImage: Theme.Icon.retry)
                    Label("Retry [Components b8784c]", systemImage: Theme.Icon.retry)
                    ThemedIcon(Theme.Icon.retry)
                }
            } else {
                ViewThatFits(in: .horizontal) {
                    Label("Can't show this image", systemImage: Theme.Icon.error)
                    ThemedIcon(Theme.Icon.error)
                }
            }
        }
        .font(Theme.Font.label)
        .foregroundStyle(.secondary)
        .lineLimit(1)
        .padding(.horizontal, Theme.Space.s)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}
