import CryptoKit
import Foundation
import PersonaWire

/// The list adds two renderer hints to the ordinary generated UIPlace. They are
/// routing information only. The owner endpoint supplies the actual permissions.
nonisolated struct ExtensionSlotCatalog: Decodable, Sendable {
    struct Page: Decodable, Sendable {
        let place: ExtensionUIPlace
        let bundle: ExtensionWebBundle?
        let fallback: String?

        enum CodingKeys: String, CodingKey { case bundle = "web_bundle", fallback = "fallback_ui" }

        init(from decoder: Decoder) throws {
            place = try ExtensionUIPlace(from: decoder)
            let keys = try decoder.container(keyedBy: CodingKeys.self)
            bundle = try keys.decodeIfPresent(ExtensionWebBundle.self, forKey: .bundle)
            fallback = try keys.decodeIfPresent(String.self, forKey: .fallback)
        }
    }
    let ui: [Page]

    static var supported: Bool {
        #if os(iOS) && !targetEnvironment(macCatalyst)
        AssistantHTMLSafety.executionVerified && !ProcessInfo.processInfo.isiOSAppOnMac
        #else
        false
        #endif
    }
}

nonisolated struct WebBundleRoute: Hashable, Sendable {
    let owner: String
    let page: String
    let fallback: String?
}

nonisolated enum WebBundleError: Error {
    case invalid, denied, tooLarge
}

/// The hub issues the one-use OwnerProof to the selected manager. A client
/// supplies only the exact revision and digest the user saw.
nonisolated struct WebBundleIntent: Encodable, Sendable {
    let digest: String
    let pageRevision: String
    enum CodingKeys: String, CodingKey { case digest, pageRevision = "page_revision" }
}

nonisolated struct WebBundleInstance: Encodable, Sendable {
    let intent: WebBundleIntent
    let activationID: String
    let grantID: String
    let backendArtifactDigest: String?

    enum CodingKeys: String, CodingKey {
        case activationID = "activation_id", grantID = "grant_id", backendArtifactDigest = "backend_artifact_digest"
    }
    func encode(to encoder: Encoder) throws {
        try intent.encode(to: encoder)
        var keys = encoder.container(keyedBy: CodingKeys.self)
        try keys.encode(activationID, forKey: .activationID)
        try keys.encode(grantID, forKey: .grantID)
        try keys.encodeIfPresent(backendArtifactDigest, forKey: .backendArtifactDigest)
    }
}

nonisolated struct WebBundleStatus: Decodable, Sendable {
    enum State: String, Decodable { case pending = "reviewed_pending_owner", enabled }
    enum Provenance: String, Decodable {
        case official = "official_signed", thirdParty = "third_party_signed", unsigned
    }
    struct Identity: Decodable, Sendable { let extensionId, pageId, manager: String }
    struct Grant: Decodable, Sendable { let id, digest, pageRevision, grantedAt: String }
    struct Actions: Decodable, Sendable {
        let allowed, confirm, destructive: [String]

        init(from decoder: Decoder) throws {
            let value = try decoder.singleValueContainer()
            if let names = try? value.decode([String].self) {
                allowed = names
                confirm = []
                destructive = []
            } else {
                let metadata = try value.decode([String: [String]].self)
                allowed = metadata["allowed_actions"] ?? []
                confirm = metadata["confirm_actions"] ?? []
                destructive = metadata["destructive_actions"] ?? []
            }
        }
    }

    let identity: Identity
    let publisher: String
    let provenance: Provenance
    let tier: ExtensionWebBundleTier
    let entry, digest, pageRevision, activationId: String
    let backendArtifactDigest: String?
    let state: State
    let revoked: Bool?
    let grant: Grant?
    let allowedQueries: [String]?
    let actionContract: Actions?
    let files: [ExtensionWebBundleFile]

    var intent: WebBundleIntent { .init(digest: digest, pageRevision: pageRevision) }

    var instance: WebBundleInstance? {
        guard state == .enabled, revoked != true, let grant, !grant.id.isEmpty, !grant.grantedAt.isEmpty,
              grant.digest == digest, grant.pageRevision == pageRevision,
              tier == .static || backendArtifactDigest?.isEmpty == false else { return nil }
        return WebBundleInstance(intent: intent, activationID: activationId, grantID: grant.id,
                                 backendArtifactDigest: backendArtifactDigest)
    }

    func action(_ name: String) throws -> ExtensionWebBundleActionMetadata {
        guard tier == .privileged, let actions = actionContract, actions.allowed.contains(name) else {
            throw WebBundleError.denied
        }
        return .init(confirm: actions.confirm.contains(name), destructive: actions.destructive.contains(name))
    }
}

nonisolated struct WebBundleCall: Encodable, Sendable {
    let instance: WebBundleInstance
    let params: ExtensionWebBundleValue?
    /// A query has neither gesture nor confirmation fields.
    let confirmed: Bool?
    var payload: [String: String]?

    enum CodingKeys: String, CodingKey { case params, confirmed, payload, userGesture = "user_gesture" }
    func encode(to encoder: Encoder) throws {
        try instance.encode(to: encoder)
        var keys = encoder.container(keyedBy: CodingKeys.self)
        try keys.encodeIfPresent(params, forKey: .params)
        if let confirmed {
            try keys.encode(true, forKey: .userGesture)
            try keys.encode(confirmed, forKey: .confirmed)
            try keys.encodeIfPresent(payload, forKey: .payload)
        }
    }
}

