#if os(iOS)
import Foundation
import Observation
import PersonaWire

/// In-app assistant notifications backed by `GET /api/v1/assistant/notifications`, live `assistant_notifications`
/// and `push_grading` WebSocket invalidations, `POST /api/v1/assistant/notifications/{id}/ack`, and (when
/// Low-Distraction Mode is enabled) today's hub-intercepted pushes from `GET /api/v1/push/intercepts`.
///
/// Pre-computes filtered lists and counts on every change (P4) and retains existing entries during reloads so the
/// unread badge never flickers between 0 and N.
@MainActor @Observable final class AssistantNotificationsStore {
    static let shared = AssistantNotificationsStore(deps: .live)

    enum LoadState: Equatable { case idle, loading, ready, unsupported, failed }

    private(set) var group: String?
    private(set) var state = LoadState.idle
    /// The hub's push grading switch as last read. The hub turns it on unless the owner saved off (#22449), so before it
    /// answers (and after a read without an answer) this is on, never a made-up off; 404 / 405 (a hub without it) is off.
    private(set) var lowDistractionEnabled = true
    private(set) var entries: [AssistantNotificationEntry] = []
    private(set) var unhandledEntries: [AssistantNotificationEntry] = []
    private(set) var handledEntries: [AssistantNotificationEntry] = []
    private(set) var unhandledCount = 0
    private(set) var handledCount = 0
    private(set) var busyIDs: Set<String> = []
    private(set) var isRefreshing = false
    private(set) var errorMessage: String?

    @ObservationIgnored private let deps: AssistantDeps
    @ObservationIgnored private let knownTodoIDs: @MainActor () -> Set<String>
    @ObservationIgnored private let now: () -> Date
    @ObservationIgnored private let calendar: Calendar
    @ObservationIgnored private var records: [AssistantNotification] = []
    @ObservationIgnored private var intercepts: [PushIntercept] = []
    @ObservationIgnored private var manager: String?
    @ObservationIgnored private var defaultManager: String?
    @ObservationIgnored private var defaultMachineID: String?
    @ObservationIgnored private var authority: APIClient?
    @ObservationIgnored private(set) var scope = 0
    @ObservationIgnored private var readID = 0
    @ObservationIgnored private var inFlight = false
    @ObservationIgnored private var pendingReload = false

    init(deps: AssistantDeps,
         knownTodoIDs: @escaping @MainActor () -> Set<String> = { Set(TasksStore.shared.todos.keys) },
         now: @escaping () -> Date = { .now },
         calendar: Calendar = .current) {
        self.deps = deps
        self.knownTodoIDs = knownTodoIDs
        self.now = now
        self.calendar = calendar
    }

    @discardableResult
    func configure(group: String?, manager: String? = nil, defaultManager: String? = nil,
                   defaultMachineID: String? = nil, reset: Bool = false) -> Bool {
        let clientManager = Self.clientManager(manager: manager, defaultManager: defaultManager)
        let next = currentClient(manager: clientManager)
        let resolvedDefault = !reset
            && group == self.group
            && self.manager == nil
            && manager != nil
            && manager == defaultManager
        let sameAuthority = next?.sameSettingsScope(as: authority) ?? (authority == nil)
        let changed = reset || group != self.group || (!resolvedDefault && manager != self.manager) || !sameAuthority
        let machineChanged = defaultMachineID != self.defaultMachineID
        self.defaultMachineID = defaultMachineID
        self.group = group
        self.manager = manager
        self.defaultManager = defaultManager
        authority = next
        if changed {
            scope += 1
            readID += 1
            inFlight = false
            pendingReload = false
            records = []
            intercepts = []
            lowDistractionEnabled = true // another hub's switch: its default until it answers
            busyIDs = []
            errorMessage = nil
            isRefreshing = false
            applyRecords()
            state = .idle
        } else if machineChanged, (!records.isEmpty || !intercepts.isEmpty) {
            applyRecords()
        }
        return changed
    }

    /// Refreshes when `assistant_notifications` arrives for the shown manager (or the default manager when omitted).
    func invalidate(manager: String?) {
        guard concerns(eventManager: manager) else { return }
        Task { await invalidateAndWait(manager: manager) }
    }

