import Foundation
import PersonaClientInfo
import PersonaWire
import PersonaExtensionWire

nonisolated struct ExtensionSurfaceProjection: Sendable {
    var key: ExtensionSurfaceKey
    var family: String
    var cache: ExtensionSurfaceCache?
}

nonisolated extension ExtensionSurfaceSnapshot {
    /// A watch deep link is a widget projection, not permission to render a full extension page.
    func projection(_ link: ExtensionSystemLink) -> ExtensionSurfaceProjection? {
        guard let group = groups[link.group],
              let place = group.widgets.sorted(by: { $0.id < $1.id }).first(where: {
                  $0.extension == link.owner && (link.ui == nil || $0.opens == link.ui)
              }), let family = ["large", "medium", "small", "accessory_rectangular", "accessory_circular", "accessory_inline"]
                .first(where: { place.families.contains($0) }) else { return nil }
        let key = ExtensionSurfaceKey(group: link.group, owner: place.extension, contribution: place.id)
        return ExtensionSurfaceProjection(key: key, family: family, cache: cache(key, family: family))
    }
}

nonisolated struct ExtensionSurfaceCapabilitiesUnknown: LocalizedError {
    var errorDescription: String? { String(localized: "Open Persona on iPhone to sync extension capabilities.") }
}

nonisolated struct ExtensionSurfaceHTTPError: Error, Sendable {
    var status: Int
    var code: String? = nil
}

private nonisolated struct ExtensionSurfaceCapabilities: Decodable {
    var features: [String]?
}

private nonisolated struct ExtensionSurfaceHello: Decodable {
    var type: String
    var features: [String]
}

private nonisolated struct ExtensionSurfaceAcknowledgement: Decodable {}

/// System processes use direct TLS (with pinned SPKI trust when paired against a self-signed hub), never app-only tunnels.
/// Redirects are refused so the shared device token cannot be forwarded to an unexpected host.
nonisolated enum ExtensionSurfaceSession {
    static let delegate: HubRedirectPolicyDelegate = .blockAll
    static let session: URLSession = makeSession(delegate: delegate)
    private static let pinnedCache = SPKIPinSessionCache()

    private static func makeSession(delegate: URLSessionDelegate) -> URLSession {
        let config = URLSessionConfiguration.ephemeral
        config.timeoutIntervalForRequest = 15; config.timeoutIntervalForResource = 20
        return URLSession(configuration: config, delegate: delegate, delegateQueue: nil)
    }

    static func session(for credential: ExtensionSurfaceCredential) -> URLSession {
        guard let pinSet = credential.spkiPinSet else { return session }
        return pinnedCache.session(for: credential.url, pinSet: pinSet) {
            makeSession(delegate: HubPinnedRedirectDelegate(policy: .blockAll, origin: $0, pinSet: $1))
        }
    }
}

extension Set where Element == String {
    /// The running hub, not the user's saved preference or local HealthKit authorization.
    nonisolated var loadsHealth: Bool { contains("modules") && contains("module.health") }
    /// Whether the running hub allows phone health tools (`phone_health_*`, `phone_workout*`, `phone_medications`):
    /// follows the hub's Health switch (`phone_health`) even when no standalone Health extension has claimed `module.health`,
    /// while keeping `module.health` accepted for older hubs (#44520, #49498).
    nonisolated var allowsPhoneHealth: Bool { contains("modules") && (contains("phone_health") || contains("module.health")) }
}

