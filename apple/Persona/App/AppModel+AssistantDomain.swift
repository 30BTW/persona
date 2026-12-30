import Foundation
import Observation
import PersonaWire
import SwiftUI

/// App-wide state: thin forwarding bridge to `assistantDomain` (`AssistantDomainStore`) preserving full API compatibility.
extension AppModel {
    var assistantConversations: [Session] {
        assistantDomain.assistantConversations(in: self)
    }

    var archivedConversations: [Session] { assistantLists(for: hub?.group ?? "").archived }

    var healthConversations: [Session] { assistantLists(for: hub?.group ?? "").health }

    var showsHealthDestination: Bool {
        showsHealthDestination(probe: .shared, slots: .shared)
    }

    func showsHealthDestination(probe: HealthExtensionHomeProbe, slots: ExtensionSlots) -> Bool {
        assistantDomain.showsHealthDestination(probe: probe, slots: slots, in: self)
    }

    func hasDefaultHealthExtensionHome(probe: HealthExtensionHomeProbe = .shared, slots: ExtensionSlots = .shared) -> Bool {
        assistantDomain.hasDefaultHealthExtensionHome(probe: probe, slots: slots, in: self)
    }

    var spaceConversations: [Session] { assistantLists(for: hub?.group ?? "").spaces }

    func assistantLists(for group: String) -> AssistantLists {
        assistantDomain.assistantLists(for: group, in: self)
    }

    nonisolated static func syncsZone(_ st: APIClient.AssistantState, device zone: String) -> Bool {
        AssistantDomainStore.syncsZone(st, device: zone)
    }

    nonisolated static func shouldInvalidateAssistantLaunchers(signature: AssistantLauncherSignature,
                                                               lastSignature: AssistantLauncherSignature?,
                                                               lastInvalidation: Date?, hasCachedLaunchers: Bool,
                                                               now: Date) -> Bool {
        AssistantDomainStore.shouldInvalidateAssistantLaunchers(
            signature: signature,
            lastSignature: lastSignature,
            lastInvalidation: lastInvalidation,
            hasCachedLaunchers: hasCachedLaunchers,
            now: now
        )
    }

    func refreshAssistant() async {
        await assistantDomain.refreshAssistant(in: self)
    }

    func refreshDirectionInfo(_ api: APIClient, leaders: [String], generation: Int) async {
        await assistantDomain.refreshDirectionInfo(api, leaders: leaders, generation: generation, in: self)
    }

    func directionTitle(_ d: DirectionTree.Direction) -> String {
        assistantDomain.directionTitle(d)
    }

    func syncNarrowAssistantConfigProperties() {
        assistantDomain.syncNarrowAssistantConfigProperties(scope: conversationOrderScope)
    }

    func syncAssistantLeaderIDs() {
        assistantDomain.syncAssistantLeaderIDs(scope: conversationOrderScope)
    }

    var savedAssistantLeaders: [String] {
        assistantDomain.savedAssistantLeaders
    }

    var assistantLeaders: [String] {
        assistantDomain.assistantLeaders(in: conversationOrderScope)
    }

    var conversationPinsSupported: Bool { assistantDomain.conversationPinsSupported }

    var conversationPinsOrthogonal: Bool { assistantDomain.conversationPinsOrthogonal }

    var savedPinnedConversations: [APIClient.AssistantState.ConversationPin] {
        assistantDomain.savedPinnedConversations
    }

    var pinnedConversations: [APIClient.AssistantState.ConversationPin] {
        assistantDomain.pinnedConversations(in: conversationOrderScope)
    }

    var pinnedConversationIDs: [String] { pinnedConversations.map(\.conversationId) }

    func isConversationPinned(_ id: String) -> Bool {
        assistantDomain.isConversationPinned(id, in: conversationOrderScope)
    }

    func isConversationPinPending(_ id: String) -> Bool {
        assistantDomain.isConversationPinPending(id, in: conversationOrderScope)
    }

    func resolvedPinMachineID(for id: String, override machineID: String? = nil) -> String {
        assistantDomain.resolvedPinMachineID(for: id, override: machineID)
    }

    func isUnlistedConversation(_ id: String) -> Bool {
        assistantDomain.isUnlistedConversation(id, in: self)
    }

    var conversationGroupsEditable: Bool { assistantDomain.conversationGroupsEditable }

    var sidebarConversationGroups: [ConversationGroup] {
        assistantDomain.sidebarConversationGroups(in: conversationOrderScope)
    }

    var isConversationGroupWritePending: Bool {
        assistantDomain.isConversationGroupWritePending(in: conversationOrderScope)
    }

    func sidebarGroupTag(for session: Session) -> String? {
        assistantDomain.sidebarGroupTag(for: session, in: conversationOrderScope)
    }

