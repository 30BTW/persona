import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
#if canImport(Security)
import Security
#endif

/// Redirect decision policy for Hub and auxiliary `URLSession` requests.
public nonisolated enum HubRedirectPolicy: Sendable {
    /// Reject every HTTP redirect (completion handler receives `nil`).
    case blockAll
    /// Allow redirects only within the original request's origin, still enforcing `CloudflareAccess.follow`.
    case sameOrigin
    /// Allow redirects permitted by `CloudflareAccess.follow`.
    case cloudflareAccess
    /// Apply a custom redirect filter `(response, newRequest, originalRequest) -> URLRequest?`.
    case custom(@Sendable (HTTPURLResponse, URLRequest, URLRequest?) -> URLRequest?)

    /// Evaluates whether a redirect should be followed.
    public func resolve(
        response: HTTPURLResponse,
        newRequest request: URLRequest,
        originalRequest: URLRequest?
    ) -> URLRequest? {
        switch self {
        case .blockAll:
            return nil
        case .sameOrigin:
            guard CloudflareAccess.sameOrigin(request.url, originalRequest?.url) else { return nil }
            return CloudflareAccess.follow(request, from: originalRequest)
        case .cloudflareAccess:
            return CloudflareAccess.follow(request, from: originalRequest)
        case .custom(let handler):
            return handler(response, request, originalRequest)
        }
    }
}

/// Shared `URLSessionTaskDelegate` enforcing a `HubRedirectPolicy` and optional forwarding of
/// `URLSessionTaskMetrics` to `HubRedirects.finished` / `HubRedirects.measured`.
///
/// Intentionally does not implement `didReceive challenge` so passing this instance as a per-task
/// delegate never overrides a session-level SPKI pinning delegate (`HubPinnedRedirectDelegate`).
/// Uses the completion-handler signature required for Swift 6.4+ ObjC thunk stability.
open nonisolated class HubRedirectPolicyDelegate: HubRedirects, @unchecked Sendable {
    /// Refuses all redirects and forwards task metrics to `HubRedirects` observers.
    public static let blockAll = HubRedirectPolicyDelegate(policy: .blockAll, reportMetrics: true)
    /// Refuses all redirects without forwarding task metrics to Hub observers (for relay / local proxy probes).
    public static let blockAllSilent = HubRedirectPolicyDelegate(policy: .blockAll, reportMetrics: false)
    /// Allows only same-origin redirects permitted by `CloudflareAccess.follow`, forwarding task metrics.
    public static let sameOrigin = HubRedirectPolicyDelegate(policy: .sameOrigin, reportMetrics: true)

    public let policy: HubRedirectPolicy
    public let reportMetrics: Bool

    public init(policy: HubRedirectPolicy, reportMetrics: Bool = true) {
        self.policy = policy
        self.reportMetrics = reportMetrics
        super.init()
    }

    open override func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest,
        completionHandler: @escaping @Sendable (URLRequest?) -> Void
    ) {
        completionHandler(policy.resolve(response: response, newRequest: request, originalRequest: task.originalRequest))
    }

    open override func urlSession(_ session: URLSession, task: URLSessionTask, didFinishCollecting metrics: URLSessionTaskMetrics) {
        guard reportMetrics else { return }
        super.urlSession(session, task: task, didFinishCollecting: metrics)
    }
}

#if canImport(Security)
/// Session-level delegate combining `HubRedirectPolicyDelegate` with SPKI leaf pinning (`SPKIPinSet`).
open nonisolated class HubPinnedRedirectDelegate: HubRedirectPolicyDelegate, @unchecked Sendable {
    public let origin: URL
    public let pinSet: SPKIPinSet

    public init(policy: HubRedirectPolicy, origin: URL, pinSet: SPKIPinSet, reportMetrics: Bool = true) {
        self.origin = origin
        self.pinSet = pinSet
        super.init(policy: policy, reportMetrics: reportMetrics)
    }

    open func urlSession(
        _ session: URLSession,
        didReceive challenge: URLAuthenticationChallenge,
        completionHandler: @escaping @Sendable (URLSession.AuthChallengeDisposition, URLCredential?) -> Void
    ) {
        let (disposition, credential) = pinSet.evaluate(challenge: challenge, pinnedOrigin: origin)
        completionHandler(disposition, credential)
    }

    open func urlSession(
        _ session: URLSession,
        task: URLSessionTask,
        didReceive challenge: URLAuthenticationChallenge,
        completionHandler: @escaping @Sendable (URLSession.AuthChallengeDisposition, URLCredential?) -> Void
    ) {
        let (disposition, credential) = pinSet.evaluate(challenge: challenge, pinnedOrigin: origin)
        completionHandler(disposition, credential)
    }
}
#endif

