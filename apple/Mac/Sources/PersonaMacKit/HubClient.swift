import Foundation
import PersonaWire

/// What a hub call came to when it did not succeed, in the terms the screens show.
public enum HubError: Error, Equatable, Sendable {
    case badPath
    case unreachable(String)
    case pinMismatch
    case unauthorized
    case http(status: Int, code: String?, message: String?)
    case badResponse

    /// A short stable code the screens map to localized text (`Error.<code>` in the strings).
    public var code: String {
        switch self {
        case .badPath: return "bad_path"
        case .unreachable: return "unreachable"
        case .pinMismatch: return "pin_mismatch"
        case .unauthorized: return "unauthorized"
        case let .http(_, code, _): return code ?? "http"
        case .badResponse: return "bad_response"
        }
    }
}

public enum HubMethod: String, Sendable {
    case get = "GET", post = "POST", put = "PUT", patch = "PATCH", delete = "DELETE"
}

/// Sends requests to one hub with one credential. Paths are checked here, the one place a screen's request reaches the
/// network: only `/api/v1/…`, no dot segments, no scheme or host of their own. The body and the answer are JSON.
public protocol HubTransporting: AnyObject {
    func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse)
}

public final class URLSessionTransport: HubTransporting {
    private let session: URLSession

    public init(pin: HubPin?) {
        let config = URLSessionConfiguration.ephemeral
        config.timeoutIntervalForRequest = 30
        config.waitsForConnectivity = false
        session = URLSession(configuration: config, delegate: PinnedSessionDelegate(pin: pin), delegateQueue: nil)
    }

    public func send(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        do {
            let (data, response) = try await session.data(for: request)
            guard let http = response as? HTTPURLResponse else { throw HubError.badResponse }
            return (data, http)
        } catch let error as URLError where error.code == .cancelled || error.code == .serverCertificateUntrusted
                    || error.code == .secureConnectionFailed {
            throw HubError.pinMismatch
        } catch let error as URLError {
            throw HubError.unreachable(error.code.rawValue.description)
        }
    }
}

public final class HubClient {
    public let base: URL
    public private(set) var token: String
    public let transport: HubTransporting
    public var language: String

    public init(base: URL, token: String, transport: HubTransporting, language: String = Locale.preferredLanguages.first ?? "en") {
        self.base = base
        self.token = token
        self.transport = transport
        self.language = language
    }

    public convenience init(account: HubAccount) {
        self.init(base: account.url, token: account.token, transport: URLSessionTransport(pin: account.pin))
    }

    public func replaceToken(_ token: String) { self.token = token }

    /// Whether a screen may ask for this path.
    /// A scheme (`://`) and dot segments are refused in the path itself, before `?`; a query value may hold a link
    /// (a knowledge search for `https://…`). A backslash or a fragment is refused anywhere.
    public static func isAllowed(_ path: String) -> Bool {
        guard path.hasPrefix("/api/v1/"), !path.contains("\\"), !path.contains("#") else { return false }
        let pathOnly = path.split(separator: "?", maxSplits: 1).first.map(String.init) ?? path
        guard !pathOnly.contains("://") else { return false }
        let segments = pathOnly.split(separator: "/", omittingEmptySubsequences: false)
        return !segments.contains { $0 == "." || $0 == ".." || $0.lowercased().hasPrefix("%2e") }
    }

    /// A new id for one send's `client_msg_id` / `client_id` (`hub.clientID`). Every call is new: the hub and the
    /// node take a repeated id as a retry of the same send for ten minutes and deliver it once.
    public static func newClientID() -> String { UUID().uuidString.lowercased() }

    /// Text percent-encoded as one query value (`hub.query`): only unreserved characters stay, so `&`, `=`, `+`, `#`
    /// and spaces in what the user typed cannot change the request.
    public static func queryValue(_ text: String) -> String {
        let unreserved = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")
        return text.addingPercentEncoding(withAllowedCharacters: unreserved) ?? ""
    }

    public func url(for path: String) throws -> URL {
        guard Self.isAllowed(path) else { throw HubError.badPath }
        var root = base.absoluteString
        while root.hasSuffix("/") { root.removeLast() }
        guard let url = URL(string: root + path) else { throw HubError.badPath }
        return url
    }

    public func request(_ method: HubMethod, _ path: String, body: Data? = nil) throws -> URLRequest {
        var req = URLRequest(url: try url(for: path))
        req.httpMethod = method.rawValue
        req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        req.setValue("application/json", forHTTPHeaderField: "Accept")
        req.setValue(language, forHTTPHeaderField: "Accept-Language")
        if let body {
            req.httpBody = body
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        return req
    }

    /// The answer's JSON, or an empty object for a 204.
    public func call(_ method: HubMethod, _ path: String, body: Data? = nil) async throws -> Data {
        let (data, http) = try await transport.send(try request(method, path, body: body))
        switch http.statusCode {
        case 200..<300:
            return data.isEmpty ? Data("{}".utf8) : data
        case 401:
            throw HubError.unauthorized
        default:
            let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
            throw HubError.http(status: http.statusCode, code: object?["code"] as? String, message: object?["error"] as? String)
        }
    }

    public func get(_ path: String) async throws -> Data { try await call(.get, path) }

    public func placements(_ patch: UIPlacementPatch? = nil) async throws -> Data {
        do {
            let body = try patch.map { try JSON.encoder.encode($0) }
            return try await call(patch == nil ? .get : .patch, UIPlacementHello.path, body: body)
        } catch let HubError.http(status, code, _) {
            throw UIPlacementReader.HTTPFailure(status: status, code: code)
        }
    }

    public func post(_ path: String, json: [String: Any]) async throws -> Data {
        try await call(.post, path, body: try JSONSerialization.data(withJSONObject: json))
    }

    /// The event socket's address: `ws(s)://…/api/v1/ws?features=…`. It carries no credential: the device token is a
    /// long-lived secret, and an address ends up in logs that a header does not. Internal, so the authorized
    /// `socketRequest` is the only way to open the socket.
    func socketURL(features: [String]) -> URL? {
        guard var comps = URLComponents(url: base, resolvingAgainstBaseURL: false) else { return nil }
        comps.scheme = comps.scheme == "https" ? "wss" : "ws"
        var path = comps.path
        while path.hasSuffix("/") { path.removeLast() }
        comps.path = path + "/api/v1/ws"
        comps.queryItems = features.isEmpty ? nil : [URLQueryItem(name: "features", value: features.joined(separator: ","))]
        return comps.url
    }

    /// The event socket's opening request: `socketURL` with the token in `Authorization`, as the iOS app opens the same
    /// socket and as every REST call here sends it (docs/protocol/protocol.md "Authentication"). The web's
    /// `persona-auth.` subprotocol exists because a browser cannot set that header on a WebSocket; every hub reads the
    /// header, while one older than the subprotocol would refuse a socket that only offered it.
    public func socketRequest(features: [String]) -> URLRequest? {
        guard let url = socketURL(features: features) else { return nil }
        var req = URLRequest(url: url)
        req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        req.setValue(language, forHTTPHeaderField: "Accept-Language")
        return req
    }
}
