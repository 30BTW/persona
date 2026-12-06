import CryptoKit
import Foundation
import PersonaWire

/// Authority and manager resolution for Agent conversation sharing.
nonisolated enum AgentSharingScope {
    /// Resolves the explicit `X-Persona-Manager` value for a session.
    /// Fails closed (`nil`) when session and machine disagree or when no manager is stamped and the roster is unconfirmed.
    static func resolveManager(sessionManager: String?, machineManager: String?, rosterDefaultID: String?, rosterConfirmed: Bool) -> String? {
        let session = trimmed(sessionManager)
        let machine = trimmed(machineManager)
        if let session, let machine, session != machine { return nil }
        if let explicit = session ?? machine { return explicit }
        guard rosterConfirmed else { return nil }
        return trimmed(rosterDefaultID)
    }

    private static func trimmed(_ value: String?) -> String? {
        guard let value = value?.trimmingCharacters(in: .whitespacesAndNewlines), !value.isEmpty else { return nil }
        return value
    }

    static func tokenHash(_ token: String) -> String {
        SHA256.hash(data: Data(token.utf8)).map { String(format: "%02x", $0) }.joined()
    }
}

/// Immutable authority fingerprint captured when the sharing sheet opens. Never holds raw credentials.
nonisolated struct AgentSharingScopeSnapshot: Equatable, Sendable {
    var hubURL: URL
    var tokenDigest: String
    var group: String
    var manager: String
    var machineID: String
    var machineUID: String?
    var machineHubID: String?
    var sessionID: String
    var sourceInstanceID: String?

    static func matches(
        snapshot: Self,
        hubURL: URL,
        tokenDigest: String,
        sessionManager: String?,
        machineManager: String?,
        machineUID: String?,
        machineHubID: String?,
        sourceInstanceID: String?,
        rosterDefaultID: String?,
        rosterConfirmed: Bool
    ) -> Bool {
        guard hubURL == snapshot.hubURL, tokenDigest == snapshot.tokenDigest else {
            return false
        }
        if let oldUID = snapshot.machineUID, machineUID != oldUID { return false }
        if let oldHubID = snapshot.machineHubID, machineHubID != oldHubID { return false }
        if let oldSource = snapshot.sourceInstanceID, sourceInstanceID != oldSource { return false }
        guard let resolved = AgentSharingScope.resolveManager(
            sessionManager: sessionManager,
            machineManager: machineManager,
            rosterDefaultID: rosterDefaultID,
            rosterConfirmed: rosterConfirmed
        ), resolved == snapshot.manager else {
            return false
        }
        return true
    }

    @MainActor
    static func capture(session: Session, model: AppModel) -> (api: APIClient, manager: String, snapshot: Self)? {
        guard let api = model.api(session.group), !api.config.isDemo else { return nil }
        let machine = model.machinesNow.first { $0.group == session.group && $0.id == session.machineID }
        let roster = model.managerRosters[session.group]
        let rosterConfirmed = roster != nil && !model.rostersKept.contains(session.group)
        guard let manager = AgentSharingScope.resolveManager(
            sessionManager: session.manager,
            machineManager: machine?.manager,
            rosterDefaultID: roster?.defaultID,
            rosterConfirmed: rosterConfirmed
        ) else {
            return nil
        }
        let snapshot = Self(
            hubURL: api.config.url,
            tokenDigest: AgentSharingScope.tokenHash(api.config.token),
            group: session.group,
            manager: manager,
            machineID: session.machineID,
            machineUID: machine?.machineUID,
            machineHubID: machine?.hubID,
            sessionID: session.sessionID,
            sourceInstanceID: session.sourceInstanceID
        )
        return (api, manager, snapshot)
    }

    @MainActor
    static func isCurrent(_ snapshot: Self, sessionKey: SessionKey, model: AppModel) -> Bool {
        guard let api = model.api(snapshot.group), !api.config.isDemo else { return false }
        let machine = model.machinesNow.first { $0.group == snapshot.group && $0.id == snapshot.machineID }
        let liveSession = model.sessionsNow.first { $0.key == sessionKey && (snapshot.manager.isEmpty || $0.manager == nil || $0.manager == snapshot.manager) }
        let roster = model.managerRosters[snapshot.group]
        let rosterConfirmed = roster != nil && !model.rostersKept.contains(snapshot.group)
        return matches(
            snapshot: snapshot,
            hubURL: api.config.url,
            tokenDigest: AgentSharingScope.tokenHash(api.config.token),
            sessionManager: liveSession?.manager,
            machineManager: machine?.manager,
            machineUID: machine?.machineUID,
            machineHubID: machine?.hubID,
            sourceInstanceID: liveSession?.sourceInstanceID,
            rosterDefaultID: roster?.defaultID,
            rosterConfirmed: rosterConfirmed
        )
    }
}

