import Foundation
import Observation
import PersonaWire
import SwiftUI

/// One account and socket lifetime. The roster or the first default GET identifies the owner of unstamped
/// totals. Keep early named pushes separate until then, even if the roster and the GET are still in flight.
@Observable
final class AssistantSidebarTotals {
    private var counts: [String: Int] = [:]
    private var confirmedDefault: String?
    @ObservationIgnored private var versions: [String: Int] = [:]
    @ObservationIgnored private var lastDefaultRead = 0

    func count(manager: String?, defaultID: String?) -> Int? {
        counts[manager ?? defaultID ?? confirmedDefault ?? ""]
    }

    func push(_ count: Int, manager: String?, defaultID: String?, sequence: Int) {
        let owner = manager?.isEmpty == false ? manager : nil
        store(count, for: owner ?? defaultID ?? confirmedDefault ?? "", sequence: sequence)
    }

    func snapshot(_ sidebar: APIClient.AssistantState.Sidebar?, from reply: String?, requested: String?,
                  defaultID: String?, sequence: Int) {
        let owner = reply.flatMap { $0.isEmpty ? nil : $0 }
        if let expected = requested ?? defaultID, let owner, expected != owner { return }
        if requested == nil {
            guard sequence >= lastDefaultRead else { return }
            lastDefaultRead = sequence
            if let id = defaultID ?? owner { identifyDefault(id) }
        }
        store(sidebar?.unarchivedChatCount, for: requested ?? confirmedDefault ?? "", sequence: sequence)
    }

    /// A default push can precede both the roster and the first snapshot.
    func identifyDefault(_ id: String) {
        if confirmedDefault != id { confirmedDefault = id }
        if let version = versions.removeValue(forKey: "") {
            store(counts.removeValue(forKey: ""), for: id, sequence: version)
        }
    }

    private func store(_ count: Int?, for owner: String, sequence: Int) {
        guard sequence >= versions[owner, default: 0] else { return }
        // A repeated number and a newer snapshot with an omitted field both fence older responses.
        versions[owner] = sequence
        if counts[owner] != count { counts[owner] = count }
    }
}

/// Assistant configuration, narrow observation flags, conversation pins/groups optimistic state, direction tree,
/// readiness, hub/manager switch lifecycle, badge counting, and scope tracking extracted from `AppModel`.
@MainActor @Observable
final class AssistantDomainStore {
    /// The Persona conversations (`assistantConversations`, `archivedConversations`).
    var assistantLists = AssistantLists([], group: "")

    /// Unobserved mirror of `assistantConfig` for `AppModel.protectedSessionKeys()` so cell eviction never subscribes
    /// row views to `assistantConfig` (P5).
    @ObservationIgnored private(set) var assistantConfigNow: APIClient.AssistantState?

    var assistantConfig: APIClient.AssistantState? {
        didSet {
            assistantConfigNow = assistantConfig
            let nextHighlights = assistantConfig?.agentsHighlights == true
            if agentsHighlightsEnabled != nextHighlights {
                let was = agentsHighlightsEnabled
                agentsHighlightsEnabled = nextHighlights
                if was && !nextHighlights && assistantConfig != nil {
                    UserDefaults.standard.setPref(false, for: .agentHighlightsSelected)
                }
            }
            let nextDensity = VisualAnswersDensity.parse(assistantConfig?.visualAnswersDensity)
            if visualAnswersDensity != nextDensity { visualAnswersDensity = nextDensity }
            let nextIntelligentUI = assistantConfig?.intelligentUIV1 == true
            if intelligentUIV1Enabled != nextIntelligentUI { intelligentUIV1Enabled = nextIntelligentUI }
            syncNarrowAssistantConfigProperties(scope: currentScopeProvider())
            syncConfiguredConversationAssistant()
            DeviceFeatureChannel.record(assistantConfig?.featureDecisions)
            onAssistantConfigDidChange?(oldValue, assistantConfig)
        }
    }

    /// Narrow switch read by `AgentsList` so unrelated `assistantConfig` refreshes do not redraw the Agents list (P5).
    var agentsHighlightsEnabled = false
    /// Narrow visual card density read by assistant cards (`auto` | `compact` | `text_only`, P5).
    var visualAnswersDensity: VisualAnswersDensity = .auto
    /// Narrow Phase 1 seamless HTML container Lab flag (`intelligent_ui_v1`, P5).
    var intelligentUIV1Enabled = false
    /// Narrow effective leader conversation IDs (excluding main) synced from `assistantConfig` and `conversationPinsPending` (P5).
    var assistantLeaderIDs: Set<String> = []
    /// Narrow flag synced from `assistantConfig?.foldRoutineRelayReplies` so chat/speech views avoid coarse observation (P5).
    var foldRoutineRelayReplies = false
    /// Narrow flag synced from `assistantConfig?.mainBackgroundToNotifications` so chat/speech views avoid coarse observation (P5).
    var mainBackgroundToNotifications = false
    /// Narrow hub-acknowledged leader list (excluding main) backing `savedAssistantLeaders` / `assistantLeaders` without observing `assistantConfig` (P5).
    var savedAssistantLeadersCache: [String] = []
    /// Narrow main conversation session ID synced from `assistantConfig?.main` (P5).
    var assistantMainID: String?
    /// Each configured conversation's `assistant` flag by session id, synced from `assistantConfig?.conversations` so
    /// `isBackgroundFoldConversation` (read from `ChatView.body` on every scroll frame) looks it up instead of scanning
    /// the list. The first entry for an id wins, as `first(where:)` did. Observed: a change still redraws the chat.
    private(set) var configuredConversationAssistant: [String: Bool] = [:]
    /// The leader set `leaderSet(in:)` built last and the inputs it was built from: the chat reads it on every frame,
    /// and those inputs change only when the directions do.
    @ObservationIgnored private var leaderSetMemo: (key: LeaderSetKey, set: Set<String>)?
    /// Confirmed by the current assistant; a cached snapshot does not start role requests.
    var collaborationRolesManager: String?
    var collaborationRolesEnabled: Bool { collaborationRolesManager != nil }
    /// Per-manager pending optimistic state for ordinary conversation pins, direction-to-pin conversions (#31269),
    /// and unified pin ↔ sidebar tag group transitions (#45539).
    var conversationPinsPending = ConversationPinsPending() {
        didSet { syncAssistantLeaderIDs(scope: currentScopeProvider()) }
    }
    /// Per-manager pending optimistic state for sidebar conversation groups and per-chat tag overrides (#45539).
    var conversationGroupsPending = ConversationGroupsPending()
    /// Bumped when `assistant_settings` arrives for the shown assistant so open settings pages (such as Labs) reload.
    var assistantSettingsRevision = 0
    /// Moves on each `assistant_watches` push from the hub-level group's hub (#21594).
    var assistantWatchesEvent = AssistantWatchesEvent()
    /// Bumped on hub changes relevant to `GET /api/v1/agents/highlights` while Highlights is enabled.
    var highlightsInvalidationRevision = 0
    /// GET /api/v1/assistant failed while no settings are held (#4200).
    var assistantConfigLoadFailed = false
    /// The directions' names by leader conversation id (`GET /api/v1/assistant/leaders`).
    var directionNames: [String: String] = [:] {
        didSet {
            if oldValue != directionNames { onDirectionNamesDidChange?() }
        }
    }
    /// Outside reporting directions by opaque direction id (#8236).
    var outsideDirections: [String: DirectionTree.Direction] = [:]
    /// The hub's direction tree (#4352, `GET /api/v1/assistant/directions/tree`).
    var directionTree: DirectionTree?
    /// Bumped whenever another page hands the user to a Persona conversation (`askPersona`).
    var assistantReveal = 0
    /// Bumped when the current assistant really changes.
    var assistantSwitches = 0
    /// The manager of a conversation opened as another assistant's while the app hasn't listed it yet.
    var assistantItemManagers: [SessionKey: String] = [:]
    /// The tab badges are published only when their numbers or availability change.
    var badges = TabBadges()
    /// The agents waiting for the user at each assistant of each hub group, by group then manager id.
    var assistantWaitingByGroup: [String: [String: Int]] = [:]
    /// Observed because the launcher cache is intentionally not observed: a fresh answer must redraw the composer's title.
    var assistantLauncherRevision = 0
    /// Only a settings snapshot should start another picker request.
    var assistantLauncherRequestRevision = 0

    // MARK: Unobserved assistant-domain state & caches

