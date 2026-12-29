package persona.spacepro

import java.time.Instant
import java.time.ZoneId
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.InteractionField
import persona.core.contracts.InteractionResolvedEvent
import persona.core.contracts.NotifyEvent
import persona.core.contracts.Session
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.DeviceNotificationPreferences
import persona.core.contracts.api.QuietHours
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.state.MicroAnchorAgentState
import persona.spacepro.state.MicroAnchorMicState
import persona.spacepro.state.MicroAnchorProjection
import persona.spacepro.state.PopupSuppression
import persona.spacepro.state.SpatialHubRuntime
import persona.spacepro.state.SpatialNotificationsCoordinator
import persona.spacepro.state.SpatialServerEventDispatcher
import persona.spacepro.state.SpatialServerSettingsState
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.ui.ConfirmationMethod
import persona.spacepro.ui.MICRO_ANCHOR_HEIGHT_DP
import persona.spacepro.ui.MICRO_ANCHOR_MIN_TOUCH_TARGET_DP
import persona.spacepro.ui.MICRO_ANCHOR_UNDO_WINDOW_MS
import persona.spacepro.ui.MICRO_ANCHOR_WIDTH_DP
import persona.spacepro.ui.PopupCommandResult
import persona.spacepro.ui.PopupDecision
import persona.spacepro.ui.PopupDegradeReason
import persona.spacepro.ui.PopupHideReason
import persona.spacepro.ui.PopupPlacement
import persona.spacepro.ui.PopupPriority
import persona.spacepro.ui.PopupRejectionReason
import persona.spacepro.ui.PopupResponse
import persona.spacepro.ui.PopupSource
import persona.spacepro.ui.PopupSuppressReason
import persona.spacepro.ui.PopupVoiceCommand
import persona.spacepro.ui.SPATIAL_COMMAND_BAR_AUTO_COLLAPSE_MS
import persona.spacepro.ui.SPATIAL_COMMAND_BAR_HEIGHT_DP
import persona.spacepro.ui.SPATIAL_COMMAND_BAR_WIDTH_DP
import persona.spacepro.ui.SPATIAL_UNDO_WINDOW_MS
import persona.spacepro.ui.SpatialCommandBarController
import persona.spacepro.ui.SpatialCommandBarPhase
import persona.spacepro.ui.SpatialPopupCardRouter
import persona.spacepro.ui.SpatialPopupConfirmationPolicy
import persona.spacepro.ui.isL2Interaction
import persona.spacepro.ui.popupItemFromInteraction

/**
 * Resident spatial attention layer (E-track):
 * - micro anchor projection (pending / agent / real audio);
 * - graded popup routing (normal 12 s beside anchor, urgent below gaze, single card, first-frame receipt);
 * - task-done silent updates, duplicate/resolved/expired filtering, immersive degrade and one-card catch-up;
 * - L2 approvals require pinch (voice approval is rejected), command bar send/undo/collapse timings;
 * - NotifyEvent reaches the router through [SpatialServerEventDispatcher] and hook failures propagate with logs.
 */
@OptIn(ExperimentalCoroutinesApi::class)
class SpatialResidentPopupTest {

    private fun liveState(
        sessions: List<Session> = emptyList(),
        pending: List<Interaction> = emptyList(),
    ) = SpatialUiState(
        workspaceMode = WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
        sessions = sessions,
        pendingInteractions = pending,
    )

    private fun question(id: String, summary: String = "Proceed?", expiresAt: String? = null, createdAt: String? = "2026-12-29T00:00:00Z") =
        Interaction(id = id, machineId = "m1", sessionId = "s1", kind = "question", summary = summary, expiresAt = expiresAt, createdAt = createdAt)

    private fun l2Permission(id: String, summary: String = "Send email") =
        Interaction(id = id, machineId = "m1", sessionId = "s1", kind = "permission", summary = summary, outwardWrite = true, createdAt = "2026-12-29T00:00:00Z")

    // -------------------------------------------------------------------------
    // 1. Micro anchor projection (three states + real audio only)
    // -------------------------------------------------------------------------

    @Test
    fun microAnchorShowsPendingCountAgentStateAndOnlyRealAudioAsLive() {
        assertEquals(MICRO_ANCHOR_WIDTH_DP, 160)
        assertEquals(MICRO_ANCHOR_HEIGHT_DP, 48)
        assertTrue("touch target must be >= 60 dp", MICRO_ANCHOR_MIN_TOUCH_TARGET_DP >= 60)
        assertEquals(3_000L, MICRO_ANCHOR_UNDO_WINDOW_MS)

        val disconnected = MicroAnchorProjection.from(SpatialUiState())
        assertFalse(disconnected.connected)
        assertEquals(MicroAnchorAgentState.Disconnected, disconnected.agentState)
        assertEquals(0, disconnected.pendingCount)
        assertEquals(MicroAnchorMicState.Off, disconnected.micState)

        val working = MicroAnchorProjection.from(
            liveState(sessions = listOf(Session(machineId = "m1", sessionId = "s1", status = "working"))),
        )
        assertEquals(MicroAnchorAgentState.Working, working.agentState)
        assertEquals(0, working.pendingCount)

        val pending = MicroAnchorProjection.from(
            liveState(
                sessions = listOf(Session(machineId = "m1", sessionId = "s1", status = "working")),
                pending = listOf(question("q1")),
            ),
        )
        assertEquals(MicroAnchorAgentState.Pending, pending.agentState)
        assertEquals(1, pending.pendingCount)

        val idle = MicroAnchorProjection.from(
            liveState(sessions = listOf(Session(machineId = "m1", sessionId = "s1", status = "idle"))),
        )
        assertEquals(MicroAnchorAgentState.Idle, idle.agentState)

        // Requesting the microphone without an audible frame is "silenced", never "live".
        val requesting = MicroAnchorProjection.from(liveState(), listening = true, receivedAudibleFrame = false)
        assertEquals(MicroAnchorMicState.Silenced, requesting.micState)
        val audible = MicroAnchorProjection.from(liveState(), listening = true, receivedAudibleFrame = true)
        assertEquals(MicroAnchorMicState.Live, audible.micState)
        val idleMic = MicroAnchorProjection.from(liveState(), listening = false, receivedAudibleFrame = true)
        assertEquals(MicroAnchorMicState.Off, idleMic.micState)
    }