/// Thread-safe authority fence flipped to false on `@MainActor` when hub, credential, roster, or session ownership changes.
nonisolated final class AgentSharingAuthorityGate: @unchecked Sendable {
    private let lock = NSLock()
    private var valid = true

    var isValid: Bool {
        lock.withLock { valid }
    }

    func invalidate() {
        lock.withLock { valid = false }
    }
}

/// Transport contract for device-side Agent sharing routes (`devicewire.ShareRoutes`).
nonisolated protocol AgentSharingTransport: Sendable {
    var hubOrigin: URL? { get }
    func isScopeValid() -> Bool
    func catalog(snapshotID: String?, cursor: String?) async throws -> AgentShareCatalog
    func claimPreview(verificationID: String?, cursor: String?) async throws -> AgentShareOwnershipClaimPreview
    func claimConfirm(verificationID: String, verificationVersion: String) async throws -> AgentShareOwnershipClaimResult
    func previewCreate(_ policy: AgentShareCreatePolicy) async throws -> AgentSharePreview
    func previewUpdate(_ policy: AgentShareUpdatePolicy, shareID: String) async throws -> AgentSharePreview
    func previewPage(previewID: String, cursor: String) async throws -> AgentSharePreview
    func create(_ policy: AgentShareCreatePolicy, acknowledgement: AgentShareAcknowledgement, clientRequestID: String) async throws -> AgentShareCreateResponse
    func list() async throws -> AgentShareListResponse
    func get(shareID: String) async throws -> AgentShareDetailResponse
    func messages(shareID: String, cursor: String?) async throws -> AgentShareMessagePage
    func update(shareID: String, policy: AgentShareUpdatePolicy, acknowledgement: AgentShareAcknowledgement?) async throws -> AgentShareUpdateResponse
    func revoke(shareID: String, expectedRevision: Int64) async throws -> AgentShareRevokeResponse
}

/// Strict no-redirect delegate using the completion-handler signature (required for Swift 6.4+ compatibility).
private nonisolated final class AgentSharingNoRedirectDelegate: NSObject, URLSessionTaskDelegate, Sendable {
    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest, completionHandler: @escaping @Sendable (URLRequest?) -> Void) {
        completionHandler(nil)
    }
}

