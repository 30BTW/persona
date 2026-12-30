import Foundation
import Testing

/// Guards the Track 4A modular split of `ChatView.swift` (#48979):
/// - Standalone subviews and coordinator extensions stay separated into focused files.
/// - Retired `ChatChrome.folds` stays absent across the split modules.
/// - Direct `AppStyle.current` reads and double `AnyView` erasures do not creep back in.
struct ChatViewModularizationTests {
    private static let chatDir = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent()
        .deletingLastPathComponent()
        .appending(path: "Persona/Views/Chat")

    private static let splitFiles = [
        "ChatView.swift",
        "ChatHeaderBar.swift",
        "ChatNavigationLinks.swift",
        "ChatFooterStack.swift",
        "ChatTranscriptScroll.swift",
        "ChatWorkspacePanes.swift",
        "ChatModalPresenter.swift",
        "ChatLifecycleDriver.swift",
        "ChatChromeModifiers.swift",
        "ChatComposerHost.swift",
        "ComposerMenusAndPrompts.swift",
        "ComposerSupportingViews.swift",
        "ComposerModifiersCoordinator.swift",
        "WorkStepViews.swift",
        "SlashMenuViews.swift",
        "ChatStatusNotes.swift",
        "ChatLine.swift",
    ]

    private static func read(_ file: String) throws -> String {
        try String(contentsOf: chatDir.appending(path: file), encoding: .utf8)
    }

    @Test func chatViewDelegatesToExtractedCoordinators() throws {
        let chat = try Self.read("ChatView.swift")
        #expect(chat.contains("let stage1 = applyChatSurface(stage0)"))
        #expect(chat.contains("let stage2 = applyChatPresentation(stage1)"))
        #expect(chat.contains("let stage4 = applyChatSessionModals(stage3)"))
        #expect(chat.contains("let stage7 = applyChatSheetModals(stage6)"))
        #expect(chat.contains("let stage8 = applyChatModeConfirmAlert(stage7)"))
        #expect(chat.contains("return applyChatPageShell(stage9)"))
        let scroll = try Self.read("ChatTranscriptScroll.swift")
        #expect(scroll.contains("applyChatMessageSheets("))

        let modals = try Self.read("ChatModalPresenter.swift")
        #expect(modals.contains("func applyChatSessionModals("))
        #expect(modals.contains("func applyChatDetailModals("))
        #expect(modals.contains("func applyChatSheetModals("))
        #expect(modals.contains("func applyChatMessageSheets("))
        #expect(modals.contains("func requestMode("))

        let lifecycle = try Self.read("ChatLifecycleDriver.swift")
        #expect(lifecycle.contains("func applyChatActivityTasks("))
        #expect(lifecycle.contains("func applyChatEnvironmentAndTasks("))
        #expect(lifecycle.contains("func applyChatLifecycleObservers("))
        #expect(lifecycle.contains("func applyChatPageShell("))
        #expect(lifecycle.contains("static func forwardDraft("))
        #expect(lifecycle.contains("final class ChatScratch"))
        #expect(lifecycle.contains("struct ChatSessionPlanDriver:"))
        #expect(lifecycle.contains("struct ChatWorkflowFoldsDriver:"))
        #expect(lifecycle.contains("struct ChatCodexFollowDriver:"))

        let chrome = try Self.read("ChatChromeModifiers.swift")
        #expect(chrome.contains("final class ChatChrome"))
        #expect(chrome.contains("func applyChatSurface("))
        #expect(chrome.contains("func applyChatSurfaceHeader("))
    }

    @Test func splitChatFilesKeepNoDeadFoldsAppStyleReadsOrDoubleAnyView() throws {
        for file in Self.splitFiles {
            let src = try Self.read(file)
            #expect(!src.contains("ChatChrome.folds"), "\(file) must not reference retired ChatChrome.folds")
            #expect(!src.contains("AppStyle.current"), "\(file) must read StyleSpec.current instead of AppStyle.current")
            #expect(!src.contains("return AnyView(top)"), "\(file) must not double-wrap AnyView(top)")
            #expect(!src.contains("AnyView(AgentActionMenuReader("), "\(file) must not double-wrap AgentActionMenuReader")
            #expect(!src.contains("AnyView(SessionReviewMenu("), "\(file) must not double-wrap SessionReviewMenu")
            #expect(!src.contains("return AnyView(capsule)"), "\(file) must not double-wrap compact floating capsule")
        }
    }

