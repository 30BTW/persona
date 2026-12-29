package persona.feature.chat

import android.content.Context
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.chatlist.ChatAnchorStore
import persona.core.chatlist.ChatReadingKey
import persona.core.chatlist.ChatReadingPosition
import persona.core.contracts.CoreText
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey
import persona.core.contracts.UndeliveredMessage
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ChatRepository
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.MessageSender
import persona.core.contracts.api.OutboxMessage
import persona.core.contracts.api.SessionsRepository
import persona.core.designsystem.AppFeedback
import persona.core.designsystem.AppStyle
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.PersonaTheme
import persona.core.hub.HubError
import persona.core.hub.HubFailure

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h800dp-xhdpi")
@OptIn(ExperimentalCoroutinesApi::class)
class ChatQueuedUndeliveredActionsTest {
    @get:Rule val rule = createComposeRule()
    private val context get() = ApplicationProvider.getApplicationContext<Context>()

    private val queuedMessage = UndeliveredMessage(
        id = "q-msg-1",
        text = "Please double-check the migration script",
        at = "2026-12-30T05:40:00Z",
        state = "waiting",
        queued = true,
        error = "Queued — will send when the current work finishes",
    )

    private val workingSession = Session(
        machineId = "m1",
        sessionId = "conv-1",
        title = "Assistant",
        assistant = true,
        status = "working",
        state = "working",
        capabilities = SessionCapabilities(interrupt = true),
        undelivered = listOf(queuedMessage),
    )

    @Test fun cancelQueuedCallsDeleteGuardsReentryAppliesOptimisticRemovalNotifiesAndRefreshes() = runTest {
        val gate = CompletableDeferred<Unit>()
        val deleted = mutableListOf<Pair<String, String>>()
        val service = fakeActions(onDelete = { s, id ->
            deleted += s.sessionId to id
            gate.await()
        })
        val busyState = mutableStateOf(emptySet<String>())
        val editsState = mutableStateOf<Map<String, UndeliveredEdit>>(emptyMap())
        var detailRefreshes = 0
        var sessionRefreshes = 0
        val notices = mutableListOf<String>()

        runUndeliveredAction(
            session = workingSession,
            service = service,
            message = queuedMessage,
            action = DeliveryAction.Cancel,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
        )
        runCurrent()
        assertEquals(setOf("q-msg-1"), busyState.value)
        assertTrue(editsState.value.isEmpty())

        // Concurrent second tap while DELETE is in flight is ignored.
        runUndeliveredAction(
            session = workingSession,
            service = service,
            message = queuedMessage,
            action = DeliveryAction.Edit,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
            onRestoreEdit = { error("must not restore during ignored re-entrant tap") },
        )
        runCurrent()
        assertEquals(1, deleted.size)

        gate.complete(Unit)
        advanceUntilIdle()

        assertEquals(listOf("conv-1" to "q-msg-1"), deleted)
        assertTrue(busyState.value.isEmpty())
        assertEquals(queuedMessage, editsState.value.getValue("q-msg-1").before)
        assertNull(editsState.value.getValue("q-msg-1").shown)
        assertEquals(listOf(context.getString(R.string.chat_queue_deleted)), notices)
        assertEquals(1, detailRefreshes)
        assertEquals(1, sessionRefreshes)
    }

    @Test fun editQueuedDeletesFirstThenRestoresDraftContextsAndReportsLostPhotos() = runTest {
        val withContextAndPhotos = queuedMessage.copy(
            id = "q-edit-1",
            text = "<persona-context title=\"Spec\" url=\"https://example.com/spec\">important quote</persona-context>\nFix the typo",
            images = 2,
        )
        val gate = CompletableDeferred<Unit>()
        val deleted = mutableListOf<String>()
        val service = fakeActions(onDelete = { _, id ->
            deleted += id
            gate.await()
        })
        val composer = ChatComposerState(ChatComposerDraft("Existing draft"))
        var linkContexts = emptyList<ChatLinkContext>()
        val busyState = mutableStateOf(emptySet<String>())
        val editsState = mutableStateOf<Map<String, UndeliveredEdit>>(emptyMap())
        val notices = mutableListOf<String>()
        var detailRefreshes = 0
        var sessionRefreshes = 0

        runUndeliveredAction(
            session = workingSession.copy(undelivered = listOf(withContextAndPhotos)),
            service = service,
            message = withContextAndPhotos,
            action = DeliveryAction.Edit,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
            onRestoreEdit = { restored ->
                val contexts = composer.restoreQueued(restored.text, photosBeside = restored.images)
                linkContexts = contexts.fold(linkContexts, ::withQuote)
            },
        )
        runCurrent()
        // Composer must remain untouched until the server confirms deletion.
        assertEquals("Existing draft", composer.value.text)
        assertTrue(linkContexts.isEmpty())
        assertTrue(editsState.value.isEmpty())

        gate.complete(Unit)
        advanceUntilIdle()

        assertEquals(listOf("q-edit-1"), deleted)
        assertEquals("Existing draft\nFix the typo", composer.value.text)
        assertEquals(1, linkContexts.size)
        assertEquals("Spec", linkContexts.single().title)
        assertNull(editsState.value.getValue("q-edit-1").shown)
        assertEquals(
            listOf(context.resources.getQuantityString(R.plurals.chat_queue_photos_lost, 2, 2)),
            notices,
        )
        assertEquals(1, detailRefreshes)
        assertEquals(1, sessionRefreshes)
        assertTrue(busyState.value.isEmpty())
    }