    @ObservationIgnored var assistantSettingsReadSequence = 0
    @ObservationIgnored var collaborationRolesAppliedSequence = 0
    @ObservationIgnored var assistantRoleSnapshotSequence = 0
    @ObservationIgnored var assistantRoleSnapshotApplied = 0
    @ObservationIgnored var assistantPageGeneration = 0
    @ObservationIgnored var directionsReadFor: Set<String> = []
    @ObservationIgnored var outsideDirectionFallback: [String: DirectionTree.Direction] = [:]
    @ObservationIgnored var extensionPlacesReading = false
    @ObservationIgnored var pendingExtensionPlaces: ExtensionSlots.Source?
    @ObservationIgnored var directionTreeAsk = 0
    @ObservationIgnored var directionTreeLanded = 0
    /// The tree's reads after a push or a hello, by hub and manager (`directionTreeChanged`).
    @ObservationIgnored var directionTreeReads: [String: ReadCoalescer] = [:]
    @ObservationIgnored var assistantRetryInFlight: Task<Void, Never>?
    @ObservationIgnored var assistantNewChat = 0
    /// Each group's default manager's Persona settings, kept for when its page shows again.
    @ObservationIgnored var assistantByGroup: [String: APIClient.AssistantState] = [:]
    /// The Persona settings each other manager's page read in this run (`managerKey`).
    @ObservationIgnored var assistantByManager: [String: APIClient.AssistantState] = [:]
    /// The groups whose default manager's settings were read in this run while another assistant was current.
    @ObservationIgnored var defaultAssistantReads: Set<String> = []
    @ObservationIgnored var warmed: (launcher: String?, manager: String?, at: Date)?
    /// What the main conversation still needs (`AssistantReadinessModel`): the cards over the composer, the send button.
    @ObservationIgnored let readiness = AssistantReadinessModel()
    @ObservationIgnored var watchingMutes = false
    @ObservationIgnored var appliedQuiet = QuietTasks()
    @ObservationIgnored var needsYou: (group: String, rows: [Session])?
    @ObservationIgnored var needsYouRead: Task<Void, Never>?
    @ObservationIgnored var needsYouStale = false
    @ObservationIgnored var followedScope: AssistantScope?
    @ObservationIgnored var lastAssistantLauncherSignature: AppModel.AssistantLauncherSignature?
    @ObservationIgnored var lastAssistantLauncherInvalidation: Date?
    @ObservationIgnored var assistantLauncherCache: [AppModel.AssistantLauncherScope: APIClient.LaunchersResponse] = [:] {
        didSet {
            if assistantLauncherCache.isEmpty {
                assistantLauncherCachedAt = [:]
                assistantLauncherModelCache = [:]
                assistantLauncherModelDrops += 1
            }
        }
    }
    /// Each launcher's model list for the main chat's top bar (`assistantLauncherModelOptions`), dropped with
    /// `assistantLauncherCache`.
    @ObservationIgnored var assistantLauncherModelCache: [AppModel.AssistantLauncherModelsKey: (at: Date, options: [AgentModelOption])] = [:]
    /// Bumped whenever those copies are dropped: a read begun before answers from before the drop.
    @ObservationIgnored var assistantLauncherModelDrops = 0
    /// The read of each launcher's models under way, and the drop it began after: callers meanwhile share it.
    @ObservationIgnored var assistantLauncherModelReads: [AppModel.AssistantLauncherModelsKey: (drops: Int, revision: Int, read: Task<[AgentModelOption], any Error>)] = [:]
    @ObservationIgnored var assistantLauncherCachedAt: [AppModel.AssistantLauncherScope: Date] = [:]
    @ObservationIgnored var assistantLauncherClock: () -> Date = Date.init
    @ObservationIgnored var assistantLauncherReads: [AppModel.AssistantLauncherScope: Int] = [:]
    @ObservationIgnored var assistantLauncherReadID = 0
    @ObservationIgnored let assistantStarterCache = AssistantStarterCache()

    /// Wired by `AppModel` so `assistantConfig` and `conversationPinsPending` read the active conversation-order scope.
    @ObservationIgnored var currentScopeProvider: () -> String = { "" }
    /// Wired by `AppModel` for cross-domain reactions when `assistantConfig` changes.
    @ObservationIgnored var onAssistantConfigDidChange: ((_ oldValue: APIClient.AssistantState?, _ newValue: APIClient.AssistantState?) -> Void)?
    /// Wired by `AppModel` to schedule widget refreshes when `directionNames` changes.
    @ObservationIgnored var onDirectionNamesDidChange: (() -> Void)?

    // MARK: Pure & domain helpers

    /// Whether this device writes its time zone to the hub: when it differs, and the user did not pick one by hand (#1855).
    nonisolated static func syncsZone(_ st: APIClient.AssistantState, device zone: String) -> Bool {
        st.timezonePicked != true && !zone.isEmpty && st.timezone != zone
    }

    /// Whether an assistant snapshot must wake the launcher's readers.
    nonisolated static func shouldInvalidateAssistantLaunchers(signature: AppModel.AssistantLauncherSignature,
                                                               lastSignature: AppModel.AssistantLauncherSignature?,
                                                               lastInvalidation: Date?, hasCachedLaunchers: Bool,
                                                               now: Date) -> Bool {
        guard hasCachedLaunchers, lastSignature == signature, let lastInvalidation else { return true }
        return now.timeIntervalSince(lastInvalidation) >= AppModel.assistantLauncherRecheckInterval
    }

    nonisolated static func shouldRefreshAfterPinError(_ error: Error) -> Bool {
        guard let apiError = error as? APIError else { return false }
        return apiError.status == 409 || apiError.status == 410 || apiError.status == 404
    }

    static func followingMainRoute(current: SessionKey?, previous: SessionKey?, updated: SessionKey?,
                                   mainID: String? = nil) -> SessionKey? {
        guard let mainID, !mainID.isEmpty, let current, let updated, current != updated else { return current }
        let currentlyMain: Bool
        if let previous, previous.sessionID == current.sessionID { currentlyMain = true }
        else if previous == nil, current.sessionID == mainID { currentlyMain = true }
        else { currentlyMain = false }
        return currentlyMain ? updated : current
    }

    nonisolated static func assistantSettingsConcerns(eventManager: String?, shownManager: String?,
                                                      defaultManager: String?, loadedManager: String?) -> Bool {
        let event = eventManager?.isEmpty == false ? eventManager : nil
        guard let event else { return shownManager?.isEmpty != false }
        if let shown = shownManager, !shown.isEmpty { return event == shown }
        if let loaded = loadedManager, !loaded.isEmpty { return event == loaded }
        if let defaultID = defaultManager, !defaultID.isEmpty { return event == defaultID }
        return true
    }

    nonisolated static func backgroundFolded(placement: Bool?, assistant: Bool?) -> Bool {
        placement ?? assistant ?? true
    }

    /// Keeps narrow stored assistant properties in sync with `assistantConfig` without invalidating observers when
    /// unrelated config fields change (P5).
    func syncNarrowAssistantConfigProperties(scope: String) {
        let nextMainID = assistantConfig?.main
        if assistantMainID != nextMainID { assistantMainID = nextMainID }
        let nextSavedLeaders = (assistantConfig?.leaders ?? []).filter { !$0.isEmpty && $0 != nextMainID }
        if savedAssistantLeadersCache != nextSavedLeaders { savedAssistantLeadersCache = nextSavedLeaders }
        syncAssistantLeaderIDs(scope: scope)
        let nextFoldRelay = assistantConfig?.foldRoutineRelayReplies == true
        if foldRoutineRelayReplies != nextFoldRelay { foldRoutineRelayReplies = nextFoldRelay }
        let nextMainBgToNotifications = assistantConfig?.mainBackgroundToNotifications == true
        if mainBackgroundToNotifications != nextMainBgToNotifications {
            mainBackgroundToNotifications = nextMainBgToNotifications
        }
    }

    func syncAssistantLeaderIDs(scope: String) {
        let nextIDs = Set(conversationPinsPending.effectiveLeaders(savedAssistantLeadersCache, in: scope))
        if assistantLeaderIDs != nextIDs { assistantLeaderIDs = nextIDs }
    }

    var savedAssistantLeaders: [String] {
        savedAssistantLeadersCache
    }

    func syncConfiguredConversationAssistant() {
        var next: [String: Bool] = [:]
        for conversation in assistantConfig?.conversations ?? [] where next[conversation.sessionID] == nil {
            next[conversation.sessionID] = conversation.assistant
        }
        if configuredConversationAssistant != next { configuredConversationAssistant = next }
    }

    /// What `assistantLeaders(in:)` returns depends on: the saved leaders, a pending reorder in the scope, the pending
    /// pin changes and the main conversation.
    struct LeaderSetKey: Equatable {
        var scope: String
        var saved: [String]
        var pendingOrder: [String]?
        var pins: ConversationPinsPending
        var main: String?
    }

    /// `Set(assistantLeaders(in: scope))`, built again only when one of its inputs changes. Reads the same observed
    /// properties `assistantLeaders(in:)` does, so a view calling it from `body` still redraws when the leaders change.
    func leaderSet(in scope: String) -> Set<String> {
        let pending = LeaderOrderArrange.shared.pending
        let key = LeaderSetKey(scope: scope, saved: savedAssistantLeadersCache,
                               pendingOrder: pending?.scope == scope ? pending?.order : nil,
                               pins: conversationPinsPending, main: assistantMainID)
        if let memo = leaderSetMemo, memo.key == key { return memo.set }
        let set = Set(assistantLeaders(in: scope))
        leaderSetMemo = (key, set)
        #if DEBUG
        leaderSetBuildsForTests &+= 1
        #endif
        return set
    }
    #if DEBUG
    /// How many times `leaderSet(in:)` built its set (tests).
    @ObservationIgnored private(set) var leaderSetBuildsForTests = 0
    #endif

