import BeautifulUI
import PersonaKit
import SwiftUI
import UIKit
import PersonaWire
#if os(iOS) && canImport(PersonaNavigationSchedules)
import PersonaNavigationSchedules
#endif

extension AssistantSidebar {
    // MARK: Unified Sidebar Row Builders

    /// Shared leading glyph column for sidebar rows: scales wide SF Symbols into `Theme.Sidebar.glyph` inside
    /// `Theme.Sidebar.glyphColumn` while routing through `Theme.Icon.image(_:)` for icon-language fidelity.
    func sidebarSymbolGlyph(_ symbol: String, weight: Font.Weight? = nil, tint: Color = .primary) -> some View {
        Theme.Icon.image(symbol)
            .resizable()
            .scaledToFit()
            .fontWeight(weight ?? (isShellLayout ? .medium : .regular))
            .foregroundStyle(tint)
            .scaledFrame(width: Theme.Sidebar.glyph, height: Theme.Sidebar.glyph)
            .scaledFrame(width: Theme.Sidebar.glyphColumn)
    }

    /// Single canonical plain-style sidebar row button shared by `extensionRow`, `tabPlaceRow`, `mainButton`,
    /// and `plainActionWithBadge` so spacing, HIG row height (`Theme.Sidebar.row`), vertical padding, selected shade,
    /// hit shape, and plain button style stay 100% consistent across all four entry points.
    func sidebarButtonRow<Leading: View, Title: View, Trailing: View>(
        selected: Bool = false,
        drawsShade: Bool = true,
        action run: @escaping () -> Void,
        @ViewBuilder leading: () -> Leading,
        @ViewBuilder title: () -> Title,
        @ViewBuilder trailing: () -> Trailing
    ) -> some View {
        Button(action: run) {
            HStack(spacing: Theme.Sidebar.gap) {
                leading()
                title()
                Spacer(minLength: 0)
                trailing()
            }
            .padding(.horizontal, rowInset)
            .padding(.vertical, Theme.Sidebar.rowPadding)
            .scaledFrame(minHeight: Theme.Sidebar.row)
            .background {
                if selected && drawsShade { SidebarSelectedShade() }
            }
            .contentShape(.rect)
        }
        .buttonStyle(.plain)
    }

    /// Single BeautifulUI + plain-style sidebar action row shared by `extensionRow` and `actionWithBadge`.
    @ViewBuilder func sidebarActionRow<Badge: View>(
        _ title: String,
        symbol: String,
        selected: Bool = false,
        iconTint: Color = .primary,
        tintOnDuoRegular: Bool = true,
        run: @escaping () -> Void,
        @ViewBuilder badge: () -> Badge
    ) -> some View {
        let badgeContent = badge()
        StyleAdaptiveView {
            BUISidebarRow(title, symbol: Theme.Icon.styled(symbol), isActive: selected, action: run) {
                badgeContent
            }
        } plain: {
            let tint = (tintOnDuoRegular && isDuoRegular) ? (selected ? Theme.accent : iconTint) : Color.primary
            sidebarButtonRow(selected: selected, drawsShade: true, action: run) {
                sidebarSymbolGlyph(symbol, tint: tint)
            } title: {
                Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
            } trailing: {
                badgeContent
            }
            .accessibilityAddTraits(selected ? .isSelected : [])
        }
    }