    // -------------------------------------------------------------------------
    // 2. Graded popup routing state machine
    // -------------------------------------------------------------------------

    @Test
    fun normalCardExpandsBesideAnchorForTwelveSecondsThenRetractsWhileStayingPending() {
        val shown = mutableListOf<String>()
        val hidden = mutableListOf<Pair<String, PopupHideReason>>()
        val receipts = mutableListOf<String>()
        val router = SpatialPopupCardRouter(
            onCardShown = { shown.add(it.item.id) },
            onCardHidden = { item, reason -> hidden.add(item.id to reason) },
            onFirstFrameShownReceipt = { receipts.add(it.id) },
        )

        val first = router.onInteractionEvent(question("q1"), nowMs = 1_000L)
        assertTrue(first is PopupDecision.Shown)
        val card = (first as PopupDecision.Shown).card
        assertEquals(PopupPlacement.AnchorSide, card.item.placement)
        assertEquals(SpatialPopupCardRouter.NORMAL_CARD_TIMEOUT_MS, card.item.timeoutMs)
        assertEquals(12_000L, card.item.timeoutMs)
        assertEquals(listOf("q1"), shown)

        // A second ordinary card queues behind the single slot instead of opening a second window.
        val second = router.onInteractionEvent(question("q2"), nowMs = 1_500L)
        assertEquals(PopupDecision.Queued(router.state.queue.single()), second)
        assertTrue(router.state.queue.any { it.id == "q2" })

        // Without a first-frame receipt the card cannot start its 12 s timer.
        assertTrue(router.reportFirstFrameShown("q1", 1_100L))
        assertFalse("second receipt for the same card is ignored", router.reportFirstFrameShown("q1", 1_200L))
        assertEquals(listOf("q1"), receipts)

        router.tick(1_100L + 11_999L)
        assertEquals("q1", router.state.activeCard?.item?.id)

        router.tick(1_100L + 12_000L)
        assertEquals(listOf("q1" to PopupHideReason.Timeout), hidden)
        // Retracted, still pending: the anchor count keeps both items, and the queued card now gets the slot.
        assertEquals(listOf("q1"), router.state.hiddenPending.map { it.id })
        assertEquals("q2", router.state.activeCard?.item?.id)
        assertEquals(2, router.state.pendingCount)
    }

    @Test
    fun urgentApprovalOpensAloneBelowGazeAndAutoReopensOnceAfterTwentySeconds() {
        val openCalls = mutableListOf<String>()
        val shownCards = mutableListOf<Int>()
        val router = SpatialPopupCardRouter(
            openWindow = { item ->
                openCalls.add(item.id)
                true
            },
            onCardShown = { shownCards.add(it.autoReopenCount) },
        )

        val decision = router.onInteractionEvent(l2Permission("p1"), nowMs = 0L)
        assertTrue(decision is PopupDecision.Shown)
        val card = (decision as PopupDecision.Shown).card
        assertEquals(PopupPlacement.BelowGaze, card.item.placement)
        assertEquals(PopupPriority.Urgent, card.item.priority)
        assertNull("blocking approval stays until handled or expired", card.item.timeoutMs)
        assertTrue(card.item.blocking)
        assertTrue(card.item.l2)

        // Another urgent item still waits: only one urgent card window is ever open.
        val queued = router.onInteractionEvent(l2Permission("p2"), nowMs = 100L)
        assertEquals(PopupDecision.Queued(router.state.queue.single()), queued)
        assertEquals(1, openCalls.size)

        assertTrue(router.reportFirstFrameShown("p1", 200L))
        router.tick(200L + 12_000L)
        assertEquals("12 s is the normal-card timeout, not the urgent one", "p1", router.state.activeCard?.item?.id)
        router.tick(200L + 19_999L)
        assertEquals("p1", router.state.activeCard?.item?.id)

        // 20 s without handling: close and reopen once (head-locked follow is approximated by close + reopen).
        router.tick(200L + 20_000L)
        val reopened = router.state.activeCard
        assertNotNull(reopened)
        assertEquals("p1", reopened?.item?.id)
        assertEquals(1, reopened?.autoReopenCount)
        assertNull("reopened card awaits a fresh first-frame receipt", reopened?.firstFrameShownAtMs)
        assertEquals(listOf("p1", "p1"), openCalls)
        assertEquals(listOf(0, 1), shownCards)

        assertTrue(router.reportFirstFrameShown("p1", 20_300L))
        router.tick(20_300L + 20_000L)
        assertEquals("auto-reopen happens at most once", 1, router.state.activeCard?.autoReopenCount)
        assertEquals(2, openCalls.size)

        // User "bring it over" can still reopen manually without consuming a second automatic reopen.
        assertTrue(router.recallActiveCard(nowMs = 45_000L))
        assertEquals(3, openCalls.size)
        assertEquals(1, router.state.activeCard?.autoReopenCount)

        // Resolving the active card lets the queued urgent item take the single slot.
        assertTrue(router.onInteractionResolved("p1", nowMs = 46_000L))
        assertEquals("p2", router.state.activeCard?.item?.id)
        assertEquals(1, router.state.pendingCount)
    }