/// Bounded, ephemeral, authority-fenced HTTP client for `devicewire.ShareRoutes`.
/// Never follows redirects, never stores cookies or disk cache, and strips raw upstream error text.
nonisolated struct HTTPAgentSharingClient: AgentSharingTransport, Sendable {
    static let maxRequestBytes = 64 * 1024
    static let maxResponseBytes = 512 * 1024
    static let requestTimeout: TimeInterval = 45

    private static let noRedirectDelegate = AgentSharingNoRedirectDelegate()
    private static let ephemeralSession: URLSession = {
        let config = URLSessionConfiguration.ephemeral
        config.urlCache = nil
        config.httpCookieStorage = nil
        config.httpShouldSetCookies = false
        config.requestCachePolicy = .reloadIgnoringLocalCacheData
        config.timeoutIntervalForRequest = requestTimeout
        config.timeoutIntervalForResource = requestTimeout
        return URLSession(configuration: config, delegate: noRedirectDelegate, delegateQueue: nil)
    }()

    private static let codeRegex = try! NSRegularExpression(pattern: #"^[a-z][a-z0-9_]{0,63}$"#)
    private static let pathSegmentAllowed = CharacterSet.alphanumerics.union(CharacterSet(charactersIn: "-._~"))

    let api: APIClient
    let manager: String
    let machineID: String
    let sessionID: String
    var isAssistant: Bool = false
    let scopeValid: @Sendable () -> Bool

    var hubOrigin: URL? { api.config.url }

    func isScopeValid() -> Bool {
        !manager.isEmpty && scopeValid()
    }

    private func encodeSegment(_ raw: String) -> String {
        raw.addingPercentEncoding(withAllowedCharacters: Self.pathSegmentAllowed) ?? raw
    }

    private var sessionPath: String {
        "/api/v1/sessions/\(encodeSegment(machineID))/\(encodeSegment(sessionID))"
    }

    private func ensureScope() throws {
        guard isScopeValid() else { throw AgentShareError(code: "scope_changed") }
    }

    private func perform<T: Decodable>(_ method: String, path: String, query: [String: String] = [:], body: Data? = nil, as type: T.Type) async throws -> T {
        try ensureScope()
        if let body, body.count > Self.maxRequestBytes {
            throw AgentShareError(code: "request_limit")
        }

        let headers: [String: String] = [
            APIClient.managerHeader: manager,
            "Cache-Control": "no-store",
            "Accept": "application/json",
            "Accept-Language": LanguageStore.shared.launched,
        ]

        let rawData: Data
        if let transport = api.transport {
            do {
                let req = LocalRequest(
                    method: method,
                    path: path,
                    query: query.filter { !$0.value.isEmpty },
                    body: body,
                    headers: headers,
                    timeout: Self.requestTimeout
                )
                rawData = try await transport(req)
            } catch let error as APIError {
                try ensureScope()
                throw AgentShareError(code: Self.sanitizedCode(error.code) ?? "request_failed", status: error.status)
            } catch let error as AgentShareError {
                throw error
            } catch is CancellationError {
                throw CancellationError()
            } catch {
                throw AgentShareError(code: isScopeValid() ? "request_failed" : "scope_changed")
            }
        } else {
            let url = api.url(path, query: query)
            var request = URLRequest(url: url, timeoutInterval: Self.requestTimeout)
            request.httpMethod = method
            request.cachePolicy = .reloadIgnoringLocalCacheData
            request.httpShouldHandleCookies = false
            api.config.authorize(&request)
            for (name, value) in headers {
                request.setValue(value, forHTTPHeaderField: name)
            }
            if let body {
                request.httpBody = body
                request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            }
            let data: Data
            let response: URLResponse
            do {
                let session = api.config.session(for: request, otherwise: Self.ephemeralSession)
                (data, response) = try await session.data(for: request, delegate: Self.noRedirectDelegate)
            } catch is CancellationError {
                throw CancellationError()
            } catch {
                throw AgentShareError(code: isScopeValid() ? "request_failed" : "scope_changed")
            }
            try ensureScope()
            guard let http = response as? HTTPURLResponse else {
                throw AgentShareError(code: "invalid_response")
            }
            if (300..<400).contains(http.statusCode) {
                throw AgentShareError(code: "invalid_response", status: http.statusCode)
            }
            let contentType = http.value(forHTTPHeaderField: "Content-Type")?.lowercased() ?? ""
            guard contentType.contains("application/json") else {
                throw AgentShareError(code: "invalid_response", status: http.statusCode)
            }
            guard (200..<300).contains(http.statusCode) else {
                let code = Self.extractErrorCode(from: data) ?? "request_failed"
                throw AgentShareError(code: code, status: http.statusCode)
            }
            rawData = data
        }

        try ensureScope()
        if rawData.count > Self.maxResponseBytes {
            throw AgentShareError(code: "response_limit")
        }
        do {
            let decoded = try JSON.decoder.decode(T.self, from: rawData)
            try ensureScope()
            return decoded
        } catch let error as AgentShareError {
            throw error
        } catch {
            throw AgentShareError(code: "invalid_response")
        }
    }

    private func encodeBody<Body: Encodable>(_ value: Body) throws -> Data {
        let data = try JSON.encoder.encode(value)
        if data.count > Self.maxRequestBytes { throw AgentShareError(code: "request_limit") }
        return data
    }

    private static func extractErrorCode(from data: Data) -> String? {
        guard data.count <= maxRequestBytes,
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let raw = obj["code"] as? String else {
            return nil
        }
        return sanitizedCode(raw)
    }

    private static func sanitizedCode(_ raw: String?) -> String? {
        guard let raw else { return nil }
        let range = NSRange(raw.startIndex..., in: raw)
        return codeRegex.firstMatch(in: raw, range: range) != nil ? raw : nil
    }

    // MARK: - devicewire.ShareRoutes

    func catalog(snapshotID: String?, cursor: String?) async throws -> AgentShareCatalog {
        var query = ["limit": "100"]
        if let snapshotID, !snapshotID.isEmpty { query["snapshot_id"] = snapshotID }
        if let cursor, !cursor.isEmpty { query["cursor"] = cursor }
        return try await perform("GET", path: "\(sessionPath)/share-catalog", query: query, as: AgentShareCatalog.self)
    }

    func claimPreview(verificationID: String?, cursor: String?) async throws -> AgentShareOwnershipClaimPreview {
        guard !isAssistant else { throw AgentShareError(code: "source_unsupported") }
        var query = ["limit": "100"]
        if let verificationID, !verificationID.isEmpty { query["verification_id"] = verificationID }
        if let cursor, !cursor.isEmpty { query["cursor"] = cursor }
        return try await perform("GET", path: "\(sessionPath)/ownership-claim", query: query, as: AgentShareOwnershipClaimPreview.self)
    }

    func claimConfirm(verificationID: String, verificationVersion: String) async throws -> AgentShareOwnershipClaimResult {
        guard !isAssistant else { throw AgentShareError(code: "source_unsupported") }
        struct Payload: Encodable {
            let verificationID: String
            let verificationVersion: String
            let confirmed = true

            enum CodingKeys: String, CodingKey {
                case verificationID = "verification_id"
                case verificationVersion = "verification_version"
                case confirmed
            }
        }
        let body = try encodeBody(Payload(
            verificationID: verificationID,
            verificationVersion: verificationVersion
        ))
        return try await perform("POST", path: "\(sessionPath)/ownership-claim", body: body, as: AgentShareOwnershipClaimResult.self)
    }

    func previewCreate(_ policy: AgentShareCreatePolicy) async throws -> AgentSharePreview {
        struct Payload: Encodable {
            let operation = "create"
            let snapshotID: String
            let snapshotVersion: String
            let selection: AgentShareSelection
            let includeFuture: Bool
            let showTools: Bool
            let expiresInDays: AgentShareLifetime

            enum CodingKeys: String, CodingKey {
                case operation
                case snapshotID = "snapshot_id"
                case snapshotVersion = "snapshot_version"
                case selection
                case includeFuture = "include_future"
                case showTools = "show_tools"
                case expiresInDays = "expires_in_days"
            }
        }
        let body = try encodeBody(Payload(
            snapshotID: policy.snapshotID,
            snapshotVersion: policy.snapshotVersion,
            selection: policy.selection,
            includeFuture: policy.includeFuture,
            showTools: policy.showTools,
            expiresInDays: policy.expiresInDays
        ))
        return try await perform("POST", path: "\(sessionPath)/share-preview", body: body, as: AgentSharePreview.self)
    }

    func previewUpdate(_ policy: AgentShareUpdatePolicy, shareID: String) async throws -> AgentSharePreview {
        struct Payload: Encodable {
            let operation = "update"
            let shareID: String
            let expectedRevision: Int64
            let expectedContentVersion: Int64?
            let snapshotID: String?
            let snapshotVersion: String?
            let selection: AgentShareSelection?
            let includeFuture: Bool?
            let showTools: Bool?
            let expiresAt: String?

            enum CodingKeys: String, CodingKey {
                case operation
                case shareID = "share_id"
                case expectedRevision = "expected_revision"
                case expectedContentVersion = "expected_content_version"
                case snapshotID = "snapshot_id"
                case snapshotVersion = "snapshot_version"
                case selection
                case includeFuture = "include_future"
                case showTools = "show_tools"
                case expiresAt = "expires_at"
            }
        }
        let body = try encodeBody(Payload(
            shareID: shareID,
            expectedRevision: policy.expectedRevision,
            expectedContentVersion: policy.expectedContentVersion,
            snapshotID: policy.snapshotID,
            snapshotVersion: policy.snapshotVersion,
            selection: policy.selection,
            includeFuture: policy.includeFuture,
            showTools: policy.showTools,
            expiresAt: policy.expiresAt
        ))
        return try await perform("POST", path: "\(sessionPath)/share-preview", body: body, as: AgentSharePreview.self)
    }

    func previewPage(previewID: String, cursor: String) async throws -> AgentSharePreview {
        try await perform(
            "GET",
            path: "\(sessionPath)/share-preview/\(encodeSegment(previewID))",
            query: ["cursor": cursor, "limit": "100"],
            as: AgentSharePreview.self
        )
    }

    func create(_ policy: AgentShareCreatePolicy, acknowledgement: AgentShareAcknowledgement, clientRequestID: String) async throws -> AgentShareCreateResponse {
        struct Payload: Encodable {
            let clientRequestID: String
            let machine: String
            let sessionID: String
            let snapshotID: String
            let snapshotVersion: String
            let selection: AgentShareSelection
            let includeFuture: Bool
            let showTools: Bool
            let expiresInDays: AgentShareLifetime
            let acknowledgement: AgentShareAcknowledgement

            enum CodingKeys: String, CodingKey {
                case clientRequestID = "client_request_id"
                case machine
                case sessionID = "session_id"
                case snapshotID = "snapshot_id"
                case snapshotVersion = "snapshot_version"
                case selection
                case includeFuture = "include_future"
                case showTools = "show_tools"
                case expiresInDays = "expires_in_days"
                case acknowledgement
            }
        }
        let body = try encodeBody(Payload(
            clientRequestID: clientRequestID,
            machine: machineID,
            sessionID: sessionID,
            snapshotID: policy.snapshotID,
            snapshotVersion: policy.snapshotVersion,
            selection: policy.selection,
            includeFuture: policy.includeFuture,
            showTools: policy.showTools,
            expiresInDays: policy.expiresInDays,
            acknowledgement: acknowledgement
        ))
        return try await perform("POST", path: "/api/v1/agent-shares", body: body, as: AgentShareCreateResponse.self)
    }

    func list() async throws -> AgentShareListResponse {
        try await perform("GET", path: "/api/v1/agent-shares", query: ["machine": machineID, "session_id": sessionID], as: AgentShareListResponse.self)
    }

    func get(shareID: String) async throws -> AgentShareDetailResponse {
        try await perform("GET", path: "/api/v1/agent-shares/\(encodeSegment(shareID))", as: AgentShareDetailResponse.self)
    }

    func messages(shareID: String, cursor: String?) async throws -> AgentShareMessagePage {
        var query = ["limit": "100"]
        if let cursor, !cursor.isEmpty { query["cursor"] = cursor }
        return try await perform("GET", path: "/api/v1/agent-shares/\(encodeSegment(shareID))/messages", query: query, as: AgentShareMessagePage.self)
    }

    func update(shareID: String, policy: AgentShareUpdatePolicy, acknowledgement: AgentShareAcknowledgement?) async throws -> AgentShareUpdateResponse {
        struct Payload: Encodable {
            let expectedRevision: Int64
            let expectedContentVersion: Int64?
            let snapshotID: String?
            let snapshotVersion: String?
            let selection: AgentShareSelection?
            let removeMessageIDs: [String]?
            let includeFuture: Bool?
            let showTools: Bool?
            let expiresAt: String?
            let acknowledgement: AgentShareAcknowledgement?

            enum CodingKeys: String, CodingKey {
                case expectedRevision = "expected_revision"
                case expectedContentVersion = "expected_content_version"
                case snapshotID = "snapshot_id"
                case snapshotVersion = "snapshot_version"
                case selection
                case removeMessageIDs = "remove_message_ids"
                case includeFuture = "include_future"
                case showTools = "show_tools"
                case expiresAt = "expires_at"
                case acknowledgement
            }
        }
        let body = try encodeBody(Payload(
            expectedRevision: policy.expectedRevision,
            expectedContentVersion: policy.expectedContentVersion,
            snapshotID: policy.snapshotID,
            snapshotVersion: policy.snapshotVersion,
            selection: policy.selection,
            removeMessageIDs: policy.removeMessageIDs,
            includeFuture: policy.includeFuture,
            showTools: policy.showTools,
            expiresAt: policy.expiresAt,
            acknowledgement: acknowledgement
        ))
        return try await perform("PATCH", path: "/api/v1/agent-shares/\(encodeSegment(shareID))", body: body, as: AgentShareUpdateResponse.self)
    }

    func revoke(shareID: String, expectedRevision: Int64) async throws -> AgentShareRevokeResponse {
        struct Payload: Encodable {
            let expectedRevision: Int64
            enum CodingKeys: String, CodingKey { case expectedRevision = "expected_revision" }
        }
        let body = try encodeBody(Payload(expectedRevision: expectedRevision))
        return try await perform("DELETE", path: "/api/v1/agent-shares/\(encodeSegment(shareID))", body: body, as: AgentShareRevokeResponse.self)
    }
}
