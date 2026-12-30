import Foundation
import Testing
@testable import Persona

struct CompactFloatingChromeTests {
    private func baseInputs(
        preferenceEnabled: Bool = true,
        isCompactWidth: Bool = true
    ) -> CompactFloatingChromeInputs {
        CompactFloatingChromeInputs(
            preferenceEnabled: preferenceEnabled,
            isCompactWidth: isCompactWidth
        )
    }

    @Test func preferenceDefaultsDisabledAndIsOptIn() {
        #expect(CompactFloatingChromePrefs.enabledKey == "chat.compactFloatingChrome")
        #expect(CompactFloatingChromePrefs.enabledByDefault == false)
        var state = CompactFloatingChromeState()
        let disabled = baseInputs(preferenceEnabled: CompactFloatingChromePrefs.enabledByDefault, isCompactWidth: true)
        #expect(!disabled.isEligible)
        #expect(state.mode(for: disabled) == .expanded)
        #expect(!state.isCollapsed(for: disabled))
        let disabledDrag = state.recordDrag(delta: 80, userDragging: true, inputs: disabled)
        #expect(!disabledDrag)

        let enabled = baseInputs(preferenceEnabled: true, isCompactWidth: true)
        #expect(enabled.isEligible)
        #expect(state.mode(for: enabled) == .floatingPill)
        #expect(state.isCollapsed(for: enabled))
    }

    @Test func regularWidthAndNonStandardChatPosturesNeverEnableFloatingChrome() {
        let regular = baseInputs(preferenceEnabled: true, isCompactWidth: false)
        #expect(!regular.isEligible)
        #expect(CompactFloatingChromeState().mode(for: regular) == .expanded)

        var background = baseInputs(); background.isBackgroundActivity = true
        #expect(!background.isEligible)

        var subagent = baseInputs(); subagent.isViewingSubagent = true
        #expect(!subagent.isEligible)

        var call = baseInputs(); call.isInVoiceCall = true
        #expect(!call.isEligible)

        var hosted = baseInputs(); hosted.isHostedSheet = true
        #expect(!hosted.isEligible)

        var filesPane = baseInputs(); filesPane.isChatPane = false
        #expect(!filesPane.isEligible)

        var picking = baseInputs(); picking.isPickMode = true
        #expect(!picking.isEligible)

        var sideBars = baseInputs(); sideBars.isSideBars = true
        #expect(!sideBars.isEligible)
    }

