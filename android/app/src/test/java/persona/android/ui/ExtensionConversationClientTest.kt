package persona.android.ui

import java.io.IOException
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.*
import org.junit.Test
import persona.android.ui.ExtensionConversationBinding as Binding
import persona.android.ui.ExtensionConversationFeedbackMessage as Notice
import persona.core.contracts.JsonCodec
import persona.core.contracts.Session
import persona.core.contracts.api.ExtensionConversationOrigin
import persona.core.contracts.api.RequestManager
import persona.core.contracts.generated.ExtensionConversationIntent
import persona.core.contracts.generated.ExtensionConversationScopeID
import persona.core.contracts.generated.ExtensionWorkspaceObjectRef
import persona.core.contracts.generated.ExtensionWorkspacePresentation
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.feature.settings.ExtensionConversationPage.ScopedVisit
import persona.feature.settings.ExtensionConversationPage.TurnTarget

@OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
class ExtensionConversationClientTest {
    private class Visit : ScopedVisit {
        override val origin = ExtensionConversationOrigin("owner", "manager", "notes", "home")
        override val intent = ExtensionConversationIntent(
            ExtensionConversationScopeID("item"), ExtensionWorkspaceObjectRef("obj_1234"),
            presentation = ExtensionWorkspacePresentation.Panel,
        )
        override var draft = "  my notes  "
        override var turnTarget: TurnTarget? = null
        override var pendingTurn: String? = null
        var current = true
        override fun isCurrent() = current
        override fun dismiss() { current = false }
        override fun revoke() { current = false; draft = ""; pendingTurn = null }
        override fun confirmTurn() { draft = ""; pendingTurn = null }
        override suspend fun openBoundSession() = false
    }

    private val visit = Visit()
    private val calls = mutableListOf<String>()
    private var row = Session("m", "s", assistant = true, manager = "manager")
    private val active = """{"status":"active","revision":9,"conversation":{"mid":"m","sid":"s"}}"""
    private val unbound = """{"status":"unbound","revision":0,"start_available":true}"""
    private val invalid = """{"status":"invalidated","revision":7,"start_available":true}"""
    private val answers = ArrayDeque<Any>()
    private val client = ExtensionConversationClient(null, "manager", { _, _ -> row }, ::request)

    private suspend fun request(path: String, body: JsonObject?): JsonObject {
        assertEquals("manager", currentCoroutineContext()[RequestManager]?.id)
        val name = if (body == null) "receipt" else path.substringAfterLast('/')
        calls.add(name)
        val id = visit.pendingTurn
        if (body == null) {
            assertNotNull(id)
            assertEquals("/api/v1/assistant/turns/$id", path)
        } else {
            assertEquals("/api/v1/extensions/notes/-/ui/home/conversation/$name", path)
            val intent = body.getValue("intent").jsonObject
            assertEquals(setOf("scope", "object_ref", "presentation"), intent.keys)
            assertEquals("panel", intent.getValue("presentation").jsonPrimitive.content)
            if (name == "resolve") assertEquals(setOf("intent"), body.keys) else {
                val fields = setOf("intent", "operation_id", "text")
                assertEquals(if (name == "replace") fields + "revision" else fields, body.keys)
                if (name == "replace") assertEquals("7", body["revision"].toString())
                assertEquals("my notes", body.getValue("text").jsonPrimitive.content)
                assertEquals(id, body.getValue("operation_id").jsonPrimitive.content)
            }
        }
        val next = answers.removeFirst()
        if (next is Exception) throw next
        if (next == "wait") awaitCancellation()
        return JsonCodec.parseToJsonElement(next.toString().replace("OP", id.orEmpty())).jsonObject
    }

    private fun turn(state: String, fields: String = "") =
        """{"operation_id":"OP","state":"$state","session":{"machine_id":"m","session_id":"s"$fields}}"""
    private val admitted = active.dropLast(1) + ""","turn_id":"OP"}"""
    private fun failure(status: Int, code: String? = null) = HubFailure(HubError.Server, status = status, code = code)

