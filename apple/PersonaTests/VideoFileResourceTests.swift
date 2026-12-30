import Foundation
import Testing
@testable import Persona

final class VideoReadLog: @unchecked Sendable {
    private let lock = NSLock()
    private var value: [Range<Int64>] = []
    var ranges: [Range<Int64>] { lock.withLock { value } }
    func append(_ range: Range<Int64>) { lock.withLock { value.append(range) } }
}

private final class VideoRetryTrace: @unchecked Sendable {
    private let lock = NSLock()
    private var _attempts = 0
    private var _revisions: [String?] = []
    private var _delays: [Duration] = []
    var attempts: Int { lock.withLock { _attempts } }
    var revisions: [String?] { lock.withLock { _revisions } }
    var delays: [Duration] { lock.withLock { _delays } }

    func recordAttempt(revision: String?) -> Int {
        lock.withLock {
            _attempts += 1
            _revisions.append(revision)
            return _attempts
        }
    }

    func recordDelay(_ delay: Duration) { lock.withLock { _delays.append(delay) } }
}

private final class VideoRetryProtocol: URLProtocol, @unchecked Sendable {
    enum Reply: Sendable {
        case status(Int)
        case fail(URLError.Code, partialBytes: Int = 0)
        case chunk(etag: String = "\"v1\"", status: Int = 206, truncatedBy: Int = 0)
    }

    struct RequestRecord: Equatable, Sendable {
        let range: String?
        let ifMatch: String?
    }

    private static let lock = NSLock()
    nonisolated(unsafe) private static var queues: [String: [Reply]] = [:]
    nonisolated(unsafe) private static var seen: [String: [RequestRecord]] = [:]

    static func configure(_ path: String, replies: [Reply]) {
        lock.withLock {
            queues[path] = replies
            seen[path] = []
        }
    }

    static func clear(_ path: String) {
        lock.withLock {
            queues.removeValue(forKey: path)
            seen.removeValue(forKey: path)
        }
    }

    static func requests(_ path: String) -> [RequestRecord] {
        lock.withLock { seen[path] ?? [] }
    }

    override class func canInit(with request: URLRequest) -> Bool { request.url?.host == "video-retry.invalid" }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let path = URLComponents(url: request.url!, resolvingAgainstBaseURL: false)?.queryItems?.first { $0.name == "path" }?.value ?? ""
        let record = RequestRecord(range: request.value(forHTTPHeaderField: "Range"),
                                   ifMatch: request.value(forHTTPHeaderField: "If-Match"))
        let reply: Reply = Self.lock.withLock {
            Self.seen[path, default: []].append(record)
            guard var queue = Self.queues[path], !queue.isEmpty else { return .status(500) }
            let next = queue.removeFirst()
            Self.queues[path] = queue
            return next
        }
        switch reply {
        case .status(let code):
            let body = Data(#"{"error":"status \#(code)"}"#.utf8)
            let headers = ["Content-Type": "application/json", "Content-Length": String(body.count)]
            let response = HTTPURLResponse(url: request.url!, statusCode: code, httpVersion: "HTTP/1.1", headerFields: headers)!
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: body)
            client?.urlProtocolDidFinishLoading(self)
        case .fail(let code, let partialBytes):
            if partialBytes > 0 {
                let headers = ["Content-Range": "bytes 0-3/100", "ETag": "\"v1\"", "Content-Length": "4", "Content-Type": "video/mp4"]
                let response = HTTPURLResponse(url: request.url!, statusCode: 206, httpVersion: "HTTP/1.1", headerFields: headers)!
                client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
                client?.urlProtocol(self, didLoad: Data(repeating: 9, count: partialBytes))
            }
            client?.urlProtocol(self, didFailWithError: URLError(code))
        case .chunk(let etag, let status, let truncatedBy):
            let body = Data([1, 2, 3, 4].prefix(max(0, 4 - truncatedBy)))
            var headers = ["ETag": etag, "Content-Type": "video/mp4",
                           "Content-Length": status == 206 ? "4" : "100"]
            if status == 206 { headers["Content-Range"] = "bytes 0-3/100" }
            let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: "HTTP/1.1", headerFields: headers)!
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: body)
            client?.urlProtocolDidFinishLoading(self)
        }
    }

    override func stopLoading() {}
}

