import Foundation
import PersonaWire

public enum NavigationFailure: Error, Equatable, Sendable {
    case transport
    case httpStatus(Int)
    case invalidResponse
    case cancelled
}

public enum NavigationSnapshot: Equatable, Sendable {
    /// Nil means the writable route exists and no arrangement has been stored.
    case arrangement(
        NavigationArrangement?,
        sidebarOmitted: [NavigationPageID]? = nil,
        sidebarEnabled: [NavigationPageID]? = nil
    )
    case visibilityOnly(
        [NavigationPageID],
        sidebarOmitted: [NavigationPageID]? = nil,
        sidebarEnabled: [NavigationPageID]? = nil
    )
    case unavailable
}

/// An adapter around the selected hub's authenticated transport. Every write carries only the preference being changed.
public struct NavigationClient: Sendable {
    public struct PagesUpdate: Encodable, Sendable, Equatable {
        public let pages: NavigationArrangement
    }

    /// A PUT write updating only sidebar visibility fields (`sidebar_enabled` and/or `sidebar_omitted`),
    /// leaving `pages`, `start`, `overview`, and `tabs` untouched on the hub.
    public struct SidebarVisibilityUpdate: Encodable, Sendable, Equatable {
        public let sidebarEnabled: [NavigationPageID]?
        public let sidebarOmitted: [NavigationPageID]?

        private enum CodingKeys: String, CodingKey {
            case sidebarEnabled = "sidebar_enabled"
            case sidebarOmitted = "sidebar_omitted"
        }

        public init(
            sidebarEnabled: [NavigationPageID]? = nil,
            sidebarOmitted: [NavigationPageID]? = nil
        ) {
            self.sidebarEnabled = sidebarEnabled.map { NavigationSidebarVisibility.normalizeKeys($0.map(\.rawValue)) }
            self.sidebarOmitted = sidebarOmitted.map { NavigationSidebarVisibility.normalizeKeys($0.map(\.rawValue)) }
        }

        public static let resetDefaults = SidebarVisibilityUpdate(sidebarEnabled: [], sidebarOmitted: [])

        public func encode(to encoder: any Encoder) throws {
            var fields = encoder.container(keyedBy: CodingKeys.self)
            try fields.encodeIfPresent(sidebarEnabled, forKey: .sidebarEnabled)
            try fields.encodeIfPresent(sidebarOmitted, forKey: .sidebarOmitted)
        }
    }

    public struct Request: Sendable, Equatable {
        public enum Method: String, Sendable {
            case get = "GET"
            case put = "PUT"
            case patch = "PATCH"
        }

        public let method: Method
        public let path: String
        /// On PUT the transport encodes this value as application/json.
        public let body: PagesUpdate?
        /// On a PUT of the pinned pages alone (`writeTabs`), what the transport encodes instead of `body` (#24479).
        public let tabs: TabsUpdate?

        public let sidebar: SidebarUpdate?

        /// On a PUT of sidebar visibility fields alone (`writeSidebarVisibility`), what the transport encodes instead of `body`.
        public let sidebarVisibility: SidebarVisibilityUpdate?

        init(
            method: Method,
            path: String,
            body: PagesUpdate?,
            tabs: TabsUpdate? = nil,
            sidebar: SidebarUpdate? = nil,
            sidebarVisibility: SidebarVisibilityUpdate? = nil
        ) {
            self.method = method
            self.path = path
            self.body = body
            self.tabs = tabs
            self.sidebar = sidebar
            self.sidebarVisibility = sidebarVisibility
        }
    }

    /// An immediate change to one sidebar entry (`omit_page`/`restore_page` on `sidebar_omitted`,
    /// or `enable_page`/`disable_page` on `sidebar_enabled`). `settings` is accepted as an ordinary page key;
    /// clients keep Settings reachable outside the sidebar.
    public struct SidebarUpdate: Encodable, Sendable, Equatable {
        public enum Operation: String, Encodable, Sendable {
            case omit = "omit_page"
            case restore = "restore_page"
            case enable = "enable_page"
            case disable = "disable_page"
        }

        public let op: Operation
        public let page: NavigationPageID

        public init?(_ op: Operation, page: NavigationPageID) {
            guard let canonical = NavigationSidebarVisibility.canonicalPageID(page.rawValue) else { return nil }
            self.op = op
            self.page = canonical
        }
    }

    /// The authoritative receipt from `PATCH /api/v1/navigation`.
    public enum SidebarPatchReceipt: Equatable, Sendable {
        case omitted(Set<NavigationPageID>)
        case enabled(Set<NavigationPageID>)
    }

    /// The authoritative receipt from `PUT /api/v1/navigation` of sidebar visibility fields.
    public struct SidebarVisibilityReceipt: Equatable, Sendable {
        public let sidebarEnabled: Set<NavigationPageID>?
        public let sidebarOmitted: Set<NavigationPageID>?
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

    private let transport: @Sendable (Request) async throws -> Response

    public init(transport: @escaping @Sendable (Request) async throws -> Response) {
        self.transport = transport
    }

    public func read() async throws(NavigationFailure) -> NavigationSnapshot {
        try await send(.get)
    }

    public func write(_ arrangement: NavigationArrangement) async throws(NavigationFailure) -> NavigationSnapshot {
        try await send(.put, body: PagesUpdate(pages: arrangement))
    }