    @Test fun sendPollsAndOnlyConfirmsTheMatchingOperationAndSpace() = runTest {
        row = row.copy(space = "one", spaceId = "desk")
        answers.addAll(listOf(unbound, admitted, turn("queued"), turn("running"), turn("recording"), turn("pending"),
            turn("done", ""","space":"one","space_id":"desk""""), active, active))
        val presenter = ExtensionConversationPresenter(scope = this, resolveBinding = client::connect, actions = client.actions)
        presenter.host.open(visit)
        advanceUntilIdle()
        assertEquals(Binding.Unbound(), presenter.snapshot().binding)
        assertTrue(presenter.sendDraft())
        assertEquals("", visit.draft)
        assertEquals(row.key, presenter.host.verifiedSession(visit))
        assertEquals(listOf("resolve", "send", "receipt", "receipt", "receipt", "receipt", "receipt", "resolve", "resolve"), calls)
        row = row.copy(spaceId = "wrong")
        answers.add(active)
        assertNull(presenter.host.verifiedSession(visit))
        assertNull(presenter.snapshot().boundSession)
    }

    @Test fun aBareResolveCannotAuthorizeSpaceOrTransferAProofToAnotherRevision() = runTest {
        row = row.copy(space = "one", spaceId = "desk")
        val scoped = active.dropLast(1) + ""","space_id":"desk"}"""
        answers.addAll(listOf(active, scoped, active.replace("9", "10"), scoped.replace("desk", "other")))
        assertTrue(client.connect(visit) is Binding.Unsupported)
        assertTrue(client.connect(visit) is Binding.Active)
        assertTrue(client.connect(visit) is Binding.Unsupported)
        assertTrue(client.connect(visit) is Binding.Unsupported)
    }

    @Test fun completedAssistantSpaceIsIndependentOfTerminalWorkspace() = runTest {
        row = row.copy(space = "one")
        answers.addAll(listOf(admitted, turn("done", ""","space":"one""""), active, active, active))
        assertTrue(client.actions.sendDraft!!("my notes", visit) is Binding.Active)
        assertTrue(client.connect(visit) is Binding.Active)
        row = row.copy(space = "two")
        assertTrue(client.connect(visit) is Binding.Unsupported)
    }

    @Test fun retryCannotDropTheAdmittedRevisionOrApplyAnotherSession() = runTest {
        answers.addAll(listOf(admitted, failure(503), turn("done"), active.replace("9", "10")))
        assertEquals(Binding.Unsupported(notice = Notice.Uncertain), client.actions.sendDraft!!("my notes", visit))
        assertEquals(Binding.Unsupported(notice = Notice.Uncertain), client.connect(visit))
        assertTrue(visit.draft.isNotBlank())
        assertNotNull(visit.pendingTurn)
    }

    @Test fun invalidatedUsesObservedRevisionAndArchivedCannotStartOrNavigate() = runTest {
        answers.addAll(listOf(invalid, invalid, admitted, turn("done"), active, active.replace("active", "archived")))
        val presenter = ExtensionConversationPresenter(scope = this, resolveBinding = client::connect, actions = client.actions)
        presenter.host.open(visit)
        advanceUntilIdle()
        assertFalse(presenter.sendDraft())
        assertTrue(presenter.reconnect())
        assertTrue(presenter.startNew())
        assertEquals("", visit.draft)
        assertEquals(1, calls.count { it == "replace" })
        assertNull(presenter.host.verifiedSession(visit))
        assertTrue(presenter.snapshot().isArchived)
        assertFalse(presenter.startNew())
        assertFalse(presenter.openBoundSession())
    }

    @Test fun conflictsResolveWithoutConsumingDraftAndReuseIsDistinct() = runTest {
        answers.addAll(listOf(unbound, failure(409), active))
        val presenter = ExtensionConversationPresenter(scope = this, resolveBinding = client::connect, actions = client.actions)
        presenter.host.open(visit)
        advanceUntilIdle()
        presenter.sendDraft()
        assertEquals(row.key, presenter.snapshot().boundSession)
        assertEquals("  my notes  ", presenter.snapshot().draft)
        answers.add(failure(409, "operation_reused"))
        assertEquals(Binding.Unsupported(notice = Notice.Reused), client.actions.sendDraft!!("my notes", visit))
        assertNull(visit.pendingTurn)
        assertTrue(visit.draft.isNotEmpty())
    }

    @Test fun lostPostAndUncertainReceiptsOnlyResumeTheSameRead() = runTest {
        answers.addAll(listOf(IOException(), failure(503), turn("done"), active))
        assertEquals(Binding.Unsupported(notice = Notice.Uncertain), client.actions.sendDraft!!("my notes", visit))
        assertNotNull(visit.pendingTurn)
        assertTrue(visit.draft.isNotBlank())
        assertTrue(client.connect(visit) is Binding.Active)
        assertEquals(listOf("send", "receipt", "receipt", "resolve"), calls)
        assertNull(visit.pendingTurn)
    }

    @Test fun malformedOrMismatchedReceiptsNeverExposeChat() = runTest {
        for (reply in listOf(admitted.replace("OP", "wrong"), turn("done").replace("OP", "wrong"),
            turn("unknown"), turn("done").replace("\"s\"", "\"wrong\""), turn("done", ""","space":"wrong""""))) {
            val admissionMismatch = reply.startsWith("{\"status")
            answers.clear()
            if (!admissionMismatch) answers.add(admitted)
            answers.addAll(listOf(reply, active))
            assertEquals(Binding.Unsupported(notice = Notice.Uncertain), client.actions.sendDraft!!("my notes", visit))
            assertTrue(visit.draft.isNotEmpty())
            visit.pendingTurn = null
        }
        answers.clear()
        answers.addAll(listOf(admitted, turn("failed")))
        assertEquals(Binding.Unsupported(notice = Notice.ActionFailed), client.actions.sendDraft!!("my notes", visit))
        assertNull(visit.pendingTurn)
    }

    @Test fun unavailableOrMalformedBindingsFailClosed() = runTest {
        for (reply in listOf(unbound.replace("true", "false"), invalid.replace("true", "false"), failure(503))) {
            answers.add(reply)
            assertEquals(Binding.Unsupported(notice = Notice.Unavailable), client.connect(visit))
        }
        answers.add(failure(503, "start_unavailable"))
        assertEquals(Binding.Unsupported(notice = Notice.Unavailable), client.actions.sendDraft!!("my notes", visit))
        assertNull(visit.pendingTurn)
        for (reply in listOf(active.replace("9", "0"), active.replace("9", "\"9\""), invalid.replace("7", "0"),
            active.replace("active", "unknown"))) {
            answers.add(reply)
            assertTrue(client.connect(visit) is Binding.Unsupported)
        }
        assertTrue(visit.draft.isNotEmpty())
    }

    @Test fun denialRevokesAndLeavingCancelsOutstandingWork() = runTest {
        for (status in listOf(403, 404)) {
            visit.current = true
            visit.draft = "private"
            answers.add(failure(status))
            client.connect(visit)
            assertFalse(visit.current)
            assertEquals("", visit.draft)
        }
        visit.current = true
        visit.draft = "my notes"
        answers.addAll(listOf(unbound, admitted, "wait"))
        val presenter = ExtensionConversationPresenter(scope = this, resolveBinding = client::connect, actions = client.actions)
        presenter.host.open(visit)
        runCurrent()
        val send = async { presenter.sendDraft() }
        runCurrent()
        assertEquals("receipt", calls.last())
        presenter.host.close(visit)
        advanceUntilIdle()
        assertTrue(send.isCancelled)
        assertFalse(presenter.uiState.value.visible)
        assertEquals("", presenter.uiState.value.draft)
    }
}
