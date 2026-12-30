import PersonaKit
import PersonaWire
import SwiftUI
#if os(iOS)
import UIKit
#endif

/// Workspace split/single pane switching, Git/Files workspace panes, and `TerminalCover` extracted from `ChatView.swift`.
extension ChatView {
    /// A swipe to the right goes from files or Git back to the chat. To the left there is none: on the chat a drag to
    /// the left quotes a message (#1058); files are behind the header's folder button. On the chat it is off: there it
    /// would do nothing, and the system's swipe back from anywhere on a pushed page is the page's (#9971).
    var swipeablePanes: some View {
        #if os(visionOS)
        // A pinch-and-drag scrolls on visionOS; a sideways drag here would take it. The panes switch with their buttons.
        paneContent
        #else
        paneContent
            .gesture(SwipeTo(direction: .right, enabled: style == .dev && pane != .chat) { swipePane(forward: false) })
        #endif
    }

    @ViewBuilder var paneContent: some View {
        #if os(iOS)
        if style == .dev && horizontalSizeClass == .regular {
            workspaceSplitPane()
        } else {
            singlePaneContent
        }
        #else
        singlePaneContent
        #endif
    }

    #if os(iOS)
    func workspaceSplitPane() -> some View {
        ChatWorkspaceSplit(
            pane: $pane,
            availablePanes: panes,
            canTerminal: session?.canTerminal == true,
            chatMaxWidth: wideWidth ? Self.wideReadableWidth : Self.readableWidth,
            workspaceTopInset: sideHeaderTopInset
        ) {
            chatPane.stackSegment()
        } chatHeader: {
            if sideBars { sideHeader } else { devChrome }
        } workspace: { selected, inSplit in
            switch selected {
            case .terminal:
                if session?.canTerminal == true {
                    TerminalPanel(key: key, switchTo: switchTo, onKeyboard: terminalKeyboard)
                        .padding(.horizontal, inSplit ? Theme.Space.m : Theme.Space.l)
                        .padding(.bottom, Theme.Space.s)
                        .padding(.top, inSplit ? 0 : (chrome.height - min(chrome.collapse, chrome.maxCollapse)))
                } else {
                    EmptyView()
                }
            case .git: gitWorkspacePane(inSplit: inSplit)
            case .files: fileWorkspacePane(inSplit: inSplit)
            case .chat: EmptyView()
            }
        }
    }
    #endif

    @ViewBuilder var singlePaneContent: some View {
        switch pane {
        case .chat: chatPane.stackSegment().transition(.move(edge: .leading))
        case .terminal:
            if session?.canTerminal == true {
                TerminalPanel(key: key, switchTo: switchTo, onKeyboard: terminalKeyboard)
                    .padding(.horizontal, Theme.Space.l).padding(.bottom, Theme.Space.s)
                    .padding(.top, style == .dev ? chrome.height - min(chrome.collapse, chrome.maxCollapse) : 0)
            } else { chatPane.stackSegment() }
        // Files and Git come in from the right (a swipe to the left), the chat back from the left.
        case .git: gitWorkspacePane(inSplit: false)
        case .files: fileWorkspacePane(inSplit: false)
        }
    }

    func gitWorkspacePane(inSplit: Bool = false) -> some View {
        GitPane(machineID: key.machineID, group: key.group, cwd: session?.cwd ?? "", status: sharedGit, review: openReview,
                commentKey: session?.canSend == false ? nil : key)
            #if os(iOS)
            .safeAreaInset(edge: .top, spacing: Theme.Space.flush) {
                if !inSplit { workspaceShortcuts() }
            }
            #endif
            .padding(.top, inSplit ? 0 : headerRoom)
            .transition(.move(edge: .trailing))
    }

    func fileWorkspacePane(inSplit: Bool = false) -> some View {
        FilesPane(machineID: key.machineID, group: key.group, cwd: session?.cwd ?? "", git: git, key: key,
                  reloadGit: { await loadGit() }, reveal: $filesReveal, transfers: folderTransfers)
            #if os(iOS)
            .safeAreaInset(edge: .top, spacing: Theme.Space.flush) {
                if !inSplit { workspaceShortcuts() }
            }
            #endif
            .padding(.top, inSplit ? 0 : headerRoom)
            .transition(.move(edge: .trailing))
    }

