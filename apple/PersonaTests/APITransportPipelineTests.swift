import Foundation
import Testing
@testable import Persona
import PersonaClientInfo
import PersonaWire

private final class PipelineCaptureProtocol: URLProtocol, @unchecked Sendable {
    struct RecordedRequest: Sendable {
        var method: String
        var url: URL
        var headers: [String: String]
    }

    struct StubResponse: Sendable {
        var status: Int = 200
        var headers: [String: String] = ["Content-Type": "application/json"]
        var body: Data = Data(#"{"ok":true}"#.utf8)
    }

    private static let lock = NSLock()
    nonisolated(unsafe) private static var recorded: [String: RecordedRequest] = [:]
    nonisolated(unsafe) private static var stubs: [String: StubResponse] = [:]

    static func reset() {
        lock.withLock {
            recorded.removeAll()
            stubs.removeAll()
        }
    }

    static func stub(_ path: String, status: Int = 200, headers: [String: String] = ["Content-Type": "application/json"], body: Data = Data(#"{"ok":true}"#.utf8)) {
        lock.withLock { stubs[path] = StubResponse(status: status, headers: headers, body: body) }
    }

    static func last(_ path: String) -> RecordedRequest? {
        lock.withLock { recorded[path] }
    }

    override class func canInit(with request: URLRequest) -> Bool {
        request.url?.host == "pipeline.invalid"
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let url = request.url!
        let path = url.path
        Self.lock.withLock {
            Self.recorded[path] = RecordedRequest(
                method: request.httpMethod ?? "GET",
                url: url,
                headers: request.allHTTPHeaderFields ?? [:]
            )
        }
        let stub = Self.lock.withLock { Self.stubs[path] } ?? StubResponse()
        let response = HTTPURLResponse(url: url, statusCode: stub.status, httpVersion: "HTTP/1.1", headerFields: stub.headers)!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: stub.body)
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}
}

@MainActor
@Suite(.serialized)
struct APITransportPipelineTests {
    private let hubURL = URL(string: "https://pipeline.invalid")!

    private func makeClient() -> APIClient {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [PipelineCaptureProtocol.self]
        return APIClient(config: ServerConfig(url: hubURL, token: "fixture-token"), session: URLSession(configuration: config))
    }

    // MARK: - Drift 1: larkScoped applied consistently across conditionalGet, streamed, and streamGetToFile

