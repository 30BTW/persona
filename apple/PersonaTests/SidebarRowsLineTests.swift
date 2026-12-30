import SwiftUI
import PersonaWire
import Testing
import UIKit
@testable import Persona

/// The Sidebar layout's column lines its head and main conversation up with the list's rows (`AssistantSidebarUI.rowsLeading`,
/// measured on a row in the list). An iPhone Duo grown from split screen to full screen while an Agent's reply streamed
/// froze until the watchdog ended it (#12318): the list's frame swung between two widths 9 pt apart for ever inside one
/// layout pass, because the measured line moved the head, the head moved the list, and the list moved the line.
@MainActor struct SidebarRowsLineTests {
    /// A measure that only swings back to the one before it is the layout answering its own write, and is not written.
    @Test func aMeasureThatSwingsBackIsNotWrittenAgain() {
        var line = LayoutEchoGuard()
        let written = [(72.3, 0.0), (72.4, 0.01), (81.7, 0.02), (72.3, 0.03), (81.7, 0.04)].map { line.accepts($0.0, now: $0.1) }
        // The first line; the same line again; a new one; back to the one before at once (the echo the Duo looped on);
        // the line it kept.
        #expect(written == [true, false, true, false, false])
    }

    /// A real change is written: a new line, or the old one again after a while (turned there and back).
    @Test func aRealChangeIsWritten() {
        var line = LayoutEchoGuard()
        let written = [(16.0, 0.0), (88.0, 0.1), (16.0, 2.0), (24.0, 2.1)].map { line.accepts($0.0, now: $0.1) }
        #expect(written == [true, true, true, true])
    }

    /// However far in the line stands, the head and the main row never make the column wider than it is offered, so the
    /// line cannot move the list it is measured in (the frame the device's log showed swinging).
    @Test func theLineNeverMovesTheList() throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let model = AppModel(stateFolder: FileManager.default.temporaryDirectory.appending(path: "rows-line-" + UUID().uuidString))
        let state = UnifiedSidebar()
        let column = UnifiedSidebarColumn(state: state) { rows in
            List { if let rows { rows } }.listStyle(.plain)
        }
        let host = UIHostingController(rootView: column.environment(model))
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 320, height: 640)
        window.rootViewController = host
        window.isHidden = false
        defer { window.isHidden = true }
        func listFrame() throws -> CGRect {
            window.layoutIfNeeded()
            let list = try #require(Self.collectionView(in: host.view), "no list in the column")
            return list.convert(list.bounds, to: window)
        }
        let before = try listFrame()
        // The line far past the column's edge: a head or a main row standing on it would widen the column.
        state.ui.placeRows(at: 400)
        let after = try listFrame()
        #expect(abs(after.minX - before.minX) < 0.5 && abs(after.width - before.width) < 0.5,
                "the list moved from \(before) to \(after) when the line moved")
        #expect(after.width <= 320.5, "the list took \(after.width) pt of a 320 pt column")
    }

    private static func collectionView(in view: UIView) -> UICollectionView? {
        if let list = view as? UICollectionView { return list }
        for sub in view.subviews { if let list = collectionView(in: sub) { return list } }
        return nil
    }

    /// Out-of-range `List` cell geometry spikes (e.g. 60–80 pt global safe-area fallback during page switches) are
    /// rejected before reaching `LayoutEchoGuard`, preventing the top-left Assistant header from jumping right or
    /// locking out subsequent genuine insets. Expanded Duo regular sidebars always keep a deterministic leading inset.
    @Test func rowsLeadingRejectsGlobalSafeAreaSpikesAndKeepsDuoHeaderAligned() {
        let ui = AssistantSidebarUI()
        ui.placeRows(at: Theme.Space.s) // 8 pt nominal plain-list row inset
        #expect(ui.rowsLeading == Theme.Space.s)

        // Transient safe-area / global coordinate spikes must never overwrite `rowsLeading` or poison echo guard.
        for bogus: CGFloat in [-16, 60, 76, 84, 400, .nan, .infinity] {
            ui.placeRows(at: bogus)
            #expect(ui.rowsLeading == Theme.Space.s, "bogus inset \(bogus) must be rejected")
        }

        // A genuine in-range change immediately after rejected spikes is still accepted.
        ui.placeRows(at: Theme.Space.l)
        #expect(ui.rowsLeading == Theme.Space.l)

        // Expanded Duo regular sidebar ignores dynamic `rowsLeading` and stays locked to the Main Chat tile alignment.
        let expectedDuoLeading = Theme.Space.l
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: nil, duoRegular: true, alignedColumn: false)
            == Theme.Space.s + AssistantSidebar.headShift)
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: nil, duoRegular: true) == expectedDuoLeading)
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: 76, duoRegular: true) == expectedDuoLeading)
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: Theme.Space.l, duoRegular: true) == expectedDuoLeading)

        // Non-Duo layouts still accept valid in-range measurements and fall back safely on out-of-range values.
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: Theme.Space.s, duoRegular: false) == Theme.Space.s + AssistantSidebar.headShift)
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: 76, duoRegular: false) == Theme.Space.xl)
        #expect(AssistantSidebar.unifiedHeaderLeading(rowsLeading: -4, duoRegular: false) == Theme.Space.xl)
    }

    /// The sidebar top-left fold button stays borderless (no circular glass/fill frame) with a 44 pt tap target.
    @Test func sidebarFoldButtonIsBorderlessWithComfortableTapTarget() throws {
        let appleRoot = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let source = try String(contentsOf: appleRoot.appending(path: "Persona/Views/Assistant/AssistantSidebar.swift"), encoding: .utf8)
        let marker = try #require(source.range(of: "if part == .header {"))
        let end = try #require(source.range(of: "} else if besideBar {", range: marker.upperBound..<source.endIndex))
        let snippet = String(source[marker.lowerBound..<end.lowerBound])
        #expect(!snippet.contains("AssistantTopBar.circle("), "fold button must not wrap in circular glass surface")
        #expect(snippet.contains("Theme.Size.tapTarget"))
        #expect(snippet.contains(".contentShape(.rect)"))
        #expect(snippet.contains("sidebar-fold-column"))
    }

    /// Coordinated sidebar ↔ `DuoLeadingIconRail` transition moves the divider monotonically (`320 ↔ 56`),
    /// never shows the rail alongside a half-collapsed sidebar, and keeps portrait overlay detail stationary.
    @Test func coordinatedSidebarRailTransitionIsMonotonicWithoutOverlap() {
        #expect(SplitColumnState.shouldUseCoordinatedToggle(hasLeadingRail: true, reduceMotion: false, hasSplit: true))
        #expect(!SplitColumnState.shouldUseCoordinatedToggle(hasLeadingRail: false, reduceMotion: false, hasSplit: true))
        #expect(!SplitColumnState.shouldUseCoordinatedToggle(hasLeadingRail: true, reduceMotion: true, hasSplit: true))
        #expect(!SplitColumnState.shouldUseCoordinatedToggle(hasLeadingRail: true, reduceMotion: false, hasSplit: false))

        let landscape = SplitRailTransitionGeometry(totalWidth: 951, sidebarWidth: 320, railWidth: 56, beside: true)
        let start = landscape.frame(progress: 0, expanding: false)
        let mid = landscape.frame(progress: 0.5, expanding: false)
        let end = landscape.frame(progress: 1, expanding: false)

        // Collapse start: full sidebar open, rail completely hidden, detail at 320.
        #expect(start.dividerX == 320)
        #expect(start.sidebarAlpha == 1)
        #expect(start.railAlpha == 0)
        #expect(start.detailLeadingX == 320)

        // Mid-collapse: rail is still hidden (zero rail + half-sidebar overlap) and detail has monotonically expanded.
        #expect(mid.dividerX == 188)
        #expect(mid.railAlpha == 0)
        #expect(mid.sidebarAlpha == 1)
        #expect(mid.detailLeadingX == 188)
        #expect(mid.detailLeadingX < start.detailLeadingX)

        // Collapse end: exact rail landing at 56 pt, sidebar gone, rail fully visible.
        #expect(end.dividerX == 56)
        #expect(end.sidebarAlpha == 0)
        #expect(end.railAlpha == 1)
        #expect(end.detailLeadingX == 56)

        // Monotonic sweep across 20 steps: divider and detail leading edge never reverse or jump.
        var lastDivider = CGFloat.infinity
        for step in 0...20 {
            let f = landscape.frame(progress: CGFloat(step) / 20, expanding: false)
            #expect(f.dividerX <= lastDivider + 0.001)
            #expect(f.detailLeadingX == f.dividerX)
            lastDivider = f.dividerX
        }

        // Expand is the clean mirror from 56 → 320.
        let expStart = landscape.frame(progress: 0, expanding: true)
        let expMid = landscape.frame(progress: 0.5, expanding: true)
        let expEnd = landscape.frame(progress: 1, expanding: true)
        #expect(expStart.dividerX == 56 && expStart.railAlpha == 1 && expStart.sidebarAlpha == 0)
        #expect(expMid.dividerX == 188 && expMid.railAlpha == 0 && expMid.sidebarAlpha == 1)
        #expect(expEnd.dividerX == 320 && expEnd.railAlpha == 0 && expEnd.sidebarAlpha == 1)

        // Portrait overlay (`beside == false`): detail leading edge stays fixed at 56 pt across the entire fold (zero reflow).
        let portrait = SplitRailTransitionGeometry(totalWidth: 669, sidebarWidth: 320, railWidth: 56, beside: false)
        for step in 0...10 {
            let f = portrait.frame(progress: CGFloat(step) / 10, expanding: false)
            #expect(f.detailLeadingX == 56)
        }
        // Zero-rail mode (`railWidth == 0`): sidebar slides cleanly at full opacity from 0 ↔ 320 without crossfade.
        let zeroRail = SplitRailTransitionGeometry(totalWidth: 951, sidebarWidth: 320, railWidth: 0, beside: true)
        let zStart = zeroRail.frame(progress: 0, expanding: true)
        let zMid = zeroRail.frame(progress: 0.5, expanding: true)
        let zEnd = zeroRail.frame(progress: 1, expanding: true)
        #expect(zStart.dividerX == 0 && zStart.railAlpha == 0 && zStart.sidebarAlpha == 1)
        #expect(zMid.dividerX == 160 && zMid.railAlpha == 0 && zMid.sidebarAlpha == 1)
        #expect(zEnd.dividerX == 320 && zEnd.railAlpha == 0 && zEnd.sidebarAlpha == 1)
    }

    @Test func duoSidebarDensityAdaptiveGridAndThresholdCollapse() {
        #expect(Theme.Size.sidebarPhone == 320)
        #expect(669 - Theme.Size.sidebarPhone < Theme.Size.splitPageMinPhone, "Duo portrait keeps overlay posture")
        #expect(951 - Theme.Size.sidebarPhone >= Theme.Size.splitPageMinPhone, "Duo landscape keeps side-by-side posture")

        // Adaptive nav grid fits 1..5 entries on a single compact row and wraps to 4 columns for 6+.
        #expect(AssistantSidebar.duoGridColumnCount(for: 1) == 1)
        #expect(AssistantSidebar.duoGridColumnCount(for: 4) == 4)
        #expect(AssistantSidebar.duoGridColumnCount(for: 5) == 5)
        #expect(AssistantSidebar.duoGridColumnCount(for: 6) == 4)
        #expect(AssistantSidebar.duoGridColumnCount(for: 8) == 4)

        for (width, threshold) in [(Theme.Size.sidebarPhone, Theme.Split.phoneCollapseThreshold),
                                   (Theme.Size.sidebar, Theme.Split.padCollapseThreshold)] {
            let rail = Theme.Shell.tabBarItemWidth
            let model = SidebarDragResizeModel(collapseThreshold: threshold, defaultWidth: width, railWidth: rail)
            let armed = model.sample(startWidth: width, dx: threshold - width - 1, opening: false)
            #expect(armed.collapseArmed && armed.scrimAlpha == Theme.Split.collapseScrim)
            let fling = Theme.Split.fling + 1
            let collapsed = SidebarDragResizeModel.Outcome.collapse(landingLine: rail)
            #expect(model.outcome(line: armed.line, velocity: fling, opening: false, beside: false) == .expand)
            #expect(model.outcome(line: armed.line, velocity: fling, opening: false, beside: true) == collapsed)
            for beside in [false, true] {
                #expect(model.outcome(line: armed.line, velocity: 0, opening: false, beside: beside) == collapsed)
                for line in [threshold, threshold + 1, width - 1, width, width + 40] {
                    let sample = model.sample(startWidth: width, dx: line - width, opening: false)
                    #expect(sample.line == min(line, width) && !sample.collapseArmed && sample.scrimAlpha == 0)
                    #expect(model.outcome(line: sample.line, velocity: 0, opening: false, beside: beside) == .expand)
                }
                #expect(model.outcome(line: width, velocity: -fling, opening: false, beside: beside) == collapsed)
                let halfway = (width + rail) / 2
                #expect(model.outcome(line: halfway, velocity: 0, opening: true, beside: beside) == collapsed)
                #expect(model.outcome(line: halfway + 1, velocity: 0, opening: true, beside: beside) == .expand)
            }
        }
    }
}

