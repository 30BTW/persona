import SwiftUI

extension EnvironmentValues {
    /// True inside the master list column of `DuoMasterDetail` when split side-by-side (so rows can highlight active selection).
    @Entry var inDuoSplitMaster = false
    /// True inside the detail column of `DuoMasterDetail` when split side-by-side (so detail views float Duo-native
    /// Liquid Glass actions instead of hijacking the enclosing `NavigationStack`'s navigation title and toolbar).
    @Entry var inDuoSplitDetail = false
    /// True inside `DuoMasterDetail` when side-by-side split owns column-scoped Duo chrome (`!sideBars`) and hides
    /// the cross-column outer `NavigationStack` bar so toolbars and search stay inside the master column.
    @Entry var duoSplitChromeActive = false
    /// Callback invoked by a split detail view after deleting or completing an item so the master-detail container can
    /// advance or clear selection instead of leaving a deleted ghost detail behind.
    @Entry var dismissDuoSplitDetail: (() -> Void)? = nil
    /// True inside a `SplitNavigation` whose window horizontalSizeClass is `.regular`, even inside a narrow 320 pt
    /// `NavigationSplitView` sidebar column whose local `horizontalSizeClass` reads `.compact`.
    @Entry var duoRegularWindow = false
}

/// Selection highlight treatment for active rows inside a `DuoMasterDetail` master column.
enum DuoSplitRowHighlight: Equatable, Sendable {
    /// Applies `.listRowBackground(DuoSplitRowStyle.selectionTint)` inside a grouped `List`.
    case listRow
    /// Applies a rounded-control `DuoSplitRowStyle.selectionTint` backdrop behind row content.
    case roundedBackground
}

/// Canonical styling and haptic selection helpers for `DuoMasterDetail` master-column rows.
enum DuoSplitRowStyle {
    /// Unified selection tint (`Theme.accentTint`) shared across all split master-column rows.
    static var selectionTint: Color { Theme.accentTint }

    /// Triggers standard split-row haptic feedback before applying selection.
    static func select(_ action: () -> Void) {
        Haptics.tap()
        action()
    }
}

extension View {
    /// Highlights an active master-column row using `DuoSplitRowStyle.selectionTint` (`Theme.accentTint`).
    @ViewBuilder func duoSplitRowSelected(_ isSelected: Bool, style: DuoSplitRowHighlight = .listRow) -> some View {
        switch style {
        case .listRow:
            self.listRowBackground(isSelected ? DuoSplitRowStyle.selectionTint : nil)
        case .roundedBackground:
            self.background(
                isSelected ? DuoSplitRowStyle.selectionTint : Color.clear,
                in: RoundedRectangle(cornerRadius: Theme.Radius.control, style: .continuous)
            )
        }
    }
}

/// Bridges a master-column row between side-by-side `DuoMasterDetail` split mode (`inDuoSplitMaster == true`,
/// applying `.buttonStyle(.plain)` and unified `Theme.accentTint` selection highlight) and compact navigation.
///
/// Callers supply the split trigger (`split`) and compact link (`compact`) so each page retains its governed
/// navigation surface while sharing the split environment read, selection highlight, and haptic selection contract.
struct DuoSplitRowLink<Split: View, Compact: View>: View {
    @Environment(\.inDuoSplitMaster) private var inSplit
    var isSelected: Bool
    var highlight: DuoSplitRowHighlight = .listRow
    var splitEnabled: Bool = true
    @ViewBuilder var split: () -> Split
    @ViewBuilder var compact: () -> Compact

    var body: some View {
        if inSplit && splitEnabled {
            split()
                .buttonStyle(.plain)
                .duoSplitRowSelected(isSelected, style: highlight)
        } else {
            compact()
        }
    }
}

#if os(iOS)