    /// The conversation's own `assistant` flag: the live session's, then the configured conversation's, then whether
    /// it is the main conversation or a direction.
    private func foldAssistantFlag(_ key: SessionKey, main: String?, leaders: Set<String>, in model: AppModel) -> Bool {
        if let live = model.session(key)?.assistant { return live }
        if let configured = configuredConversationAssistant[key.sessionID] { return configured }
        return (main.map { !$0.isEmpty && key.sessionID == $0 } ?? false) || leaders.contains(key.sessionID)
    }

    func assistantLeaders(in scope: String) -> [String] {
        let saved = savedAssistantLeadersCache
        let pendingReorder = LeaderOrderArrange.shared.pending?.scope == scope
        let ordered = pendingReorder ? LeaderOrderArrange.shared.shown(in: scope, saved: saved) : saved
        let effective = conversationPinsPending.effectiveLeaders(ordered, in: scope)
        guard pendingReorder else { return effective }
        let main = assistantMainID
        return effective.filter { !$0.isEmpty && $0 != main }
    }

    var conversationPinsSupported: Bool { assistantConfig?.conversationPinsSupported == true }

    var conversationPinsOrthogonal: Bool {
        assistantConfig?.conversationPinsSupported == true && assistantConfig?.conversationPinsOrthogonal == true
    }

    var savedPinnedConversations: [APIClient.AssistantState.ConversationPin] {
        guard conversationPinsSupported else { return [] }
        let main = assistantConfig?.main
        let background = assistantConfig?.backgroundSupervisor
        let leaders = conversationPinsOrthogonal ? Set<String>() : Set(savedAssistantLeaders)
        var seen = Set<String>()
        return (assistantConfig?.pinnedConversations ?? []).filter { pin in
            let id = pin.conversationId
            return !id.isEmpty && id != main && id != background && !leaders.contains(id) && seen.insert(id).inserted
        }
    }

    func pinnedConversations(in scope: String) -> [APIClient.AssistantState.ConversationPin] {
        guard conversationPinsSupported else { return [] }
        var excluded = conversationPinsOrthogonal ? Set<String>() : assistantLeaderIDs
        if let main = assistantConfig?.main, !main.isEmpty { excluded.insert(main) }
        if let background = assistantConfig?.backgroundSupervisor, !background.isEmpty { excluded.insert(background) }
        return conversationPinsPending.effectivePins(savedPinnedConversations, in: scope, excluding: excluded)
    }

    func isConversationPinned(_ id: String, in scope: String) -> Bool {
        !id.isEmpty && pinnedConversations(in: scope).contains { $0.conversationId == id }
    }

    func isConversationPinPending(_ id: String, in scope: String) -> Bool {
        !id.isEmpty && conversationPinsPending.isPending(id, in: scope)
    }

    func resolvedPinMachineID(for id: String, override machineID: String? = nil) -> String {
        if let machineID, !machineID.isEmpty { return machineID }
        if let rowMachine = assistantConfig?.conversations.first(where: { $0.sessionID == id })?.machineID,
           !rowMachine.isEmpty {
            return rowMachine
        }
        return assistantConfig?.machineID ?? ""
    }

    var conversationGroupsEditable: Bool { assistantConfig?.conversationGroupsConditional == true }

    func sidebarConversationGroups(in scope: String) -> [ConversationGroup] {
        let saved = assistantConfig?.sidebarGroups ?? []
        return conversationGroupsPending.effectiveGroups(saved, in: scope)
    }

    func isConversationGroupWritePending(in scope: String) -> Bool {
        conversationGroupsPending.isPending(in: scope)
    }

    func sidebarGroupTag(for session: Session, in scope: String) -> String? {
        guard session.archived != true, session.deleted != true, !isConversationPinned(session.sessionID, in: scope) else { return nil }
        let tags = conversationGroupsPending.effectiveTags(session.tags, for: session.sessionID, in: scope)
        return ConversationGroups.groupOf(tags, in: sidebarConversationGroups(in: scope))
    }

    var recentTaskChats: Bool { assistantConfig?.recentTaskChats ?? false }

    func isBackgroundSupervisor(_ id: String) -> Bool { assistantConfig?.isBackgroundSupervisor(id) ?? false }

    func beginAssistantSettingsRead() -> Int {
        assistantSettingsReadSequence &+= 1
        return assistantSettingsReadSequence
    }

    // MARK: AppModel-coordinated assistant domain operations

    func assistantConversations(in model: AppModel) -> [Session] {
        let open = assistantLists(for: model.hub?.group ?? "", in: model).open
        return conversationGroupsPending.effectiveSessions(open, in: model.conversationOrderScope)
    }

    func assistantLists(for group: String, in model: AppModel) -> AssistantLists {
        let shown = group == model.hub?.group ? model.assistantShown : nil
        return assistantLists.group == group && assistantLists.shown == shown ? assistantLists : AssistantLists(model.allSessions, group: group, shown: shown)
    }

    func showsHealthDestination(probe: HealthExtensionHomeProbe, slots: ExtensionSlots, in model: AppModel) -> Bool {
        Modules.registry.shellPage(id: SidebarRoute.healthPage) != nil
            || !assistantLists(for: model.hub?.group ?? "", in: model).health.isEmpty
            || hasDefaultHealthExtensionHome(probe: probe, slots: slots, in: model)
    }

    func hasDefaultHealthExtensionHome(probe: HealthExtensionHomeProbe = .shared, slots: ExtensionSlots = .shared, in model: AppModel) -> Bool {
        let scope = HealthExtensionHomeProbe.scope(for: model)
        guard !scope.isDemo, scope.connected, scope.slotsSupported else { return false }
        if probe.matches(scope) {
            return probe.hasExtensionHome
        }
        if probe.hasPendingDefaultManagerSwitch(for: scope) {
            return false
        }
        return (scope.hubURL.isEmpty || slots.scope?.hub == scope.hubURL)
            && slots.scope?.group == scope.hubGroup
            && slots.scope?.manager == nil
            && HealthPlaceRouteResolver.hasHealthExtensionHomeSlot(in: slots.pages)
    }

    func refreshAssistant(in model: AppModel) async {
        guard let api = model.api else { return }
        let generation = assistantPageGeneration
        let totals = model.hub?.sidebarTotals
        let settingsRead = beginAssistantSettingsRead()
        func isCurrent() -> Bool { generation == assistantPageGeneration && model.showsPage(of: api) }
        do {
            var st = try await api.assistant(includingDeleted: true)
            guard isCurrent() else { return }
            totals?.snapshot(st.sidebar, from: st.manager, requested: api.shownManager,
                             defaultID: model.managerRoster?.defaultID, sequence: settingsRead)
            st.sidebar = nil
            let rows = api.stamp(st.conversations.map { row in
                var row = row
                if row.machineID.isEmpty { row.machineID = st.machineID }
                return row
            })
            st.conversations = model.keepingUndeletedConversations(rows, fallback: st.mainKey(group: api.group))
            let previousMain = model.assistantMain
            if !applyCollaborationRoles(st, sequence: settingsRead, in: model) {
                st.collaborationRoles = assistantConfig?.collaborationRoles
            }
            if settingsRead >= assistantRoleSnapshotApplied {
                assistantRoleSnapshotApplied = settingsRead
                assistantRoleSnapshotSequence &+= 1
            } else if let current = assistantConfig {
                st.leaders = current.leaders
                st.pinnedConversations = current.pinnedConversations
                st.conversationPinsSupported = current.conversationPinsSupported
                st.conversationPinsOrthogonal = current.conversationPinsOrthogonal
                st.conversationGroups = current.conversationGroups
                st.conversationGroupsConditional = current.conversationGroupsConditional
                st.conversationTagFilters = current.conversationTagFilters
            }
            if st != assistantConfig { assistantConfig = st }
            if model.mainClear.note(group: api.group, manager: model.assistantManagerID ?? "", mainSessionID: st.main),
               model.assistantCurrent == nil {
                model.assistantCurrent = model.assistantMain
            }
            if let current = model.assistantCurrent {
                let next = Self.followingMainRoute(current: current, previous: previousMain, updated: model.assistantMain, mainID: st.main)
                if next != current { model.assistantCurrent = next }
            }
            let signature = AppModel.AssistantLauncherSignature(group: api.group, requestedManager: model.assistantManagerID,
                                                                respondingManager: st.manager, machineID: st.machineID,
                                                                launcher: st.launcher)
            let now = Date()
            if Self.shouldInvalidateAssistantLaunchers(signature: signature, lastSignature: lastAssistantLauncherSignature,
                                                       lastInvalidation: lastAssistantLauncherInvalidation,
                                                       hasCachedLaunchers: !assistantLauncherCache.isEmpty, now: now) {
                assistantLauncherCache = [:]
                assistantStarterCache.clear()
                assistantLauncherRequestRevision += 1
                lastAssistantLauncherSignature = signature
                lastAssistantLauncherInvalidation = now
            }
            let usesSummaries = model.sessionLists.isPaged(api.group) ||
                (!api.config.isDemo && (model.hub?.surfaceCapabilitiesConfig == nil || model.hubFeatures.contains("sessions_list")))
            if usesSummaries, !st.conversations.isEmpty, !model.sessionLists.hasCompleteSessions(api.group) {
                model.landSessionSummaries(api.stamp(st.conversations), group: api.group)
            } else if !st.conversations.isEmpty {
                syncConversationTags(from: st.conversations, group: api.group, in: model)
            }
            #if os(iOS)
            if model.usesPhoneChats {
                model.phoneChats.resume(model.phoneChatScope, in: model)
                if model.assistantCurrent == nil, model.phoneChats.choice == .main, let main = model.assistantMain {
                    model.assistantCurrent = main
                }
                model.phoneChats.reconcile(in: model)
            }
            #endif
            let neverChosen = !model.usesPhoneChats && model.placeDefaults.object(forKey: "assistant.current") == nil
            if model.assistantCurrent == nil, neverChosen {
                if let main = model.assistantMain {
                    model.assistantCurrent = main
                } else if let newest = st.conversations.max(by: { ($0.updatedAt ?? .distantPast) < ($1.updatedAt ?? .distantPast) }) {
                    model.assistantCurrent = SessionKey(group: api.group, machineID: st.machineID, sessionID: newest.sessionID)
                }
            }
            let tz = TimeZone.current.identifier
            if Self.syncsZone(st, device: tz), let updated = try? await api.setAssistant(timezone: tz) {
                guard isCurrent() else { return }
                assistantConfig = updated
            }
            guard isCurrent() else { return }
            await refreshDirectionInfo(api, leaders: st.leaders ?? [], generation: generation, in: model)
            guard isCurrent() else { return }
            assistantConfigLoadFailed = (assistantConfig?.launcher ?? "").isEmpty
            if directionTree == nil { Task { await self.refreshDirectionTree(api, followLeaders: false, in: model) } }
        } catch {
            if isCurrent(), (assistantConfig?.launcher ?? "").isEmpty { assistantConfigLoadFailed = true }
        }
    }