    /// Typing on the terminal folds the header to its slim bar, so the rows over the keyboard go to the terminal; the
    /// keyboard going down opens it again.
    func terminalKeyboard(_ up: Bool) {
        guard style == .dev else { return }
        chrome.fold(to: up ? chrome.maxCollapse : 0, animation: Theme.Motion.layout)
    }

    /// Git only for repositories, files only when we know the directory; the assistant has neither.
    var panes: [SessionPane] {
        guard let session else { return [.chat] }
        return AgentMenuFacts.panes(session, git: AgentMenuRouting.shared.gitStatus(session))
    }

    var paneBadges: [SessionPane: String] {
        AgentMenuFacts.paneBadges(session.flatMap { AgentMenuRouting.shared.gitStatus($0) })
    }

    var sharedGit: Binding<GitStatus?> {
        Binding(get: { git }, set: { new in
            if let session { AgentMenuRouting.shared.store.set(new, for: .init(session: session.key, cwd: session.cwd)) }
        })
    }

    func loadGit() async {
        guard style == .dev, let session, !session.cwd.isEmpty, let api = model.api(session.group) else { return }
        await AgentMenuRouting.shared.store.load(.init(session: session.key, cwd: session.cwd), api: api)
    }
}

/// The session's live terminal, come up from the bottom over the page (Terminal, or the terminal button of a reply): all
/// of the screen goes to it — no title, no tabs — under a slim bar that drags it back down (a tap on its handle or its
/// Close too), there in every state, a session that isn't running included (#4328).
/// Its size does not change with anything around it but the keyboard (a new size is a resize of the pane it drives).
/// A plain terminal opened from Terminals renames its tab from the bar's ⋯ (#6996), the same prompt as its row's.
struct TerminalCover: View {
    @Environment(\.dismiss) private var dismiss
    let key: SessionKey
    var switchTo: ((SessionKey) -> Void)?
    /// Resume in Terminal (#5521): resume the stopped Agent as the terminal comes up.
    var resumeOnOpen = false
    /// Rename… in the bar's ⋯: the tab, and what saves a new name (true once the computer took it). Nil: the bar keeps
    /// its settings button (an Agent's terminal: its chat's ⋯ renames it).
    var rename: Rename? = nil
    @State private var offset: CGFloat = 0
    @State private var renaming: TabRename.Target?
    /// The name saved here, which the next Rename… starts from.
    @State private var renamed: String?

    struct Rename {
        var target: TabRename.Target
        var save: (TabRename.Target, String) async -> Bool
    }

    /// The slim bar's drag, close and rename, apart from `body`: inline, the visionOS build gives up type-checking it.
    private var grab: TerminalGrab {
        TerminalGrab(
            dragged: { offset = max(0, $0) },
            released: { distance, predicted in
                if distance > 140 || predicted > 420 { close() } else { withAnimation(Theme.Motion.springBack) { offset = 0 } }
            },
            close: close,
            rename: rename.map { r in { renaming = current(r) } })
    }

    /// How much the page under it is dimmed: less as the terminal goes down.
    private var dim: Double {
        let down: CGFloat = min(offset / 500, 1)
        return Double(0.4 * (1 - down))
    }

    var body: some View {
        TerminalPanel(key: key, switchTo: switchTo, resumeOnOpen: resumeOnOpen, grab: grab)
            .padding(.horizontal, Theme.Space.xs)
            .padding(.bottom, Theme.Space.xxs)
            .offset(y: offset)
            .background {
                // The page shows through, dimmed less as the terminal goes down.
                Color.black.opacity(dim).ignoresSafeArea()
            }
            .accessibilityAction(.escape) { close() } // VoiceOver's scrub, as on any sheet (#4328)
            .renameTerminalAlert($renaming) { t, name in
                guard let rename else { return }
                let before = renamed
                renamed = TabRename.cleaned(name)
                Task { if !(await rename.save(t, name)) { renamed = before } }
            }
    }

    private func current(_ r: Rename) -> TabRename.Target {
        var t = r.target
        if let renamed { t.name = renamed }
        return t
    }

    private func close() { dismiss() }
}