    @Test fun editQueuedWithoutPhotosNotifiesRestoredMessage() = runTest {
        val service = fakeActions(onDelete = { _, _ -> })
        val composer = ChatComposerState()
        val busyState = mutableStateOf(emptySet<String>())
        val editsState = mutableStateOf<Map<String, UndeliveredEdit>>(emptyMap())
        val notices = mutableListOf<String>()

        runUndeliveredAction(
            session = workingSession,
            service = service,
            message = queuedMessage,
            action = DeliveryAction.Edit,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = {},
            refreshSessions = {},
            onNotice = { notices += it },
            onRestoreEdit = { composer.restoreQueued(it.text, photosBeside = it.images) },
        )
        advanceUntilIdle()

        assertEquals("Please double-check the migration script", composer.value.text)
        assertEquals(listOf(context.getString(R.string.chat_queue_restored)), notices)
    }

    @Test fun editAndCancelRace409SendingNowSurfacesHubCopyWithoutFakeDeleteOrDraftDuplication() = runTest {
        val hubMessage = "This message is being sent right now. Try again in a moment."
        val service = fakeActions(onDelete = { _, _ ->
            throw HubFailure(HubError.Server, hubMessage, status = 409)
        })
        val composer = ChatComposerState(ChatComposerDraft("Keep my draft"))
        val busyState = mutableStateOf(emptySet<String>())
        val editsState = mutableStateOf<Map<String, UndeliveredEdit>>(emptyMap())
        val feedbackNotices = mutableListOf<Pair<String, FeedbackStyle>>()
        val feedback = object : AppFeedback {
            override fun failure(error: Throwable, operation: Boolean) = error("409 race should surface localized message directly")
            override fun notice(message: String) = true
            override fun notice(message: String, style: FeedbackStyle): Boolean {
                feedbackNotices += message to style
                return true
            }
        }
        val notices = mutableListOf<String>()
        var detailRefreshes = 0
        var sessionRefreshes = 0

        runUndeliveredAction(
            session = workingSession,
            service = service,
            message = queuedMessage,
            action = DeliveryAction.Edit,
            scope = this,
            res = context.resources,
            feedback = feedback,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
            onRestoreEdit = { error("must never restore text on 409 sending_now") },
        )
        advanceUntilIdle()

        assertTrue(editsState.value.isEmpty())
        assertEquals("Keep my draft", composer.value.text)
        assertTrue(busyState.value.isEmpty())
        assertEquals(listOf(hubMessage to FeedbackStyle.Error), feedbackNotices)
        assertTrue(notices.isEmpty())
        assertEquals(1, detailRefreshes)
        assertEquals(1, sessionRefreshes)

        // Blank or generic HTTP 409 body falls back to localized sending-now copy.
        val generic409 = HubFailure(HubError.Server, "HTTP 409", status = 409)
        assertEquals(
            context.getString(R.string.chat_undelivered_sending_now),
            undeliveredRaceFailureText(generic409, DeliveryAction.Cancel, context.resources),
        )
    }

