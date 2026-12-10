import AppKit
import Dispatch
import Foundation
import LoomCore
import LoomUI
import PersonaMacKit
import PersonaMacLoom
import PersonaModuleAPI
import PersonaWire

/// Owns the paired hub, the event socket and every surface (main window, menu bar, island, notifications).
/// Screens are `.loom` files from the profile; a route without a native screen opens the hub's web page,
/// so a new web feature is reachable on day one and gets a native screen when someone writes one.
/// A pairing that failed, with the `Error.<code>` string key the setup screen shows.
struct PairFailure: Error {
    let code: String
}

@MainActor
final class AppController {
    let profile: PersonaProfile
    let settings = MacSettings()
    let store: HubAccountStore = KeychainHubAccountStore()
    private(set) var account: HubAccount?
    private(set) var client: HubClient?
    private let windowShell: NSWindow
    private var socket: HubSocket?
    private var memoryPressureSource: DispatchSourceMemoryPressure?
    private(set) var counts = CountsBook()
    private(set) var link: HubLink = .signedOut
    private(set) var sessions: [Value] = []
    private(set) var sessionTerminalPlacement: UIPlacementVisibility = .pinned

    private lazy var uiPlacements: UIPlacementReader = {
        let reader = UIPlacementReader(scope: .mac, region: ConversationHeaderPlacement.region)
        reader.onProjectionChanged = { [weak self] in
            guard let self else { return }
            let placement = ConversationHeaderPlacement.terminal.visibility(in: self.uiPlacements.projection, on: .mac)
            guard placement != self.sessionTerminalPlacement else { return }
            self.sessionTerminalPlacement = placement
            self.window.sessionTerminalChanged(placement.rawValue)
        }
        reader.onEditorChanged = { [weak self] in
            guard let self else { return }
            self.window.placementEditorChanged(self.placementEditorValue())
        }
        return reader
    }()

    lazy var window = MainWindow(controller: self, window: windowShell)
    lazy var statusMenu = StatusMenu(controller: self)
    lazy var island = IslandWindow(controller: self)
    lazy var notifier = Notifier(controller: self)
    lazy var dictation = DictationController(controller: self)

    /// Route names the sidebar and shortcuts use, and the web path for each.
    static let paths: [String: String] = [
        "persona": "/", "home": "/overview", "agent-list": "/agents", "todos": "/todos", "inbox": "/inbox",
        "machines": "/machines", "kb": "/kb", "starred": "/starred", "routines": "/routines", "settings": "/settings",
    ]

    init(profile: PersonaProfile, window: NSWindow) {
        self.profile = profile
        windowShell = window
        LoomHostProfile.current = profile.hostProfile
        account = store.load()
        if let account { client = HubClient(account: account) }
    }

    var strings: [String: String] { profile.strings(for: Locale.preferredLanguages) }

    func l10n(_ key: String, _ args: String...) -> String {
        var text = strings[key] ?? key
        for (i, arg) in args.enumerated() { text = text.replacingOccurrences(of: "{\(i)}", with: arg) }
        return text
    }

    func start() {
        settings.onChange = { [weak self] _ in self?.applySettings() }
        statusMenu.install()
        notifier.start()
        if account == nil { window.showSetup() } else { connect(); window.show(route: .persona) }
        applySettings()
        installMemoryPressureHandler()
    }

    private func installMemoryPressureHandler() {
        let source = DispatchSource.makeMemoryPressureSource(eventMask: [.warning, .critical], queue: .main)
        source.setEventHandler { [weak self] in
            Task { @MainActor in
                guard let self, !self.window.isVisible else { return }
                self.window.releaseHiddenScreen()
            }
        }
        source.resume()
        memoryPressureSource = source
    }

    // MARK: Hub

    private func connect() {
        let watched = socket?.watched // a new socket watches the open screen's session too
        socket?.stop()
        guard let client, let account else { return }
        let socket = HubSocket(client: client, pin: account.pin)
        socket.onLink = { [weak self] state in self?.linkChanged(state) }
        socket.onEvent = { [weak self] event in self?.received(event) }
        self.socket = socket
        if let watched { socket.watch(machineID: watched.machineID, sessionID: watched.sessionID) }
        socket.start()
        refreshSessions()
    }

    /// The open screen's session, whose live items the socket subscribes to (`hub.watch`); one at a time.
    func watchSession(machineID: String, sessionID: String) {
        socket?.watch(machineID: machineID, sessionID: sessionID)
    }

    /// A screen is going away: stop watching its session.
    func unwatchSession() { socket?.unwatch() }

    private func linkChanged(_ state: HubLink) {
        link = state
        window.linkChanged(state.name)
    }

    private func received(_ event: HubEvent) {
        switch event.type {
        case "hello":
            if let client, let hello = try? JSON.decoder.decode(UIPlacementHello.self, from: event.json) {
                uiPlacements.hello(hello, write: { try await client.placements($0) }) { try await client.placements() }
            }
        case UIPlacementHello.invalidationType:
            if let change = try? JSON.decoder.decode(UIPlacementInvalidation.self, from: event.json) {
                uiPlacements.invalidate(change)
            }
            return
        default: break
        }
        if event.type == "counts", counts.take(event: event.json) { countsChanged() }
        if event.type == "sessions" || event.type == "session" { refreshSessions() }
        if event.type == "interaction" || event.type == "interactions" { notifier.interactionEvent(event.json) }
        let payload = (try? ValueJSON.value(data: event.json)) ?? .null
        window.deliver(type: event.type, event: payload)
        island.deliver(type: event.type, event: payload)
    }

