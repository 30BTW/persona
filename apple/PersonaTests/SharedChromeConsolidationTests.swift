#if os(iOS)
import Foundation
import SwiftUI
import Testing
@testable import Persona

/// Regression and contract tests for Track D UI primitive consolidation:
/// - Unified `ChromeCircleLabel` / `ChromeCircleButton` across the 5 circular button suites and inline copies.
struct SharedChromeConsolidationTests {
    private static var appleRoot: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
    }

    @MainActor @Test func chromeCircleStylesAndGeometryPreserveHIGAndBeautifulUISurface() {
        #expect(ChromeCircleStyle.glass.usesChromeSurface)
        #expect(!ChromeCircleStyle.chip.usesChromeSurface)
        #expect(!ChromeCircleStyle.tinted.usesChromeSurface)
        #expect(!ChromeCircleStyle.bare.usesChromeSurface)
        #expect(!ChromeCircleStyle.composer.usesChromeSurface)

        let duo = ChromeCircleMetrics.duo
        #expect(duo.diameter == Theme.Size.wellXL)
        #expect(duo.tapTargetDrawn == Theme.Size.wellXL)
        #expect(duo.geometry.effectiveTapTarget == Theme.Size.tapTarget)
        #expect(duo.maxTypeSize == .xxLarge)

        let shell = ChromeCircleMetrics.shell
        #expect(shell.diameter == Theme.Size.tapTarget)
        #expect(shell.tapTargetDrawn == nil)
        #expect(shell.geometry.effectiveTapTarget == Theme.Size.tapTarget)
        #expect(shell.maxTypeSize == .xxxLarge)

        let topBar = ChromeCircleMetrics.topBar
        #expect(topBar.diameter == Theme.Size.tapTarget)
        #expect(topBar.maxTypeSize == .xxLarge)

        let chip = ChromeCircleMetrics.capsuleChip()
        #expect(chip.diameter == Theme.Size.well)
        #expect(chip.maxTypeSize == .xxLarge)

        let compact = ChromeCircleMetrics.compactFloating()
        #expect(compact.diameter == Theme.Size.wellM)
        #expect(compact.maxTypeSize == .xxLarge)

        let fixed = ChromeCircleMetrics.fixed(diameter: 42)
        #expect(fixed.diameter == 42)
        #expect(fixed.fixedFrame)
    }

    @Test func duoGlassCircleButtonReusesDuoGlassCircleLabelAndChromeSurface() throws {
        let duoSource = try String(
            contentsOf: Self.appleRoot.appending(path: "Persona/Views/DuoMasterDetail.swift"),
            encoding: .utf8
        )
        let buttonStart = try #require(duoSource.range(of: "struct DuoGlassCircleButton:"))
        let labelStart = try #require(duoSource.range(of: "struct DuoGlassCircleLabel:"))
        let headerStart = try #require(duoSource.range(of: "struct DuoSplitMasterHeader"))
        let buttonBody = String(duoSource[buttonStart.lowerBound..<labelStart.lowerBound])
        let labelBody = String(duoSource[labelStart.lowerBound..<headerStart.lowerBound])

        #expect(buttonBody.contains("DuoGlassCircleLabel(symbol: symbol, tint: tint)"))
        #expect(buttonBody.contains(".chromeCircleControl("))
        #expect(!buttonBody.contains(".surface(interactive: true, in: .circle)"))

        #expect(labelBody.contains("ChromeCircleLabel(symbol: symbol, tint: tint, style: .glass, metrics: .duo)"))
        #expect(!labelBody.contains(".surface(interactive: true, in: .circle)"))

        let circleSource = try String(
            contentsOf: Self.appleRoot.appending(path: "Persona/DesignSystem/CircleChromeButton.swift"),
            encoding: .utf8
        )
        #expect(circleSource.contains(".chromeSurface(in: Circle())"))
    }

    @Test func allFiveCircularButtonSuitesDelegateToChromeCirclePrimitives() throws {
        let checks: [(path: String, expected: [String])] = [
            (
                "Persona/DesignSystem/ShellComponents.swift",
                [
                    "ChromeCircleLabel(symbol: symbol, style: .glass, metrics: .shell)",
                    ".chromeCircleControl(",
                ]
            ),
            (
                "Persona/Views/Chat/ConversationCapsuleTopBar.swift",
                [
                    "ChromeCircleLabel(",
                    ".chromeCircleControl(",
                    "style: .chip",
                ]
            ),
            (
                "Persona/Views/Chat/CompactFloatingChrome.swift",
                [
                    "ChromeCircleLabel(symbol: symbol, tint: tint, style: .bare",
                    "style: .tinted",
                    "style: .glass",
                    ".chromeCircleControl(",
                ]
            ),
            (
                "Persona/Views/Assistant/AssistantTopBar.swift",
                [
                    "ChromeCircleLabel(symbol: symbol, style: .glass, metrics: .topBar)",
                ]
            ),
            (
                "Persona/Views/Assistant/AssistantFullSearch.swift",
                [
                    "ChromeCircleLabel(symbol: Theme.Icon.close, style: .composer, metrics: .topBar)",
                    ".chromeCircleControl(",
                ]
            ),
            (
                "Persona/Views/Shell/MoreTab.swift",
                [
                    "ChromeCircleLabel(",
                    "metrics: .fixed(diameter: height, font: Theme.Font.heading)",
                ]
            ),
        ]

        for (path, expected) in checks {
            let source = try String(
                contentsOf: Self.appleRoot.appending(path: path),
                encoding: .utf8
            )
            for snippet in expected {
                #expect(source.contains(snippet), "\(path) should contain \(snippet)")
            }
        }
    }

    @Test func duoSplitChromeLogicManagesSearchToggleAndTopInset() {
        var isOpen = false
        var query = ""
        #expect(!DuoSplitChromeLogic.showsSearchField(showsSearch: true, isOpen: isOpen, query: query))

        DuoSplitChromeLogic.toggleSearch(isOpen: &isOpen, query: &query)
        #expect(isOpen)
        #expect(DuoSplitChromeLogic.showsSearchField(showsSearch: true, isOpen: isOpen, query: query))
        #expect(!DuoSplitChromeLogic.showsSearchField(showsSearch: false, isOpen: isOpen, query: query))

        query = "roadmap"
        DuoSplitChromeLogic.toggleSearch(isOpen: &isOpen, query: &query)
        #expect(!isOpen)
        #expect(query.isEmpty, "closing split search clears query")
        #expect(!DuoSplitChromeLogic.showsSearchField(showsSearch: true, isOpen: isOpen, query: query))

        query = "persisted"
        #expect(DuoSplitChromeLogic.showsSearchField(showsSearch: true, isOpen: false, query: query))

        #expect(DuoSplitChromeLogic.detailActionsTopInset(active: false, reservesTopInset: true) == 0)
        #expect(DuoSplitChromeLogic.detailActionsTopInset(active: true, reservesTopInset: false) == 0)
        #expect(DuoSplitChromeLogic.detailActionsTopInset(active: true, reservesTopInset: true) == Theme.Size.tapTarget + Theme.Space.s)
    }

    @Test func duoMasterDetailPagesAndDirectionPageShareConsolidatedPrimitives() throws {
        let masterFiles = [
            "Persona/Features/TasksKernel/CoreTasksListView.swift",
            "Persona/Features/TasksKernel/PersonalTodosView.swift",
            "Persona/Views/Knowledge/KnowledgeView.swift",
            "Persona/Views/Inbox/InboxView.swift",
        ]
        for path in masterFiles {
            let source = try String(contentsOf: Self.appleRoot.appending(path: path), encoding: .utf8)
            #expect(source.contains("DuoSearchableMasterColumn("), "\(path) should use DuoSearchableMasterColumn")
            #expect(!source.contains("@State private var splitSearchOpen"), "\(path) should not duplicate splitSearchOpen state")
        }

        let detailFiles = [
            "Persona/Features/TasksKernel/CoreTaskDetailView.swift",
            "Persona/Features/TasksKernel/PersonalTodosView.swift",
            "Persona/Views/Knowledge/KnowledgeView.swift",
            "Persona/Views/Todos/TodoDetailView.swift",
        ]
        for path in detailFiles {
            let source = try String(contentsOf: Self.appleRoot.appending(path: path), encoding: .utf8)
            #expect(source.contains(".duoSplitDetailChrome("), "\(path) should use .duoSplitDetailChrome")
        }

        let inboxViewSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Inbox/InboxView.swift"), encoding: .utf8)
        #expect(inboxViewSource.contains(".duoSplitDetailHeaderChrome("))

        let directionSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Assistant/DirectionPage.swift"), encoding: .utf8)
        #expect(directionSource.contains("private func directionList("))
        #expect(!directionSource.contains("private func compactListContent("))
        let listMatches = directionSource.components(separatedBy: "List {").count - 1
        #expect(listMatches == 1, "DirectionPage should declare a single unified List, found \(listMatches)")
    }

    @Test func newConversationHomeLayoutUnifiesShellAndAssistantHomes() throws {
        let shell = NewConversationHomeLayout.shell
        #expect(shell.isShell)
        #expect(shell.welcomeCardRows == 2)
        #expect(shell.welcomeHorizontalPadding == Theme.Space.l)
        #expect(shell.welcomeBottomPadding == 0)
        #expect(shell.showsTabBarNotice)
        #expect(shell.showsNeedsYou)
        #expect(shell.showsErrorBeforePending)
        #expect(shell.tracksMentionAndNeedsRoom)

        let assistant = NewConversationHomeLayout.assistant
        #expect(!assistant.isShell)
        #expect(assistant.welcomeCardRows == nil)
        #expect(assistant.welcomeHorizontalPadding == Theme.Space.xl)
        #expect(assistant.welcomeBottomPadding == Theme.Space.xl)
        #expect(!assistant.showsTabBarNotice)
        #expect(!assistant.showsNeedsYou)
        #expect(!assistant.showsErrorBeforePending)
        #expect(!assistant.tracksMentionAndNeedsRoom)

        let shellSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Shell/ShellHome.swift"), encoding: .utf8)
        #expect(shellSource.contains("struct NewConversationHome<"))
        #expect(shellSource.contains("StartErrorNote(text: error)"))

        let assistantSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Assistant/AssistantHomeViews.swift"), encoding: .utf8)
        let homeStart = try #require(assistantSource.range(of: "struct AssistantHome: View"))
        let welcomeStart = try #require(assistantSource.range(of: "struct AssistantWelcome: View"))
        let homeBody = String(assistantSource[homeStart.lowerBound..<welcomeStart.lowerBound])
        #expect(homeBody.contains("NewConversationHome("))
        #expect(homeBody.contains("layout: .assistant"))
        #expect(!homeBody.contains("FirstMessagePending("))
        #expect(!homeBody.contains("ReadinessHomeCard("))
    }

    @MainActor @Test func duoSplitRowAndMasterColumnPrimitivesUnifySelectionPlaceholderAndSearch() throws {
        #expect(DuoSplitRowHighlight.listRow != DuoSplitRowHighlight.roundedBackground)
        _ = DuoSplitRowStyle.selectionTint

        let duoSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/DuoMasterDetail.swift"), encoding: .utf8)
        #expect(duoSource.contains("struct DuoMasterColumn<"))
        #expect(duoSource.contains("static var selectionTint: Color { Theme.accentTint }"))
        #expect(duoSource.contains("func duoSplitRowSelected("))

        let coreTasksSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Features/TasksKernel/CoreTasksListView.swift"), encoding: .utf8)
        #expect(coreTasksSource.contains(".duoSplitRowSelected(isSelected)"))
        #expect(!coreTasksSource.contains("Theme.accent.opacity(0.12)"))

        let directionSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Assistant/DirectionPage.swift"), encoding: .utf8)
        #expect(directionSource.contains("DuoMasterColumn("))
        #expect(directionSource.contains("SplitPlaceholder("))
        #expect(!directionSource.contains("DuoSplitMasterHeader("))

        let chatsSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Chats/ChatsView.swift"), encoding: .utf8)
        let agentsListSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Chats/AgentsListView.swift"), encoding: .utf8)
        let splitPlaceholderCount = chatsSource.components(separatedBy: "SplitPlaceholder(").count - 1
        #expect(splitPlaceholderCount == 1, "ChatsView should define SplitPlaceholder once via agentsSplitPlaceholder, found \(splitPlaceholderCount)")
        #expect(agentsListSource.contains("SearchCapsuleField("))
        #expect(!chatsSource.contains(".textFieldStyle(.roundedBorder)"))
        #expect(!agentsListSource.contains(".textFieldStyle(.roundedBorder)"))
    }

    @MainActor @Test func knowledgeAndInboxConsolidateLoadableContentDuoSplitRowAndActionSheets() throws {
        let state = InboxActionSheetsState()
        #expect(!state.hasActiveSheet)

        state.todoRequest = InboxTodoRequest(items: [])
        #expect(state.hasActiveSheet)
        state.resetForScopeChange()
        #expect(!state.hasActiveSheet)

        state.linkingItems = []
        #expect(state.hasActiveSheet)
        state.resetForScopeChange()
        #expect(!state.hasActiveSheet)

        state.creatingTaskItems = []
        #expect(state.hasActiveSheet)
        state.resetForScopeChange()
        #expect(!state.hasActiveSheet)

        let knowledgeSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Knowledge/KnowledgeView.swift"), encoding: .utf8)
        #expect(knowledgeSource.contains("LoadableContent("))
        #expect(knowledgeSource.contains("LoadProblem(text: error)"))
        #expect(knowledgeSource.contains("DuoSplitRowLink("))
        #expect(!knowledgeSource.contains("Label(error, systemImage: Theme.Icon.error).foregroundStyle(Theme.danger)"))
        #expect(!knowledgeSource.contains("Label(searchError, systemImage: Theme.Icon.error).foregroundStyle(Theme.danger)"))
        #expect(!knowledgeSource.contains("Section { ProgressView().frame(maxWidth: .infinity)"))

        let inboxSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Inbox/InboxView.swift"), encoding: .utf8)
        let inboxDetailSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Inbox/InboxDetailView.swift"), encoding: .utf8)
        let inboxRowSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Inbox/InboxRowViews.swift"), encoding: .utf8)
        let inboxFiltersSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Inbox/InboxFiltersAndEmpty.swift"), encoding: .utf8)
        let combinedInbox = [inboxSource, inboxDetailSource, inboxRowSource, inboxFiltersSource].joined(separator: "\n")
        let inboxPlaceholderCount = combinedInbox.components(separatedBy: "SplitPlaceholder(").count - 1
        #expect(inboxPlaceholderCount == 1, "Inbox views should define SplitPlaceholder once via InboxSplitPlaceholder, found \(inboxPlaceholderCount)")
        #expect(inboxSource.contains("DuoSplitRowLink("))
        #expect(inboxSource.contains("SearchCapsuleField("))
        #expect(!combinedInbox.contains(".textFieldStyle(.roundedBorder)"))
        let coordinatorCalls = combinedInbox.components(separatedBy: ".inboxActionSheets(").count - 1
        #expect(coordinatorCalls == 2, "InboxPage and InboxDetailView should both mount .inboxActionSheets, found \(coordinatorCalls)")
        #expect(!combinedInbox.contains("InboxMoveFolderSheet("))
        #expect(!combinedInbox.contains("InboxPolicySheet("))
        #expect(!combinedInbox.contains("InboxDueSheet("))
        #expect(!combinedInbox.contains("InboxLinkTaskSheet("))
        #expect(!combinedInbox.contains("InboxCreateTaskSheet("))

        let coordinatorSource = try String(contentsOf: Self.appleRoot.appending(path: "Persona/Views/Inbox/InboxSheetsCoordinator.swift"), encoding: .utf8)
        #expect(coordinatorSource.contains("struct InboxSheetsCoordinator: ViewModifier"))
        #expect(coordinatorSource.contains("InboxMoveFolderSheet("))
        #expect(coordinatorSource.contains("InboxPolicySheet("))
        #expect(coordinatorSource.contains("InboxDueSheet("))
        #expect(coordinatorSource.contains("InboxLinkTaskSheet("))
        #expect(coordinatorSource.contains("InboxCreateTaskSheet("))
    }
}
#endif