    func mainButton(_ main: Session?, key: SessionKey?, selected: Bool, drawsShade: Bool = true,
                    treeCounts: DirectionTree.Counts? = nil, treeRunning: Bool = false,
                    pick: (() -> Void)? = nil) -> some View {
        let running = treeRunning || main?.state == .working
        let counts = treeCounts.flatMap(SidebarConversationTaskPresentation.attentionLabel)
        let state = main.flatMap { stateWord($0, under: treeRunning) } ?? (treeRunning ? AgentState.working.label : nil)
        let backgroundActivity = treeRunning && (main?.state == .needsYou || main?.state == .unread)
            ? AgentState.working.label : nil
        return sidebarButtonRow(selected: selected, drawsShade: drawsShade, action: {
            if let pick { pick() } else if let key { open(key) } else { newConversation() }
        }) {
            if treeCounts != nil || envShell?.phoneChats == true {
                PersonaAvatar(size: Theme.Sidebar.glyph)
                    .overlay { if running { WorkingArc(size: Theme.Sidebar.glyphColumn) } }
                    .scaledFrame(width: Theme.Sidebar.glyphColumn)
            } else {
                sidebarSymbolGlyph(Theme.Icon.home)
            }
        } title: {
            Text("Main Chat").font(envShell?.phoneChats == true ? Theme.Font.heading : Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
                .layoutPriority(treeCounts == nil ? 0 : 1)
            if envShell?.phoneChats == true, selected { ThemedIcon(Theme.Icon.done).foregroundStyle(Theme.accent) }
        } trailing: {
            if let treeCounts, let counts {
                SidebarConversationAttention(counts: treeCounts, label: counts)
            }
            if let main, treeCounts == nil || main.state == .unread || (main.state == .needsYou && counts == nil) {
                RowStateMark(state: main.state)
            }
        }
        .accessibilityLabel([String(localized: "Main Chat"), counts, state, backgroundActivity].compactMap { $0 }
            .joined(separator: String(localized: ", ", comment: "Separator between parts of an accessibility label")))
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier("sidebar-main")
        .disabled(key == nil && envModel.assistantConfig == nil)
        .contextMenu {
            let menuLayout = ConversationMenuLayout(envModel.hub)
            if let key {
                // Manual mark as read (#7356): an Unread conversation is read from its row, as from its chat's More menu
                if menuLayout.shows(.markRead,
                                    available: envModel.manualRead(in: key.group) && main?.state == .unread) {
                    Button { envModel.markSeen(key) } label: { Label("Mark as Read", systemImage: Theme.Icon.success) }
                }
                MainConversationMenu(key: key, menuLayout: menuLayout) // Compact context, New Main Chat… (#1762)
                Button {
                    UIPasteboard.general.string = key.sessionID
                    envModel.toast = Toast(String(localized: "Session ID Copied"), style: .success)
                } label: { Label("Copy Session ID [Assistant Sidebar f24fb3]", systemImage: Theme.Icon.id) }
                Button {
                    UIPasteboard.general.string = ChatTrace.shared.text(key) // structure only, to paste into a report
                    envModel.toast = Toast(String(localized: "Diagnostics copied"), style: .success)
                } label: { Label("Copy Diagnostics", systemImage: Theme.Icon.diagnostics) }
                if let main, main.status.isLive {
                    Button(role: .destructive) { sidebarUI.ending = main } label: { Label("End…", systemImage: Theme.Icon.end) }
                }
            }
        }
    }

    /// A place to go; `place`: what it shows beside the Sidebar layout's sidebar, its row shaded while it does.
    @ViewBuilder func action(_ title: String, _ symbol: String, id: String? = nil, count: Int? = nil,
                             badgeLook: CountBadge.Look = .neutral, place: ShellPage? = nil,
                             iconTint: Color = .primary,
                             run: @escaping () -> Void) -> some View {
        let selected = place != nil && place == shownPlace
        actionWithBadge(title, symbol, id: id, selected: selected, iconTint: iconTint, run: run) {
            if let count, count > 0 { CountBadge(count: count, look: badgeLook) }
        }
    }

    @ViewBuilder func actionWithBadge<Badge: View>(_ title: String, _ symbol: String, id: String? = nil,
                                                   selected: Bool = false, iconTint: Color = .primary,
                                                   run: @escaping () -> Void,
                                                   @ViewBuilder badge: () -> Badge) -> some View {
        sidebarActionRow(title, symbol: symbol, selected: selected, iconTint: iconTint, tintOnDuoRegular: true, run: run, badge: badge)
            .accessibilityIdentifier(id ?? "sidebar-" + title)
    }

    func plainActionWithBadge<Badge: View>(_ title: String, _ symbol: String, id: String? = nil,
                                           selected: Bool = false, iconTint: Color = .primary,
                                           run: @escaping () -> Void,
                                           @ViewBuilder badge: () -> Badge) -> some View {
        let tint = isDuoRegular ? (selected ? Theme.accent : iconTint) : Color.primary
        return sidebarButtonRow(selected: selected, drawsShade: true, action: run) {
            sidebarSymbolGlyph(symbol, tint: tint)
        } title: {
            Text(title).font(Theme.Font.body).foregroundStyle(Color.primary).lineLimit(1)
        } trailing: {
            badge()
        }
        .accessibilityAddTraits(selected ? .isSelected : [])
        .accessibilityIdentifier(id ?? "sidebar-" + title)
    }


    /// A section's name, small and gray, with its ⋯ menu on the right when it has one.
    @ViewBuilder func heading<Menu: View>(_ text: String, @ViewBuilder menu: () -> Menu) -> some View {
        let items = menu()
        StyleAdaptiveView {
            BUISidebarHeading(text) {
                if !HeadingMenu.isEmpty(items) {
                    SwiftUI.Menu { items } label: {
                        ThemedIcon(Theme.Icon.more).font(Theme.Font.captionStrong)
                            .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellXS)
                            .contentShape(.rect)
                    }
                    .tint(Color.secondary)
                    .labelOnlyMenu()
                    .accessibilityLabel(String(localized: "More actions for \(text) [Assistant Sidebar f357af]"))
                }
            }
            .scaledFrame(minHeight: HeadingMenu.minHeight(Menu.self))
            .padding(.top, Theme.Space.l)
            .padding(.bottom, Theme.Space.xs)
        } plain: {
            plainHeading(text, items: items)
        }
    }