    @Test
    fun highPriorityAlertShowsForEightSecondsAndSameAlertIdReplacesIt() {
        val hidden = mutableListOf<Pair<String, PopupHideReason>>()
        val router = SpatialPopupCardRouter(onCardHidden = { item, reason -> hidden.add(item.id to reason) })
        val alert = NotifyEvent(
            kind = "alert",
            machineId = "m1",
            sessionId = "s1",
            title = "Urgent",
            body = "Act now",
            id = "a1",
            deliveryId = "d1",
        )
        val first = router.onNotifyEvent(alert, nowMs = 0L)
        assertTrue(first is PopupDecision.Shown)
        val card = (first as PopupDecision.Shown).card
        assertEquals(PopupPlacement.BelowGaze, card.item.placement)
        assertEquals(PopupPriority.Urgent, card.item.priority)
        assertEquals(SpatialPopupCardRouter.URGENT_ALERT_TIMEOUT_MS, card.item.timeoutMs)
        assertEquals(8_000L, card.item.timeoutMs)
        assertFalse("alerts are not approvals", card.item.l2)

        // Same delivery id twice: dropped as duplicate.
        val duplicate = router.onNotifyEvent(alert, nowMs = 100L)
        assertEquals(PopupDecision.Duplicate("d1"), duplicate)
        assertEquals(1, router.state.pendingCount)

        // Same alert id replaces the earlier alert (hub contract #5614).
        val replacement = alert.copy(title = "Updated", deliveryId = "d2")
        val replaced = router.onNotifyEvent(replacement, nowMs = 200L)
        assertTrue(replaced is PopupDecision.Replaced)
        assertEquals("Updated", router.state.activeCard?.item?.title)
        assertEquals(1, router.state.pendingCount)

        assertTrue(router.reportFirstFrameShown("a1", 300L))
        router.tick(300L + 7_999L)
        assertEquals("a1", router.state.activeCard?.item?.id)
        router.tick(300L + 8_000L)
        assertNull(router.state.activeCard)
        assertEquals(listOf("a1" to PopupHideReason.Timeout), hidden)
        assertEquals(1, router.state.pendingCount)
    }

    @Test
    fun taskCompletionOnlyUpdatesTheAnchorSilently() {
        var shown = 0
        val router = SpatialPopupCardRouter(onCardShown = { shown += 1 })
        val done = NotifyEvent(kind = "done", machineId = "m1", sessionId = "s1", title = "Task finished", body = "All green")
        val decision = router.onNotifyEvent(done, nowMs = 0L)
        assertEquals(PopupDecision.SilentUpdate(1), decision)
        assertEquals(1, router.state.silentCompletionCount)
        assertEquals(0, shown)
        assertNull(router.state.activeCard)
        assertEquals(0, router.state.pendingCount)
        assertEquals(2, (router.onNotifyEvent(done.copy(kind = "done"), nowMs = 1L) as PopupDecision.SilentUpdate).completionCount)
    }

    @Test
    fun duplicateResolvedExpiredMirrorAndSupervisorHeldItemsNeverPop() {
        val hidden = mutableListOf<Pair<String, PopupHideReason>>()
        val router = SpatialPopupCardRouter(onCardHidden = { item, reason -> hidden.add(item.id to reason) })

        val mirror = Interaction(id = "mirror", machineId = "m1", sessionId = "s1", kind = "permission", mirrorOf = "orig")
        assertTrue(router.onInteractionEvent(mirror, 0L) is PopupDecision.Ignored)
        val held = Interaction(id = "held", machineId = "m1", sessionId = "s1", kind = "permission", delegating = true)
        assertTrue(router.onInteractionEvent(held, 0L) is PopupDecision.Ignored)
        val expired = question("old", expiresAt = "2026-12-28T23:59:59Z", createdAt = "2026-12-28T00:00:00Z")
        assertTrue(router.onInteractionEvent(expired, nowMs = Instant.parse("2026-12-29T00:00:00Z").toEpochMilli()) is PopupDecision.Ignored)
        assertEquals(0, router.state.pendingCount)

        val q = question("q1")
        assertTrue(router.onInteractionEvent(q, 1_000L) is PopupDecision.Shown)
        assertEquals("q1", router.onInteractionEvent(q, 1_001L).let { (it as PopupDecision.Duplicate).id })
        assertEquals(1, router.state.pendingCount)

        assertTrue(router.onInteractionResolved("q1", 2_000L))
        assertNull(router.state.activeCard)
        assertEquals(listOf("q1" to PopupHideReason.Resolved), hidden)
        assertFalse("second resolve is a no-op", router.onInteractionResolved("q1", 2_001L))

        // Re-answered after resolution can pop again (the resolved id is not permanently blacklisted).
        assertTrue(router.onInteractionEvent(q, 3_000L) is PopupDecision.Shown)
        // Expiry while pending drops it without a popup.
        val expiring = question("late", expiresAt = "2026-12-29T00:00:10Z", createdAt = "2026-12-29T00:00:00Z")
        assertTrue(router.onInteractionEvent(expiring, 4_000L) is PopupDecision.Queued)
        router.tick(nowMs = Instant.parse("2026-12-29T00:00:10Z").toEpochMilli())
        assertTrue(router.state.pendingItems.none { it.id == "late" })
    }

    // -------------------------------------------------------------------------
    // 3. Immersive degrade / quiet suppression / first-frame & opener failures
    // -------------------------------------------------------------------------