struct VideoFileResourceTests {
    private func info(total: Int64 = 10 << 20) -> VideoFileRange {
        VideoFileRange(range: 0..<2, total: total, revision: "\"v1\"", mime: "video/mp4", data: Data([0, 0]))
    }

    @Test func middleAndTailReadsSkipPrefixAndReuseCachedChunks() async throws {
        let reads = VideoReadLog()
        let total: Int64 = (10 << 20) + 13
        let source = VideoFileSource(read: { range, revision in
            #expect(revision == "\"v1\"")
            reads.append(range)
            return VideoFileRange(range: range, total: total, revision: "\"v1\"", mime: "video/mp4",
                                  data: Data(repeating: 7, count: Int(range.count)))
        })
        let cache = try VideoFileCache(source: source, info: info(total: total), name: "preview.mp4")
        defer { cache.close() }
        let offset: Int64 = (6 << 20) + 17
        #expect(try await cache.data(at: offset, upToCount: 23) == Data(repeating: 7, count: 23))
        #expect(reads.ranges == [(6 << 20)..<((6 << 20) + VideoFileCache.chunkBytes)])
        #expect(try await cache.data(at: offset + 10, upToCount: 9) == Data(repeating: 7, count: 9))
        #expect(reads.ranges.count == 1)
        #expect(try await cache.data(at: total - 5, upToCount: 40).count == 5)
        #expect(reads.ranges.last?.upperBound == total)
        #expect(reads.ranges.allSatisfy { $0.lowerBound >= 6 << 20 })
        let url = cache.url
        cache.close()
        #expect(!FileManager.default.fileExists(atPath: url.path))
        await #expect(throws: CancellationError.self) { try await cache.data(at: offset, upToCount: 1) }
    }

    @Test func chunkBoundaryIsDeliveredInBoundedPieces() async throws {
        let metadata = info()
        let reads = VideoReadLog()
        let source = VideoFileSource(read: { range, _ in
            reads.append(range)
            return VideoFileRange(range: range, total: metadata.total, revision: metadata.revision,
                                  mime: metadata.mime, data: Data(repeating: 1, count: Int(range.count)))
        })
        let cache = try VideoFileCache(source: source, info: metadata, name: "clip.mp4")
        defer { cache.close() }
        #expect(try await cache.data(at: VideoFileCache.chunkBytes - 3, upToCount: 20).count == 3)
        #expect(try await cache.data(at: VideoFileCache.chunkBytes, upToCount: 17).count == 17)
        #expect(reads.ranges.count == 2)
        #expect(reads.ranges.allSatisfy { $0.count <= VideoFileCache.chunkBytes })
    }

    @Test(arguments: ["revision", "total", "range", "short"])
    func rejectsChangedOrIncompleteChunks(kind: String) async throws {
        let metadata = info()
        let source = VideoFileSource(read: { range, _ in
            VideoFileRange(range: kind == "range" ? 1..<(range.upperBound + 1) : range,
                           total: metadata.total + (kind == "total" ? 1 : 0),
                           revision: kind == "revision" ? "\"v2\"" : metadata.revision, mime: metadata.mime,
                           data: Data(repeating: 0, count: Int(range.count) - (kind == "short" ? 1 : 0)))
        })
        let cache = try VideoFileCache(source: source, info: metadata, name: "clip.mp4")
        defer { cache.close() }
        await #expect(throws: APIError.self) { try await cache.data(at: 0, upToCount: 1) }
    }

    @Test func cancelledReadDoesNotWriteOrRecreateClosedCache() async throws {
        let started = VideoReadLog()
        let metadata = info()
        let source = VideoFileSource(read: { range, _ in
            started.append(range)
            try await Task.sleep(for: .seconds(30))
            return VideoFileRange(range: range, total: metadata.total, revision: metadata.revision,
                                  mime: metadata.mime, data: Data(repeating: 0, count: Int(range.count)))
        })
        let cache = try VideoFileCache(source: source, info: metadata, name: "clip.mp4")
        let url = cache.url
        let task = Task { try await cache.data(at: 4 << 20, upToCount: 1) }
        let deadline = Date.now.addingTimeInterval(2)
        while started.ranges.isEmpty, Date.now < deadline { try await Task.sleep(for: .milliseconds(10)) }
        #expect(!started.ranges.isEmpty)
        task.cancel()
        cache.close()
        await #expect(throws: CancellationError.self) { try await task.value }
        #expect(!FileManager.default.fileExists(atPath: url.path))
    }

