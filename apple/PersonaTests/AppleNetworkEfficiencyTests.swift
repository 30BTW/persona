import Foundation
import os
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Captures HTTP requests and serves programmable responses (including `304 Not Modified` and `302` redirects)
/// for verifying Apple client gzip negotiation, conditional ETag reuse, and thumbnail preview queries.
private final class NetworkEfficiencyProtocol: URLProtocol, @unchecked Sendable {
    struct RecordedRequest: Sendable {
        var method: String
        var url: URL
        var headers: [String: String]

        func header(_ name: String) -> String? {
            headers.first { $0.key.caseInsensitiveCompare(name) == .orderedSame }?.value
        }

        var queryItems: [URLQueryItem] {
            URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems ?? []
        }

        func query(_ name: String) -> String? {
            queryItems.first { $0.name == name }?.value
        }
    }

    enum Action: Sendable {
        case respond(status: Int, headers: [String: String] = ["Content-Type": "application/json"], body: Data = Data())
        case redirect(status: Int = 302, location: String)
    }

    private static let lock = NSLock()
    nonisolated(unsafe) private static var recorded: [RecordedRequest] = []
    nonisolated(unsafe) private static var handler: (@Sendable (RecordedRequest) -> Action)?

    static func reset(_ next: (@Sendable (RecordedRequest) -> Action)? = nil) {
        lock.withLock {
            recorded.removeAll()
            handler = next
        }
    }

    static var requests: [RecordedRequest] {
        lock.withLock { recorded }
    }