    @Test
    fun immersiveInvisibleAnchorDegradesAndRePopsOnlyOneHighestPriorityCardOnExit() {
        val degraded = mutableListOf<Pair<String, PopupDegradeReason>>()
        val hidden = mutableListOf<Pair<String, PopupHideReason>>()
        val router = SpatialPopupCardRouter(
            onDegrade = { item, reason -> degraded.add(item.id to reason) },
            onCardHidden = { item, reason -> hidden.add(item.id to reason) },
        )
        assertNull(router.setAnchorVisible(false, nowMs = 0L))
        assertFalse(router.state.anchorVisible)
        assertTrue(router.state.immersive)

        val normal = router.onInteractionEvent(question("q1"), nowMs = 100L)
        assertTrue(normal is PopupDecision.Degraded)
        assertEquals(PopupDegradeReason.AnchorInvisible, (normal as PopupDecision.Degraded).reason)
        assertNull(router.state.activeCard)
        assertEquals(1, router.state.deferred.size)
        assertTrue(degraded.any { it.first == "q1" && it.second == PopupDegradeReason.AnchorInvisible })

        val urgent = router.onNotifyEvent(
            NotifyEvent(kind = "alert", machineId = "m1", sessionId = "s1", title = "Urgent", id = "a1", deliveryId = "d1"),
            nowMs = 200L,
        )
        assertTrue(urgent is PopupDecision.Degraded)
        assertEquals(2, router.state.pendingCount)

        // Exiting immersive re-pops exactly one unexpired highest-priority card; the rest stay on the anchor.
        val reopened = router.setAnchorVisible(true, nowMs = 300L)
        assertNotNull(reopened)
        assertEquals("a1", reopened?.item?.id)
        assertEquals(PopupPlacement.BelowGaze, reopened?.item?.placement)
        assertEquals(1, router.state.queue.size + router.state.hiddenPending.size)
        assertEquals("q1", router.state.hiddenPending.single().id)
        assertEquals(2, router.state.pendingCount)

        // Entering immersive while a card is open hides and degrades it, so a catch-up can restore it later.
        degraded.clear()
        router.setAnchorVisible(false, nowMs = 400L)
        assertTrue(hidden.any { it.first == "a1" && it.second == PopupHideReason.AnchorInvisible })
        assertTrue(degraded.any { it.first == "a1" && it.second == PopupDegradeReason.AnchorInvisible })
        assertEquals(1, router.state.deferred.size)
        assertEquals(1, router.state.hiddenPending.size)
    }

    @Test
    fun quietHoursLowDistractionAndRecentActionDeferCardsThenPopThemLater() {
        val router = SpatialPopupCardRouter()
        router.noteUserAction(nowMs = 1_000L)
        val recent = router.onInteractionEvent(question("q1"), nowMs = 2_000L, suppression = PopupSuppression.None)
        assertTrue(recent is PopupDecision.Suppressed)
        assertEquals(PopupSuppressReason.RecentUserAction, (recent as PopupDecision.Suppressed).reason)
        assertNull(router.state.activeCard)
        assertEquals(listOf("q1"), router.state.deferred.map { it.id })

        // Once the cooldown elapses, the deferred card pops without re-delivery.
        router.tick(nowMs = 1_000L + SpatialPopupCardRouter.RECENT_USER_ACTION_MS, suppression = PopupSuppression.None)
        assertEquals("q1", router.state.activeCard?.item?.id)
        assertTrue(router.state.deferred.isEmpty())

        // Quiet hours hold another card until the window ends; low-distraction mode behaves the same way.
        val quiet = router.onInteractionEvent(question("q2"), nowMs = 10_000L, suppression = PopupSuppression.QuietHours)
        assertTrue(quiet is PopupDecision.Suppressed)
        assertEquals(PopupSuppressReason.QuietHours, (quiet as PopupDecision.Suppressed).reason)
        val low = router.onInteractionEvent(question("q3"), nowMs = 10_100L, suppression = PopupSuppression.LowDistraction)
        assertTrue(low is PopupDecision.Suppressed)
        assertEquals(PopupSuppressReason.LowDistraction, (low as PopupDecision.Suppressed).reason)
        assertEquals(listOf("q2", "q3"), router.state.deferred.map { it.id })

        // Resolve the active card and clear suppression: the deferred items keep draining one at a time.
        router.resolveItem("q1", nowMs = 11_000L)
        assertNull(router.state.activeCard)
        router.updateSuppression(PopupSuppression.None, nowMs = 11_500L)
        assertNotNull(router.state.activeCard)
        assertEquals("q2", router.state.activeCard?.item?.id)
    }

    @Test
    fun firstFrameReceiptTimesOutAfterOneSecondAndOpenFailureDegrades() {
        val degraded = mutableListOf<Pair<String, PopupDegradeReason>>()
        val router = SpatialPopupCardRouter(onDegrade = { item, reason -> degraded.add(item.id to reason) })
        assertTrue(router.onInteractionEvent(question("q1"), nowMs = 0L) is PopupDecision.Shown)
        router.tick(nowMs = 999L)
        assertEquals("still waiting for the first frame inside 1 s", "q1", router.state.activeCard?.item?.id)
        router.tick(nowMs = 1_000L)
        assertNull(router.state.activeCard)
        assertEquals(listOf("q1" to PopupDegradeReason.FirstFrameTimeout), degraded)
        assertEquals(1, router.state.pendingCount)
        assertEquals("q1", router.state.hiddenPending.single().id)

        val failed = SpatialPopupCardRouter(
            openWindow = { false },
            onDegrade = { item, reason -> degraded.add(item.id to reason) },
        )
        val decision = failed.onInteractionEvent(question("q2"), nowMs = 0L)
        assertTrue(decision is PopupDecision.Degraded)
        assertEquals(PopupDegradeReason.OpenFailed, (decision as PopupDecision.Degraded).reason)
        assertNull(failed.state.activeCard)
        assertEquals("q2", failed.state.hiddenPending.single().id)
    }