nonisolated struct ExtensionSurfaceClient: Sendable {
    typealias Transport = @Sendable (URLRequest) async throws -> (Data, HTTPURLResponse)
    typealias HelloTransport = @Sendable (URLRequest) async throws -> Set<String>
    var credential: ExtensionSurfaceCredential
    var transport: Transport? = nil
    var helloTransport: HelloTransport? = nil
    var managerID: String? = nil
    var clientMetadata: RequestClientMetadata = .current

    func request<T: Decodable>(_ path: String, body: (any Encodable & Sendable)? = nil, method: String? = nil,
                               query: [URLQueryItem] = []) async throws -> T {
        guard credential.url.host != "demo.invalid", !credential.token.isEmpty,
              let url = HubHTTPRequestBuilder.url(baseURL: credential.url, path: path, query: query,
                                                  requireNoCredentials: true, escapePlusInQuery: false) else {
            throw URLError(.badURL)
        }
        let bodyData = try body.map { try JSON.plainEncoder.encode($0) }
        var request = HubHTTPRequestBuilder.build(
            url: url,
            method: method ?? (body == nil ? "GET" : "POST"),
            body: bodyData,
            bearerToken: credential.token,
            managerID: managerID,
            access: credential.access,
            accessHubURL: credential.url,
            acceptLanguage: ExtensionUIContext.appLocale,
            cachePolicy: .useProtocolCachePolicy,
            contentTypeOnEmptyBody: true
        )
        clientMetadata.apply(to: &request)
        if request.value(forHTTPHeaderField: "Accept-Encoding") == nil {
            request.setValue("gzip", forHTTPHeaderField: "Accept-Encoding")
        }
        let data: Data
        let response: URLResponse
        if let transport {
            let result = try await transport(request)
            data = result.0; response = result.1
        } else {
            let result = try await ExtensionSurfaceSession.session(for: credential).data(for: request)
            data = result.0; response = result.1
        }
        // Access, not the hub, turned it away (its own 403 included): not a revoked pairing.
        try CloudflareAccessError.check(response, body: data, access: credential.access)
        guard let response = response as? HTTPURLResponse, HubHTTPRequestBuilder.isSuccessStatus(response.statusCode) else {
            let status = (response as? HTTPURLResponse)?.statusCode ?? 0
            let code = HubHTTPErrorEnvelope.decode(from: data)?.code
            throw ExtensionSurfaceHTTPError(status: status, code: code)
        }
        guard data.count <= 1_048_576 else { throw URLError(.dataLengthExceedsMaximum) }
        return try JSON.plainDecoder.decode(T.self, from: data)
    }

    /// Read capabilities without refreshing or revoking unrelated extension catalogs.
    func features() async throws -> Set<String> {
        let capabilities: ExtensionSurfaceCapabilities = try await request("/api/v1/health")
        if let advertised = capabilities.features { return Set(advertised) }
        if credential.isAnswerOnly {
            guard let forwarded = credential.capabilities else { throw ExtensionSurfaceCapabilitiesUnknown() }
            return Set(forwarded)
        }
        return try await helloFeatures()
    }

    @discardableResult
    func refreshCatalog(group: String, expected: ExtensionSurfaceGroup, store: ExtensionSurfaceStore = .shared) async throws -> Set<String> {
        do {
            let features = try await features()
            async let widgets = widgetCatalog(enabled: features.contains("extension_widgets"))
            async let shortcuts = shortcutCatalog(enabled: features.contains("extension_shortcuts"), includeQuick: true)
            let (w, s) = try await (widgets, shortcuts)
            // Answers that arrive after the app went to the background are dropped, not written (#11360).
            try Task.checkCancellation()
            try store.catalog(group: group, expected: expected, widgets: w.widgets, shortcuts: s.shortcuts)
            return features
        } catch {
            if !Task.isCancelled, let error = error as? ExtensionSurfaceHTTPError, [401, 403].contains(error.status) {
                try? store.revoke(group, generation: expected.generation)
            }
            throw error
        }
    }

    func reportWidgets(group: String, expected: ExtensionSurfaceGroup, configurations: [(ExtensionSurfaceKey, String)],
                       store: ExtensionSurfaceStore = .shared) async throws {
        let snapshot = store.read()
        guard let current = snapshot.groups[group], current.generation == expected.generation,
              current.credential == credential, let device = current.credential.deviceID,
              device.range(of: "^[A-Za-z0-9_-]+$", options: .regularExpression) != nil else { return }
        let report = ExtensionDeviceWidgets(widgets: snapshot.reports(configurations)[group] ?? [])
        do {
            let _: ExtensionSurfaceAcknowledgement = try await request("/api/v1/devices/\(device)/widgets", body: report, method: "PUT")
        } catch {
            if let error = error as? ExtensionSurfaceHTTPError, [401, 403].contains(error.status) {
                try? store.revoke(group, generation: expected.generation)
            }
            throw error
        }
    }

    private func helloFeatures() async throws -> Set<String> {
        guard let endpoint = WebSocketKeepAlive.webSocketURL(
            from: credential.url,
            percentEncodedPathSuffix: "/api/v1/ws",
            queryItems: []
        ) else { throw URLError(.badURL) }
        var request = HubHTTPRequestBuilder.build(
            url: endpoint,
            method: "GET",
            bearerToken: credential.token,
            managerID: managerID,
            access: credential.access,
            accessHubURL: credential.url,
            cachePolicy: .useProtocolCachePolicy,
            timeoutInterval: 15
        )
        clientMetadata.apply(to: &request)
        if let helloTransport { return try await helloTransport(request) }
        let socket = ExtensionSurfaceSession.session(for: credential).webSocketTask(with: request)
        socket.resume()
        let deadline = ContinuousClock.now.advanced(by: .seconds(10))
        let timeout = Task {
            try? await Task.sleep(for: .seconds(10))
            if !Task.isCancelled { socket.cancel(with: .goingAway, reason: nil) }
        }
        defer { timeout.cancel(); socket.cancel(with: .goingAway, reason: nil) }
        do {
            let message = try await withTaskCancellationHandler {
                try await socket.receive()
            } onCancel: {
                socket.cancel(with: .goingAway, reason: nil)
            }
            let data: Data
            switch message {
            case .data(let bytes): data = bytes
            case .string(let string): data = Data(string.utf8)
            @unknown default: throw URLError(.cannotParseResponse)
            }
            guard data.count <= 1_048_576 else { throw URLError(.dataLengthExceedsMaximum) }
            let hello = try JSON.plainDecoder.decode(ExtensionSurfaceHello.self, from: data)
            guard hello.type == "hello" else { throw URLError(.cannotParseResponse) }
            return Set(hello.features)
        } catch {
            try CloudflareAccessError.check(socket.response, access: credential.access)
            if let response = socket.response as? HTTPURLResponse, [401, 403].contains(response.statusCode) {
                throw ExtensionSurfaceHTTPError(status: response.statusCode)
            }
            if ContinuousClock.now >= deadline { throw URLError(.timedOut) }
            throw error
        }
    }

    private func widgetCatalog(enabled: Bool) async throws -> ExtensionWidgetPlaces {
        guard enabled else { return ExtensionWidgetPlaces(widgets: []) }
        return try await request("/api/v1/extensions/-/widgets")
    }

    func shortcutCatalog(enabled: Bool, includeQuick: Bool = false) async throws -> ExtensionShortcutPlaces {
        guard enabled else { return ExtensionShortcutPlaces(shortcuts: []) }
        return try await request("/api/v1/extensions/-/shortcuts",
                                 query: includeQuick ? [.init(name: "quick", value: "1")] : [])
    }

    func widget(_ key: ExtensionSurfaceKey, family: String, store: ExtensionSurfaceStore = .shared) async -> ExtensionSurfaceCache? {
        let snapshot = store.read()
        guard let group = snapshot.groups[key.group], group.credential == credential,
              let place = group.widgets.first(where: { $0.extension == key.owner && $0.id == key.contribution }),
              place.families.contains(family), ExtensionWidgetFamily.all.contains(family),
              ExtensionSystemLink(owner: key.owner, ui: key.contribution, group: key.group).url != nil else { return nil }
        if credential.isAnswerOnly {
            // Unknown capabilities retain offline content; the wrist never probes a forbidden WebSocket.
            guard let capabilities = credential.capabilities else { return snapshot.cache(key, family: family) }
            guard capabilities.contains("extension_widgets") else { return nil }
        }
        if let cache = snapshot.cache(key, family: family), cache.fresh(at: .now) { return cache }
        do {
            let answer: ExtensionWidgetAnswer = try await request("/api/v1/extensions/\(key.owner)/-/widget/\(key.contribution)", body: ExtensionWidgetRequest(context: .here(size: family)))
            let cache = ExtensionSurfaceCache(key: key, family: family, locale: ExtensionUIContext.appLocale,
                                              timeZone: TimeZone.current.identifier, answer: answer)
            try store.save(cache, expected: group)
            // Read after commit: revocation/invalidation while the call was running cannot publish a stale result.
            return store.read().cache(key, family: family)
        } catch {
            if let error = error as? ExtensionSurfaceHTTPError {
                if [401, 403].contains(error.status) { try? store.revoke(key.group, generation: group.generation); return nil }
                if error.status == 404 {
                    try? store.catalog(group: key.group, expected: group,
                                       widgets: group.widgets.filter { $0.extension != key.owner || $0.id != key.contribution }, shortcuts: group.shortcuts)
                    return nil
                }
            }
            return store.read().cache(key, family: family)
        }
    }
}
