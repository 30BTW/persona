import Foundation
import PersonaClientInfo
import PersonaWire

nonisolated struct ServerConfig: Codable, Hashable, Sendable {
    var url: URL
    var token: String
    /// The hub's Cloudflare Access service token, when it sits behind Access (docs/operations/network.md "Behind
    /// Cloudflare Access"); nil: none.
    var access: HubAccess?
    var spkiPin: HubTLSPin?
    var spkiPinNext: HubTLSPin?

    // Derived from the pairing at runtime. Keep the credential format unchanged.
    private(set) var routeID: String?
    private enum CodingKeys: String, CodingKey { case url, token, access, spkiPin, spkiPinNext }

    func scoped(to pairing: String?) -> Self {
        var result = self
        result.routeID = pairing
        return result
    }

    func routed(_ requestURL: URL) -> URL {
        HubTransport.resolve(requestURL, hub: url, pairing: routeID)
    }

    var spkiPinSet: SPKIPinSet? {
        spkiPin.map { SPKIPinSet(primary: $0.spki, next: spkiPinNext?.spki) }
    }

    /// Parses `persona://pair?url=…&token=…`. Not a computer's `…://link?…`
    /// (`isComputerLink`, for Persona Link on that computer): its one-time code would pair this device in its place.
    init?(pairURL: String) {
        guard let comps = URLComponents(string: pairURL.trimmingCharacters(in: .whitespacesAndNewlines)),
              HubNaming.accepts(scheme: comps.scheme),
              comps.host?.lowercased() != "link",
              let items = comps.queryItems,
              let u = items.first(where: { $0.name == "url" })?.value, let url = URL(string: u),
              let token = items.first(where: { $0.name == "token" })?.value, !token.isEmpty
        else { return nil }
        self.url = url
        self.token = token
        let tlsPort = items.first(where: { $0.name == "tls" })?.value.flatMap(Int.init).flatMap { (1...65535).contains($0) ? $0 : nil }
        let hasAltOrVia = items.contains(where: { $0.name == "alt" || $0.name == "via" })
        if HubTLSPin.applies(to: url, tlsPort: tlsPort, fallbackWhenNoPort: !hasAltOrVia),
           let pin = items.first(where: { $0.name == "fp" })?.value.flatMap(HubTLSPin.init) {
            self.spkiPin = pin
            let next = items.first(where: { $0.name == "fp_next" })?.value.flatMap(HubTLSPin.init)
            self.spkiPinNext = (next == pin) ? nil : next
        }
    }

    /// A `persona://pair` link, whether or not `init(pairURL:)` can read it: one cut short (no `url`
    /// or no `token`: copied in part, wrapped in a chat) is still someone trying to pair, and is told so (#4273).
    static func isPairLink(_ link: String) -> Bool {
        guard let comps = URLComponents(string: link.trimmingCharacters(in: .whitespacesAndNewlines)) else { return false }
        return HubNaming.accepts(scheme: comps.scheme) && comps.host?.lowercased() == "pair"
    }

    /// `persona://link?…`: the pairing link a signed-in device made for one computer (「添加电脑」, Add computer).
    /// It is opened on that computer, by Persona Link; a phone or the Mac app only says so.
    static func isComputerLink(_ url: URL) -> Bool {
        HubNaming.accepts(scheme: url.scheme) && url.host()?.lowercased() == "link"
    }

    init(url: URL, token: String, access: HubAccess? = nil, spkiPin: HubTLSPin? = nil, spkiPinNext: HubTLSPin? = nil) {
        self.url = url
        self.token = token
        self.access = access
        self.spkiPin = spkiPin
        self.spkiPinNext = (spkiPin != nil && spkiPinNext != spkiPin) ? spkiPinNext : nil
    }

    /// An explicit tunnel replaces the TLS origin with its loopback transport.
    func session(for url: URL?, otherwise fallback: URLSession) -> URLSession {
        guard let pinSet = spkiPinSet, CloudflareAccess.sameOrigin(url, self.url) else { return fallback }
        return HubPinSessionPool.session(for: self.url, pinSet: pinSet)
    }

    func session(for request: URLRequest, otherwise fallback: URLSession) -> URLSession {
        session(for: request.url, otherwise: fallback)
    }

    /// What every request to the hub carries: this device's credential, its client compatibility metadata
    /// (preserving any protocol declaration already set on the request), and, to the hub's own address only, its
    /// Cloudflare Access service token.
    func authorize(_ request: inout URLRequest) {
        request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        CloudflareAccess.apply(access, to: &request, hub: url)
        if request.value(forHTTPHeaderField: RequestClientMetadata.clientProtocolHeader) == nil {
            RequestClientMetadata.current.apply(to: &request)
        }
    }

    /// Demo Mode: the made-up hub inside the app (Persona/App/DemoHub.swift). Its host can never resolve, so nothing
    /// that slipped past `APIClient.local` reaches a network.
    static let demo = ServerConfig(url: URL(string: "https://demo.invalid")!, token: "demo")
    var isDemo: Bool { url.host() == "demo.invalid" }
}

/// One request the app's own made-up hub answers instead of the network (Demo Mode).
nonisolated struct LocalRequest: Sendable {
    var method: String
    var path: String
    var query: [String: String]
    /// Query items a name can repeat in (`site=a&site=b`), after `query`'s, in their order.
    var repeated: [URLQueryItem] = []
    var body: Data?
    /// Operation semantics and anonymous caller diagnostics, matching the real request's headers.
    var headers: [String: String] = [:]
    /// The caller's bound on the real URL request, exposed to transport-level tests.
    var timeout: TimeInterval = 30
    /// The real request keeps off cellular data and expensive networks (`URLRequest.keepOnWiFi`), exposed to
    /// transport-level tests as `timeout` is.
    var wifiOnly = false
    /// Whether Low Data Mode (`allowsConstrainedNetworkAccess`) remains permitted when `wifiOnly` is true. Defaults to
    /// `true` for live meeting transcription; background all-day audio uploads set `false`.
    var allowConstrained = true
}

nonisolated extension URLRequest {
    /// **Hub transcription on Wi-Fi only** (#3862 phase 5): with `on`, the system itself refuses to send the request over
    /// cellular data or a network marked expensive (a phone's hotspot), whatever the app last saw of the network; a path
    /// that changes under it (Wi-Fi Assist on a weak Wi-Fi, Wi-Fi gone during a retry) fails the request instead.
    /// Background uploads may additionally pass `allowConstrained: false` to stay off Low Data Mode links.
    mutating func keepOnWiFi(_ on: Bool, allowConstrained: Bool = true) {
        guard on else { return }
        allowsCellularAccess = false
        allowsExpensiveNetworkAccess = false
        if !allowConstrained { allowsConstrainedNetworkAccess = false }
    }
}

