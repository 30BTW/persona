import Foundation
import PersonaWire

/// A trusted pairing code's SHA-256 of the hub leaf certificate's DER SubjectPublicKeyInfo, backed by `PersonaWire.SPKIPin`.
nonisolated struct HubTLSPin: Codable, Hashable, Sendable {
    let spki: SPKIPin

    var digest: Data { spki.digest }
    var base64URL: String { spki.base64URL }

    init(_ spki: SPKIPin) { self.spki = spki }
    init?(_ fingerprint: String) {
        guard let spki = SPKIPin(base64URL: fingerprint) else { return nil }
        self.spki = spki
    }
    init(from decoder: any Decoder) throws { self.spki = try SPKIPin(from: decoder) }
    func encode(to encoder: any Encoder) throws { try spki.encode(to: encoder) }

    /// Read the encoded SPKI directly so the fingerprint has the certificate's algorithm identifier and key bytes.
    static func fingerprint(of certificate: Data) -> Data? {
        SPKIPin.fingerprint(ofCertificateDER: certificate)?.digest
    }

    /// Whether a hub's self-signed TLS pin applies to `url` (IP literals, explicit `tlsPort`, or single-URL fallback).
    static func applies(to url: URL, tlsPort: Int?, fallbackWhenNoPort: Bool = false) -> Bool {
        guard url.scheme?.lowercased() == "https" else { return false }
        if let tlsPort { return HubAddressScope.isIPLiteral(url) || (url.port ?? 443) == tlsPort }
        return HubAddressScope.isIPLiteral(url) || fallbackWhenNoPort
    }
}

nonisolated enum HubPinSessionPool {
    private static let cache = SPKIPinSessionCache()

    static func session(for origin: URL, pinSet: SPKIPinSet) -> URLSession {
        cache.session(for: origin, pinSet: pinSet) { origin, pinSet in
            let configuration = URLSessionConfiguration.ephemeral
            configuration.urlCache = nil
            configuration.httpMaximumConnectionsPerHost = 64
            let delegate = HubPinnedRedirectDelegate(policy: .sameOrigin, origin: origin, pinSet: pinSet)
            return URLSession(configuration: configuration, delegate: delegate, delegateQueue: nil)
        }
    }
}

nonisolated class HubOriginRedirects: HubRedirectPolicyDelegate, @unchecked Sendable {
    static let strict = HubOriginRedirects(sameOriginOnly: true)

    init(sameOriginOnly: Bool) {
        super.init(policy: sameOriginOnly ? .sameOrigin : .cloudflareAccess, reportMetrics: true)
    }
}

/// Redirect delegate for `/items/{iid}/image?preview=…`: follows redirects under the same origin / Cloudflare Access
/// policy as `HubRedirects`, and preserves `Authorization` across same-origin redirects (older hubs/nodes respond with
/// a `302` back to the full `/image` URL when they do not support `?preview=`, and `URLSession` strips `Authorization`
/// even on same-origin redirects). Cross-origin redirects never receive `Authorization`.
nonisolated final class SameOriginAuthRedirects: HubRedirects, @unchecked Sendable {
    static let standard = SameOriginAuthRedirects(sameOriginOnly: false)
    static let strict = SameOriginAuthRedirects(sameOriginOnly: true)

    private let sameOriginOnly: Bool

    init(sameOriginOnly: Bool) {
        self.sameOriginOnly = sameOriginOnly
        super.init()
    }

    override func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                             newRequest request: URLRequest, completionHandler: @escaping @Sendable (URLRequest?) -> Void) {
        guard var followed = CloudflareAccess.follow(request, from: task.originalRequest) else {
            completionHandler(nil)
            return
        }
        let sameOrigin = CloudflareAccess.sameOrigin(followed.url, task.originalRequest?.url)
        if sameOriginOnly && !sameOrigin {
            completionHandler(nil)
            return
        }
        if sameOrigin, let original = task.originalRequest {
            if followed.value(forHTTPHeaderField: "Authorization") == nil,
               let auth = original.value(forHTTPHeaderField: "Authorization") {
                followed.setValue(auth, forHTTPHeaderField: "Authorization")
            }
            if followed.value(forHTTPHeaderField: "Accept-Language") == nil,
               let lang = original.value(forHTTPHeaderField: "Accept-Language") {
                followed.setValue(lang, forHTTPHeaderField: "Accept-Language")
            }
        }
        completionHandler(followed)
    }
}