    /// The PATCH receipt updates only the field targeted by the operation (`sidebar_omitted` or `sidebar_enabled`),
    /// never replacing the `pages` arrangement.
    public func writeSidebar(_ edit: SidebarUpdate) async throws(NavigationFailure) -> SidebarPatchReceipt {
        let request = Request(method: .patch, path: "/api/v1/navigation", body: nil, sidebar: edit)
        let response = try await call(request)
        guard let decoded = try? JSON.plainDecoder.decode(NavigationPreferences.self, from: response.body) else {
            throw .invalidResponse
        }
        switch edit.op {
        case .omit, .restore:
            guard let omitted = decoded.sidebarOmitted,
                  omitted.contains(edit.page) == (edit.op == .omit) else { throw .invalidResponse }
            return .omitted(Set(omitted))
        case .enable, .disable:
            guard let enabled = decoded.sidebarEnabled,
                  enabled.contains(edit.page) == (edit.op == .enable) else { throw .invalidResponse }
            return .enabled(Set(enabled))
        }
    }

    /// Writes `sidebar_enabled` and/or `sidebar_omitted` via `PUT /api/v1/navigation` without sending `pages`.
    public func writeSidebarVisibility(_ update: SidebarVisibilityUpdate) async throws(NavigationFailure) -> SidebarVisibilityReceipt {
        guard update.sidebarEnabled != nil || update.sidebarOmitted != nil else { throw .invalidResponse }
        let request = Request(method: .put, path: "/api/v1/navigation", body: nil, sidebarVisibility: update)
        let response = try await call(request)
        guard !response.body.isEmpty,
              let decoded = try? JSON.plainDecoder.decode(NavigationPreferences.self, from: response.body)
        else { throw .invalidResponse }
        if update.sidebarEnabled != nil && decoded.sidebarEnabled == nil { throw .invalidResponse }
        if update.sidebarOmitted != nil && decoded.sidebarOmitted == nil { throw .invalidResponse }
        return SidebarVisibilityReceipt(
            sidebarEnabled: decoded.sidebarEnabled.map(Set.init),
            sidebarOmitted: decoded.sidebarOmitted.map(Set.init)
        )
    }

    private func send(_ method: Request.Method, body: PagesUpdate? = nil) async throws(NavigationFailure) -> NavigationSnapshot {
        guard let response = try await optionalCall(Request(method: method, path: "/api/v1/navigation", body: body)) else {
            return .unavailable
        }
        if method == .put, response.body.isEmpty { return .unavailable }
        do {
            let saved = try JSON.plainDecoder.decode(NavigationPreferences.self, from: response.body)
            if method == .put, saved.pages == nil { return .unavailable }
            if let pages = saved.pages, saved.isVisibilityOnly {
                return .visibilityOnly(pages.hidden, sidebarOmitted: saved.sidebarOmitted, sidebarEnabled: saved.sidebarEnabled)
            }
            return .arrangement(saved.pages, sidebarOmitted: saved.sidebarOmitted, sidebarEnabled: saved.sidebarEnabled)
        } catch {
            throw .invalidResponse
        }
    }
}

/// A change to any sidebar preference invalidates the snapshot. A delayed event can safely trigger a fresh GET.
public struct NavigationEvent: Decodable, Sendable {
    public let invalidatesPages: Bool
    /// The frame carries `tabs` (#24479): the pinned pages changed on some device, so read them again.
    public let invalidatesTabs: Bool

    private enum CodingKeys: String, CodingKey {
        case type, pages, tabs
        case sidebarOmitted = "sidebar_omitted"
        case sidebarEnabled = "sidebar_enabled"
    }

    public init(from decoder: any Decoder) throws {
        let fields = try decoder.container(keyedBy: CodingKeys.self)
        let navigation = try fields.decodeIfPresent(String.self, forKey: .type) == "navigation"
        invalidatesPages = try navigation && (fields.contains(.sidebarOmitted)
            || fields.contains(.sidebarEnabled)
            || (fields.contains(.pages) && !fields.decodeNil(forKey: .pages)))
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
        let response = try await optionalCall(Request(method: .get, path: "/api/v1/navigation", body: nil))
        guard let response else { return .unavailable }
        guard let envelope = try decodeTabs(response.body) else { return .notStored }
        return envelope.tabs.map(NavigationTabsSnapshot.stored) ?? .notStored
    }

    /// Writes the pinned pages alone and answers what the hub keeps afterwards. An answer without `tabs` is a manager
    /// that does not keep them: `.unavailable`, not `.notStored`, so nothing tries to put them up again.
    public func writeTabs(_ tabs: NavigationTabs) async throws(NavigationFailure) -> NavigationTabsSnapshot {
        let request = Request(method: .put, path: "/api/v1/navigation", body: nil, tabs: TabsUpdate(tabs: tabs))
        guard let response = try await optionalCall(request), !response.body.isEmpty,
              let envelope = try decodeTabs(response.body), let kept = envelope.tabs
        else { return .unavailable }
        return .stored(kept)
    }

    /// The transport's answer; nil for no navigation route at all (404, 405).
    private func optionalCall(_ request: Request) async throws(NavigationFailure) -> Response? {
        do {
            return try await call(request)
        } catch .httpStatus(404), .httpStatus(405) {
            return nil
        } catch {
            throw error
        }
    }

    private func call(_ request: Request) async throws(NavigationFailure) -> Response {
        let response: Response
        do {
            response = try await transport(request)
        } catch is CancellationError {
            throw .cancelled
        } catch {
            throw .transport
        }
        guard HubHTTPRequestBuilder.isSuccessStatus(response.status) else { throw .httpStatus(response.status) }
        return response
    }

    /// Nil for an empty body (nothing stored, nothing said).
    private func decodeTabs(_ body: Data) throws(NavigationFailure) -> TabsEnvelope? {
        guard !body.isEmpty else { return nil }
        do {
            return try JSON.plainDecoder.decode(TabsEnvelope.self, from: body)
        } catch {
            throw .invalidResponse
        }
    }
}