    @Test fun editAndCancelRace404AlreadySentDoesNotFakeDeleteOrRestoreAndRefreshes() = runTest {
        val service = fakeActions(onDelete = { _, _ ->
            throw HubFailure(HubError.Server, "no such message", status = 404)
        })
        val busyState = mutableStateOf(emptySet<String>())
        val editsState = mutableStateOf<Map<String, UndeliveredEdit>>(emptyMap())
        val notices = mutableListOf<String>()
        var detailRefreshes = 0
        var sessionRefreshes = 0
        var restored = false

        for (action in listOf(DeliveryAction.Cancel, DeliveryAction.Edit)) {
            runUndeliveredAction(
                session = workingSession,
                service = service,
                message = queuedMessage,
                action = action,
                scope = this,
                res = context.resources,
                feedback = null,
                busyState = busyState,
                editsState = editsState,
                refreshDetail = { detailRefreshes++ },
                refreshSessions = { sessionRefreshes++ },
                onNotice = { notices += it },
                onRestoreEdit = { restored = true },
            )
            advanceUntilIdle()
        }

        assertTrue(editsState.value.isEmpty())
        assertTrue(!restored)
        assertTrue(busyState.value.isEmpty())
        val expected = context.getString(R.string.chat_undelivered_already_sent)
        assertEquals(listOf(expected, expected), notices)
        assertEquals(2, detailRefreshes)
        assertEquals(2, sessionRefreshes)
    }

    @Test fun editDoesNotRestoreIntoAnotherSessionIfConversationChangedInFlight() = runTest {
        val gate = CompletableDeferred<Unit>()
        val service = fakeActions(onDelete = { _, _ -> gate.await() })
        var stillCurrent = true
        val busyState = mutableStateOf(emptySet<String>())
        val editsState = mutableStateOf<Map<String, UndeliveredEdit>>(emptyMap())
        val notices = mutableListOf<String>()
        var restored = false

        runUndeliveredAction(
            session = workingSession,
            service = service,
            message = queuedMessage,
            action = DeliveryAction.Edit,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = {},
            refreshSessions = {},
            onNotice = { notices += it },
            onRestoreEdit = { restored = true },
            isCurrentSession = { stillCurrent },
        )
        runCurrent()
        stillCurrent = false
        gate.complete(Unit)
        advanceUntilIdle()

        assertTrue(!restored)
        assertTrue(editsState.value.isEmpty())
        assertTrue(notices.isEmpty())
        assertTrue(busyState.value.isEmpty())
    }

    @Test fun sendNowInterruptsTurnWithoutDeletingQueuedMessageAndHandlesAllResults() = runTest {
        var result: ChatActionResult = ChatActionResult.Done
        val executed = mutableListOf<ChatAction>()
        val deleted = mutableListOf<String>()
        val service = fakeActions(
            onDelete = { _, id -> deleted += id },
            onExecute = { _, action ->
                executed += action
                result
            },
        )
        val busyState = mutableStateOf(emptySet<String>())
        val editsState = mutableStateOf<Map<String, UndeliveredEdit>>(emptyMap())
        val notices = mutableListOf<String>()
        var detailRefreshes = 0
        var sessionRefreshes = 0

        runUndeliveredAction(
            session = workingSession,
            service = service,
            message = queuedMessage,
            action = DeliveryAction.SendNow,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
        )
        advanceUntilIdle()
        assertEquals(listOf(ChatAction.Interrupt), executed)
        assertTrue(deleted.isEmpty())
        assertTrue(editsState.value.isEmpty())
        assertEquals(listOf(context.getString(R.string.chat_undelivered_send_now_sent)), notices)
        assertEquals(1, detailRefreshes)
        assertEquals(1, sessionRefreshes)

        // Unknown outcome reports unconfirmed without deleting.
        notices.clear()
        result = ChatActionResult.Unknown
        runUndeliveredAction(
            session = workingSession,
            service = service,
            message = queuedMessage,
            action = DeliveryAction.SendNow,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
        )
        advanceUntilIdle()
        assertEquals(listOf(context.getString(R.string.chat_action_unknown)), notices)
        assertTrue(editsState.value.isEmpty())

        // Failed outcome with 409 cause surfaces hub wording and keeps bubble intact.
        notices.clear()
        result = ChatActionResult.Failed(
            CoreText.of(CoreText.Key.ActionNotDone),
            cause = HubFailure(HubError.Server, "Turn already finished", status = 409),
        )
        runUndeliveredAction(
            session = workingSession,
            service = service,
            message = queuedMessage,
            action = DeliveryAction.SendNow,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = { detailRefreshes++ },
            refreshSessions = { sessionRefreshes++ },
            onNotice = { notices += it },
        )
        advanceUntilIdle()
        assertEquals(listOf("Turn already finished"), notices)
        assertTrue(deleted.isEmpty())
        assertTrue(editsState.value.isEmpty())
        assertTrue(busyState.value.isEmpty())
    }

