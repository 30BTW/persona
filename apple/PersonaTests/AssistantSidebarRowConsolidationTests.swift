import Foundation
import SwiftUI
import Testing
@testable import Persona
import PersonaWire

/// Regression tests for the `AssistantSidebar` modular split and consolidation of its four duplicated
/// row constructors (`extensionRow`, `tabPlaceRow`, `mainButton`, `plainActionWithBadge`).
struct AssistantSidebarRowConsolidationTests {
    private static let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()

    @Test func fourRowConstructorsConsolidateOntoSingleSidebarButtonRow() throws {
        let sidebarSource = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Assistant/AssistantSidebar.swift"), encoding: .utf8)
        let buildersSource = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Assistant/AssistantSidebarRowBuilders.swift"), encoding: .utf8)

        let extStart = try #require(sidebarSource.range(of: "@ViewBuilder func extensionRow("))
        let tabStart = try #require(sidebarSource.range(of: "func tabPlaceRow(", range: extStart.upperBound..<sidebarSource.endIndex))
        let rowStart = try #require(sidebarSource.range(of: "func row(_ s: Session", range: tabStart.upperBound..<sidebarSource.endIndex))

        let mainStart = try #require(buildersSource.range(of: "func mainButton("))
        let actionStart = try #require(buildersSource.range(of: "@ViewBuilder func action(", range: mainStart.upperBound..<buildersSource.endIndex))
        let plainStart = try #require(buildersSource.range(of: "func plainActionWithBadge<", range: actionStart.upperBound..<buildersSource.endIndex))
        let headingStart = try #require(buildersSource.range(of: "@ViewBuilder func heading<", range: plainStart.upperBound..<buildersSource.endIndex))

        let extBody = String(sidebarSource[extStart.lowerBound..<tabStart.lowerBound])
        let tabBody = String(sidebarSource[tabStart.lowerBound..<rowStart.lowerBound])
        let mainBody = String(buildersSource[mainStart.lowerBound..<actionStart.lowerBound])
        let plainBody = String(buildersSource[plainStart.lowerBound..<headingStart.lowerBound])

        // All four constructors delegate to the shared row builder instead of duplicating button/padding/shade layout.
        #expect(extBody.contains("sidebarActionRow("))
        #expect(tabBody.contains("sidebarButtonRow("))
        #expect(mainBody.contains("sidebarButtonRow("))
        #expect(plainBody.contains("sidebarButtonRow("))

        for (name, body) in [("extensionRow", extBody), ("tabPlaceRow", tabBody), ("mainButton", mainBody), ("plainActionWithBadge", plainBody)] {
            #expect(!body.contains("minHeight: Theme.Sidebar.row"), "\(name) should inherit row height from sidebarButtonRow")
            #expect(!body.contains("SidebarSelectedShade()"), "\(name) should inherit selected shade from sidebarButtonRow")
        }

        // Icon rendering goes through Theme.Icon.image instead of raw Image(systemName:).
        #expect(!sidebarSource.contains("Image(systemName:"))
        #expect(!buildersSource.contains("Image(systemName:"))
    }

    @Test func splitSidebarFilesExistAndHoldExpectedSections() throws {
        let files = [
            ("Persona/Views/Assistant/AssistantDrawerLayout.swift", "struct AssistantDrawerLayout"),
            ("Persona/Views/Assistant/AssistantSidebarPresenters.swift", "struct AssistantSidebarPresenters: ViewModifier"),
            ("Persona/Views/Assistant/AssistantSidebarGroups.swift", "enum AssistantSidebarGroups"),
            ("Persona/Views/Assistant/AssistantSidebarPlaces.swift", "func shellSyncedPageRow("),
            ("Persona/Views/Assistant/AssistantSidebarFooter.swift", "var newChatLabel: some View"),
            ("Persona/Views/Assistant/AssistantSidebarSupportingViews.swift", "struct AssistantProfileFooter: View"),
            ("Persona/Views/Assistant/AssistantSidebarConversations.swift", "@ViewBuilder func conversations("),
            ("Persona/Views/Assistant/AssistantSidebarRowBuilders.swift", "func sidebarButtonRow<"),
        ]
        for (rel, anchor) in files {
            let text = try String(contentsOf: Self.apple.appending(path: rel), encoding: .utf8)
            #expect(text.contains(anchor), "\(rel) should contain \(anchor)")
        }
    }