    func canEditConversationGroup(_ session: Session, tasks: AssistantTaskChats = .none) -> Bool {
        assistantDomain.canEditConversationGroup(session, tasks: tasks, in: self)
    }

    func syncConversationTags(from conversations: [Session], group: String) {
        assistantDomain.syncConversationTags(from: conversations, group: group, in: self)
    }

    func applyConfirmedConversationTags(_ tags: [String]?, for id: String, group: String) {
        assistantDomain.applyConfirmedConversationTags(tags, for: id, group: group, in: self)
    }

    @discardableResult
    func moveConversationToGroup(_ session: Session, group rawGroup: String, color: String? = nil) async -> Bool {
        await assistantDomain.moveConversationToGroup(session, group: rawGroup, color: color, in: self)
    }

    func pinConversation(_ id: String, machineID: String? = nil) async {
        await assistantDomain.pinConversation(id, machineID: machineID, in: self)
    }

    func unpinConversation(_ id: String) async {
        await assistantDomain.unpinConversation(id, in: self)
    }

    func endDirectionAndPin(_ id: String, machineID: String? = nil) async {
        await assistantDomain.endDirectionAndPin(id, machineID: machineID, in: self)
    }

    nonisolated static func shouldRefreshAfterPinError(_ error: Error) -> Bool {
        AssistantDomainStore.shouldRefreshAfterPinError(error)
    }

    func setDirectionLead(_ id: String, _ lead: Bool) async {
        await assistantDomain.setDirectionLead(id, lead, in: self)
    }

    func setSidebarConversationTreeEnabled(_ enabled: Bool) {
        assistantDomain.setSidebarConversationTreeEnabled(enabled, in: self)
    }

    /// A `directions` push or a hello says the tree changed: reads asked within a second of the last such read go as one
    /// read at the end of it (#41159). Each push and each hello started its own, 43.5% of them less than a second after
    /// the one before. A read the app asks for itself (a setting, a filing, none held yet) goes at once.
    func directionTreeChanged(_ api: APIClient) async {
        guard assistantShows(nil), showsPage(of: api) else { return }
        let key = api.group + "|" + api.config.url.absoluteString + "|" + (api.managerID ?? "")
        let reads = directionTreeReads[key] ?? ReadCoalescer(window: Self.directionTreeWindow)
        directionTreeReads[key] = reads
        await reads.run { [weak self] in await self?.refreshDirectionTree(api) }
    }

    nonisolated static let directionTreeWindow: Duration = .seconds(1)

    func refreshDirectionTree(_ from: APIClient? = nil, followLeaders: Bool = true) async {
        await assistantDomain.refreshDirectionTree(from, followLeaders: followLeaders, in: self)
    }

    func retryAssistantLoad() {
        assistantDomain.retryAssistantLoad(in: self)
    }

    var assistantMain: SessionKey? {
        assistantConfig?.mainKey(group: hub?.group ?? "")
    }

    static func followingMainRoute(current: SessionKey?, previous: SessionKey?, updated: SessionKey?,
                                   mainID: String? = nil) -> SessionKey? {
        AssistantDomainStore.followingMainRoute(current: current, previous: previous, updated: updated, mainID: mainID)
    }

    enum ConversationOrigin { case standard, runHistory }

    func openAssistantConversation(_ key: SessionKey, manager: String? = nil, origin: ConversationOrigin = .standard) {
        assistantDomain.openAssistantConversation(key, manager: manager, origin: origin, in: self)
    }

    /// Explicit conversation picks can return to the live end even when the root view stays mounted.
    /// A search result supplies its own message jump before calling the same sidebar closure.
    func pickAssistantConversation(_ key: SessionKey) {
        let returning = key == assistantMain && (assistantRunVisit != nil || assistantCurrent == key)
        if returning { assistantRunVisit = nil }
        assistantCurrent = key
        if returning, messageJump?.key != key || messageJump?.item == nil {
            messageJump = .latest(in: key)
        }
    }

    func dismissAssistantRun(_ key: SessionKey) {
        guard assistantRunVisit == key, assistantCurrent == key, let main = assistantMain else { return }
        pickAssistantConversation(main)
        assistantReveal += 1
    }

    func askPersona(_ text: String) async {
        await assistantDomain.askPersona(text, in: self)
    }

    func warmAssistant(launcher: String?) async {
        await assistantDomain.warmAssistant(launcher: launcher, in: self)
    }

    func readinessChanged() {
        assistantDomain.readinessChanged(in: self)
    }

    func setMainTasksQuiet(_ on: Bool) async {
        await assistantDomain.setMainTasksQuiet(on, in: self)
    }

    func assistantSettingsSaved(_ st: APIClient.AssistantState) {
        assistantDomain.assistantSettingsSaved(st, in: self)
    }

    func beginAssistantSettingsRead() -> Int {
        assistantDomain.beginAssistantSettingsRead()
    }