    func refreshDirectionInfo(_ api: APIClient, leaders: [String], generation: Int, in model: AppModel) async {
        guard !leaders.isEmpty else {
            if !directionNames.isEmpty { directionNames = [:] }
            outsideDirectionFallback = [:]
            let outside = directionTree?.outsideDirections ?? [:]
            if outside != outsideDirections { outsideDirections = outside }
            return
        }
        guard let list = try? await api.leaders(), generation == assistantPageGeneration, model.showsPage(of: api) else { return }
        let names = APIClient.directionNames(list)
        if names != directionNames { directionNames = names }
        outsideDirectionFallback = APIClient.outsideDirections(list)
        let outside = outsideDirectionFallback.merging(directionTree?.outsideDirections ?? [:]) { _, tree in tree }
        if outside != outsideDirections { outsideDirections = outside }
    }

    func directionTitle(_ d: DirectionTree.Direction) -> String {
        if let name = directionNames[d.id], !name.isEmpty { return d.title(fallback: name) }
        let t = assistantConfig?.conversations.first { $0.sessionID == d.id }?.title ?? ""
        return d.title(fallback: t.isEmpty || t == "Claude Code" ? String(localized: "New Chat [Quick Actions ea4b29]") : t)
    }

    func isUnlistedConversation(_ id: String, in model: AppModel) -> Bool {
        guard let group = model.hub?.group else { return false }
        return model.heldSessionKeys(group: group).contains { $0.sessionID == id && model.latest($0)?.unlisted == true }
    }

    func canEditConversationGroup(_ session: Session, tasks: AssistantTaskChats = .none, in model: AppModel) -> Bool {
        guard conversationGroupsEditable, !session.unlisted,
              session.archived != true, session.deleted != true,
              !session.sessionID.isEmpty,
              session.sessionID != assistantConfig?.main,
              !isBackgroundSupervisor(session.sessionID),
              !session.isAsideChat, session.listedInAgents != true else { return false }
        if !recentTaskChats, AutoConversations.source(of: session, tasks: tasks) == .task { return false }
        if !conversationPinsOrthogonal, assistantLeaders(in: model.conversationOrderScope).contains(session.sessionID) { return false }
        return true
    }

    func syncConversationTags(from conversations: [Session], group: String, in model: AppModel) {
        var tagsByID: [String: [String]?] = [:]
        for row in conversations where !row.sessionID.isEmpty {
            tagsByID[row.sessionID] = row.tags
        }
        guard !tagsByID.isEmpty else { return }
        var changed = false
        for (ref, var list) in model.sessionsByMachine where ref.group == group {
            var refChanged = false
            for idx in list.indices {
                let id = list[idx].sessionID
                guard let authoritative = tagsByID[id] else { continue }
                if list[idx].tags != authoritative {
                    list[idx].tags = authoritative
                    refChanged = true
                }
            }
            if refChanged {
                model.sessionsByMachine[ref] = list
                changed = true
            }
        }
        if changed { relistAssistant(in: model) }
    }

    func applyConfirmedConversationTags(_ tags: [String]?, for id: String, group: String, in model: AppModel) {
        let normalized: [String]? = (tags?.isEmpty == false) ? tags : nil
        for (ref, var list) in model.sessionsByMachine where ref.group == group {
            var refChanged = false
            for idx in list.indices where list[idx].sessionID == id {
                if list[idx].tags != normalized {
                    list[idx].tags = normalized
                    refChanged = true
                }
            }
            if refChanged { model.sessionsByMachine[ref] = list }
        }
        if var cfg = assistantConfig, let idx = cfg.conversations.firstIndex(where: { $0.sessionID == id }) {
            cfg.conversations[idx].tags = normalized
            assistantConfig = cfg
        }
        relistAssistant(in: model)
    }

    @discardableResult
    func moveConversationToGroup(_ session: Session, group rawGroup: String, color: String? = nil, in model: AppModel) async -> Bool {
        let id = session.sessionID
        guard !isUnlistedConversation(id, in: model) else { return false }
        guard let api = model.api, conversationGroupsEditable, !id.isEmpty,
              id != assistantConfig?.main, !isBackgroundSupervisor(id),
              session.archived != true, session.deleted != true else { return false }
        let scope = model.conversationOrderScope
        guard !conversationGroupsPending.isPending(in: scope) else { return false }
        let expected = assistantConfig?.sidebarGroups ?? []
        let target = rawGroup.trimmingCharacters(in: .whitespacesAndNewlines)
        let currentTags = conversationGroupsPending.effectiveTags(session.tags, for: id, in: scope)
        let created = !target.isEmpty && !expected.contains(where: { ExactText($0.tag) == ExactText(target) })
        if created {
            if case .failure(let validation) = ConversationGroups.validateNewGroup(name: target, existing: expected, chatTags: currentTags) {
                model.toast = Toast(validation.localizedDescription, style: .error)
                Haptics.error()
                return false
            }
        }
        let chosenColor = created ? (color ?? ConversationGroups.nextColor(expected)) : nil
        let nextGroups = created ? expected + [ConversationGroup(tag: target, color: chosenColor ?? ConversationGroups.nextColor(expected))] : expected
        let nextTags = ConversationGroups.movedTags(currentTags, groups: expected, to: target)
        let wasPinned = isConversationPinned(id, in: scope)

        let groupToken = conversationGroupsPending.begin(groups: created ? nextGroups : nil, id: id, tags: nextTags, in: scope)
        let pinToken = wasPinned ? conversationPinsPending.begin(.unpin, id: id, in: scope) : nil
        Haptics.tap()
        do {
            _ = try await api.moveConversationToGroup(
                id,
                group: target,
                color: chosenColor,
                expected: expected,
                opID: UUID()
            )
            if model.showsPage(of: api), var cfg = assistantConfig {
                if created { cfg.conversationGroups = nextGroups }
                if wasPinned { cfg.pinnedConversations.removeAll { $0.conversationId == id } }
                assistantRoleSnapshotSequence &+= 1
                assistantConfig = cfg
                applyConfirmedConversationTags(nextTags, for: id, group: api.group, in: model)
            }
            conversationGroupsPending.finish(token: groupToken, in: scope)
            if let pinToken { conversationPinsPending.finish(id: id, token: pinToken, in: scope) }
            if model.showsPage(of: api) {
                await refreshAssistant(in: model)
                await refreshDirectionTree(api, followLeaders: false, in: model)
            }
            return true
        } catch {
            conversationGroupsPending.finish(token: groupToken, in: scope)
            if let pinToken { conversationPinsPending.finish(id: id, token: pinToken, in: scope) }
            if model.showsPage(of: api), Self.shouldRefreshAfterPinError(error) { await refreshAssistant(in: model) }
            model.show(error)
            return false
        }
    }

