import SwiftUI

/// Health's home as a place of the shell (#24916, `ShellRoute.health`), so its card opens inside More and keeps the
/// tab bar, as every other card does.
///
/// Entry routing (#41753, part of #38391):
/// - Takes over with the official `health/home` extension page when the default Manager advertises it on a supported
///   declarative UI protocol version, while keeping companion switching to the legacy Health workspace and permanent
///   read-only history on iOS.
/// - Automatically falls back to the legacy `health` module view (`HealthView`) for older or unmigrated Managers,
///   Demo mode, or when `health/home` reports unsupported at runtime.
/// - Shows permanent host-owned read-only Health history, checkup reports, past conversations, health memory, and
///   NDJSON export when Health is disabled or uninstalled with data retained.
struct HealthPlacePage: View {
    @Environment(AppModel.self) private var model
    @Environment(\.shell) private var shell
    @Environment(AssistantStarterPicks.self) private var windowPicks: AssistantStarterPicks?
    /// A page built outside `RootView` (a test, a preview) keeps picks of its own rather than finding none.
    @State private var ownPicks = AssistantStarterPicks()
    @State private var failedStart = FailedStart.shared
    var extensionProbe: HealthExtensionHomeProbe = .shared
    @State private var selectedTab: HealthPlaceRouteTab = .extensionHome
    /// Permission mode for new conversations ("" = the launcher's own), as the Assistant page remembers it.
    @StoredValue("assistant.newMode") private var starterMode = ""

    private var picks: AssistantStarterPicks { windowPicks ?? ownPicks }
    private var page: ModuleShellPlace? { Modules.registry.shellPage(id: SidebarRoute.healthPage) }
    private var failed: FailedStart.Message? { failedStart.own(space: Session.healthSpace) }

    private var probeScope: HealthExtensionHomeProbe.ScopeKey {
        HealthExtensionHomeProbe.scope(for: model)
    }

    private var routeMode: HealthPlaceRouteMode {
        HealthPlaceRouteResolver.resolve(HealthPlaceRouteInput(
            isDemo: model.isDemo,
            connected: model.hub != nil && !model.hubFeatures.isEmpty,
            features: model.hubFeatures,
            hasLegacyModulePage: page != nil,
            hasExtensionHomeSlot: extensionProbe.hasExtensionHome,
            extensionSlotsReady: extensionProbe.ready,
            extensionHomeUnsupported: extensionProbe.extensionHomeUnsupported
        ))
    }

    var body: some View {
        content
            .devScreen("health")
            .tabActiveTask(id: probeScope) {
                await extensionProbe.probe(scope: probeScope)
            }
            .onChange(of: ExtensionSlots.shared.loadedCatalog) { _, _ in
                extensionProbe.syncFromSharedSlots(scope: probeScope)
            }
            .onChange(of: routeMode) { _, mode in
                if !HealthPlaceRouteResolver.isTabAvailable(selectedTab, in: mode, hasLegacyModulePage: page != nil) {
                    selectedTab = HealthPlaceRouteResolver.defaultTab(for: mode)
                }
            }
    }

    @ViewBuilder private var content: some View {
        switch routeMode {
        case .extensionHome:
            extensionHomeView
        case .legacy:
            if let page {
                legacyPageView(page, besideExtensionHome: false)
            } else {
                HealthReadOnlyHistoryView(showsDisabledBanner: true, showsCompanionSections: true)
            }
        case .readOnlyHistory:
            HealthReadOnlyHistoryView(showsDisabledBanner: true, showsCompanionSections: true)
        }
    }

    @ViewBuilder private var extensionHomeView: some View {
        #if os(iOS)
        let tabs = HealthPlaceRouteResolver.availableTabs(for: .extensionHome, hasLegacyModulePage: page != nil)
        let activeTab = tabs.contains(selectedTab) ? selectedTab : .extensionHome
        VStack(spacing: 0) {
            CapsuleFilterBar(
                items: tabs.map { tab in
                    CapsuleFilterItemData(id: tab.rawValue, title: tabTitle(tab))
                },
                selection: activeTab.rawValue,
                choose: { raw in
                    guard let next = HealthPlaceRouteTab(rawValue: raw) else { return }
                    selectedTab = next
                },
                scrollID: "health.route.tabs",
                itemIDPrefix: "health.route.tab.",
                showsTrailing: false
            ) {
                EmptyView()
            }
            .padding(.horizontal, Theme.Space.page)
            .padding(.vertical, Theme.Space.xs)
            .background(Theme.groupedPage)

            switch activeTab {
            case .extensionHome:
                extensionHomePage
            case .workspace:
                if let page {
                    legacyPageView(page, besideExtensionHome: true)
                } else {
                    extensionHomePage
                }
            case .history:
                HealthReadOnlyHistoryView(
                    showsDisabledBanner: false,
                    showsCompanionSections: false,
                    embedsNavigationTitle: false
                )
            }
        }
        .background(Theme.groupedPage)
        .pageTitle(String(localized: "Health"))
        #else
        extensionHomePage
        #endif
    }

    private var extensionHomePage: some View {
        ExtensionPageView(
            plugin: HealthExtensionRoute.extensionID,
            ui: HealthExtensionRoute.homeUIID,
            title: String(localized: "Health"),
            group: model.hubGroup,
            manager: nil,
            onUnsupported: { extensionProbe.markExtensionHomeUnsupported() }
        )
    }

    private func legacyPageView(_ page: ModuleShellPlace, besideExtensionHome: Bool) -> some View {
        let multi = model.managerRoster?.isMulti == true
        return page.page(PersonaHostApp.ShellContext(
            disabled: shell?.starting == true || failed != nil,
            launcher: picks.healthLauncherBinding(multi: multi),
            launcherModel: picks.healthModelBinding(multi: multi),
            mode: $starterMode,
            effort: picks.effortBinding(in: Session.healthSpace),
            send: { text, images in hand(SpaceStartAsk(text: text, images: images, space: Session.healthSpace)) },
            failed: failed,
            resend: { if let m = failed { hand(SpaceStartAsk(text: m.text, images: m.images, space: Session.healthSpace, resending: m)) } },
            delete: { deleteFailedStart(failed, in: model) },
            besideExtensionHome: besideExtensionHome))
    }

    private func tabTitle(_ tab: HealthPlaceRouteTab) -> String {
        switch tab {
        case .extensionHome: String(localized: "Health")
        case .workspace: String(localized: "Workspace")
        case .history: String(localized: "History")
        }
    }

    /// Hands the first message to the Assistant page and goes there, leaving More at its cards: the conversation comes
    /// up where every new one does.
    private func hand(_ ask: SpaceStartAsk) {
        guard model.loadsHealth, let shell else { return }
        shell.leaveMoreToRoot()
        shell.select(0, animated: false)
        shell.startInSpace(ask)
    }
}

/// Read-only Health history surface shown when Health is switched off or uninstalled with data retained.
struct HealthConversationHistory: View {
    var body: some View {
        HealthReadOnlyHistoryView(showsDisabledBanner: true, showsCompanionSections: true)
    }
}

/// Delete on a first message that did not start, wherever the page drawing it is (#4626): it goes, and Undo puts it
/// back on that page. Shared by the Assistant page and a space's own place, which both draw one.
@MainActor func deleteFailedStart(_ m: FailedStart.Message?, in model: AppModel, store: FailedStart = .shared) {
    model.readiness.failure = nil
    guard let m else { return }
    withAnimation(Theme.Motion.standard) { store.clear { $0 == m } }
    model.toast = .messageDeleted {
        withAnimation(Theme.Motion.standard) { store.fail(m) }
    }
}