    @discardableResult
    func assistantSettingsReadSaved(_ st: APIClient.AssistantState, sequence: Int) -> Bool {
        assistantDomain.assistantSettingsReadSaved(st, sequence: sequence, in: self)
    }

    func applyCollaborationRoles(_ state: APIClient.AssistantState, sequence: Int) -> Bool {
        assistantDomain.applyCollaborationRoles(state, sequence: sequence, in: self)
    }

    func setCollaborationRolesManager(_ manager: String?) {
        assistantDomain.setCollaborationRolesManager(manager, in: self)
    }

    nonisolated static func assistantSettingsConcerns(eventManager: String?, shownManager: String?,
                                                      defaultManager: String?, loadedManager: String?) -> Bool {
        AssistantDomainStore.assistantSettingsConcerns(
            eventManager: eventManager,
            shownManager: shownManager,
            defaultManager: defaultManager,
            loadedManager: loadedManager
        )
    }

    func assistantSettingsChanged(manager: String?) {
        assistantDomain.assistantSettingsChanged(manager: manager, in: self)
    }

    nonisolated static func backgroundFolded(placement: Bool?, assistant: Bool?) -> Bool {
        AssistantDomainStore.backgroundFolded(placement: placement, assistant: assistant)
    }

    func backgroundFolded(for group: String?) -> Bool {
        assistantDomain.backgroundFolded(for: group, in: self)
    }

    var mainBackgroundFolded: Bool { backgroundFolded(for: hubGroup) }

    func isBackgroundFoldConversation(_ key: SessionKey) -> Bool {
        assistantDomain.isBackgroundFoldConversation(key, in: self)
    }

    func historySupportsFoldClasses(for group: String?) -> Bool {
        assistantDomain.historySupportsFoldClasses(for: group, in: self)
    }

    func timelineFoldPolicy(for key: SessionKey) -> UIPlacementTimelinePolicy? {
        assistantDomain.timelineFoldPolicy(for: key, in: self)
    }

    func historyFoldQuery(for key: SessionKey) -> UIPlacementTimelineHistoryQuery {
        assistantDomain.historyFoldQuery(for: key, in: self)
    }

    func requestsBackgroundFolds(_ key: SessionKey) -> Bool {
        assistantDomain.requestsBackgroundFolds(key, in: self)
    }

    func setMainBackgroundFolded(_ on: Bool) async {
        await assistantDomain.setMainBackgroundFolded(on, in: self)
    }

    func setInterjectBackground(_ on: Bool) async {
        await assistantDomain.setInterjectBackground(on, in: self)
    }

    func setRoutineRelayReplies(_ on: Bool) async {
        await assistantDomain.setRoutineRelayReplies(on, in: self)
    }

    var recentTaskChats: Bool { assistantDomain.recentTaskChats }

    func setRecentTaskChats(_ on: Bool) async {
        await assistantDomain.setRecentTaskChats(on, in: self)
    }

    func keepConversationOrder(_ order: [String], from api: APIClient) {
        assistantDomain.keepConversationOrder(order, from: api, in: self)
    }

    func keepLeaderOrder(_ order: [String], from api: APIClient) {
        assistantDomain.keepLeaderOrder(order, from: api, in: self)
    }

    func extensionPlacesChanged() {
        assistantDomain.extensionPlacesChanged(in: self)
    }

    var dashboardsOffered: Bool { DashboardsUI.offered(features: hubFeatures, manager: assistantManagerID) }

    func setDashboards(_ on: Bool) async {
        await assistantDomain.setDashboards(on, in: self)
    }

    func isBackgroundSupervisor(_ id: String) -> Bool { assistantDomain.isBackgroundSupervisor(id) }

    func hubChanged() {
        assistantDomain.hubChanged(in: self)
    }

    func assistantManagerChanged(switched: Bool = true) {
        assistantDomain.assistantManagerChanged(switched: switched, in: self)
    }

    func relistAssistant() {
        assistantDomain.relistAssistant(in: self)
    }

    func heldAssistant(_ group: String) -> APIClient.AssistantState? {
        assistantDomain.heldAssistant(group, in: self)
    }

    var healthMachineID: String {
        defaultAssistant.map(\.machineID).flatMap { $0.isEmpty ? nil : $0 } ?? hubMachineID
    }

    var defaultAssistant: APIClient.AssistantState? {
        assistantManagerID == nil ? assistantConfig : assistantByGroup[hub?.group ?? ""]
    }

    func countBadges() {
        assistantDomain.countBadges(in: self)
    }

    func followScope() {
        assistantDomain.followScope(in: self)
    }

    func followNeedsYou() {
        assistantDomain.followNeedsYou(in: self)
    }

    static let needsYouPause: Duration = .seconds(2)

    func readNeedsYou() async {
        await assistantDomain.readNeedsYou(in: self)
    }

    func watchMutes() {
        assistantDomain.watchMutes(in: self)
    }
}