/// Reusable adaptive two-column master-detail container for iPhone Duo (and iPad) wide screens, modeled on
/// `KnowledgeMapView` (`GeometryReader` width threshold instead of nested `NavigationSplitView`).
///
/// - Strictly gated on `horizontalSizeClass == .regular && width >= minSplitWidth` so compact / folded outer screens
///   and ordinary single-screen iPhones (including landscape) never enter split mode.
/// - Does NOT nest a second `NavigationStack` inside an outer `SplitNavigation` stack; detail views render with
///   `inDuoSplitDetail == true` and float Duo-native Liquid Glass actions + `TopFog` so parent navigation titles,
///   search bars, and toolbars are never hijacked or duplicated.
/// - Under horizontal bars (`!sideBars`), hides the cross-column outer navigation bar when `ownsSplitChrome == true`
///   so the master column owns its title, search, and actions while the detail column starts on the same top baseline.
///   Under iPhone Duo's vertical side bars (`sideBars == true`), preserves the system vertical bar (`WithVerticalBars`).
/// - Distinguishes `autoSelected` vs explicit user selection so folding back to compact clears an auto-preview instead
///   of pushing an unwanted detail page onto the compact navigation stack.
struct DuoMasterDetail<Selection: Hashable, Master: View, Detail: View, Placeholder: View>: View {
    @Environment(\.horizontalSizeClass) private var sizeClass
    @Binding var selection: Selection?
    var minSplitWidth: CGFloat = 580
    /// When true (default for top-level split roots), hides the cross-column outer navigation bar while split under
    /// horizontal bars (`!sideBars`) so master chrome stays scoped to the left column. Set false when embedded inside
    /// a pushed Settings detail stack (`IntegrationsView`) that retains its parent navigation bar.
    var ownsSplitChrome: Bool = true
    /// Optional first item to auto-select when side-by-side split is active and `selection == nil` (aligns with Web
    /// master-detail auto-preview). Never auto-pushes on compact/folded screens.
    var firstSelection: Selection? = nil
    /// Optional handler invoked when a split detail requests dismissal (e.g., item deleted or marked done). Defaults
    /// to clearing `selection`.
    var onDismissDetail: (() -> Void)? = nil
    @ViewBuilder var master: () -> Master
    @ViewBuilder var detail: (Selection) -> Detail
    @ViewBuilder var placeholder: () -> Placeholder

    @State private var autoSelected: Selection?
    @State private var containerWidth: CGFloat = 0

