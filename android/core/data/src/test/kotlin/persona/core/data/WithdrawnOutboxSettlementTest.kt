package persona.core.data

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Hello
import persona.core.contracts.HubScope
import persona.core.contracts.Item
import persona.core.contracts.MessageSendStateEvent
import persona.core.contracts.Session
import persona.core.contracts.SessionKey
import persona.core.contracts.TurnDuration
import persona.core.contracts.api.MessageRequest
import persona.core.contracts.api.MessageTransport
import persona.core.contracts.api.MessageTransportResult
import persona.core.contracts.api.SocketHello
import java.time.Instant

@OptIn(ExperimentalCoroutinesApi::class)
class WithdrawnOutboxSettlementTest {
    private val key = SessionKey("computer", "chat")
    private val at = Instant.parse("2026-12-13T10:00:00Z")
    private val idleRow = Session(key.machineId, key.sessionId, status = "idle", state = "idle")

    @Test fun withdrawnItemSettlesSendingOutboxAndClosesReceiptWithoutFailedBubble() = runTest {
        val connection = FakeConnection().apply {
            lastHello = Hello(hubId = "hub", features = listOf("message_send_state"), messageSendState = 1)
            currentHello.value = SocketHello(1, lastHello!!)
        }
        val sessions = MutableStateFlow(listOf(idleRow))
        val http = CompletableDeferred<MessageTransportResult>()
        val transport = object : MessageTransport {
            override val readyToSend = MutableStateFlow(true)
            override val supportsClientOps = true
            override suspend fun send(request: MessageRequest) = http.await()
        }
        val store = MemoryOutboxStore()
        val sender = OutboxMessageSender(HubScope("hub", "gen"), store, transport, backgroundScope) { at.toEpochMilli() }
        sender.connectSendReceipts(connection, sessions)

        sender.send(key, "Interrupt me before reply", "msg-withdrawn-1")
        runCurrent()
        connection.events.emit(
            MessageSendStateEvent(key.machineId, key.sessionId, "msg-withdrawn-1", "processing", at.toString(), socketGeneration = 1),
        )
        runCurrent()
        assertEquals(OutboxState.Sending, store.state("msg-withdrawn-1"))
        assertTrue(sender.sendReceipts.value.any { it.clientMessageId == "msg-withdrawn-1" && it.processing })

        // Withdrawn transcript item arrives with matching client_msg_id (even uppercase UUID casing).
        sender.observeTranscript(
            key,
            listOf(
                Item(
                    id = "u1#0",
                    seq = 1,
                    role = "user",
                    kind = "text",
                    text = "Interrupt me before reply",
                    clientMsgId = "MSG-WITHDRAWN-1",
                    withdrawn = true,
                    ts = at.toString(),
                ),
            ),
        )
        runCurrent()

        // Outbox settled to Shown (not Sending, not Refused) and receipt closed immediately.
        assertEquals(OutboxState.Shown, store.state("msg-withdrawn-1"))
        assertTrue(sender.outbox.value.isEmpty())
        assertTrue(sender.sendReceipts.value.isEmpty())

        // Even if the in-flight HTTP call later returns a failure and a late socket receipt arrives,
        // no failed bubble or processing receipt may resurrect.
        http.complete(MessageTransportResult.HubError(code = "internal", delivered = "none", error = "boom"))
        connection.events.emit(
            MessageSendStateEvent(key.machineId, key.sessionId, "msg-withdrawn-1", "failed", at.plusSeconds(1).toString(), socketGeneration = 1),
        )
        runCurrent()
        assertEquals(OutboxState.Shown, store.state("msg-withdrawn-1"))
        assertTrue(sender.outbox.value.isEmpty())
        assertTrue(sender.sendReceipts.value.isEmpty())
        sender.close()
    }

    @Test fun withdrawnItemSettlesQueuedOrRefusedEntryWithSameClientMsgId() = runTest {
        val transport = object : MessageTransport {
            override val readyToSend = MutableStateFlow(false)
            override val supportsClientOps = true
            override suspend fun send(request: MessageRequest) = MessageTransportResult.NotSent
        }
        val store = MemoryOutboxStore()
        val sender = OutboxMessageSender(HubScope("hub", "gen"), store, transport, backgroundScope) { at.toEpochMilli() }
        sender.send(key, "Queued send", "msg-queued-w")
        runCurrent()
        assertEquals(1, sender.outbox.value.size)

        sender.observeTranscript(
            key,
            listOf(
                Item(
                    id = "u2#0",
                    seq = 2,
                    role = "user",
                    kind = "text",
                    text = "Queued send",
                    clientMsgId = "msg-queued-w",
                    withdrawn = true,
                    ts = at.toString(),
                ),
            ),
        )
        runCurrent()
        assertEquals(OutboxState.Shown, store.state("msg-queued-w"))
        assertTrue(sender.outbox.value.isEmpty())
        sender.close()
    }

    @Test fun withdrawnItemDoesNotStartRecordedTurn() {
        val withdrawnUser = Item("u1#0", 1, role = "user", kind = "text", text = "Withdrawn", withdrawn = true)
        assertFalse(withdrawnUser.startsRecordedTurn)
        val duration = Item(
            id = "d1",
            seq = 2,
            role = "system",
            kind = "turn_duration",
            turnDuration = TurnDuration(durationMs = 5_000L, source = "claude_turn_duration", parentUuid = "u1"),
        )
        assertTrue(recordedTurnDurations(listOf(withdrawnUser, duration)).isEmpty())
    }
}