nonisolated struct APIError: LocalizedError, Sendable {
    var status: Int
    var message: String
    /// The response's other string fields: a refused send (409) has code (dialog_open / input_draft), delivered
    /// (none / unknown), draft and clearable (docs/protocol/protocol.md「Sending messages」).
    var fields: [String: String] = [:]
    /// The hub logs failed requests under this id (X-Request-Id): a server error shows it, to find that line.
    var requestID: String?
    /// Structured error details the user has to confirm (e.g. the extensions that depend on it); not logged.
    var details: JSONValue?
    /// Raw response bytes from non-2xx HTTP replies for callers that decode typed refusal envelopes.
    var rawBody: Data? = nil
    /// Route context for the one pre-code knowledge refusal; never match diagnostics from unrelated endpoints.
    var requestPath: String?
    /// A node-menu action relays the computer's actionable refusal as 502 internal; keep those words, not a generic service error.
    var showsNodeReason = false
    /// Localized plain-language explanation from the hub (`user_message`), naming the computer, cause, and remedy.
    var userMessage: String? {
        guard let value = fields["user_message"]?.trimmingCharacters(in: .whitespacesAndNewlines), !value.isEmpty else { return nil }
        return value
    }
    /// Decodes a structured second-opinion refusal envelope from `rawBody`, if present.
    var secondOpinionError: SecondOpinionErrorBody? {
        SecondOpinionPresentation.decodeErrorBody(from: rawBody)
    }

    /// Target computer's display name from the hub error body (`machine_name`), when known.
    var machineName: String? {
        guard let value = fields["machine_name"]?.trimmingCharacters(in: .whitespacesAndNewlines), !value.isEmpty else { return nil }
        return value
    }
    var errorDescription: String? {
        if !(showsNodeReason && status == 502 && code == "internal" && !message.isEmpty), let userMessage {
            guard (500..<600).contains(status) else { return userMessage }
            if let requestID = requestID?.trimmingCharacters(in: .whitespacesAndNewlines), !requestID.isEmpty {
                return String(localized: "\(userMessage) (HTTP \(status), request \(requestID))")
            }
            return String(localized: "\(userMessage) (HTTP \(status))")
        }
        let text = businessMessage ?? (code == "internal" && status >= 500 && !showsNodeReason
            ? String(localized: "The service couldn't complete this request. Try again later. (HTTP \(status))") : message)
        guard status >= 500, let requestID = requestID?.trimmingCharacters(in: .whitespacesAndNewlines), !requestID.isEmpty else { return text }
        return String(localized: "\(text) (request \(requestID))")
    }
    var code: String? {
        let code = fields["code"]
        let path = requestPath?.split(separator: "?", maxSplits: 1).first.map(String.init)
        let knowledge = path == "/api/v1/kb" || path?.hasPrefix("/api/v1/kb/") == true || path == "/api/v1/kb-search"
            || path == "/api/v1/recordings" || path?.hasPrefix("/api/v1/recordings/") == true
        if knowledge, status == 503, code == "internal", fields["detail"] == "the knowledge base is off" { return "kb_disabled" }
        return code
    }
    /// Non-nil when the Hub refused this HTTP request at admission with HTTP 409 `app_too_old` or `hub_too_old`.
    var hubCompat: HubCompat? {
        status == 409 ? HubCompat(errorCode: code) : nil
    }

    /// Business codes precede status and free-form server wording. Raw fields remain available for diagnostics.
    var businessMessage: String? {
        switch code {
        case "kb_disabled": String(localized: "This assistant has turned off the knowledge base. Enable it in the assistant's configuration to use it.")
        case "kb_unavailable": String(localized: "The knowledge base isn't ready yet. Try again shortly.")
        case "kb_read_only": String(localized: "The knowledge base is read-only. Change the assistant's configuration before editing or syncing recordings.")
        case "assistant_offline": String(localized: "The assistant is offline or restarting. Try again shortly.")
        case "link_switch_in_progress": String(localized: "This computer is already switching to Persona Link.")
        case "node_reconnecting": String(localized: "The connection to this computer just dropped and is reconnecting, so this request wasn't sent. Wait a few seconds and try again.")
        case "node_unreachable":
            fields["delivered"] == "none"
                ? String(localized: "This computer is offline: Persona Link isn't running, or the computer is asleep.")
                : String(localized: "The connection to this computer dropped. Reconnect it and check whether your last action went through before retrying.")
        case "timeout": String(localized: "The request timed out. Try again later.")
        default: OutboundSenderError.localizedMessage(status: status, code: code, message: message)
        }
    }

    /// The hub's words for a call that ran out of time (Go's context deadline, a node call's timeout).
    static func isTimeoutText(_ message: String) -> Bool {
        let m = message.lowercased()
        return m.contains("deadline exceeded") || m.contains("timed out") || m.contains("timeout") || m.contains("超时") // i18n-ignore: matches the hub's text
    }

    static func fields(in data: Data) -> [String: String] {
        guard case .object(let obj)? = try? JSON.decoder.decode(JSONValue.self, from: data) else { return [:] }
        var out = obj.compactMapValues { $0.string }
        // An answer the manager kept though the Agent's computer refused it (#25289): `recorded: true`, as a string here.
        if case .bool(true)? = obj["recorded"] { out["recorded"] = "true" }
        for key in ["user_message", "machine_name"] {
            if case .string(let raw)? = obj[key] {
                let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
                if trimmed.isEmpty { out.removeValue(forKey: key) } else { out[key] = trimmed }
            } else {
                out.removeValue(forKey: key)
            }
        }
        return out
    }

    /// The hub's `{"error":"…"}`, or the Lark gateway's `{"error":{"code","message"}}` passed through the read-only proxy.
    static func message(in data: Data) -> String? {
        if let flat = (try? JSON.decoder.decode([String: String].self, from: data))?["error"] { return flat }
        guard let obj = try? JSON.decoder.decode(JSONValue.self, from: data), let err = obj["error"] else { return nil }
        // The hub's error body can also carry non-string fields such as `retryable`, which the flat decode above rejects.
        if case .string(let text) = err { return text }
        let message = err["message"]?.string
        let code = err["code"]?.string
        switch (message, code) {
        case let (m?, c?): return String(localized: "\(m) (\(c))", comment: "An error message and its code")
        case let (m?, nil): return m
        case let (nil, c?): return c
        default: return nil
        }
    }
}

nonisolated enum DemoText {
    /// What a Demo Mode action that would reach a computer, Feishu or mail says instead.
    static var notSent: String { String(localized: "Nothing is actually sent in demo mode") }
    /// `APIError.code` of such a refusal.
    static let code = "demo"
}

extension Set where Element == String {
    /// A hub feature of the extension system under its new name or the one hubs from before #1844 say: "ui_slots" is
    /// extension_ui_slots or plugin_ui_slots, "manager" extension_manager or plugin_manager.
    nonisolated func hasExtensionFeature(_ name: String) -> Bool { contains("extension_" + name) || contains("plugin_" + name) }
}