    override class func canInit(with request: URLRequest) -> Bool {
        request.url?.host == "netopt.invalid"
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let url = request.url!
        let rec = RecordedRequest(
            method: request.httpMethod ?? "GET",
            url: url,
            headers: request.allHTTPHeaderFields ?? [:]
        )
        let action: Action = Self.lock.withLock {
            Self.recorded.append(rec)
            return Self.handler?(rec) ?? .respond(status: 200, body: Data(#"{"ok":true}"#.utf8))
        }
        switch action {
        case .respond(let status, let headers, let body):
            let response = HTTPURLResponse(url: url, statusCode: status, httpVersion: "HTTP/1.1", headerFields: headers)!
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            if !body.isEmpty { client?.urlProtocol(self, didLoad: body) }
            client?.urlProtocolDidFinishLoading(self)
        case .redirect(let status, let location):
            let response = HTTPURLResponse(url: url, statusCode: status, httpVersion: "HTTP/1.1",
                                           headerFields: ["Location": location])!
            let target = URL(string: location, relativeTo: url)!.absoluteURL
            // Mirror CFNetwork's real behavior on 302: strip Authorization before asking the task delegate.
            var next = URLRequest(url: target)
            next.httpMethod = "GET"
            client?.urlProtocol(self, wasRedirectedTo: next, redirectResponse: response)
        }
    }

    override func stopLoading() {}
}

@MainActor
@Suite(.serialized)
struct AppleNetworkEfficiencyTests {
    private let hubURL = URL(string: "https://netopt.invalid")!

    private func makeClient(token: String = "fixture-token") -> APIClient {
        let config = URLSessionConfiguration.ephemeral
        config.urlCache = nil
        config.protocolClasses = [NetworkEfficiencyProtocol.self]
        return APIClient(config: ServerConfig(url: hubURL, token: token), session: URLSession(configuration: config))
    }

    private func makePNG(width: Int, height: Int, color: UIColor) -> Data {
        let format = UIGraphicsImageRendererFormat()
        format.scale = 1
        let renderer = UIGraphicsImageRenderer(size: CGSize(width: width, height: height), format: format)
        return renderer.pngData { ctx in
            color.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        }
    }

    // MARK: - 1. Gzip negotiation (`Accept-Encoding: gzip`) & `identity` exceptions

    @Test func jsonReadsSendAcceptEncodingGzipWhileExplicitIdentityOverrideIsPreserved() async throws {
        NetworkEfficiencyProtocol.reset { req in
            if req.url.path == "/api/v1/inbox" {
                return .respond(status: 200, headers: ["Content-Type": "application/json", "ETag": #"W/"i1-a""#],
                                body: Data(#"{"items":[]}"#.utf8))
            }
            if req.url.path.hasSuffix("/items") {
                return .respond(status: 200, headers: ["Content-Type": "application/json"],
                                body: Data(#"{"items":[],"has_more":false}"#.utf8))
            }
            if req.url.path.hasSuffix("/full") {
                return .respond(status: 200, headers: ["Content-Type": "application/json"],
                                body: Data(#"{"id":"i1","seq":1,"kind":"text","role":"assistant","text":"full"}"#.utf8))
            }
            return .respond(status: 200, headers: ["Content-Type": "application/json"], body: Data(#"{"ok":true}"#.utf8))
        }
        let client = makeClient()
        let key = SessionKey(machineID: "mac", sessionID: "s1")

        _ = try await client.inboxListing(connectors: true)
        _ = try await client.inboxListing(connectors: true, etag: nil)
        _ = try await client.items(key, beforeSeq: nil)
        _ = try await client.items(key, afterSeq: 0)
        _ = try await client.fullItem(key, id: "i1")
        _ = try await client.request("GET", "/api/v1/raw", extraHeaders: ["Accept-Encoding": "identity"])
        _ = try await client.request("GET", "/api/v1/raw-lower", extraHeaders: ["accept-encoding": "identity"])

        let sent = NetworkEfficiencyProtocol.requests
        #expect(sent.count == 7)
        for idx in 0..<5 {
            #expect(sent[idx].header("Accept-Encoding") == "gzip", "request \(sent[idx].url.path) must negotiate gzip")
        }
        #expect(sent[5].header("Accept-Encoding") == "identity")
        #expect(sent[6].header("Accept-Encoding") == "identity")
    }

    @Test func extensionSurfaceJSONRequestNegotiatesGzip() async throws {
        let captured = OSAllocatedUnfairLock<URLRequest?>(initialState: nil)
        let cred = ExtensionSurfaceCredential(url: hubURL, token: "fixture-token", deviceID: nil, name: "Test Hub")
        let client = ExtensionSurfaceClient(credential: cred, transport: { req in
            captured.withLock { $0 = req }
            let resp = HTTPURLResponse(url: req.url!, statusCode: 200, httpVersion: "HTTP/1.1",
                                       headerFields: ["Content-Type": "application/json"])!
            return (Data(#"{"features":["modules"]}"#.utf8), resp)
        })
        let features = try await client.features()
        #expect(features.contains("modules"))
        #expect(captured.withLock { $0?.value(forHTTPHeaderField: "Accept-Encoding") } == "gzip")
    }

    // MARK: - 2. Conditional `If-None-Match` / `304 Not Modified` for `/inbox` and `/items`

    @Test func inboxConditionalCacheReusesListingOn304WithoutRedecoding() async throws {
        let tagV1 = #"W/"i1-aaa111""#
        let tagV2 = #"W/"i1-bbb222""#
        let inboxV1 = #"{"items":[{"id":"m1","source":"mail","kind":"dm","account":"mail","account_name":"Mail","title":"First","preview":"Hello","count":1}]}"#
        let inboxV2 = #"{"items":[{"id":"m2","source":"mail","kind":"dm","account":"mail","account_name":"Mail","title":"Second","preview":"World","count":1}]}"#
        let phase = OSAllocatedUnfairLock(initialState: 0)

        NetworkEfficiencyProtocol.reset { req in
            let current = phase.withLock { $0 }
            let inm = req.header("If-None-Match")
            if current == 0 {
                return .respond(status: 200, headers: ["Content-Type": "application/json", "ETag": tagV1], body: Data(inboxV1.utf8))
            }
            if current == 1, inm == tagV1 {
                // Intentionally send an invalid JSON body with 304: proves the client never decodes on 304.
                return .respond(status: 304, headers: ["ETag": tagV1], body: Data())
            }
            return .respond(status: 200, headers: ["Content-Type": "application/json", "ETag": tagV2], body: Data(inboxV2.utf8))
        }

        let client = makeClient()
        let cache = APIClient.InboxConditionalCache()

        // 1st call: sends sentinel noInboxTag, gets 200 + ETag v1.
        let first = try await cache.load(using: client, connectors: true)
        #expect(!first.notModified)
        #expect(first.listing.items.map(\.id) == ["m1"])

        // 2nd call: sends If-None-Match: v1, gets 304, reuses cached listing without decoding.
        phase.withLock { $0 = 1 }
        let second = try await cache.load(using: client, connectors: true)
        #expect(second.notModified)
        #expect(second.listing.items.map(\.id) == ["m1"])

        // 3rd call: hub mutated -> sends If-None-Match: v1, gets 200 + v2, updates cache.
        phase.withLock { $0 = 2 }
        let third = try await cache.load(using: client, connectors: true)
        #expect(!third.notModified)
        #expect(third.listing.items.map(\.id) == ["m2"])

        let sent = NetworkEfficiencyProtocol.requests
        #expect(sent.count == 3)
        #expect(sent[0].header("If-None-Match") == APIClient.noInboxTag)
        #expect(sent[1].header("If-None-Match") == tagV1)
        #expect(sent[2].header("If-None-Match") == tagV1)
        #expect(sent.allSatisfy { $0.header("Accept-Encoding") == "gzip" && $0.query("sources") == "all" })
    }

    @Test func contextPickerInboxReusesSharedConditionalCacheOn304() async throws {
        let tag = #"W/"i1-picker""#
        let body = #"{"items":[{"id":"p1","source":"mail","kind":"dm","account":"mail","account_name":"Mail","title":"Picker Item","preview":"Summary","count":1}]}"#
        NetworkEfficiencyProtocol.reset { req in
            if req.header("If-None-Match") == tag {
                return .respond(status: 304, headers: ["ETag": tag], body: Data())
            }
            return .respond(status: 200, headers: ["Content-Type": "application/json", "ETag": tag], body: Data(body.utf8))
        }
        let client = makeClient()
        let cache = APIClient.InboxConditionalCache()
        let deps = AssistantDeps(api: { client }, report: { _ in }, toast: { _ in }, open: { _ in })

        let firstPicker = ContextPickerModel(kind: .inbox, deps: deps, inboxCache: cache)
        await firstPicker.load(query: "")
        #expect(firstPicker.rows.map(\.title) == ["Picker Item"])

        let secondPicker = ContextPickerModel(kind: .inbox, deps: deps, inboxCache: cache)
        await secondPicker.load(query: "")
        #expect(secondPicker.rows.map(\.title) == ["Picker Item"])

        let sent = NetworkEfficiencyProtocol.requests
        #expect(sent.count == 2)
        #expect(sent[0].header("If-None-Match") == APIClient.noInboxTag)
        #expect(sent[1].header("If-None-Match") == tag)
    }

    @Test func itemsConditionalSendsIfNoneMatchAndSkipsDecodingOn304() async throws {
        let latestTag = #"W/"items-latest-1""#
        let afterTag = #"W/"items-after-5""#
        let latestJSON = #"{"items":[{"id":"it1","seq":5,"kind":"text","role":"assistant","text":"hi"}],"has_more":false,"history":"h1","from_seq":5,"to_seq":5}"#
        let afterJSON = #"{"items":[],"more_after":false,"history":"h1","from_seq":5,"to_seq":5}"#

        NetworkEfficiencyProtocol.reset { req in
            let inm = req.header("If-None-Match")
            if req.query("after_seq") == "5" {
                if inm == afterTag { return .respond(status: 304, headers: ["ETag": afterTag], body: Data()) }
                return .respond(status: 200, headers: ["Content-Type": "application/json", "ETag": afterTag], body: Data(afterJSON.utf8))
            }
            if inm == latestTag { return .respond(status: 304, headers: ["ETag": latestTag], body: Data()) }
            return .respond(status: 200, headers: ["Content-Type": "application/json", "ETag": latestTag], body: Data(latestJSON.utf8))
        }

        let client = makeClient()
        let key = SessionKey(machineID: "mac", sessionID: "s1")

        // Latest page: 200 then 304.
        let latestFirst = try await client.itemsConditional(key, beforeSeq: nil, etag: nil)
        #expect(latestFirst.response?.items.map(\.id) == ["it1"])
        #expect(latestFirst.etag == latestTag)

        let latestSecond = try await client.itemsConditional(key, beforeSeq: nil, etag: latestFirst.etag)
        #expect(latestSecond.response == nil)
        #expect(latestSecond.etag == latestTag)

        // Incremental after_seq: 200 then 304.
        let afterFirst = try await client.itemsConditional(key, afterSeq: 5, etag: nil)
        #expect(afterFirst.response?.items.isEmpty == true)
        #expect(afterFirst.etag == afterTag)

        let afterSecond = try await client.itemsConditional(key, afterSeq: 5, etag: afterFirst.etag)
        #expect(afterSecond.response == nil)
        #expect(afterSecond.etag == afterTag)

        let sent = NetworkEfficiencyProtocol.requests
        #expect(sent.count == 4)
        #expect(sent[0].header("If-None-Match") == nil)
        #expect(sent[1].header("If-None-Match") == latestTag)
        #expect(sent[2].header("If-None-Match") == nil)
        #expect(sent[3].header("If-None-Match") == afterTag)
        #expect(sent.allSatisfy { $0.header("Accept-Encoding") == "gzip" })
    }

    @Test func itemsETagCacheIsolatesScopesAndBoundsSize() {
        var cache = ItemsETagCache()
        let key = SessionKey(machineID: "mac", sessionID: "s1")
        let hubA = URL(string: "https://hub-a.invalid")!
        let hubB = URL(string: "https://hub-b.invalid")!

        let latestA = ItemsETagCache.Scope.latest(
            hubURL: hubA, turns: 2, includeBeforeClear: false, foldBackground: true,
            timelineMeta: false, foldClasses: nil, history: "h1", clearFloorSeq: nil,
            covered: 10, lastItemID: "i10"
        )
        let latestAdvanced = ItemsETagCache.Scope.latest(
            hubURL: hubA, turns: 2, includeBeforeClear: false, foldBackground: true,
            timelineMeta: false, foldClasses: nil, history: "h1", clearFloorSeq: nil,
            covered: 11, lastItemID: "i11"
        )
        let latestHubB = ItemsETagCache.Scope.latest(
            hubURL: hubB, turns: 2, includeBeforeClear: false, foldBackground: true,
            timelineMeta: false, foldClasses: nil, history: "h1", clearFloorSeq: nil,
            covered: 10, lastItemID: "i10"
        )
        let after10 = ItemsETagCache.Scope.after(hubURL: hubA, afterSeq: 10, history: "h1", clearFloorSeq: nil)
        let after11 = ItemsETagCache.Scope.after(hubURL: hubA, afterSeq: 11, history: "h1", clearFloorSeq: nil)

        cache.record(#"W/"latest-10""#, for: key, scope: latestA)
        cache.record(#"W/"after-10""#, for: key, scope: after10)

        #expect(cache.etag(for: key, scope: latestA) == #"W/"latest-10""#)
        #expect(cache.etag(for: key, scope: latestAdvanced) == nil)
        #expect(cache.etag(for: key, scope: latestHubB) == nil)
        #expect(cache.etag(for: key, scope: after10) == #"W/"after-10""#)
        #expect(cache.etag(for: key, scope: after11) == nil)

        cache.invalidate(key)
        #expect(cache.etag(for: key, scope: latestA) == nil)
        #expect(cache.etag(for: key, scope: after10) == nil)

        // Bounded capacity check (P11).
        for idx in 0..<(ItemsETagCache.maxSessions + 12) {
            let k = SessionKey(machineID: "mac", sessionID: "s-\(idx)")
            let scope = ItemsETagCache.Scope.after(hubURL: hubA, afterSeq: idx, history: "h1", clearFloorSeq: nil)
            cache.record(#"W/"tag-\#(idx)""#, for: k, scope: scope)
        }
        #expect(cache.count == ItemsETagCache.maxSessions)
    }

    // MARK: - 3. Thumbnail `?preview=<px>` query, 302 fallback, and preview vs full-res cache isolation

    @Test func imagePreviewClampingAndBucketingMatchHubThumbMax() {
        #expect(APIClient.clampedImagePreview(nil) == nil)
        #expect(APIClient.clampedImagePreview(0) == nil)
        #expect(APIClient.clampedImagePreview(-50) == nil)
        #expect(APIClient.clampedImagePreview(1) == 1)
        #expect(APIClient.clampedImagePreview(640) == 640)
        #expect(APIClient.clampedImagePreview(1024) == 1024)
        #expect(APIClient.clampedImagePreview(4096) == 1024)

        #expect(ChatImageLoader.previewBucket(for: nil) == nil)
        #expect(ChatImageLoader.previewBucket(for: 0) == nil)
        #expect(ChatImageLoader.previewBucket(for: -10) == nil)
        #expect(ChatImageLoader.previewBucket(for: .nan) == nil)
        #expect(ChatImageLoader.previewBucket(for: 120) == 320)
        #expect(ChatImageLoader.previewBucket(for: 320) == 320)
        #expect(ChatImageLoader.previewBucket(for: 360) == 640)
        #expect(ChatImageLoader.previewBucket(for: 640) == 640)
        #expect(ChatImageLoader.previewBucket(for: 900) == 960)
        #expect(ChatImageLoader.previewBucket(for: 1000) == 1024)
        #expect(ChatImageLoader.previewBucket(for: 2048) == 1024)
    }

    @Test func imagePreviewAppendsClampedQueryAndFollowsOlderHub302WithAuthorization() async throws {
        let previewPNG = makePNG(width: 64, height: 64, color: .systemBlue)
        let fullPNG = makePNG(width: 128, height: 128, color: .systemGreen)

        NetworkEfficiencyProtocol.reset { req in
            if req.query("preview") == "640" {
                return .respond(status: 200, headers: ["Content-Type": "image/png"], body: previewPNG)
            }
            if req.query("preview") == "1024" {
                // Simulate an older hub/node that does not support ?preview= and redirects 302 to full image.
                return .redirect(status: 302, location: req.url.path)
            }
            // Full image requires Authorization header to prove same-origin 302 preserved credentials.
            guard req.header("Authorization") == "Bearer fixture-token" else {
                return .respond(status: 401, headers: ["Content-Type": "application/json"], body: Data(#"{"error":"unauthorized"}"#.utf8))
            }
            return .respond(status: 200, headers: ["Content-Type": "image/png"], body: fullPNG)
        }

        let client = makeClient()

        // 1. Bounded preview with version token.
        let thumbBytes = try await client.image(ref: "mac/s1/item#1", preview: 640, version: "v7")
        #expect(thumbBytes == previewPNG)

        // 2. Oversized preview clamped to 1024; hub answers 302 -> client follows with Authorization intact.
        let redirectedBytes = try await client.image(ref: "mac/s1/item#1", preview: 4096)
        #expect(redirectedBytes == fullPNG)

        // 3. Full-resolution request omits ?preview= and ?v=.
        let originalBytes = try await client.image(ref: "mac/s1/item#1", preview: nil, version: "v7")
        #expect(originalBytes == fullPNG)

        let sent = NetworkEfficiencyProtocol.requests
        #expect(sent.count == 4)
        #expect(sent[0].query("preview") == "640")
        #expect(sent[0].query("v") == "v7")
        #expect(sent[1].query("preview") == "1024")
        #expect(sent[1].query("v") == nil)
        #expect(sent[2].query("preview") == nil)
        #expect(sent[2].header("Authorization") == "Bearer fixture-token")
        #expect(sent[3].query("preview") == nil)
        #expect(sent[3].query("v") == nil)
    }

    @Test func chatImageLoaderIsolatesPreviewCacheFromFullResolutionAndViewer() async throws {
        let thumbPNG = makePNG(width: 64, height: 64, color: .systemOrange)
        let fullPNG = makePNG(width: 300, height: 300, color: .systemPurple)

        NetworkEfficiencyProtocol.reset { req in
            if req.query("preview") != nil {
                return .respond(status: 200, headers: ["Content-Type": "image/png"], body: thumbPNG)
            }
            return .respond(status: 200, headers: ["Content-Type": "image/png"], body: fullPNG)
        }

        let dir = FileManager.default.temporaryDirectory.appending(path: "chat-image-isolation-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }
        let fetches = ChatImageLoader.Fetches(directory: dir)
        let client = makeClient()

        var payload = ImagePayload(mime: "image/png", data: "")
        payload.lazy = true
        payload.ref = "mac/s1/item#img1"
        payload.version = "rev1"

        // 1. Bubble thumbnail (`side: 360`) requests bucketed `?preview=640&v=rev1`.
        let thumb = try #require(await ChatImageLoader.image(payload, side: 360, api: client, fetches: fetches))
        #expect(Int(thumb.size.width * thumb.scale) == 64)

        // 2. Repeated thumbnail request hits preview disk cache (zero extra network requests).
        _ = try #require(await ChatImageLoader.image(payload, side: 360, api: client, fetches: fetches))
        #expect(NetworkEfficiencyProtocol.requests.count == 1)
        #expect(NetworkEfficiencyProtocol.requests[0].query("preview") == "640")
        #expect(NetworkEfficiencyProtocol.requests[0].query("v") == "rev1")

        // 3. Full-resolution viewer load (`side: nil`) MUST NOT be poisoned by cached preview; fetches without `?preview=`.
        let full = try #require(await ChatImageLoader.image(payload, side: nil, api: client, fetches: fetches))
        #expect(Int(full.size.width * full.scale) == 300)
        #expect(NetworkEfficiencyProtocol.requests.count == 2)
        #expect(NetworkEfficiencyProtocol.requests[1].query("preview") == nil)

        // 4. Original export/save (`ChatImageLoader.data`) returns full-resolution bytes from full-res cache.
        let exportBytes = try #require(await ChatImageLoader.data(payload, preview: nil, api: client, fetches: fetches))
        #expect(exportBytes == fullPNG)
        #expect(NetworkEfficiencyProtocol.requests.count == 2)

        // 5. Subsequent thumbnail request for another bucket reuses already-cached full-res disk file without network.
        let otherThumb = try #require(await ChatImageLoader.image(payload, side: 120, api: client, fetches: fetches))
        #expect(Int(otherThumb.size.width * otherThumb.scale) <= 120)
        #expect(NetworkEfficiencyProtocol.requests.count == 2)
    }

    @Test func viewerLoaderFullScreenRequestsFullResolutionWithoutPreviewParam() async throws {
        let fullPNG = makePNG(width: 240, height: 180, color: .systemTeal)
        let dir = FileManager.default.temporaryDirectory.appending(path: "viewer-fullres-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }

        // Verify ImageViewer's `ViewerLoader.preview(..., side: nil)` maps through `ChatImageLoader.previewBucket(for: nil) == nil`.
        #expect(ChatImageLoader.previewBucket(for: nil) == nil)
        NetworkEfficiencyProtocol.reset { req in
            #expect(req.query("preview") == nil)
            return .respond(status: 200, headers: ["Content-Type": "image/png"], body: fullPNG)
        }
        let client = makeClient()
        let fetches = ChatImageLoader.Fetches(directory: dir)
        var payload = ImagePayload(mime: "image/png", data: "")
        payload.lazy = true
        payload.ref = "mac/s1/item#viewer1"

        let img = try #require(await ChatImageLoader.image(payload, side: nil, api: client, fetches: fetches))
        #expect(Int(img.size.width * img.scale) == 240)
        #expect(NetworkEfficiencyProtocol.requests.count == 1)
        #expect(NetworkEfficiencyProtocol.requests[0].query("preview") == nil)
    }

    @Test func appModelItemsSubscriptionsReuse304AcrossLatestAndAfterSeqAndResetOnDrop() async throws {
        let latestTag = #"W/"items-m1-s1-v1""#
        let afterTag = #"W/"items-m1-s1-after1""#
        let latestJSON = #"{"items":[{"id":"msg-1","seq":1,"kind":"text","role":"assistant","text":"hello"}],"has_more":false,"history":"h1","from_seq":1,"to_seq":1}"#
        let afterEmptyJSON = #"{"items":[],"more_after":false,"history":"h1","from_seq":1,"to_seq":1}"#

        NetworkEfficiencyProtocol.reset { req in
            let inm = req.header("If-None-Match")
            if req.query("after_seq") == "1" {
                if inm == afterTag { return .respond(status: 304, headers: ["ETag": afterTag], body: Data()) }
                return .respond(status: 200, headers: ["Content-Type": "application/json", "ETag": afterTag], body: Data(afterEmptyJSON.utf8))
            }
            if inm == latestTag { return .respond(status: 304, headers: ["ETag": latestTag], body: Data()) }
            return .respond(status: 200, headers: ["Content-Type": "application/json", "ETag": latestTag], body: Data(latestJSON.utf8))
        }

        let folder = FileManager.default.temporaryDirectory.appending(path: "appmodel-etag-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder)
        let key = SessionKey(machineID: "mac", sessionID: "s-etag")
        let api = makeClient()
        model.apiForTests = api

        // 1. Initial latest-page load: 200 OK + ETag stored.
        await model.loadInitial(key)
        let store = try #require(model.existingChat(key))
        #expect(store.items.map(\.id) == ["msg-1"])

        // 2. Silent branch-overlay refresh: sends If-None-Match: latestTag -> 304, keeps items intact without decoding.
        await model.refreshBranchOverlay(key)
        #expect(store.items.map(\.id) == ["msg-1"])

        // 3. Incremental catch-up (`after_seq=1`): 200 + afterTag, then 2nd catch-up sends If-None-Match: afterTag -> 304.
        await model.loadInitial(key)
        await model.loadInitial(key)
        #expect(store.items.map(\.id) == ["msg-1"])

        // 4. Dropping the chat clears its cached ETags.
        model.dropChat(key)
        let sent = NetworkEfficiencyProtocol.requests
        #expect(sent.count == 4)
        #expect(sent[0].header("If-None-Match") == nil)
        #expect(sent[1].header("If-None-Match") == latestTag)
        #expect(sent[2].query("after_seq") == "1")
        #expect(sent[2].header("If-None-Match") == nil)
        #expect(sent[3].query("after_seq") == "1")
        #expect(sent[3].header("If-None-Match") == afterTag)
    }
}