    var body: some View {
        WithVerticalBars { sideBars in
            let isSplit = sizeClass == .regular && containerWidth >= minSplitWidth
            let chromeActive = isSplit && ownsSplitChrome && !sideBars
            Group {
                if isSplit {
                    let listWidth: CGFloat = containerWidth >= 760
                        ? min(max(containerWidth * 0.39, 320), 326)
                        : (containerWidth >= 660
                            ? min(max(containerWidth * 0.45, 324), 356)
                            : min(max(containerWidth * 0.40, 272), 320))
                    HStack(spacing: Theme.Space.flush) {
                        master()
                            .stackSegment()
                            .environment(\.inDuoSplitMaster, true)
                            .environment(\.duoSplitChromeActive, chromeActive)
                            .frame(width: listWidth)
                            .frame(maxHeight: .infinity)
                        Rectangle()
                            .fill(Theme.cardStroke)
                            .frame(width: Theme.Size.hairline)
                            .ignoresSafeArea(edges: [.top, .bottom])
                        Group {
                            if let selection {
                                detail(selection)
                                    .id(selection)
                                    .stackSegment()
                            } else {
                                placeholder()
                                    .stackSegment()
                            }
                        }
                        .environment(\.inDuoSplitDetail, true)
                        .environment(\.duoSplitChromeActive, chromeActive)
                        .environment(\.dismissDuoSplitDetail, onDismissDetail ?? { selection = nil })
                        // Left master list is permanently visible beside this column — suppress SplitPlaceholder's
                        // redundant "Show List" button while keeping outer sidebar navigation intact.
                        .environment(\.splitShowList, nil)
                        .environment(\.splitDetail, SplitDetail(isFirstPage: false, listHidden: false, sideBars: sideBars, roots: false))
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                    }
                    .toolbarVisibility(ownsSplitChrome ? (sideBars ? .visible : .hidden) : .automatic, for: .navigationBar)
                    .toolbar(removing: ownsSplitChrome && sideBars ? .title : nil)
                    .accessibilityIdentifier("duo-master-detail-split")
                } else {
                    master()
                        .stackSegment()
                        .environment(\.inDuoSplitMaster, false)
                        .environment(\.inDuoSplitDetail, false)
                        .environment(\.duoSplitChromeActive, false)
                        .navigationDestination(item: $selection) { item in
                            detail(item).stackSegment()
                        }
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .onGeometryChange(for: CGFloat.self, of: \.size.width) { w in
                if abs(w - containerWidth) >= 1 { containerWidth = w }
            }
            .onChange(of: isSplit, initial: true) { oldSplit, split in
                if split {
                    if selection == nil, let first = firstSelection {
                        autoSelected = first
                        selection = first
                    }
                } else if oldSplit == true {
                    // Folding back to compact/outer display: clear an auto-previewed selection so we never force a
                    // detail push on the compact stack, while preserving any item the user explicitly opened.
                    if let auto = autoSelected, selection == auto {
                        selection = nil
                    }
                    autoSelected = nil
                }
            }
            .onChange(of: selection) { _, newValue in
                if newValue != autoSelected {
                    autoSelected = nil
                }
            }
            .onChange(of: firstSelection) { _, first in
                if isSplit, selection == nil, let first {
                    autoSelected = first
                    selection = first
                }
            }
        }
    }
}

// MARK: - Duo Native Floating Glass Chrome (docs/design/DESIGN_SYSTEM.md 3.12)

/// Compact native Liquid Glass circular icon button (38 pt drawn inside a 44 pt HIG tap target) for column headers
/// and floating split detail actions. Reuses `DuoGlassCircleLabel` so BeautifulUI and Liquid Glass share
/// `.chromeSurface(in: Circle())`.
struct DuoGlassCircleButton: View {
    let symbol: String
    let label: String
    var id: String? = nil
    var tint: Color? = nil
    let action: () -> Void

    var body: some View {
        Button {
            Haptics.tap()
            action()
        } label: {
            DuoGlassCircleLabel(symbol: symbol, tint: tint)
        }
        .chromeCircleControl(label: label, id: id)
    }
}

/// Compact native Liquid Glass circular label for `Menu` controls inside floating Duo split headers.
struct DuoGlassCircleLabel: View {
    let symbol: String
    var tint: Color? = nil

    var body: some View {
        ChromeCircleLabel(symbol: symbol, tint: tint, style: .glass, metrics: .duo)
    }
}

/// Column-scoped Duo-native master header rendered at the top of the left list column when `duoSplitChromeActive`
/// hides the cross-column outer navigation bar. Aligns horizontally with `AssistantSidebar` / `AssistantTopBar`
/// (`AssistantTopBar.topInset`), adds a Back or Show Sidebar glass button only when needed, and never crosses into
/// the trailing detail column.
struct DuoSplitMasterHeader<Leading: View, Trailing: View>: View {
    @Environment(\.dismiss) private var dismiss
    @Environment(\.splitDetail) private var split
    @Environment(\.splitShowList) private var showList
    @Environment(\.leadingIconRailShown) private var leadingRail
    var surfaceColor: Color = Theme.groupedPage
    @ViewBuilder var leading: () -> Leading
    @ViewBuilder var trailing: () -> Trailing

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            if split?.isFirstPage == false {
                DuoGlassCircleButton(symbol: Theme.Icon.back, label: String(localized: "Back"), id: "duo-split-back", action: goBack)
            } else if split?.listHidden == true && !leadingRail {
                DuoGlassCircleButton(symbol: Theme.Icon.sidebar, label: String(localized: "Show Sidebar"), id: "sidebar-show-button") {
                    showList?.show()
                }
            }
            leading()
            Spacer(minLength: Theme.Space.xs)
            GlassGroup(spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.xs) {
                    trailing()
                }
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.top, AssistantTopBar.topInset)
        .padding(.bottom, Theme.Space.xs)
        .frame(minHeight: Theme.Size.tapTarget + Theme.Space.xs)
        .background(alignment: .top) {
            DuoColumnTopFog(surfaceColor: surfaceColor, solid: Theme.Size.tapTarget, fade: Theme.Space.l)
        }
        .accessibilityIdentifier("duo-split-master-header")
    }