    @Test func validatesContentRangeLengthAndStrongRevision() throws {
        let url = URL(string: "https://hub.example.com/file/download")!
        let headers = ["Content-Range": "bytes 100-199/1000", "ETag": "\"v1\"", "Content-Length": "100", "Content-Type": "video/mp4"]
        let response = HTTPURLResponse(url: url, statusCode: 206, httpVersion: nil, headerFields: headers)!
        let result = try VideoFileSource.metadata(response, requested: 100..<200, revision: "\"v1\"")
        #expect(result.range == 100..<200 && result.total == 1000)
        for (key, bad) in [("Content-Range", "bytes 0-99/1000"), ("Content-Range", "bytes 100-200/1000"),
                           ("Content-Range", "bytes 100-199/*"), ("Content-Length", "99"),
                           ("ETag", "W/\"v1\""), ("ETag", "\"v2\"")] {
            var changed = headers
            changed[key] = bad
            let badResponse = HTTPURLResponse(url: url, statusCode: 206, httpVersion: nil, headerFields: changed)!
            #expect(throws: APIError.self) { try VideoFileSource.metadata(badResponse, requested: 100..<200, revision: "\"v1\"") }
        }
    }

    private func httpSource(path: String, retry: VideoFileChunkRetry) -> VideoFileSource {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [VideoRetryProtocol.self]
        let api = APIClient(config: ServerConfig(url: URL(string: "https://video-retry.invalid")!, token: "fixture-token"),
                            session: URLSession(configuration: configuration))
        let file = FileContent(path: path, name: "clip.mp4", size: 100, mime: "video/mp4", truncated: true, isDir: false)
        return VideoFileSource(api: api, ref: FileRef(machineID: "example-node", path: path, cwd: "/example"), file: file, retry: retry)
    }

    @Test(arguments: [502, 503, 504])
    func retriesTransientHTTPStatusesAndCachesRecoveredChunk(status: Int) async throws {
        let metadata = info()
        let trace = VideoRetryTrace()
        let retry = VideoFileChunkRetry(maxRetries: 3) { trace.recordDelay($0) }
        let source = VideoFileSource(read: { range, revision in
            if trace.recordAttempt(revision: revision) <= 2 {
                throw APIError(status: status, message: "upstream unavailable")
            }
            return VideoFileRange(range: range, total: metadata.total, revision: metadata.revision,
                                  mime: metadata.mime, data: Data(repeating: 5, count: Int(range.count)))
        }).retrying(retry)
        let cache = try VideoFileCache(source: source, info: metadata, name: "clip.mp4")
        defer { cache.close() }
        #expect(try await cache.data(at: 0, upToCount: 16) == Data(repeating: 5, count: 16))
        #expect(trace.attempts == 3)
        #expect(trace.revisions == [metadata.revision, metadata.revision, metadata.revision])
        #expect(trace.delays == [.seconds(0.5), .seconds(1)])
        #expect(try await cache.data(at: 4, upToCount: 8) == Data(repeating: 5, count: 8))
        #expect(trace.attempts == 3)
    }

    @Test(arguments: [
        URLError.Code.timedOut,
        .networkConnectionLost,
        .notConnectedToInternet,
        .cannotConnectToHost,
        .dnsLookupFailed,
    ])
    func retriesTransientNetworkErrors(code: URLError.Code) async throws {
        let metadata = info()
        let trace = VideoRetryTrace()
        let retry = VideoFileChunkRetry(maxRetries: 3) { trace.recordDelay($0) }
        let source = VideoFileSource(read: { range, revision in
            if trace.recordAttempt(revision: revision) <= 2 {
                throw URLError(code)
            }
            return VideoFileRange(range: range, total: metadata.total, revision: metadata.revision,
                                  mime: metadata.mime, data: Data(repeating: 9, count: Int(range.count)))
        }).retrying(retry)
        let cache = try VideoFileCache(source: source, info: metadata, name: "clip.mp4")
        defer { cache.close() }
        #expect(try await cache.data(at: 0, upToCount: 12) == Data(repeating: 9, count: 12))
        #expect(trace.attempts == 3)
        #expect(trace.delays == [.seconds(0.5), .seconds(1)])
    }