    // -------------------------------------------------------------------------
    // 4. Gaze hover / pinch / L2 voice invariant / secret redaction
    // -------------------------------------------------------------------------

    @Test
    fun gazeHoverOnlyHighlightsAndL2ApprovalsRejectVoiceApprovalButAcceptPinch() {
        val responded = mutableListOf<Triple<String, PopupResponse, ConfirmationMethod>>()
        val router = SpatialPopupCardRouter(onResponded = { item, response, method -> responded.add(Triple(item.id, response, method)) })
        val l2 = l2Permission("l2-1")
        assertTrue(isL2Interaction(l2))
        val item = popupItemFromInteraction(l2, nowMs = 0L)!!
        assertTrue(item.l2)
        assertTrue(item.requiresPinch)
        assertFalse(SpatialPopupConfirmationPolicy.allowsVoiceAffirmative(item))
        assertTrue(router.onInteractionEvent(l2, nowMs = 0L) is PopupDecision.Shown)
        assertTrue(router.reportFirstFrameShown("l2-1", nowMs = 10L))

        // Gaze hover only highlights, never triggers any response or callback.
        router.onGazeHover("l2-1")
        assertEquals("l2-1", router.state.highlightedItemId)
        assertTrue(responded.isEmpty())
        assertEquals("l2-1", router.state.activeCard?.item?.id)
        router.onGazeLeave()
        assertNull(router.state.highlightedItemId)

        // Voice affirmative on L2 is rejected with no state change and no callback.
        val voiceApprove = router.handleVoiceCommand("同意", nowMs = 100L)
        assertEquals(PopupCommandResult.Rejected(PopupRejectionReason.L2RequiresPinch), voiceApprove)
        assertTrue(responded.isEmpty())
        assertEquals("l2-1", router.state.activeCard?.item?.id)
        assertEquals(PopupCommandResult.Rejected(PopupRejectionReason.L2RequiresPinch), router.respond(PopupResponse.Approve, ConfirmationMethod.Voice, nowMs = 101L))

        // Voice denial is allowed on L2; approving requires a pinch.
        val denied = router.handleVoiceCommand("不同意", nowMs = 200L)
        assertTrue(denied is PopupCommandResult.Executed)
        assertEquals(PopupResponse.Deny, (denied as PopupCommandResult.Executed).response)
        assertEquals(ConfirmationMethod.Voice, denied.method)
        assertNull(router.state.activeCard)

        assertTrue(router.onInteractionEvent(l2Permission("l2-2"), nowMs = 300L) is PopupDecision.Shown)
        val pinch = router.respond(PopupResponse.Approve, ConfirmationMethod.Pinch, nowMs = 400L, itemId = "l2-2")
        assertTrue(pinch is PopupCommandResult.Executed)
        assertEquals(ConfirmationMethod.Pinch, (pinch as PopupCommandResult.Executed).method)
        assertEquals(2, responded.size)
        assertTrue(isL2Interaction(Interaction(id = "opt", machineId = "m1", sessionId = "s1", kind = "permission", senderOptions = listOf(persona.core.contracts.SenderOption(key = "me", label = "Me")))))
        assertTrue(isL2Interaction(Interaction(id = "plan", machineId = "m1", sessionId = "s1", kind = "plan", plan = "do it")))
        assertFalse(isL2Interaction(question("q")))
        // The hub's `voiceInteractionIsL2` treats every permission and screen card as L2, whatever the tool.
        assertTrue(isL2Interaction(Interaction(id = "local", machineId = "m1", sessionId = "s1", kind = "permission", toolName = "Read", toolInput = null)))
        assertTrue(isL2Interaction(Interaction(id = "screen", machineId = "m1", sessionId = "s1", kind = "screen")))
        assertTrue(isL2Interaction(question("money").copy(decisionClass = "money")))
        assertTrue("an unknown class fails closed", isL2Interaction(question("future").copy(decisionClass = "class_from_a_newer_hub")))
        assertTrue(isL2Interaction(question("once").copy(reversible = false)))
        assertTrue(isL2Interaction(question("owner").copy(ownerProposal = true)))
        assertTrue(isL2Interaction(question("secret").copy(toolName = "Secret_Run")))
        assertFalse(isL2Interaction(question("direction").copy(decisionClass = "direction")))
    }

    @Test
    fun voiceCommandsAreExactWholeTokensNegationFirstAndRequireAnActiveCard() {
        assertEquals(PopupVoiceCommand.Deny, SpatialPopupCardRouter.parsePopupVoiceCommand("不同意"))
        assertEquals(PopupVoiceCommand.Deny, SpatialPopupCardRouter.parsePopupVoiceCommand("先别允许"))
        assertEquals(PopupVoiceCommand.Approve, SpatialPopupCardRouter.parsePopupVoiceCommand("同意"))
        assertEquals(PopupVoiceCommand.Approve, SpatialPopupCardRouter.parsePopupVoiceCommand(" OK "))
        assertEquals(PopupVoiceCommand.Unrecognized, SpatialPopupCardRouter.parsePopupVoiceCommand("我同意了"))
        assertEquals(PopupVoiceCommand.Unrecognized, SpatialPopupCardRouter.parsePopupVoiceCommand("同意一下"))
        assertEquals(PopupVoiceCommand.Unrecognized, SpatialPopupCardRouter.parsePopupVoiceCommand(""))

        val router = SpatialPopupCardRouter()
        assertEquals(PopupCommandResult.Rejected(PopupRejectionReason.NoActiveCard), router.handleVoiceCommand("拒绝", 0L))
        assertTrue(router.onInteractionEvent(question("q1"), 0L) is PopupDecision.Shown)
        assertEquals(PopupCommandResult.Unrecognized, router.handleVoiceCommand("我同意了", 100L))
        assertEquals("q1", router.state.activeCard?.item?.id)
        val denied = router.handleVoiceCommand("拒绝", 200L)
        assertTrue(denied is PopupCommandResult.Executed)
        assertEquals(PopupResponse.Deny, (denied as PopupCommandResult.Executed).response)
        assertEquals(PopupCommandResult.Rejected(PopupRejectionReason.NoActiveCard), router.respond(PopupResponse.Approve, ConfirmationMethod.Pinch, 300L))
    }

