package persona.feature.chat

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isPopup
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithContentDescription
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.BlockingBackgroundTask
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionCompaction
import persona.core.contracts.UndeliveredBlocker
import persona.core.contracts.UndeliveredMessage
import persona.core.contracts.UndeliveredReason
import persona.core.designsystem.AppStyle
import persona.core.designsystem.PersonaTheme

@RunWith(AndroidJUnit4::class)
class ChatUndeliveredBubbleTest {
    @get:Rule val rule = createComposeRule()

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun queuedMessageShowsCleanCopyWithoutNotDeliveredWrapperAndOffersEditAndCancel() {
        val actions = mutableListOf<DeliveryAction>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                UndeliveredBubble(
                    UndeliveredMessage(
                        id = "q1",
                        text = "Follow up after current work",
                        at = "2026-12-03T12:00:00Z",
                        state = "waiting",
                        queued = true,
                        error = "Queued — will send when the current work finishes",
                    ),
                    glass = false,
                    busy = false,
                    canSend = true,
                    onAction = { actions += it },
                )
            }
        }
        rule.onNodeWithText("Queued — will send when the current work finishes").assertExists()
        rule.onAllNodesWithText("Send now").assertCountEquals(0)
        rule.onNodeWithTag("undelivered-edit-q1").assertIsEnabled().performClick()
        rule.onNodeWithTag("undelivered-cancel-q1").assertIsEnabled().performClick()
        assertEquals(listOf(DeliveryAction.Edit, DeliveryAction.Cancel), actions)
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun queuedMessageShowsInlineSendNowEditCancelAcrossAllStylesAndGlassMarkMenu() {
        val queued = UndeliveredMessage(
            id = "q-glass",
            text = "Please include the stack trace",
            at = "2026-12-30T05:40:00Z",
            state = "waiting",
            queued = true,
            error = "Queued — will send when the current work finishes",
        )
        val actions = mutableListOf<DeliveryAction>()
        var style by mutableStateOf(AppStyle.Glass)
        var busy by mutableStateOf(false)
        var canSend by mutableStateOf(true)
        var canSendNow by mutableStateOf(true)
        var current by mutableStateOf(queued)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = style) {
                UndeliveredBubble(
                    message = current,
                    glass = style == AppStyle.Glass,
                    busy = busy,
                    canSend = canSend,
                    onAction = { actions += it },
                    canSendNow = canSendNow,
                )
            }
        }
        for (s in AppStyle.entries) {
            rule.runOnIdle { style = s; busy = false; canSend = true; canSendNow = true; Snapshot.sendApplyNotifications() }
            rule.waitForIdle()
            rule.onNodeWithTag("undelivered-send-now-q-glass").assertIsEnabled().performClick()
            rule.onNodeWithTag("undelivered-edit-q-glass").assertIsEnabled().performClick()
            rule.onNodeWithTag("undelivered-cancel-q-glass").assertIsEnabled().performClick()
        }
        assertEquals(
            listOf(
                DeliveryAction.SendNow, DeliveryAction.Edit, DeliveryAction.Cancel,
                DeliveryAction.SendNow, DeliveryAction.Edit, DeliveryAction.Cancel,
                DeliveryAction.SendNow, DeliveryAction.Edit, DeliveryAction.Cancel,
            ),
            actions,
        )

        // Glass leading clock mark also opens the menu with Send now, Edit, and Cancel send.
        rule.runOnIdle { style = AppStyle.Glass; actions.clear(); Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        rule.onNodeWithContentDescription("Queued — will send when the current work finishes").performClick()
        rule.onNode(hasText("Send now") and hasAnyAncestor(isPopup())).assertExists()
        rule.onNode(hasText("Edit") and hasAnyAncestor(isPopup())).assertExists()
        rule.onNode(hasText("Cancel send") and hasAnyAncestor(isPopup())).performClick()
        assertEquals(listOf(DeliveryAction.Cancel), actions)

        // Busy disables all inline queued actions and ignores clicks.
        rule.runOnIdle { busy = true; actions.clear(); Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        rule.onNodeWithTag("undelivered-send-now-q-glass").assertIsNotEnabled().performClick()
        rule.onNodeWithTag("undelivered-edit-q-glass").assertIsNotEnabled().performClick()
        rule.onNodeWithTag("undelivered-cancel-q-glass").assertIsNotEnabled().performClick()
        assertTrue(actions.isEmpty())

        // canSend = false hides Send now and Edit while keeping Cancel send so the owner can still withdraw.
        rule.runOnIdle { busy = false; canSend = false; Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        rule.onAllNodesWithText("Send now").assertCountEquals(0)
        rule.onAllNodesWithText("Edit").assertCountEquals(0)
        rule.onNodeWithTag("undelivered-cancel-q-glass").assertIsEnabled()

        // Blank text or deleteOnly hides Edit while keeping Cancel send.
        rule.runOnIdle {
            canSend = true
            canSendNow = false
            current = queued.copy(id = "q-blank", text = "   ", images = 1)
            Snapshot.sendApplyNotifications()
        }
        rule.waitForIdle()
        rule.onAllNodesWithText("Send now").assertCountEquals(0)
        rule.onAllNodesWithText("Edit").assertCountEquals(0)
        rule.onNodeWithTag("undelivered-cancel-q-blank").assertIsEnabled()

        rule.runOnIdle {
            current = queued.copy(id = "q-delonly", deleteOnly = true)
            Snapshot.sendApplyNotifications()
        }
        rule.waitForIdle()
        rule.onAllNodesWithText("Edit").assertCountEquals(0)
        rule.onNodeWithTag("undelivered-cancel-q-delonly").assertIsEnabled()
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun sendNowIsNeverOfferedOnNonWorkQueuedMessages() {
        val base = UndeliveredMessage(
            id = "q1",
            text = "follow up",
            state = "waiting",
            queued = true,
        )
        assertEquals(
            listOf(DeliveryAction.SendNow, DeliveryAction.Edit, DeliveryAction.Cancel),
            undeliveredBubbleActions(base, canSend = true, canSendNow = true),
        )
        // Background-blocked uses StopBackgroundAndSend instead of SendNow.
        assertEquals(
            listOf(DeliveryAction.StopBackgroundAndSend, DeliveryAction.Edit, DeliveryAction.Delete),
            undeliveredBubbleActions(base.copy(blocker = UndeliveredBlocker.BACKGROUND_TASKS), canSend = true, canSendNow = true),
        )
        // Failed, away-computer held, and logical-reason rows never offer SendNow or Edit.
        assertEquals(
            listOf(DeliveryAction.Retry, DeliveryAction.Delete),
            undeliveredBubbleActions(base.copy(state = "failed"), canSend = true, canSendNow = true),
        )
        assertEquals(
            listOf(DeliveryAction.Cancel),
            undeliveredBubbleActions(base.copy(computer = "Studio"), canSend = true, canSendNow = true),
        )
        assertEquals(
            emptyList<DeliveryAction>(),
            undeliveredBubbleActions(base.copy(reason = UndeliveredReason.QUEUED), canSend = true, canSendNow = true),
        )
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun canSendQueuedUndeliveredNowChecksForegroundInterruptibleNonCompactingOnlineState() {
        val working = Session(
            machineId = "m1",
            sessionId = "s1",
            assistant = true,
            status = "working",
            state = "working",
            capabilities = SessionCapabilities(interrupt = true),
        )
        assertTrue(
            canSendQueuedUndeliveredNow(
                session = working,
                withdrawnTail = false,
                agentChat = false,
                machineOnline = true,
                online = true,
                readOnly = false,
                canSend = true,
                controlsBusy = false,
            ),
        )
        assertFalse(canSendQueuedUndeliveredNow(null, false, false, true, true, false, true))
        assertFalse(canSendQueuedUndeliveredNow(working.copy(status = "idle", state = "idle"), false, false, true, true, false, true))
        assertFalse(canSendQueuedUndeliveredNow(working.copy(compaction = SessionCompaction(state = "running")), false, false, true, true, false, true))
        assertFalse(canSendQueuedUndeliveredNow(working.copy(backgroundWorking = true), false, false, true, true, false, true))
        assertFalse(canSendQueuedUndeliveredNow(working.copy(sourceKind = "runtime", capabilities = SessionCapabilities(interrupt = false)), false, false, true, true, false, true))
        assertFalse(canSendQueuedUndeliveredNow(working, true, false, true, true, false, true))
        assertFalse(canSendQueuedUndeliveredNow(working, false, true, false, true, false, true))
        assertFalse(canSendQueuedUndeliveredNow(working, false, false, true, false, false, true))
        assertFalse(canSendQueuedUndeliveredNow(working, false, false, true, true, true, true))
        assertFalse(canSendQueuedUndeliveredNow(working, false, false, true, true, false, false))
        assertFalse(canSendQueuedUndeliveredNow(working, false, false, true, true, false, true, controlsBusy = true))
    }

    @Config(sdk = [35], qualifiers = "zh-rCN-w360dp-h800dp-xhdpi")
    @Test fun queuedBubbleInlineActionsFitWithin360dpInChinese() {
        val queued = UndeliveredMessage(
            id = "q-zh",
            text = "顺便把日志也发我一下",
            at = "2026-12-30T05:40:00Z",
            state = "waiting",
            queued = true,
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                UndeliveredBubble(
                    message = queued,
                    glass = true,
                    busy = false,
                    canSend = true,
                    onAction = {},
                    canSendNow = true,
                )
            }
        }
        rule.onNodeWithText("排队中，等当前工作结束后自动发送").assertExists()
        rule.onNodeWithText("立即发送").assertExists()
        rule.onNodeWithText("撤回编辑").assertExists()
        rule.onNodeWithText("取消发送").assertExists()
        val container = rule.onNodeWithTag("undelivered-q-zh").getUnclippedBoundsInRoot()
        for (tag in listOf("undelivered-send-now-q-zh", "undelivered-edit-q-zh", "undelivered-cancel-q-zh")) {
            val bounds = rule.onNodeWithTag(tag).getUnclippedBoundsInRoot()
            assertTrue("$tag fits horizontally within 360dp", bounds.right <= container.right)
        }
    }

    @Config(sdk = [35], qualifiers = "ja-w360dp-h800dp-xhdpi")
    @Test fun queuedBubbleInlineActionsFitWithin360dpInJapanese() {
        val queued = UndeliveredMessage(
            id = "q-ja",
            text = "ビルドログも確認してください",
            at = "2026-12-30T05:40:00Z",
            state = "waiting",
            queued = true,
        )
        rule.setContent {
            PersonaTheme(darkTheme = true, reduceMotion = true, style = AppStyle.Glass) {
                UndeliveredBubble(
                    message = queued,
                    glass = true,
                    busy = false,
                    canSend = true,
                    onAction = {},
                    canSendNow = true,
                )
            }
        }
        rule.onNodeWithText("順番待ち中 — 現在の作業が終わると自動で送信されます").assertExists()
        rule.onNodeWithText("今すぐ送信").assertExists()
        rule.onNodeWithText("戻して編集").assertExists()
        rule.onNodeWithText("送信を取消").assertExists()
        val container = rule.onNodeWithTag("undelivered-q-ja").getUnclippedBoundsInRoot()
        for (tag in listOf("undelivered-send-now-q-ja", "undelivered-edit-q-ja", "undelivered-cancel-q-ja")) {
            val bounds = rule.onNodeWithTag(tag).getUnclippedBoundsInRoot()
            assertTrue("$tag fits horizontally within 360dp", bounds.right <= container.right)
        }
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun queuedMessageFallsBackToLocalizedDefaultWhenErrorEmpty() {
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                UndeliveredBubble(
                    UndeliveredMessage(
                        id = "q2",
                        text = "Waiting",
                        at = "2026-12-03T12:00:00Z",
                        state = "waiting",
                        queued = true,
                    ),
                    glass = false,
                    busy = false,
                    canSend = true,
                    onAction = null,
                )
            }
        }
        rule.onNodeWithText("Queued — will send when the current work finishes").assertExists()
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun legacyOfflineWaitingRetainsNotDeliveredWarningCopy() {
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                UndeliveredBubble(
                    UndeliveredMessage(
                        id = "off1",
                        text = "Offline message",
                        at = "2026-12-03T12:00:00Z",
                        state = "waiting",
                        error = "The assistant's computer is not connected",
                    ),
                    glass = false,
                    busy = false,
                    canSend = true,
                    onAction = null,
                )
            }
        }
        rule.onNodeWithText("Not delivered: The assistant's computer is not connected. It will be sent automatically.").assertExists()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
    @Test fun backgroundBlockedBubbleShowsStopActionAcrossStylesAndGuardsBusyAndReadOnly() {
        val blocked = UndeliveredMessage(
            id = "bg-1",
            text = "Check deploy status",
            at = "2026-12-03T12:00:00Z",
            state = "waiting",
            queued = true,
            blocker = UndeliveredBlocker.BACKGROUND_TASKS,
            backgroundTasks = listOf(BlockingBackgroundTask("sleep 4200", "2026-12-03T11:48:00Z")),
            backgroundTasksCount = 1,
            error = "Waiting for 1 background task: sleep 4200, running 12 min — will send when it ends",
        )
        val actions = mutableListOf<DeliveryAction>()
        var style by mutableStateOf(AppStyle.Glass)
        var busy by mutableStateOf(false)
        var canSend by mutableStateOf(true)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = style) {
                UndeliveredBubble(
                    message = blocked,
                    glass = style == AppStyle.Glass,
                    busy = busy,
                    canSend = canSend,
                    onAction = { actions += it },
                )
            }
        }
        for (s in AppStyle.entries) {
            rule.runOnIdle { style = s; busy = false; canSend = true; Snapshot.sendApplyNotifications() }
            rule.waitForIdle()
            rule.onNodeWithText("Waiting for 1 background task: sleep 4200, running 12 min — will send when it ends").assertExists()
            rule.onNodeWithTag("undelivered-stop-background-bg-1").assertIsEnabled().performClick()
            rule.onNodeWithText("Delete").assertExists().performClick()
        }
        assertEquals(
            listOf(
                DeliveryAction.StopBackgroundAndSend, DeliveryAction.Delete,
                DeliveryAction.StopBackgroundAndSend, DeliveryAction.Delete,
                DeliveryAction.StopBackgroundAndSend, DeliveryAction.Delete,
            ),
            actions,
        )

        // Busy disables the stop button so repeated taps do nothing.
        rule.runOnIdle { busy = true; Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        rule.onNodeWithTag("undelivered-stop-background-bg-1").assertIsNotEnabled().performClick()
        assertEquals(6, actions.size)

        // Read-only (canSend = false) hides Stop background tasks and send while keeping Delete.
        rule.runOnIdle { style = AppStyle.Brief; busy = false; canSend = false; Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        rule.onAllNodesWithText("Stop background tasks and send").assertCountEquals(0)
        rule.onNodeWithText("Delete").assertExists()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h800dp-xhdpi")
    @Test fun backgroundBlockedBubbleFallsBackWhenServerErrorMissingAndNeverShowsOnFailed() {
        val withDesc = UndeliveredMessage(
            id = "bg-desc",
            text = "Run follow-up",
            state = "waiting",
            queued = true,
            blocker = UndeliveredBlocker.BACKGROUND_TASKS,
            backgroundTasks = listOf(BlockingBackgroundTask("watch build")),
            backgroundTasksCount = 1,
        )
        val noDesc = withDesc.copy(id = "bg-nodesc", backgroundTasks = emptyList(), backgroundTasksCount = 2)
        val failed = withDesc.copy(id = "bg-failed", state = "failed", error = "timed out")
        var current by mutableStateOf(withDesc)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                UndeliveredBubble(current, glass = true, busy = false, canSend = true, onAction = {})
            }
        }
        rule.onNodeWithText("Waiting for 1 background task (watch build) — will send when it ends").assertExists()

        rule.runOnIdle { current = noDesc; Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        rule.onNodeWithText("Waiting for 2 background tasks — will send when they end").assertExists()

        rule.runOnIdle { current = failed; Snapshot.sendApplyNotifications() }
        rule.waitForIdle()
        rule.onAllNodesWithText("Stop background tasks and send").assertCountEquals(0)
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun glassFailedNonExpiredShowsInlineRetryAndDeleteAndFiresActions() {
        val actions = mutableListOf<DeliveryAction>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                UndeliveredBubble(
                    UndeliveredMessage(
                        id = "gf1",
                        text = "Might not have gone in",
                        at = "2026-12-24T10:05:00Z",
                        state = "failed",
                        error = "The computer is away",
                    ),
                    glass = true,
                    busy = false,
                    canSend = true,
                    onAction = { actions += it },
                )
            }
        }
        rule.onNodeWithText("Retry").assertExists().performClick()
        rule.onNodeWithText("Delete").assertExists().performClick()
        assertEquals(listOf(DeliveryAction.Retry, DeliveryAction.Delete), actions)
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun glassFailedDeleteOnlyShowsDeleteWithoutRetry() {
        val actions = mutableListOf<DeliveryAction>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                UndeliveredBubble(
                    UndeliveredMessage(
                        id = "gdo1",
                        text = "Signed-out relay",
                        at = "2026-12-24T10:05:00Z",
                        state = "failed",
                        deleteOnly = true,
                        error = "The computer is signed out",
                    ),
                    glass = true,
                    busy = false,
                    canSend = true,
                    onAction = { actions += it },
                )
            }
        }
        rule.onAllNodesWithText("Retry").assertCountEquals(0)
        rule.onNodeWithText("Delete").assertExists().performClick()
        assertEquals(listOf(DeliveryAction.Delete), actions)
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun glassWaitingKeepsInlineRetryDeleteHiddenBehindMarkMenu() {
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                UndeliveredBubble(
                    UndeliveredMessage(
                        id = "gw1",
                        text = "Still on its way",
                        at = "2026-12-24T10:05:00Z",
                        state = "waiting",
                        error = "The assistant's computer is not connected",
                    ),
                    glass = true,
                    busy = false,
                    canSend = true,
                    onAction = {},
                )
            }
        }
        // Active waiting rows keep the Glass design: only the left mark/menu, no inline action row.
        rule.onAllNodesWithText("Retry").assertCountEquals(0)
        rule.onAllNodesWithText("Delete").assertCountEquals(0)
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun boardAndBriefFailedKeepInlineRetryAndDelete() {
        val actions = mutableListOf<DeliveryAction>()
        var style by mutableStateOf(AppStyle.Board)
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = style) {
                UndeliveredBubble(
                    UndeliveredMessage(
                        id = "bf1",
                        text = "Failed in board/brief",
                        at = "2026-12-24T10:05:00Z",
                        state = "failed",
                        error = "The computer is away",
                    ),
                    glass = style == AppStyle.Glass,
                    busy = false,
                    canSend = true,
                    onAction = { actions += it },
                )
            }
        }
        for (next in listOf(AppStyle.Board, AppStyle.Brief)) {
            rule.runOnIdle { style = next; Snapshot.sendApplyNotifications() }
            rule.waitForIdle()
            rule.onNodeWithText("Retry").assertExists().performClick()
            rule.onNodeWithText("Delete").assertExists().performClick()
        }
        assertEquals(
            listOf(
                DeliveryAction.Retry, DeliveryAction.Delete,
                DeliveryAction.Retry, DeliveryAction.Delete,
            ),
            actions,
        )
    }

    @Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
    @Test fun glassReceiptExpiredStillShowsResendAndIgnore() {
        val actions = mutableListOf<DeliveryAction>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                UndeliveredBubble(
                    UndeliveredMessage(
                        id = "ge1",
                        text = "Receipt expired",
                        at = "2026-12-24T10:05:00Z",
                        state = "failed",
                        reason = "receipt_expired",
                    ),
                    glass = true,
                    busy = false,
                    canSend = true,
                    onAction = { actions += it },
                )
            }
        }
        rule.onNodeWithText("Resend").assertExists().performClick()
        rule.onNodeWithText("Ignore").assertExists().performClick()
        assertEquals(listOf(DeliveryAction.Retry, DeliveryAction.Delete), actions)
    }
}