    func pinConversation(_ id: String, machineID: String? = nil, in model: AppModel) async {
        guard !isUnlistedConversation(id, in: model) else { return }
        let scope = model.conversationOrderScope
        guard let api = model.api, conversationPinsSupported, !id.isEmpty,
              id != assistantConfig?.main, !isBackgroundSupervisor(id),
              conversationPinsOrthogonal || !assistantLeaders(in: scope).contains(id) else { return }
        let resolvedMachine = resolvedPinMachineID(for: id, override: machineID)
        let pin = APIClient.AssistantState.ConversationPin(conversationId: id, machineId: resolvedMachine)
        let token = conversationPinsPending.begin(.pin(pin), id: id, in: scope)
        let savedGroups = assistantConfig?.sidebarGroups ?? []
        let liveTags = assistantLists(for: api.group, in: model).open.first(where: { $0.sessionID == id })?.tags
            ?? assistantConfig?.conversations.first(where: { $0.sessionID == id })?.tags
        let clearedTags: [String]? = ConversationGroups.groupOf(liveTags, in: savedGroups) != nil
            ? ConversationGroups.movedTags(liveTags, groups: savedGroups, to: "")
            : nil
        let groupToken = clearedTags.map { conversationGroupsPending.begin(groups: nil, id: id, tags: $0, in: scope) }
        Haptics.tap()
        do {
            let receipt = try await api.pinConversation(id)
            if model.showsPage(of: api), var cfg = assistantConfig, receipt.pinned {
                if !cfg.pinnedConversations.contains(where: { $0.conversationId == id }) {
                    cfg.pinnedConversations.insert(pin, at: 0)
                }
                assistantRoleSnapshotSequence &+= 1
                assistantConfig = cfg
                if let clearedTags {
                    applyConfirmedConversationTags(clearedTags, for: id, group: api.group, in: model)
                }
            }
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if let groupToken { conversationGroupsPending.finish(token: groupToken, in: scope) }
            if model.showsPage(of: api) {
                await refreshAssistant(in: model)
                await refreshDirectionTree(api, followLeaders: false, in: model)
            }
        } catch {
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if let groupToken { conversationGroupsPending.finish(token: groupToken, in: scope) }
            if model.showsPage(of: api), Self.shouldRefreshAfterPinError(error) { await refreshAssistant(in: model) }
            model.show(error)
        }
    }

    func unpinConversation(_ id: String, in model: AppModel) async {
        guard !isUnlistedConversation(id, in: model) else { return }
        guard let api = model.api, conversationPinsSupported, !id.isEmpty else { return }
        let scope = model.conversationOrderScope
        let token = conversationPinsPending.begin(.unpin, id: id, in: scope)
        Haptics.tap()
        do {
            let receipt = try await api.unpinConversation(id)
            if model.showsPage(of: api), var cfg = assistantConfig, !receipt.pinned {
                cfg.pinnedConversations.removeAll { $0.conversationId == id }
                assistantRoleSnapshotSequence &+= 1
                assistantConfig = cfg
            }
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if model.showsPage(of: api) {
                await refreshAssistant(in: model)
                await refreshDirectionTree(api, followLeaders: false, in: model)
            }
        } catch {
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if model.showsPage(of: api), Self.shouldRefreshAfterPinError(error) { await refreshAssistant(in: model) }
            model.show(error)
        }
    }

    func endDirectionAndPin(_ id: String, machineID: String? = nil, in model: AppModel) async {
        guard !isUnlistedConversation(id, in: model) else { return }
        guard let api = model.api, conversationPinsSupported, !id.isEmpty,
              id != assistantConfig?.main, !isBackgroundSupervisor(id) else { return }
        let scope = model.conversationOrderScope
        LeaderOrderArrange.shared.clearPending(in: scope)
        let resolvedMachine = machineID?.isEmpty == false ? machineID!
            : (assistantConfig?.conversations.first { $0.sessionID == id }?.machineID.isEmpty == false
                ? assistantConfig?.conversations.first { $0.sessionID == id }?.machineID ?? ""
                : assistantConfig?.machineID ?? "")
        let pin = APIClient.AssistantState.ConversationPin(conversationId: id, machineId: resolvedMachine)
        let token = conversationPinsPending.begin(.endDirectionAndPin(pin), id: id, in: scope)
        Haptics.tap()
        do {
            let receipt = try await api.endDirectionAndPin(id)
            if model.showsPage(of: api), var cfg = assistantConfig {
                if receipt.ended {
                    cfg.leaders?.removeAll { $0 == id }
                }
                if receipt.pinned, !cfg.pinnedConversations.contains(where: { $0.conversationId == id }) {
                    cfg.pinnedConversations.insert(pin, at: 0)
                }
                assistantRoleSnapshotSequence &+= 1
                assistantConfig = cfg
            }
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if model.showsPage(of: api) {
                await refreshAssistant(in: model)
                model.toast = Toast(String(localized: "Moved to Pinned [Conversation Pins]"), style: .success)
            }
        } catch {
            conversationPinsPending.finish(id: id, token: token, in: scope)
            if model.showsPage(of: api), Self.shouldRefreshAfterPinError(error) { await refreshAssistant(in: model) }
            model.show(error)
        }
    }

    func setDirectionLead(_ id: String, _ lead: Bool, in model: AppModel) async {
        guard !isUnlistedConversation(id, in: model) else { return }
        guard let api = model.api else { return }
        let scope = model.conversationOrderScope
        let orthogonal = conversationPinsOrthogonal
        let shouldDefaultPin = lead && orthogonal && !id.isEmpty
            && id != assistantConfig?.main && !isBackgroundSupervisor(id) && !isConversationPinned(id, in: scope)
        let optimisticPin = shouldDefaultPin
            ? APIClient.AssistantState.ConversationPin(conversationId: id, machineId: resolvedPinMachineID(for: id))
            : nil
        let pinToken = optimisticPin.map { conversationPinsPending.begin(.pin($0), id: id, in: scope) }
        LeaderOrderArrange.shared.clearPending(in: scope)
        Haptics.tap()
        do {
            if lead { try await api.makeDirection(id) } else { try await api.endDirection(id) }
            if model.showsPage(of: api), var cfg = assistantConfig {
                if lead {
                    var leaders = cfg.leaders ?? []
                    if !leaders.contains(id) { leaders.append(id) }
                    cfg.leaders = leaders
                    if let optimisticPin,
                       !cfg.pinnedConversations.contains(where: { $0.conversationId == id }) {
                        cfg.pinnedConversations.insert(optimisticPin, at: 0)
                    }
                } else {
                    cfg.leaders?.removeAll { $0 == id }
                }
                assistantRoleSnapshotSequence &+= 1
                assistantConfig = cfg
            } else {
                assistantRoleSnapshotSequence &+= 1
            }
            if let pinToken {
                conversationPinsPending.finish(id: id, token: pinToken, in: scope)
            } else if lead && !orthogonal {
                conversationPinsPending.clear(id: id, in: scope)
            }
            if model.showsPage(of: api) {
                await refreshAssistant(in: model)
                model.toast = Toast(lead ? String(localized: "Direction Set [Conversation Pins]")
                                         : String(localized: "Direction Ended [Conversation Pins]"), style: .success)
            }
        } catch {
            if let pinToken {
                conversationPinsPending.finish(id: id, token: pinToken, in: scope)
            }
            model.show(error)
        }
    }

    func refreshDirectionTree(_ from: APIClient? = nil, followLeaders: Bool = true, in model: AppModel) async {
        guard let api = from ?? model.api, model.assistantShows(nil), model.showsPage(of: api) else { return }
        directionTreeAsk += 1
        let ask = directionTreeAsk
        let roleSnapshotBeforeTree = assistantRoleSnapshotSequence
        let read: DirectionTree?
        do { read = try await api.directionsTree() } catch { return }
        guard ask > directionTreeLanded,
              model.assistantShows(nil), model.showsPage(of: api) else { return }
        directionTreeLanded = ask
        let taken = read.map { DirectionFilings.shared.takeFiled($0) }
        if taken != directionTree { directionTree = taken }
        let outside = outsideDirectionFallback.merging(taken?.outsideDirections ?? [:]) { _, tree in tree }
        if outside != outsideDirections { outsideDirections = outside }
        guard let tree = read else { return }
        let names = tree.leaderNames
        if names != directionNames { directionNames = names }
        let ids = tree.leaders.map(\.id)
        if roleSnapshotBeforeTree == assistantRoleSnapshotSequence,
           ids != savedAssistantLeaders, var cfg = assistantConfig {
            let pinnedIDs = Set(cfg.pinnedConversations.map(\.conversationId))
            if !cfg.conversationPinsOrthogonal && ids.contains(where: { pinnedIDs.contains($0) }) {
                if followLeaders { await refreshAssistant(in: model) }
                return
            }
            cfg.leaders = ids
            assistantConfig = cfg
        }
        let known = Set((assistantConfig?.conversations ?? []).map(\.sessionID))
        let unread = tree.unlistedConversations(known: known).subtracting(directionsReadFor)
        if followLeaders, !unread.isEmpty {
            directionsReadFor.formUnion(unread)
            await refreshAssistant(in: model)
        }
    }