    @Test
    fun secretCardsNeverCarryContentAndStayBesideTheAnchorUntilHandled() {
        val secret = Interaction(
            id = "secret-1",
            machineId = "m1",
            sessionId = "s1",
            kind = "permission",
            toolName = "secret_run",
            summary = "SECRET password prompt body",
            secret = true,
            fields = listOf(InteractionField(key = "password", label = "Password", secret = true)),
            createdAt = "2026-12-29T00:00:00Z",
        )
        val item = popupItemFromInteraction(secret, nowMs = 0L)!!
        assertTrue(item.secret)
        assertEquals(PopupPlacement.AnchorSide, item.placement)
        assertNull(item.timeoutMs)
        assertFalse(item.body.contains("SECRET"))
        assertFalse(item.title.contains("SECRET"))
        assertEquals("Action on computer", item.title)
        assertEquals("", item.body)
    }

    // -------------------------------------------------------------------------
    // 5. Minimal command bar
    // -------------------------------------------------------------------------

    @Test
    fun commandBarSendsOnSpeechEndUndoesForThreeSecondsAndCollapsesAfterFour() {
        assertEquals(SPATIAL_COMMAND_BAR_WIDTH_DP, 480)
        assertEquals(SPATIAL_COMMAND_BAR_HEIGHT_DP, 120)
        assertEquals(4_000L, SPATIAL_COMMAND_BAR_AUTO_COLLAPSE_MS)
        assertEquals(3_000L, SPATIAL_UNDO_WINDOW_MS)

        val sent = mutableListOf<String>()
        val undone = mutableListOf<String>()
        var expanded = 0
        val controller = SpatialCommandBarController(
            onSend = { sent.add(it) },
            onUndo = { undone.add(it) },
            onExpand = { expanded += 1 },
        )
        controller.begin(nowMs = 0L)
        assertTrue(controller.state.visible)
        assertEquals(SpatialCommandBarPhase.Listening, controller.state.phase)
        controller.updateTranscript("  turn volume up  ")
        assertTrue("speech end sends immediately", controller.finishSpeech(nowMs = 500L))
        assertEquals(listOf("turn volume up"), sent)
        assertEquals(SpatialCommandBarPhase.Sending, controller.state.phase)

        controller.showResult(reply = "Volume 40%", nowMs = 1_000L, undoable = true, undoText = "turn volume up")
        assertEquals(SpatialCommandBarPhase.Result, controller.state.phase)
        assertEquals(1_000L + 4_000L, controller.state.collapseDeadlineMs)
        assertEquals(1_000L + 3_000L, controller.state.undoDeadlineMs)
        assertEquals("Volume 40%", controller.state.reply)

        // At 3 s the undo strip expires; at 4 s the bar collapses.
        controller.tick(nowMs = 3_999L)
        assertTrue(controller.state.visible)
        assertNotNull(controller.state.undoText)
        controller.tick(nowMs = 4_000L)
        assertNull(controller.state.undoText)
        assertFalse(controller.undo(4_001L))
        assertTrue(controller.state.visible)
        controller.tick(nowMs = 4_999L)
        assertTrue(controller.state.visible)
        controller.tick(nowMs = 5_000L)
        assertFalse(controller.state.visible)
        assertEquals(SpatialCommandBarPhase.Hidden, controller.state.phase)

        // Undo within the 3 s window fires once and clears the pending undo.
        controller.begin(nowMs = 6_000L)
        controller.updateTranscript("mute")
        assertTrue(controller.finishSpeech(nowMs = 6_100L))
        controller.showResult(reply = "Muted", nowMs = 6_200L, undoable = true, undoText = "mute")
        assertTrue(controller.undo(nowMs = 6_200L + 3_000L))
        assertEquals(listOf("turn volume up", "mute"), sent)
        assertEquals(listOf("mute"), undone)
        assertFalse(controller.undo(nowMs = 6_300L))
        controller.expand()
        assertEquals(1, expanded)

        // Blank speech closes without sending.
        controller.dismiss()
        controller.begin(nowMs = 10_000L)
        controller.updateTranscript("   ")
        assertFalse(controller.finishSpeech(nowMs = 10_100L))
        assertFalse(controller.state.visible)
    }

    // -------------------------------------------------------------------------
    // 6. Quiet hours / low-distraction suppression source
    // -------------------------------------------------------------------------

