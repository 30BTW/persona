import Foundation

public enum NavigationFailure: Error, Equatable, Sendable {
    case transport
    case httpStatus(Int)
    case invalidResponse
    case cancelled
}

public enum NavigationSnapshot: Equatable, Sendable {
    /// Nil means the writable route exists and no arrangement has been stored.
    case arrangement(NavigationArrangement?)
    case visibilityOnly([NavigationPageID])
    case unavailable
}

/// An adapter around the selected hub's authenticated transport. Each write carries only the pages field.
public struct NavigationClient: Sendable {
    public struct PagesUpdate: Encodable, Sendable, Equatable {
        public let pages: NavigationArrangement
    }

    public struct Request: Sendable, Equatable {
        public enum Method: String, Sendable {
            case get = "GET"
            case put = "PUT"
        }

        public let method: Method
        public let path: String
        /// On PUT the transport encodes this value as application/json.
        public let body: PagesUpdate?
    }

    public struct Response: Sendable {
        public let status: Int
        public let body: Data

        public init(status: Int, body: Data = Data()) {
            self.status = status
            self.body = body
        }
    }

    private struct Envelope: Decodable {
        struct Pages: Decodable {
            let arrangement: NavigationArrangement
            let isVisibilityOnly: Bool

            init(from decoder: any Decoder) throws {
                let fields = try decoder.container(keyedBy: NavigationArrangement.CodingKeys.self)
                isVisibilityOnly = fields.contains(.hidden) && fields.allKeys.count == 1
                arrangement = try NavigationArrangement(from: decoder)
            }
        }

        let pages: Pages?
    }

    private let transport: @Sendable (Request) async throws -> Response

    public init(transport: @escaping @Sendable (Request) async throws -> Response) {
        self.transport = transport
    }

    public func read() async throws(NavigationFailure) -> NavigationSnapshot {
        try await send(.get)
    }

    public func write(_ arrangement: NavigationArrangement) async throws(NavigationFailure) -> NavigationSnapshot {
        let result = try await send(.put, body: PagesUpdate(pages: arrangement))
        return result == .arrangement(nil) ? .unavailable : result
    }

    private func send(_ method: Request.Method, body: PagesUpdate? = nil) async throws(NavigationFailure) -> NavigationSnapshot {
        let response: Response
        do {
            response = try await transport(Request(method: method, path: "/api/v1/navigation", body: body))
        } catch is CancellationError {
            throw .cancelled
        } catch {
            throw .transport
        }
        if response.status == 404 || response.status == 405 { return .unavailable }
        guard (200..<300).contains(response.status) else { throw .httpStatus(response.status) }
        if method == .put, response.body.isEmpty { return .unavailable }
        do {
            let pages = try JSONDecoder().decode(Envelope.self, from: response.body).pages
            if let pages, pages.isVisibilityOnly { return .visibilityOnly(pages.arrangement.hidden) }
            return .arrangement(pages?.arrangement)
        } catch {
            throw .invalidResponse
        }
    }
}

/// The pages portion of a live event is an invalidation. A delayed event can safely trigger a fresh GET.
public struct NavigationEvent: Decodable, Sendable {
    public let invalidatesPages: Bool

    private enum CodingKeys: String, CodingKey { case type, pages }

    public init(from decoder: any Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        invalidatesPages = try fields.decodeIfPresent(String.self, forKey: .type) == "navigation"
            && fields.contains(.pages) && !fields.decodeNil(forKey: .pages)
    }
}