/// REST client for the hub. All endpoints return JSON objects; errors are `{"error": "..."}`.
nonisolated struct APIClient: Sendable {
    typealias Transport = @Sendable (LocalRequest) async throws -> Data

    var config: ServerConfig
    var session: URLSession = .shared
    var pairing = false
    var sameOriginOnly: Bool { pairing || config.spkiPin != nil }
    var redirects: HubRedirects { sameOriginOnly ? HubOriginRedirects.strict : .shared }
    var imageRedirects: HubRedirects { sameOriginOnly ? SameOriginAuthRedirects.strict : .standard }

    /// Opens a WebSocket task on the pinned TLS session when targeting the pinned hub origin, attaching strict
    /// same-origin redirect handling when pinned.
    func webSocketTask(with request: URLRequest) -> URLSessionWebSocketTask {
        let task = config.session(for: request.url, otherwise: session).webSocketTask(with: request)
        task.delegate = redirects
        return task
    }
    /// Answers every request in place of the network: unit tests' `FakeHub`. The demo config uses `local`.
    var transport: Transport?
    /// Response headers an in-memory transport (`FakeHub`) would have sent for a conditional GET. The live network uses
    /// the real HTTPURLResponse headers.
    var transportResponseHeaders: (@Sendable (String, [String: String]) -> [String: String])?
    /// A live hub link's route attempt, when one is in progress. Standalone clients and the direct health probes
    /// have no such wait. Returning a config updates the request's destination before its URL is constructed.
    var requestRoute: (@Sendable () async throws -> ServerConfig?)?
    /// The group of paired hubs this client talks to (docs/protocol/multi-hub.md): put on the sessions, machines,
    /// interactions and keys it returns. "" = the default group.
    var group: String = ""
    /// The Feishu account (gateway account number) the `/api/v1/lark` requests are about, sent as `ol_account`
    /// (docs/extensions/feishu.md「Multiple accounts」). nil: the hub's own (lark.account).
    var larkAccount: Int?
    /// Explicit `contributes.messaging` source id for `/api/v1/messaging/{source}/…` requests; nil falls back to the hub's default source.
    var explicitMessagingSource: String?
    /// The manager every request names (`X-Persona-Manager`, docs/protocol/protocol.md "Per-manager routing"): another
    /// manager's extension or connector. nil: none named, so the hub asks the default manager, as before.
    var managerID: String?
    /// The manager the Persona page shows (its switcher, docs/assistant/managers.md "Clients"), named on the assistant's
    /// own routes only (`assistantRoute`). nil: the default's, and nothing is named, as before.
    var shownManager: String?
    /// The hub has the extension routes (`features` has `extensions`): extension requests use
    /// `/api/v1/extensions` and answer with the new keys.
    var extensionsAPI = false
    /// Task and module route features the hub's authenticated hello aggregates (its default target before a manager
    /// roster is read, or an older hub's only answer).
    /// Until this connection supplies a hello, even the default target is unknown (#50401).
    /// Assigning a real hello, including an empty feature set, replaces this initial state.
    var helloTaskRouteFeatures: TaskRouteFeatures = {
        var pending = TaskRouteFeatures()
        pending.targetUnknown = true
        return pending
    }()
    /// Each Manager's own route features from `GET /api/v1/managers`, by Manager id. A request targeting a Manager is
    /// gated by that Manager's entry rather than the hub-wide hello aggregate (#34278).
    var managerTaskRouteFeatures: [String: TaskRouteFeatures] = [:]
    /// The roster's default Manager id.
    var taskRouteDefaultManager: String?

    /// The route features of this client's target Manager: an explicit Manager's roster entry, else the default
    /// Manager's entry. Before a roster is read the hello aggregate applies to the default target; an explicit
    /// Manager without a roster entry (roster not arrived or the entry is missing) is unknown, not an older hub:
    /// callers try the canonical route first with the pre-handler fallback (#34278).
    var taskRouteFeatures: TaskRouteFeatures {
        if let managerID, !managerID.isEmpty {
            guard !managerTaskRouteFeatures.isEmpty else {
                var unknown = TaskRouteFeatures()
                unknown.targetUnknown = true
                return unknown
            }
            if let features = managerTaskRouteFeatures[managerID] { return features }
            var unknown = TaskRouteFeatures()
            unknown.targetUnknown = true
            return unknown
        }
        if !managerTaskRouteFeatures.isEmpty {
            if let id = taskRouteDefaultManager, let features = managerTaskRouteFeatures[id] {
                return features
            }
            var unknown = TaskRouteFeatures()
            unknown.targetUnknown = true
            return unknown
        }
        return helloTaskRouteFeatures
    }

    /// Whether Core Task write routes should be tried first: advertised, or the target is unknown. Unknown never
    /// means an older Hub; `TaskRouteFallback.write` replays only a provable pre-handler miss.
    var taskWriteCanonical: Bool {
        taskRouteFeatures.writeRoutes || taskRouteFeatures.targetUnknown
    }

    /// Whether Core Task read routes should be tried first: advertised, or the target is unknown.
    var taskReadCanonical: Bool {
        taskRouteFeatures.tasksContracts || taskRouteFeatures.targetUnknown
    }

    /// Whether the task-workspace module route should be tried first: advertised, or the target is unknown.
    var taskWorkspaceCanonical: Bool {
        taskRouteFeatures.taskWorkspace || taskRouteFeatures.targetUnknown
    }

    /// The target Manager advertises `tasks_contracts_v1`, the Core Task read routes.
    var taskContractsReadable: Bool {
        get { taskRouteFeatures.tasksContracts }
        set { helloTaskRouteFeatures.tasksContracts = newValue }
    }

    /// The target Manager's module system is present and Personal To-dos is switched off.
    var personalTodosDisabled: Bool { taskRouteFeatures.personalTodosDisabled }

    /// The target Manager advertises `tasks_write_routes_v1`.
    var taskWriteRoutes: Bool {
        get { taskRouteFeatures.writeRoutes }
        set { helloTaskRouteFeatures.writeRoutes = newValue }
    }

    /// The target Manager advertises `module.personal-todos`.
    var personalTodosModule: Bool {
        get { taskRouteFeatures.personalTodos }
        set { helloTaskRouteFeatures.personalTodos = newValue }
    }

    /// The target Manager advertises `module.task-workspace`.
    var taskWorkspaceModule: Bool {
        get { taskRouteFeatures.taskWorkspace }
        set { helloTaskRouteFeatures.taskWorkspace = newValue }
    }
    /// The hub's hello has `sessions_lookup`: one session's complete row can be asked for by machine and id.
    var sessionLookup = false
    /// The hub tracks archived Agents and supports opting them into exact reads and ranked search.
    var agentSessionArchives = false
    /// The hub offers ranked Agent search independently of its list and exact lookup capabilities.
    var sessionsSearch = false
    /// The hub's hello has `sessions_list`: session lists come in pages with a revision that `since` follows.
    var sessionList = false
    /// The hub's hello has `sessions_page_counts`: a windowed row answer can carry its own aggregates.
    var sessionsPageCounts = false
    /// The Agents list's own pages ask for the hub's space order (`SpaceOrder.feature`, #19150): set only for that
    /// list, from the hub's hello; no other page read needs it.
    var sessionsSpaceOrder = false
    /// The hub's hello has `sessions_hierarchy`: windowed lists and counts send `roots=1`. Older hubs do not, so a
    /// child stays a row of its own. A parent-session page is a separate request and never sends `roots`.
    var sessionsHierarchy = false
    /// The hub's hello has `sessions_cross_machine_hierarchy`: windowed root lists send `cross_machine_hierarchy=1`
    /// and child queries send `parent_machine_id` + `parent_session_id` to retrieve cross-machine and archived-parent children.
    var sessionsCrossMachineHierarchy = false
    /// Execution surface is diagnostic only; authorization still uses the paired hub credential.
    var clientMetadata: RequestClientMetadata = .current
    /// Called when any HTTP request receives 409 `app_too_old` or `hub_too_old` from Hub admission so the link
    /// retains the update prompt and stops automatic reconnects.
    var onIncompatibility: (@Sendable (_ compat: HubCompat, _ message: String?) -> Void)?
    /// Answers the demo config's requests (DemoHub registers it at launch); every endpoint goes through `request`.
    nonisolated(unsafe) static var local: (@Sendable (LocalRequest) async throws -> Data)?
    /// The app's answer to a hub that retired this device's push registration (#9612): registers with the group again
    /// and says whether that reached its hub. Set once at launch (`PushRegistrar`); nil in the extensions and the watch.
    nonisolated(unsafe) static var onPushRegistrationRequired: (@Sendable (_ group: String) async -> Bool)?
    /// This client's own answer in place of `onPushRegistrationRequired`: a test's.
    var registerPush: (@Sendable (_ group: String) async -> Bool)?
    /// A write for this device (`/api/v1/devices/{id}/…`: notification settings, Live Activity tokens) whose push
    /// registration the hub retired (docs/protocol/protocol.md devices).
    static let pushRegistrationRequired = "push_registration_required"

    /// Resolve once per operation. The returned copy has no callback, so a transport helper can delegate to itself
    /// without waiting twice. URL creation, authorization, and the operation's manager headers then use one config.
    func preparedForRequest() async throws -> APIClient {
        var prepared = self
        if let selected = try await requestRoute?() { prepared.config = selected }
        prepared.requestRoute = nil
        try Task.checkCancellation()
        return prepared
    }

    /// For bytes the app caches itself (chat images, Feishu media): through `.shared` the system's URLCache kept a
    /// second copy of every one of them.
    static let uncachedSession: URLSession = {
        let c = URLSessionConfiguration.default
        c.urlCache = nil
        c.requestCachePolicy = .reloadIgnoringLocalCacheData
        return URLSession(configuration: c, delegate: HubRedirects.shared, delegateQueue: nil)
    }()

    /// Applies this client's hub credential, Cloudflare Access token (for the hub's own address), and client
    /// compatibility metadata to a direct request or WebSocket handshake.
    func authorize(_ request: inout URLRequest) {
        config.authorize(&request)
        clientMetadata.apply(to: &request)
    }

    /// Where a request goes: under the hub's address, through its SSH tunnel when the app routes it there
    /// (HubTransport). `direct`: the hub's own address all the same (the probe that asks whether it answers there).
    func url(_ path: String, query: [String: String] = [:], repeated: [URLQueryItem] = [], direct: Bool = false) -> URL {
        var comps = URLComponents(url: config.url, resolvingAgainstBaseURL: false)!
        var base = comps.percentEncodedPath
        if base.hasSuffix("/") { base.removeLast() }
        comps.percentEncodedPath = base + Self.encodedPath(path)
        let items = query.filter { !$0.value.isEmpty }.map { URLQueryItem(name: $0.key, value: $0.value) }.sorted { $0.name < $1.name } + repeated
        if !items.isEmpty { comps.queryItems = items }
        // URLQueryItem leaves literal plus signs intact, but Go's form query parser decodes them as spaces.
        if let encodedQuery = comps.percentEncodedQuery, encodedQuery.contains("+") {
            comps.percentEncodedQuery = encodedQuery.replacingOccurrences(of: "+", with: "%2B")
        }
        return direct ? comps.url! : config.routed(comps.url!)
    }

    /// A path for the request line. Callers escape ids themselves (`kbDetail`: a slug with Chinese in it, an id with
    /// a slash); `URL.appending(path:)` escaped their `%` once more and the hub got another id — 404 (2026-10-30, Knowledge).
    /// So: a path that already has escapes is used as is, anything else is escaped like appending(path:) did.
    nonisolated static func encodedPath(_ path: String) -> String {
        let p = path.hasPrefix("/") ? path : "/" + path
        if p.range(of: "%[0-9A-Fa-f]{2}", options: .regularExpression) != nil { return p }
        return p.addingPercentEncoding(withAllowedCharacters: .urlPathAllowed) ?? p
    }

    /// An extension route: `rest` ("", "/-/markets", "/<id>/-/…") under `/api/v1/extensions`.
    func extensionPath(_ rest: String) -> String { "/api/v1/extensions" + rest }

    /// This client for one Feishu account's chats; nil: the hub's own.
    func lark(_ account: Int?) -> APIClient {
        var c = self
        c.larkAccount = account
        return c
    }

    /// This client targeted at one `contributes.messaging` source id (`/api/v1/messaging/{source}/…`).
    func messaging(_ source: String?) -> APIClient {
        var c = self
        c.explicitMessagingSource = source?.isEmpty == false ? source : nil
        return c
    }

    static let managerHeader = "X-Persona-Manager"

    /// This client for one manager's things (an item a merged list stamped with that manager): every request names it.
    /// nil or empty: the default manager's, and nothing is named, as before, whichever manager the Persona page shows.
    /// Each page makes its requests through its own copy, so a request that goes out after the page moved on still names
    /// the manager it was made for.
    func manager(_ id: String?) -> APIClient {
        var c = self
        c.managerID = id?.isEmpty == false ? id : nil
        c.shownManager = nil
        return c
    }

    /// Freeze the current assistant for a settings page, including routes outside `/assistant`.
    /// An explicit item manager takes precedence; the default still sends no manager header.
    func currentAssistantSettings() -> APIClient { manager(managerID ?? shownManager) }

    /// Whether two captured settings requests still belong to the same hub and assistant.
    func sameSettingsScope(as other: APIClient?) -> Bool {
        guard let other else { return false }
        return config == other.config && group == other.group
            && (managerID ?? shownManager) == (other.managerID ?? other.shownManager)
    }

    /// This client for the Persona page while it shows manager `id` (nil or empty: the default's).
    func showing(_ id: String?) -> APIClient {
        var c = self
        c.shownManager = id?.isEmpty == false ? id : nil
        return c
    }

    /// Whether a request goes by the manager the Persona page shows: the assistant's routes (`/api/v1/assistant…`),
    /// including per-manager ordinary conversation pins, groups, and projects
    /// (`/api/v1/assistant/conversations/{id}/{pin,group,project}`), but not other
    /// single-conversation routes (`/api/v1/assistant/conversations/{id}…`), which the hub sends to the conversation's
    /// own manager and a named one would override, nor the health space's (`space`), which stays the default's.
    nonisolated static func assistantRoute(_ path: String, query: [String: String]) -> Bool {
        let base = "/api/v1/assistant"
        guard path == base || path.hasPrefix(base + "/") || path.hasPrefix(base + "?"),
              query["space"]?.isEmpty != false, !path.contains("space=") else { return false }
        let parts = path.dropFirst(base.count).split(separator: "?", maxSplits: 1).first?.split(separator: "/") ?? []
        if parts.count == 3 && parts[0] == "conversations"
            && (parts[2] == "pin" || parts[2] == "group" || parts[2] == "project") { return true }
        return !(parts.count > 1 && parts[0] == "conversations")
    }

    /// The recordings' part of the knowledge base (`/api/v1/kb/recordings…`: a recording's minutes, a day's recap, the
    /// hub's list of them). This device syncs its recordings to the default manager whichever assistant is current
    /// (`/api/v1/recordings` names none), so what was made of them is read there too.
    nonisolated static func recordingsRoute(_ path: String) -> Bool {
        let base = "/api/v1/kb/recordings"
        return path == base || path.hasPrefix(base + "/") || path.hasPrefix(base + "?")
    }

    /// What a request to `path` carries besides the caller's own headers: the manager it names. None for the
    /// recordings' part of the knowledge base, whichever manager this client is for (`recordingsRoute`): the knowledge
    /// page's client names the current assistant on everything else.
    func routing(_ path: String, _ query: [String: String]) -> [String: String] {
        if Self.recordingsRoute(path) { return [:] }
        let named = managerID ?? (Self.assistantRoute(path, query: query) ? shownManager : nil)
        return named.map { [Self.managerHeader: $0] } ?? [:]
    }

    /// `query` with the Feishu account a `/api/v1/lark` request is about, unless it names one already (a media URL
    /// the hub handed out for that account).
    func larkScoped(_ path: String, _ query: [String: String]) -> [String: String] {
        guard let larkAccount, path.hasPrefix("/api/v1/lark/"), query["ol_account"] == nil else { return query }
        var q = query
        q["ol_account"] = String(larkAccount)
        return q
    }

    /// `opID`: the write's op id (`X-Persona-Op-Id`, docs/protocol/protocol.md「Operation receipts」): the hub does it once however often
    /// it arrives. A repeat it cannot answer yet comes back `202 {"state":"pending" | "unknown"}`: thrown as an
    /// APIError with `OpReceipt.pendingCode` / `unknownCode`, so no caller takes it for done.
    /// `extraHeaders`: what this one request says besides (a hand-off card's approval declares its feature).
    /// A request about the replayed meeting (`ReplayedMeeting`, #10589) never leaves the phone: it ends here, as an error
    /// with the code `replayed_meeting`, whatever route it was for.
    static func refuseReplayed(_ path: String, _ query: [String: String]) throws {
        guard ReplayedMeeting.refuses(path, query: query) else { return }
        var error = APIError(status: 409, message: String(localized: "A replayed meeting stays on this iPhone."),
                             fields: ["code": ReplayedMeeting.refusal])
        error.requestPath = path
        throw error
    }

    func request(_ method: String, _ path: String, query: [String: String] = [:], repeated: [URLQueryItem] = [], body: (any Encodable)? = nil,
                 timeout: TimeInterval = 30, opID: UUID? = nil, extraHeaders: [String: String] = [:],
                 followRedirects: Bool = true, maxResponseBytes: Int? = nil) async throws -> Data {
        // Keep the non-Sendable Encodable body in this request's task instead of sending it to a concurrent local function.
        nonisolated(nonsending) func send() async throws -> Data {
            let routed = try await preparedForRequest()
            return try await routed.sendRequest(method, path, query: query, repeated: repeated, body: body, timeout: timeout,
                                                opID: opID, extraHeaders: extraHeaders, followRedirects: followRedirects,
                                                maxResponseBytes: maxResponseBytes)
        }
        do {
            return try await send()
        } catch let e as APIError where e.status == 409 && e.code == Self.pushRegistrationRequired && path.hasPrefix("/api/v1/devices/") {
            // The hub retired this device's push registration (#9611): register again, then this write once more. A
            // registration that didn't reach the hub (or one the hub just took and refuses again) leaves the 409.
            guard let register = registerPush ?? Self.onPushRegistrationRequired, await register(group) else { throw e }
            return try await send()
        }
    }

    /// Uses `Self.uncachedSession` when talking over the default shared session, while preserving custom test sessions.
    var uncachedClientSession: URLSession { session === URLSession.shared ? Self.uncachedSession : session }

    private nonisolated static func hasHeader(_ name: String, in headers: [String: String]) -> Bool {
        headers.keys.contains { $0.caseInsensitiveCompare(name) == .orderedSame }
    }

    private func mergedLocalHeaders(
        _ path: String,
        query: [String: String],
        opID: UUID? = nil,
        includeRouting: Bool = true,
        extraHeaders: [String: String] = [:]
    ) -> [String: String] {
        var headers = clientMetadata.headers
        if !Self.hasHeader("Accept-Encoding", in: extraHeaders) {
            headers["Accept-Encoding"] = "gzip"
        }
        if let opID { headers[OpRetry.header] = opID.uuidString.lowercased() }
        if includeRouting {
            for (name, value) in routing(path, query) { headers[name] = value }
        }
        for (name, value) in extraHeaders { headers[name] = value }
        return headers
    }

    private func prepareURLRequest(
        _ method: String,
        _ path: String,
        query: [String: String] = [:],
        repeated: [URLQueryItem] = [],
        timeout: TimeInterval,
        opID: UUID? = nil,
        extraHeaders: [String: String] = [:],
        body: Data? = nil,
        contentType: String? = nil,
        includeAcceptLanguage: Bool = true,
        includeRouting: Bool = true,
        includeTraceparent: Bool = true
    ) -> (request: URLRequest, requestID: String) {
        var req = URLRequest(url: url(path, query: query, repeated: repeated), timeoutInterval: timeout)
        req.httpMethod = method
        authorize(&req)
        if !includeTraceparent {
            req.setValue(nil, forHTTPHeaderField: RequestClientMetadata.traceparentHeader)
        }
        if includeAcceptLanguage {
            req.setValue(LanguageStore.shared.launched, forHTTPHeaderField: "Accept-Language")
        }
        // Explicitly negotiate gzip on JSON/API traffic while preserving caller overrides such as
        // `Accept-Encoding: identity` for byte-range resumable downloads.
        if !Self.hasHeader("Accept-Encoding", in: extraHeaders) {
            req.setValue("gzip", forHTTPHeaderField: "Accept-Encoding")
        }
        // The caller's own id when it names one (a page that shows it, to match the hub's log), else a new one.
        let requestID = extraHeaders["X-Client-Request-Id"] ?? String(UUID().uuidString.prefix(8)).lowercased()
        req.setValue(requestID, forHTTPHeaderField: "X-Client-Request-Id")
        if let opID {
            req.setValue(opID.uuidString.lowercased(), forHTTPHeaderField: OpRetry.header)
        }
        if includeRouting {
            for (name, value) in routing(path, query) { req.setValue(value, forHTTPHeaderField: name) }
        }
        for (name, value) in extraHeaders { req.setValue(value, forHTTPHeaderField: name) }
        if let contentType {
            req.setValue(contentType, forHTTPHeaderField: "Content-Type")
        }
        if let body {
            req.httpBody = body
        }
        return (req, requestID)
    }

    private func responseHeaders(_ http: HTTPURLResponse?, names: [String]) -> [String: String] {
        var out: [String: String] = [:]
        for name in names {
            if let value = http?.value(forHTTPHeaderField: name) { out[name] = value }
        }
        return out
    }

    private func checkStreamingStatus(_ bytes: URLSession.AsyncBytes, _ resp: URLResponse, requestID: String, path: String) async throws -> HTTPURLResponse {
        guard let http = resp as? HTTPURLResponse else { throw URLError(.badServerResponse) }
        if !(200..<300).contains(http.statusCode) {
            var errorBody = Data()
            for try await byte in bytes {
                errorBody.append(byte)
                if errorBody.count >= 16 << 10 { break }
            }
            _ = try checked(errorBody, resp, requestID: requestID, path: path)
        }
        return http
    }

    private func sendRequest(_ method: String, _ path: String, query: [String: String], repeated: [URLQueryItem], body: (any Encodable)?,
                             timeout: TimeInterval, opID: UUID?, extraHeaders: [String: String], followRedirects: Bool,
                             maxResponseBytes: Int?) async throws -> Data {
        let query = larkScoped(path, query)
        try Self.refuseReplayed(path, query)
        let encodedBody = try body.map { try JSON.encoder.encode(AnyEncodable($0)) }
        if let answer = transport ?? (config.isDemo ? Self.local : nil) {
            let headers = mergedLocalHeaders(path, query: query, opID: opID, extraHeaders: extraHeaders)
            let data: Data
            do {
                data = try await answer(LocalRequest(method: method, path: path, query: query.filter { !$0.value.isEmpty }, repeated: repeated,
                                                     body: encodedBody, headers: headers, timeout: timeout))
            } catch var error as APIError {
                if let body = error.rawBody {
                    error.fields.merge(APIError.fields(in: body)) { _, wire in wire }
                    error.details = try? JSON.decoder.decode(JSONValue.self, from: body)
                }
                error.requestPath = path
                notifyIfIncompatible(error)
                throw error
            }
            if let maxResponseBytes, data.count > maxResponseBytes { throw URLError(.dataLengthExceedsMaximum) }
            if opID != nil { try Self.checkReceipt(data, status: nil) }
            return data
        }
        if config.isDemo { throw APIError(status: 503, message: String(localized: "Demo mode isn't available")) }
        let (req, requestID) = prepareURLRequest(
            method, path, query: query, repeated: repeated, timeout: timeout,
            opID: opID, extraHeaders: extraHeaders,
            body: encodedBody, contentType: encodedBody != nil ? "application/json" : nil
        )
        let delegate: URLSessionTaskDelegate = followRedirects ? redirects : HubRedirectPolicyDelegate.blockAll
        let connection = config.session(for: req, otherwise: session)
        let (data, resp): (Data, URLResponse)
        if let maxResponseBytes {
            let (stream, response) = try await connection.bytes(for: req, delegate: delegate)
            let task = stream.task
            defer { task.cancel() }
            guard response.expectedContentLength <= maxResponseBytes else { throw URLError(.dataLengthExceedsMaximum) }
            data = try await withTaskCancellationHandler {
                var buffer = Data()
                for try await byte in stream {
                    guard buffer.count < maxResponseBytes else { throw URLError(.dataLengthExceedsMaximum) }
                    buffer.append(byte)
                }
                return buffer
            } onCancel: { task.cancel() }
            resp = response
        } else {
            (data, resp) = try await connection.data(for: req, delegate: delegate)
        }
        let ok = try checked(data, resp, requestID: requestID, path: path)
        if opID != nil { try Self.checkReceipt(ok, status: (resp as? HTTPURLResponse)?.statusCode ?? 0) }
        return ok
    }

    /// A repeated write the hub could not answer from its receipt: `202 {"state":"pending"}` (the first is still
    /// running) or `{"state":"unknown"}` (nobody knows whether it ran). Only a 202 (a fake transport has no status, nil:
    /// its body alone).
    static func checkReceipt(_ data: Data, status: Int?) throws {
        guard status == 202 || status == nil, data.count < 256,
              case .object(let obj)? = try? JSON.decoder.decode(JSONValue.self, from: data), obj.count == 1,
              let state = obj["state"]?.string else { return }
        switch state {
        case "pending": throw APIError(status: 202, message: String(localized: "The last request is still being processed"), fields: ["code": OpReceipt.pendingCode])
        case "unknown": throw APIError(status: 202, message: String(localized: "Not sure whether the last request went through"), fields: ["code": OpReceipt.unknownCode])
        default: return
        }
    }

    private func notifyIfIncompatible(_ error: APIError) {
        guard let compat = error.hubCompat else { return }
        let trimmed = error.message.trimmingCharacters(in: .whitespacesAndNewlines)
        onIncompatibility?(compat, trimmed.isEmpty ? nil : trimmed)
    }

    private func checked(_ data: Data, _ resp: URLResponse, requestID: String, path: String) throws -> Data {
        try CloudflareAccessError.check(resp, body: data, access: config.access)
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard (200..<300).contains(status) else {
            let error = APIError(status: status, message: APIError.message(in: data) ?? HTTPURLResponse.localizedString(forStatusCode: status),
                                 fields: APIError.fields(in: data),
                                 requestID: (resp as? HTTPURLResponse)?.value(forHTTPHeaderField: "X-Request-Id") ?? requestID,
                                 details: try? JSON.decoder.decode(JSONValue.self, from: data), rawBody: data, requestPath: path)
            notifyIfIncompatible(error)
            throw error
        }
        return data
    }

    /// POSTs a JSON payload and returns the raw HTTP status and response bytes (including 2xx and non-2xx refusal bodies).
    /// Operation-receipt 202 responses (`{"state":"pending"|"unknown"}`) still throw `APIError` so `OpRetry` handles them.
    nonisolated(nonsending) func postRawStatus(_ path: String, body: some Encodable, timeout: TimeInterval = 30, opID: UUID? = nil,
                                               extraHeaders: [String: String] = [:]) async throws -> (status: Int, data: Data) {
        let payload = try JSON.encoder.encode(AnyEncodable(body))
        let routed = try await preparedForRequest()
        return try await routed.sendPostRawStatus(path, payload: payload, timeout: timeout, opID: opID, extraHeaders: extraHeaders)
    }

    private func sendPostRawStatus(_ path: String, payload: Data, timeout: TimeInterval, opID: UUID?,
                                   extraHeaders: [String: String]) async throws -> (status: Int, data: Data) {
        let query = larkScoped(path, [:])
        try Self.refuseReplayed(path, query)
        if let answer = transport ?? (config.isDemo ? Self.local : nil) {
            let headers = mergedLocalHeaders(path, query: query, opID: opID, extraHeaders: extraHeaders)
            do {
                let data = try await answer(LocalRequest(method: "POST", path: path, query: query.filter { !$0.value.isEmpty },
                                                         repeated: [], body: payload,
                                                         headers: headers, timeout: timeout))
                if opID != nil { try Self.checkReceipt(data, status: nil) }
                let fields = try? JSON.decoder.decode(AgentSwitchReplyFields.self, from: data)
                let inferredStatus = fields?.delivered == .later ? 202 : 200
                return (inferredStatus, data)
            } catch let error as APIError {
                notifyIfIncompatible(error)
                if error.status == 202, error.code == OpReceipt.pendingCode || error.code == OpReceipt.unknownCode {
                    throw error
                }
                return (error.status, Self.encodedErrorBody(error))
            }
        }
        if config.isDemo { throw APIError(status: 503, message: String(localized: "Demo mode isn't available")) }
        let (req, _) = prepareURLRequest(
            "POST", path, query: query, timeout: timeout, opID: opID, extraHeaders: extraHeaders,
            body: payload, contentType: "application/json"
        )
        let (data, resp) = try await config.session(for: req, otherwise: session).data(for: req, delegate: redirects)
        try CloudflareAccessError.check(resp, body: data, access: config.access)
        let status = (resp as? HTTPURLResponse)?.statusCode ?? 0
        if status == 409 {
            let error = APIError(status: status, message: APIError.message(in: data) ?? "", fields: APIError.fields(in: data), rawBody: data, requestPath: path)
            notifyIfIncompatible(error)
        }
        if (200..<300).contains(status), opID != nil {
            try Self.checkReceipt(data, status: status)
        }
        return (status, data)
    }

    /// POSTs a Sentry SDK envelope as it is (`application/x-sentry-envelope`, #35649, `SDKTelemetry`), with
    /// `Content-Encoding: gzip` when `gzipped` (#38013), and returns the status and the headers the SDK reads
    /// (`Retry-After`, `X-Sentry-Rate-Limits`), whatever the status. It carries no `traceparent`: sending a trace is not
    /// part of one. The fake transport's answer is a 200, or its `APIError`'s status.
    nonisolated(nonsending) func postEnvelope(_ path: String, body: Data, gzipped: Bool = false, timeout: TimeInterval = 30) async throws
        -> (status: Int, headers: [String: String]) {
        let routed = try await preparedForRequest()
        return try await routed.sendEnvelope(path, body: body, gzipped: gzipped, timeout: timeout)
    }

    private func sendEnvelope(_ path: String, body: Data, gzipped: Bool, timeout: TimeInterval) async throws
        -> (status: Int, headers: [String: String]) {
        let extraHeaders = gzipped ? ["Content-Encoding": "gzip"] : [:]
        if let answer = transport ?? (config.isDemo ? Self.local : nil) {
            let headers = mergedLocalHeaders(path, query: [:], extraHeaders: extraHeaders)
            do {
                _ = try await answer(LocalRequest(method: "POST", path: path, query: [:], body: body, headers: headers, timeout: timeout))
                return (200, [:])
            } catch let error as APIError {
                return (error.status, [:])
            }
        }
        if config.isDemo { throw APIError(status: 503, message: String(localized: "Demo mode isn't available")) }
        let (req, _) = prepareURLRequest(
            "POST", path, timeout: timeout, extraHeaders: extraHeaders,
            body: body, contentType: "application/x-sentry-envelope",
            includeAcceptLanguage: false, includeTraceparent: false
        )
        let (data, resp) = try await config.session(for: req, otherwise: session).data(for: req, delegate: redirects)
        try CloudflareAccessError.check(resp, body: data, access: config.access)
        let http = resp as? HTTPURLResponse
        return (http?.statusCode ?? 0, responseHeaders(http, names: ["Retry-After", "X-Sentry-Rate-Limits"]))
    }

    private nonisolated static func encodedErrorBody(_ error: APIError) -> Data {
        if let raw = error.rawBody, !raw.isEmpty { return raw }
        if let details = error.details, let encoded = try? JSON.encoder.encode(details) { return encoded }
        var dict: [String: String] = error.fields
        if dict["error"] == nil, !error.message.isEmpty { dict["error"] = error.message }
        return (try? JSONSerialization.data(withJSONObject: dict)) ?? Data()
    }

    /// Escaped `/api/v1/sessions/{mid}/{sid}` path for sibling modules sending typed payloads.
    nonisolated func sessionAPIPath(_ k: SessionKey) -> String { sp(k) }

    /// A GET that may answer 304 Not Modified: `data` is nil when the copy tagged `etag` is still current
    /// (`If-None-Match`), else the new bytes and their tag. The fake transport has no headers: the tag rides in the query
    /// as `If-None-Match` and a 304 is an APIError with that status.
    func conditionalGet(_ path: String, query: [String: String], etag: String?) async throws -> (data: Data?, etag: String?) {
        let answer = try await conditionalGet(path, query: query, etag: etag, header: nil)
        return (answer.data, answer.etag)
    }

    /// `conditionalGet`, also giving the answer's `header` (a 304's too): nil when the hub sent none, and always from the
    /// fake transport, which has no headers.
    func conditionalGet(_ path: String, query: [String: String], etag: String?,
                        header: String?) async throws -> (data: Data?, etag: String?, header: String?) {
        let wanted = header.map { [$0] } ?? []
        let answer = try await conditionalGet(path, query: query, etag: etag, headers: wanted)
        return (answer.data, answer.etag, header.flatMap { answer.headers[$0] })
    }

    /// `conditionalGet` returning several response headers, including a 304's. The fake transport has no headers.
    func conditionalGet(_ path: String, query: [String: String], etag: String?,
                        headers: [String], timeout: TimeInterval = 30,
                        extraHeaders: [String: String] = [:]) async throws -> (data: Data?, etag: String?, headers: [String: String]) {
        if requestRoute != nil {
            let routed = try await preparedForRequest()
            return try await routed.conditionalGet(path, query: query, etag: etag, headers: headers, timeout: timeout, extraHeaders: extraHeaders)
        }
        let query = larkScoped(path, query)
        try Self.refuseReplayed(path, query)
        if transport != nil || config.isDemo {
            var q = query
            if let etag { q["If-None-Match"] = etag }
            let extra = transportResponseHeaders?(path, q) ?? [:]
            do {
                let data = try await request("GET", path, query: q, timeout: timeout, extraHeaders: extraHeaders)
                return (data, extra["ETag"], extra)
            } catch let e as APIError where e.status == 304 {
                return (nil, extra["ETag"] ?? etag, extra)
            }
        }
        var requestHeaders = extraHeaders
        if let etag { requestHeaders["If-None-Match"] = etag }
        let (req, requestID) = prepareURLRequest("GET", path, query: query, timeout: timeout, extraHeaders: requestHeaders)
        let (data, resp) = try await config.session(for: req, otherwise: uncachedClientSession).data(for: req, delegate: redirects) // our own cache: URLSession's would hide the 304
        let http = resp as? HTTPURLResponse
        let extra = responseHeaders(http, names: headers)
        if http?.statusCode == 304 { return (nil, http?.value(forHTTPHeaderField: "ETag") ?? etag, extra) }
        return (try checked(data, resp, requestID: requestID, path: path), http?.value(forHTTPHeaderField: "ETag"), extra)
    }

    /// A request whose answer is read as it arrives (the realtime voice saying a text, `voiceSpeak`): the response once
    /// its headers are in, then its bytes. A status outside 2xx throws as `request` does, with the body it came with.
    /// Neither the fake transport nor Demo Mode streams: it throws there, and callers do what they do without it.
    func streamed(_ method: String, _ path: String, body: (any Encodable)? = nil,
                  timeout: TimeInterval = 30) async throws -> (HTTPURLResponse, URLSession.AsyncBytes) {
        if requestRoute != nil {
            let routed = try await preparedForRequest()
            return try await routed.streamed(method, path, body: body, timeout: timeout)
        }
        let query = larkScoped(path, [:])
        try Self.refuseReplayed(path, query)
        if transport != nil || config.isDemo { throw APIError(status: 501, message: "Streaming isn't available here") }
        let encodedBody = try body.map { try JSON.encoder.encode(AnyEncodable($0)) }
        let (req, requestID) = prepareURLRequest(
            method, path, query: query, timeout: timeout,
            body: encodedBody, contentType: encodedBody != nil ? "application/json" : nil
        )
        let (bytes, resp) = try await config.session(for: req, otherwise: session).bytes(for: req, delegate: redirects)
        let http = try await checkStreamingStatus(bytes, resp, requestID: requestID, path: path)
        return (http, bytes)
    }

    /// Streams a GET response directly to `destination` in bounded chunks off the main actor without buffering the
    /// full body in memory, returning requested response headers, total bytes written, and an optional non-empty
    /// NDJSON line count computed incrementally on raw UTF-8 bytes.
    @concurrent func streamGetToFile(
        _ path: String,
        query: [String: String] = [:],
        to destination: URL,
        headers wantedHeaders: [String] = [],
        timeout: TimeInterval = 120,
        countNDJSONLines: Bool = false
    ) async throws -> (headers: [String: String], byteCount: Int64, lineCount: Int) {
        if requestRoute != nil {
            let routed = try await preparedForRequest()
            return try await routed.streamGetToFile(
                path,
                query: query,
                to: destination,
                headers: wantedHeaders,
                timeout: timeout,
                countNDJSONLines: countNDJSONLines
            )
        }
        let query = larkScoped(path, query)
        try Self.refuseReplayed(path, query)
        if transport != nil || config.isDemo {
            let extra = transportResponseHeaders?(path, query) ?? [:]
            let data = try await request("GET", path, query: query, timeout: timeout)
            try Task.checkCancellation()
            try data.write(to: destination, options: .atomic)
            let lineCount = countNDJSONLines ? HealthHistory.countNDJSONLines(data) : 0
            return (extra, Int64(data.count), lineCount)
        }
        let (req, requestID) = prepareURLRequest("GET", path, query: query, timeout: timeout)
        let (bytes, resp) = try await config.session(for: req, otherwise: uncachedClientSession).bytes(for: req, delegate: redirects)
        let http = try await checkStreamingStatus(bytes, resp, requestID: requestID, path: path)
        let extra = responseHeaders(http, names: wantedHeaders)
        guard FileManager.default.createFile(atPath: destination.path, contents: nil) else {
            throw CocoaError(.fileWriteUnknown)
        }
        let handle = try FileHandle(forWritingTo: destination)
        var closed = false
        defer { if !closed { try? handle.close() } }
        var chunk: [UInt8] = []
        chunk.reserveCapacity(64 * 1024)
        var counter = HealthHistory.NDJSONLineCounter()
        var byteCount: Int64 = 0
        for try await byte in bytes {
            chunk.append(byte)
            if countNDJSONLines { counter.consume(byte) }
            if chunk.count >= 64 * 1024 {
                try Task.checkCancellation()
                try handle.write(contentsOf: chunk)
                byteCount += Int64(chunk.count)
                chunk.removeAll(keepingCapacity: true)
            }
        }
        if !chunk.isEmpty {
            try Task.checkCancellation()
            try handle.write(contentsOf: chunk)
            byteCount += Int64(chunk.count)
        }
        try handle.close()
        closed = true
        return (extra, byteCount, countNDJSONLines ? counter.finish() : 0)
    }

    /// `PUT` with `data` as an `application/octet-stream` body (a meeting's gap audio, #3862 phase 5: `PUT …/audio?at=`),
    /// answered as `request` is. The fake transport gets the bytes as the body. `wifiOnly`: the system sends it over
    /// neither cellular data nor an expensive network (**Hub transcription on Wi-Fi only**, `URLRequest.keepOnWiFi`).
    func putBytes(_ path: String, query: [String: String] = [:], data: Data, timeout: TimeInterval = 120,
                  wifiOnly: Bool = false, allowConstrained: Bool = true) async throws -> Data {
        if requestRoute != nil {
            let routed = try await preparedForRequest()
            return try await routed.putBytes(path, query: query, data: data, timeout: timeout,
                                             wifiOnly: wifiOnly, allowConstrained: allowConstrained)
        }
        let query = larkScoped(path, query)
        try Self.refuseReplayed(path, query)
        if config.isDemo { throw APIError(status: 403, message: DemoText.notSent) }
        if let transport {
            let headers = mergedLocalHeaders(path, query: query)
            do {
                return try await transport(LocalRequest(method: "PUT", path: path, query: query, body: data, headers: headers, timeout: timeout,
                                                        wifiOnly: wifiOnly, allowConstrained: allowConstrained))
            } catch var error as APIError {
                error.requestPath = path
                notifyIfIncompatible(error)
                throw error
            }
        }
        var (req, requestID) = prepareURLRequest("PUT", path, query: query, timeout: timeout, contentType: "application/octet-stream")
        req.keepOnWiFi(wifiOnly, allowConstrained: allowConstrained)
        let (body, response) = try await config.session(for: req, otherwise: session).upload(for: req, from: data, delegate: redirects)
        return try checked(body, response, requestID: requestID, path: path)
    }

    /// A bounded, staged attachment sent from disk. The fake transport reads it only in tests.
    @concurrent func uploadBytes(file: URL, path: String, query: [String: String], timeout: TimeInterval = 180,
                                 contentType: String = "application/octet-stream") async throws -> Data {
        if requestRoute != nil {
            let routed = try await preparedForRequest()
            return try await routed.uploadBytes(file: file, path: path, query: query, timeout: timeout, contentType: contentType)
        }
        let query = larkScoped(path, query)
        try Self.refuseReplayed(path, query)
        if config.isDemo { throw APIError(status: 403, message: DemoText.notSent) }
        if let transport {
            let headers = mergedLocalHeaders(path, query: query, extraHeaders: ["Content-Type": contentType])
            return try await transport(LocalRequest(method: "POST", path: path, query: query, body: Data(contentsOf: file),
                                                    headers: headers, timeout: timeout))
        }
        let (req, requestID) = prepareURLRequest("POST", path, query: query, timeout: timeout, contentType: contentType)
        let (data, response) = try await config.session(for: req, otherwise: session).upload(for: req, fromFile: file, delegate: redirects)
        return try checked(data, response, requestID: requestID, path: path)
    }

    nonisolated struct UploadedFile: Codable, Sendable {
        var path: String
        var name: String
        var size: Int64
    }

    /// Sends a file to the machine's temp directory (docs/protocol/protocol.md「Sending files」), streamed from disk; progress gets
    /// the bytes sent so far. Cancelling the task cancels the upload and the machine removes what it wrote.
    /// dest "terminal": a file pasted into a terminal, kept in Persona's own directory (docs/integrations/terminal.md section 18).
    /// dest "dir": into the folder `query` names (dir, cwd, conflict; docs/protocol/protocol.md "Changing files"), under its own name.
    @concurrent func upload(file: URL, name: String, machine: String, dest: String? = nil, query extra: [String: String] = [:],
                            progress: @escaping @Sendable (Int64) -> Void) async throws -> UploadedFile {
        if requestRoute != nil {
            let routed = try await preparedForRequest()
            return try await routed.upload(file: file, name: name, machine: machine, dest: dest, query: extra, progress: progress)
        }
        if config.isDemo { throw APIError(status: 403, message: DemoText.notSent) }
        let path = "/api/v1/machines/\(machine)/files"
        var query = extra.merging(["name": name]) { _, new in new }
        if let dest { query["dest"] = dest }
        if let transport { // unit tests (FakeHub): the whole file in one request
            let body = try Data(contentsOf: file)
            do {
                let out = try await transport(LocalRequest(method: "POST", path: path, query: query, body: body, headers: clientMetadata.headers))
                progress(Int64(body.count))
                return try JSON.decoder.decode(UploadedFile.self, from: out)
            } catch var error as APIError {
                error.requestPath = path
                notifyIfIncompatible(error)
                throw error
            }
        }
        let (req, requestID) = prepareURLRequest(
            "POST", path, query: query, timeout: 120,
            contentType: "application/octet-stream", includeRouting: false
        )
        let (data, resp) = try await config.session(for: req, otherwise: uncachedClientSession)
            .upload(for: req, fromFile: file, delegate: UploadProgress(progress, sameOriginOnly: sameOriginOnly))
        return try JSON.decoder.decode(UploadedFile.self, from: try checked(data, resp, requestID: requestID, path: path))
    }

    /// The file at `path` saved to `destination` (which must not exist), with the bytes so far and the total (-1: not
    /// known) as they arrive. It goes on from what an earlier try kept, tries again after a lost network, a timeout or a
    /// restarting hub (`DownloadRetry`), and fails only with the file whole and as large as the hub said (#37542,
    /// `ResumableDownload.swift`). A cancelled or interrupted download keeps its bytes for the next one.
    @concurrent func download(_ path: String, query: [String: String], to destination: URL,
                              progress: @escaping @Sendable (Int64, Int64) -> Void) async throws {
        let scoped = larkScoped(path, query)
        try Self.refuseReplayed(path, scoped)
        if transport != nil || config.isDemo {
            let data = try await request("GET", path, query: scoped)
            try Task.checkCancellation()
            try data.write(to: destination, options: .atomic)
            progress(Int64(data.count), Int64(data.count))
            return
        }
        let lease = DownloadParts.lease(.init(group: group, path: path, query: scoped))
        defer { lease.release() }
        var failures = 0
        var best = lease.resumePoint()?.received ?? 0
        while true {
            do {
                // The route again on every try: after a lost network the app may reach the hub another way.
                return try await preparedForRequest().downloadOnce(path, query: scoped, lease: lease, to: destination, progress: progress)
            } catch {
                if error.isCancellation || Task.isCancelled { throw error }
                guard DownloadRetry.retries(error) else {
                    lease.discard()
                    throw error
                }
                if error is DownloadRetry.Restart { best = 0 } // from the first byte again: what comes now is progress
                let kept = lease.resumePoint()
                failures = (kept?.received ?? 0) > best ? 1 : failures + 1
                best = max(best, kept?.received ?? 0)
                guard failures <= DownloadRetry.limit else {
                    throw kept.map { DownloadInterrupted(received: $0.received, total: $0.total) } ?? error
                }
                if !(error is DownloadRetry.Restart) { try await DownloadRetry.pause(after: failures, offline: error.isOffline) }
            }
        }
    }

    /// One request of `download`: the rest of the file after what the lease keeps.
    private func downloadOnce(_ path: String, query: [String: String], lease: DownloadParts.Lease, to destination: URL,
                              progress: @escaping @Sendable (Int64, Int64) -> Void) async throws {
        // The bytes as they are on the computer: a compressed answer has no length to show and no strong ETag to go
        // on from (the hub gzips text types).
        var extraHeaders = ["Accept-Encoding": "identity"]
        let kept = lease.resumePoint()
        if let kept {
            extraHeaders["Range"] = "bytes=\(kept.received)-"
            extraHeaders["If-Range"] = kept.etag
        }
        let (req, requestID) = prepareURLRequest("GET", path, query: query, timeout: 120, extraHeaders: extraHeaders)
        let attempt = DownloadAttempt(lease: lease, kept: kept, sameOriginOnly: sameOriginOnly, report: progress)
        switch await attempt.run(req, on: config.session(for: req, otherwise: uncachedClientSession)) {
        case .restart:
            lease.discard()
            throw DownloadRetry.Restart()
        case .refused(let body, let response):
            _ = try checked(body, response, requestID: requestID, path: path)
            throw APIError(status: (response as? HTTPURLResponse)?.statusCode ?? 0, message: String(localized: "The file didn't fully download. Try again."))
        case .failed(let error):
            throw error
        case .done(let received, let total):
            try Task.checkCancellation()
            if total >= 0, received != total { throw DownloadRetry.Short() }
            try lease.finish(to: destination)
            progress(received, received)
        }
    }

    /// How far an unfinished `download` of `path` got, nil when it kept nothing (or is running now).
    @concurrent func keptDownload(_ path: String, query: [String: String]) async -> DownloadParts.Kept? {
        DownloadParts.resumePoint(.init(group: group, path: path, query: larkScoped(path, query)))
    }

    /// Drops what an unfinished `download` of `path` kept: the user gave it up.
    @concurrent func forgetDownload(_ path: String, query: [String: String]) async {
        DownloadParts.discard(.init(group: group, path: path, query: larkScoped(path, query)))
    }

    func get<T: Decodable>(
        _ path: String,
        query: [String: String] = [:],
        repeated: [URLQueryItem] = [],
        timeout: TimeInterval = 30,
        extraHeaders: [String: String] = [:],
        as: T.Type = T.self
    ) async throws -> T {
        try JSON.decoder.decode(
            T.self,
            from: try await request("GET", path, query: query, repeated: repeated, timeout: timeout, extraHeaders: extraHeaders)
        )
    }

    /// `get` for answers big enough to show in a frame: `get` decodes on the caller's actor (the main one, for a view),
    /// this one off it.
    func getDecodedOffMain<T: Decodable & Sendable>(
        _ path: String,
        query: [String: String] = [:],
        timeout: TimeInterval = 30,
        extraHeaders: [String: String] = [:],
        priority: TaskPriority = .userInitiated,
        as: T.Type = T.self
    ) async throws -> T {
        let data = try await request("GET", path, query: query, timeout: timeout, extraHeaders: extraHeaders)
        return try await Self.decodeOffMain(T.self, from: data, priority: priority)
    }

    nonisolated static func decodeOffMain<T: Decodable & Sendable>(
        _ type: T.Type = T.self,
        from data: Data,
        priority: TaskPriority = .userInitiated
    ) async throws -> T {
        try await Task.detached(priority: priority) { try JSON.decoder.decode(T.self, from: data) }.value
    }

    func post<T: Decodable>(
        _ path: String,
        query: [String: String] = [:],
        body: (any Encodable)? = nil,
        timeout: TimeInterval = 30,
        opID: UUID? = nil,
        extraHeaders: [String: String] = [:],
        omitEmptyBody: Bool = false,
        as: T.Type = T.self
    ) async throws -> T {
        let payload: (any Encodable)? = omitEmptyBody ? body : (body ?? [String: String]())
        return try JSON.decoder.decode(
            T.self,
            from: try await request("POST", path, query: query, body: payload, timeout: timeout, opID: opID, extraHeaders: extraHeaders)
        )
    }

    @discardableResult
    func post(
        _ path: String,
        query: [String: String] = [:],
        body: (any Encodable)? = nil,
        timeout: TimeInterval = 30,
        opID: UUID? = nil,
        extraHeaders: [String: String] = [:]
    ) async throws -> Data {
        try await request("POST", path, query: query, body: body ?? [String: String](), timeout: timeout, opID: opID, extraHeaders: extraHeaders)
    }

    func put<T: Decodable>(
        _ path: String,
        query: [String: String] = [:],
        body: (any Encodable)? = nil,
        timeout: TimeInterval = 30,
        opID: UUID? = nil,
        extraHeaders: [String: String] = [:],
        as: T.Type = T.self
    ) async throws -> T {
        try JSON.decoder.decode(
            T.self,
            from: try await request("PUT", path, query: query, body: body, timeout: timeout, opID: opID, extraHeaders: extraHeaders)
        )
    }

    func patch<T: Decodable>(
        _ path: String,
        query: [String: String] = [:],
        body: (any Encodable)? = nil,
        timeout: TimeInterval = 30,
        opID: UUID? = nil,
        extraHeaders: [String: String] = [:],
        as: T.Type = T.self
    ) async throws -> T {
        try JSON.decoder.decode(
            T.self,
            from: try await request("PATCH", path, query: query, body: body, timeout: timeout, opID: opID, extraHeaders: extraHeaders)
        )
    }

    func delete<T: Decodable>(
        _ path: String,
        query: [String: String] = [:],
        repeated: [URLQueryItem] = [],
        body: (any Encodable)? = nil,
        timeout: TimeInterval = 30,
        opID: UUID? = nil,
        extraHeaders: [String: String] = [:],
        as: T.Type = T.self
    ) async throws -> T {
        try JSON.decoder.decode(
            T.self,
            from: try await request("DELETE", path, query: query, repeated: repeated, body: body, timeout: timeout, opID: opID, extraHeaders: extraHeaders)
        )
    }

    func delete(_ path: String, query: [String: String] = [:], timeout: TimeInterval = 30, opID: UUID? = nil) async throws {
        _ = try await request("DELETE", path, query: query, timeout: timeout, opID: opID)
    }

    // MARK: Endpoints

    func health() async throws -> Bool {
        struct H: Decodable { var ok: Bool }
        return try await get("/api/v1/health", as: H.self).ok
    }

    /// Which hub this is (`GET /api/v1/health`: `hub_id`, `hub_name`, and `center.hub_id` on a linked member, #19592).
    struct Identity: Decodable, Hashable, Sendable {
        struct Center: Decodable, Hashable, Sendable {
            var hubID: String?
            enum CodingKeys: String, CodingKey { case hubID = "hub_id" }
        }
        var hubID: String?
        var hubName: String?
        var center: Center?
        enum CodingKeys: String, CodingKey { case hubID = "hub_id", hubName = "hub_name", center }
    }
    func identity() async throws -> Identity { try await get("/api/v1/health", as: Identity.self) }

    /// The group on what the hub returned (docs/protocol/multi-hub.md).
    func stamp(_ list: [Machine]) -> [Machine] { group.isEmpty ? list : list.map { var m = $0; m.group = group; return m } }
    func stamp(_ list: [Session]) -> [Session] { group.isEmpty ? list : list.map { var s = $0; s.group = group; return s } }
    func stamp(_ list: [Interaction]) -> [Interaction] { group.isEmpty ? list : list.map { var i = $0; i.group = group; return i } }
    func stamp(_ s: Session) -> Session { var s = s; s.group = group; return s }
    func stamp(_ k: SessionKey) -> SessionKey { var k = k; k.group = group; return k }

    func sp(_ k: SessionKey) -> String { "/api/v1/sessions/\(k.machineID)/\(k.sessionID)" }
    static func enc(_ s: String) -> String { HubPath.segment(s) }

}