    func retryAssistantLoad(in model: AppModel) {
        guard assistantRetryInFlight == nil else { return }
        assistantConfigLoadFailed = false
        assistantRetryInFlight = Task { [weak self, weak model] in
            guard let self, let model else { return }
            await self.refreshAssistant(in: model)
            self.assistantRetryInFlight = nil
        }
    }

    func openAssistantConversation(_ key: SessionKey, manager: String? = nil,
                                   origin: AppModel.ConversationOrigin = .standard, in model: AppModel) {
        guard !model.isDeletedConversation(key) else { return }
        if let manager, !manager.isEmpty { assistantItemManagers[key] = manager }
        model.shellSettings = false
        model.selectedTab = .assistant
        model.selectHub(key.group)
        model.assistantCurrent = key
        model.assistantRunVisit = origin == .runHistory ? key : nil
        assistantReveal += 1
    }

    func askPersona(_ text: String, in model: AppModel) async {
        guard let api = model.api else { return }
        if let m = model.assistantManagerOffline {
            model.toast = Toast(ManagerOfflineNote.text(m), style: .error)
            return
        }
        model.selectedTab = .assistant
        assistantReveal += 1
        do {
            if let main = model.assistantMain {
                model.assistantCurrent = main
                try await model.sendDirect(api, main, text: text)
            } else {
                let makesMain = assistantConfig != nil
                let s = try await AssistantStart.run(receipts: model.hubFeatures.contains(AssistantStart.feature)) { op in
                    try await api.startConversation(prompt: text, main: makesMain, opID: op)
                }
                model.began(s, text: text)
                model.assistantCurrent = s.key
                await refreshAssistant(in: model)
            }
            Haptics.success()
        } catch {
            model.show(error)
        }
    }

    func warmAssistant(launcher: String?, in model: AppModel) async {
        guard let api = model.api, model.assistantManagerOffline == nil else { return }
        if let w = warmed, w.launcher == launcher, w.manager == api.shownManager, Date().timeIntervalSince(w.at) < 180 { return }
        warmed = (launcher, api.shownManager, Date())
        if let r = try? await api.warmAssistant(launcher: launcher), model.hubFeatures.contains(AssistantReadiness.feature), model.showsPage(of: api) {
            readiness.land(r, modelPick: model.assistantMain.flatMap { model.session($0) }?.modelPick)
        }
    }

    func readinessChanged(in model: AppModel) {
        guard model.hubFeatures.contains(AssistantReadiness.feature) else { return }
        Task { await self.readiness.refresh(api: model.api, force: true, modelPick: model.assistantMain.flatMap { model.session($0) }?.modelPick) }
    }

    func setMainTasksQuiet(_ on: Bool, in model: AppModel) async {
        guard let api = model.api, var shown = assistantConfig else { return }
        let was = shown.mainTasksQuiet
        shown.mainTasksQuiet = on
        assistantConfig = shown
        do {
            let st = try await api.setAssistant(mainTasksQuiet: on)
            guard model.showsPage(of: api) else { return }
            assistantConfig = st
        } catch {
            if model.showsPage(of: api) { assistantConfig?.mainTasksQuiet = was }
            model.show(error)
        }
    }

    func assistantSettingsSaved(_ st: APIClient.AssistantState, in model: AppModel) {
        assistantSettingsReadSaved(st, sequence: beginAssistantSettingsRead(), in: model)
    }

    @discardableResult
    func assistantSettingsReadSaved(_ st: APIClient.AssistantState, sequence: Int, in model: AppModel) -> Bool {
        guard applyCollaborationRoles(st, sequence: sequence, in: model) else { return false }
        if sequence >= assistantRoleSnapshotApplied {
            assistantRoleSnapshotApplied = sequence
            assistantRoleSnapshotSequence &+= 1
        }
        var st = st
        st.sidebar = nil
        if assistantConfig != st {
            assistantConfig = st
            if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
        }
        return true
    }

    func applyCollaborationRoles(_ state: APIClient.AssistantState, sequence: Int, in model: AppModel) -> Bool {
        guard sequence >= collaborationRolesAppliedSequence else { return false }
        collaborationRolesAppliedSequence = sequence
        let manager = state.manager.flatMap { $0.isEmpty ? nil : $0 }
        setCollaborationRolesManager(state.collaborationRoles == true ? manager : nil, in: model)
        return true
    }

    func setCollaborationRolesManager(_ manager: String?, in model: AppModel) {
        guard manager != collaborationRolesManager else { return }
        let reload = manager != nil && (model.modelRoles.catalog != nil || model.modelRoles.isLoading)
        model.modelRoles.reset()
        collaborationRolesManager = manager
        if reload { Task { await model.modelRoles.load() } }
    }

    func assistantSettingsChanged(manager: String?, in model: AppModel) {
        RecordingSync.shared.assistantSettingsChanged()
        guard Self.assistantSettingsConcerns(eventManager: manager, shownManager: model.assistantManagerID,
                                             defaultManager: model.managerRoster?.defaultID,
                                             loadedManager: assistantConfig?.manager) else { return }
        collaborationRolesAppliedSequence = beginAssistantSettingsRead()
        assistantSettingsRevision &+= 1
        if agentsHighlightsEnabled { highlightsInvalidationRevision &+= 1 }
        Task { await self.refreshAssistant(in: model) }
    }

    func backgroundFolded(for group: String?, in model: AppModel) -> Bool {
        let target = group.flatMap { model.link($0) } ?? model.hub
        return Self.backgroundFolded(placement: target?.backgroundActivityFolded,
                                     assistant: assistantConfig?.backgroundFolded)
    }

    /// Called from `ChatView.body` (`hubTimelinePolicy`) on every frame: dictionary and set lookups only, no scan of the
    /// configured conversations and no new leader set unless the leaders changed.
    func isBackgroundFoldConversation(_ key: SessionKey, in model: AppModel) -> Bool {
        let mainID = model.assistantMain?.sessionID
        let leaders = leaderSet(in: model.conversationOrderScope)
        let assistant = foldAssistantFlag(key, main: mainID, leaders: leaders, in: model)
        return ChatLines.foldsBackground(assistant: assistant, conversation: key.sessionID,
                                         main: mainID, on: true, leaders: leaders)
    }

    func historySupportsFoldClasses(for group: String?, in model: AppModel) -> Bool {
        guard let target = group.flatMap({ model.link($0) }) ?? model.hub else { return false }
        if let managerID = model.assistantManagerID, let roster = model.managerRosters[target.group] {
            let isDefault = roster.defaultID == managerID
            if let manager = roster.managers.first(where: { $0.id == managerID }) {
                if let explicit = manager.assistantTimelineV1 { return explicit }
                return isDefault && target.features.contains(UIPlacementHello.assistantTimelineFeature)
            }
            return false
        }
        return target.features.contains(UIPlacementHello.assistantTimelineFeature)
    }

    func timelineFoldPolicy(for key: SessionKey, in model: AppModel) -> UIPlacementTimelinePolicy? {
        guard isBackgroundFoldConversation(key, in: model) else { return nil }
        if key.sessionID == model.assistantMain?.sessionID, mainBackgroundToNotifications {
            return nil
        }
        guard let target = model.link(key.group) ?? model.hub else { return nil }
        return target.activeTimelinePolicy(historySupportsFoldClasses: historySupportsFoldClasses(for: key.group, in: model))
    }

    func historyFoldQuery(for key: SessionKey, in model: AppModel) -> UIPlacementTimelineHistoryQuery {
        UIPlacementTimelinePolicy.historyQuery(policy: timelineFoldPolicy(for: key, in: model),
                                               legacyFoldBackground: requestsBackgroundFolds(key, in: model))
    }

    func requestsBackgroundFolds(_ key: SessionKey, in model: AppModel) -> Bool {
        let mainID = model.assistantMain?.sessionID
        let leaders = leaderSet(in: model.conversationOrderScope)
        let assistant = foldAssistantFlag(key, main: mainID, leaders: leaders, in: model)
        return ChatLines.foldsBackground(assistant: assistant, conversation: key.sessionID,
                                         main: mainID, on: backgroundFolded(for: key.group, in: model), leaders: leaders)
    }

    func setMainBackgroundFolded(_ on: Bool, in model: AppModel) async {
        guard let api = model.api, var shown = assistantConfig else { return }
        let was = shown.mainBackgroundFolded
        shown.mainBackgroundFolded = on
        assistantConfig = shown
        model.hub?.refreshBackgroundActivityPlacement()
        do {
            let st = try await api.setAssistant(mainBackgroundFolded: on)
            guard model.showsPage(of: api) else { return }
            assistantConfig?.mainBackgroundFolded = st.mainBackgroundFolded
            model.hub?.refreshBackgroundActivityPlacement()
        } catch {
            if model.showsPage(of: api) { assistantConfig?.mainBackgroundFolded = was }
            model.hub?.refreshBackgroundActivityPlacement()
            model.show(error)
        }
    }