/// The regular Duo header has only the whole-section fold and New Chat. Group folds stay in the list;
/// pin capability, an empty list and a saved fold must never introduce another header control.
@MainActor @Suite(.serialized)
struct DuoChatsHeadingTests {
    enum Content: CaseIterable { case pinned, legacy, empty }

    @Test(arguments: Content.allCases, [(false, false), (false, true), (true, false), (true, true)])
    func headingAndGroupFolds(content: Content, presentation: (Bool, Bool)) async throws {
        let (regular, folded) = presentation
        try automation(true)
        defer { try? automation(false) }
        let keys = ["sidebar.fold.chats", "sidebar.fold.directions", "assistant.sidebar.recent.folded"]
        let saved = keys.map { UserDefaults.standard.object(forKey: $0) }
        defer {
            for (key, value) in zip(keys, saved) {
                if let value { UserDefaults.standard.set(value, forKey: key) }
                else { UserDefaults.standard.removeObject(forKey: key) }
            }
        }
        let chatsFold = StoredValue(wrappedValue: false, keys[0])
        let directionsFold = StoredValue(wrappedValue: false, keys[1])
        let recentFold = StoredValue(wrappedValue: false, keys[2])
        chatsFold.wrappedValue = folded
        directionsFold.wrappedValue = false
        recentFold.wrappedValue = false

        let folder = FileManager.default.temporaryDirectory.appending(path: "duo-heading-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        defer { try? FileManager.default.removeItem(at: folder) }
        model.forgetRestoredForTests()
        model.apiForTests = FakeHub().client
        let pins = content == .pinned
        let leaders = content == .empty ? "[]" : #"["direction"]"#
        let settings = """
        {"machine_id":"hub","launcher":"claude","cwd":"/work","conversations":[],
         "leaders":\(leaders),"conversation_pins_supported":\(pins),"conversation_pins_orthogonal":\(pins),
         "pinned_conversations":[{"conversation_id":"direction","machine_id":"hub"}]}
        """
        model.assistantSettingsSaved(try JSON.decoder.decode(APIClient.AssistantState.self, from: Data(settings.utf8)))
        if content != .empty {
            let sessions = try ["direction", "recent"].map { id in
                try JSON.decoder.decode(Session.self, from: Data("""
                {"machine_id":"hub","session_id":"\(id)","title":"\(id)","assistant":true,
                 "status":"idle","state":"idle","updated_at":"2026-12-27T00:00:00Z"}
                """.utf8))
            }
            model.applySessions([MachineRef(group: "", id: "hub"): sessions])
            #expect(model.assistantConversations.count == 2)
        }
        var created = 0
        let sidebar = AssistantSidebar(current: nil, open: { _ in }, openDirectionAgent: { _ in },
                                       newConversation: { created += 1 }, openProfile: {}, openRoutines: {},
                                       openKnowledge: {}, openSettings: nil, drawer: nil, part: .rows)
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView:
            List { sidebar }.listStyle(.plain).frame(width: 360)
                .environment(model).environment(\.duoRegularWindow, regular))
        window.makeKeyAndVisible()
        defer { window.isHidden = true }
        func elements() -> [RuntimeCLI.Element] {
            window.layoutIfNeeded()
            return RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
        }
        func find(_ id: String) -> RuntimeCLI.Element? { elements().first { $0.id == id } }
        func settle() async throws { try await Task.sleep(for: .milliseconds(300)); window.layoutIfNeeded() }
        try await settle()
        let heading = try #require(find("sidebar-fold-chats"))
        #expect(heading.value == String(localized: folded ? "Collapsed" : "Expanded"))
        #expect(find("sidebar-chats-filter-toggle") == nil, "the redundant header control stays removed")
        #expect((find("sidebar-chats-add") != nil) == regular, "compact keeps its existing header")
        if regular {
            try #require(find("sidebar-chats-add")?.object.accessibilityActivate() == true)
            #expect(created == 1)
        }
        if folded {
            #expect(find("sidebar-conversation") == nil)
            #expect(find("sidebar-directions-fold") == nil)
            #expect(find("sidebar-recent-fold") == nil)
            try #require(heading.object.accessibilityActivate())
            try await settle()
            #expect(!chatsFold.wrappedValue)
        }
        if content != .empty {
            #expect(find("sidebar-conversation") != nil, "opening the heading restores its chats")
            #expect((find("sidebar-directions-fold") != nil) == (regular && content == .legacy))
            if regular && content == .legacy {
                try #require(find("sidebar-directions-fold")?.object.accessibilityActivate() == true)
                try await settle()
                #expect(directionsFold.wrappedValue)
                #expect(find("sidebar-recent-fold") != nil, "folding directions leaves Recent available")
                try #require(find("sidebar-directions-fold")?.object.accessibilityActivate() == true)
                try await settle()
                #expect(!directionsFold.wrappedValue)
            }
            let recent = try #require(find("sidebar-recent-fold"))
            let collapse = try #require(recent.object.accessibilityCustomActions?.first {
                $0.name == String(localized: "Collapse")
            })
            try #require(collapse.actionHandler?(collapse) == true)
            try await settle()
            #expect(recentFold.wrappedValue, "Recent keeps its own fold")
        } else {
            #expect(find("sidebar-conversation") == nil)
            #expect(find("sidebar-directions-fold") == nil)
        }
        try #require(find("sidebar-fold-chats")?.object.accessibilityActivate() == true)
        try await settle()
        #expect(chatsFold.wrappedValue)
        #expect(find("sidebar-conversation") == nil)
        #expect(find("sidebar-directions-fold") == nil)
        #expect(find("sidebar-recent-fold") == nil)
    }

    /// Unfolded iPhone Duo landscape (`isPhone`, regular width, `sideBars`, not drawer) shares one tight bottom
    /// baseline across the left sidebar footer and right chat composer, while compact iPhones, folded Duo outer
    /// cover displays, unfolded Duo portrait, and iPads remain completely untouched.
    @Test func duoExpandedLandscapeBottomLayoutAlignsColumnsAndLeavesOtherPosturesUntouched() {
        // Active ONLY on unfolded iPhone Duo landscape.
        #expect(DuoExpandedBottomLayout.isActive(isPhone: true, isRegularWidth: true, sideBars: true, inDrawer: false))
        // Zero regression on all other postures.
        #expect(!DuoExpandedBottomLayout.isActive(isPhone: true, isRegularWidth: false, sideBars: false, inDrawer: false), "compact iPhone")
        #expect(!DuoExpandedBottomLayout.isActive(isPhone: true, isRegularWidth: false, sideBars: true, inDrawer: false), "folded Duo outer screen")
        #expect(!DuoExpandedBottomLayout.isActive(isPhone: true, isRegularWidth: true, sideBars: false, inDrawer: false), "unfolded Duo portrait")
        #expect(!DuoExpandedBottomLayout.isActive(isPhone: false, isRegularWidth: true, sideBars: true, inDrawer: false), "iPad")
        #expect(!DuoExpandedBottomLayout.isActive(isPhone: true, isRegularWidth: true, sideBars: true, inDrawer: true), "drawer")

        // Tightened resting bottom clearance clears the Home Indicator and display corners without stacking 34 + 8 pt.
        let withIndicator = DuoExpandedBottomLayout.restingBottomClearance(windowSafeBottom: 34)
        let withoutIndicator = DuoExpandedBottomLayout.restingBottomClearance(windowSafeBottom: 0)
        #expect(withIndicator == Theme.Space.l + Theme.Space.xs)
        #expect(withoutIndicator == Theme.Space.l)

        // Chat composer bottom padding: tightened on Duo landscape at rest, compact above docked keyboard, unchanged elsewhere.
        #expect(DuoExpandedBottomLayout.chatFooterBottomPadding(duoLandscapeClearance: withIndicator, composerTyping: false) == withIndicator)
        #expect(DuoExpandedBottomLayout.chatFooterBottomPadding(duoLandscapeClearance: nil, composerTyping: true) == Theme.Space.xs)
        #expect(DuoExpandedBottomLayout.chatFooterBottomPadding(duoLandscapeClearance: nil, composerTyping: false) == Theme.Space.s)

        // Left sidebar footer aligns optically on the composer midline (44 pt pills + 2 pt = 48 pt composer) and never clips at 0 safe area.
        let sidebarLandscape = DuoExpandedBottomLayout.sidebarFooterBottomPadding(duoLandscapeSafeBottom: 34, isDuoRegularSidebar: true)
        #expect(sidebarLandscape == withIndicator + Theme.Space.xxs)
        let sidebarZeroSafe = DuoExpandedBottomLayout.sidebarFooterBottomPadding(duoLandscapeSafeBottom: 0, isDuoRegularSidebar: true)
        #expect(sidebarZeroSafe == withoutIndicator + Theme.Space.xxs)
        // Duo portrait / iPad and compact keep existing paddings.
        #expect(DuoExpandedBottomLayout.sidebarFooterBottomPadding(duoLandscapeSafeBottom: nil, isDuoRegularSidebar: true) == Theme.Space.s)
        #expect(DuoExpandedBottomLayout.sidebarFooterBottomPadding(duoLandscapeSafeBottom: nil, isDuoRegularSidebar: false) == Theme.Space.m)

        // Floating transcript overlap avoids double-counting `paneSafeBottom` when container bottom safe area is ignored.
        #expect(DuoExpandedBottomLayout.floatingUnderFooter(footerHeight: 80, paneSafeBottom: 34, ignoresContainerBottomSafeArea: true) == 80)
        #expect(DuoExpandedBottomLayout.floatingUnderFooter(footerHeight: 80, paneSafeBottom: 34, ignoresContainerBottomSafeArea: false) == 114)

        // Left sidebar bottom clearance when the footer is relocated to `DuoTrailingActionRail` (#48627).
        #expect(DuoExpandedBottomLayout.sidebarBottomPaddingWithoutFooter(duoLandscapeSafeBottom: 34) == withIndicator)
        #expect(DuoExpandedBottomLayout.sidebarBottomPaddingWithoutFooter(duoLandscapeSafeBottom: 0) == withoutIndicator)
        #expect(DuoExpandedBottomLayout.sidebarBottomPaddingWithoutFooter(duoLandscapeSafeBottom: nil) == Theme.Space.flush)
    }

    /// `DuoTrailingActionRailLayout` is opt-in (default OFF) and activates strictly when enabled on unfolded iPhone Duo
    /// landscape Merged layout (`SidebarRoot`) where iOS reserves a vertical edge column under the clock/battery ring,
    /// hiding the left sidebar footer there while preserving 100% existing behavior when disabled or on unfolded Duo
    /// portrait, folded outer Duo, compact iPhones, Separate (`RootTabs`), and iPad (#48627).
    @Test func duoTrailingActionRailGatingGeometryAndZeroRegressionPostures() {
        // Preference defaults to OFF so existing unfolded Duo behavior is untouched until the user opts in.
        #expect(DuoTrailingActionRailPrefs.enabledKey == "duo.trailingActionRail")
        #expect(DuoTrailingActionRailPrefs.enabledByDefault == false)

        // Disabled (default): returns nil even on unfolded iPhone Duo landscape Merged layout.
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: false, isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ) == nil)
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: false, isPhone: true, isRegularWidth: true, sideBarEdge: .leading, rootsSwap: true, sidebarPart: .whole
        ) == nil)
        #expect(!DuoTrailingActionRailLayout.isActive(
            isEnabled: false, isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ))

        // Enabled: active ONLY on unfolded iPhone Duo landscape in Merged layout (`rootsSwap == true`, `.whole`).
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: true, isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ) == .trailing)
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: true, isPhone: true, isRegularWidth: true, sideBarEdge: .leading, rootsSwap: true, sidebarPart: .whole
        ) == .leading)
        #expect(DuoTrailingActionRailLayout.isActive(
            isEnabled: true, isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ))

        // Unfolded Duo portrait (no vertical status-bar strip): rail stays off so portrait uses DuoLeadingIconRail / overlay footer.
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: true, isPhone: true, isRegularWidth: true, sideBarEdge: nil, rootsSwap: true, sidebarPart: .whole
        ) == nil)
        // Folded Duo outer screen & ordinary compact iPhone: rail stays off even when enabled.
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: true, isPhone: true, isRegularWidth: false, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ) == nil)
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: true, isPhone: true, isRegularWidth: false, sideBarEdge: nil, rootsSwap: true, sidebarPart: .whole
        ) == nil)
        // Separate (`RootTabs`) layout on unfolded Duo landscape: system TabView owns the trailing side column.
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: true, isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .persona
        ) == nil)
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: true, isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .agents
        ) == nil)
        // Non-root splits (Settings, Inbox, AgentConsole): rail stays off.
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: true, isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: false, sidebarPart: .whole
        ) == nil)
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: true, isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: nil
        ) == nil)
        // iPad (regular width): rail stays off even if enabled and a side edge were ever reported.
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: true, isPhone: false, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ) == nil)

        // Left sidebar footer hides ONLY for regular columns when the trailing rail is active.
        #expect(DuoTrailingActionRailLayout.hidesSidebarFooter(isRegularColumn: true, trailingActionRailShown: true))
        #expect(!DuoTrailingActionRailLayout.hidesSidebarFooter(isRegularColumn: true, trailingActionRailShown: false))
        #expect(!DuoTrailingActionRailLayout.hidesSidebarFooter(isRegularColumn: false, trailingActionRailShown: true))
        #expect(!DuoTrailingActionRailLayout.hidesSidebarFooter(isRegularColumn: false, trailingActionRailShown: false))

        // Geometry matches the 84 pt iPhone Duo trailing system column (`70 pt` centered column, `14 pt` edge strip, `124 pt` top clearance).
        #expect(DuoTrailingActionRailLayout.columnWidth(inset: 84) == 70)
        #expect(DuoTrailingActionRailLayout.outerEdgePadding(inset: 84) == Theme.Shell.sideColumnEdge)
        #expect(DuoTrailingActionRailLayout.topClearance(windowWidth: 951) == Theme.Shell.systemBarTopInner)
    }

    /// The persisted `duo.trailingActionRail` preference defaults to `false`, persists toggle writes across readers,
    /// and cleanly switches `DuoTrailingActionRailLayout` between OFF (default left sidebar footer) and ON (right edge rail).
    @Test func duoTrailingActionRailPreferenceDefaultsOffAndPersistsToggle() throws {
        let suiteName = "duo.trailingActionRail.test.\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: suiteName))
        defaults.removePersistentDomain(forName: suiteName)
        defer { defaults.removePersistentDomain(forName: suiteName) }

        let pref = StoredValue(
            wrappedValue: DuoTrailingActionRailPrefs.enabledByDefault,
            DuoTrailingActionRailPrefs.enabledKey,
            store: defaults
        )
        #expect(pref.wrappedValue == false, "fresh install must default to OFF")
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: pref.wrappedValue,
            isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ) == nil)

        // Toggle ON persists to UserDefaults and activates the trailing edge rail on unfolded Duo landscape.
        pref.wrappedValue = true
        #expect(defaults.bool(forKey: DuoTrailingActionRailPrefs.enabledKey) == true)
        let secondReader = StoredValue(
            wrappedValue: DuoTrailingActionRailPrefs.enabledByDefault,
            DuoTrailingActionRailPrefs.enabledKey,
            store: defaults
        )
        #expect(secondReader.wrappedValue == true)
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: secondReader.wrappedValue,
            isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ) == .trailing)

        // Toggle OFF reverts cleanly to the default left sidebar footer.
        secondReader.wrappedValue = false
        #expect(defaults.bool(forKey: DuoTrailingActionRailPrefs.enabledKey) == false)
        #expect(pref.wrappedValue == false)
        #expect(DuoTrailingActionRailLayout.edge(
            isEnabled: pref.wrappedValue,
            isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ) == nil)
    }

    /// Mounted `UnifiedSidebarColumn` omits the bottom `sidebar-new` / `sidebar-search` / `sidebar-settings` footer when
    /// `duoTrailingActionRailShown` is true in a regular column, and preserves all three in the footer when false (portrait / iPad / compact).
    @Test func unifiedSidebarColumnHidesFooterOnlyWhenDuoTrailingActionRailIsShown() async throws {
        try automation(true)
        defer { try? automation(false) }

        let folder = FileManager.default.temporaryDirectory.appending(path: "duo-trailing-footer-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        defer { try? FileManager.default.removeItem(at: folder) }
        model.forgetRestoredForTests()
        model.apiForTests = FakeHub().client

        func footerIdentifiers(regularWindow: Bool, trailingRailShown: Bool) async throws -> Set<String> {
            let state = UnifiedSidebar()
            let column = UnifiedSidebarColumn(state: state) { rows in
                List { if let rows { rows } }.listStyle(.plain)
            }
            .environment(model)
            .environment(\.duoRegularWindow, regularWindow)
            .environment(\.duoTrailingActionRailShown, trailingRailShown)
            .environment(\.duoExpandedSafeBottom, trailingRailShown ? 34 : nil)

            let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
            let window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: 264, height: 669)
            window.rootViewController = UIHostingController(rootView: column)
            window.makeKeyAndVisible()
            defer { window.isHidden = true }
            try await Task.sleep(for: .milliseconds(250))
            window.layoutIfNeeded()
            let ids = RuntimeCLI.elements(matching: [:])
                .filter { RuntimeCLI.view(of: $0.object)?.window === window }
                .map(\.id)
            return Set(ids).intersection(["sidebar-new", "sidebar-search", "sidebar-settings"])
        }

        let withTrailingRail = try await footerIdentifiers(regularWindow: true, trailingRailShown: true)
        #expect(withTrailingRail.isEmpty, "left sidebar must omit New Chat / Search / Settings when DuoTrailingActionRail is active: \(withTrailingRail)")

        let withoutTrailingRail = try await footerIdentifiers(regularWindow: true, trailingRailShown: false)
        #expect(withoutTrailingRail == ["sidebar-new", "sidebar-search", "sidebar-settings"],
                "left sidebar must retain New Chat / Search / Settings on Duo portrait and iPad: \(withoutTrailingRail)")
    }

    /// Mounted `DuoTrailingActionRail` renders New Chat, Search, and Settings inside the 84 pt trailing system edge
    /// column below the status bar clock/battery ring, reports its top edge to `SideColumn`, and wires all three actions
    /// without overlapping the main 867 pt content area (#48627).
    @Test func duoTrailingActionRailPlacesAndWiresAllThreeActionsInsideTrailingColumn() async throws {
        try automation(true)
        defer { try? automation(false) }

        let folder = FileManager.default.temporaryDirectory.appending(path: "duo-trailing-rail-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        defer { try? FileManager.default.removeItem(at: folder) }
        model.forgetRestoredForTests()
        model.apiForTests = FakeHub().client
        model.shellSettings = false

        let state = UnifiedSidebar()
        let router = PadRouter(unified: true)
        let sideColumn = SideColumn()

        let content = Color.clear
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .overlay {
                DuoTrailingActionRail(
                    edge: .trailing,
                    state: state,
                    bottomClearance: DuoExpandedBottomLayout.restingBottomClearance(windowSafeBottom: 34)
                )
            }
            .environment(model)
            .environment(\.padRouter, router)
            .environment(\.sideColumn, sideColumn)

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 951, height: 669)
        let root = UIViewController()
        window.rootViewController = root
        window.makeKeyAndVisible()
        defer { window.isHidden = true }

        let host = UIHostingController(rootView: content)
        root.addChild(host)
        root.view.addSubview(host.view)
        host.view.frame = CGRect(x: 0, y: 0, width: 951, height: 669)
        host.didMove(toParent: root)
        window.layoutIfNeeded()
        let own = host.view.safeAreaInsets
        host.additionalSafeAreaInsets = UIEdgeInsets(
            top: 0,
            left: 0,
            bottom: max(0, 34 - own.bottom),
            right: max(0, 84 - own.right)
        )
        for _ in 0..<8 {
            try await Task.sleep(for: .milliseconds(60))
            window.layoutIfNeeded()
        }

        let elements = RuntimeCLI.elements(matching: [:])
            .filter { RuntimeCLI.view(of: $0.object)?.window === window }
        let byID = Dictionary(elements.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
        let newBtn = try #require(byID["sidebar-new"], "missing sidebar-new in trailing rail")
        let searchBtn = try #require(byID["sidebar-search"], "missing sidebar-search in trailing rail")
        let settingsBtn = try #require(byID["sidebar-settings"], "missing sidebar-settings in trailing rail")

        let contentRightEdge: CGFloat = 951 - 84
        for (name, el) in [("sidebar-new", newBtn), ("sidebar-search", searchBtn), ("sidebar-settings", settingsBtn)] {
            #expect(el.frame.minX >= contentRightEdge - 1, "\(name) crosses into chat content area: \(el.frame)")
            #expect(el.frame.maxX <= 951 + 1, "\(name) overflows screen trailing edge: \(el.frame)")
            #expect(el.frame.minY >= Theme.Shell.systemBarTopInner, "\(name) overlaps status bar clock/battery: \(el.frame)")
            #expect(el.frame.width >= Theme.Size.tapTarget - 0.5 && el.frame.height >= Theme.Size.tapTarget - 0.5,
                    "\(name) hit target below 44 pt: \(el.frame)")
        }
        // Vertical order top-to-bottom: New Chat -> Search -> Settings, with zero overlap.
        #expect(newBtn.frame.maxY <= searchBtn.frame.minY + 0.5)
        #expect(searchBtn.frame.maxY <= settingsBtn.frame.minY + 0.5)
        // SideColumn room is reported so Agent chat system toolbar items stay clear above the rail.
        let reportedRoom = try #require(sideColumn.room)
        #expect(reportedRoom > 0, "expected positive SideColumn room above DuoTrailingActionRail, got \(reportedRoom)")

        // Verify all three actions fire cleanly.
        try #require(newBtn.object.accessibilityActivate())
        #expect(router.request?.page == .newConversation)

        try #require(searchBtn.object.accessibilityActivate())
        #expect(state.ui.fullSearch)

        try #require(settingsBtn.object.accessibilityActivate())
        #expect(model.shellSettings)
    }

    /// `DuoExpandedReadingAreaLayout` expands the chat reading area and composer into `duoSideBarEdge` strictly on
    /// unfolded iPhone Duo landscape Merged (`SidebarRoot`) layout when `DuoTrailingActionRail` is off (default),
    /// supports both `.trailing` and `.leading` edges, relaxes `readingMeasure` so expanded content is not capped,
    /// and leaves `DuoTrailingActionRail`-enabled, portrait, folded outer Duo, compact iPhone, Separate (`RootTabs`),
    /// and iPad postures untouched (#49875).
    @Test func duoExpandedReadingAreaGatingEdgesAndReadingMeasure() {
        // Active ONLY on unfolded iPhone Duo landscape Merged layout (`rootsSwap == true`, `.whole`).
        #expect(DuoExpandedReadingAreaLayout.sideBarEdge(
            isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ) == .trailing)
        #expect(DuoExpandedReadingAreaLayout.sideBarEdge(
            isPhone: true, isRegularWidth: true, sideBarEdge: .leading, rootsSwap: true, sidebarPart: .whole
        ) == .leading)

        // Zero regression on every other posture.
        #expect(DuoExpandedReadingAreaLayout.sideBarEdge(
            isPhone: true, isRegularWidth: true, sideBarEdge: nil, rootsSwap: true, sidebarPart: .whole
        ) == nil, "unfolded Duo portrait")
        #expect(DuoExpandedReadingAreaLayout.sideBarEdge(
            isPhone: true, isRegularWidth: false, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ) == nil, "folded Duo outer display")
        #expect(DuoExpandedReadingAreaLayout.sideBarEdge(
            isPhone: true, isRegularWidth: false, sideBarEdge: nil, rootsSwap: true, sidebarPart: .whole
        ) == nil, "compact iPhone")
        #expect(DuoExpandedReadingAreaLayout.sideBarEdge(
            isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .persona
        ) == nil, "Separate RootTabs Persona")
        #expect(DuoExpandedReadingAreaLayout.sideBarEdge(
            isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .agents
        ) == nil, "Separate RootTabs Agents")
        #expect(DuoExpandedReadingAreaLayout.sideBarEdge(
            isPhone: true, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: false, sidebarPart: .whole
        ) == nil, "non-root split")
        #expect(DuoExpandedReadingAreaLayout.sideBarEdge(
            isPhone: false, isRegularWidth: true, sideBarEdge: .trailing, rootsSwap: true, sidebarPart: .whole
        ) == nil, "iPad")

        // Expanded edge respects `duoTrailingActionRailShown`, drawer, and hosted-sheet boundaries.
        #expect(DuoExpandedReadingAreaLayout.expandedHorizontalEdge(
            duoSideBarEdge: .trailing, trailingActionRailShown: false
        ) == .trailing)
        #expect(DuoExpandedReadingAreaLayout.expandedHorizontalEdge(
            duoSideBarEdge: .leading, trailingActionRailShown: false
        ) == .leading)
        #expect(DuoExpandedReadingAreaLayout.expandedHorizontalEdge(
            duoSideBarEdge: .trailing, trailingActionRailShown: true
        ) == nil, "opt-in DuoTrailingActionRail keeps trailing clearance")
        #expect(DuoExpandedReadingAreaLayout.expandedHorizontalEdge(
            duoSideBarEdge: .leading, trailingActionRailShown: true
        ) == nil, "opt-in DuoTrailingActionRail keeps leading clearance")
        #expect(DuoExpandedReadingAreaLayout.expandedHorizontalEdge(
            duoSideBarEdge: .trailing, trailingActionRailShown: false, inDrawer: true
        ) == nil, "drawer never expands")
        #expect(DuoExpandedReadingAreaLayout.expandedHorizontalEdge(
            duoSideBarEdge: .trailing, trailingActionRailShown: false, isHosted: true
        ) == nil, "hosted sheet never expands")
        #expect(DuoExpandedReadingAreaLayout.expandedHorizontalEdge(
            duoSideBarEdge: nil, trailingActionRailShown: false
        ) == nil)

        // Combined ignored container safe-area edges (both resting and while keyboard is up).
        #expect(DuoExpandedReadingAreaLayout.ignoredContainerEdges(ignoresBottom: true, expandedEdge: .trailing) == [.bottom, .trailing])
        #expect(DuoExpandedReadingAreaLayout.ignoredContainerEdges(ignoresBottom: true, expandedEdge: .leading) == [.bottom, .leading])
        #expect(DuoExpandedReadingAreaLayout.ignoredContainerEdges(ignoresBottom: false, expandedEdge: .trailing) == [.trailing])
        #expect(DuoExpandedReadingAreaLayout.ignoredContainerEdges(ignoresBottom: false, expandedEdge: .leading) == [.leading])
        #expect(DuoExpandedReadingAreaLayout.ignoredContainerEdges(ignoresBottom: true, expandedEdge: nil) == [.bottom])
        #expect(DuoExpandedReadingAreaLayout.ignoredContainerEdges(ignoresBottom: false, expandedEdge: nil) == [])

        // Agent chats hide vertical system toolbar items only when Duo landscape reading-area expansion is active.
        #expect(DuoExpandedReadingAreaLayout.usesHeaderCapsuleOnly(
            isDevStyle: true, expandedEdge: .trailing, backgroundActivity: false, isHosted: false
        ))
        #expect(DuoExpandedReadingAreaLayout.usesHeaderCapsuleOnly(
            isDevStyle: true, expandedEdge: .leading, backgroundActivity: false, isHosted: false
        ))
        #expect(!DuoExpandedReadingAreaLayout.usesHeaderCapsuleOnly(
            isDevStyle: false, expandedEdge: .trailing, backgroundActivity: false, isHosted: false
        ))
        #expect(!DuoExpandedReadingAreaLayout.usesHeaderCapsuleOnly(
            isDevStyle: true, expandedEdge: nil, backgroundActivity: false, isHosted: false
        ))
        #expect(!DuoExpandedReadingAreaLayout.usesHeaderCapsuleOnly(
            isDevStyle: true, expandedEdge: .trailing, backgroundActivity: true, isHosted: false
        ))
        #expect(!DuoExpandedReadingAreaLayout.usesHeaderCapsuleOnly(
            isDevStyle: true, expandedEdge: .trailing, backgroundActivity: false, isHosted: true
        ))

        // MessageMenu area width adds the expanded edge safe-area inset cleanly.
        let trailingInsets = EdgeInsets(top: 0, leading: 0, bottom: 34, trailing: 84)
        let leadingInsets = EdgeInsets(top: 0, leading: 84, bottom: 34, trailing: 0)
        #expect(DuoExpandedReadingAreaLayout.effectiveAreaWidth(safeWidth: 547, safeAreaInsets: trailingInsets, expandedEdge: .trailing) == 631)
        #expect(DuoExpandedReadingAreaLayout.effectiveAreaWidth(safeWidth: 547, safeAreaInsets: leadingInsets, expandedEdge: .leading) == 631)
        #expect(DuoExpandedReadingAreaLayout.effectiveAreaWidth(safeWidth: 547, safeAreaInsets: trailingInsets, expandedEdge: .leading) == 547)
        #expect(DuoExpandedReadingAreaLayout.effectiveAreaWidth(safeWidth: 547, safeAreaInsets: trailingInsets, expandedEdge: nil) == 547)

        // Reading measure relaxes to `.infinity` when Duo landscape expansion is active, avoiding a narrow centered cap
        // on collapsed-sidebar Duo landscape (~895 pt), while preserving Duo portrait (880 pt) and iPad (760/1024 pt).
        #expect(DuoExpandedReadingAreaLayout.chatReadingMeasure(
            isPhone: true, isDevWorkspaceSplit: false, expandedEdge: .trailing, wideWidth: false
        ) == .infinity)
        #expect(DuoExpandedReadingAreaLayout.chatReadingMeasure(
            isPhone: true, isDevWorkspaceSplit: false, expandedEdge: .leading, wideWidth: false
        ) == .infinity)
        #expect(DuoExpandedReadingAreaLayout.chatReadingMeasure(
            isPhone: true, isDevWorkspaceSplit: false, expandedEdge: nil, wideWidth: false
        ) == ChatView.duoReadableWidth)
        #expect(DuoExpandedReadingAreaLayout.chatReadingMeasure(
            isPhone: false, isDevWorkspaceSplit: false, expandedEdge: nil, wideWidth: false
        ) == ChatView.readableWidth)
        #expect(DuoExpandedReadingAreaLayout.chatReadingMeasure(
            isPhone: false, isDevWorkspaceSplit: false, expandedEdge: nil, wideWidth: true
        ) == ChatView.wideReadableWidth)
        #expect(DuoExpandedReadingAreaLayout.chatReadingMeasure(
            isPhone: false, isDevWorkspaceSplit: true, expandedEdge: nil, wideWidth: false
        ) == .infinity)

        // NewConversationHome (`ShellHome`) expands only on shell + active Duo expanded edge; iPad stays at 760 pt.
        #expect(DuoExpandedReadingAreaLayout.homeReadingMeasure(isShell: true, expandedEdge: .trailing) == .infinity)
        #expect(DuoExpandedReadingAreaLayout.homeReadingMeasure(isShell: true, expandedEdge: .leading) == .infinity)
        #expect(DuoExpandedReadingAreaLayout.homeReadingMeasure(isShell: true, expandedEdge: nil) == ChatView.readableWidth)
        #expect(DuoExpandedReadingAreaLayout.homeReadingMeasure(isShell: false, expandedEdge: .trailing) == ChatView.readableWidth)
    }

    /// Mounted `UIWindow` geometry test proving that on unfolded iPhone Duo landscape (`.trailing` and `.leading` 84 pt
    /// status-bar safe area), only the top floating header stays inside the horizontal safe area clear of the status-bar
    /// corner, while the chat transcript and bottom composer expand into the side safe area (even at 895 pt collapsed
    /// width) when `duoTrailingActionRailShown == false`, and revert cleanly inside the safe area when enabled (#49875).
    @Test func duoExpandedReadingAreaMountedGeometryHeaderAvoidsStatusBarAndContentExpands() async throws {
        struct ProbeFrames {
            var header: CGRect = .zero
            var transcriptRow: CGRect = .zero
            var footer: CGRect = .zero
        }

        final class FrameBox {
            var frames = ProbeFrames()
        }

        func measure(
            width: CGFloat,
            sideEdge: HorizontalEdge,
            trailingActionRailShown: Bool
        ) async throws -> ProbeFrames {
            let box = FrameBox()
            let expanded = DuoExpandedReadingAreaLayout.expandedHorizontalEdge(
                duoSideBarEdge: sideEdge,
                trailingActionRailShown: trailingActionRailShown
            )
            let readingMeasure = DuoExpandedReadingAreaLayout.chatReadingMeasure(
                isPhone: true,
                isDevWorkspaceSplit: false,
                expandedEdge: expanded,
                wideWidth: false
            )
            let ignored = DuoExpandedReadingAreaLayout.ignoredContainerEdges(
                ignoresBottom: true,
                expandedEdge: expanded
            )

            // Mirror the exact production nesting (`AssistantView.conversationWithBar` / `ChatView.applyChatSurfaceHeader`):
            // `chatPane` applies `.ignoresSafeArea(.container, edges: ignored)` inside `.stackSegment()` (`AnyView`),
            // while the floating header sits as `.overlay(alignment: .top)` on the outer page.
            let chatPaneView = VStack(spacing: 0) {
                ScrollView {
                    Text("Expanded landscape message bubble content")
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background {
                            GeometryReader { g in
                                Color.clear.onAppear { box.frames.transcriptRow = g.frame(in: .global) }
                                    .onChange(of: g.frame(in: .global)) { _, f in box.frames.transcriptRow = f }
                            }
                        }
                        .frame(maxWidth: readingMeasure, alignment: .leading)
                        .frame(maxWidth: .infinity)
                }
                .contentMargins(.horizontal, Theme.Space.m, for: .scrollContent)

                HStack {
                    Text("Composer")
                    Spacer()
                }
                .padding(.horizontal, Theme.Space.m)
                .padding(.bottom, DuoExpandedBottomLayout.restingBottomClearance(windowSafeBottom: 34))
                .background {
                    GeometryReader { g in
                        Color.clear.onAppear { box.frames.footer = g.frame(in: .global) }
                            .onChange(of: g.frame(in: .global)) { _, f in box.frames.footer = f }
                    }
                }
                .frame(maxWidth: readingMeasure, alignment: .leading)
                .frame(maxWidth: .infinity)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .ignoresSafeArea(.container, edges: ignored)

            let rootView = AnyView(chatPaneView)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .overlay(alignment: .top) {
                    ConversationCapsuleTopBar(compact: false) {
                        Color.clear.frame(width: Theme.Size.well, height: Theme.Size.well)
                    } center: {
                        Text("Persona").frame(maxWidth: .infinity, alignment: .leading)
                    } trailing: {
                        Color.clear.frame(width: Theme.Size.well, height: Theme.Size.well)
                    }
                    .padding(.horizontal, Theme.Space.m)
                    .padding(.top, AssistantTopBar.topInset)
                    .background {
                        GeometryReader { g in
                            Color.clear.onAppear { box.frames.header = g.frame(in: .global) }
                                .onChange(of: g.frame(in: .global)) { _, f in box.frames.header = f }
                        }
                    }
                }
                .environment(\.duoSideBarEdge, sideEdge)
                .environment(\.duoTrailingActionRailShown, trailingActionRailShown)

            let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
            let window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: width, height: 669)
            let root = UIViewController()
            window.rootViewController = root
            window.makeKeyAndVisible()
            defer { window.isHidden = true }

            let host = UIHostingController(rootView: rootView)
            root.addChild(host)
            root.view.addSubview(host.view)
            host.view.frame = CGRect(x: 0, y: 0, width: width, height: 669)
            host.didMove(toParent: root)
            window.layoutIfNeeded()
            let own = host.view.safeAreaInsets
            host.additionalSafeAreaInsets = UIEdgeInsets(
                top: 0,
                left: sideEdge == .leading ? max(0, 84 - own.left) : 0,
                bottom: max(0, 34 - own.bottom),
                right: sideEdge == .trailing ? max(0, 84 - own.right) : 0
            )
            for _ in 0..<8 {
                try? await Task.sleep(for: .milliseconds(50))
                window.layoutIfNeeded()
            }
            return box.frames
        }

        // 1. Default OFF (trailing 84 pt status-bar corner, collapsed-sidebar 895 pt width):
        //    Header stays inside `0...(895 - 84)`; transcript row & footer expand to full `895 pt` (minus 16 pt margin).
        let trailingExpanded = try await measure(width: 895, sideEdge: .trailing, trailingActionRailShown: false)
        #expect(trailingExpanded.header.maxX <= 895 - 84 + 1, "header must stay clear of trailing 84 pt status bar: \(trailingExpanded.header)")
        #expect(trailingExpanded.transcriptRow.maxX >= 895 - Theme.Space.m - 2, "transcript must expand into trailing edge without 880 pt cap: \(trailingExpanded.transcriptRow)")
        #expect(trailingExpanded.footer.maxX >= 895 - 2, "footer/composer must expand to full trailing edge: \(trailingExpanded.footer)")

        // 2. Rotated 180° (leading 84 pt status-bar corner, 895 pt width):
        //    Header starts after `84 pt`; transcript row & footer expand into leading edge (`minX <= 16 pt`).
        let leadingExpanded = try await measure(width: 895, sideEdge: .leading, trailingActionRailShown: false)
        #expect(leadingExpanded.header.minX >= 84 - 1, "header must stay clear of leading 84 pt status bar: \(leadingExpanded.header)")
        #expect(leadingExpanded.transcriptRow.minX <= Theme.Space.m + 2, "transcript must expand into leading edge: \(leadingExpanded.transcriptRow)")
        #expect(leadingExpanded.footer.minX <= 2, "footer/composer must expand to full leading edge: \(leadingExpanded.footer)")

        // 3. Opt-in `DuoTrailingActionRail` ON (trailing 84 pt column hosts action buttons):
        //    Header, transcript row, and footer all respect the 84 pt trailing clearance.
        let withRail = try await measure(width: 895, sideEdge: .trailing, trailingActionRailShown: true)
        #expect(withRail.header.maxX <= 895 - 84 + 1, "header stays clear with trailing rail: \(withRail.header)")
        #expect(withRail.transcriptRow.maxX <= 895 - 84 + 1, "transcript must respect trailing rail column: \(withRail.transcriptRow)")
        #expect(withRail.footer.maxX <= 895 - 84 + 1, "footer must respect trailing rail column: \(withRail.footer)")
    }

    /// Mounted production `ChatView(style: .assistant)` + `AssistantTopBar` in an 895 × 669 Duo landscape detail window
    /// with an 84 pt trailing status-bar safe area: verifies `AssistantTopBar` stays left of the 84 pt status bar while
    /// the real `ChatView` composer expands past `895 - 84` when `duoTrailingActionRailShown == false` and stays clear
    /// of the 84 pt column when `duoTrailingActionRailShown == true` (#49875).
    @Test func duoExpandedReadingAreaRealChatViewKeepsTopBarClearAndExpandsComposer() async throws {
        try automation(true)
        defer { try? automation(false) }

        let folder = FileManager.default.temporaryDirectory.appending(path: "duo-real-chat-" + UUID().uuidString)
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        defer { try? FileManager.default.removeItem(at: folder) }
        model.forgetRestoredForTests()
        model.apiForTests = FakeHub().client

        let key = SessionKey(machineID: "hub", sessionID: "persona-duo-reading")

        func findSubviewFrame(id: String, in rootView: UIView, window: UIWindow) -> CGRect? {
            if rootView.accessibilityIdentifier == id {
                return rootView.convert(rootView.bounds, to: window)
            }
            for child in rootView.subviews {
                if let hit = findSubviewFrame(id: id, in: child, window: window) {
                    return hit
                }
            }
            return nil
        }

        func measureRealChat(trailingActionRailShown: Bool) async throws -> (topMore: CGRect, composerField: CGRect) {
            let page = NavigationStack {
                ChatView(key: key, style: .assistant)
                    .environment(\.shellChat, true)
                    .toolbarVisibility(.hidden, for: .navigationBar)
                    .overlay(alignment: .top) {
                        AssistantTopBar(
                            key: key,
                            sidebarIsColumn: true,
                            sidebarShown: false,
                            sidebarCounts: true,
                            drawerTitle: false,
                            newChatInSidebar: true,
                            openSidebar: {},
                            newConversation: {},
                            openKnowledge: {},
                            openProfile: {},
                            openRunHistory: {}
                        )
                    }
                    .safeAreaPadding(.top, SplitTopPadState.minimum)
                    .ignoresSafeArea(.container, edges: .top)
            }
            .environment(model)
            .environment(\.horizontalSizeClass, .regular)
            .environment(\.splitDetail, SplitDetail(isFirstPage: true, listHidden: true, sideBars: true, roots: true))
            .environment(\.duoSideBarEdge, .trailing)
            .environment(\.duoTrailingActionRailShown, trailingActionRailShown)
            .environment(\.duoExpandedSafeBottom, 34)

            let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
            let window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: 895, height: 669)
            let root = UIViewController()
            window.rootViewController = root
            window.makeKeyAndVisible()
            defer { window.isHidden = true }

            let host = UIHostingController(rootView: page)
            root.addChild(host)
            root.view.addSubview(host.view)
            host.view.frame = CGRect(x: 0, y: 0, width: 895, height: 669)
            host.didMove(toParent: root)
            window.layoutIfNeeded()
            let own = host.view.safeAreaInsets
            host.additionalSafeAreaInsets = UIEdgeInsets(
                top: 0,
                left: 0,
                bottom: max(0, 34 - own.bottom),
                right: max(0, 84 - own.right)
            )
            for _ in 0..<10 {
                try? await Task.sleep(for: .milliseconds(60))
                window.layoutIfNeeded()
            }

            let elements = RuntimeCLI.elements(matching: [:])
                .filter { RuntimeCLI.view(of: $0.object)?.window === window }
            let byID = Dictionary(elements.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })
            let topMore = try #require(byID["assistant-top-more"]?.frame, "missing assistant-top-more in mounted AssistantTopBar")
            let composerFrame = byID["shell-composer-field"]?.frame
                ?? findSubviewFrame(id: "shell-composer-field", in: host.view, window: window)
            let composerField = try #require(composerFrame, "missing shell-composer-field in mounted ChatView (ax IDs: \(byID.keys.sorted()))")
            return (topMore, composerField)
        }

        let expanded = try await measureRealChat(trailingActionRailShown: false)
        let statusBarLeftEdge: CGFloat = 895 - 84
        #expect(expanded.topMore.maxX <= statusBarLeftEdge + 1,
                "AssistantTopBar trailing button must stay clear of 84 pt status bar: \(expanded.topMore)")

        let withRail = try await measureRealChat(trailingActionRailShown: true)
        #expect(withRail.topMore.maxX <= statusBarLeftEdge + 1,
                "AssistantTopBar trailing button stays clear with trailing rail: \(withRail.topMore)")
        #expect(expanded.composerField.maxX > withRail.composerField.maxX + 60,
                "Real ChatView composer must expand into the trailing 84 pt edge when rail is off (expanded=\(expanded.composerField), withRail=\(withRail.composerField))")
        #expect(withRail.composerField.maxX <= statusBarLeftEdge + 1,
                "Real ChatView composer must stay clear of trailing rail when enabled: \(withRail.composerField)")
    }

    /// Collapsed regular-width top bar places the standalone circular Show Sidebar button inline beside the header
    /// capsule on the exact same horizontal line (0 pt vertical misalignment, full leading width released, zero 56 pt
    /// empty strip, and zero duplicate sidebar buttons when expanded).
    @Test func collapsedTopBarSidebarButtonAlignsWithHeaderCapsuleAndOmits56ptRail() async throws {
        try automation(true)
        defer { try? automation(false) }

        final class FrameBox {
            var capsule: CGRect = .zero
        }

        let box = FrameBox()
        var expandCount = 0
        let bar = ConversationCapsuleTopBar(compact: false) {
            ConversationTopBarCircleButton(
                symbol: Theme.Icon.sidebar,
                label: String(localized: "Show Sidebar"),
                id: "assistant-sidebar-button",
                circleStyle: .glass
            ) {
                expandCount += 1
            }
        } leading: {
            Color.clear.frame(width: Theme.Size.well, height: Theme.Size.well)
        } center: {
            Text("Assistant").frame(maxWidth: .infinity, alignment: .leading)
        } trailing: {
            Color.clear.frame(width: Theme.Size.well, height: Theme.Size.well)
        }
        .padding(.horizontal, Theme.Space.m)
        .padding(.top, AssistantTopBar.topInset)
        .background {
            GeometryReader { g in
                Color.clear.onAppear { box.capsule = g.frame(in: .global) }
                    .onChange(of: g.frame(in: .global)) { _, f in box.capsule = f }
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)

        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 669, height: 951)
        window.rootViewController = UIHostingController(rootView: bar)
        window.makeKeyAndVisible()
        defer { window.isHidden = true }

        for _ in 0..<6 {
            try await Task.sleep(for: .milliseconds(50))
            window.layoutIfNeeded()
        }

        let elements = RuntimeCLI.elements(matching: [:])
            .filter { RuntimeCLI.view(of: $0.object)?.window === window }
        let byID = Dictionary(elements.map { ($0.id, $0) }, uniquingKeysWith: { first, _ in first })

        #expect(byID["duo-leading-icon-rail"] == nil, "56 pt empty vertical rail must not be rendered")
        let expandBtn = try #require(byID["assistant-sidebar-button"], "missing standalone Show Sidebar button")
        #expect(abs(expandBtn.frame.minX - Theme.Space.m) <= 2,
                "Show Sidebar button must sit flush at standard leading margin (no 56 pt strip): \(expandBtn.frame)")
        #expect(expandBtn.frame.width >= Theme.Size.tapTarget - 0.5 && expandBtn.frame.height >= Theme.Size.tapTarget - 0.5,
                "Show Sidebar hit target must be >= 44 pt: \(expandBtn.frame)")
        let expectedMidY = box.capsule.minY + AssistantTopBar.topInset + (box.capsule.height - AssistantTopBar.topInset) / 2
        #expect(abs(expandBtn.frame.midY - expectedMidY) <= 1.5,
                "Show Sidebar button must vertically center with the header capsule (button=\(expandBtn.frame), row=\(box.capsule))")

        try #require(expandBtn.object.accessibilityActivate())
        #expect(expandCount == 1)
    }

    /// Unfolded iPhone Duo landscape lifts the 680 pt `MarkdownProse.measure` cap via `markdownUnboundedProse` so long
    /// assistant prose fills the expanded bubble cleanly without a ~150–180 pt trailing empty gap, while iPad/macOS keep
    /// the comfortable 680 pt measure (#41211, #50353).
    @Test func duoUnboundedMarkdownProseFillsExpandedBubbleWidth() async throws {
        #expect(DuoExpandedReadingAreaLayout.usesUnboundedProse(isPhone: true, readingMeasure: .infinity))
        #expect(DuoExpandedReadingAreaLayout.usesUnboundedProse(isPhone: true, readingMeasure: ChatView.duoReadableWidth))
        #expect(!DuoExpandedReadingAreaLayout.usesUnboundedProse(isPhone: false, readingMeasure: ChatView.readableWidth))
        #expect(!DuoExpandedReadingAreaLayout.usesUnboundedProse(isPhone: false, readingMeasure: ChatView.wideReadableWidth))
        #expect(!DuoExpandedReadingAreaLayout.usesUnboundedProse(isPhone: true, readingMeasure: ChatView.readableWidth))

        final class WidthBox {
            var width: CGFloat = 0
        }

        func measureParagraphWidth(unbounded: Bool) async throws -> CGFloat {
            let box = WidthBox()
            let prose = String(repeating: "Expanded unfolded landscape Markdown prose fills the bubble cleanly. ", count: 4)
            let view = Text(prose)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background {
                    GeometryReader { g in
                        Color.clear.onAppear { box.width = g.size.width }
                            .onChange(of: g.size.width) { _, w in box.width = w }
                    }
                }
                .markdownMeasure(prose)
                .environment(\.markdownUnboundedProse, unbounded)
                .frame(width: 860, alignment: .leading)

            let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
            let window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: 900, height: 300)
            window.rootViewController = UIHostingController(rootView: view)
            window.makeKeyAndVisible()
            defer { window.isHidden = true }
            for _ in 0..<6 {
                try await Task.sleep(for: .milliseconds(40))
                window.layoutIfNeeded()
            }
            return box.width
        }

        let capped = try await measureParagraphWidth(unbounded: false)
        let expanded = try await measureParagraphWidth(unbounded: true)
        #expect(capped <= MarkdownProse.measure + 1, "default wide screen keeps 680 pt prose measure: \(capped)")
        #expect(expanded >= 850, "unbounded Duo landscape prose must fill available 860 pt bubble width: \(expanded)")
    }

    /// Footer status backdrop shields assistant action pills, plan pills, and regular-width working Agent steer bars
    /// across portrait and landscape while keeping lone idle Agent glass composers transparent.
    @Test func chatFooterStatusBackdropCoversAssistantAndActiveSteerRows() {
        #expect(ChatView.usesFooterStatusBackdrop(
            isAssistant: true, hasFooterPlan: false, isRegularWidth: true, isWorking: false, steersQueue: false
        ))
        #expect(ChatView.usesFooterStatusBackdrop(
            isAssistant: true, hasFooterPlan: false, isRegularWidth: false, isWorking: true, steersQueue: true
        ))
        #expect(ChatView.usesFooterStatusBackdrop(
            isAssistant: false, hasFooterPlan: true, isRegularWidth: true, isWorking: false, steersQueue: false
        ))
        #expect(ChatView.usesFooterStatusBackdrop(
            isAssistant: false, hasFooterPlan: false, isRegularWidth: true, isWorking: true, steersQueue: true
        ))
        #expect(!ChatView.usesFooterStatusBackdrop(
            isAssistant: false, hasFooterPlan: false, isRegularWidth: true, isWorking: false, steersQueue: true
        ))
        #expect(!ChatView.usesFooterStatusBackdrop(
            isAssistant: false, hasFooterPlan: false, isRegularWidth: false, isWorking: true, steersQueue: true
        ))
    }

    /// `SplitOpenGesturePolicy` covers the physical screen left edge, the full collapsed rail, and the leading seam
    /// of the detail column while yielding unconditionally when `canGoBack` is true, when vertical scrolling or
    /// leftward swipes dominate, or when a horizontal scroller inside the detail pane has room to scroll left.
    @Test func splitOpenGesturePolicyCoversLeftEdgeAndRailWhileYieldingToBackAndScrollers() {
        let railWidth = Theme.Shell.tabBarItemWidth
        let edgeMargin = Theme.Size.tapTarget / 2
        let railPolicy = SplitOpenGesturePolicy(hasLeadingRail: true, railWidth: railWidth)
        let duoPortraitSplit = CGRect(x: railWidth, y: 0, width: 669 - railWidth, height: 951)
        let rightward = CGPoint(x: 320, y: 15)

        // Left screen edge (x=0, x=12), collapsed rail body (x=28), rail boundary (x=56), and detail seam (x=78) open.
        #expect(railPolicy.maxStartX(splitOriginX: railWidth) == railWidth + edgeMargin)
        for startX: CGFloat in [0, 12, 28, railWidth, railWidth + edgeMargin] {
            #expect(railPolicy.shouldBegin(
                start: CGPoint(x: startX, y: 400),
                velocity: rightward,
                splitFrameInHost: duoPortraitSplit,
                sidebarShown: false,
                canGoBack: false,
                sidewaysScrollerBlocks: false
            ), "expected open gesture to begin at x=\(startX)")
        }
        // Past the leading seam rejects so in-page horizontal gestures stay undisturbed.
        #expect(!railPolicy.shouldBegin(
            start: CGPoint(x: railWidth + edgeMargin + 1, y: 400),
            velocity: rightward,
            splitFrameInHost: duoPortraitSplit,
            sidebarShown: false,
            canGoBack: false,
            sidewaysScrollerBlocks: false
        ))

        // Leading vertical side bar posture (e.g. 84 pt inset + 56 pt rail = 140 pt) shifts hit-zone cleanly.
        let leadingBarSplit = CGRect(x: 140, y: 0, width: 951 - 140, height: 669)
        #expect(railPolicy.maxStartX(splitOriginX: 140) == 140 + edgeMargin)
        #expect(railPolicy.shouldBegin(
            start: CGPoint(x: 110, y: 300),
            velocity: rightward,
            splitFrameInHost: leadingBarSplit,
            sidebarShown: false,
            canGoBack: false,
            sidewaysScrollerBlocks: false
        ))

        // Secondary pushed detail page (`canGoBack == true`) always yields to system swipe-back.
        for startX: CGFloat in [0, 28, railWidth, railWidth + 10] {
            #expect(!railPolicy.shouldBegin(
                start: CGPoint(x: startX, y: 400),
                velocity: rightward,
                splitFrameInHost: duoPortraitSplit,
                sidebarShown: false,
                canGoBack: true,
                sidewaysScrollerBlocks: false
            ), "must yield to system back swipe at x=\(startX)")
        }

        // Sidebar already shown, leftward swipe, vertical scroll, and out-of-band Y all reject.
        #expect(!railPolicy.shouldBegin(
            start: CGPoint(x: 12, y: 400), velocity: rightward, splitFrameInHost: duoPortraitSplit,
            sidebarShown: true, canGoBack: false, sidewaysScrollerBlocks: false
        ))
        #expect(!railPolicy.shouldBegin(
            start: CGPoint(x: 12, y: 400), velocity: CGPoint(x: -320, y: 0), splitFrameInHost: duoPortraitSplit,
            sidebarShown: false, canGoBack: false, sidewaysScrollerBlocks: false
        ))
        #expect(!railPolicy.shouldBegin(
            start: CGPoint(x: 12, y: 400), velocity: CGPoint(x: 100, y: 200), splitFrameInHost: duoPortraitSplit,
            sidebarShown: false, canGoBack: false, sidewaysScrollerBlocks: false
        ))
        #expect(!railPolicy.shouldBegin(
            start: CGPoint(x: 12, y: -10), velocity: rightward, splitFrameInHost: duoPortraitSplit,
            sidebarShown: false, canGoBack: false, sidewaysScrollerBlocks: false
        ))

        // Horizontal scroller inside detail pane blocks touches starting inside detail (`x >= splitOriginX`),
        // but never blocks touches starting on the collapsed rail (`x < splitOriginX`).
        #expect(!railPolicy.shouldBegin(
            start: CGPoint(x: railWidth + 10, y: 400), velocity: rightward, splitFrameInHost: duoPortraitSplit,
            sidebarShown: false, canGoBack: false, sidewaysScrollerBlocks: true
        ))
        #expect(railPolicy.shouldBegin(
            start: CGPoint(x: 24, y: 400), velocity: rightward, splitFrameInHost: duoPortraitSplit,
            sidebarShown: false, canGoBack: false, sidewaysScrollerBlocks: true
        ))

        // Non-rail splits keep the compact 22 pt leading edge zone, expanding past any leading vertical bar inset.
        let plainPolicy = SplitOpenGesturePolicy(hasLeadingRail: false, railWidth: railWidth)
        let plainSplit = CGRect(x: 0, y: 0, width: 1032, height: 768)
        #expect(plainPolicy.maxStartX(splitOriginX: 0) == edgeMargin)
        #expect(plainPolicy.shouldBegin(
            start: CGPoint(x: edgeMargin, y: 300), velocity: rightward, splitFrameInHost: plainSplit,
            sidebarShown: false, canGoBack: false, sidewaysScrollerBlocks: false
        ))
        #expect(!plainPolicy.shouldBegin(
            start: CGPoint(x: edgeMargin + 1, y: 300), velocity: rightward, splitFrameInHost: plainSplit,
            sidebarShown: false, canGoBack: false, sidewaysScrollerBlocks: false
        ))
        let rotatedLeadingBarPolicy = SplitOpenGesturePolicy(hasLeadingRail: false, railWidth: 0, leadingInset: 84)
        #expect(rotatedLeadingBarPolicy.maxStartX(splitOriginX: 0) == 84 + edgeMargin)
        #expect(rotatedLeadingBarPolicy.shouldBegin(
            start: CGPoint(x: 84 + edgeMargin, y: 300), velocity: rightward, splitFrameInHost: plainSplit,
            sidebarShown: false, canGoBack: false, sidewaysScrollerBlocks: false
        ))

        // Snapshot slicing excludes the collapsed rail in side-by-side mode so the rail is never duplicated mid-drag.
        #expect(SplitOpenGesturePolicy.openingPageSourceRange(
            totalWidth: 951, beside: true, hasLeadingRail: true, collapsedEdge: railWidth
        ) == railWidth...951)
        #expect(SplitOpenGesturePolicy.openingPageSourceRange(
            totalWidth: 669, beside: false, hasLeadingRail: true, collapsedEdge: railWidth
        ) == 0...669)
        #expect(SplitOpenGesturePolicy.openingPageSourceRange(
            totalWidth: 951, beside: true, hasLeadingRail: false, collapsedEdge: 0
        ) == 0...951)

        // Normalized open fraction starts at 0 on the collapsed rail edge and reaches 1 at full sidebar width.
        #expect(SplitOpenGesturePolicy.openFraction(line: railWidth, collapsedEdge: railWidth, sidebarWidth: 320) == 0)
        #expect(SplitOpenGesturePolicy.openFraction(line: (railWidth + 320) / 2, collapsedEdge: railWidth, sidebarWidth: 320) == 0.5)
        #expect(SplitOpenGesturePolicy.openFraction(line: 320, collapsedEdge: railWidth, sidebarWidth: 320) == 1)
    }

    /// `SplitColumnControl` installs its `open` pan recognizer on the common ancestor enclosing both
    /// `DuoLeadingIconRail` and `UISplitViewController.view` (never on `UIWindow`), delays detail scroll pans when
    /// collapsed at root, and yields immediately to system interactive pop gestures and pushed secondary stacks.
    @Test func splitColumnControlHostsOpenGestureOnCommonAncestorAndYieldsToInteractivePop() throws {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: 951, height: 669)

        let hostVC = UIViewController()
        let containerView = UIView(frame: window.bounds)
        hostVC.view.addSubview(containerView)

        let anchorView = UIView(frame: containerView.bounds)
        containerView.addSubview(anchorView)

        let railView = UIView(frame: CGRect(x: 0, y: 0, width: Theme.Shell.tabBarItemWidth, height: 669))
        containerView.addSubview(railView)

        let split = UISplitViewController(style: .doubleColumn)
        let primary = UIViewController()
        let detailRoot = UIViewController()
        let detailScroll = UIScrollView(frame: CGRect(x: 0, y: 0, width: 800, height: 669))
        detailRoot.view.addSubview(detailScroll)
        let detailNav = UINavigationController(rootViewController: detailRoot)
        split.setViewController(primary, for: .primary)
        split.setViewController(detailNav, for: .secondary)
        split.preferredDisplayMode = .secondaryOnly

        hostVC.addChild(split)
        split.view.frame = CGRect(x: Theme.Shell.tabBarItemWidth, y: 0, width: 951 - Theme.Shell.tabBarItemWidth, height: 669)
        containerView.addSubview(split.view)
        split.didMove(toParent: hostVC)

        let control = SplitColumnControl.Control()
        let state = SplitColumnState()
        state.containerAnchor = anchorView
        control.drags = true
        control.hasLeadingRail = true
        control.railWidth = Theme.Shell.tabBarItemWidth
        control.state = state

        detailRoot.addChild(control)
        detailRoot.view.addSubview(control.view)
        control.didMove(toParent: detailRoot)

        window.rootViewController = hostVC
        window.makeKeyAndVisible()
        defer { window.isHidden = true }
        window.layoutIfNeeded()
        control.apply()

        // Host resolution selects the common ancestor (`containerView`), never `split.view` or `UIWindow`.
        let resolved = SplitColumnControl.Control.resolveOpenHost(
            for: split, hasLeadingRail: true, containerAnchor: anchorView
        )
        #expect(resolved === containerView)
        #expect(SplitColumnControl.Control.resolveOpenHost(
            for: split, hasLeadingRail: false, containerAnchor: anchorView
        ) === split.view)

        let openPan = try #require(control.installedOpenRecognizer)
        #expect(openPan.view === containerView, "open recognizer must cover the rail sibling outside split.view")

        // Collapsed at root: detail scroll pan waits for `open`, while system interactive pop gestures never wait.
        #expect(control.gestureRecognizer(openPan, shouldBeRequiredToFailBy: detailScroll.panGestureRecognizer))
        if let pop = detailNav.interactivePopGestureRecognizer {
            #expect(!control.gestureRecognizer(openPan, shouldBeRequiredToFailBy: pop))
        }
        if #available(iOS 26.0, *), let contentPop = detailNav.interactiveContentPopGestureRecognizer {
            #expect(!control.gestureRecognizer(openPan, shouldBeRequiredToFailBy: contentPop))
        }

        // Pushed secondary detail page (`canGoBack == true`): `open` never makes detail pans wait.
        detailNav.pushViewController(UIViewController(), animated: false)
        window.layoutIfNeeded()
        #expect(!control.gestureRecognizer(openPan, shouldBeRequiredToFailBy: detailScroll.panGestureRecognizer))
    }

    /// `SplitDragOverlayGeometry` keeps leading chrome (`0..<sidebarOrigin`, e.g. an 84 pt vertical side bar) intact
    /// and anchors the rail crossfade, sliding sidebar strip, detail page, dimming scrim, and collapse scrim at
    /// `sidebarOrigin` so `sidebarOrigin > 0` never fades out the leading bar or slides the sidebar from `x = 0`.
    @Test func splitDragOverlayGeometryAnchorsRailSidebarAndLeadingChromeAtSidebarOrigin() {
        let railWidth = Theme.Shell.tabBarItemWidth // 56 pt
        let sidebarWidth: CGFloat = 276
        let leadingBar: CGFloat = 84
        let totalWidth: CGFloat = 1024

        // 1. Opening drag in side-by-side mode with an 84 pt leading side bar (`sidebarOrigin > 0`).
        let leadingBeside = SplitDragOverlayGeometry(
            totalWidth: totalWidth,
            sidebarOrigin: leadingBar,
            sidebarWidth: sidebarWidth,
            collapsedSpan: railWidth,
            beside: true,
            opening: true,
            hasLeadingRail: true
        )
        #expect(leadingBeside.leadingChromeRange == 0...leadingBar)
        #expect(leadingBeside.collapsedEdge == leadingBar + railWidth)
        #expect(leadingBeside.expandedEdge == leadingBar + sidebarWidth)
        #expect(leadingBeside.railRange == leadingBar...(leadingBar + railWidth))
        #expect(leadingBeside.pageSourceRange == (leadingBar + railWidth)...totalWidth)

        let start = leadingBeside.frame(localLine: railWidth)
        #expect(start.dividerX == leadingBar + railWidth)
        #expect(start.openFraction == 0)
        #expect(start.leadingChromeTarget == 0...leadingBar)
        #expect(start.railTarget == leadingBar...(leadingBar + railWidth))
        #expect(start.railAlpha == 1)
        #expect(start.columnTarget == leadingBar...(leadingBar + railWidth))
        #expect(start.columnAlpha == 0)
        #expect(start.pageTarget == (leadingBar + railWidth)...totalWidth)
        #expect(start.scrimX == leadingBar && start.scrimWidth == railWidth)

        let midLocal = (railWidth + sidebarWidth) / 2
        let mid = leadingBeside.frame(localLine: midLocal)
        #expect(mid.dividerX == leadingBar + midLocal)
        #expect(mid.openFraction == 0.5)
        #expect(mid.leadingChromeTarget == 0...leadingBar)
        #expect(mid.railAlpha == 0)
        #expect(mid.columnTarget == leadingBar...(leadingBar + midLocal))
        #expect(mid.columnAlpha == 1)
        #expect(mid.pageTarget == (leadingBar + midLocal)...totalWidth)

        let end = leadingBeside.frame(localLine: sidebarWidth)
        #expect(end.dividerX == leadingBar + sidebarWidth)
        #expect(end.openFraction == 1)
        #expect(end.leadingChromeTarget == 0...leadingBar)
        #expect(end.columnTarget == leadingBar...(leadingBar + sidebarWidth))
        #expect(end.pageTarget == (leadingBar + sidebarWidth)...totalWidth)

        // 2. Opening drag in overlay mode with `sidebarOrigin > 0`: dim and page stay strictly in `sidebarOrigin...totalWidth`.
        let leadingOverlay = SplitDragOverlayGeometry(
            totalWidth: totalWidth,
            sidebarOrigin: leadingBar,
            sidebarWidth: sidebarWidth,
            collapsedSpan: railWidth,
            beside: false,
            opening: true,
            hasLeadingRail: true
        )
        #expect(leadingOverlay.pageSourceRange == leadingBar...totalWidth)
        let overlayMid = leadingOverlay.frame(localLine: midLocal)
        #expect(overlayMid.pageTarget == leadingBar...totalWidth)
        #expect(overlayMid.dimX == leadingBar && overlayMid.dimWidth == totalWidth - leadingBar)
        #expect(overlayMid.dimAlpha == Theme.Split.overDim * 0.5)
        #expect(overlayMid.leadingChromeTarget == 0...leadingBar)

        // 3. Closing drag with `sidebarOrigin > 0` keeps leading chrome intact and anchors scrim at `sidebarOrigin`.
        let leadingClosing = SplitDragOverlayGeometry(
            totalWidth: totalWidth,
            sidebarOrigin: leadingBar,
            sidebarWidth: sidebarWidth,
            collapsedSpan: railWidth,
            beside: true,
            opening: false,
            hasLeadingRail: true
        )
        #expect(leadingClosing.railRange == nil)
        #expect(leadingClosing.pageSourceRange == (leadingBar + sidebarWidth)...totalWidth)
        let closeMid = leadingClosing.frame(localLine: 120)
        #expect(closeMid.columnTarget == leadingBar...(leadingBar + 120))
        #expect(closeMid.scrimX == leadingBar && closeMid.scrimWidth == 120)

        // 4. Zero-origin split (`sidebarOrigin == 0`, Duo portrait / iPad) with `hasLeadingRail == false` (`collapsedSpan == 0`).
        let zeroRailOpen = SplitDragOverlayGeometry(
            totalWidth: 669,
            sidebarOrigin: 0,
            sidebarWidth: 320,
            collapsedSpan: 0,
            beside: false,
            opening: true,
            hasLeadingRail: false
        )
        #expect(zeroRailOpen.leadingChromeRange == nil)
        #expect(zeroRailOpen.railRange == nil)
        #expect(zeroRailOpen.pageSourceRange == 0...669)
        let zStart = zeroRailOpen.frame(localLine: 0)
        #expect(zStart.dividerX == 0 && zStart.openFraction == 0 && zStart.railAlpha == 0 && zStart.columnAlpha == 1)
        let zMid = zeroRailOpen.frame(localLine: 160)
        #expect(zMid.dividerX == 160 && zMid.openFraction == 0.5 && zMid.columnTarget == 0...160 && zMid.dimAlpha == Theme.Split.overDim * 0.5)
        #expect(zeroRailOpen.frame(localLine: 320).columnTarget == 0...320)
    }

    /// An outgoing `SplitColumnControl.Control` tearing down in `didMove(toParent: nil)` must never clear a
    /// replacement controller's container-anchor callback if SwiftUI briefly overlaps both instances.
    @Test func splitColumnStateContainerAnchorObserverResistsStaleControlTeardown() {
        let state = SplitColumnState()
        let firstOwner = NSObject()
        let secondOwner = NSObject()
        var firstCalls = 0
        var secondCalls = 0

        state.setContainerAnchorObserver(owner: firstOwner) { firstCalls += 1 }
        state.notifyContainerAnchorChanged()
        #expect(firstCalls == 1 && secondCalls == 0)

        // Replacement controller takes ownership before outgoing controller finishes teardown.
        state.setContainerAnchorObserver(owner: secondOwner) { secondCalls += 1 }
        state.clearContainerAnchorObserver(owner: firstOwner)
        state.notifyContainerAnchorChanged()
        #expect(firstCalls == 1 && secondCalls == 1, "stale owner teardown must preserve replacement observer")

        // Clearing with the active owner releases the observer.
        state.clearContainerAnchorObserver(owner: secondOwner)
        state.notifyContainerAnchorChanged()
        #expect(secondCalls == 1)
    }

    private func automation(_ enabled: Bool) throws {
        let library = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        defer { dlclose(library) }
        let set = try #require(dlsym(library, "_AXSSetAutomationEnabled"))
        typealias SetEnabled = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: SetEnabled.self)(enabled ? 1 : 0)
    }
}