/// Standard JSON error payload returned by Hub and Manager HTTP endpoints
/// (`{"error": "...", "code": "...", "retryable": ...}`).
public nonisolated struct HubHTTPErrorEnvelope: Decodable, Equatable, Sendable {
    public let code: String?
    public let error: String?
    public let retryable: Bool?
    /// True when the JSON object explicitly carried a `"retryable"` key (regardless of value).
    public let hasRetryableKey: Bool

    public init(code: String? = nil, error: String? = nil, retryable: Bool? = nil, hasRetryableKey: Bool? = nil) {
        self.code = code
        self.error = error
        self.retryable = retryable
        self.hasRetryableKey = hasRetryableKey ?? (retryable != nil)
    }

    private enum CodingKeys: String, CodingKey {
        case code, error, retryable
    }

    public init(from decoder: any Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        code = try? c.decodeIfPresent(String.self, forKey: .code)
        error = try? c.decodeIfPresent(String.self, forKey: .error)
        hasRetryableKey = c.contains(.retryable)
        retryable = try? c.decodeIfPresent(Bool.self, forKey: .retryable)
    }

    /// Best-effort bounded decode of a Hub JSON error envelope (defaults to 64 KiB cap).
    public static func decode(from data: Data, maxBytes: Int = 65_536) -> HubHTTPErrorEnvelope? {
        guard !data.isEmpty, data.count <= maxBytes else { return nil }
        return try? JSON.plainDecoder.decode(HubHTTPErrorEnvelope.self, from: data)
    }
}