    @Test func conditionalGetStreamedAndStreamGetToFileApplyLarkAccountScope() async throws {
        PipelineCaptureProtocol.reset()
        let client = makeClient().lark(42)

        // 1. conditionalGet
        let condPath = "/api/v1/lark/chats"
        PipelineCaptureProtocol.stub(condPath, headers: ["ETag": "\"v1\"", "X-Custom": "yes"], body: Data(#"{"items":[]}"#.utf8))
        let cond = try await client.conditionalGet(condPath, query: ["limit": "10"], etag: nil, headers: ["X-Custom"])
        #expect(cond.etag == "\"v1\"")
        #expect(cond.headers["X-Custom"] == "yes")
        let condURL = try #require(PipelineCaptureProtocol.last(condPath)?.url)
        let condItems = URLComponents(url: condURL, resolvingAgainstBaseURL: false)?.queryItems ?? []
        #expect(condItems.first { $0.name == "ol_account" }?.value == "42")
        #expect(condItems.first { $0.name == "limit" }?.value == "10")

        // Explicit ol_account is preserved, never overwritten.
        _ = try await client.conditionalGet(condPath, query: ["ol_account": "7"], etag: nil, headers: [])
        let explicitItems = URLComponents(url: try #require(PipelineCaptureProtocol.last(condPath)?.url), resolvingAgainstBaseURL: false)?.queryItems ?? []
        #expect(explicitItems.first { $0.name == "ol_account" }?.value == "7")

        // 2. streamed
        let streamPath = "/api/v1/lark/audio/stream"
        PipelineCaptureProtocol.stub(streamPath, body: Data("audio-chunk".utf8))
        let (streamHTTP, bytes) = try await client.streamed("POST", streamPath, body: ["text": "hi"])
        #expect(streamHTTP.statusCode == 200)
        var collected = Data()
        for try await byte in bytes { collected.append(byte) }
        #expect(collected == Data("audio-chunk".utf8))
        let streamURL = try #require(PipelineCaptureProtocol.last(streamPath)?.url)
        let streamItems = URLComponents(url: streamURL, resolvingAgainstBaseURL: false)?.queryItems ?? []
        #expect(streamItems.first { $0.name == "ol_account" }?.value == "42")

        // 3. streamGetToFile
        let filePath = "/api/v1/lark/media/export"
        PipelineCaptureProtocol.stub(filePath, headers: ["X-Export": "ok"], body: Data("line1\nline2\n".utf8))
        let destination = FileManager.default.temporaryDirectory.appending(path: "lark-stream-\(UUID().uuidString).ndjson")
        defer { try? FileManager.default.removeItem(at: destination) }
        let fileResult = try await client.streamGetToFile(filePath, query: ["cursor": "c1"], to: destination, headers: ["X-Export"], countNDJSONLines: true)
        #expect(fileResult.headers["X-Export"] == "ok")
        #expect(fileResult.lineCount == 2)
        let fileURL = try #require(PipelineCaptureProtocol.last(filePath)?.url)
        let fileItems = URLComponents(url: fileURL, resolvingAgainstBaseURL: false)?.queryItems ?? []
        #expect(fileItems.first { $0.name == "ol_account" }?.value == "42")
        #expect(fileItems.first { $0.name == "cursor" }?.value == "c1")
    }

    // MARK: - Drift 2: + -> %2B query encoding consistency between url(...) and uploadBytes

    @Test func urlAndUploadBytesEncodePlusSignsConsistentlyAcrossAllQueryKeys() async throws {
        PipelineCaptureProtocol.reset()
        let client = makeClient()

        let built = client.url(
            "/api/v1/files",
            query: ["machine_id": "box+1", "name": "a+b.txt", "title": "C++ & notes"],
            repeated: [URLQueryItem(name: "tag", value: "c+1")]
        )
        let builtQuery = try #require(URLComponents(url: built, resolvingAgainstBaseURL: false)?.percentEncodedQuery)
        #expect(!builtQuery.contains("+"))
        #expect(builtQuery.contains("machine_id=box%2B1"))
        #expect(builtQuery.contains("name=a%2Bb.txt"))
        #expect(builtQuery.contains("title=C%2B%2B%20%26%20notes"))
        #expect(builtQuery.contains("tag=c%2B1"))

        let tempFile = FileManager.default.temporaryDirectory.appending(path: "upload-plus-\(UUID().uuidString).txt")
        try Data("hello".utf8).write(to: tempFile)
        defer { try? FileManager.default.removeItem(at: tempFile) }

        let uploadPath = "/api/v1/attachments/upload"
        PipelineCaptureProtocol.stub(uploadPath, body: Data(#"{"ok":true}"#.utf8))
        _ = try await client.uploadBytes(file: tempFile, path: uploadPath, query: ["title": "C++ & notes", "name": "a+b.txt"])
        let sentURL = try #require(PipelineCaptureProtocol.last(uploadPath)?.url)
        let sentQuery = try #require(URLComponents(url: sentURL, resolvingAgainstBaseURL: false)?.percentEncodedQuery)
        let expectedQuery = try #require(
            URLComponents(url: client.url(uploadPath, query: ["title": "C++ & notes", "name": "a+b.txt"]), resolvingAgainstBaseURL: false)?.percentEncodedQuery
        )
        #expect(sentQuery == expectedQuery)
        #expect(sentQuery == "name=a%2Bb.txt&title=C%2B%2B%20%26%20notes")
    }

    // MARK: - Drift 3: upload passes path to checked(...) so requestPath and kb_disabled classification work

    @Test func uploadAndUploadBytesPreserveRequestPathAndKBDisabledClassification() async throws {
        PipelineCaptureProtocol.reset()
        let client = makeClient()

        let tempFile = FileManager.default.temporaryDirectory.appending(path: "upload-err-\(UUID().uuidString).bin")
        try Data("payload".utf8).write(to: tempFile)
        defer { try? FileManager.default.removeItem(at: tempFile) }

        let machinePath = "/api/v1/machines/m-1/files"
        PipelineCaptureProtocol.stub(
            machinePath,
            status: 503,
            body: Data(#"{"code":"internal","detail":"the knowledge base is off","error":"Request failed"}"#.utf8)
        )
        do {
            _ = try await client.upload(file: tempFile, name: "report+1.pdf", machine: "m-1", progress: { _ in })
            Issue.record("expected upload to throw APIError")
        } catch let error as APIError {
            #expect(error.status == 503)
            #expect(error.requestPath == machinePath)
            #expect(error.code == "internal")
        }
        let sentUpload = try #require(PipelineCaptureProtocol.last(machinePath))
        #expect(sentUpload.headers["Authorization"] == "Bearer fixture-token")
        #expect(sentUpload.headers["X-Client-Request-Id"]?.isEmpty == false)
        #expect(sentUpload.headers["Accept-Language"] != nil)
        #expect(URLComponents(url: sentUpload.url, resolvingAgainstBaseURL: false)?.percentEncodedQuery == "name=report%2B1.pdf")

        // Knowledge-base upload path classifies the legacy 503 detail as `kb_disabled`.
        let kbPath = "/api/v1/kb/files"
        PipelineCaptureProtocol.stub(
            kbPath,
            status: 503,
            body: Data(#"{"code":"internal","detail":"the knowledge base is off","error":"Request failed"}"#.utf8)
        )
        do {
            _ = try await client.uploadBytes(file: tempFile, path: kbPath, query: [:])
            Issue.record("expected kb uploadBytes to throw kb_disabled")
        } catch let error as APIError {
            #expect(error.requestPath == kbPath)
            #expect(error.code == "kb_disabled")
        }
    }

    // MARK: - Unified Pipeline: envelope & generic HTTP verbs

    @Test func envelopeOmitsTraceparentAndAcceptLanguageWhileGenericVerbsDecode() async throws {
        PipelineCaptureProtocol.reset()
        let client = makeClient()

        let envPath = "/api/v1/telemetry/envelope"
        PipelineCaptureProtocol.stub(envPath, status: 429, headers: ["Retry-After": "12", "X-Sentry-Rate-Limits": "60:error:key"])
        let envResult = try await client.postEnvelope(envPath, body: Data("envelope".utf8), gzipped: true)
        #expect(envResult.status == 429)
        #expect(envResult.headers["Retry-After"] == "12")
        #expect(envResult.headers["X-Sentry-Rate-Limits"] == "60:error:key")
        let envReq = try #require(PipelineCaptureProtocol.last(envPath))
        #expect(envReq.headers["Accept-Language"] == nil)
        #expect(envReq.headers[RequestClientMetadata.traceparentHeader] == nil)
        #expect(envReq.headers["Content-Encoding"] == "gzip")
        #expect(envReq.headers["Content-Type"] == "application/x-sentry-envelope")

        struct Echo: Decodable, Equatable { var ok: Bool }
        for (verb, path) in [("PUT", "/api/v1/verb/put"), ("PATCH", "/api/v1/verb/patch"), ("DELETE", "/api/v1/verb/delete")] {
            PipelineCaptureProtocol.stub(path, body: Data(#"{"ok":true}"#.utf8))
            let result: Echo = switch verb {
            case "PUT": try await client.put(path, body: ["k": "v"])
            case "PATCH": try await client.patch(path, body: ["k": "v"])
            default: try await client.delete(path)
            }
            #expect(result == Echo(ok: true))
            #expect(PipelineCaptureProtocol.last(path)?.method == verb)
        }
    }

    @Test func genericVerbHelpersForwardQueryOpIDTimeoutAndOmitEmptyBody() async throws {
        struct Echo: Decodable, Equatable, Sendable { var ok: Bool }
        final class RecordedBox: @unchecked Sendable {
            let lock = NSLock()
            var requests: [LocalRequest] = []
            func append(_ r: LocalRequest) { lock.withLock { requests.append(r) } }
            var snapshot: [LocalRequest] { lock.withLock { requests } }
        }
        let box = RecordedBox()
        let client = APIClient(config: ServerConfig(url: hubURL, token: "fixture-token"), transport: { req in
            box.append(req)
            return Data(#"{"ok":true}"#.utf8)
        })
        let opID = UUID()

        let g: Echo = try await client.get(
            "/api/v1/g",
            query: ["a": "1"],
            repeated: [URLQueryItem(name: "tag", value: "x")],
            timeout: 45,
            extraHeaders: ["X-Test": "yes"]
        )
        #expect(g == Echo(ok: true))

        let pNoBody: Echo = try await client.post("/api/v1/p-empty", query: ["k": "v"], timeout: 50, opID: opID, omitEmptyBody: true)
        #expect(pNoBody == Echo(ok: true))

        let u: Echo = try await client.put("/api/v1/u", query: ["q": "2"], body: ["x": 1], timeout: 55, opID: opID)
        #expect(u == Echo(ok: true))

        let pa: Echo = try await client.patch("/api/v1/pa", query: ["q": "3"], body: ["y": 2], timeout: 60, opID: opID)
        #expect(pa == Echo(ok: true))

        let d: Echo = try await client.delete(
            "/api/v1/d",
            query: ["q": "4"],
            repeated: [URLQueryItem(name: "site", value: "a")],
            timeout: 65,
            opID: opID
        )
        #expect(d == Echo(ok: true))

        let off: Echo = try await client.getDecodedOffMain("/api/v1/off", query: ["q": "5"], timeout: 70, extraHeaders: ["X-Off": "1"])
        #expect(off == Echo(ok: true))

        let reqs = box.snapshot
        #expect(reqs.count == 6)
        #expect(reqs[0].method == "GET" && reqs[0].query == ["a": "1"] && reqs[0].repeated == [URLQueryItem(name: "tag", value: "x")] && reqs[0].timeout == 45 && reqs[0].headers["X-Test"] == "yes")
        #expect(reqs[1].method == "POST" && reqs[1].query == ["k": "v"] && reqs[1].body == nil && reqs[1].timeout == 50 && reqs[1].headers[OpRetry.header] == opID.uuidString.lowercased())
        #expect(reqs[2].method == "PUT" && reqs[2].query == ["q": "2"] && reqs[2].timeout == 55 && reqs[2].headers[OpRetry.header] == opID.uuidString.lowercased())
        #expect(reqs[3].method == "PATCH" && reqs[3].query == ["q": "3"] && reqs[3].timeout == 60 && reqs[3].headers[OpRetry.header] == opID.uuidString.lowercased())
        #expect(reqs[4].method == "DELETE" && reqs[4].query == ["q": "4"] && reqs[4].repeated == [URLQueryItem(name: "site", value: "a")] && reqs[4].timeout == 65 && reqs[4].headers[OpRetry.header] == opID.uuidString.lowercased())
        #expect(reqs[5].method == "GET" && reqs[5].query == ["q": "5"] && reqs[5].timeout == 70 && reqs[5].headers["X-Off"] == "1")
    }

    private nonisolated static func currentThreadIsMain() -> Bool { Thread.isMainThread }

    @Test func uploadBytesAndUploadReadAndSendOffMainThread() async throws {
        let tempFile = FileManager.default.temporaryDirectory.appending(path: "upload-offmain-\(UUID().uuidString).bin")
        let payload = Data("off-main-upload-bytes".utf8)
        try payload.write(to: tempFile)
        defer { try? FileManager.default.removeItem(at: tempFile) }

        final class ThreadFlag: @unchecked Sendable {
            let lock = NSLock()
            var wasMain: [Bool] = []
            var bodies: [Data?] = []
            func record(isMain: Bool, body: Data?) {
                lock.withLock {
                    wasMain.append(isMain)
                    bodies.append(body)
                }
            }
        }
        let flag = ThreadFlag()
        let client = APIClient(config: ServerConfig(url: hubURL, token: "fixture-token"), transport: { req in
            flag.record(isMain: Self.currentThreadIsMain(), body: req.body)
            if req.path.hasSuffix("/files") {
                return Data(#"{"path":"/tmp/x.bin","name":"x.bin","size":21}"#.utf8)
            }
            return Data(#"{"ok":true}"#.utf8)
        })

        // Called from @MainActor test suite; @concurrent hops off the main thread before reading disk.
        #expect(Self.currentThreadIsMain())
        _ = try await client.uploadBytes(file: tempFile, path: "/api/v1/attachments", query: [:])
        let uploaded = try await client.upload(file: tempFile, name: "x.bin", machine: "m-1", progress: { _ in })
        #expect(uploaded.path == "/tmp/x.bin")
        #expect(uploaded.size == 21)
        #expect(flag.wasMain == [false, false])
        #expect(flag.bodies == [payload, payload])
    }
}