    @MainActor
    @Test func sidebarFeedCachesExpandedChatsAndHistoryProjections() throws {
        let feed = SidebarFeed()
        let s1: Session = try JSON.decoder.decode(
            Session.self,
            from: Data(#"{"machine_id":"mac","session_id":"c1","title":"One","cwd":"/","state":"idle","status":"idle","updated_at":"2026-12-29T10:00:00Z"}"#.utf8)
        )
        let s2: Session = try JSON.decoder.decode(
            Session.self,
            from: Data(#"{"machine_id":"mac","session_id":"c2","title":"Two","cwd":"/","state":"needs_you","status":"idle","updated_at":"2026-12-29T11:00:00Z"}"#.utf8)
        )
        var facts = AssistantSidebarGroups.Facts()

        let first = feed.chats([s1, s2], facts: facts)
        #expect(first.sections.waiting.map(\.sessionID) == ["c2"])
        #expect(first.sections.recent.map(\.sessionID) == ["c1"])
        #expect(feed.chatsComputeCount == 1)

        // Repeated redraws with identical sessions and facts hit cache without rerunning arrange().
        let second = feed.chats([s1, s2], facts: facts)
        #expect(second.sections == first.sections)
        #expect(feed.chatsComputeCount == 1)

        // Changing facts (e.g. pinning a chat) invalidates cache immediately.
        facts.pinnedIDs = ["c1"]
        let third = feed.chats([s1, s2], facts: facts)
        #expect(third.pinned.map(\.sessionID) == ["c1"])
        #expect(feed.chatsComputeCount == 2)

        // History projection caches identically and invalidates on pin/order changes.
        let hist1 = feed.history([s1, s2], main: nil, pins: [], background: nil, order: [], tasks: .none, includeTasks: false)
        let hist2 = feed.history([s1, s2], main: nil, pins: [], background: nil, order: [], tasks: .none, includeTasks: false)
        #expect(hist1.recent.map(\.sessionID) == hist2.recent.map(\.sessionID))
        #expect(feed.historyComputeCount == 1)

        let hist3 = feed.history([s1, s2], main: nil, pins: ["c1"], background: nil, order: [], tasks: .none, includeTasks: false)
        #expect(hist3.pinned.map(\.sessionID) == ["c1"])
        #expect(feed.historyComputeCount == 2)
    }

    @MainActor
    @Test func extensionSelectionAndLayoutEchoGuardPreserveSemantics() {
        let scope = ExtensionSlots.Scope(hub: "hub-1", group: "g1", manager: nil)
        let routeA = ExtensionNavRoute(owner: "ext.alpha", ui: "home", title: "Alpha", scope: scope)
        let routeB = ExtensionNavRoute(owner: "ext.beta", ui: "home", title: "Beta", scope: scope)
        #expect(AssistantSidebar.isExtensionSelected(routeA, shown: .extensionPage(routeA)))
        #expect(!AssistantSidebar.isExtensionSelected(routeA, shown: .extensionPage(routeB)))
        #expect(!AssistantSidebar.isExtensionSelected(routeA, shown: .inbox))
        #expect(!AssistantSidebar.isExtensionSelected(routeA, shown: nil))

        var guarder = LayoutEchoGuard()
        let first = guarder.accepts(16, now: 1.0)
        let jitter = guarder.accepts(16.2, now: 1.05)
        let moved = guarder.accepts(24, now: 1.1)
        // Immediate bounce back to previous value within echo window is rejected.
        let echo = guarder.accepts(16, now: 1.2)
        // Returning after echo window is accepted.
        let settled = guarder.accepts(16, now: 2.0)
        #expect(first)
        #expect(!jitter)
        #expect(moved)
        #expect(!echo)
        #expect(settled)
    }

    @Test func headingMenuEmptyAndMinHeightContracts() {
        #expect(HeadingMenu.isEmpty(EmptyView()))
        let absent: Text? = nil
        #expect(HeadingMenu.isEmpty(absent))
        #expect(!HeadingMenu.isEmpty(Text("Action")))
        #expect(HeadingMenu.minHeight(EmptyView.self) == nil)
        #expect(HeadingMenu.minHeight(Text.self) == Theme.Size.wellXS)
    }
}