    func invalidateAndWait(manager: String?) async {
        guard concerns(eventManager: manager) else { return }
        if inFlight {
            pendingReload = true
            return
        }
        await load()
    }

    /// Reacts to `push_grading` WebSocket events and Settings › Notifications › Low-Distraction Mode toggles. Nil (an
    /// event without the switch) changes nothing here and reads the hub's switch again.
    func handlePushGradingChanged(enabled: Bool?) {
        Task { await handlePushGradingChangedAndWait(enabled: enabled) }
    }

    func handlePushGradingChangedAndWait(enabled: Bool?) async {
        if let enabled, lowDistractionEnabled != enabled {
            lowDistractionEnabled = enabled
            if !enabled {
                intercepts = []
                applyRecords()
            }
        }
        if inFlight {
            pendingReload = true
            return
        }
        await load()
    }

    /// Re-resolves typed to-do destinations once `TasksStore` finishes loading to-dos.
    func refreshDestinations() {
        guard lowDistractionEnabled, !intercepts.isEmpty else { return }
        applyRecords()
    }

    /// Keeps hub-only intercepted pushes (e.g. finished agents) fresh while Low-Distraction Mode is on and the
    /// assistant tab is visible, matching the previous `PushInterceptsModel` cadence without polling when off.
    func pollWhileLowDistraction() async {
        while !Task.isCancelled && lowDistractionEnabled {
            try? await Task.sleep(for: .seconds(30))
            guard !Task.isCancelled, lowDistractionEnabled else { break }
            await load()
        }
    }

    func refresh() {
        Task { await load() }
    }

    func load(limit: Int = 150) async {
        guard let api = scopedClient else { return }
        readID += 1
        let ticket = readID
        let owner = scope
        inFlight = true
        isRefreshing = true
        if entries.isEmpty && state == .idle { state = .loading }
        defer {
            if owner == scope, ticket == readID {
                inFlight = false
                isRefreshing = false
                if pendingReload {
                    pendingReload = false
                    Task { await self.load(limit: limit) }
                }
            }
        }

        async let notificationsResult: Result<AssistantNotificationsResponse, Error> = {
            do { return .success(try await api.assistantNotifications(limit: limit)) } catch { return .failure(error) }
        }()
        async let lnModeResult: Result<LnModeResponse, Error> = {
            do { return .success(try await api.pushLnMode()) } catch { return .failure(error) }
        }()

        let (notifRes, modeRes) = await (notificationsResult, lnModeResult)
        guard current(owner, api), ticket == readID else { return }

        var nextLnEnabled = lowDistractionEnabled
        switch modeRes {
        case .success(let mode):
            nextLnEnabled = mode.enabled
        case .failure(let error):
            if error is CancellationError { return }
            if isUnsupportedHub(error) { nextLnEnabled = false }
        }

        var nextIntercepts: [PushIntercept] = nextLnEnabled ? intercepts : []
        if nextLnEnabled {
            do {
                let response = try await api.pushIntercepts()
                guard current(owner, api), ticket == readID else { return }
                nextIntercepts = response.intercepts
            } catch is CancellationError {
                return
            } catch {
                guard current(owner, api), ticket == readID else { return }
                if isUnsupportedHub(error) {
                    nextLnEnabled = false
                    nextIntercepts = []
                }
                // Transient intercept read failure retains previous intercepts so the unread count does not flicker.
            }
        }

        lowDistractionEnabled = nextLnEnabled
        intercepts = nextIntercepts

        switch notifRes {
        case .success(let response):
            records = response.notifications
            applyRecords()
            errorMessage = nil
            state = .ready
        case .failure(let error):
            if error is CancellationError { return }
            if isUnsupportedHub(error) {
                records = []
                applyRecords()
                errorMessage = nil
                state = nextLnEnabled ? .ready : .unsupported
            } else {
                applyRecords()
                errorMessage = error.localizedDescription
                if state != .ready { state = .failed }
            }
        }
    }