    func setInterjectBackground(_ on: Bool, in model: AppModel) async {
        guard let api = model.api, var shown = assistantConfig, shown.interjectBackground != nil, shown.interjectBackground != on else { return }
        let was = shown.interjectBackground
        let owner = shown.manager
        shown.interjectBackground = on
        assistantConfig = shown
        do {
            let st = try await api.setAssistant(APIClient.AssistantConfigBody(interjectBackground: on))
            guard model.showsPage(of: api), (owner ?? "").isEmpty || assistantConfig?.manager == owner else { return }
            let ownerMatches = (owner ?? "").isEmpty || st.manager == owner
            if !ownerMatches || st.interjectBackground != on {
                assistantConfig?.interjectBackground = ownerMatches ? (st.interjectBackground ?? was) : was
                model.show(URLError(.badServerResponse))
                return
            }
            assistantConfig?.interjectBackground = st.interjectBackground
        } catch {
            if model.showsPage(of: api), (owner ?? "").isEmpty || assistantConfig?.manager == owner {
                assistantConfig?.interjectBackground = was
            }
            model.show(error)
        }
    }

    func setRoutineRelayReplies(_ on: Bool, in model: AppModel) async {
        guard let api = model.api, let current = assistantConfig?.foldRoutineRelayReplies, current != on else { return }
        do {
            let state = try await api.setAssistant(APIClient.AssistantConfigBody(foldRoutineRelayReplies: on))
            guard model.showsPage(of: api) else { return }
            assistantConfig?.foldRoutineRelayReplies = state.foldRoutineRelayReplies
            if state.foldRoutineRelayReplies != on { model.show(URLError(.badServerResponse)) }
        } catch {
            if model.showsPage(of: api) { model.show(error) }
        }
    }

    func setRecentTaskChats(_ on: Bool, in model: AppModel) async {
        guard let api = model.api, var shown = assistantConfig, shown.recentTaskChats != on else { return }
        let was = shown.recentTaskChats
        shown.recentTaskChats = on
        assistantConfig = shown
        do {
            let st = try await api.setAssistant(APIClient.AssistantConfigBody(recentTaskChats: on))
            guard model.showsPage(of: api) else { return }
            assistantConfig = st
        } catch {
            if model.showsPage(of: api) { assistantConfig?.recentTaskChats = was }
            model.show(error)
        }
    }

    func keepConversationOrder(_ order: [String], from api: APIClient, in model: AppModel) {
        guard model.showsPage(of: api), assistantConfig != nil else { return }
        let kept = order.isEmpty ? nil : order
        if assistantConfig?.conversationOrder != kept { assistantConfig?.conversationOrder = kept }
    }

    func keepLeaderOrder(_ order: [String], from api: APIClient, in model: AppModel) {
        guard model.showsPage(of: api), assistantConfig != nil else { return }
        assistantRoleSnapshotSequence &+= 1
        if assistantConfig?.leaders != order { assistantConfig?.leaders = order }
    }

    func extensionPlacesChanged(in model: AppModel) {
        guard model.assistantManagerID == nil else { return }
        pendingExtensionPlaces = ExtensionSlots.source(model)
        guard !extensionPlacesReading else { return }
        extensionPlacesReading = true
        Task { [weak self, weak model] in
            guard let self, let model else { return }
            while let source = self.pendingExtensionPlaces {
                self.pendingExtensionPlaces = nil
                if source == ExtensionSlots.source(model) { await model.reloadExtensionPlaces(source) }
            }
            self.extensionPlacesReading = false
        }
    }

    func setDashboards(_ on: Bool, in model: AppModel) async {
        guard let api = model.api, var shown = assistantConfig, (shown.dashboards ?? false) != on else { return }
        let was = shown.dashboards
        shown.dashboards = on
        assistantConfig = shown
        do {
            let st = try await api.setAssistant(APIClient.AssistantConfigBody(dashboards: on))
            guard model.showsPage(of: api) else { return }
            assistantConfig?.dashboards = st.dashboards ?? on
            extensionPlacesChanged(in: model)
        } catch {
            if model.showsPage(of: api) { assistantConfig?.dashboards = was }
            model.show(error)
        }
    }

    func hubChanged(in model: AppModel) {
        assistantPageGeneration += 1
        collaborationRolesAppliedSequence = beginAssistantSettingsRead()
        setCollaborationRolesManager(nil, in: model)
        directionsReadFor = []
        directionNames = [:]
        ModuleState.shared.follow(model.hub?.group ?? "", features: model.hub?.currentFeatures ?? [])
        RecordingModule.tellSurfaces(awaitingHello: model.hub?.isAwaitingHello ?? true)
        if let g = model.hub?.group {
            assistantConfig = heldAssistant(g, in: model)
        }
        directionTree = nil
        model.textLookup.reset()
        outsideDirections = [:]
        outsideDirectionFallback = [:]
        directionTreeLanded = directionTreeAsk
        DirectionFilings.shared.forget()
        assistantConfigLoadFailed = false
        #if os(iOS)
        if model.usesPhoneChats { model.phoneChats.resume(model.phoneChatScope, in: model) }
        #endif
        if !model.usesPhoneChats, let a = model.assistantCurrent, a.group != model.hub?.group { model.assistantCurrent = model.assistantMain }
        InboxStore.shared.forget()
        TasksStore.shared.forget()
        InboxStore.shared.reload()
        TodoStore.shared.forget()
        TodoStore.shared.reload()
        SavedPromptStore.shared.forget()
        #if os(iOS)
        LarkMeetingJoinModel.shared.syncHubState()
        let activeGroup = model.hub?.group ?? ""
        let activeMembers = model.registry.members(activeGroup)
        let activeHubID = model.hub?.hello.hubID ?? (activeMembers.count == 1 ? activeMembers.first?.hubID : nil)
        HealthBackgroundEligibility.shared.selectActiveHub(
            group: activeGroup,
            hubID: activeHubID,
            isDemo: model.hub?.isDemo == true
        )
        HealthSummaryObserver.shared.sync()
        HealthSampleWatcher.shared.start()
        model.workoutReports.handleHubChanged(model: model)
        model.refreshSavedPromptPlacements()
        #endif
        SavedPromptStore.shared.reload()
        ConversationTopicsStore.shared.forget()
        WebPublishingAvailability.shared.reset()
        if let hub = model.hub, !hub.isDemo {
            WebPublishingAvailability.shared.refresh(api: hub.api, group: hub.group)
        }
        #if os(iOS)
        model.refreshStarred(reset: true)
        model.refreshAssistantNotifications(reset: true)
        model.refreshPageVisibility()
        #if canImport(PersonaNavigationSchedules)
        model.syncNavigationBinding(refresh: true)
        #endif
        #endif
        followScope(in: model)
        let avatarHub = model.api
        model.personas.switchHub(avatarHub)
        let avatarRequest = avatarHub.flatMap { model.personas.mark(for: $0) }
        let newChat = assistantNewChat
        Task {
            await self.refreshAssistant(in: model)
            if let avatarRequest { await model.personas.refresh(avatarHub, since: avatarRequest) }
            model.selectAssistantMain(after: newChat)
        }
        model.applyPersonaPalette()
    }

    func assistantManagerChanged(switched: Bool = true, in model: AppModel) {
        if switched {
            collaborationRolesAppliedSequence = beginAssistantSettingsRead()
            setCollaborationRolesManager(nil, in: model)
        }
        assistantLauncherCache = [:]
        assistantStarterCache.clear()
        assistantLauncherRequestRevision += 1
        assistantConfig = heldAssistant(model.hub?.group ?? "", in: model)
        if switched {
            assistantPageGeneration += 1
            directionsReadFor = []
        }
        if switched || !model.assistantShows(nil) {
            directionNames = [:]
            directionTree = nil
            outsideDirections = [:]
            outsideDirectionFallback = [:]
            directionTreeLanded = directionTreeAsk
            DirectionFilings.shared.forget()
        }
        assistantConfigLoadFailed = false
        readiness.forget()
        relistAssistant(in: model)
        #if os(iOS)
        model.refreshStarred(reset: switched)
        model.refreshAssistantNotifications(reset: switched)
        #endif
        if switched {
            #if os(iOS)
            if model.usesPhoneChats { model.phoneChats.resume(model.phoneChatScope, in: model) }
            #endif
            if !model.usesPhoneChats, let a = model.assistantCurrent, let s = model.session(a), s.assistant, !s.inSpace, !model.assistantShows(s.manager) { model.assistantCurrent = model.assistantMain }
            model.assistantRunVisit = nil
            assistantSwitches += 1
            model.releaseAllSeen(keeping: model.shownThisVisit)
            SavedPromptStore.shared.forget()
            #if os(iOS)
            model.refreshSavedPromptPlacements()
            #endif
            SavedPromptStore.shared.reload()
            ConversationTopicsStore.shared.forget()
        }
        let newChat = assistantNewChat
        Task {
            await self.refreshAssistant(in: model)
            self.readinessChanged(in: model)
            model.selectAssistantMain(after: newChat)
        }
    }

