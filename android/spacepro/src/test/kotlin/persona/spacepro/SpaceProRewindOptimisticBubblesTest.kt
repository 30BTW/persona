package persona.spacepro

import java.util.Random
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.Interaction
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.Machine
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.Resolution
import persona.core.contracts.Session
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.ChatActionResult
import persona.core.contracts.api.ChatActions
import persona.core.contracts.api.ChatTransport
import persona.core.contracts.api.ItemsQuery
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.RewindRestore
import persona.core.contracts.api.RewindResult
import persona.core.contracts.api.RewindTarget
import persona.core.demo.DemoHub
import persona.spacepro.state.OptimisticMessage
import persona.spacepro.state.OptimisticStatus
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialTranscriptMutationNoticeKind
import persona.spacepro.state.SpatialTranscriptMutationsCoordinator
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.TranscriptRow
import persona.spacepro.state.collectRemovedEchoedClientIds
import persona.spacepro.state.projectTranscriptRows
import persona.spacepro.state.pruneDeliveredOptimisticMessages
import persona.spacepro.state.retireEchoedOptimisticMessages

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProRewindOptimisticBubblesTest {

    private fun testSession(
        sessionId: String = "s-rewind",
        status: String = "idle",
    ) = Session(
        machineId = "mac-1",
        sessionId = sessionId,
        title = "Rewind Test Session",
        agent = "claude",
        status = status,
        capabilities = SessionCapabilities(
            read = true,
            send = true,
            rewind = true,
            rewindCode = true,
            queueEdit = true,
            queueSendNow = true,
        ),
    )

    private fun fakeChatTransport(
        session: Session,
        itemsProvider: () -> ItemsResponse,
    ): ChatTransport = object : ChatTransport {
        override suspend fun machines(): List<Machine> = emptyList()
        override suspend fun sessions(): List<Session> = listOf(session)
        override suspend fun items(session: SessionKey, query: ItemsQuery): ItemsResponse = itemsProvider()
        override suspend fun interactions(): List<Interaction> = emptyList()
        override suspend fun resolve(id: String, resolution: Resolution) = Unit
        override suspend fun fullItem(session: SessionKey, itemId: String): Item =
            itemsProvider().items.first { it.id == itemId }
        override suspend fun image(session: SessionKey, itemId: String): ByteArray = ByteArray(0)
    }

    @Test
    fun pureHelpersRetireEchoedAndPruneOnlyRemovedDeliveredWithoutTouchingUnEchoedOrUnconfirmed() {
        val keyA = SessionKey("mac-1", "s-a")
        val keyB = SessionKey("mac-1", "s-b")
        val sending = OptimisticMessage("cid-sending", "sending", OptimisticStatus.Sending)
        val processing = OptimisticMessage("cid-proc", "processing", OptimisticStatus.Processing)
        val held = OptimisticMessage("cid-held", "held", OptimisticStatus.Held)
        val kept = OptimisticMessage("cid-kept", "kept", OptimisticStatus.Kept)
        val removedDelivered = OptimisticMessage("cid-deliv-removed", "removed delivered", OptimisticStatus.Delivered)
        val unEchoedDelivered = OptimisticMessage("cid-deliv-unechoed", "un-echoed delivered", OptimisticStatus.Delivered)
        val failed = OptimisticMessage("cid-fail", "failed", OptimisticStatus.Failed, error = "no_receipt")
        val otherDelivered = OptimisticMessage("cid-other", "other", OptimisticStatus.Delivered)

        // collectRemovedEchoedClientIds returns only canonical echoed IDs present in previousItems and absent in nextItems.
        val keptUserItem = Item(id = "u-kept#0", seq = 1, role = "user", kind = "text", text = "kept", clientMsgId = "cid-kept-echo")
        val removedUserItem = Item(id = "u-removed#0", seq = 2, role = "user", kind = "text", text = "removed", clientMsgId = "cid-deliv-removed")
        val removedAssistantItem = Item(id = "a-removed#0", seq = 3, role = "assistant", kind = "text", text = "assistant reply")
        assertEquals(emptySet<String>(), collectRemovedEchoedClientIds(emptyList(), listOf(keptUserItem)))
        assertEquals(
            setOf("cid-deliv-removed", "u-removed#0"),
            collectRemovedEchoedClientIds(
                previousItems = listOf(keptUserItem, removedUserItem, removedAssistantItem),
                nextItems = listOf(keptUserItem),
            ),
        )
        assertEquals(
            setOf("cid-kept-echo", "u-kept#0", "cid-deliv-removed", "u-removed#0"),
            collectRemovedEchoedClientIds(
                previousItems = listOf(keptUserItem, removedUserItem, removedAssistantItem),
                nextItems = emptyList(),
            ),
        )

        val initial = mapOf(
            keyA to listOf(sending, processing, held, kept, removedDelivered, unEchoedDelivered, failed),
            keyB to listOf(otherDelivered),
        )

        // No-op calls preserve reference identity.
        assertSame(initial, retireEchoedOptimisticMessages(initial, keyA, emptySet()))
        assertSame(initial, retireEchoedOptimisticMessages(initial, keyA, setOf("unknown")))
        assertSame(initial, pruneDeliveredOptimisticMessages(initial, keyA, emptySet()))
        assertSame(initial, pruneDeliveredOptimisticMessages(initial, keyA, setOf("unknown")))

        val afterRetire = retireEchoedOptimisticMessages(initial, keyA, setOf("cid-deliv-removed", "cid-proc"))
        assertEquals(listOf(sending, held, kept, unEchoedDelivered, failed), afterRetire[keyA])
        assertEquals(listOf(otherDelivered), afterRetire[keyB])

        // Retiring the last entry removes the session key from the map.
        val afterRetireB = retireEchoedOptimisticMessages(afterRetire, keyB, setOf("cid-other"))
        assertNull(afterRetireB[keyB])

        // Pruning Delivered drops ONLY Delivered entries whose ID was proven removed, keeping un-echoed Delivered,
        // all non-Delivered statuses (even if their ID is in the set), and other sessions intact.
        val afterPrune = pruneDeliveredOptimisticMessages(
            initial,
            keyA,
            setOf("cid-deliv-removed", "cid-sending", "cid-proc", "cid-held", "cid-kept", "cid-fail"),
        )
        assertEquals(listOf(sending, processing, held, kept, unEchoedDelivered, failed), afterPrune[keyA])
        assertEquals(listOf(otherDelivered), afterPrune[keyB])
        assertSame(afterPrune, pruneDeliveredOptimisticMessages(afterPrune, keyA, setOf("cid-deliv-removed")))

        val afterPruneB = pruneDeliveredOptimisticMessages(afterPrune, keyB, setOf("cid-other"))
        assertNull(afterPruneB[keyB])
    }

    @Test
    fun confirmedEchoedBubbleRetiresPreservesAntiResendAndDoesNotReappearAfterSessionRewind() = runTest {
        val scope = TestScope(StandardTestDispatcher(testScheduler))
        val controller = SpatialAppController(scope)
        val session = testSession()
        val otherSession = testSession(sessionId = "s-other")
        val earlierItem = Item(id = "u-0#0", seq = 1, role = "user", kind = "text", text = "Earlier turn")
        val earlierReply = Item(id = "a-0#0", seq = 2, role = "assistant", kind = "text", text = "Earlier reply")

        val sendGate = CompletableDeferred<MessageTransportResult>()
        val sentRequests = mutableListOf<MessageRequest>()
        val messageTransport = object : MessageTransport {
            override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
            override val supportsClientOps: Boolean = true
            override suspend fun send(request: MessageRequest): MessageTransportResult {
                sentRequests += request
                return sendGate.await()
            }
        }

        var currentResponse = ItemsResponse(
            items = listOf(earlierItem, earlierReply),
            history = "H1",
            fromSeq = 1,
            toSeq = 2,
            hasMore = false,
        )
        val chatTransport = fakeChatTransport(session) { currentResponse }
        var rewindCalls = 0
        controller.chatActionsOverrideForTest = object : ChatActions {
            override suspend fun isMuted(session: Session) = false
            override suspend fun execute(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun verify(session: Session, action: ChatAction) = ChatActionResult.Done
            override suspend fun rewind(session: Session, target: RewindTarget, restore: RewindRestore): RewindResult {
                rewindCalls++
                currentResponse = ItemsResponse(
                    items = listOf(earlierItem, earlierReply),
                    history = "H2",
                    fromSeq = 1,
                    toSeq = 2,
                    hasMore = false,
                )
                return RewindResult(prompt = target.prompt, restore = restore.wire)
            }
        }

        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-rewind", "gen-1"),
            transport = messageTransport,
            composer = null,
            sessions = listOf(session, otherSession),
            chatTransport = chatTransport,
        )
        controller.retrySessionItems(session.key)
        scope.advanceUntilIdle()
        val hubGen = controller.currentLifecycleGenForTest()

        // Seed an unconfirmed Failed entry + another session's Delivered bubble to confirm isolation
        // (Rewind.eligibility allows rewind when only Failed entries exist locally, and blocks in-flight/queued ones).
        val unconfirmedFailed = OptimisticMessage("cid-fail", "Failed draft", OptimisticStatus.Failed, error = "no_receipt")
        val otherDelivered = OptimisticMessage("cid-other-deliv", "Other session msg", OptimisticStatus.Delivered)
        controller.setLiveStateForTest(hubGen) {
            it.copy(
                optimisticMessages = mapOf(
                    session.key to listOf(unconfirmedFailed),
                    otherSession.key to listOf(otherDelivered),
                ),
            )
        }

        // Send a new user message; keep HTTP transport pending while the server echoes it first!
        controller.sendMessage(session.key, "Rewound user turn", expectedHubGen = hubGen)
        scope.runCurrent()
        assertEquals(1, sentRequests.size)
        val echoedCid = sentRequests.single().clientMessageId

        val echoedUserItem = Item(
            id = "u-1#0",
            seq = 3,
            role = "user",
            kind = "text",
            text = "Rewound user turn",
            clientMsgId = echoedCid,
        )
        val echoedReplyItem = Item(
            id = "a-1#0",
            seq = 4,
            role = "assistant",
            kind = "text",
            text = "Rewound assistant turn",
        )
        currentResponse = ItemsResponse(
            items = listOf(earlierItem, earlierReply, echoedUserItem, echoedReplyItem),
            history = "H1",
            fromSeq = 1,
            toSeq = 4,
            hasMore = false,
        )

        // Authoritative echo retires the confirmed optimistic placeholder immediately.
        controller.applyServerEventForTest(
            ItemsEvent(
                machineId = session.machineId,
                sessionId = session.sessionId,
                items = listOf(echoedUserItem, echoedReplyItem),
                backlog = false,
            ),
            expectedHubGen = hubGen,
        )
        assertNull(
            "Confirmed-echoed placeholder must retire from optimisticMessages",
            controller.state.value.optimisticMessages[session.key]?.firstOrNull { it.clientMessageId == echoedCid },
        )

        // Late NoReceipt from the in-flight HTTP call MUST respect anti-resend (deliveredClientIdsBySession):
        // never restore draft, never record retryOpId, never resurrect optimistic bubble.
        sendGate.complete(MessageTransportResult.NoReceipt)
        scope.advanceUntilIdle()
        assertEquals("", controller.state.value.drafts[session.key].orEmpty())
        assertEquals(0, controller.retryOpIdCountForTest())
        assertNull(controller.state.value.optimisticMessages[session.key]?.firstOrNull { it.clientMessageId == echoedCid })

        // Rewind to before echoedUserItem (H1 -> H2).
        val rewindRow = TranscriptRow.MessageRow(
            stableId = echoedUserItem.id,
            itemId = echoedUserItem.id,
            isUser = true,
            text = "Rewound user turn",
        )
        controller.rewindSessionToMessage(session.key, rewindRow, RewindRestore.Conversation, expectedHubGen = hubGen)
        scope.advanceUntilIdle()

        assertEquals(1, rewindCalls)
        assertEquals("H2", controller.state.value.itemsLoadBySession[session.key]?.historyToken)
        val rowsAfterRewind = projectTranscriptRows(
            items = controller.state.value.itemsBySession[session.key].orEmpty(),
            optimistic = controller.state.value.optimisticMessages[session.key].orEmpty(),
        )
        assertFalse(
            "Rewound message must NOT reappear as a phantom optimistic bubble",
            rowsAfterRewind.any { it is TranscriptRow.MessageRow && it.text == "Rewound user turn" },
        )
        assertEquals(
            listOf(unconfirmedFailed),
            controller.state.value.optimisticMessages[session.key],
        )
        assertEquals(listOf(otherDelivered), controller.state.value.optimisticMessages[otherSession.key])

        // Late send-state receipts for the retired/rewound clientMessageId must never resurrect it.
        for (stateName in listOf("delivered", "processing", "kept", "failed")) {
            controller.applyServerEventForTest(
                MessageSendStateEvent(session.machineId, session.sessionId, echoedCid, stateName, "2026-12-30T00:00:00Z"),
                expectedHubGen = hubGen,
            )
        }
        assertNull(controller.state.value.optimisticMessages[session.key]?.firstOrNull { it.clientMessageId == echoedCid })
    }

    @Test
    fun epochReplacementPrunesOnlyRemovedEchoedDeliveredWhilePreservingUnEchoedDeliveredAndUnconfirmed() = runTest {
        val scope = TestScope(StandardTestDispatcher(testScheduler))
        val controller = SpatialAppController(scope)
        val session = testSession()
        val initialItem = Item(id = "u-0#0", seq = 1, role = "user", kind = "text", text = "Keep me")
        val rewoundH1Item = Item(
            id = "u-1#0",
            seq = 2,
            role = "user",
            kind = "text",
            text = "Echoed then rewound in H1",
            clientMsgId = "cid-removed-h1",
        )
        var tailResponse = ItemsResponse(
            items = listOf(initialItem, rewoundH1Item),
            history = "H1",
            fromSeq = 1,
            toSeq = 2,
            hasMore = false,
        )
        val chatTransport = fakeChatTransport(session) { tailResponse }
        val noOpSend = object : MessageTransport {
            override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
            override val supportsClientOps: Boolean = true
            override suspend fun send(request: MessageRequest) = MessageTransportResult.Accepted
        }

        controller.installLiveTransportsForTest(
            hubScope = HubScope("hub-epoch", "gen-1"),
            transport = noOpSend,
            composer = null,
            sessions = listOf(session),
            chatTransport = chatTransport,
        )
        controller.retrySessionItems(session.key)
        scope.advanceUntilIdle()
        val hubGen = controller.currentLifecycleGenForTest()

        // Seed BOTH a previously-echoed Delivered entry (matching rewoundH1Item in H1) AND an un-echoed
        // Delivered entry (accepted by hub but not yet present in H1 items, e.g., delayed-echo send).
        val removedEchoedDelivered = OptimisticMessage("cid-removed-h1", "Echoed then rewound in H1", OptimisticStatus.Delivered)
        val unEchoedDelivered = OptimisticMessage("cid-unechoed-deliv", "Accepted but not echoed yet", OptimisticStatus.Delivered)
        val sending = OptimisticMessage("cid-sending", "Brand new sending", OptimisticStatus.Sending)
        val processing = OptimisticMessage("cid-proc", "In-flight processing", OptimisticStatus.Processing)
        val held = OptimisticMessage("cid-held", "Held bubble", OptimisticStatus.Held)
        val kept = OptimisticMessage("cid-kept", "Kept bubble", OptimisticStatus.Kept)
        val failed = OptimisticMessage("cid-failed", "Failed bubble", OptimisticStatus.Failed, error = "no_receipt")
        controller.setLiveStateForTest(hubGen) {
            it.copy(
                optimisticMessages = mapOf(
                    session.key to listOf(removedEchoedDelivered, unEchoedDelivered, sending, processing, held, kept, failed),
                ),
            )
        }

        // 1. Normal incremental live item (unrelated) MUST NOT prune un-echoed Delivered bubble.
        controller.applyServerEventForTest(
            ItemsEvent(
                machineId = session.machineId,
                sessionId = session.sessionId,
                items = listOf(Item(id = "a-0#0", seq = 3, role = "assistant", kind = "text", text = "Incremental reply")),
                backlog = false,
            ),
            expectedHubGen = hubGen,
        )
        assertTrue(controller.state.value.optimisticMessages[session.key].orEmpty().any { it.clientMessageId == "cid-unechoed-deliv" })

        // 2. Same-epoch HTTP reload MUST NOT prune un-echoed Delivered bubble (while echoed H1 item retires via reconcile).
        controller.retrySessionItems(session.key, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertTrue(controller.state.value.optimisticMessages[session.key].orEmpty().any { it.clientMessageId == "cid-unechoed-deliv" })

        // Re-seed removedEchoedDelivered alongside H1 items to test fallback vs authoritative H1 -> H2 pruning directly.
        controller.setLiveStateForTest(hubGen) {
            it.copy(
                optimisticMessages = mapOf(
                    session.key to listOf(removedEchoedDelivered, unEchoedDelivered, sending, processing, held, kept, failed),
                ),
            )
        }

        // 3. Degraded fallback response carrying a different history token MUST NOT prune either Delivered bubble.
        tailResponse = ItemsResponse(
            items = listOf(initialItem),
            history = "H2",
            fromSeq = 1,
            toSeq = 1,
            hasMore = false,
            fallback = true,
        )
        controller.retrySessionItems(session.key, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertTrue(controller.state.value.optimisticMessages[session.key].orEmpty().any { it.clientMessageId == "cid-removed-h1" })
        assertTrue(controller.state.value.optimisticMessages[session.key].orEmpty().any { it.clientMessageId == "cid-unechoed-deliv" })

        // 4. Authoritative HTTP tail load with epoch change (H1 -> H2) dropping rewoundH1Item prunes ONLY
        // removedEchoedDelivered while preserving unEchoedDelivered and all unconfirmed entries.
        val rewoundH2Item = Item(
            id = "u-2#0",
            seq = 2,
            role = "user",
            kind = "text",
            text = "Echoed then rewound in H2",
            clientMsgId = "cid-removed-h2",
        )
        tailResponse = ItemsResponse(
            items = listOf(initialItem, rewoundH2Item),
            history = "H2",
            fromSeq = 1,
            toSeq = 2,
            hasMore = false,
            fallback = false,
        )
        controller.retrySessionItems(session.key, expectedHubGen = hubGen)
        scope.advanceUntilIdle()
        assertEquals("H2", controller.state.value.itemsLoadBySession[session.key]?.historyToken)
        assertEquals(
            listOf(unEchoedDelivered, sending, processing, held, kept, failed),
            controller.state.value.optimisticMessages[session.key],
        )

        // 5. Authoritative WebSocket backlog replacement (H2 -> H3, even with empty items) prunes only the
        // Delivered bubble proven removed from H2 while STILL preserving unEchoedDelivered and unconfirmed entries.
        val removedEchoedDelivered2 = OptimisticMessage("cid-removed-h2", "Echoed then rewound in H2", OptimisticStatus.Delivered)
        controller.setLiveStateForTest(hubGen) {
            it.copy(
                optimisticMessages = mapOf(
                    session.key to listOf(removedEchoedDelivered2, unEchoedDelivered, processing, held, failed),
                ),
            )
        }
        controller.applyServerEventForTest(
            ItemsEvent(
                machineId = session.machineId,
                sessionId = session.sessionId,
                items = emptyList(),
                history = "H3",
                backlog = true,
                fallback = false,
            ),
            expectedHubGen = hubGen,
        )
        assertEquals("H3", controller.state.value.itemsLoadBySession[session.key]?.historyToken)
        assertEquals(
            listOf(unEchoedDelivered, processing, held, failed),
            controller.state.value.optimisticMessages[session.key],
        )

        // 6. Once the delayed unEchoedDelivered finally echoes in H3, normal echo reconciliation retires it cleanly.
        controller.applyServerEventForTest(
            ItemsEvent(
                machineId = session.machineId,
                sessionId = session.sessionId,
                items = listOf(
                    Item(
                        id = "u-3#0",
                        seq = 1,
                        role = "user",
                        kind = "text",
                        text = "Accepted but not echoed yet",
                        clientMsgId = "cid-unechoed-deliv",
                    ),
                ),
                backlog = false,
            ),
            expectedHubGen = hubGen,
        )
        assertEquals(
            listOf(processing, held, failed),
            controller.state.value.optimisticMessages[session.key],
        )
    }

    @Test
    fun demoRewindAndDemoInPlaceEditPruneOnlyRemovedDeliveredWhilePreservingUnEchoedAndUnconfirmed() = runTest {
        val scope = TestScope(StandardTestDispatcher(testScheduler))
        val demoHub = DemoHub(
            asset = """{"machines":[],"sessions":[],"items":{},"interactions":[],"assistant":{"main":""}}""",
            parentScope = scope,
        )
        try {
            val session = testSession(sessionId = "s-demo")
            val otherSession = testSession(sessionId = "s-demo-other")
            val item1 = Item(id = "u-1#0", seq = 1, role = "user", kind = "text", text = "First prompt", clientMsgId = "cid-demo-deliv-edit")
            val item2 = Item(id = "a-1#0", seq = 2, role = "assistant", kind = "text", text = "First reply")
            val item3 = Item(id = "u-2#0", seq = 3, role = "user", kind = "text", text = "Second prompt", clientMsgId = "cid-demo-deliv")
            val item4 = Item(id = "a-2#0", seq = 4, role = "assistant", kind = "text", text = "Second reply")

            val removedDelivered = OptimisticMessage("cid-demo-deliv", "Second prompt", OptimisticStatus.Delivered)
            val unEchoedDelivered = OptimisticMessage("cid-demo-unechoed", "Un-echoed demo delivered", OptimisticStatus.Delivered)
            val failed = OptimisticMessage("cid-demo-failed", "Failed demo note", OptimisticStatus.Failed, error = "no_receipt")
            val otherDelivered = OptimisticMessage("cid-other", "Other demo delivered", OptimisticStatus.Delivered)

            val state = MutableStateFlow(
                SpatialUiState(
                    sessions = listOf(session, otherSession),
                    itemsBySession = mapOf(session.key to listOf(item1, item2, item3, item4)),
                    optimisticMessages = mapOf(
                        session.key to listOf(removedDelivered, unEchoedDelivered, failed),
                        otherSession.key to listOf(otherDelivered),
                    ),
                ),
            )
            val demoItems = mutableMapOf(session.key to mutableListOf(item1, item2, item3, item4))
            val coordinator = SpatialTranscriptMutationsCoordinator(
                hubStorageLock = Any(),
                state = state,
                defaultScope = scope,
                currentGenLocked = { 1L },
                activeScopeLocked = { scope },
                activeLiveConnectionLocked = { null },
                activeDemoHubLocked = { demoHub },
                onRefreshSessionsAndItems = { _, _ -> },
                onOpenForkedSession = { _, _ -> },
                demoSyntheticItems = demoItems,
            )

            // 1. Demo rewind to before item3 prunes removedDelivered and preserves unEchoedDelivered + failed + other session.
            val row3 = TranscriptRow.MessageRow(stableId = item3.id, itemId = item3.id, isUser = true, text = "Second prompt")
            coordinator.rewindToMessage(session.key, row3, RewindRestore.Conversation, expectedHubGen = 1L)
            scope.advanceUntilIdle()
            assertEquals(SpatialTranscriptMutationNoticeKind.Rewound, state.value.transcriptMutationsBySession[session.key]?.feedbackKind)
            assertEquals(listOf(item1, item2), state.value.itemsBySession[session.key])
            assertEquals(listOf(unEchoedDelivered, failed), state.value.optimisticMessages[session.key])
            assertEquals(listOf(otherDelivered), state.value.optimisticMessages[otherSession.key])
            val rowsAfterDemoRewind = projectTranscriptRows(
                items = state.value.itemsBySession[session.key].orEmpty(),
                optimistic = state.value.optimisticMessages[session.key].orEmpty(),
            )
            assertFalse(rowsAfterDemoRewind.any { it is TranscriptRow.MessageRow && it.text == "Second prompt" })
            assertTrue(rowsAfterDemoRewind.any { it is TranscriptRow.MessageRow && it.text == "Un-echoed demo delivered" })

            // 2. Demo in-place edit on item1 prunes only the Delivered entry matching removed item1 while
            // preserving unEchoedDelivered and failed entries.
            val removedDeliveredEdit = OptimisticMessage("cid-demo-deliv-edit", "First prompt", OptimisticStatus.Delivered)
            state.value = state.value.copy(
                optimisticMessages = state.value.optimisticMessages + (
                    session.key to listOf(removedDeliveredEdit, unEchoedDelivered, failed)
                ),
            )
            val row1 = TranscriptRow.MessageRow(stableId = item1.id, itemId = item1.id, isUser = true, text = "First prompt")
            coordinator.editMessageInPlace(session.key, row1, "Edited first prompt", expectedHubGen = 1L)
            scope.advanceUntilIdle()
            assertEquals(SpatialTranscriptMutationNoticeKind.EditedMessage, state.value.transcriptMutationsBySession[session.key]?.feedbackKind)
            assertEquals(listOf(unEchoedDelivered, failed), state.value.optimisticMessages[session.key])
            assertTrue(state.value.itemsBySession[session.key].orEmpty().any { it.text == "Edited first prompt" })
        } finally {
            demoHub.close()
        }
    }

    @Test
    fun boundedPropertyTest_rewindEchoAndSendStateInterleavingsMaintainNoPhantomBubbleInvariants() = runTest {
        val rng = Random(49293L)
        val states = listOf("processing", "kept", "delivered", "failed", "unknown")

        repeat(40) { trial ->
            val scope = TestScope(StandardTestDispatcher(testScheduler))
            val controller = SpatialAppController(scope)
            val session = testSession(sessionId = "s-prop-$trial")
            var epochNum = 1
            var seqCounter = 0
            val serverHistory = mutableListOf<Item>()
            var nextFallback = false

            val pendingGates = linkedMapOf<String, CompletableDeferred<MessageTransportResult>>()
            val chatTransport = fakeChatTransport(session) {
                ItemsResponse(
                    items = serverHistory.toList(),
                    history = "H$epochNum",
                    fromSeq = serverHistory.firstOrNull()?.seq,
                    toSeq = serverHistory.lastOrNull()?.seq,
                    hasMore = false,
                    fallback = nextFallback,
                )
            }
            val msgTransport = object : MessageTransport {
                override val readyToSend: StateFlow<Boolean> = MutableStateFlow(true)
                override val supportsClientOps: Boolean = true
                override suspend fun send(request: MessageRequest): MessageTransportResult {
                    val gate = CompletableDeferred<MessageTransportResult>()
                    pendingGates[request.clientMessageId] = gate
                    return gate.await()
                }
            }

            controller.installLiveTransportsForTest(
                hubScope = HubScope("hub-prop-$trial", "gen-1"),
                transport = msgTransport,
                composer = null,
                sessions = listOf(session),
                chatTransport = chatTransport,
            )
            controller.retrySessionItems(session.key)
            scope.advanceUntilIdle()
            val hubGen = controller.currentLifecycleGenForTest()

            val allSentIds = mutableListOf<String>()
            val confirmedEchoedIds = linkedSetOf<String>()
            val unEchoedExpected = linkedSetOf<String>()
            var msgCounter = 0

            fun assertInvariants(stepLabel: String) {
                val ui = controller.state.value
                val optList = ui.optimisticMessages[session.key].orEmpty()
                val items = ui.itemsBySession[session.key].orEmpty()
                val rows = projectTranscriptRows(items, optList)

                // Invariant 1: No confirmed-echoed id ever remains in optimisticMessages or renders as an optimistic row.
                for (cid in confirmedEchoedIds) {
                    assertFalse(
                        "trial=$trial $stepLabel: confirmed-echoed $cid must not remain in optimisticMessages",
                        optList.any { it.clientMessageId == cid },
                    )
                    assertFalse(
                        "trial=$trial $stepLabel: confirmed-echoed $cid must not render as optimistic row",
                        rows.any { it is TranscriptRow.MessageRow && it.stableId == "opt-$cid" },
                    )
                }

                // Invariant 2: No duplicate bubbles (no item both authoritative and optimistic).
                val echoedInCurrent = items.mapNotNull { it.clientMsgId?.takeIf(String::isNotBlank) }.toSet()
                for (row in rows) {
                    if (row is TranscriptRow.MessageRow && row.optimisticStatus != null) {
                        val cid = row.stableId.removePrefix("opt-")
                        assertFalse(
                            "trial=$trial $stepLabel: duplicate bubble for $cid",
                            cid in echoedInCurrent,
                        )
                    }
                }

                // Invariant 3: Every un-echoed sent message (including Delivered sends awaiting delayed echo)
                // remains visible in optimisticMessages across unrelated history rewrites until echoed.
                for (cid in unEchoedExpected) {
                    assertTrue(
                        "trial=$trial $stepLabel: un-echoed $cid must be preserved",
                        optList.any { it.clientMessageId == cid },
                    )
                }
            }

            repeat(25) { step ->
                when (rng.nextInt(7)) {
                    0 -> {
                        // Send a new message (withComposer = false so drafts never block independent messages).
                        val text = "msg-$trial-${++msgCounter}"
                        controller.submitMessage(session.key, text, withComposer = false)
                        scope.runCurrent()
                        val newest = controller.state.value.optimisticMessages[session.key]?.lastOrNull()
                        if (newest != null && newest.clientMessageId !in allSentIds) {
                            allSentIds += newest.clientMessageId
                            unEchoedExpected += newest.clientMessageId
                        }
                        assertInvariants("step=$step send")
                    }
                    1 -> {
                        // Apply a random MessageSendStateEvent for an existing clientMessageId.
                        if (allSentIds.isNotEmpty()) {
                            val cid = allSentIds[rng.nextInt(allSentIds.size)]
                            val st = states[rng.nextInt(states.size)]
                            controller.applyServerEventForTest(
                                MessageSendStateEvent(session.machineId, session.sessionId, cid, st, "2026-12-30T00:00:00Z"),
                                expectedHubGen = hubGen,
                            )
                            assertInvariants("step=$step sendState($st)")
                        }
                    }
                    2 -> {
                        // Complete an in-flight HTTP send with a random transport outcome.
                        if (pendingGates.isNotEmpty()) {
                            val cid = pendingGates.keys.elementAt(rng.nextInt(pendingGates.size))
                            val gate = pendingGates.remove(cid)!!
                            val outcome = when (rng.nextInt(5)) {
                                0 -> MessageTransportResult.Accepted
                                1 -> MessageTransportResult.Kept
                                2 -> MessageTransportResult.Held
                                3 -> MessageTransportResult.NoReceipt
                                else -> MessageTransportResult.NotSent
                            }
                            gate.complete(outcome)
                            scope.advanceUntilIdle()
                            // Clear any restored draft so subsequent sends stay independent.
                            controller.updateDraft(session.key, "")
                            assertInvariants("step=$step httpComplete($outcome)")
                        }
                    }
                    3 -> {
                        // Echo a previously sent message in the live stream.
                        val candidates = allSentIds.filter { it !in confirmedEchoedIds }
                        if (candidates.isNotEmpty()) {
                            val cid = candidates[rng.nextInt(candidates.size)]
                            val item = Item(
                                id = "srv-$epochNum-${++seqCounter}#0",
                                seq = seqCounter,
                                role = "user",
                                kind = "text",
                                text = "echo-$cid",
                                clientMsgId = cid,
                            )
                            serverHistory += item
                            confirmedEchoedIds += cid
                            unEchoedExpected.remove(cid)
                            controller.applyServerEventForTest(
                                ItemsEvent(
                                    machineId = session.machineId,
                                    sessionId = session.sessionId,
                                    items = listOf(item),
                                    backlog = false,
                                ),
                                expectedHubGen = hubGen,
                            )
                            assertInvariants("step=$step liveEcho")
                        }
                    }
                    4 -> {
                        // Same-epoch HTTP reload (must not prune un-echoed Delivered or unconfirmed).
                        nextFallback = false
                        controller.retrySessionItems(session.key, expectedHubGen = hubGen)
                        scope.advanceUntilIdle()
                        assertInvariants("step=$step sameEpochReload")
                    }
                    5 -> {
                        // Degraded fallback response (must not prune anything).
                        nextFallback = true
                        controller.retrySessionItems(session.key, expectedHubGen = hubGen)
                        scope.advanceUntilIdle()
                        nextFallback = false
                        assertInvariants("step=$step fallbackReload")
                    }
                    else -> {
                        // Authoritative session rewind to a new history epoch (Hk -> H(k+1)) via either HTTP or WS backlog!
                        val previousTailItem = serverHistory.lastOrNull()
                        val previousTailCid = previousTailItem?.clientMsgId?.takeIf(String::isNotBlank)
                        if (previousTailCid != null && rng.nextBoolean()) {
                            // Exercise belt-and-suspenders pruning of a stale echoed Delivered entry present in itemsBySession.
                            controller.setLiveStateForTest(hubGen) { cur ->
                                val curOpt = cur.optimisticMessages[session.key].orEmpty()
                                if (curOpt.any { it.clientMessageId == previousTailCid }) cur
                                else cur.copy(
                                    optimisticMessages = cur.optimisticMessages + (
                                        session.key to (
                                            curOpt + OptimisticMessage(previousTailCid, "seeded-echoed", OptimisticStatus.Delivered)
                                            )
                                        ),
                                )
                            }
                        }
                        epochNum++
                        val keepCount = if (serverHistory.isEmpty()) 0 else rng.nextInt(serverHistory.size + 1)
                        val rewound = serverHistory.take(keepCount)
                        serverHistory.clear()
                        serverHistory.addAll(rewound)
                        nextFallback = false
                        if (rng.nextBoolean()) {
                            controller.retrySessionItems(session.key, expectedHubGen = hubGen)
                            scope.advanceUntilIdle()
                        } else {
                            controller.applyServerEventForTest(
                                ItemsEvent(
                                    machineId = session.machineId,
                                    sessionId = session.sessionId,
                                    items = serverHistory.toList(),
                                    history = "H$epochNum",
                                    fromSeq = serverHistory.firstOrNull()?.seq,
                                    toSeq = serverHistory.lastOrNull()?.seq,
                                    backlog = true,
                                    fallback = false,
                                ),
                                expectedHubGen = hubGen,
                            )
                        }
                        assertInvariants("step=$step rewind(H$epochNum)")
                    }
                }
            }
            // Release any pending gates cleanly.
            pendingGates.values.forEach { it.complete(MessageTransportResult.Accepted) }
            scope.advanceUntilIdle()
        }
    }
}