nonisolated struct AnyEncodable: Encodable {
    let value: any Encodable
    init(_ value: any Encodable) { self.value = value }
    func encode(to encoder: Encoder) throws { try value.encode(to: encoder) }
}

extension Error {
    /// A task or request that was cancelled (the screen went away, a newer load replaced it). iOS words it "Canceled";
    /// it is never something to show the user.
    nonisolated var isCancellation: Bool {
        if self is CancellationError { return true }
        if let u = self as? URLError, u.code == .cancelled { return true }
        let ns = self as NSError
        return ns.domain == NSURLErrorDomain && ns.code == NSURLErrorCancelled
    }

    /// A request that ran out of time: on the phone (URLError.timedOut) or behind the hub (a gateway timeout, a node
    /// call past its deadline). Not shown (2026-10-29 user request): the next poll, push or retry takes over.
    nonisolated var isTimeout: Bool {
        if let u = self as? URLError, u.code == .timedOut { return true }
        let ns = self as NSError
        if ns.domain == NSURLErrorDomain && ns.code == NSURLErrorTimedOut { return true }
        guard let api = self as? APIError else { return false }
        if api.code == "timeout" { return true }
        if api.businessMessage != nil { return false }
        if api.status == 504 { return true }
        if api.userMessage != nil { return false }
        return APIError.isTimeoutText(api.message)
    }