    @Test func reviewSheetIsConsolidatedInChatModalPresenter() throws {
        let chat = try Self.read("ChatView.swift")
        let modals = try Self.read("ChatModalPresenter.swift")
        let sheetToken = ".sheet(item: $reviewRequest, onDismiss: handleReviewDismiss)"

        #expect(!chat.contains(".sheet(item: $reviewRequest"),
                "ChatView.swift header branches must not duplicate the reviewRequest sheet")
        let matches = modals.components(separatedBy: sheetToken).count - 1
        #expect(matches == 1, "ChatModalPresenter.swift must mount reviewRequest sheet exactly once (found \(matches))")
    }

    @Test func currentLinesPreChecksKeyBeforeExpensiveWorkAndErrorRowsReuseLastLineID() throws {
        let chat = try Self.read("ChatView.swift")
        let start = try #require(chat.range(of: "func currentLines() -> [ChatLine] {")?.lowerBound)
        let afterStart = chat[start...]
        let end = try #require(afterStart.range(of: "func shownModes(")?.lowerBound)
        let body = String(chat[start..<end])

        let cacheCheck = try #require(body.range(of: "if scratch.linesKey == key")?.lowerBound)
        let preCheckPrefix = String(body[..<cacheCheck])
        #expect(!preCheckPrefix.contains("Array(visibleItems)"),
                "currentLines() must not copy Array(visibleItems) before cache hit check")
        #expect(!preCheckPrefix.contains("TasksStore.shared.feed("),
                "currentLines() must not query TasksStore.shared.feed before cache hit check")
        #expect(!preCheckPrefix.contains("ChatLines.drawnFeed("),
                "currentLines() must not filter drawnFeed before cache hit check")
        #expect(!preCheckPrefix.contains("pendingBackgroundFold"),
                "currentLines() must not construct pendingBackgroundFold before cache hit check")
        #expect(!preCheckPrefix.contains("subagentsByCall"),
                "currentLines() must not build subagentsByCall before cache hit check")
        #expect(!chat.contains("TasksStore.shared.plans.values"),
                "ChatView.swift must use indexed TasksStore openPlanIDs/plansRevision instead of scanning plans.values")
        #expect(!chat.contains("ChatLines.lastOfChat(currentLines())"),
                "lineView/turnErrorCard must receive lastLineID from parent list instead of re-calling currentLines()")
    }

    @Test func chatViewDelegatesHeaderAndNavigationHelpers() throws {
        let header = try Self.read("ChatHeaderBar.swift")
        let navigation = try Self.read("ChatNavigationLinks.swift")
        #expect(!header.contains("AnyView(") && !header.contains("-> AnyView"))
        #expect(!navigation.contains("AnyView(") && !navigation.contains("-> AnyView"))
        #expect(header.contains("struct ChatDevCapsuleSubtitle: View"))
        #expect(header.contains("struct ChatAgentCapsuleTitleLabel"))
        #expect(header.contains("struct ChatTurnSourcesStrip: View"))
        #expect(header.contains("struct ChatSideSessionsHost"))
        #expect(navigation.contains("func openHubPage("))
        #expect(navigation.contains("func jumpToInput("))
        #expect(navigation.contains("func jumpToCall("))
        #expect(navigation.contains("var agentMenuHandlers:"))
    }

    @Test func chatComposerHostDelegatesToExtractedModulesWithoutAnyView() throws {
        let host = try Self.read("ChatComposerHost.swift")
        let menus = try Self.read("ComposerMenusAndPrompts.swift")
        let supporting = try Self.read("ComposerSupportingViews.swift")
        let modifiers = try Self.read("ComposerModifiersCoordinator.swift")

        #expect(!host.contains("AnyView(") && !host.contains("-> AnyView"),
                "ChatComposerHost.swift must eliminate remaining AnyView wrappers")
        #expect(!modifiers.contains("AnyView(") && !modifiers.contains("-> AnyView"),
                "ComposerModifiersCoordinator.swift must use concrete ViewModifiers instead of AnyView")
        #expect(host.contains("ComposerShellTasksModifier("))
        #expect(host.contains("ComposerStateObserversModifier("))
        #expect(host.contains("ComposerPickersModifier("))
        #expect(host.contains("ComposerSheetsAndSyncModifier("))
        #expect(menus.contains("var slashList: SlashList"))
        #expect(menus.contains("func sendText("))
        #expect(supporting.contains("struct ComposerShellHost"))
        #expect(supporting.contains("struct ComposerScenePhaseDriver"))
        #expect(supporting.contains("struct DraftReader"))
        #expect(modifiers.contains("struct ComposerShellTasksModifier: ViewModifier"))
        #expect(modifiers.contains("struct ComposerStateObserversModifier: ViewModifier"))
        #expect(modifiers.contains("struct ComposerPickersModifier: ViewModifier"))
        #expect(modifiers.contains("struct ComposerSheetsAndSyncModifier: ViewModifier"))
    }

    @Test func chatViewDelegatesFooterStackToFlatChildViewsWithoutAnyView() throws {
        let footer = try Self.read("ChatFooterStack.swift")
        #expect(!footer.contains("AnyView(") && !footer.contains("-> AnyView"))
        #expect(footer.contains("struct ChatFooterStack"))
        #expect(footer.contains("private struct ChatMainFooterView"))
        #expect(footer.contains("private struct ChatAssistantTaskFooterView: View"))
        #expect(footer.contains("private struct ChatFooterPendingCardsView: View"))
        #expect(footer.contains("private struct ChatCardSourcesTaskView: View"))
        #expect(footer.contains("private struct ChatFooterComposerView: View"))

        let footerStackStart = try #require(footer.range(of: "struct ChatFooterStack<ActiveFooter: View>: View {")?.lowerBound)
        let activeStackStart = try #require(footer.range(of: "struct ChatActiveFooterStack<SourceReason: View>: View {")?.lowerBound)
        let routerBody = String(footer[footerStackStart..<activeStackStart])
        let activeFooterCall = try #require(routerBody.range(of: "activeFooter(")?.lowerBound)
        let earlyReturnPrefix = String(routerBody[..<activeFooterCall])
        #expect(earlyReturnPrefix.contains("if backgroundActivity"),
                "ChatFooterStack must short-circuit backgroundActivity before evaluating activeFooter")
        #expect(earlyReturnPrefix.contains("viewingHistory()"),
                "ChatFooterStack must short-circuit viewingHistory before evaluating activeFooter")

        let buildFooterStart = try #require(footer.range(of: "func buildFooter() -> some View {")?.lowerBound)
        let buildFooterBody = String(footer[buildFooterStart...])
        #expect(!buildFooterBody.contains("store.items.count") && !buildFooterBody.contains("store.items.last"),
                "buildFooter() must not read store.items directly; isolate card-source reads in ChatCardSourcesTaskView")
    }

    @Test func chatViewDelegatesTranscriptScrollAndWorkspacePanes() throws {
        let scroll = try Self.read("ChatTranscriptScroll.swift")
        let workspace = try Self.read("ChatWorkspacePanes.swift")
        #expect(!workspace.contains("AnyView(") && !workspace.contains("-> AnyView"))
        #expect(workspace.contains("func workspaceSplitPane() -> some View"))
        #expect(workspace.contains("func gitWorkspacePane(inSplit: Bool = false) -> some View"))
        #expect(workspace.contains("func fileWorkspacePane(inSplit: Bool = false) -> some View"))
        #expect(workspace.contains("struct TerminalCover: View"))
        #expect(scroll.contains("func chatRows("))
        #expect(scroll.contains("func landEntry("))
        #expect(scroll.contains("func handleScrollPhaseChange("))
        #expect(scroll.contains("struct ChatSkeleton: View"))
    }
}
