package persona.spacepro

import android.content.ComponentName
import androidx.activity.ComponentActivity
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.spacepro.state.OptimisticMessage
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.SpatialAppController
import persona.spacepro.ui.ConversationPane
import persona.spacepro.ui.LocalSpatialReduceMotion

@OptIn(ExperimentalCoroutinesApi::class)
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], qualifiers = "en-w960dp-h1200dp-xhdpi", application = android.app.Application::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class SpaceProRewindOptimisticBubblesUiTest {
    init {
        val app = RuntimeEnvironment.getApplication()
        Shadows.shadowOf(app.packageManager).addActivityIfNotPresent(ComponentName(app, ComponentActivity::class.java))
    }

    @get:Rule
    val rule = createComposeRule()

    @Test
    fun conversationPaneHidesRemovedEchoedBubblesAfterRewindWhileKeepingUnEchoedDeliveredAndUnconfirmed() {
        val scope = TestScope(UnconfinedTestDispatcher())
        val controller = SpatialAppController(scope)
        val session = Session(
            machineId = "mac-ui",
            sessionId = "s-ui-rewind",
            title = "UI Rewind",
            status = "idle",
        )
        val earlierItem = Item(id = "u-0#0", seq = 1, role = "user", kind = "text", text = "Earlier kept prompt")
        val earlierReply = Item(id = "a-0#0", seq = 2, role = "assistant", kind = "text", text = "Earlier kept reply")
        val sentRequests = mutableListOf<MessageRequest>()
        val messageTransport = object : MessageTransport {
            override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
            override val supportsClientOps: Boolean = true
            override suspend fun send(request: MessageRequest): MessageTransportResult {
                sentRequests += request
                return MessageTransportResult.Accepted
            }
        }
        var currentResponse = ItemsResponse(
            items = listOf(earlierItem, earlierReply),
            history = "H1",
            fromSeq = 1,
            toSeq = 2,
            hasMore = false,
        )
        val chatTransport = object : ChatTransport {
            override suspend fun machines(): List<Machine> = emptyList()
            override suspend fun sessions(): List<Session> = listOf(session)
            override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = currentResponse
            override suspend fun interactions(): List<Interaction> = emptyList()
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
            override suspend fun fullItem(session: SessionKey, itemId: String): Item = earlierItem
            override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
        }

        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-ui-rewind", "gen-1"),
            transport = messageTransport,
            composer = null,
            sessions = listOf(session),
            chatTransport = chatTransport,
        )
        controller.retrySessionItems(session.key)
        val hubGen = controller.currentLifecycleGenForTest()

        rule.setContent {
            val state by controller.state.collectAsState()
            CompositionLocalProvider(LocalSpatialReduceMotion provides true) {
                ConversationPane(
                    session = session,
                    state = state,
                    composerPlaceholder = "Message",
                    onUpdateDraft = { _, _ -> },
                    onSendMessage = { _, _, _, _ -> },
                    onToggleToolGroup = {},
                )
            }
        }

        // Send a message and echo it in H1 alongside a second echoed item whose Delivered placeholder is
        // seeded (simulating stale state), plus an un-echoed Delivered send and an in-flight Processing send.
        controller.sendMessage(session.key, "Rewound echoed prompt", expectedHubGen = hubGen)
        val echoedCid = sentRequests.single().clientMessageId
        val echoedItem = Item(
            id = "u-1#0",
            seq = 3,
            role = "user",
            kind = "text",
            text = "Rewound echoed prompt",
            clientMsgId = echoedCid,
        )
        val seededRemovedItem = Item(
            id = "u-2#0",
            seq = 4,
            role = "user",
            kind = "text",
            text = "Removed seeded delivered",
            clientMsgId = "cid-seeded-removed",
        )
        currentResponse = ItemsResponse(
            items = listOf(earlierItem, earlierReply, echoedItem, seededRemovedItem),
            history = "H1",
            fromSeq = 1,
            toSeq = 4,
            hasMore = false,
        )
        controller.applyServerEventForTest(
            ItemsEvent(
                machineId = session.machineId,
                sessionId = session.sessionId,
                items = listOf(echoedItem, seededRemovedItem),
                backlog = false,
            ),
            expectedHubGen = hubGen,
        )
        assertTrue(controller.state.value.optimisticMessages[session.key].isNullOrEmpty())
        controller.setLiveStateForTest(hubGen) {
            it.copy(
                optimisticMessages = it.optimisticMessages + (
                    session.key to listOf(
                        OptimisticMessage("cid-seeded-removed", "Removed seeded delivered", OptimisticStatus.Delivered),
                        OptimisticMessage("cid-delayed-deliv", "Delayed un-echoed delivered", OptimisticStatus.Delivered),
                        OptimisticMessage("cid-inflight", "Still processing prompt", OptimisticStatus.Processing),
                    )
                    ),
            )
        }

        rule.waitForIdle()
        rule.onNodeWithText("Earlier kept prompt").assertIsDisplayed()
        rule.onAllNodesWithText("Rewound echoed prompt").assertCountEquals(1)
        rule.onAllNodesWithText("Removed seeded delivered").assertCountEquals(1)
        rule.onNodeWithText("Delayed un-echoed delivered").assertIsDisplayed()
        rule.onNodeWithText("Still processing prompt").assertIsDisplayed()

        // Authoritative rewind H1 -> H2 drops echoedItem and seededRemovedItem from server history:
        // neither removed message may reappear as a phantom bubble, while the un-echoed Delivered send
        // and in-flight Processing send both remain visible.
        controller.applyServerEventForTest(
            ItemsEvent(
                machineId = session.machineId,
                sessionId = session.sessionId,
                items = listOf(earlierItem, earlierReply),
                history = "H2",
                fromSeq = 1,
                toSeq = 2,
                backlog = true,
                fallback = false,
            ),
            expectedHubGen = hubGen,
        )

        rule.waitForIdle()
        rule.onNodeWithText("Earlier kept prompt").assertIsDisplayed()
        rule.onAllNodesWithText("Rewound echoed prompt").assertCountEquals(0)
        rule.onAllNodesWithText("Removed seeded delivered").assertCountEquals(0)
        rule.onNodeWithText("Delayed un-echoed delivered").assertIsDisplayed()
        rule.onNodeWithText("Still processing prompt").assertIsDisplayed()

        // Once the delayed send finally echoes in H2, it renders once and retires cleanly; a subsequent
        // rewind H2 -> H3 dropping it must leave zero phantom bubbles.
        val delayedEchoedItem = Item(
            id = "u-3#0",
            seq = 3,
            role = "user",
            kind = "text",
            text = "Delayed un-echoed delivered",
            clientMsgId = "cid-delayed-deliv",
        )
        controller.applyServerEventForTest(
            ItemsEvent(
                machineId = session.machineId,
                sessionId = session.sessionId,
                items = listOf(delayedEchoedItem),
                backlog = false,
            ),
            expectedHubGen = hubGen,
        )
        rule.waitForIdle()
        rule.onAllNodesWithText("Delayed un-echoed delivered").assertCountEquals(1)

        controller.applyServerEventForTest(
            ItemsEvent(
                machineId = session.machineId,
                sessionId = session.sessionId,
                items = listOf(earlierItem, earlierReply),
                history = "H3",
                fromSeq = 1,
                toSeq = 2,
                backlog = true,
                fallback = false,
            ),
            expectedHubGen = hubGen,
        )
        rule.waitForIdle()
        rule.onAllNodesWithText("Delayed un-echoed delivered").assertCountEquals(0)
        rule.onNodeWithText("Still processing prompt").assertIsDisplayed()
    }
}