    /// A history read the node answered as gone, not a route-level or retryable failure.
    nonisolated var isHistoryNotFound: Bool {
        guard let api = self as? APIError else { return false }
        return api.status == 404 && api.code == "not_found"
    }

    /// The request never got an answer because the phone has no network or cannot reach the hub (it may still have
    /// arrived when the link broke midway: networkConnectionLost). The title already says Waiting for Network / Connecting….
    nonisolated var isOffline: Bool {
        let ns = self as NSError
        guard ns.domain == NSURLErrorDomain else { return false }
        return Self.offlineCodes.contains(ns.code)
    }

    nonisolated private static var offlineCodes: Set<Int> {
        [NSURLErrorNotConnectedToInternet, NSURLErrorNetworkConnectionLost, NSURLErrorCannotConnectToHost,
         NSURLErrorCannotFindHost, NSURLErrorDNSLookupFailed, NSURLErrorDataNotAllowed, NSURLErrorInternationalRoamingOff,
         NSURLErrorCallIsActive, NSURLErrorSecureConnectionFailed]
    }

    /// Nothing for the user to act on in a message: a cancellation, a timeout, or no network (2026-10-29: the title
    /// says it, a toast or a red line per failed request was noise).
    nonisolated var isQuiet: Bool { isCancellation || isTimeout || isOffline }