nonisolated struct WebBundleClient: Sendable {
    let api: APIClient
    let route: WebBundleRoute

    enum Decision: String, Sendable { case authorize, revoke }

    private var ownerPath: String { api.extensionPath("/\(route.owner)/-/web-bundles/\(route.page)") }
    private var runtimePath: String { api.extensionPath("/\(route.owner)/web-bundles/\(route.page)") }

    private func request(_ path: String, query: [String: String] = [:], body: (any Encodable & Sendable)? = nil,
                         limit: Int) async throws -> Data {
        try Task.checkCancellation()
        var transport = api
        transport.session = APIClient.uncachedSession
        let bytes = try await transport.request(body == nil ? "GET" : "POST", path, query: query, body: body,
                                                extraHeaders: ["Cache-Control": "no-store"], followRedirects: false)
        try Task.checkCancellation()
        guard bytes.count <= limit else { throw WebBundleError.tooLarge }
        return bytes
    }

    @concurrent func status(deciding decision: Decision? = nil, on previous: WebBundleStatus? = nil) async throws -> WebBundleStatus {
        let path = ownerPath + (decision.map { "/" + $0.rawValue } ?? "")
        let bytes = try await request(path, body: previous?.intent, limit: WebBundleLimits.payloadBytesMost)
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let status = try decoder.decode(WebBundleStatus.self, from: bytes)
        guard status.identity.extensionId == route.owner, status.identity.pageId == route.page,
              api.managerID == nil || api.managerID == status.identity.manager,
              ExtensionWebBundleTier.all.contains(status.tier), !status.digest.isEmpty,
              !status.pageRevision.isEmpty, !status.activationId.isEmpty, !status.entry.isEmpty,
              status.state != .enabled || status.instance != nil else { throw WebBundleError.invalid }
        return status
    }

    @concurrent func files(for status: WebBundleStatus) async throws -> WebBundleFiles {
        guard status.instance != nil else { throw WebBundleError.denied }
        let data = try await request(runtimePath + "/payload", query: ["digest": status.digest],
                                     limit: WebBundleLimits.payloadBytesMost)
        return try WebBundleFiles(data: data, status: status)
    }

    @concurrent func send(_ call: WebBundleCall, name: String) async throws -> String {
        let action = call.confirmed != nil
        let path = runtimePath + (action ? "/actions/" : "/queries/") + name
        let limit = action ? WebBundleLimits.actionBytesMost : WebBundleLimits.queryRequestBytesMost
        guard try JSON.encoder.encode(call).count <= limit else { throw WebBundleError.tooLarge }
        let data = try await request(path, body: call,
                                     limit: action ? WebBundleLimits.actionBytesMost : WebBundleLimits.queryResponseBytesMost)
        if !action {
            let result = try JSON.decoder.decode(ExtensionUIQueryResult.self, from: data)
            return String(decoding: try JSON.encoder.encode(result.data), as: UTF8.self)
        }
        struct Reply: Codable { let toast, state: String?; let data: ExtensionWebBundleValue? }
        let result = try JSON.decoder.decode(Reply.self, from: data)
        return String(decoding: try JSON.encoder.encode(result), as: UTF8.self)
    }
}

/// The manager sends one bounded snapshot. Resolve paths only against this
/// immutable in-memory map, never against the app's files or a remote base URL.
nonisolated struct WebBundleFiles: Sendable {
    struct Asset: Sendable { let data: Data; let mime: String }
    struct Payload: Decodable {
        struct Resources: Decodable { let styles, scripts: [String: String]? }
        let digest, revision, entry, html: String
        let resources: Resources?
        let assets: [String: String]
    }

    let entry: String
    let files: [String: Asset]

    init(data: Data, status: WebBundleStatus) throws {
        let page = try JSON.decoder.decode(Payload.self, from: data)
        guard page.digest == status.digest, page.revision == status.pageRevision, page.entry == status.entry,
              status.files.count <= WebBundleLimits.filesMost else { throw WebBundleError.invalid }
        var result: [String: Asset] = [:]
        var total = 0
        for file in status.files {
            let path = file.path
            guard !path.split(separator: "/", omittingEmptySubsequences: false).contains(where: { $0.isEmpty || $0 == "." || $0 == ".." }),
                  result[path] == nil else { throw WebBundleError.invalid }
            let asset: Asset
            if path == page.entry {
                asset = Asset(data: Data(page.html.utf8), mime: "text/html")
            } else if let script = page.resources?.scripts?[path] {
                asset = Asset(data: Data(script.utf8), mime: "text/javascript")
            } else if let style = page.resources?.styles?[path] {
                asset = Asset(data: Data(style.utf8), mime: "text/css")
            } else if let encoded = page.assets[path], encoded.hasPrefix("data:"),
                      let split = encoded.range(of: ";base64,"),
                      let bytes = Data(base64Encoded: String(encoded[split.upperBound...])) {
                let mime = String(encoded[encoded.index(encoded.startIndex, offsetBy: 5)..<split.lowerBound])
                guard ["image/png", "image/jpeg", "image/gif", "image/webp", "image/avif", "image/svg+xml",
                       "font/woff", "font/woff2", "application/json"].contains(mime) else { throw WebBundleError.invalid }
                asset = Asset(data: bytes, mime: mime)
            } else {
                // The payload deliberately omits non-entry HTML documents.
                guard ["htm", "html"].contains((path as NSString).pathExtension.lowercased()) else {
                    throw WebBundleError.invalid
                }
                continue
            }
            total += asset.data.count
            guard total <= WebBundleLimits.pageBytesMost, asset.data.count == file.bytes,
                  SHA256.hash(data: asset.data).map({ String(format: "%02x", $0) }).joined() == file.sha256 else {
                throw WebBundleError.invalid
            }
            result[path] = asset
        }
        guard result[page.entry] != nil else { throw WebBundleError.invalid }
        entry = page.entry
        files = result
    }
}