    @Test
    fun notificationsCoordinatorComputesQuietHoursAndLowDistractionSuppression() {
        val utc = ZoneId.of("UTC")
        val crossingMidnight = QuietHours(enabled = true, start = "23:00", end = "07:00")
        assertTrue(SpatialNotificationsCoordinator.isQuietHoursActive(crossingMidnight, Instant.parse("2026-12-29T23:30:00Z"), utc))
        assertTrue(SpatialNotificationsCoordinator.isQuietHoursActive(crossingMidnight, Instant.parse("2026-12-30T06:59:00Z"), utc))
        assertFalse(SpatialNotificationsCoordinator.isQuietHoursActive(crossingMidnight, Instant.parse("2026-12-30T07:00:00Z"), utc))
        assertFalse(SpatialNotificationsCoordinator.isQuietHoursActive(crossingMidnight, Instant.parse("2026-12-29T22:59:00Z"), utc))
        assertFalse(SpatialNotificationsCoordinator.isQuietHoursActive(crossingMidnight.copy(enabled = false), Instant.parse("2026-12-29T23:30:00Z"), utc))
        assertFalse(SpatialNotificationsCoordinator.isQuietHoursActive(QuietHours(enabled = true, start = "09:00", end = "09:00"), Instant.parse("2026-12-29T09:00:00Z"), utc))

        val shanghai = QuietHours(enabled = true, start = "23:00", end = "07:00", tz = "Asia/Shanghai")
        assertTrue(SpatialNotificationsCoordinator.isQuietHoursActive(shanghai, Instant.parse("2026-12-29T15:30:00Z"), utc))
        assertTrue(SpatialNotificationsCoordinator.isQuietHoursActive(shanghai, Instant.parse("2026-12-29T16:30:00Z"), utc))
        assertFalse(SpatialNotificationsCoordinator.isQuietHoursActive(shanghai, Instant.parse("2026-12-29T23:30:00Z"), utc))

        val quietSettings = SpatialServerSettingsState(
            devicePrefs = DeviceNotificationPreferences(quiet = crossingMidnight),
            lowDistractionEnabled = true,
        )
        assertEquals(
            PopupSuppression.QuietHours,
            SpatialNotificationsCoordinator.popupSuppression(quietSettings, Instant.parse("2026-12-29T23:30:00Z"), utc),
        )
        val lowSettings = SpatialServerSettingsState(lowDistractionEnabled = true)
        assertEquals(
            PopupSuppression.LowDistraction,
            SpatialNotificationsCoordinator.popupSuppression(lowSettings, Instant.parse("2026-12-29T12:00:00Z"), utc),
        )
        assertEquals(
            PopupSuppression.None,
            SpatialNotificationsCoordinator.popupSuppression(SpatialServerSettingsState(), Instant.parse("2026-12-29T12:00:00Z"), utc),
        )
    }

    // -------------------------------------------------------------------------
    // 7. PicoOsHooks outcome propagation + structured logs
    // -------------------------------------------------------------------------

    @Test
    fun hooksReturnRealWindowOutcomesAndLogStructuredRecords() {
        val logs = mutableListOf<PicoOsHooks.HookLogRecord>()
        val context = android.content.ContextWrapper(null)
        PicoOsHooks.hookLogSinkForTest = { logs.add(it) }
        try {
            PicoOsHooks.openOverviewWindowHookForTest = { false }
            assertFalse(PicoOsHooks.openOverviewWindow(context, focusEpoch = 3L))
            val failed = logs.last()
            assertEquals("window_open_failed", failed.event)
            assertEquals(OVERVIEW_WINDOW_ID, failed.fields["window"])
            assertEquals(false, failed.fields["ok"])
            assertEquals("hook_false", failed.fields["reason"])
            assertEquals(3L, failed.fields["focus_epoch"])

            PicoOsHooks.openOverviewWindowHookForTest = { true }
            assertTrue(PicoOsHooks.openOverviewWindow(context, focusEpoch = 3L))
            assertEquals("window_open", logs.last().event)
            assertEquals(true, logs.last().fields["ok"])

            PicoOsHooks.openDetachedAgentWindowHookForTest = { _, _, _, _ -> false }
            assertFalse(PicoOsHooks.openDetachedAgentWindow(context, machineId = "m1", sessionId = "s1", expectedHubGen = 9L))
            val agentFail = logs.last()
            assertEquals("window_open_failed", agentFail.event)
            assertEquals(AGENT_WINDOW_ID, agentFail.fields["window"])
            assertEquals("m1", agentFail.fields["machine_id"])
            assertEquals("s1", agentFail.fields["session_id"])
            assertEquals(false, agentFail.fields["ok"])

            PicoOsHooks.openDetachedRemoteScreenWindowHookForTest = { _, _, _ -> false }
            assertFalse(PicoOsHooks.openDetachedRemoteScreenWindow(context, machineId = "m1"))
            assertEquals(REMOTE_SCREEN_WINDOW_ID, logs.last().fields["window"])
            assertEquals("window_open_failed", logs.last().event)

            PicoOsHooks.openVoiceOrbWindowHookForTest = { false }
            assertFalse(PicoOsHooks.openVoiceOrbWindow(context))
            assertEquals(VOICE_ORB_WINDOW_ID, logs.last().fields["window"])
            assertEquals("window_open_failed", logs.last().event)
            PicoOsHooks.openVoiceOrbWindowHookForTest = { true }
            assertTrue(PicoOsHooks.openVoiceOrbWindow(context))
            assertEquals("window_open", logs.last().event)

            PicoOsHooks.closeOverviewWindowHookForTest = { }
            PicoOsHooks.closeOverviewWindow(context)
            assertEquals("window_closed", logs.last().event)
            assertEquals(OVERVIEW_WINDOW_ID, logs.last().fields["window"])
        } finally {
            PicoOsHooks.hookLogSinkForTest = null
            PicoOsHooks.openOverviewWindowHookForTest = null
            PicoOsHooks.openDetachedAgentWindowHookForTest = null
            PicoOsHooks.openDetachedRemoteScreenWindowHookForTest = null
            PicoOsHooks.openVoiceOrbWindowHookForTest = null
            PicoOsHooks.closeOverviewWindowHookForTest = null
        }
    }