    func relistAssistant(in model: AppModel) {
        let lists = AssistantLists(model.allSessions, group: model.hub?.group ?? "", shown: model.assistantShown)
        if lists != assistantLists { assistantLists = lists }
        followScope(in: model)
    }

    func heldAssistant(_ group: String, in model: AppModel) -> APIClient.AssistantState? {
        guard let m = model.assistantPick(in: group) else { return assistantByGroup[group] }
        return assistantByManager[AppModel.managerKey(group, m)]
    }

    func countBadges(in model: AppModel) {
        let b = model.resolvedTabBadges()
        if b != badges { badges = b }
        let waiting = model.legacyWaitingAgentsByGroup()
        if waiting != assistantWaitingByGroup { assistantWaitingByGroup = waiting }
        if !watchingMutes { watchingMutes = true; watchMutes(in: model) }
    }

    func followScope(in model: AppModel) {
        countBadges(in: model)
        let scope = model.assistantScope
        guard scope != followedScope else { return }
        followedScope = scope
        followNeedsYou(in: model)
        let going = DockAgent.going(model.scoped(model.allSessions))
        if going != model.goingAgents { model.goingAgents = going }
        InboxStore.shared.scopeChanged()
        if let group = model.hub?.group { Task { await model.sessionLists.rescope(group, model: model) } }
    }

    func followNeedsYou(in model: AppModel) {
        guard let group = model.hub?.group, model.usesLegacySwitcherCounts(in: group), model.managerRosters[group]?.isMulti == true, !model.rostersKept.contains(group),
              model.features(group).contains("sessions_list"), model.sessionLists.lists[group]?.paged == true else {
            if needsYou != nil {
                needsYou = nil
                countBadges(in: model)
            }
            return
        }
        needsYouStale = true
        guard needsYouRead == nil else { return }
        needsYouRead = Task { [weak self, weak model] in
            guard let self, let model else { return }
            while self.needsYouStale {
                self.needsYouStale = false
                await self.readNeedsYou(in: model)
                try? await Task.sleep(for: AppModel.needsYouPause)
            }
            self.needsYouRead = nil
        }
    }

    func readNeedsYou(in model: AppModel) async {
        guard let group = model.hub?.group, model.usesLegacySwitcherCounts(in: group),
              let api = model.api(group), let rows = try? await api.sessionsNeedingYou() else { return }
        guard group == model.hub?.group, model.usesLegacySwitcherCounts(in: group) else { return }
        needsYou = (group, rows)
        countBadges(in: model)
    }

    func watchMutes(in model: AppModel) {
        withObservationTracking {
            for l in model.links { _ = l.pins.mutes }
            _ = TodoStore.quietObserver.quiet
        } onChange: { [weak self, weak model] in
            Task { @MainActor in
                guard let self, let model else { return }
                let quiet = TodoStore.quietObserver.quiet
                self.countBadges(in: model)
                if quiet != self.appliedQuiet, model.links.contains(where: { $0.fleet != nil }) {
                    LiveActivityController.shared.apply(model.mergedFleet())
                }
                self.appliedQuiet = quiet
                self.watchMutes(in: model)
            }
        }
    }
}

/// Per-manager pending optimistic state for ordinary conversation pins and direction-to-pin conversions (#31269).
/// Keyed by `AppModel.conversationOrderScope` so mutations on one manager never leak onto another manager's view.
nonisolated struct ConversationPinsPending: Equatable, Sendable {
    struct Mutation: Equatable, Sendable {
        enum Kind: Equatable, Sendable {
            case pin(APIClient.AssistantState.ConversationPin)
            case unpin
            case endDirectionAndPin(APIClient.AssistantState.ConversationPin)
        }

        var token: Int
        var kind: Kind
    }

    private var nextToken = 0
    private var byScope: [String: [String: Mutation]] = [:]

    mutating func begin(_ kind: Mutation.Kind, id: String, in scope: String) -> Int {
        nextToken &+= 1
        let token = nextToken
        byScope[scope, default: [:]][id] = Mutation(token: token, kind: kind)
        return token
    }

    mutating func finish(id: String, token: Int, in scope: String) {
        guard byScope[scope]?[id]?.token == token else { return }
        byScope[scope]?[id] = nil
        if byScope[scope]?.isEmpty == true { byScope[scope] = nil }
    }

    mutating func clear(id: String, in scope: String) {
        byScope[scope]?[id] = nil
        if byScope[scope]?.isEmpty == true { byScope[scope] = nil }
    }

    mutating func clearAll(id: String) {
        for scope in Array(byScope.keys) {
            clear(id: id, in: scope)
        }
    }

    func isPending(_ id: String, in scope: String) -> Bool {
        byScope[scope]?[id] != nil
    }

    func effectiveLeaders(_ saved: [String], in scope: String) -> [String] {
        guard let pending = byScope[scope], !pending.isEmpty else { return saved }
        return saved.filter { id in
            guard let mutation = pending[id] else { return true }
            if case .endDirectionAndPin = mutation.kind { return false }
            return true
        }
    }

    func effectivePins(
        _ saved: [APIClient.AssistantState.ConversationPin],
        in scope: String,
        excluding excluded: Set<String>
    ) -> [APIClient.AssistantState.ConversationPin] {
        var out: [APIClient.AssistantState.ConversationPin] = []
        var seen = Set<String>()
        let pending = byScope[scope] ?? [:]
        let savedIDs = Set(saved.map(\.conversationId))
        let additions = pending.values
            .sorted { $0.token > $1.token }
            .compactMap { mutation -> APIClient.AssistantState.ConversationPin? in
                switch mutation.kind {
                case .pin(let pin), .endDirectionAndPin(let pin):
                    return savedIDs.contains(pin.conversationId) ? nil : pin
                case .unpin:
                    return nil
                }
            }
        for pin in additions {
            let id = pin.conversationId
            guard !id.isEmpty, !excluded.contains(id), seen.insert(id).inserted else { continue }
            out.append(pin)
        }
        for pin in saved {
            let id = pin.conversationId
            if case .unpin = pending[id]?.kind { continue }
            guard !id.isEmpty, !excluded.contains(id), seen.insert(id).inserted else { continue }
            out.append(pin)
        }
        return out
    }
}

/// Per-manager pending optimistic state for sidebar conversation groups and per-chat tag overrides (#45539).
/// Keyed by `AppModel.conversationOrderScope` so mutations on one manager never leak onto another manager's view.
nonisolated struct ConversationGroupsPending: Equatable, Sendable {
    struct Entry: Equatable, Sendable {
        var token: Int
        var groups: [ConversationGroup]?
        var sessionID: String
        var tags: [String]
    }

    private var nextToken = 0
    private var byScope: [String: [Entry]] = [:]

    mutating func begin(groups: [ConversationGroup]?, id: String, tags: [String], in scope: String) -> Int {
        nextToken &+= 1
        let token = nextToken
        byScope[scope, default: []].append(Entry(token: token, groups: groups, sessionID: id, tags: tags))
        return token
    }

    mutating func finish(token: Int, in scope: String) {
        guard var list = byScope[scope] else { return }
        list.removeAll { $0.token == token }
        byScope[scope] = list.isEmpty ? nil : list
    }

    mutating func clearAll(id: String) {
        for scope in Array(byScope.keys) {
            guard var list = byScope[scope] else { continue }
            list.removeAll { $0.sessionID == id }
            byScope[scope] = list.isEmpty ? nil : list
        }
    }

    func isPending(in scope: String) -> Bool {
        !(byScope[scope]?.isEmpty ?? true)
    }

    func effectiveGroups(_ saved: [ConversationGroup], in scope: String) -> [ConversationGroup] {
        guard let list = byScope[scope] else { return saved }
        for entry in list.reversed() {
            if let groups = entry.groups { return groups }
        }
        return saved
    }

    func effectiveTags(_ saved: [String]?, for sessionID: String, in scope: String) -> [String]? {
        guard let list = byScope[scope] else { return saved }
        for entry in list.reversed() where entry.sessionID == sessionID {
            return entry.tags.isEmpty ? nil : entry.tags
        }
        return saved
    }

    func effectiveSessions(_ sessions: [Session], in scope: String) -> [Session] {
        guard let list = byScope[scope], !list.isEmpty else { return sessions }
        var overrides: [String: [String]?] = [:]
        for entry in list {
            overrides[entry.sessionID] = entry.tags.isEmpty ? nil : entry.tags
        }
        return sessions.map { session in
            guard let nextTags = overrides[session.sessionID] else { return session }
            var copy = session
            copy.tags = nextTags
            return copy
        }
    }
}