    func refreshSessions() {
        guard let client else { return }
        Task { @MainActor in
            guard let data = try? await client.get("/api/v1/sessions"),
                  case let .record(r) = (try? ValueJSON.value(data: data)) ?? .null else { return }
            sessions = r["sessions"]?.asList ?? []
            countsChanged()
        }
    }

    private func state(of session: Value) -> String {
        guard case let .record(r) = session else { return "" }
        return r["state"]?.asString ?? ""
    }

    private func countsChanged() {
        let live = sessions.filter { if case let .record(r) = $0 { return r["deleted"]?.isTruthy != true } else { return false } }
        let needsYou = max(counts.needsYou, live.filter { state(of: $0) == "needs_you" }.count)
        let model = IslandModel.make(needsYou: needsYou,
                                     working: live.filter { state(of: $0) == "working" }.count,
                                     unread: live.filter { state(of: $0) == "unread" }.count)
        NSApp.dockTile.badgeLabel = model.badge > 0 ? "\(model.badge)" : nil
        statusMenu.update(model: model, sessions: live)
        island.update(model: model, sessions: live.filter { state(of: $0) == "needs_you" || state(of: $0) == "working" })
        window.needsYouChanged(needsYou)
    }

    func hubSaidUnauthorized() {
        socket?.stop()
        uiPlacements.reset()
        window.showSetup()
    }

    // MARK: Pairing

    func pair(_ raw: String) async -> Result<String, PairFailure> {
        let link: PairLink
        switch PairLink.parse(raw) {
        case let .success(parsed): link = parsed
        case let .failure(failure): return .failure(PairFailure(code: failure.code))
        }
        do {
            let account = try await Pairing(store: store).pair(link)
            uiPlacements.reset()
            self.account = account
            client = HubClient(account: account)
            connect()
            window.show(route: .persona)
            return .success(account.url.host ?? account.url.absoluteString)
        } catch let error as HubError {
            return .failure(PairFailure(code: profile.errorCode(error.code)))
        } catch {
            return .failure(PairFailure(code: "unreachable"))
        }
    }

    func signOut() async {
        socket?.stop()
        socket = nil
        uiPlacements.reset()
        await Pairing(store: store).signOut()
        account = nil
        client = nil
        sessions = []
        counts = CountsBook()
        countsChanged()
        window.showSetup()
    }

    func settingsValue() -> Value {
        settings.value(hub: account?.url.absoluteString ?? "", device: account?.deviceName ?? Host.current().localizedName ?? "Mac")
    }

    func placementEditorValue() -> Value {
        let terminal = ConversationHeaderPlacement.terminal
        let editor = uiPlacements.editor(for: terminal.id)
        return .record([
            "status": .string(editor.status.rawValue),
            "visibility": .string((editor.visibility ?? terminal.defaultVisibility(on: .mac)).rawValue),
            "hasOverride": .bool(editor.hasOverride),
            "canRetry": .bool(editor.canRetry),
            "feedback": .string(editor.feedback?.rawValue ?? ""),
        ])
    }

    func editTerminalPlacement(_ choice: String) async {
        let terminal = ConversationHeaderPlacement.terminal
        switch choice {
        case "retry": uiPlacements.retry()
        case "restore": await uiPlacements.edit(.restoreDefault, entry: terminal.id)
        default: await uiPlacements.edit(.setVisibility(UIPlacementVisibility(rawValue: choice)), entry: terminal.id)
        }
    }

    private func applySettings() {
        island.setEnabled(settings.island)
        notifier.enabled = settings.notifications
        dictation.apply(settings)
    }

    // MARK: Navigation

    func navigate(routeName: String) {
        open(path: Self.paths[routeName] ?? "/")
    }

    func open(path raw: String) {
        let parts = raw.split(separator: "?", maxSplits: 1).map(String.init)
        let route = AppRoute.parse(path: parts.first ?? "/", query: parts.count > 1 ? parts[1] : "")
        if account == nil { window.showSetup(); return }
        if route.opensNatively(screens: Set(profile.screens)) {
            window.show(route: route)
        } else {
            openWeb(path: raw)
        }
    }

    func openWeb(path: String) {
        guard path.hasPrefix("/"), !path.hasPrefix("//"), let url = account?.webURL(route: path) else { return }
        NSWorkspace.shared.open(url)
    }

    func handle(url: URL) {
        if url.host?.lowercased() == "pair" {
            window.show()
            window.showSetup(link: url.absoluteString)
        } else if let route = AppRoute.deepLink(url) {
            window.show()
            open(path: route.path)
        }
    }

    func perform(_ action: AppAction) {
        switch action {
        case .newChat: open(path: "/persona/new")
        case .search: window.focusSearch()
        case .refresh: window.reload()
        case .toggleSidebar: window.toggleSidebar()
        case .openInBrowser: openWeb(path: window.currentRoute.path)
        case .signOut: Task { await signOut() }
        case .showMainWindow: window.show()
        }
    }

    func perform(_ shortcut: Shortcut) {
        switch shortcut.target {
        case let .route(name): window.show(); navigate(routeName: name)
        case let .action(action): perform(action)
        }
    }
}