    private func goBack() {
        dismiss()
    }
}

/// Column-scoped inline search capsule matching `AssistantSidebar.searchField`, strictly confined to the left master
/// column of a Duo split page so search never spans over the detail column.
struct DuoColumnSearchField: View {
    let prompt: String
    @Binding var text: String
    var onClose: (() -> Void)? = nil
    @FocusState private var focused: Bool

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            SearchCapsuleField(
                prompt: prompt,
                text: $text,
                focused: $focused,
                surface: .chip(height: Theme.Size.wellL),
                font: Theme.Font.secondary,
                iconFont: Theme.Font.secondaryMedium
            )
            if let onClose {
                Button(String(localized: "Cancel"), role: .cancel) {
                    text = ""
                    focused = false
                    onClose()
                }
                .font(Theme.Font.secondary)
                .lineLimit(1)
            }
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.bottom, Theme.Space.s)
        .onAppear {
            if text.isEmpty { focused = true }
        }
        .accessibilityIdentifier("duo-column-search-field")
    }
}

/// Floating Liquid Glass action group + subtle `TopFog` overlaid at the top-trailing corner of a split detail pane
/// whose hero card already displays the item's title (`CoreTaskDetailView`, `TodoDetailView`, `PersonalTodoDetailView`,
/// `KnowledgeDetailView`). Eliminates duplicate title bars, solid strips, and hard `Divider()` lines to reclaim
/// vertical reading height on Duo screens.
struct DuoSplitFloatingActions<Actions: View>: View {
    var surfaceColor: Color = Theme.groupedPage
    @ViewBuilder var actions: () -> Actions

    var body: some View {
        HStack {
            Spacer(minLength: Theme.Space.s)
            GlassGroup(spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.xs) {
                    actions()
                }
            }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.top, AssistantTopBar.topInset)
        .background(alignment: .top) {
            DuoColumnTopFog(surfaceColor: surfaceColor, solid: Theme.Space.xs, fade: Theme.Space.xl)
        }
        .accessibilityIdentifier("duo-split-floating-actions")
    }
}

/// Single-row floating Liquid Glass header + `TopFog` for split detail panes whose body does NOT start with a hero
/// title card (`InboxDetailView`). Replaces opaque web-style bars and hard `Divider()` lines with Duo-native floating
/// chrome so content scrolls smoothly into the top fog.
struct DuoSplitFloatingHeader<Trailing: View>: View {
    static var barHeight: CGFloat { Theme.Size.tapTarget + Theme.Space.s }

    let title: String
    var surfaceColor: Color = Theme.pageBackground
    @ViewBuilder var trailing: () -> Trailing

    init(title: String, surfaceColor: Color = Theme.pageBackground,
         @ViewBuilder trailing: @escaping () -> Trailing = { EmptyView() }) {
        self.title = title
        self.surfaceColor = surfaceColor
        self.trailing = trailing
    }

    var body: some View {
        HStack(spacing: Theme.Space.s) {
            Text(title)
                .font(Theme.Font.heading)
                .foregroundStyle(Color.primary)
                .lineLimit(1)
                .truncationMode(.tail)
            Spacer(minLength: Theme.Space.s)
            GlassGroup(spacing: Theme.Space.xs) {
                HStack(spacing: Theme.Space.xs) {
                    trailing()
                }
            }
        }
        .padding(.horizontal, Theme.Space.l)
        .padding(.top, AssistantTopBar.topInset)
        .frame(height: Self.barHeight, alignment: .top)
        .background(alignment: .top) {
            DuoColumnTopFog(surfaceColor: surfaceColor, solid: Self.barHeight - Theme.Space.s, fade: Theme.Space.xl)
        }
        .accessibilityIdentifier("duo-split-detail-header")
    }
}