    // -------------------------------------------------------------------------
    // 8. Dispatcher wiring: NotifyEvent reaches the router (never dropped)
    // -------------------------------------------------------------------------

    @Test
    fun serverEventDispatcherRoutesNotifyEventAndInteractionsIntoThePopupRouter() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val runtime = SpatialHubRuntime()
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("https://hub.example", "hub-1", ConnectionState.Online),
                pendingInteractions = listOf(question("ix-pending")),
            ),
        )
        synchronized(runtime.hubStorageLock) {
            runtime.lifecycleGen = 7L
            runtime.hubCoroutineScope = scope
        }
        val notifyEvents = mutableListOf<NotifyEvent>()
        val decisions = mutableListOf<Pair<PopupDecision, Long>>()
        val router = SpatialPopupCardRouter()
        val eventDispatcher = SpatialServerEventDispatcher(
            runtime = runtime,
            state = state,
            defaultScope = scope,
            onApplyTerminalEvent = { _, _ -> },
            onApplyTerminalControlEvent = { _, _ -> },
            onEventStreamHello = { _, _ -> },
            onEventStreamPong = { _, _ -> },
            onEnsureTerminalPreview = { _, _, _ -> },
            onRefreshLiveSnapshot = { _, _, _, _, _, _, _, _ -> },
            onRefreshHubParity = { _, _, _ -> },
            onActiveAssistantChanged = {},
            onSavedPromptsEvent = { _, _ -> },
            onStarredMessagesEvent = { _, _ -> },
            onHubUpdateEvent = { _, _, _ -> },
            onReconcileSessionsLocked = { _, _, _ -> emptyList() },
            onVisibilityChanged = {},
            onLiveSessionActivity = { _ -> },
            onMessageDeliveredOrKeptLocked = { _, _ -> },
            onFindPromotedStubTerminalsLocked = { emptyList() },
            onCloseSubwindowIfInspecting = { _, _ -> },
            onCancelItemsAutoRetryLocked = { _ -> },
            onReconcileEchoedItemsLocked = { _, _ -> },
            onUpdatePendingInteraction = { _, _, _, _, _, _, _ -> },
            onNotifyEvent = { event, _ -> notifyEvents.add(event) },
            onPopupDecision = { decision, hubGen -> decisions.add(decision to hubGen) },
            popupRouter = router,
            nowMillis = { 50_000L },
        )

        // A hub alert is shown below gaze through the real dispatcher path (previously fell into the else discard).
        eventDispatcher.applyServerEventForTest(
            NotifyEvent(kind = "alert", machineId = "m1", sessionId = "s1", title = "Urgent", id = "a1", deliveryId = "d1"),
            expectedHubGen = 7L,
        )
        assertEquals(1, notifyEvents.size)
        assertEquals("a1", router.state.activeCard?.item?.id)
        assertTrue(decisions.last().first is PopupDecision.Shown)

        // Task completion only updates the anchor count.
        eventDispatcher.applyServerEventForTest(
            NotifyEvent(kind = "done", machineId = "m1", sessionId = "s1", title = "Done"),
            expectedHubGen = 7L,
        )
        assertEquals(2, notifyEvents.size)
        assertEquals(1, router.state.silentCompletionCount)
        assertTrue(decisions.last().first is PopupDecision.SilentUpdate)

        // A stale hub generation neither reaches the callback nor the router.
        eventDispatcher.applyServerEventForTest(
            NotifyEvent(kind = "alert", machineId = "m1", sessionId = "s1", title = "Stale", id = "stale", deliveryId = "stale-d"),
            expectedHubGen = 6L,
        )
        assertEquals(2, notifyEvents.size)
        assertTrue(router.state.pendingItems.none { it.id == "stale" })

        // Interaction notifications reuse the authoritative pending interaction classification.
        eventDispatcher.applyServerEventForTest(
            NotifyEvent(kind = "interaction", machineId = "m1", sessionId = "s1", interactionId = "ix-pending", deliveryId = "d2"),
            expectedHubGen = 7L,
        )
        assertEquals("ix-pending", router.state.queue.single().id)

        // Resolve the queued interaction, then let the active alert time out before a live interaction pops.
        assertTrue(router.onInteractionResolved("ix-pending", 51_000L))
        router.reportFirstFrameShown("a1", 50_000L)
        router.tick(58_000L)
        assertNull(router.state.activeCard)
        eventDispatcher.applyServerEventForTest(
            InteractionEvent(question("ix-live", summary = "Live question")),
            expectedHubGen = 7L,
        )
        assertEquals("ix-live", router.state.activeCard?.item?.id)

        eventDispatcher.applyServerEventForTest(
            InteractionResolvedEvent(id = "ix-live"),
            expectedHubGen = 7L,
        )
        assertNull(router.state.activeCard)
        assertTrue(router.state.pendingItems.none { it.id == "ix-live" })

        // An interaction NotifyEvent without a matching pending interaction still creates a pinch-only card.
        eventDispatcher.applyServerEventForTest(
            NotifyEvent(kind = "interaction", machineId = "m1", sessionId = "s1", interactionId = "ix-unknown", title = "Approve?", deliveryId = "d3"),
            expectedHubGen = 7L,
        )
        val fallback = router.state.pendingItems.firstOrNull { it.id == "ix-unknown" }
        assertNotNull(fallback)
        assertTrue(fallback!!.l2)
        assertEquals(PopupSource.Notify, fallback.source)
    }
}