    /// The message to show, or nil for a cancellation, a timeout or no network.
    nonisolated var shown: String? { isQuiet ? nil : localizedDescription }

    /// Plain-language text for a Settings read or write failure. The hub's own `APIError` wording is kept when it
    /// has one; any other error (a lost connection, a decode failure) gets one short generic sentence, because its
    /// `localizedDescription` names technical domains such as `NSURLErrorDomain`. Callers that must stay silent on
    /// cancellation check `isCancellation` first.
    nonisolated var settingsFailureText: String {
        if let api = self as? APIError,
           let text = api.shown?.trimmingCharacters(in: .whitespacesAndNewlines), !text.isEmpty {
            return text
        }
        return String(localized: "Can't reach the hub")
    }
}

extension Date {
    /// nil for Go's zero time and other placeholder dates the hub sends for "never".
    nonisolated var realDate: Date? { timeIntervalSince1970 > 946_684_800 ? self : nil }
}

private nonisolated final class UploadProgress: HubOriginRedirects, @unchecked Sendable {
    let report: @Sendable (Int64) -> Void
    init(_ report: @escaping @Sendable (Int64) -> Void, sameOriginOnly: Bool) {
        self.report = report
        super.init(sameOriginOnly: sameOriginOnly)
    }
    func urlSession(_ session: URLSession, task: URLSessionTask, didSendBodyData bytesSent: Int64, totalBytesSent: Int64,
                    totalBytesExpectedToSend: Int64) {
        report(totalBytesSent)
    }
}