/// Reads `duoSplitChromeActive` from *inside* `DuoMasterDetail`'s `master` / `detail` subtree (necessary when the
/// enclosing page defines both `DuoMasterDetail` and its master view in the same struct).
struct DuoSplitChromeReader<Content: View>: View {
    @Environment(\.duoSplitChromeActive) private var active
    @ViewBuilder var content: (Bool) -> Content
    var body: some View { content(active) }
}

/// Pure testable state machine for column-scoped split search expansion and detail top-inset reservation.
nonisolated enum DuoSplitChromeLogic {
    /// Toggles the column-scoped search field open/closed, clearing the query when closing.
    static func toggleSearch(isOpen: inout Bool, query: inout String) {
        isOpen.toggle()
        if !isOpen { query = "" }
    }

    /// True when the column-scoped search capsule should be rendered below the split master header.
    static func showsSearchField(showsSearch: Bool, isOpen: Bool, query: String) -> Bool {
        showsSearch && (isOpen || !query.isEmpty)
    }

    /// Top safe-area inset reserved for floating split detail action chrome.
    static func detailActionsTopInset(active: Bool, reservesTopInset: Bool) -> CGFloat {
        (active && reservesTopInset) ? Theme.Size.tapTarget + Theme.Space.s : 0
    }
}

/// Search toggle handle supplied by `DuoSearchableMasterColumn` to its trailing header actions so each page keeps
/// its own governed search button placement while sharing the search state machine and inline search capsule.
struct DuoSplitSearchHandle {
    let isActive: Bool
    let toggle: () -> Void

    var tint: Color? { isActive ? Theme.accent : nil }
}

/// Column-scoped non-searchable master container for Duo split pages without inline column search (e.g. `DirectionPage`).
/// Owns `DuoSplitMasterHeader` and the column surface backdrop.
struct DuoMasterColumn<Leading: View, Trailing: View, Content: View>: View {
    var surfaceColor: Color = Theme.groupedPage
    @ViewBuilder var leading: () -> Leading
    @ViewBuilder var trailing: () -> Trailing
    @ViewBuilder var content: () -> Content

    var body: some View {
        VStack(spacing: Theme.Space.flush) {
            DuoSplitMasterHeader(surfaceColor: surfaceColor, leading: leading, trailing: trailing)
            content()
        }
        .background { surfaceColor.ignoresSafeArea() }
    }
}

/// Column-scoped searchable master container shared by `CoreTasksListView`, `PersonalTodosView`, `KnowledgeView`,
/// and `InboxView`. Owns the split header, animated search toggle state machine, inline `DuoColumnSearchField`,
/// and surface backdrop.
struct DuoSearchableMasterColumn<Leading: View, Trailing: View, Content: View>: View {
    var surfaceColor: Color = Theme.groupedPage
    let searchPrompt: String
    var showsSearch: Bool = true
    @Binding var query: String
    @ViewBuilder var leading: () -> Leading
    @ViewBuilder var trailing: (DuoSplitSearchHandle) -> Trailing
    @ViewBuilder var content: () -> Content

    @State private var searchOpen = false

    private var searchHandle: DuoSplitSearchHandle {
        DuoSplitSearchHandle(isActive: searchOpen || !query.isEmpty) {
            withAnimation(Theme.Motion.state) {
                DuoSplitChromeLogic.toggleSearch(isOpen: &searchOpen, query: &query)
            }
        }
    }

    var body: some View {
        DuoMasterColumn(surfaceColor: surfaceColor, leading: leading, trailing: {
            trailing(searchHandle)
        }) {
            if DuoSplitChromeLogic.showsSearchField(showsSearch: showsSearch, isOpen: searchOpen, query: query) {
                DuoColumnSearchField(prompt: searchPrompt, text: $query) {
                    withAnimation(Theme.Motion.state) { searchOpen = false }
                }
            }
            content()
        }
    }
}