    @Test fun cancellationExceptionDuringEditRethrowsWithoutRestoringOrNotifying() = runTest {
        val service = fakeActions(onDelete = { _, _ -> throw CancellationException("cancelled") })
        val busyState = mutableStateOf(emptySet<String>())
        val editsState = mutableStateOf<Map<String, UndeliveredEdit>>(emptyMap())
        val notices = mutableListOf<String>()
        var restored = false

        runUndeliveredAction(
            session = workingSession,
            service = service,
            message = queuedMessage,
            action = DeliveryAction.Edit,
            scope = this,
            res = context.resources,
            feedback = null,
            busyState = busyState,
            editsState = editsState,
            refreshDetail = {},
            refreshSessions = {},
            onNotice = { notices += it },
            onRestoreEdit = { restored = true },
        )
        advanceUntilIdle()

        assertTrue(!restored)
        assertTrue(editsState.value.isEmpty())
        assertTrue(notices.isEmpty())
        assertTrue(busyState.value.isEmpty())
    }

    @Test fun chatScreenQueuedBubbleEditWithdrawsFromHubAndRestoresIntoComposer() {
        val key = workingSession.key
        val sessionFlow = MutableStateFlow(listOf(workingSession))
        val deleted = mutableListOf<String>()
        val actions = fakeActions(onDelete = { _, id ->
            deleted += id
            sessionFlow.value = listOf(workingSession.copy(undelivered = emptyList()))
        })
        val composer = ChatComposerState(ChatComposerDraft("Draft"))
        val sessionsRepo = object : SessionsRepository {
            override val machines = MutableStateFlow(listOf(Machine(key.machineId, "Hub", online = true)))
            override val sessions = sessionFlow
            override suspend fun refresh() = Unit
        }
        val chats = object : ChatRepository {
            override fun observe(session: SessionKey) = MutableStateFlow(ChatSnapshot(items = emptyList(), loading = false))
            override suspend fun loadOlder(session: SessionKey) = Unit
            override suspend fun expandFold(session: SessionKey, fromSeq: Int, toSeq: Int): List<Item> = emptyList()
        }
        val sender = object : MessageSender {
            override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
            override suspend fun send(session: SessionKey, text: String, clientMessageId: String, clearDraft: String?) = Unit
        }
        val interactions = object : InteractionCenter {
            override val pending = MutableStateFlow(emptyList<Interaction>())
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        }
        val anchors = object : ChatAnchorStore {
            override fun read(key: ChatReadingKey) = ChatReadingPosition()
            override fun write(key: ChatReadingKey, position: ChatReadingPosition) = Unit
        }

        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                ChatScreen(
                    sessionKey = key,
                    repository = chats,
                    sender = sender,
                    interactions = interactions,
                    sessions = sessionsRepo,
                    onBack = {},
                    composerState = composer,
                    chrome = ChatChromeBindings(actions = actions),
                    renderStyle = ChatRenderStyle.Assistant,
                    readingKey = ChatReadingKey("test", key.path),
                    anchorStore = anchors,
                )
            }
        }
        rule.waitForIdle()

        // All three queued actions are visible inline on the Glass queued bubble while the assistant is working.
        rule.onNodeWithTag("undelivered-send-now-q-msg-1").assertExists()
        rule.onNodeWithTag("undelivered-cancel-q-msg-1").assertExists()
        rule.onNodeWithTag("undelivered-edit-q-msg-1").assertExists().performClick()

        val deadline = System.currentTimeMillis() + 5_000L
        while (deleted.isEmpty() && System.currentTimeMillis() < deadline) {
            Snapshot.sendApplyNotifications()
            rule.waitForIdle()
            Thread.sleep(15)
        }
        rule.waitForIdle()

        assertEquals(listOf("q-msg-1"), deleted)
        assertEquals("Draft\nPlease double-check the migration script", composer.value.text)
        rule.onNodeWithTag("undelivered-q-msg-1").assertDoesNotExist()
    }

    private fun fakeActions(
        onDelete: suspend (Session, String) -> Unit = { _, _ -> Unit },
        onExecute: suspend (Session, ChatAction) -> ChatActionResult = { _, _ -> ChatActionResult.Done },
    ): ChatActions = object : ChatActions {
        override suspend fun isMuted(session: Session) = false
        override suspend fun execute(session: Session, action: ChatAction) = onExecute(session, action)
        override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
        override suspend fun deleteUndelivered(session: Session, messageId: String) = onDelete(session, messageId)
    }
}