    @Test func assistantTopBarFloatingGateRequiresCompactActiveConversation() {
        #expect(CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: true, isCompactWidth: true, sidebarIsColumn: false, hasConversationKey: true
        ))
        #expect(!CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: false, isCompactWidth: true, sidebarIsColumn: false, hasConversationKey: true
        ))
        #expect(!CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: true, isCompactWidth: false, sidebarIsColumn: false, hasConversationKey: true
        ))
        #expect(!CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: true, isCompactWidth: true, sidebarIsColumn: true, hasConversationKey: true
        ))
        #expect(!CompactFloatingChromeState.showsAssistantCompactFloatingTopBar(
            preferenceEnabled: true, isCompactWidth: true, sidebarIsColumn: false, hasConversationKey: false
        ))
    }

    @Test func entersCollapsedAndStaysExpandedForDraftFocusAttachmentsOrBlockingCards() {
        let state = CompactFloatingChromeState()
        let idle = baseInputs()
        #expect(state.mode(for: idle) == .floatingPill)
        #expect(state.isCollapsed(for: idle))

        var focused = idle; focused.isFocused = true
        #expect(state.mode(for: focused) == .expanded)

        var draft = idle; draft.hasDraft = true
        #expect(state.mode(for: draft) == .expanded)

        var attachments = idle; attachments.hasAttachments = true
        #expect(state.mode(for: attachments) == .expanded)

        var dictating = idle; dictating.isDictating = true
        #expect(state.mode(for: dictating) == .expanded)

        var mention = idle; mention.hasMentionMenu = true
        #expect(state.mode(for: mention) == .expanded)

        var blocking = idle; blocking.hasBlockingFooterContent = true
        #expect(state.mode(for: blocking) == .expanded)

        var attach = idle; attach.attachPresented = true
        #expect(state.mode(for: attach) == .expanded)
    }

    @Test func dragAutoCollapseRespectsThresholdGracePeriodAndDraftProtection() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        var state = CompactFloatingChromeState()
        let idle = baseInputs()

        // Tap 💬 to expand manually.
        state.expandManually(now: t0)
        #expect(state.mode(for: idle) == .expanded)

        // During grace interval (keyboard rising), even large scroll deltas do not collapse.
        let duringGrace = state.recordDrag(delta: 40, userDragging: true, inputs: idle, now: t0.addingTimeInterval(0.1))
        #expect(!duringGrace)
        #expect(state.manuallyExpanded)

        // Programmatic / non-user scroll (bounce settle) never collapses.
        let afterGrace = t0.addingTimeInterval(CompactFloatingChromeState.expandGraceInterval + 0.05)
        let programmatic = state.recordDrag(delta: 60, userDragging: false, inputs: idle, now: afterGrace)
        #expect(!programmatic)
        #expect(state.manuallyExpanded)

        // Small jitter drags below 24pt threshold do not collapse.
        state.beginDrag()
        let small1 = state.recordDrag(delta: 10, userDragging: true, inputs: idle, now: afterGrace)
        let small2 = state.recordDrag(delta: -10, userDragging: true, inputs: idle, now: afterGrace)
        #expect(!small1)
        #expect(!small2)
        #expect(state.manuallyExpanded)

        // With an unsent draft, dragging past threshold never collapses.
        var withDraft = idle; withDraft.hasDraft = true
        let draftDrag = state.recordDrag(delta: 30, userDragging: true, inputs: withDraft, now: afterGrace)
        #expect(!draftDrag)
        #expect(state.manuallyExpanded)

        // Crossing 24pt cumulative drag with empty draft collapses smoothly.
        let crossed = state.recordDrag(delta: 6, userDragging: true, inputs: idle, now: afterGrace)
        #expect(crossed)
        #expect(!state.manuallyExpanded)
        #expect(state.isCollapsed(for: idle))

        // Further dragging while already collapsed stays collapsed without flickering.
        let alreadyCollapsed = state.recordDrag(delta: 50, userDragging: true, inputs: idle, now: afterGrace.addingTimeInterval(1))
        #expect(!alreadyCollapsed)
        #expect(state.isCollapsed(for: idle))
    }

    @MainActor @Test func onlyTheLatestVisibleExpansionCanTakeFocus() async throws {
        let controller = CompactFloatingController()
        controller.expandAndFocus()
        let first = try #require(controller.pendingFocusRequest)
        #expect(controller.manuallyExpanded && !controller.reservesFooterSpace)
        controller.expandAndFocus()
        let second = try #require(controller.pendingFocusRequest)
        #expect(await !controller.focusAfterExpansion(first))
        #expect(await controller.focusAfterExpansion(second))
        #expect(controller.reservesFooterSpace)
        #expect(await !controller.focusAfterExpansion(second))

        controller.expandAndFocus()
        let interrupted = try #require(controller.pendingFocusRequest)
        controller.expandAndAttach()
        #expect(await !controller.focusAfterExpansion(interrupted))
        #expect(controller.pendingAttachRequest != nil)
        #expect(controller.reservesFooterSpace)
        controller.resetForConversationSwitch()
        controller.expandAndFocus()
        let stale = try #require(controller.pendingFocusRequest)
        controller.resetForConversationSwitch()
        #expect(await !controller.focusAfterExpansion(stale))
        #expect(!controller.manuallyExpanded)
    }

    @MainActor @Test func dragRequiresTwentyFourPointsAndAnIdleComposer() throws {
        let now = Date.now
        let afterGrace = now.addingTimeInterval(0.36)
        let controller = CompactFloatingController()
        controller.expandAndFocus(now: now)
        let request = try #require(controller.pendingFocusRequest)
        for field in [\CompactFloatingChromeInputs.isFocused, \.hasDraft, \.hasAttachments,
                      \.isDictating, \.hasMentionMenu, \.attachPresented, \.hasBlockingFooterContent] {
            var inputs = baseInputs()
            inputs[keyPath: field] = true
            let crossed = controller.state.recordDrag(delta: 24, userDragging: true, inputs: inputs, now: afterGrace)
            #expect(!crossed)
            #expect(controller.state.dragAccumulated == 0)
        }
        let idle = baseInputs()
        controller.state.recordDrag(delta: 23, userDragging: true, inputs: idle, now: afterGrace)
        #expect(controller.manuallyExpanded)
        controller.state.recordDrag(delta: 1, userDragging: true, inputs: idle, now: afterGrace)
        #expect(!controller.manuallyExpanded)
        #expect(!controller.takeFocus(request))
    }

    @Test func focusEndedCollapsesEmptyComposerAfterGraceWindow() {
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        var state = CompactFloatingChromeState()
        let idle = baseInputs()

        state.expandManually(now: t0)
        // Before grace window expires: does not snap shut while UIKit focus is still activating.
        let beforeGrace = state.handleFocusOrDraftSettled(inputs: idle, now: t0.addingTimeInterval(0.1))
        #expect(!beforeGrace)
        #expect(state.manuallyExpanded)

        let afterGrace = t0.addingTimeInterval(CompactFloatingChromeState.expandGraceInterval + 0.1)
        // Still focused or with draft: stays expanded.
        var focused = idle; focused.isFocused = true
        let whileFocused = state.handleFocusOrDraftSettled(inputs: focused, now: afterGrace)
        #expect(!whileFocused)
        var attachOpen = idle; attachOpen.attachPresented = true
        let whileAttach = state.handleFocusOrDraftSettled(inputs: attachOpen, now: afterGrace)
        #expect(!whileAttach)

        // Once unfocused, empty draft, and attach/dictation closed: collapses cleanly.
        let settled = state.handleFocusOrDraftSettled(inputs: idle, now: afterGrace)
        #expect(settled)
        #expect(state.isCollapsed(for: idle))
    }

    @MainActor @Test func offlineConnectionButtonOnlyAppearsWhenNotOnline() {
        #expect(!CompactFloatingChromeState.showsOfflineConnectionButton(connection: .online))
        for phase in [
            ConnectionStatus.Phase.waitingForNetwork,
            .connecting,
            .updating,
            .rejected,
            .appTooOld,
            .hubTooOld,
        ] {
            #expect(CompactFloatingChromeState.showsOfflineConnectionButton(connection: phase))
        }
    }

    @Test func compactFloatingTopBarsUseHistoryMarkOnPhoneHeaderAndOmitContextRing() throws {
        let appleRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let topBarSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Assistant/AssistantTopBar.swift"),
            encoding: .utf8
        )
        let compactStart = try #require(topBarSource.range(of: "private func compactFloatingTopBar()"))
        let subtitleStart = try #require(topBarSource.range(of: "static func showsWorkingSubtitle("))
        let compactBody = String(topBarSource[compactStart.lowerBound..<subtitleStart.lowerBound])
        #expect(compactBody.contains("usesPhoneChatHeader"))
        #expect(compactBody.contains("CompactFloatingHistoryMarkLabel()"))
        #expect(compactBody.contains("Theme.Icon.sidebarMenu"))
        #expect(compactBody.contains("CompactFloatingOfflineStatus("))
        #expect(!compactBody.contains("CompactFloatingSessionContextRing"))
        #expect(!compactBody.contains("assistant-top-context"))

        let chatSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Chat/ChatView.swift"),
            encoding: .utf8
        )
        let agentStart = try #require(chatSource.range(of: "func agentCompactFloatingTopBar()"))
        let titleStart = try #require(chatSource.range(of: "var compactTitleControl:"))
        let agentBody = String(chatSource[agentStart.lowerBound..<titleStart.lowerBound])
        #expect(agentBody.contains("CompactFloatingOfflineStatus("))
        #expect(agentBody.contains(".connectionDetails($showLink)"))
        #expect(!agentBody.contains("CompactFloatingSessionContextRing"))
        #expect(!agentBody.contains("chat-top-context"))

        let compactChromeSource = try String(
            contentsOf: appleRoot.appending(path: "Persona/Views/Chat/CompactFloatingChrome.swift"),
            encoding: .utf8
        )
        #expect(compactChromeSource.contains("HistoryMark()"))
        #expect(!compactChromeSource.contains("CompactContextRingButton"))
        #expect(!compactChromeSource.contains("CompactFloatingSessionContextRing"))
        #expect(!compactChromeSource.contains("CompactContextRingTone"))
    }

    @Test func scrollMetricsAccountForSafeBottomAndClampNegativeInsets() {
        #expect(CompactFloatingChromeMetrics.topScrollRoom == Theme.Size.avatarXL)
        #expect(CompactFloatingChromeMetrics.bottomScrollClearance(safeBottom: 34) == 34 + Theme.Size.tapTarget + Theme.Space.m)
        #expect(CompactFloatingChromeMetrics.bottomScrollClearance(safeBottom: -10) == Theme.Size.tapTarget + Theme.Space.m)
    }

    @MainActor @Test func controllerConsumesExpandTriggersOnceAndResetsOnSwitch() {
        let controller = CompactFloatingController()
        controller.expandAndFocus()
        let focusID = controller.pendingFocusRequest
        #expect(focusID != nil)
        #expect(controller.state.manuallyExpanded)
        #expect(controller.takeFocus(focusID!))
        #expect(!controller.takeFocus(focusID!))

        controller.expandAndAttach()
        let attachID = controller.pendingAttachRequest
        #expect(attachID != nil)
        #expect(controller.takeAttach(attachID!))
        #expect(!controller.takeAttach(attachID!))

        controller.expandAndDictate()
        let dictReq = controller.pendingDictationRequest
        #expect(dictReq != nil)
        #expect(controller.takeDictation(dictReq!))
        #expect(!controller.takeDictation(dictReq!))

        controller.hasDraft = true
        controller.hasAttachments = true
        controller.isDictating = true
        controller.isAttachPresented = true
        controller.resetForConversationSwitch()
        #expect(!controller.state.manuallyExpanded)
        #expect(!controller.hasDraft)
        #expect(!controller.hasAttachments)
        #expect(!controller.isDictating)
        #expect(!controller.isAttachPresented)
        #expect(controller.pendingFocusRequest == nil)
        #expect(controller.pendingAttachRequest == nil)
        #expect(controller.pendingDictationRequest == nil)
    }
}