/// Standard single-line title heading for `DuoSplitMasterHeader`, `DuoMasterColumn`, and `DuoSearchableMasterColumn`.
struct DuoSplitMasterTitle: View {
    let text: String

    var body: some View {
        Text(text)
            .font(Theme.Font.title)
            .foregroundStyle(Color.primary)
            .lineLimit(1)
            .truncationMode(.tail)
    }
}

extension DuoMasterColumn where Leading == DuoSplitMasterTitle {
    init(
        title: String,
        surfaceColor: Color = Theme.groupedPage,
        @ViewBuilder trailing: @escaping () -> Trailing,
        @ViewBuilder content: @escaping () -> Content
    ) {
        self.surfaceColor = surfaceColor
        self.leading = { DuoSplitMasterTitle(text: title) }
        self.trailing = trailing
        self.content = content
    }
}

extension DuoSearchableMasterColumn where Leading == DuoSplitMasterTitle {
    init(
        title: String,
        surfaceColor: Color = Theme.groupedPage,
        searchPrompt: String,
        showsSearch: Bool = true,
        query: Binding<String>,
        @ViewBuilder trailing: @escaping (DuoSplitSearchHandle) -> Trailing,
        @ViewBuilder content: @escaping () -> Content
    ) {
        self.surfaceColor = surfaceColor
        self.searchPrompt = searchPrompt
        self.showsSearch = showsSearch
        self._query = query
        self.leading = { DuoSplitMasterTitle(text: title) }
        self.trailing = trailing
        self.content = content
    }
}

extension View {
    /// Applies `.detailTitle(title)` and `.navigationBarTitleDisplayMode(.inline)` only when NOT rendered inside a
    /// `DuoMasterDetail` split detail pane (where Duo floating chrome owns the detail column without bubbling into
    /// the enclosing `NavigationStack`).
    @ViewBuilder func duoDetailTitle(_ title: String, suppressed: Bool) -> some View {
        if suppressed {
            self
        } else {
            self.detailTitle(title).navigationBarTitleDisplayMode(.inline)
        }
    }

    /// Attaches top-trailing floating Liquid Glass detail chrome (`DuoSplitFloatingActions`), optional top safe-area
    /// inset reservation, and optional split-aware `.duoDetailTitle` in one declarative modifier.
    @ViewBuilder func duoSplitDetailChrome<Actions: View>(
        active: Bool,
        title: String? = nil,
        surfaceColor: Color = Theme.groupedPage,
        reservesTopInset: Bool = true,
        @ViewBuilder actions: @escaping () -> Actions
    ) -> some View {
        let decorated = self
            .safeAreaPadding(.top, DuoSplitChromeLogic.detailActionsTopInset(active: active, reservesTopInset: reservesTopInset))
            .overlay(alignment: .top) {
                if active {
                    DuoSplitFloatingActions(surfaceColor: surfaceColor, actions: actions)
                }
            }
        if let title {
            decorated.duoDetailTitle(title, suppressed: active)
        } else {
            decorated
        }
    }

    /// Attaches a single-row floating Liquid Glass header (`DuoSplitFloatingHeader`) with matching top safe-area
    /// reservation for split detail panes without a hero title card (e.g., `InboxDetailView`).
    @ViewBuilder func duoSplitDetailHeaderChrome<Trailing: View>(
        active: Bool,
        title: String,
        surfaceColor: Color = Theme.pageBackground,
        @ViewBuilder trailing: @escaping () -> Trailing
    ) -> some View {
        if active {
            self
                .safeAreaPadding(.top, DuoSplitFloatingHeader<EmptyView>.barHeight)
                .overlay(alignment: .top) {
                    DuoSplitFloatingHeader(title: title, surfaceColor: surfaceColor, trailing: trailing)
                }
        } else {
            self
        }
    }
}
#endif
