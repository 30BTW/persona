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
        /// On a PUT of the pinned pages alone (`writeTabs`), what the transport encodes instead of `body` (#24479).
        public let tabs: TabsUpdate?

        init(method: Method, path: String, body: PagesUpdate?, tabs: TabsUpdate? = nil) {
            self.method = method
            self.path = path
            self.body = body
            self.tabs = tabs
        }
    }

    /// A write of the pinned pages alone: `{"tabs":[…]}`. The hub changes only the fields a PUT carries, so the pages
    /// arrangement is never written with it.
    public struct TabsUpdate: Encodable, Sendable, Equatable {
        public let tabs: NavigationTabs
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
    /// The frame carries `tabs` (#24479): the pinned pages changed on some device, so read them again.
    public let invalidatesTabs: Bool

    private enum CodingKeys: String, CodingKey { case type, pages, tabs }

    public init(from decoder: any Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        let navigation = try fields.decodeIfPresent(String.self, forKey: .type) == "navigation"
        invalidatesPages = try navigation && fields.contains(.pages) && !fields.decodeNil(forKey: .pages)
        invalidatesTabs = try navigation && fields.contains(.tabs) && !fields.decodeNil(forKey: .tabs)
    }
}

// MARK: The pinned pages (#24479)

extension NavigationClient {
    private struct TabsEnvelope: Decodable {
        /// Nil when the answer has no `tabs` at all, which is not the same as `[]`.
        let tabs: NavigationTabs?
        let hasTabs: Bool

        private enum CodingKeys: String, CodingKey { case tabs }

        init(from decoder: any Decoder) throws {
            let fields = try decoder.container(keyedBy: CodingKeys.self)
            hasTabs = try fields.contains(.tabs) && !fields.decodeNil(forKey: .tabs)
            tabs = hasTabs ? try fields.decode(NavigationTabs.self, forKey: .tabs) : nil
        }
    }

    /// The pinned pages the hub keeps. Only meaningful where the hub lists `navigation_tabs` in `hello.features`; the
    /// caller asks there, never by what a manager from before answers.
    public func readTabs() async throws(NavigationFailure) -> NavigationTabsSnapshot {
        let response = try await tabsCall(Request(method: .get, path: "/api/v1/navigation", body: nil))
        guard let response else { return .unavailable }
        guard let envelope = try decodeTabs(response.body) else { return .notStored }
        return envelope.tabs.map(NavigationTabsSnapshot.stored) ?? .notStored
    }

    /// Writes the pinned pages alone and answers what the hub keeps afterwards. An answer without `tabs` is a manager
    /// that does not keep them: `.unavailable`, not `.notStored`, so nothing tries to put them up again.
    public func writeTabs(_ tabs: NavigationTabs) async throws(NavigationFailure) -> NavigationTabsSnapshot {
        let request = Request(method: .put, path: "/api/v1/navigation", body: nil, tabs: TabsUpdate(tabs: tabs))
        guard let response = try await tabsCall(request), !response.body.isEmpty,
              let envelope = try decodeTabs(response.body), let kept = envelope.tabs
        else { return .unavailable }
        return .stored(kept)
    }

    /// The transport's answer; nil for no navigation route at all (404, 405).
    private func tabsCall(_ request: Request) async throws(NavigationFailure) -> Response? {
        let response: Response
        do {
            response = try await transport(request)
        } catch is CancellationError {
            throw .cancelled
        } catch {
            throw .transport
        }
        if response.status == 404 || response.status == 405 { return nil }
        guard (200..<300).contains(response.status) else { throw .httpStatus(response.status) }
        return response
    }

    /// Nil for an empty body (nothing stored, nothing said).
    private func decodeTabs(_ body: Data) throws(NavigationFailure) -> TabsEnvelope? {
        guard !body.isEmpty else { return nil }
        do {
            return try JSONDecoder().decode(TabsEnvelope.self, from: body)
        } catch {
            throw .invalidResponse
        }
    }
}