    func setAck(id: String, handled: Bool) async {
        guard let api = scopedClient, !busyIDs.contains(id) else { return }
        guard let index = records.firstIndex(where: { $0.id == id }) else { return }
        let owner = scope
        let previous = records[index]
        let nextState = handled ? "handled" : "unhandled"
        busyIDs.insert(id)
        var optimistic = previous
        optimistic.ack = AssistantNotificationAck(state: nextState, at: handled ? Date.now.formatted(.iso8601) : nil)
        records[index] = optimistic
        applyRecords()
        defer {
            if owner == scope { busyIDs.remove(id) }
        }
        do {
            let response = try await api.ackAssistantNotification(id, state: nextState)
            guard current(owner, api) else { return }
            if let updated = response.notification, let currentIndex = records.firstIndex(where: { $0.id == id }) {
                records[currentIndex] = updated
                applyRecords()
            }
        } catch {
            guard current(owner, api) else { return }
            if let currentIndex = records.firstIndex(where: { $0.id == id }) {
                records[currentIndex] = previous
                applyRecords()
            }
            deps.toast(Toast(String(localized: "Couldn't update notification. [Notifications]"), style: .error))
        }
    }

    func entries(for filter: AssistantNotificationsFilter) -> [AssistantNotificationEntry] {
        switch filter {
        case .unhandled: unhandledEntries
        case .handled: handledEntries
        case .all: entries
        }
    }

    private func concerns(eventManager: String?) -> Bool {
        let shown = manager ?? defaultManager
        let target = eventManager ?? defaultManager
        return shown == target
    }

    private static func clientManager(manager: String?, defaultManager: String?) -> String? {
        guard let manager, !manager.isEmpty else { return nil }
        return manager == defaultManager ? nil : manager
    }

    private var scopedClient: APIClient? {
        let target = Self.clientManager(manager: manager, defaultManager: defaultManager)
        guard let current = currentClient(manager: target), current.sameSettingsScope(as: authority) else { return nil }
        return current
    }

    private func currentClient(manager: String?) -> APIClient? {
        guard let api = deps.api() else { return nil }
        return manager.map { api.manager($0) } ?? api
    }

    private func current(_ owner: Int, _ client: APIClient) -> Bool {
        let target = Self.clientManager(manager: manager, defaultManager: defaultManager)
        return owner == scope && client.sameSettingsScope(as: currentClient(manager: target))
    }

    private func isUnsupportedHub(_ error: Error) -> Bool {
        guard let apiError = error as? APIError else { return false }
        return apiError.status == 404 || apiError.status == 405
    }

    private func applyRecords() {
        let built = AssistantNotificationsLogic.merge(
            notifications: records,
            intercepts: intercepts,
            includeIntercepts: lowDistractionEnabled,
            now: now(),
            calendar: calendar,
            defaultMachineID: defaultMachineID,
            knownTodoIDs: knownTodoIDs(),
            shownManager: manager,
            defaultManager: defaultManager
        )
        let unhandled = built.filter { !$0.isHandled }
        let handled = built.filter(\.isHandled)
        if entries != built { entries = built }
        if unhandledEntries != unhandled { unhandledEntries = unhandled }
        if handledEntries != handled { handledEntries = handled }
        if unhandledCount != unhandled.count { unhandledCount = unhandled.count }
        if handledCount != handled.count { handledCount = handled.count }
    }
}

extension AppModel {
    func refreshAssistantNotifications(reset: Bool = false, force: Bool = true) {
        let store = AssistantNotificationsStore.shared
        guard let hub, !hub.isDemo else {
            store.configure(group: nil, reset: true)
            return
        }
        let roster = rosterAsked ? managerRoster : nil
        let ownerManager = roster?.owner(assistantManagerID) ?? assistantManagerID
        let machineID = assistantMachineID(nil)
        let changed = store.configure(
            group: hub.group,
            manager: ownerManager,
            defaultManager: roster?.defaultID,
            defaultMachineID: machineID.isEmpty ? nil : machineID,
            reset: reset
        )
        if changed || force { store.refresh() }
    }
}
#endif