    private func plainHeading<Menu: View>(_ text: String, items: Menu) -> some View {
        HStack {
            Text(text).font(Theme.Font.caption).foregroundStyle(Color.secondary).accessibilityAddTraits(.isHeader)
            Spacer(minLength: 0)
            if !HeadingMenu.isEmpty(items) {
                SwiftUI.Menu { items } label: {
                    ThemedIcon(Theme.Icon.more).font(Theme.Font.captionStrong).foregroundStyle(.tertiary)
                        .scaledFrame(width: Theme.Size.tapTarget, height: Theme.Size.wellXS)
                        .contentShape(.rect)
                }
                .tint(Color.secondary) // a gray ⋯, not the accent
                .labelOnlyMenu()
                .accessibilityLabel(String(localized: "More actions for \(text) [Assistant Sidebar f357af]"))
            }
        }
        .scaledFrame(minHeight: HeadingMenu.minHeight(Menu.self))
        .padding(.leading, rowInset)
        .padding(.top, Theme.Space.l)
        .padding(.bottom, Theme.Space.xs)
    }


    #if os(iOS) && canImport(PersonaNavigationSchedules)
    @ViewBuilder func shellSyncedPages(openInbox: @escaping () -> Void, onMachines: @escaping () -> Void) -> some View {
        let extensionPlaces = sidebarExtensionPlaces
        let extensionByID = Dictionary(extensionPlaces.map { (SidebarNavigationCatalog.extensionID(for: $0), $0) }, uniquingKeysWith: { first, _ in first })
        let available = SidebarNavigationCatalog.availablePages(
            hasMessages: openMessages != nil,
            hasStarred: openStarred != nil && StarredStore.shared.count != nil,
            hasTodos: TodoStore.shared.isSupported,
            todosSplit: TodosSplit.isOn(in: envModel),
            hasPersonalTodos: TodosSplit.hasPersonalTodos(in: envModel),
            hasHealth: openHealth != nil && hasHealthPlace,
            extensionPages: extensionPlaces
        )
        let nav = SidebarNavigationController.shared
        let enabled = nav.effectiveSidebarEnabled(features: envModel.hubFeatures)
        let legacySidebar = nav.usesLegacySidebarVisibility(features: envModel.hubFeatures)
        let visible = SidebarNavigationCatalog.visiblePages(
            available,
            using: nav.confirmedArrangement,
            sidebarOmitted: nav.effectiveSidebarOmitted(features: envModel.hubFeatures),
            sidebarEnabled: enabled,
            hiddenFallback: envModel.hiddenNavigationPages,
            isLoaded: nav.isLoaded,
            legacySidebar: legacySidebar
        )
        let visibleIDs = Set(visible.map(\.id))
        let hidden = available.filter { !visibleIDs.contains($0.id) }
        ForEach(visible) { page in
            shellSyncedPageRow(page.id, openInbox: openInbox, onMachines: onMachines, extensionByID: extensionByID)
                // the arrangement's editor from the page itself, as a long press offers a list's options (#24252)
                .contextMenu { editPagesButton }
        }
        if let openSettings, showsEntry("settings") {
            action(String(localized: "Settings"), Theme.Icon.settings, id: "sidebar-settings-page", run: openSettings)
                .contextMenu { editPagesButton }
        }
        if isDuoRegular, !hidden.isEmpty {
            Button {
                withAnimation(Theme.Motion.layout) { sidebarUI.morePagesOpen.toggle() }
            } label: {
                HStack(spacing: Theme.Sidebar.gap) {
                    ThemedIcon(sidebarUI.morePagesOpen ? Theme.Icon.collapse : Theme.Icon.more)
                        .font(Theme.Font.secondary)
                        .foregroundStyle(.secondary)
                        .scaledFrame(width: Theme.Sidebar.glyphColumn)
                    Text(String(localized: "More")).font(Theme.Font.secondary).foregroundStyle(.secondary).lineLimit(1)
                    Spacer(minLength: 0)
                    Text("\(hidden.count)").font(Theme.Font.caption).monospacedDigit().foregroundStyle(.tertiary)
                }
                .padding(.horizontal, Theme.Space.m)
                .padding(.vertical, Theme.Sidebar.rowPadding)
                .scaledFrame(minHeight: Theme.Sidebar.row)
                .contentShape(.rect)
            }
            .buttonStyle(.plain)
            .accessibilityIdentifier("sidebar-more-pages")
            if sidebarUI.morePagesOpen {
                ForEach(hidden) { page in
                    shellSyncedPageRow(page.id, openInbox: openInbox, onMachines: onMachines, extensionByID: extensionByID)
                        .contextMenu { editPagesButton }
                }
            }
        }
    }

    #endif
}