    @Test func throwsLastErrorAfterRetryLimitExhausted() async throws {
        let metadata = info()
        let trace = VideoRetryTrace()
        let retry = VideoFileChunkRetry(maxRetries: 3) { trace.recordDelay($0) }
        let errors: [any Error] = [
            APIError(status: 502, message: "bad gateway"),
            APIError(status: 503, message: "restarting"),
            APIError(status: 504, message: "gateway timeout"),
            URLError(.timedOut),
        ]
        let source = VideoFileSource(read: { range, revision in
            let attempt = trace.recordAttempt(revision: revision)
            if attempt <= errors.count { throw errors[attempt - 1] }
            return VideoFileRange(range: range, total: metadata.total, revision: metadata.revision,
                                  mime: metadata.mime, data: Data(repeating: 3, count: Int(range.count)))
        }).retrying(retry)
        let cache = try VideoFileCache(source: source, info: metadata, name: "clip.mp4")
        defer { cache.close() }
        do {
            _ = try await cache.data(at: 0, upToCount: 8)
            Issue.record("Expected retry exhaustion to throw")
        } catch let error as URLError {
            #expect(error.code == .timedOut)
        }
        #expect(trace.attempts == 4)
        #expect(trace.delays == [.seconds(0.5), .seconds(1), .seconds(2)])
        #expect(try await cache.data(at: 0, upToCount: 8) == Data(repeating: 3, count: 8))
        #expect(trace.attempts == 5)
    }

    @Test func doesNotRetryPermanentErrorsTLSOrCancellation() async throws {
        let metadata = info()
        let nonRetryable: [any Error] = [
            APIError(status: 412, message: "changed"),
            APIError(status: 404, message: "not found"),
            APIError(status: 403, message: "forbidden"),
            APIError(status: 416, message: "range not satisfiable"),
            APIError(status: 500, message: "internal"),
            VideoFileSource.invalidResponse,
            URLError(.cancelled),
            URLError(.secureConnectionFailed),
            URLError(.serverCertificateUntrusted),
            CancellationError(),
        ]
        for failure in nonRetryable {
            let trace = VideoRetryTrace()
            let retry = VideoFileChunkRetry(maxRetries: 3) { trace.recordDelay($0) }
            let source = VideoFileSource(read: { _, revision in
                _ = trace.recordAttempt(revision: revision)
                throw failure
            }).retrying(retry)
            let cache = try VideoFileCache(source: source, info: metadata, name: "clip.mp4")
            defer { cache.close() }
            await #expect(throws: (any Error).self) { try await cache.data(at: 0, upToCount: 4) }
            #expect(trace.attempts == 1)
            #expect(trace.delays.isEmpty)
        }
    }

    @Test func cancellationDuringRetryBackoffStopsImmediately() async throws {
        let metadata = info()
        let trace = VideoRetryTrace()
        let retry = VideoFileChunkRetry(maxRetries: 3) { delay in
            trace.recordDelay(delay)
            try await Task.sleep(for: .seconds(30))
        }
        let source = VideoFileSource(read: { _, revision in
            _ = trace.recordAttempt(revision: revision)
            throw APIError(status: 503, message: "restarting")
        }).retrying(retry)
        let cache = try VideoFileCache(source: source, info: metadata, name: "clip.mp4")
        defer { cache.close() }
        let task = Task { try await cache.data(at: 0, upToCount: 4) }
        let deadline = Date.now.addingTimeInterval(2)
        while trace.delays.isEmpty, Date.now < deadline { try await Task.sleep(for: .milliseconds(10)) }
        #expect(trace.delays == [.seconds(0.5)])
        task.cancel()
        await #expect(throws: CancellationError.self) { try await task.value }
        #expect(trace.attempts == 1)
    }

