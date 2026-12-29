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
        let source = try String(contentsOf: Self.apple.appending(path: "Persona/Views/Assistant/AssistantSidebar.swift"), encoding: .utf8)

        let extStart = try #require(source.range(of: "@ViewBuilder func extensionRow("))
        let tabStart = try #require(source.range(of: "func tabPlaceRow(", range: extStart.upperBound..<source.endIndex))
        let mainStart = try #require(source.range(of: "func mainButton(", range: tabStart.upperBound..<source.endIndex))
        let actionStart = try #require(source.range(of: "@ViewBuilder func action(", range: mainStart.upperBound..<source.endIndex))
        let plainStart = try #require(source.range(of: "func plainActionWithBadge<", range: actionStart.upperBound..<source.endIndex))
        let convStart = try #require(source.range(of: "// MARK: Conversations", range: plainStart.upperBound..<source.endIndex))

        let extBody = String(source[extStart.lowerBound..<tabStart.lowerBound])
        let tabBody = String(source[tabStart.lowerBound..<mainStart.lowerBound])
        let mainBody = String(source[mainStart.lowerBound..<actionStart.lowerBound])
        let plainBody = String(source[plainStart.lowerBound..<convStart.lowerBound])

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
        #expect(!source.contains("Image(systemName:"))
    }

    @Test func splitSidebarFilesExistAndHoldExpectedSections() throws {
        let files = [
            ("Persona/Views/Assistant/AssistantDrawerLayout.swift", "struct AssistantDrawerLayout"),
            ("Persona/Views/Assistant/AssistantSidebarPresenters.swift", "struct AssistantSidebarPresenters: ViewModifier"),
            ("Persona/Views/Assistant/AssistantSidebarGroups.swift", "enum AssistantSidebarGroups"),
            ("Persona/Views/Assistant/AssistantSidebarPlaces.swift", "func shellSyncedPageRow("),
            ("Persona/Views/Assistant/AssistantSidebarFooter.swift", "var newChatLabel: some View"),
        ]
        for (rel, anchor) in files {
            let text = try String(contentsOf: Self.apple.appending(path: rel), encoding: .utf8)
            #expect(text.contains(anchor), "\(rel) should contain \(anchor)")
        }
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