/// Shared builder for Hub HTTP URLs and `URLRequest`s across headless clients and app adapters.
public nonisolated enum HubHTTPRequestBuilder {
    public static let managerHeader = "X-Persona-Manager"

    public static func isSuccessStatus(_ statusCode: Int) -> Bool {
        (200..<300).contains(statusCode)
    }

    /// Builds a validated `/api/v1/...` URL from path segments encoded with `HubPath.segment` (or `HubPath.validatedSegment`).
    public static func apiURL(
        baseURL: URL,
        segments: [String],
        query: [URLQueryItem] = [],
        requireCleanBase: Bool = false,
        validateSegments: Bool = false,
        escapePlusInQuery: Bool = true
    ) -> URL? {
        guard var components = validatedBaseComponents(baseURL, requireNoCredentials: true, requireCleanBase: requireCleanBase) else {
            return nil
        }
        var encodedSegments: [String] = []
        encodedSegments.reserveCapacity(segments.count)
        for segment in segments {
            if validateSegments {
                guard let encoded = HubPath.validatedSegment(segment) else { return nil }
                encodedSegments.append(encoded)
            } else {
                encodedSegments.append(HubPath.segment(segment))
            }
        }
        let prefix = trimTrailingSlashes(components.percentEncodedPath)
        components.percentEncodedPath = prefix + "/api/v1/" + encodedSegments.joined(separator: "/")
        applyQuery(query, escapePlus: escapePlusInQuery, to: &components)
        components.fragment = nil
        return components.url
    }

    /// Builds a validated Hub URL by joining an already-structured path under `baseURL`.
    public static func url(
        baseURL: URL,
        path: String,
        query: [URLQueryItem] = [],
        requireNoCredentials: Bool = true,
        escapePlusInQuery: Bool = true
    ) -> URL? {
        guard var components = validatedBaseComponents(baseURL, requireNoCredentials: requireNoCredentials, requireCleanBase: false) else {
            return nil
        }
        let basePath = components.path.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        let relativePath = path.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        let joined = basePath.isEmpty ? relativePath : (relativePath.isEmpty ? basePath : basePath + "/" + relativePath)
        components.path = "/" + joined
        applyQuery(query, escapePlus: escapePlusInQuery, to: &components)
        components.fragment = nil
        return components.url
    }

    /// Constructs a `URLRequest` with common Hub headers (Authorization, manager, Cloudflare Access, Accept, locale, JSON body).
    public static func build(
        url: URL,
        method: String,
        body: Data? = nil,
        bearerToken: String? = nil,
        managerID: String? = nil,
        access: HubAccess? = nil,
        accessHubURL: URL? = nil,
        accept: String? = nil,
        acceptLanguage: String? = nil,
        headers: [String: String] = [:],
        cachePolicy: URLRequest.CachePolicy = .reloadIgnoringLocalCacheData,
        timeoutInterval: TimeInterval? = nil,
        httpShouldHandleCookies: Bool? = nil,
        contentTypeOnEmptyBody: Bool = false
    ) -> URLRequest {
        var request = timeoutInterval.map { URLRequest(url: url, cachePolicy: cachePolicy, timeoutInterval: $0) }
            ?? URLRequest(url: url, cachePolicy: cachePolicy)
        request.httpMethod = method
        if let httpShouldHandleCookies {
            request.httpShouldHandleCookies = httpShouldHandleCookies
        }
        if let bearerToken, !bearerToken.isEmpty {
            request.setValue("Bearer \(bearerToken)", forHTTPHeaderField: "Authorization")
        }
        if let managerID, !managerID.isEmpty {
            request.setValue(managerID, forHTTPHeaderField: managerHeader)
        }
        if let access, let accessHubURL {
            CloudflareAccess.apply(access, to: &request, hub: accessHubURL)
        }
        if let accept, !accept.isEmpty {
            request.setValue(accept, forHTTPHeaderField: "Accept")
        }
        if let acceptLanguage, !acceptLanguage.isEmpty {
            request.setValue(acceptLanguage, forHTTPHeaderField: "Accept-Language")
        }
        for (field, value) in headers {
            request.setValue(value, forHTTPHeaderField: field)
        }
        if let body {
            request.httpBody = body
            if contentTypeOnEmptyBody || !body.isEmpty {
                request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            }
        }
        return request
    }

    /// Canonical HTTP(S) URL equality comparing scheme, host, default port, normalized path, and percent-encoded query.
    public static func urlsMatch(_ lhs: URL, _ rhs: URL) -> Bool {
        guard let lhs = URLComponents(url: lhs, resolvingAgainstBaseURL: false),
              let rhs = URLComponents(url: rhs, resolvingAgainstBaseURL: false),
              let scheme = lhs.scheme?.lowercased(), scheme == rhs.scheme?.lowercased(),
              let host = lhs.host?.lowercased(), host == rhs.host?.lowercased() else { return false }
        let defaultPort = scheme == "https" ? 443 : 80
        func normalizedPath(_ path: String) -> String { path.isEmpty ? "/" : path }
        return (lhs.port ?? defaultPort) == (rhs.port ?? defaultPort)
            && normalizedPath(lhs.percentEncodedPath) == normalizedPath(rhs.percentEncodedPath)
            && lhs.percentEncodedQuery == rhs.percentEncodedQuery
    }

    private static func validatedBaseComponents(
        _ baseURL: URL,
        requireNoCredentials: Bool,
        requireCleanBase: Bool
    ) -> URLComponents? {
        guard var components = URLComponents(url: baseURL, resolvingAgainstBaseURL: false),
              let scheme = components.scheme?.lowercased(),
              scheme == "http" || scheme == "https",
              components.host != nil else {
            return nil
        }
        if requireNoCredentials, (components.user != nil || components.password != nil) {
            return nil
        }
        if requireCleanBase, (components.query != nil || components.fragment != nil) {
            return nil
        }
        components.scheme = scheme
        return components
    }

    private static func trimTrailingSlashes(_ path: String) -> String {
        var result = path
        while result.hasSuffix("/") { result.removeLast() }
        return result
    }

    private static func applyQuery(_ query: [URLQueryItem], escapePlus: Bool, to components: inout URLComponents) {
        components.queryItems = query.isEmpty ? nil : query
        if escapePlus, let encodedQuery = components.percentEncodedQuery, encodedQuery.contains("+") {
            // Foundation leaves a literal `+` in queries, which Go's form query parser reads as a space.
            components.percentEncodedQuery = encodedQuery.replacingOccurrences(of: "+", with: "%2B")
        }
    }
}