    @Test func httpRetriesPreserveIfMatchAndRejectRevisionChangeAndNonTransientResponses() async throws {
        // Transient 503 + mid-stream connection drop recover with identical Range and If-Match headers.
        do {
            let path = "recover-" + UUID().uuidString
            VideoRetryProtocol.configure(path, replies: [
                .status(503),
                .fail(.networkConnectionLost, partialBytes: 1),
                .chunk(etag: "\"v1\""),
            ])
            defer { VideoRetryProtocol.clear(path) }
            let trace = VideoRetryTrace()
            let source = httpSource(path: path, retry: VideoFileChunkRetry(maxRetries: 3) { trace.recordDelay($0) })
            defer { source.close() }
            let result = try await source.read(0..<4, "\"v1\"")
            #expect(result.data == Data([1, 2, 3, 4]))
            #expect(trace.delays == [.seconds(0.5), .seconds(1)])
            let expected = VideoRetryProtocol.RequestRecord(range: "bytes=0-3", ifMatch: "\"v1\"")
            #expect(VideoRetryProtocol.requests(path) == [expected, expected, expected])
        }

        // File changed during retry: 503 then 412 fails immediately without further retries.
        do {
            let path = "changed-412-" + UUID().uuidString
            VideoRetryProtocol.configure(path, replies: [.status(503), .status(412), .chunk(etag: "\"v1\"")])
            defer { VideoRetryProtocol.clear(path) }
            let trace = VideoRetryTrace()
            let source = httpSource(path: path, retry: VideoFileChunkRetry(maxRetries: 3) { trace.recordDelay($0) })
            defer { source.close() }
            do {
                _ = try await source.read(0..<4, "\"v1\"")
                Issue.record("Expected 412 to fail immediately")
            } catch let error as APIError {
                #expect(error.status == 412)
            }
            let expected = VideoRetryProtocol.RequestRecord(range: "bytes=0-3", ifMatch: "\"v1\"")
            #expect(VideoRetryProtocol.requests(path) == [expected, expected])
            #expect(trace.delays == [.seconds(0.5)])
        }

        // File revision changed in 206 ETag during retry: rejected immediately without retrying.
        do {
            let path = "changed-etag-" + UUID().uuidString
            VideoRetryProtocol.configure(path, replies: [.status(503), .chunk(etag: "\"v2\""), .chunk(etag: "\"v1\"")])
            defer { VideoRetryProtocol.clear(path) }
            let trace = VideoRetryTrace()
            let source = httpSource(path: path, retry: VideoFileChunkRetry(maxRetries: 3) { trace.recordDelay($0) })
            defer { source.close() }
            await #expect(throws: APIError.self) { try await source.read(0..<4, "\"v1\"") }
            #expect(VideoRetryProtocol.requests(path).count == 2)
            #expect(trace.delays == [.seconds(0.5)])
        }

        // Whole-file 200 fallback, truncated 206 body, and 404 fail on the first attempt with zero retries.
        for reply in [VideoRetryProtocol.Reply.chunk(status: 200), .chunk(truncatedBy: 1), .status(404)] {
            let path = "no-retry-" + UUID().uuidString
            VideoRetryProtocol.configure(path, replies: [reply, .chunk(etag: "\"v1\"")])
            defer { VideoRetryProtocol.clear(path) }
            let trace = VideoRetryTrace()
            let source = httpSource(path: path, retry: VideoFileChunkRetry(maxRetries: 3) { trace.recordDelay($0) })
            defer { source.close() }
            await #expect(throws: APIError.self) { try await source.read(0..<4, "\"v1\"") }
            #expect(VideoRetryProtocol.requests(path).count == 1)
            #expect(trace.delays.isEmpty)
        }
    }

    @MainActor @Test(.enabled(if: ProcessInfo.processInfo.environment["PERSONA_VIDEO_HUB"] != nil))
    func realHTTPReadsMiddleTailAndRejectsChangedRevision() async throws {
        let url = try #require(ProcessInfo.processInfo.environment["PERSONA_VIDEO_HUB"].flatMap(URL.init(string:)))
        let api = APIClient(config: ServerConfig(url: url, token: "mock"))
        let file = FileContent(path: "/Users/me/code/weather/media/preview.mp4", name: "preview.mp4", size: 0, mime: "video/mp4", truncated: true, isDir: false)
        let source = VideoFileSource(api: api, ref: FileRef(machineID: "macbook", path: file.path), file: file)
        defer { source.close() }
        let info = try await source.read(0..<2, nil)
        #expect(info.data.count == 2 && info.total > 2 << 20)
        let offset = info.total / 2
        let middle = try await source.read(offset..<(offset + 100), info.revision)
        #expect(middle.range.lowerBound == offset && middle.data.count == 100)
        let tail = try await source.read((info.total - 10)..<info.total, info.revision)
        #expect(tail.data.count == 10)
        do {
            _ = try await source.read(0..<2, "\"changed\"")
            Issue.record("A changed revision must be rejected")
        } catch let error as APIError {
            #expect(error.status == 412)
            #expect(error.message.contains("已改变"))
        }
    }
}
