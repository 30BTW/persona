#if os(iOS)
import Observation
import PersonaWire
import WebKit

nonisolated struct WebBundleMessage: Decodable, Sendable {
    struct Request: Decodable, Sendable {
        enum Kind: String, Decodable { case query, action, copy }
        let kind: Kind
        let name, text: String?
        let seconds: Int?
        let params: ExtensionWebBundleValue?
        let payload: [String: String]?
    }

    let request: Request
    let gesture: Bool

    @concurrent static func decode(_ raw: String) async throws -> Self {
        guard raw.utf8.count <= WebBundleLimits.queryRequestBytesMost else { throw WebBundleError.tooLarge }
        return try JSON.decoder.decode(Self.self, from: Data(raw.utf8))
    }
}

/// One visible page owns the grant, the browser and all in-flight work.
/// Confirmation never outlives the instance whose action requested it.
@MainActor @Observable final class WebBundleSession {
    struct Confirmation: Identifiable {
        let id = UUID()
        let name: String
        let destructive: Bool
    }

    enum Phase: Equatable { case loading, consent, running, failed, standard(String) }
    let client: WebBundleClient
    private(set) var phase: Phase = .loading
    private(set) var status: WebBundleStatus?
    private(set) var confirmation: Confirmation?
    private(set) var web: WKWebView?
    var rendering = false
    @ObservationIgnored private var browser: WebBundleBrowser?
    @ObservationIgnored private var theme: HTMLThemeTokens
    @ObservationIgnored private var loading: Task<Void, Never>?
    @ObservationIgnored private var calls: [UUID: Task<Void, Never>] = [:]
    @ObservationIgnored private var decision: CheckedContinuation<Bool, Never>?
    @ObservationIgnored private weak var socket: LiveConnection?
    @ObservationIgnored private var observer: UUID?

    init(client: WebBundleClient, theme: HTMLThemeTokens, socket: LiveConnection? = nil) {
        self.client = client
        self.theme = theme
        self.socket = socket
    }

    func open(_ choice: WebBundleClient.Decision? = nil) {
        let previous = choice == nil ? nil : status
        close()
        phase = .loading
        observer = socket?.observeExtensionStream { [weak self] signal in
            switch signal {
            case .disconnected: self?.fail()
            case .bundle(let event): self?.receive(event)
            default: break
            }
        }
        loading = Task {
            do {
                let current = try await client.status(deciding: choice, on: previous)
                try Task.checkCancellation()
                status = current
                guard current.instance != nil else { phase = .consent; return }
                let snapshot = try await client.files(for: current)
                let rules = try await OfflineHTMLSandbox.bundle.rules()
                try Task.checkCancellation()
                let browser = WebBundleBrowser(snapshot: snapshot, session: self, theme: theme)
                self.browser = browser
                rendering = true
                web = browser.makeView(rules: rules)
                phase = .running
            } catch {
                if !Task.isCancelled { fail() }
            }
        }
    }

    func syncTheme(_ theme: HTMLThemeTokens) {
        self.theme = theme
        browser?.sync(theme)
    }

    func receive(_ event: ServerEvent) {
        switch event {
        case .webBundleRevoked(let grant, let manager):
            if status?.identity.manager == manager && status?.grant?.id == grant { fail() }
        case .extensionOperation(let operation, let manager):
            if operation.extensionID == client.route.owner, operation.kind == .uninstall, operation.state == .succeeded,
               manager == nil || manager == status?.identity.manager || manager == client.api.managerID { fail() }
        case .extensionInvalidate(let owner, let page):
            if owner == client.route.owner && (page == nil || page == client.route.page) { browser?.invalidate() }
        default: break
        }
    }

    func standardView() {
        guard let id = client.route.fallback, !id.isEmpty, id != client.route.page else { return }
        close()
        phase = .standard(id)
    }

    func fail() {
        close()
        phase = .failed
    }

    func close() {
        if let observer { socket?.removeExtensionStreamObserver(observer) }
        observer = nil
        loading?.cancel()
        loading = nil
        for call in calls.values { call.cancel() }
        calls.removeAll()
        if let confirmation { answer(confirmation, allow: false) }
        browser?.close()
        browser = nil
        web = nil
        rendering = false
        status = nil
    }

    func answer(_ prompt: Confirmation, allow: Bool) {
        guard prompt.id == confirmation?.id else { return }
        confirmation = nil
        decision?.resume(returning: allow)
        decision = nil
    }

    func handle(_ raw: String, reply: @escaping @MainActor (Any?, String?) -> Void) {
        // Bound outstanding calls to one server window of reads (32) plus actions (8).
        guard phase == .running, let status, let instance = status.instance, calls.count < 40 else {
            reply(nil, "denied")
            return
        }
        let id = UUID()
        calls[id] = Task {
            defer { calls[id] = nil }
            do {
                let message = try await WebBundleMessage.decode(raw)
                try Task.checkCancellation()
                let result = try await run(message, status: status, instance: instance)
                try Task.checkCancellation()
                reply(result, nil)
            } catch {
                reply(nil, "denied")
                if !Task.isCancelled, let error = error as? APIError, [403, 404, 409].contains(error.status),
                   error.code?.hasPrefix("web_bundle_") == true { fail() }
            }
        }
    }

    private func run(_ message: WebBundleMessage, status: WebBundleStatus, instance: WebBundleInstance) async throws -> String {
        let request = message.request
        switch request.kind {
        case .copy:
            guard message.gesture, let text = request.text, !text.isEmpty, text.utf16.count <= 4096 else {
                throw WebBundleError.denied
            }
            var options: [UIPasteboard.OptionsKey: Any] = [.localOnly: true]
            if let seconds = request.seconds {
                guard (5...300).contains(seconds) else { throw WebBundleError.denied }
                options[.expirationDate] = Date().addingTimeInterval(TimeInterval(seconds))
            }
            UIPasteboard.general.setItems([["public.utf8-plain-text": text]], options: options)
            return "true"
        case .query:
            guard status.tier == .privileged, let name = request.name, status.allowedQueries?.contains(name) == true else {
                throw WebBundleError.denied
            }
            return try await client.send(.init(instance: instance, params: request.params, confirmed: nil), name: name)
        case .action:
            guard message.gesture, let name = request.name else { throw WebBundleError.denied }
            let metadata = try status.action(name)
            let needsApproval = metadata.confirm == true || metadata.destructive == true
            if needsApproval {
                guard confirmation == nil else { throw WebBundleError.denied }
                let allowed = await withCheckedContinuation { continuation in
                    decision = continuation
                    confirmation = Confirmation(name: name, destructive: metadata.destructive == true)
                }
                guard allowed else { throw WebBundleError.denied }
            }
            try Task.checkCancellation()
            return try await client.send(.init(instance: instance, params: request.params, confirmed: needsApproval,
                                               payload: request.payload), name: name)
        }
    }
}
#endif
