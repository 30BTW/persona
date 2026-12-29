import BeautifulUI
import PersonaKit
import SwiftUI
import UIKit
import PersonaWire

extension AssistantSidebar {
    /// Persona's face and name with where it runs (a tap: its profile), Settings on the right (the tab bar is hidden while
    /// the drawer is out).
    @ViewBuilder var footer: some View {
        if isShellLayout {
            shellFooter
            // The iPad's column (the envShell's places beside the conversation): Persona's face and where it runs stay
            // at the foot, under the envShell's New Chat + Settings (2026-11-05 user: the bottom left is fine).
            if drawer == nil {
                AssistantProfileFooter(machineID: machineID, openProfile: openProfile, openSettings: nil)
            }
        } else {
            AssistantProfileFooter(machineID: machineID, openProfile: openProfile, openSettings: openSettings)
        }
    }

    /// The foot's New Chat pill, in the Theme Color (#1312), or a circular accent button in `DuoTrailingActionRail` (#48627).
    @ViewBuilder var newChatLabel: some View {
        if isVerticalRailFoot {
            ThemedIcon(Theme.Icon.compose)
                .font(Theme.Font.heading)
                .foregroundStyle(.white)
                .scaledFrame(width: Theme.Shell.systemBarItem, height: Theme.Shell.systemBarItem)
                .background(Theme.accent, in: .circle)
                .shadow(color: StyleSpec.current.softShadow, radius: Theme.Space.s, y: Theme.Space.xxs)
                .contentShape(.circle)
        } else {
            Label("New Chat [Quick Actions ea4b29]", systemImage: Theme.Icon.compose)
                .font(Theme.Font.bodyStrong)
                .foregroundStyle(.white)
                .lineLimit(1)
                .fixedSize()
                .padding(.horizontal, isDuoRegular ? Theme.Space.l : Theme.Space.xl)
                .scaledFrame(height: isDuoRegular ? Theme.Size.tapTarget : Theme.Size.avatarL)
                .background(Theme.accent, in: .capsule)
                .contentShape(.capsule)
        }
    }

    struct FootButtonTarget: ViewModifier {
        let verticalRail: Bool
        let regular: Bool

        func body(content: Content) -> some View {
            if verticalRail {
                content
            } else {
                content.tapTargetFrame(drawn: regular ? Theme.Size.tapTarget : Theme.Size.avatarL)
            }
        }
    }

    /// The Sidebar layout's search, over the whole window: on the Agents while an Agent's chat is in front (the tab
    /// follows what is in front there), else on Persona's chats (#4206).
    func openFullSearch() {
        #if os(iOS)
        if isVerticalRailFoot { Haptics.tap() }
        sidebarUI.searchScope = (shownAgentKey != nil || envModel.selectedTabNow == .chats) ? .agents : .chats
        sidebarUI.fullSearch = true
        #endif
    }
}
