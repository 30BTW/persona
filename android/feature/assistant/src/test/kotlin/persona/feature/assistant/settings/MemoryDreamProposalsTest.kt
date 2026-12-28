package persona.feature.assistant.settings

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.click
import androidx.compose.ui.test.getUnclippedBoundsInRoot
import androidx.compose.ui.test.hasAnyAncestor
import androidx.compose.ui.test.hasTestTag
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onFirst
import androidx.compose.ui.test.onLast
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.unit.dp
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.decodeFromJsonElement
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.SessionKey
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantManagement
import persona.core.contracts.api.AssistantNotes
import persona.core.contracts.api.AssistantPermissionDefaults
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.MemoryDreamBoundaryPattern
import persona.core.contracts.api.MemoryDreamFewShotPair
import persona.core.contracts.api.MemoryDreamProposal
import persona.core.contracts.api.MemoryDreamProposalConflictException
import persona.core.contracts.api.MemoryDreamProposalDecisionResponse
import persona.core.contracts.api.MemoryDreamProposalDeniedException
import persona.core.contracts.api.MemoryDreamProposalEntityKind
import persona.core.contracts.api.MemoryDreamProposalForbiddenException
import persona.core.contracts.api.MemoryDreamProposalID
import persona.core.contracts.api.MemoryDreamProposalLang
import persona.core.contracts.api.MemoryDreamProposalScope
import persona.core.contracts.api.MemoryDreamProposalStatus
import persona.core.contracts.api.MemoryDreamProposalsResponse
import persona.core.contracts.api.MemoryDreamRegressionGateStatus
import persona.core.contracts.api.MemoryDreamRegressionSummary
import persona.core.contracts.api.MemoryFile
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.generated.MemoryDreamChange
import persona.core.contracts.generated.MemoryDreamCurrent
import persona.core.contracts.generated.MemoryDreamKind
import persona.core.contracts.generated.MemoryDreamOperationID
import persona.core.contracts.generated.MemoryDreamPhase
import persona.core.contracts.generated.MemoryDreamReason
import persona.core.contracts.generated.MemoryDreamRun
import persona.core.contracts.generated.MemoryDreamSource
import persona.core.contracts.generated.MemoryDreamSourceKind
import persona.core.contracts.generated.MemoryDreamState
import persona.core.contracts.generated.MemoryDreamStatus
import persona.core.contracts.generated.MemoryDreamUndo
import persona.core.designsystem.AppStyle
import persona.core.designsystem.LocalManagerRoster
import persona.core.designsystem.PersonaTheme
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.HttpAssistantManagement
import kotlin.random.Random

private const val CreatedAt = "2026-12-08T03:25:01Z"

private fun waitingStatus(history: List<MemoryDreamRun> = emptyList(), last: MemoryDreamRun? = null) =
    MemoryDreamStatus(
        current = MemoryDreamCurrent(MemoryDreamPhase.Waiting, MemoryDreamReason.NoInput),
        last = last,
        history = history,
    )

private fun regressionSummary(
    status: MemoryDreamRegressionGateStatus,
    pass: Int = 0,
    fail: Int = 0,
    unverified: Int = 0,
    executable: Int = 0,
    hardBlock: Int = 0,
    required: Int = 20,
) = MemoryDreamRegressionSummary(status, pass, fail, unverified, executable, hardBlock, required)

private fun sampleSources() = listOf(
    MemoryDreamSource("/persona/sample?machine=workstation&manager=assistant", MemoryDreamSourceKind.Conversation, "Release thread"),
    MemoryDreamSource("javascript:alert(1)", MemoryDreamSourceKind.Conversation, "Blocked link"),
    MemoryDreamSource("https://docs.example.test/guide", MemoryDreamSourceKind.Conversation, "Guide"),
)

private fun entityProposal(
    id: String = "prop-entity-1",
    label: String = "Release Chat",
    before: String? = "Keep replies warm and thorough.",
    after: String = "Keep replies short and direct.",
    regression: MemoryDreamRegressionSummary? = null,
    sources: List<MemoryDreamSource>? = sampleSources(),
) = MemoryDreamProposal(
    id = MemoryDreamProposalID(id),
    scope = MemoryDreamProposalScope.EntityStyle,
    status = MemoryDreamProposalStatus.Pending,
    entityKey = "chats:sample",
    entityLabel = label,
    entityKind = MemoryDreamProposalEntityKind.Chats,
    lang = MemoryDreamProposalLang.En,
    before = before,
    after = after,
    pairs = listOf(MemoryDreamFewShotPair("Dear team", "Hi team"), MemoryDreamFewShotPair("Hope this helps", "Done")),
    summary = "2 tone examples for $label",
    sources = sources,
    sentIds = listOf(101L, 102L),
    createdAt = CreatedAt,
    regression = regression,
)

private fun boundaryProposal(
    id: String = "prop-boundary-1",
    pattern: MemoryDreamBoundaryPattern = MemoryDreamBoundaryPattern.UnpromptedCommitment,
    regression: MemoryDreamRegressionSummary? = null,
) = MemoryDreamProposal(
    id = MemoryDreamProposalID(id),
    scope = MemoryDreamProposalScope.GlobalBoundary,
    status = MemoryDreamProposalStatus.Pending,
    entityKey = "global:action_boundary",
    entityLabel = "Global action boundaries",
    entityKind = MemoryDreamProposalEntityKind.Global,
    lang = MemoryDreamProposalLang.En,
    boundaryPattern = pattern,
    after = "Do not volunteer to edit documents for others unless asked.",
    pairs = listOf(MemoryDreamFewShotPair("I can update that doc for you.", "Understood.")),
    summary = "Avoid unprompted commitments",
    sources = sampleSources().take(1),
    sentIds = listOf(205L),
    createdAt = CreatedAt,
    regression = regression,
)

private fun appliedRun(id: String = "style-run-1") = MemoryDreamRun(
    id = MemoryDreamOperationID(id),
    kind = MemoryDreamKind.CommunicationStyle,
    state = MemoryDreamState.Changed,
    startedAt = CreatedAt,
    finishedAt = "2026-12-08T03:25:07Z",
    change = MemoryDreamChange(after = "Updated style", summary = "Updated style", undo = MemoryDreamUndo.Available),
)

private fun approvedResponse(proposal: MemoryDreamProposal, run: MemoryDreamRun? = null) =
    MemoryDreamProposalDecisionResponse(proposal.copy(status = MemoryDreamProposalStatus.Approved), run)

private open class TestAssistantManagement : AssistantManagement {
    override suspend fun warm() = Unit
    override suspend fun endConversation(session: SessionKey) = Unit
    override suspend fun tasks(): List<ScheduledTask> = emptyList()
    override suspend fun saveTask(task: ScheduledTask): ScheduledTask = task
    override suspend fun deleteTask(id: String) = Unit
    override suspend fun runTask(id: String): SessionKey = SessionKey("workstation", id)
    override suspend fun freshTask(id: String): ScheduledTask = ScheduledTask(id = id)
    override suspend fun runs(): List<Run> = emptyList()
    override suspend fun notes(): AssistantNotes = AssistantNotes()
    override suspend fun setNotes(text: String) = Unit
    override suspend fun memory(): List<MemoryFile> = emptyList()
    override suspend fun saveMemory(name: String, content: String) = Unit
    override suspend fun deleteMemory(name: String) = Unit
}

private class RecordingManagement : TestAssistantManagement() {
    var status: MemoryDreamStatus? = waitingStatus()
    var statusGate: CompletableDeferred<MemoryDreamStatus?>? = null
    var proposalsResult: suspend () -> MemoryDreamProposalsResponse? = { MemoryDreamProposalsResponse() }
    var approveHandler: suspend (String) -> MemoryDreamProposalDecisionResponse? = { id ->
        MemoryDreamProposalDecisionResponse(MemoryDreamProposal(id = MemoryDreamProposalID(id), status = MemoryDreamProposalStatus.Approved))
    }
    var rejectHandler: suspend (String) -> MemoryDreamProposalDecisionResponse? = { id ->
        MemoryDreamProposalDecisionResponse(MemoryDreamProposal(id = MemoryDreamProposalID(id), status = MemoryDreamProposalStatus.Rejected))
    }
    var undoHandler: suspend (String) -> MemoryDreamStatus = { checkNotNull(status) }
    var statusCalls = 0
    var proposalsCalls = 0
    val approveCalls = mutableListOf<String>()
    val rejectCalls = mutableListOf<String>()
    val undoCalls = mutableListOf<String>()

    override suspend fun memoryDreams(): MemoryDreamStatus? {
        statusCalls++
        statusGate?.let { return it.await() }
        return status
    }

    override suspend fun memoryDreamProposals(): MemoryDreamProposalsResponse? {
        proposalsCalls++
        return proposalsResult()
    }

    override suspend fun approveMemoryDreamProposal(id: String): MemoryDreamProposalDecisionResponse? {
        approveCalls += id
        return approveHandler(id)
    }

    override suspend fun rejectMemoryDreamProposal(id: String): MemoryDreamProposalDecisionResponse? {
        rejectCalls += id
        return rejectHandler(id)
    }

    override suspend fun undoMemoryDream(id: String): MemoryDreamStatus {
        undoCalls += id
        return undoHandler(id)
    }
}

@OptIn(ExperimentalCoroutinesApi::class)
class MemoryDreamProposalsStateMachineTest {
    @Test fun loadsStatusAndProposalsTogetherAndKeepsUnknownEnums() = runTest {
        val unknown = entityProposal(id = "prop-unknown").copy(
            scope = MemoryDreamProposalScope.Unknown("future_scope"),
            status = MemoryDreamProposalStatus.Unknown("future_status"),
            entityKind = MemoryDreamProposalEntityKind.Unknown("future_kind"),
            lang = MemoryDreamProposalLang.Unknown("future_lang"),
            boundaryPattern = MemoryDreamBoundaryPattern.Unknown("future_pattern"),
            regression = regressionSummary(MemoryDreamRegressionGateStatus.Unknown("future_gate")),
        )
        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = {
                MemoryDreamProposalsResponse(listOf(entityProposal(), boundaryProposal(), unknown), regressionCount = 3)
            }
        }
        val model = MemoryDreamFeedbackModel(management)
        assertTrue(model.load())
        val state = model.state.value
        assertEquals(1, management.statusCalls)
        assertEquals(1, management.proposalsCalls)
        assertEquals(3, state.proposals.size)
        assertEquals(3, state.regressionCount)
        assertTrue(state.proposalsSupported)
        assertEquals(listOf("prop-entity-1", "prop-boundary-1", "prop-unknown"), state.proposals.map { it.id.raw })
        val loadedUnknown = state.proposals.first { it.id.raw == "prop-unknown" }
        assertEquals(MemoryDreamProposalScope.Unknown("future_scope"), loadedUnknown.scope)
        assertEquals(MemoryDreamProposalStatus.Unknown("future_status"), loadedUnknown.status)
        assertEquals(MemoryDreamProposalEntityKind.Unknown("future_kind"), loadedUnknown.entityKind)
        assertEquals(MemoryDreamProposalLang.Unknown("future_lang"), loadedUnknown.lang)
        assertEquals(MemoryDreamBoundaryPattern.Unknown("future_pattern"), loadedUnknown.boundaryPattern)
        assertEquals(MemoryDreamRegressionGateStatus.Unknown("future_gate"), loadedUnknown.regression?.status)
    }

    @Test fun wireDecodingKeepsUnknownEnumsAndNeverThrows() {
        val json = JsonCodec.parseToJsonElement(
            """{"proposals":[{"id":"p1","scope":"future_scope","status":"future_status","entity_key":"k","entity_label":"Label","entity_kind":"future_kind","lang":"future_lang","boundary_pattern":"future_pattern","after":"a","pairs":[],"summary":"s","created_at":"t","regression":{"status":"future_gate","pass":0,"fail":0,"unverified":0,"executable":0,"hard_block":0,"required_executable":0}}],"regression_count":2}""",
        )
        val decoded = JsonCodec.decodeFromJsonElement<MemoryDreamProposalsResponse>(json)
        val proposal = decoded.proposals.single()
        assertEquals(MemoryDreamProposalScope.Unknown("future_scope"), proposal.scope)
        assertEquals(MemoryDreamProposalStatus.Unknown("future_status"), proposal.status)
        assertEquals(MemoryDreamProposalEntityKind.Unknown("future_kind"), proposal.entityKind)
        assertEquals(MemoryDreamProposalLang.Unknown("future_lang"), proposal.lang)
        assertEquals(MemoryDreamBoundaryPattern.Unknown("future_pattern"), proposal.boundaryPattern)
        assertEquals(MemoryDreamRegressionGateStatus.Unknown("future_gate"), proposal.regression?.status)
        assertEquals(2, decoded.regressionCount)
    }

    @Test fun unsupportedReadClearsProposalsAndNeverShowsAnError() = runTest {
        val proposal = entityProposal()
        val nullManagement = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { null }
        }
        val nullModel = MemoryDreamFeedbackModel(nullManagement)
        assertTrue(nullModel.load())
        assertFalse(nullModel.state.value.proposalsSupported)
        assertTrue(nullModel.state.value.proposals.isEmpty())
        assertTrue(nullModel.state.value.proposalErrors.isEmpty())
        assertFalse(nullModel.state.value.readFailed)

        for (status in listOf(403, 404, 405)) {
            val management = RecordingManagement().apply {
                this.status = waitingStatus()
                var first = true
                proposalsResult = {
                    if (first) {
                        first = false
                        MemoryDreamProposalsResponse(listOf(proposal), 2)
                    } else {
                        throw HubFailure(HubError.Protocol, "unsupported", status = status)
                    }
                }
            }
            val model = MemoryDreamFeedbackModel(management)
            assertTrue(model.load())
            assertEquals(listOf(proposal.id), model.state.value.proposals.map { it.id })
            assertTrue(model.state.value.proposalsSupported)
            assertTrue(model.load())
            val state = model.state.value
            assertFalse("status=$status should hide proposals", state.proposalsSupported)
            assertTrue(state.proposals.isEmpty())
            assertEquals(0, state.regressionCount)
            assertTrue(state.proposalErrors.isEmpty())
            assertFalse(state.readFailed)
        }
    }

    @Test fun approveRemovesProposalAndRefreshesHistory() = runTest {
        val proposal = entityProposal()
        val run = appliedRun()
        val management = RecordingManagement().apply {
            status = waitingStatus()
            var current = listOf(proposal)
            proposalsResult = { MemoryDreamProposalsResponse(current, 1) }
            approveHandler = {
                current = emptyList()
                approvedResponse(proposal, run)
            }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.load()
        model.approve(proposal.id.raw)
        val state = model.state.value
        assertEquals(listOf(proposal.id.raw), management.approveCalls)
        assertTrue(state.proposals.isEmpty())
        assertTrue(state.proposalErrors.isEmpty())
        assertTrue(state.decidingIds.isEmpty())
        assertEquals(run.id, state.status?.last?.id)
        assertEquals(listOf(run), state.status?.history)
        assertEquals(2, management.proposalsCalls)
    }

    @Test fun rejectRemovesProposalWithoutChangingHistory() = runTest {
        val proposal = boundaryProposal()
        val management = RecordingManagement().apply {
            status = waitingStatus()
            var current = listOf(proposal)
            proposalsResult = { MemoryDreamProposalsResponse(current, 0) }
            rejectHandler = {
                current = emptyList()
                MemoryDreamProposalDecisionResponse(proposal.copy(status = MemoryDreamProposalStatus.Rejected))
            }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.load()
        model.reject(proposal.id.raw)
        val state = model.state.value
        assertEquals(listOf(proposal.id.raw), management.rejectCalls)
        assertTrue(state.proposals.isEmpty())
        assertTrue(state.proposalErrors.isEmpty())
        assertNull(state.status?.last)
        assertTrue(state.status?.history.orEmpty().isEmpty())
        assertEquals(2, management.proposalsCalls)
    }

    @Test fun conflictKeepsProposalShowsErrorRefreshesAndNeverReplays() = runTest {
        val proposal = entityProposal()
        val management = RecordingManagement().apply {
            status = waitingStatus()
            var current = listOf(proposal)
            proposalsResult = { MemoryDreamProposalsResponse(current, 2) }
            approveHandler = { throw MemoryDreamProposalConflictException(code = "conflict", message = "changed") }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.load()
        assertEquals(1, management.proposalsCalls)
        model.approve(proposal.id.raw)
        val state = model.state.value
        assertEquals(MemoryDreamProposalError.Conflict, state.proposalErrors[proposal.id.raw])
        assertEquals(listOf(proposal.id), state.proposals.map { it.id })
        assertEquals(listOf(proposal.id.raw), management.approveCalls)
        assertEquals(2, management.proposalsCalls)
        assertTrue(state.decidingIds.isEmpty())

        val gated = entityProposal(
            id = "prop-gated",
            regression = regressionSummary(MemoryDreamRegressionGateStatus.Ready, pass = 20, executable = 20, required = 20),
        )
        management.proposalsResult = { MemoryDreamProposalsResponse(listOf(gated), 2) }
        model.load()
        management.approveHandler = { throw MemoryDreamProposalConflictException(code = "gate_conflict") }
        model.approve(gated.id.raw)
        assertEquals(MemoryDreamProposalError.GateConflict, model.state.value.proposalErrors[gated.id.raw])
        assertEquals(listOf(gated.id), model.state.value.proposals.map { it.id })
        assertEquals(1, management.approveCalls.count { it == gated.id.raw })
    }

    @Test fun conflictRefreshKeepsErrorWhileProposalRemainsAndDropsOrphanWhenItDisappears() = runTest {
        val proposal = entityProposal()
        var authoritative = listOf(proposal)
        val management = RecordingManagement().apply {
            status = waitingStatus()
            var calls = 0
            proposalsResult = {
                calls++
                MemoryDreamProposalsResponse(authoritative, 1)
            }
            approveHandler = { throw MemoryDreamProposalConflictException(code = "conflict") }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.load()
        model.approve(proposal.id.raw)
        // The authoritative refresh still lists the proposal: its error stays attached.
        var state = model.state.value
        assertEquals(MemoryDreamProposalError.Conflict, state.proposalErrors[proposal.id.raw])
        assertEquals(listOf(proposal.id), state.proposals.map { it.id })
        assertTrue(state.showsProposals)
        assertEquals(2, management.proposalsCalls)
        assertEquals(1, management.approveCalls.size)

        // The proposal disappears from the authoritative list: its error is cleared with it.
        authoritative = emptyList()
        model.approve(proposal.id.raw)
        state = model.state.value
        assertTrue("proposal must be gone after authoritative refresh", state.proposals.isEmpty())
        assertTrue("orphan error must be cleared when proposal disappears", state.proposalErrors.isEmpty())
        assertFalse("empty section must not be shown for orphan errors", state.showsProposals)
        assertEquals(2, management.approveCalls.size)
    }

    @Test fun decisionFailuresClassifyAndKeepPendingProposal() = runTest {
        val cases = listOf(
            MemoryDreamProposalDeniedException() to MemoryDreamProposalError.Denied,
            MemoryDreamProposalForbiddenException() to MemoryDreamProposalError.Forbidden,
            java.io.IOException("network") to MemoryDreamProposalError.Failed,
            HubFailure(HubError.Protocol, "denied", status = 422) to MemoryDreamProposalError.Denied,
            HubFailure(HubError.Protocol, "forbidden", status = 403) to MemoryDreamProposalError.Forbidden,
            HubFailure(HubError.Protocol, "conflict", status = 409) to MemoryDreamProposalError.Conflict,
        )
        for ((failure, expected) in cases) {
            val proposal = entityProposal(id = "prop-${expected.name}-${failure.javaClass.simpleName}")
            val management = RecordingManagement().apply {
                status = waitingStatus()
                proposalsResult = { MemoryDreamProposalsResponse(listOf(proposal), 0) }
                approveHandler = { throw failure }
            }
            val model = MemoryDreamFeedbackModel(management)
            model.load()
            model.approve(proposal.id.raw)
            val state = model.state.value
            assertEquals(expected, state.proposalErrors[proposal.id.raw])
            assertEquals(listOf(proposal.id), state.proposals.map { it.id })
            assertEquals(1, management.approveCalls.size)
            assertEquals(2, management.proposalsCalls)
            assertTrue(state.decidingIds.isEmpty())
        }
    }

    @Test fun regressionGateBlocksApproveFailClosedAndAllowsReject() = runTest {
        val policy = MemoryDreamProposalPolicy()
        assertTrue(policy.approvalAllowed(entityProposal()))
        assertTrue(policy.requiresConfirmation(boundaryProposal()))
        assertFalse(policy.requiresConfirmation(entityProposal()))
        assertFalse(policy.requiresConfirmation(entityProposal().copy(scope = MemoryDreamProposalScope.Unknown("future"))))
        for (status in listOf(
            MemoryDreamRegressionGateStatus.Failed,
            MemoryDreamRegressionGateStatus.Missing,
            MemoryDreamRegressionGateStatus.Stale,
            MemoryDreamRegressionGateStatus.Unverified,
            MemoryDreamRegressionGateStatus.Unknown("future_gate"),
        )) {
            assertFalse("status=$status must block approval", policy.approvalAllowed(entityProposal(regression = regressionSummary(status))))
        }
        assertTrue(
            policy.approvalAllowed(
                entityProposal(regression = regressionSummary(MemoryDreamRegressionGateStatus.Ready, pass = 20, executable = 20)),
            ),
        )

        val blocked = entityProposal(
            id = "prop-blocked",
            regression = regressionSummary(MemoryDreamRegressionGateStatus.Failed, pass = 17, fail = 3, executable = 20),
        )
        val ready = entityProposal(
            id = "prop-ready",
            regression = regressionSummary(MemoryDreamRegressionGateStatus.Ready, pass = 20, executable = 20),
        )
        val management = RecordingManagement().apply {
            status = waitingStatus()
            var current = listOf(blocked, ready)
            proposalsResult = { MemoryDreamProposalsResponse(current, 20) }
            rejectHandler = { id ->
                current = current.filterNot { it.id.raw == id }
                MemoryDreamProposalDecisionResponse(blocked.copy(status = MemoryDreamProposalStatus.Rejected))
            }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.load()
        model.approve(blocked.id.raw)
        assertTrue("blocked gate must not call the hub", management.approveCalls.isEmpty())
        assertEquals(listOf(blocked.id, ready.id), model.state.value.proposals.map { it.id })
        model.reject(blocked.id.raw)
        assertEquals(listOf(blocked.id.raw), management.rejectCalls)
        assertEquals(listOf(ready.id), model.state.value.proposals.map { it.id })
    }

    @Test fun perProposalSingleFlightBlocksDoubleClickAndAllowsOtherProposals() = runTest {
        val first = entityProposal(id = "prop-a")
        val second = entityProposal(id = "prop-b")
        val gateA = CompletableDeferred<MemoryDreamProposalDecisionResponse?>()
        val gateB = CompletableDeferred<MemoryDreamProposalDecisionResponse?>()
        val remaining = mutableListOf(first, second)
        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(remaining.toList(), 0) }
            approveHandler = { id ->
                val response = if (id == first.id.raw) gateA.await() else gateB.await()
                remaining.removeAll { it.id.raw == id }
                response
            }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.load()
        val jobA1 = launch { model.approve(first.id.raw) }
        val jobA2 = launch { model.approve(first.id.raw) }
        runCurrent()
        assertEquals(listOf(first.id.raw), management.approveCalls)
        assertEquals(setOf(first.id.raw), model.state.value.decidingIds)
        assertEquals(setOf(first.id.raw), model.state.value.approvingIds)
        val jobB = launch { model.approve(second.id.raw) }
        runCurrent()
        assertEquals(setOf(first.id.raw, second.id.raw), model.state.value.decidingIds)
        assertEquals(listOf(first.id.raw, second.id.raw), management.approveCalls)
        gateA.complete(approvedResponse(first))
        runCurrent()
        jobA1.join()
        jobA2.join()
        assertEquals(listOf(second.id), model.state.value.proposals.map { it.id })
        gateB.complete(approvedResponse(second))
        runCurrent()
        jobB.join()
        assertTrue(model.state.value.proposals.isEmpty())
        assertTrue(model.state.value.decidingIds.isEmpty())
        assertTrue(model.state.value.approvingIds.isEmpty())
    }

    @Test fun switchingScopeClearsProposalsAndDiscardsLateDecision() = runTest {
        val first = entityProposal(id = "prop-a")
        val second = entityProposal(id = "prop-b")
        val decisionGate = CompletableDeferred<MemoryDreamProposalDecisionResponse?>()
        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(first, second), 2) }
            approveHandler = { id ->
                if (id == first.id.raw) decisionGate.await() else approvedResponse(entityProposal(id = id))
            }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.bindScope("manager-a|owner-a")
        model.load()
        assertEquals(2, model.state.value.proposals.size)
        val job = launch { model.approve(first.id.raw) }
        runCurrent()
        assertEquals(setOf(first.id.raw), model.state.value.decidingIds)

        model.bindScope("manager-b|owner-b")
        val cleared = model.state.value
        assertTrue(cleared.proposals.isEmpty())
        assertTrue(cleared.decidingIds.isEmpty())
        assertTrue(cleared.approvingIds.isEmpty())
        assertTrue(cleared.proposalErrors.isEmpty())
        assertTrue(cleared.proposalsSupported)
        assertNull(cleared.status)
        assertFalse(cleared.readFailed)

        decisionGate.complete(approvedResponse(first))
        runCurrent()
        job.join()
        assertTrue(model.state.value.proposals.isEmpty())
        assertTrue(model.state.value.decidingIds.isEmpty())

        val third = entityProposal(id = "prop-c")
        management.proposalsResult = { MemoryDreamProposalsResponse(listOf(third), 0) }
        model.load()
        assertEquals(listOf(third.id), model.state.value.proposals.map { it.id })
    }

    @Test fun switchingScopeDiscardsLateStatusLoad() = runTest {
        val lateStatusGate = CompletableDeferred<MemoryDreamStatus?>()
        val management = RecordingManagement().apply {
            status = waitingStatus()
            statusGate = lateStatusGate
            proposalsResult = { MemoryDreamProposalsResponse(listOf(entityProposal()), 1) }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.bindScope("manager-a|owner-a")
        val job = launch { model.load() }
        runCurrent()
        assertEquals(1, management.statusCalls)
        model.bindScope("manager-b|owner-b")
        lateStatusGate.complete(waitingStatus())
        runCurrent()
        job.join()
        assertNull(model.state.value.status)
        assertTrue(model.state.value.proposals.isEmpty())
    }

    @Test fun hiddenPageNeverPollsAndWatchStopsWhenHidden() = runTest {
        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(entityProposal()), 0) }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.setVisible(false)
        model.watch()
        assertEquals(0, management.statusCalls)
        assertEquals(0, management.proposalsCalls)

        model.setVisible(true)
        val job = launch { model.watch() }
        runCurrent()
        assertEquals(1, management.statusCalls)
        assertEquals(1, management.proposalsCalls)
        model.setVisible(false)
        advanceTimeBy(6_000)
        runCurrent()
        assertEquals(1, management.statusCalls)
        assertEquals(1, management.proposalsCalls)
        job.cancel()
    }

    @Test fun decisionUnsupportedHidesSectionWithoutError() = runTest {
        val proposal = entityProposal()
        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(proposal), 0) }
            approveHandler = { null }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.load()
        model.approve(proposal.id.raw)
        val state = model.state.value
        assertFalse(state.proposalsSupported)
        assertTrue(state.proposals.isEmpty())
        assertTrue(state.proposalErrors.isEmpty())
        assertTrue(state.decidingIds.isEmpty())
    }

    @Test fun hiddenStopThenVisibleRestartsExactlyOneWatch() = runTest {
        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(entityProposal()), 0) }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.setVisible(true)
        val first = launch { model.watch() }
        runCurrent()
        assertEquals(1, management.statusCalls)
        assertEquals(1, management.proposalsCalls)

        model.setVisible(false)
        model.setVisible(true)
        val second = launch { model.watch() }
        runCurrent()
        assertEquals(2, management.statusCalls)
        assertEquals(2, management.proposalsCalls)

        advanceTimeBy(6_000)
        runCurrent()
        // The old watch exited on the visibility epoch change; only the new watch polls once more.
        assertEquals(3, management.statusCalls)
        assertEquals(3, management.proposalsCalls)
        first.cancel()
        second.cancel()
    }

    @Test fun trailingRefreshDuringInFlightLoadReadsLatestSnapshot() = runTest {
        val oldProposal = entityProposal(id = "prop-old")
        val latestProposal = entityProposal(id = "prop-latest", label = "Latest Chat")
        val gate = CompletableDeferred<Unit>()
        var calls = 0
        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = {
                calls++
                if (calls == 1) {
                    gate.await()
                    MemoryDreamProposalsResponse(listOf(oldProposal), 0)
                } else {
                    MemoryDreamProposalsResponse(listOf(latestProposal), 0)
                }
            }
        }
        val model = MemoryDreamFeedbackModel(management)
        val first = launch { model.load() }
        runCurrent()
        assertEquals(1, management.proposalsCalls)
        val second = launch { model.load() }
        runCurrent()
        assertEquals(1, management.proposalsCalls)
        gate.complete(Unit)
        runCurrent()
        first.join()
        second.join()
        assertEquals(2, management.proposalsCalls)
        assertEquals(listOf(latestProposal.id), model.state.value.proposals.map { it.id })
    }

    @Test fun unknownScopePendingProposalCannotBeApproved() = runTest {
        val unknown = entityProposal(id = "prop-unknown-scope").copy(
            scope = MemoryDreamProposalScope.Unknown("future_scope"),
            status = MemoryDreamProposalStatus.Pending,
        )
        val policy = MemoryDreamProposalPolicy()
        assertFalse(policy.approvalAllowed(unknown))
        assertFalse(policy.canStartDecision(MemoryDreamFeedbackState(proposals = listOf(unknown)), unknown, approve = true))
        assertTrue(policy.canStartDecision(MemoryDreamFeedbackState(proposals = listOf(unknown)), unknown, approve = false))

        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(unknown), 0) }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.load()
        model.approve(unknown.id.raw)
        assertTrue("unknown scope approve must not reach the hub", management.approveCalls.isEmpty())
        assertEquals(listOf(unknown.id), model.state.value.proposals.map { it.id })
        assertEquals(MemoryDreamProposalScope.Unknown("future_scope"), model.state.value.proposals.single().scope)
    }

    @Test fun approveAndRejectRejectStaleExpectedSnapshot() = runTest {
        val current = boundaryProposal(id = "prop-snapshot")
        val stale = current.copy(after = "A different boundary the user never saw.")
        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(current), 0) }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.load()
        model.approve(current.id.raw, expected = stale)
        model.reject(current.id.raw, expected = stale)
        assertTrue(management.approveCalls.isEmpty())
        assertTrue(management.rejectCalls.isEmpty())
        assertEquals(listOf(current.id), model.state.value.proposals.map { it.id })
    }

    @Test fun proposalErrorsAreIsolatedPerProposalAcrossSuccessAndFailure() = runTest {
        val cases = listOf(
            MemoryDreamProposalForbiddenException() to MemoryDreamProposalError.Forbidden,
            MemoryDreamProposalDeniedException() to MemoryDreamProposalError.Denied,
            java.io.IOException("network") to MemoryDreamProposalError.Failed,
        )
        for ((failure, expected) in cases) {
            val first = entityProposal(id = "prop-error-a")
            val second = entityProposal(id = "prop-error-b")
            var current = listOf(first, second)
            val management = RecordingManagement().apply {
                status = waitingStatus()
                proposalsResult = { MemoryDreamProposalsResponse(current, 0) }
                approveHandler = { id ->
                    if (id == first.id.raw) throw failure
                    current = current.filterNot { it.id.raw == id }
                    approvedResponse(second)
                }
            }
            val model = MemoryDreamFeedbackModel(management)
            model.load()
            model.approve(first.id.raw)
            assertEquals(expected, model.state.value.proposalErrors[first.id.raw])
            model.approve(second.id.raw)
            val state = model.state.value
            assertEquals("error for A must survive B success", expected, state.proposalErrors[first.id.raw])
            assertNull(state.proposalErrors[second.id.raw])
            assertEquals(listOf(first.id), state.proposals.map { it.id })
        }

        // Two failures coexist and do not overwrite each other.
        val first = entityProposal(id = "prop-two-a")
        val second = entityProposal(id = "prop-two-b")
        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(first, second), 0) }
            approveHandler = { id ->
                if (id == first.id.raw) throw MemoryDreamProposalDeniedException() else throw MemoryDreamProposalForbiddenException()
            }
        }
        val model = MemoryDreamFeedbackModel(management)
        model.load()
        model.approve(first.id.raw)
        model.approve(second.id.raw)
        assertEquals(
            mapOf(first.id.raw to MemoryDreamProposalError.Denied, second.id.raw to MemoryDreamProposalError.Forbidden),
            model.state.value.proposalErrors,
        )
    }

    @Test fun confirmationGateClosesOnContentStatusDisappearanceAndScopeSwitch() = runTest {
        val boundary = boundaryProposal(id = "prop-confirm")
        val policy = MemoryDreamProposalPolicy()
        fun stateOf(proposal: MemoryDreamProposal?, revision: Long) =
            MemoryDreamFeedbackState(proposals = listOfNotNull(proposal), proposalsRevision = revision)

        val gate = MemoryDreamConfirmationGate(policy)
        assertNotNull(gate.open(stateOf(boundary, 1), boundary))
        assertEquals(boundary, gate.current(stateOf(boundary, 1)))
        // Same id, changed content closes the dialog.
        val changedContent = boundary.copy(after = "Different boundary text.")
        assertNull(gate.current(stateOf(changedContent, 2)))
        assertNull(gate.current(stateOf(boundary, 3))) // stays closed until reopened

        // Same id, status change closes the dialog.
        assertNotNull(gate.open(stateOf(boundary, 4), boundary))
        val decided = boundary.copy(status = MemoryDreamProposalStatus.Approved)
        assertNull(gate.current(stateOf(decided, 5)))
        assertNull(gate.current(stateOf(boundary, 6)))

        // Disappearing and reappearing identical proposal keeps the dialog closed.
        assertNotNull(gate.open(stateOf(boundary, 7), boundary))
        assertNull(gate.current(stateOf(null, 8)))
        assertNull(gate.current(stateOf(boundary, 9)))

        // Same id, scope change closes the dialog.
        assertNotNull(gate.open(stateOf(boundary, 10), boundary))
        val changedScope = boundary.copy(scope = MemoryDreamProposalScope.EntityStyle)
        assertNull(gate.current(stateOf(changedScope, 11)))

        // Scope generation switch closes even if the same snapshot appears again.
        assertNotNull(gate.open(stateOf(boundary, 12), boundary))
        policy.resetScope()
        assertNull(gate.current(stateOf(boundary, 12)))
    }

    @Test fun confirmationGateConfirmRechecksExactSnapshotAndPendingApproval() = runTest {
        val boundary = boundaryProposal(id = "prop-confirm-2")
        val policy = MemoryDreamProposalPolicy()
        val state = MemoryDreamFeedbackState(proposals = listOf(boundary), proposalsRevision = 1)
        val gate = MemoryDreamConfirmationGate(policy)
        assertNotNull(gate.open(state, boundary))
        val changed = state.copy(
            proposals = listOf(boundary.copy(after = "Changed before confirm.")),
            proposalsRevision = 2,
        )
        assertNull(gate.confirm(changed))
        assertNull(gate.current(state))

        // Gate conflict blocks confirmation fail-closed.
        val blocked = boundary.copy(
            regression = regressionSummary(MemoryDreamRegressionGateStatus.Failed, fail = 1, executable = 20),
        )
        val blockedState = MemoryDreamFeedbackState(proposals = listOf(blocked), proposalsRevision = 3)
        assertNotNull(gate.open(blockedState, blocked))
        assertNull(gate.confirm(blockedState))
    }

    @Test fun safeSourceLinksAllowOnlyHttpHttpsAndConversationDeepLinks() {
        assertEquals(
            MemoryDreamSourceLink.External("https://docs.example.test/guide"),
            memoryDreamSafeSourceLink("https://docs.example.test/guide"),
        )
        assertEquals(
            MemoryDreamSourceLink.External("http://docs.example.test/guide"),
            memoryDreamSafeSourceLink("http://docs.example.test/guide"),
        )
        val conversation = memoryDreamSafeSourceLink("/persona/sample?machine=workstation&manager=assistant")
        assertTrue(conversation is MemoryDreamSourceLink.Conversation)
        assertEquals("sample", (conversation as MemoryDreamSourceLink.Conversation).page.sessionId)
        for (bad in listOf(
            "javascript:alert(1)",
            "data:text/html,hi",
            "file:///etc/passwd",
            "intent://scan/#Intent;end",
            "mailto:me@example.test",
            "//evil.example.test/path",
            "https://user:pass@example.test/",
            "https://example.test/a b",
            "https://example.test/\u0000x",
            "",
            "   ",
        )) {
            assertNull("expected unsafe link rejected: $bad", memoryDreamSafeSourceLink(bad))
        }
    }
}

class MemoryDreamProposalsHttpTest {
    @Test fun listDegrades403404405ToUnsupportedAndDecodesUnknownEnums() = runBlocking {
        val server = MockWebServer()
        server.start()
        try {
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            for (code in listOf(403, 404, 405)) {
                server.enqueue(MockResponse().setResponseCode(code))
                assertNull(api.memoryDreamProposals())
                val request = server.takeRequest()
                assertEquals("GET", request.method)
                assertEquals("/api/v1/assistant/memory/dreams/proposals", request.requestUrl?.encodedPath)
                assertEquals("Bearer test-token", request.getHeader("Authorization"))
            }
            server.enqueue(
                MockResponse().setBody(
                    """{"proposals":[{"id":"p1","scope":"future_scope","status":"future_status","entity_key":"k","entity_label":"Label","entity_kind":"chats","lang":"en","after":"new","pairs":[],"summary":"s","created_at":"t"}],"regression_count":4}""",
                ),
            )
            val response = api.memoryDreamProposals()
            assertNotNull(response)
            val loaded = requireNotNull(response)
            assertEquals(MemoryDreamProposalScope.Unknown("future_scope"), loaded.proposals.single().scope)
            assertEquals(MemoryDreamProposalStatus.Unknown("future_status"), loaded.proposals.single().status)
            assertEquals(4, loaded.regressionCount)
            server.takeRequest()

            server.enqueue(MockResponse().setBody("""{"proposals":"broken"}"""))
            assertNull(api.memoryDreamProposals())
            server.takeRequest()
        } finally {
            server.shutdown()
        }
        Unit
    }

    @Test fun decisionPathsStatusesAndManagerScope() = runBlocking {
        val server = MockWebServer()
        server.start()
        try {
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient()).forManager("work")
            val body = """{"proposal":{"id":"prop-1","scope":"entity_style","status":"approved","entity_label":"Release Chat","entity_kind":"chats","lang":"en","after":"new","pairs":[],"summary":"s","created_at":"t"},"applied_run":{"id":"run-1","kind":"communication_style","state":"changed","started_at":"t"}}"""
            server.enqueue(MockResponse().setBody(body))
            val approved = api.approveMemoryDreamProposal("prop-1")
            assertEquals("prop-1", approved?.proposal?.id?.raw)
            assertEquals("run-1", approved?.appliedRun?.id?.raw)
            val approveRequest = server.takeRequest()
            assertEquals("POST", approveRequest.method)
            assertEquals("/api/v1/assistant/memory/dreams/proposals/prop-1/approve", approveRequest.requestUrl?.encodedPath)
            assertEquals("work", approveRequest.requestUrl?.queryParameter("manager"))

            server.enqueue(MockResponse().setBody("""{"proposal":{"id":"prop-2","scope":"global_boundary","status":"rejected","after":"rule","pairs":[],"created_at":"t"}}"""))
            val rejected = api.rejectMemoryDreamProposal("prop-2")
            assertEquals("prop-2", rejected?.proposal?.id?.raw)
            val rejectRequest = server.takeRequest()
            assertEquals("POST", rejectRequest.method)
            assertEquals("/api/v1/assistant/memory/dreams/proposals/prop-2/reject", rejectRequest.requestUrl?.encodedPath)
            assertEquals("work", rejectRequest.requestUrl?.queryParameter("manager"))

            for (code in listOf(404, 405)) {
                server.enqueue(MockResponse().setResponseCode(code))
                assertNull(api.approveMemoryDreamProposal("missing"))
                server.takeRequest()
            }
            server.enqueue(MockResponse().setResponseCode(403))
            val forbidden = runCatching { api.approveMemoryDreamProposal("prop-1") }.exceptionOrNull()
            assertTrue(forbidden is MemoryDreamProposalForbiddenException)
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(409))
            val conflict = runCatching { api.approveMemoryDreamProposal("prop-1") }.exceptionOrNull()
            assertTrue(conflict is MemoryDreamProposalConflictException)
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(422))
            val denied = runCatching { api.rejectMemoryDreamProposal("prop-1") }.exceptionOrNull()
            assertTrue(denied is MemoryDreamProposalDeniedException)
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(500))
            val failed = runCatching { api.rejectMemoryDreamProposal("prop-1") }.exceptionOrNull()
            assertTrue(failed is HubFailure)
            assertEquals(500, (failed as HubFailure).status)
            server.takeRequest()
        } finally {
            server.shutdown()
        }
        Unit
    }

    @Test fun decisionPathPercentEncodesSpecialCharactersInProposalId() = runBlocking {
        val server = MockWebServer()
        server.start()
        try {
            val api = HttpAssistantManagement(server.url("/").toString(), "test-token", OkHttpClient())
            val id = "prop/a?b#c d%e"
            server.enqueue(
                MockResponse().setBody(
                    """{"proposal":{"id":"prop/a?b#c d%e","scope":"entity_style","status":"approved","entity_label":"Release Chat","entity_kind":"chats","lang":"en","after":"new","pairs":[],"summary":"s","created_at":"t"}}""",
                ),
            )
            val response = api.approveMemoryDreamProposal(id)
            assertEquals(id, response?.proposal?.id?.raw)
            val request = server.takeRequest()
            assertEquals("POST", request.method)
            assertEquals(
                "/api/v1/assistant/memory/dreams/proposals/prop%2Fa%3Fb%23c%20d%25e/approve",
                request.requestUrl?.encodedPath,
            )
            assertNull(request.requestUrl?.queryParameter("manager"))

            server.enqueue(
                MockResponse().setBody(
                    """{"proposal":{"id":"prop/a?b#c d%e","scope":"entity_style","status":"rejected","after":"new","pairs":[],"created_at":"t"}}""",
                ),
            )
            api.rejectMemoryDreamProposal(id)
            val reject = server.takeRequest()
            assertEquals(
                "/api/v1/assistant/memory/dreams/proposals/prop%2Fa%3Fb%23c%20d%25e/reject",
                reject.requestUrl?.encodedPath,
            )
        } finally {
            server.shutdown()
        }
        Unit
    }
}

private class SeededCoverage {
    var loads = 0
    var decisions = 0
    var doubleClicks = 0
    var scopeSwitches = 0
    var decisionSuccess = 0
    var conflict = 0
    var gateConflict = 0
    var denied = 0
    var forbidden = 0
    var failed = 0
    var decisionUnsupported = 0
    var readUnsupported = 0
    var unknownEnums = 0
    var refresh = 0
    var gateBlocked = 0
}

private class SeededBackend {
    data class ScopeData(
        var status: MemoryDreamStatus?,
        var proposals: List<MemoryDreamProposal>,
    )

    val scopes = linkedMapOf<String, ScopeData>()
    var currentScope = "s0"
    var scopeEpoch = 0
    var opSeq = 0
    val pending = mutableListOf<PendingCall>()
    val decisionCalls = mutableListOf<Pair<String, String>>()
    val activeById = mutableMapOf<String, Int>()
    var maxActivePerId = 0
    var statusReads = 0
    var proposalsReads = 0

    sealed interface PendingCall {
        val scope: String
        val epoch: Int
        val startOp: Int
    }

    data class StatusCall(
        override val scope: String,
        override val epoch: Int,
        override val startOp: Int,
        val gate: CompletableDeferred<Result<MemoryDreamStatus?>>,
    ) : PendingCall

    data class ProposalsCall(
        override val scope: String,
        override val epoch: Int,
        override val startOp: Int,
        val gate: CompletableDeferred<Result<MemoryDreamProposalsResponse?>>,
    ) : PendingCall

    data class DecisionCall(
        override val scope: String,
        override val epoch: Int,
        override val startOp: Int,
        val id: String,
        val approve: Boolean,
        val gate: CompletableDeferred<Result<MemoryDreamProposalDecisionResponse?>>,
    ) : PendingCall

    fun current() = scopes.getValue(currentScope)
}

private class SeededManagement(private val backend: SeededBackend) : TestAssistantManagement() {
    override suspend fun memoryDreams(): MemoryDreamStatus? {
        val scope = backend.currentScope
        backend.statusReads++
        val gate = CompletableDeferred<Result<MemoryDreamStatus?>>()
        backend.pending += SeededBackend.StatusCall(scope, backend.scopeEpoch, backend.opSeq, gate)
        return gate.await().getOrThrow()
    }

    override suspend fun memoryDreamProposals(): MemoryDreamProposalsResponse? {
        val scope = backend.currentScope
        backend.proposalsReads++
        val gate = CompletableDeferred<Result<MemoryDreamProposalsResponse?>>()
        backend.pending += SeededBackend.ProposalsCall(scope, backend.scopeEpoch, backend.opSeq, gate)
        return gate.await().getOrThrow()
    }

    override suspend fun approveMemoryDreamProposal(id: String): MemoryDreamProposalDecisionResponse? = decide(id, true)

    override suspend fun rejectMemoryDreamProposal(id: String): MemoryDreamProposalDecisionResponse? = decide(id, false)

    private suspend fun decide(id: String, approve: Boolean): MemoryDreamProposalDecisionResponse? {
        val scope = backend.currentScope
        backend.decisionCalls += id to (if (approve) "approve" else "reject")
        val active = (backend.activeById[id] ?: 0) + 1
        backend.activeById[id] = active
        backend.maxActivePerId = maxOf(backend.maxActivePerId, active)
        val gate = CompletableDeferred<Result<MemoryDreamProposalDecisionResponse?>>()
        backend.pending += SeededBackend.DecisionCall(scope, backend.scopeEpoch, backend.opSeq, id, approve, gate)
        return try {
            gate.await().getOrThrow()
        } finally {
            backend.activeById[id] = (backend.activeById[id] ?: 1) - 1
        }
    }
}

private class NoSingleFlightPolicy : MemoryDreamProposalPolicy() {
    override fun canStartDecision(
        state: MemoryDreamFeedbackState,
        proposal: MemoryDreamProposal,
        approve: Boolean,
    ): Boolean = proposal.status == MemoryDreamProposalStatus.Pending && (!approve || approvalAllowed(proposal))
}

private class ConflictAsSuccessPolicy : MemoryDreamProposalPolicy() {
    override fun decisionFailed(
        state: MemoryDreamFeedbackState,
        proposal: MemoryDreamProposal,
        error: MemoryDreamProposalError,
    ): MemoryDreamFeedbackState = if (error == MemoryDreamProposalError.Conflict || error == MemoryDreamProposalError.GateConflict) {
        state.copy(
            proposals = state.proposals.filterNot { it.id == proposal.id },
            decidingIds = state.decidingIds - proposal.id.raw,
            approvingIds = state.approvingIds - proposal.id.raw,
            proposalErrors = state.proposalErrors - proposal.id.raw,
        )
    } else {
        super.decisionFailed(state, proposal, error)
    }
}

private class ScopeSwitchKeepsProposalsPolicy : MemoryDreamProposalPolicy() {
    override fun resetScope() = Unit
    override fun scopeReset(state: MemoryDreamFeedbackState): MemoryDreamFeedbackState = state
}

private class UnknownEnumThrowsPolicy : MemoryDreamProposalPolicy() {
    override fun scopeOf(raw: String): MemoryDreamProposalScope = when (raw) {
        "entity_style", "global_boundary" -> super.scopeOf(raw)
        else -> throw IllegalArgumentException("unknown scope $raw")
    }

    override fun statusOf(raw: String): MemoryDreamProposalStatus = when (raw) {
        "pending", "approved", "rejected" -> super.statusOf(raw)
        else -> throw IllegalArgumentException("unknown status $raw")
    }

    override fun gateStatusOf(raw: String): MemoryDreamRegressionGateStatus = when (raw) {
        "missing", "stale", "unverified", "failed", "ready" -> super.gateStatusOf(raw)
        else -> throw IllegalArgumentException("unknown gate $raw")
    }
}

private class UnsupportedAsErrorPolicy : MemoryDreamProposalPolicy() {
    override fun isReadUnsupported(failure: Throwable): Boolean = false
    override fun isDecisionUnsupported(failure: Throwable): Boolean = false
}

private class UnknownScopeApprovePolicy : MemoryDreamProposalPolicy() {
    override fun scopeAllowed(proposal: MemoryDreamProposal): Boolean = true
}

private class ClearsAllErrorsPolicy : MemoryDreamProposalPolicy() {
    override fun decisionSucceeded(
        state: MemoryDreamFeedbackState,
        proposal: MemoryDreamProposal,
        approve: Boolean,
        response: MemoryDreamProposalDecisionResponse,
    ): MemoryDreamFeedbackState = super.decisionSucceeded(state, proposal, approve, response).copy(proposalErrors = emptyMap())
}

private class ConfirmationIgnoresSnapshotPolicy : MemoryDreamProposalPolicy() {
    override fun confirmationMatches(
        held: MemoryDreamConfirmation,
        state: MemoryDreamFeedbackState,
        live: MemoryDreamProposal,
    ): Boolean = held.proposal.id == live.id
}

@OptIn(ExperimentalCoroutinesApi::class)
class MemoryDreamProposalsModelOracleTest {
    @Test fun seededRandomConcurrentDecisionStateMachineMatchesIndependentOracle() = runTest {
        val coverage = SeededCoverage()
        for (seed in 0 until 32) {
            val violations = runSeededSimulation(seed, steps = 32, policy = MemoryDreamProposalPolicy(), coverage = coverage)
            assertTrue("seed=$seed violations=$violations", violations.isEmpty())
        }
        assertTrue("loads", coverage.loads > 0)
        assertTrue("decisions", coverage.decisions > 0)
        assertTrue("doubleClicks", coverage.doubleClicks > 0)
        assertTrue("scopeSwitches", coverage.scopeSwitches > 0)
        assertTrue("decisionSuccess", coverage.decisionSuccess > 0)
        assertTrue("conflict", coverage.conflict > 0)
        assertTrue("gateConflict", coverage.gateConflict > 0)
        assertTrue("denied", coverage.denied > 0)
        assertTrue("forbidden", coverage.forbidden > 0)
        assertTrue("failed", coverage.failed > 0)
        assertTrue("decisionUnsupported", coverage.decisionUnsupported > 0)
        assertTrue("readUnsupported", coverage.readUnsupported > 0)
        assertTrue("unknownEnums", coverage.unknownEnums > 0)
        assertTrue("refresh", coverage.refresh > 0)
        assertTrue("gateBlocked", coverage.gateBlocked > 0)
    }

    @Test fun seededOracleKillsProductionPolicyMutants() = runTest {
        val mutants: List<Pair<String, () -> MemoryDreamProposalPolicy>> = listOf(
            "no-single-flight" to { NoSingleFlightPolicy() },
            "conflict-deletes-proposal" to { ConflictAsSuccessPolicy() },
            "scope-switch-keeps-proposals" to { ScopeSwitchKeepsProposalsPolicy() },
            "unknown-enum-throws" to { UnknownEnumThrowsPolicy() },
            "unsupported-as-error" to { UnsupportedAsErrorPolicy() },
            "unknown-scope-approve" to { UnknownScopeApprovePolicy() },
            "clears-all-errors" to { ClearsAllErrorsPolicy() },
        )
        for ((name, factory) in mutants) {
            val violations = mutableListOf<String>()
            for (seed in 0 until 24) {
                violations += runSeededSimulation(seed, steps = 32, policy = factory(), coverage = SeededCoverage())
            }
            assertTrue("$name mutant survived: ${violations.take(6)}", violations.isNotEmpty())
        }
    }

    @Test fun focusedMutantsAreCaughtByProductionStateMachine() = runTest {
        // No single flight: two approvals for the same id reach the transport.
        val first = entityProposal(id = "prop-focus-1")
        val gate = CompletableDeferred<MemoryDreamProposalDecisionResponse?>()
        val management = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(first), 0) }
            approveHandler = { gate.await() }
        }
        val model = MemoryDreamFeedbackModel(management, NoSingleFlightPolicy())
        model.load()
        val job1 = launch { model.approve(first.id.raw) }
        val job2 = launch { model.approve(first.id.raw) }
        runCurrent()
        assertTrue("no-single-flight mutant was not caught", management.approveCalls.size > 1)
        gate.complete(approvedResponse(first))
        runCurrent()
        job1.cancel()
        job2.cancel()

        // Conflict as success: 409 must keep the pending proposal and show the error.
        val conflictProposal = entityProposal(id = "prop-focus-2")
        val conflictManagement = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(conflictProposal), 0) }
            approveHandler = { throw MemoryDreamProposalConflictException(code = "conflict") }
        }
        val conflictModel = MemoryDreamFeedbackModel(conflictManagement, ConflictAsSuccessPolicy())
        conflictModel.load()
        conflictModel.approve(conflictProposal.id.raw)
        assertTrue(
            "conflict-as-success mutant was not caught",
            conflictModel.state.value.proposals.isEmpty() || conflictModel.state.value.proposalErrors.isEmpty(),
        )

        // Scope switch keeps proposals.
        val scopeProposal = entityProposal(id = "prop-focus-3")
        val scopeManagement = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(scopeProposal), 0) }
        }
        val scopeModel = MemoryDreamFeedbackModel(scopeManagement, ScopeSwitchKeepsProposalsPolicy())
        scopeModel.bindScope("scope-a")
        scopeModel.load()
        scopeModel.bindScope("scope-b")
        assertTrue("scope-switch mutant was not caught", scopeModel.state.value.proposals.isNotEmpty())

        // Unknown enum throws.
        val unknownProposal = entityProposal(id = "prop-focus-4").copy(
            scope = MemoryDreamProposalScope.Unknown("future_scope"),
            status = MemoryDreamProposalStatus.Unknown("future_status"),
        )
        val unknownManagement = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(unknownProposal), 0) }
        }
        val unknownModel = MemoryDreamFeedbackModel(unknownManagement, UnknownEnumThrowsPolicy())
        unknownModel.load()
        assertTrue(
            "unknown-enum mutant was not caught",
            !unknownModel.state.value.proposalsSupported || unknownModel.state.value.proposals.isEmpty(),
        )

        // Unsupported read treated as error keeps the old proposals visible.
        val unsupportedProposal = entityProposal(id = "prop-focus-5")
        val unsupportedManagement = RecordingManagement().apply {
            status = waitingStatus()
            var firstCall = true
            proposalsResult = {
                if (firstCall) {
                    firstCall = false
                    MemoryDreamProposalsResponse(listOf(unsupportedProposal), 0)
                } else {
                    throw HubFailure(HubError.Protocol, "forbidden", status = 403)
                }
            }
        }
        val unsupportedModel = MemoryDreamFeedbackModel(unsupportedManagement, UnsupportedAsErrorPolicy())
        unsupportedModel.load()
        unsupportedModel.load()
        assertTrue(
            "unsupported-as-error mutant was not caught",
            unsupportedModel.state.value.proposalsSupported || unsupportedModel.state.value.proposals.isNotEmpty(),
        )

        // Unknown scope approve allowed reaches the transport.
        val unknownScope = entityProposal(id = "prop-focus-6").copy(
            scope = MemoryDreamProposalScope.Unknown("future_scope"),
            status = MemoryDreamProposalStatus.Pending,
        )
        val unknownScopeManagement = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(listOf(unknownScope), 0) }
        }
        val unknownScopeModel = MemoryDreamFeedbackModel(unknownScopeManagement, UnknownScopeApprovePolicy())
        unknownScopeModel.load()
        unknownScopeModel.approve(unknownScope.id.raw)
        assertTrue("unknown-scope mutant was not caught", unknownScopeManagement.approveCalls.isNotEmpty())

        // Clearing every error on a success erases another proposal's failure.
        val errorA = entityProposal(id = "prop-focus-7a")
        val errorB = entityProposal(id = "prop-focus-7b")
        var errorRemaining = listOf(errorA, errorB)
        val errorManagement = RecordingManagement().apply {
            status = waitingStatus()
            proposalsResult = { MemoryDreamProposalsResponse(errorRemaining, 0) }
            approveHandler = { id ->
                if (id == errorA.id.raw) throw MemoryDreamProposalForbiddenException()
                errorRemaining = errorRemaining.filterNot { it.id.raw == id }
                approvedResponse(errorB)
            }
        }
        val errorModel = MemoryDreamFeedbackModel(errorManagement, ClearsAllErrorsPolicy())
        errorModel.load()
        errorModel.approve(errorA.id.raw)
        errorModel.approve(errorB.id.raw)
        assertNull("clears-all-errors mutant was not caught", errorModel.state.value.proposalErrors[errorA.id.raw])

        // Confirmation snapshot ignored keeps a stale dialog valid after the same id changes.
        val confirmationPolicy = ConfirmationIgnoresSnapshotPolicy()
        val confirmationGate = MemoryDreamConfirmationGate(confirmationPolicy)
        val confirmProposal = boundaryProposal(id = "prop-focus-8")
        val confirmState = MemoryDreamFeedbackState(proposals = listOf(confirmProposal), proposalsRevision = 1)
        assertNotNull(confirmationGate.open(confirmState, confirmProposal))
        val changedConfirmState = MemoryDreamFeedbackState(
            proposals = listOf(confirmProposal.copy(after = "Changed after opening.")),
            proposalsRevision = 2,
        )
        assertNotNull(
            "confirmation-snapshot mutant was not caught",
            confirmationGate.current(changedConfirmState),
        )
    }

    private suspend fun TestScope.runSeededSimulation(
        seed: Int,
        steps: Int,
        policy: MemoryDreamProposalPolicy,
        coverage: SeededCoverage,
    ): List<String> {
        val violations = mutableListOf<String>()
        val backend = SeededBackend()
        fun scopedProposal(scope: String, suffix: String): MemoryDreamProposal =
            entityProposal(id = "$scope-$suffix", label = "Chat $scope $suffix")
        val unknownProposal = entityProposal(id = "s2-unknown", label = "Unknown scope").copy(
            scope = MemoryDreamProposalScope.Unknown("future_scope"),
            status = MemoryDreamProposalStatus.Unknown("future_status"),
            regression = regressionSummary(MemoryDreamRegressionGateStatus.Unknown("future_gate")),
        )
        backend.scopes["s0"] = SeededBackend.ScopeData(
            waitingStatus(),
            listOf(
                scopedProposal("s0", "a"),
                boundaryProposal(id = "s0-b"),
                entityProposal(
                    id = "s0-c",
                    label = "Ready gate",
                    regression = regressionSummary(MemoryDreamRegressionGateStatus.Ready, pass = 20, executable = 20),
                ),
                entityProposal(
                    id = "s0-d",
                    label = "Blocked gate",
                    regression = regressionSummary(MemoryDreamRegressionGateStatus.Failed, pass = 17, fail = 3, executable = 20),
                ),
            ),
        )
        backend.scopes["s1"] = SeededBackend.ScopeData(
            waitingStatus(),
            listOf(scopedProposal("s1", "a"), boundaryProposal(id = "s1-b")),
        )
        val unknownScopePending = entityProposal(id = "s2-unknown-scope", label = "Unknown scope pending").copy(
            scope = MemoryDreamProposalScope.Unknown("future_scope"),
            status = MemoryDreamProposalStatus.Pending,
        )
        backend.scopes["s2"] = SeededBackend.ScopeData(
            waitingStatus(),
            listOf(scopedProposal("s2", "a"), unknownProposal, unknownScopePending),
        )
        val unknownScopeIds = setOf(unknownScopePending.id.raw)
        backend.currentScope = "s0"
        val model = MemoryDreamFeedbackModel(SeededManagement(backend), policy)
        model.bindScope("s0")
        val rng = Random(seed.toLong() * 7_919L + 17L)
        val jobs = mutableListOf<kotlinx.coroutines.Job>()
        var scopeEpoch = 0
        var userDecisionTriggers = 0
        var unknownCounter = 0
        var runCurrentAfterCompletion: (() -> Unit)? = null
        var triggerErrorCheck: ((String) -> Unit)? = null

        fun checkInvariants(tag: String) {
            val state = model.state.value
            val scope = backend.currentScope
            for (proposal in state.proposals) {
                if (!proposal.id.raw.startsWith("$scope-")) {
                    violations += "$tag cross-scope proposal ${proposal.id.raw} under $scope"
                }
            }
            if (!state.proposalsSupported && (state.proposals.isNotEmpty() || state.regressionCount != 0)) {
                violations += "$tag unsupported kept proposals=${state.proposals.map { it.id.raw }}"
            }
            if (backend.maxActivePerId > 1) {
                violations += "$tag single-flight violated max=${backend.maxActivePerId}"
            }
            if (backend.decisionCalls.size > userDecisionTriggers) {
                violations += "$tag auto-replayed decision calls=${backend.decisionCalls.size} triggers=$userDecisionTriggers"
            }
            if (backend.decisionCalls.any { it.first in unknownScopeIds && it.second == "approve" }) {
                violations += "$tag unknown-scope approve reached transport"
            }
        }

        fun clearOnSwitchCheck(tag: String) {
            val state = model.state.value
            if (state.proposals.isNotEmpty()) violations += "$tag scope-switch kept proposals=${state.proposals.map { it.id.raw }}"
            if (state.decidingIds.isNotEmpty()) violations += "$tag scope-switch kept deciding=${state.decidingIds}"
            if (state.proposalErrors.isNotEmpty()) violations += "$tag scope-switch kept error=${state.proposalErrors}"
            if (!state.proposalsSupported) violations += "$tag scope-switch kept unsupported"
            if (state.status != null || state.readFailed) violations += "$tag scope-switch kept status"
        }

        fun completeStatus(call: SeededBackend.StatusCall): Boolean {
            val data = backend.scopes.getValue(call.scope)
            return if (rng.nextInt(6) == 0) {
                call.gate.complete(Result.failure(java.io.IOException("status failed")))
                false
            } else {
                call.gate.complete(Result.success(data.status))
                true
            }
        }

        fun completeProposals(call: SeededBackend.ProposalsCall) {
            val data = backend.scopes.getValue(call.scope)
            val roll = rng.nextInt(10)
            val scopeStillCurrent = call.scope == backend.currentScope && call.startOp == backend.opSeq
            val beforeErrors = model.state.value.proposalErrors
            when {
                roll < 2 -> {
                    // Unsupported 403 / 404 / 405.
                    val status = listOf(403, 404, 405)[rng.nextInt(3)]
                    call.gate.complete(Result.failure(HubFailure(HubError.Protocol, "unsupported", status = status)))
                    coverage.readUnsupported++
                    runCurrentAfterCompletion = {
                        val state = model.state.value
                        val expected = if (state.proposalsSupported) beforeErrors else emptyMap()
                        if (state.proposalErrors != expected) {
                            violations += "unsupported read error transition expected=$expected got=${state.proposalErrors}"
                        }
                    }
                }
                roll == 2 -> {
                    // Unknown future enums must stay Unknown(raw).
                    unknownCounter++
                    val unknown = entityProposal(id = "${call.scope}-unknown-$unknownCounter", label = "Unknown").copy(
                        scope = MemoryDreamProposalScope.Unknown("future_scope"),
                        status = MemoryDreamProposalStatus.Unknown("future_status"),
                        regression = regressionSummary(MemoryDreamRegressionGateStatus.Unknown("future_gate")),
                    )
                    val response = MemoryDreamProposalsResponse(data.proposals + unknown, 1)
                    call.gate.complete(Result.success(response))
                    coverage.unknownEnums++
                    if (scopeStillCurrent) {
                        runCurrentAfterCompletion = {
                            val state = model.state.value
                            if (!state.proposalsSupported) {
                                violations += "unknown-enum response marked unsupported"
                            } else if (state.proposals.none { it.id == unknown.id }) {
                                violations += "unknown-enum response dropped ${unknown.id.raw}"
                            }
                            val expectedErrors = beforeErrors.filterKeys { id -> response.proposals.any { it.id.raw == id } }
                            if (state.proposalErrors != expectedErrors) {
                                violations += "unknown-enum read changed errors expected=$expectedErrors got=${state.proposalErrors}"
                            }
                        }
                    }
                }
                roll == 3 -> {
                    call.gate.complete(Result.failure(java.io.IOException("proposals failed")))
                    runCurrentAfterCompletion = {
                        val state = model.state.value
                        if (state.proposalErrors != beforeErrors) {
                            violations += "failed read changed errors expected=$beforeErrors got=${state.proposalErrors}"
                        }
                    }
                }
                else -> {
                    val response = MemoryDreamProposalsResponse(data.proposals, 3)
                    call.gate.complete(Result.success(response))
                    coverage.refresh++
                    if (scopeStillCurrent) {
                        runCurrentAfterCompletion = {
                            val state = model.state.value
                            if (!state.proposalsSupported) {
                                violations += "successful proposals read marked unsupported"
                            } else if (state.proposals.map { it.id } != response.proposals.map { it.id }) {
                                violations += "proposals mismatch expected=${response.proposals.map { it.id.raw }} got=${state.proposals.map { it.id.raw }}"
                            }
                            val expectedErrors = beforeErrors.filterKeys { id -> response.proposals.any { it.id.raw == id } }
                            if (state.proposalErrors != expectedErrors) {
                                violations += "successful read changed errors expected=$expectedErrors got=${state.proposalErrors}"
                            }
                        }
                    }
                }
            }
        }

        fun completeDecision(call: SeededBackend.DecisionCall) {
            val data = backend.scopes.getValue(call.scope)
            val proposal = data.proposals.firstOrNull { it.id.raw == call.id }
            val stillCurrent = call.scope == backend.currentScope && call.startOp == backend.opSeq
            val applies = call.epoch == backend.scopeEpoch
            val beforeErrors = model.state.value.proposalErrors
            if (proposal == null) {
                val live = model.state.value.proposals.firstOrNull { it.id.raw == call.id }
                val conflictError = if (live?.regression != null) {
                    MemoryDreamProposalError.GateConflict
                } else {
                    MemoryDreamProposalError.Conflict
                }
                call.gate.complete(Result.failure(MemoryDreamProposalConflictException(code = "conflict")))
                runCurrentAfterCompletion = {
                    val state = model.state.value
                    val expected = if (applies) beforeErrors + (call.id to conflictError) else beforeErrors
                    if (state.proposalErrors != expected) {
                        violations += "missing proposal conflict error transition expected=$expected got=${state.proposalErrors}"
                    }
                }
                if (stillCurrent) {
                    runCurrentAfterCompletion = {
                        val state = model.state.value
                        val error = state.proposalErrors[call.id]
                        if (error != MemoryDreamProposalError.Conflict && error != MemoryDreamProposalError.GateConflict) {
                            violations += "missing proposal conflict not reported error=$error"
                        }
                    }
                }
                return
            }
            val roll = rng.nextInt(6)
            when (roll) {
                0 -> {
                    // Success.
                    data.proposals = data.proposals.filterNot { it.id == proposal.id }
                    val run = if (call.approve) appliedRun("run-${call.id}") else null
                    val response = MemoryDreamProposalDecisionResponse(
                        proposal.copy(status = if (call.approve) MemoryDreamProposalStatus.Approved else MemoryDreamProposalStatus.Rejected),
                        run,
                    )
                    call.gate.complete(Result.success(response))
                    coverage.decisionSuccess++
                    runCurrentAfterCompletion = {
                        val state = model.state.value
                        val expected = if (applies) beforeErrors - proposal.id.raw else beforeErrors
                        if (state.proposalErrors != expected) {
                            violations += "decision success error transition expected=$expected got=${state.proposalErrors}"
                        }
                        if (stillCurrent) {
                            if (state.proposals.any { it.id == proposal.id }) {
                                violations += "decision success kept proposal ${proposal.id.raw}"
                            }
                            if (state.proposalErrors[proposal.id.raw] != null) {
                                violations += "decision success kept error=${state.proposalErrors[proposal.id.raw]}"
                            }
                        }
                    }
                }
                1 -> {
                    // Conflict (gate conflict when a regression summary is present).
                    val expected = if (proposal.regression != null) {
                        coverage.gateConflict++
                        MemoryDreamProposalError.GateConflict
                    } else {
                        coverage.conflict++
                        MemoryDreamProposalError.Conflict
                    }
                    call.gate.complete(Result.failure(MemoryDreamProposalConflictException(code = "conflict")))
                    runCurrentAfterCompletion = {
                        val state = model.state.value
                        val expectedErrors = if (applies) beforeErrors + (proposal.id.raw to expected) else beforeErrors
                        if (state.proposalErrors != expectedErrors) {
                            violations += "conflict error transition expected=$expectedErrors got=${state.proposalErrors}"
                        }
                        if (stillCurrent) {
                            if (state.proposalErrors[proposal.id.raw] != expected) {
                                violations += "conflict expected=$expected got=${state.proposalErrors[proposal.id.raw]}"
                            }
                            if (state.proposals.none { it.id == proposal.id }) {
                                violations += "conflict deleted proposal ${proposal.id.raw}"
                            }
                        }
                    }
                }
                2 -> {
                    call.gate.complete(Result.failure(MemoryDreamProposalDeniedException()))
                    coverage.denied++
                    runCurrentAfterCompletion = {
                        val state = model.state.value
                        val expectedErrors = if (applies) beforeErrors + (proposal.id.raw to MemoryDreamProposalError.Denied) else beforeErrors
                        if (state.proposalErrors != expectedErrors) {
                            violations += "denied error transition expected=$expectedErrors got=${state.proposalErrors}"
                        }
                        if (stillCurrent) {
                            if (state.proposalErrors[proposal.id.raw] != MemoryDreamProposalError.Denied) violations += "denied not reported"
                            if (state.proposalsSupported && state.proposals.none { it.id == proposal.id }) violations += "denied deleted proposal"
                        }
                    }
                }
                3 -> {
                    call.gate.complete(Result.failure(MemoryDreamProposalForbiddenException()))
                    coverage.forbidden++
                    runCurrentAfterCompletion = {
                        val state = model.state.value
                        val expectedErrors = if (applies) beforeErrors + (proposal.id.raw to MemoryDreamProposalError.Forbidden) else beforeErrors
                        if (state.proposalErrors != expectedErrors) {
                            violations += "forbidden error transition expected=$expectedErrors got=${state.proposalErrors}"
                        }
                        if (stillCurrent) {
                            if (state.proposalErrors[proposal.id.raw] != MemoryDreamProposalError.Forbidden) violations += "forbidden not reported"
                            if (state.proposalsSupported && state.proposals.none { it.id == proposal.id }) violations += "forbidden deleted proposal"
                        }
                    }
                }
                4 -> {
                    call.gate.complete(Result.failure(java.io.IOException("decision failed")))
                    coverage.failed++
                    runCurrentAfterCompletion = {
                        val state = model.state.value
                        val expectedErrors = if (applies) beforeErrors + (proposal.id.raw to MemoryDreamProposalError.Failed) else beforeErrors
                        if (state.proposalErrors != expectedErrors) {
                            violations += "failed error transition expected=$expectedErrors got=${state.proposalErrors}"
                        }
                        if (stillCurrent) {
                            if (state.proposalErrors[proposal.id.raw] != MemoryDreamProposalError.Failed) violations += "failed not reported"
                            if (state.proposalsSupported && state.proposals.none { it.id == proposal.id }) violations += "failed deleted proposal"
                        }
                    }
                }
                else -> {
                    val status = if (rng.nextBoolean()) 404 else 405
                    call.gate.complete(Result.failure(HubFailure(HubError.Protocol, "unsupported", status = status)))
                    coverage.decisionUnsupported++
                    runCurrentAfterCompletion = {
                        val state = model.state.value
                        val expectedErrors = if (applies) emptyMap() else beforeErrors
                        if (state.proposalErrors != expectedErrors) {
                            violations += "decision unsupported error transition expected=$expectedErrors got=${state.proposalErrors}"
                        }
                        if (stillCurrent) {
                            if (state.proposalsSupported) violations += "decision unsupported kept section"
                            if (state.proposals.isNotEmpty()) violations += "decision unsupported kept proposals"
                            if (state.proposalErrors.isNotEmpty()) violations += "decision unsupported kept error"
                        }
                    }
                }
            }
        }

        for (step in 0 until steps) {
            when (rng.nextInt(10)) {
                in 0..2 -> {
                    backend.opSeq++
                    coverage.loads++
                    jobs += launch { model.load() }
                }
                in 3..5 -> {
                    val state = model.state.value
                    val candidates = state.proposals.ifEmpty { backend.current().proposals }
                    if (candidates.isEmpty()) {
                        backend.opSeq++
                        coverage.loads++
                        jobs += launch { model.load() }
                    } else {
                        val target = candidates[rng.nextInt(candidates.size)]
                        val approve = rng.nextBoolean()
                        val gateAllowed = target.regression?.let { it.status == MemoryDreamRegressionGateStatus.Ready } ?: true
                        val knownScope = target.scope == MemoryDreamProposalScope.EntityStyle ||
                            target.scope == MemoryDreamProposalScope.GlobalBoundary
                        if (approve && !gateAllowed) coverage.gateBlocked++
                        val targetInState = state.proposals.any { it.id.raw == target.id.raw }
                        val willStart = targetInState &&
                            target.id.raw !in state.decidingIds &&
                            target.status == MemoryDreamProposalStatus.Pending &&
                            (!approve || (knownScope && gateAllowed))
                        val beforeTriggerErrors = state.proposalErrors
                        val expectedTriggerErrors = if (willStart) beforeTriggerErrors - target.id.raw else beforeTriggerErrors
                        backend.opSeq++
                        coverage.decisions++
                        userDecisionTriggers++
                        jobs += launch { if (approve) model.approve(target.id.raw) else model.reject(target.id.raw) }
                        if (rng.nextInt(3) == 0) {
                            coverage.doubleClicks++
                            userDecisionTriggers++
                            jobs += launch { if (approve) model.approve(target.id.raw) else model.reject(target.id.raw) }
                        }
                        triggerErrorCheck = { tag ->
                            val after = model.state.value.proposalErrors
                            if (after != expectedTriggerErrors) {
                                violations += "$tag decision trigger error transition expected=$expectedTriggerErrors got=$after"
                            }
                        }
                    }
                }
                6 -> {
                    val others = backend.scopes.keys.filter { it != backend.currentScope }
                    val next = others[rng.nextInt(others.size)]
                    backend.currentScope = next
                    backend.opSeq++
                    backend.scopeEpoch++
                    scopeEpoch++
                    coverage.scopeSwitches++
                    model.bindScope(next)
                    clearOnSwitchCheck("step=$step")
                }
                7 -> model.setVisible(rng.nextBoolean())
                else -> Unit
            }
            runCurrent()
            triggerErrorCheck?.invoke("step=$step")
            triggerErrorCheck = null
            checkInvariants("step=$step after-trigger")

            repeat(if (rng.nextBoolean()) 2 else 1) {
                if (backend.pending.isEmpty()) return@repeat
                val call = backend.pending.removeAt(rng.nextInt(backend.pending.size))
                runCurrentAfterCompletion = null
                when (call) {
                    is SeededBackend.StatusCall -> {
                        val succeeded = completeStatus(call)
                        runCurrent()
                        val state = model.state.value
                        if (succeeded && call.scope == backend.currentScope && call.startOp == backend.opSeq) {
                            val expected = backend.scopes.getValue(call.scope).status
                            if (expected != null && state.status == null) {
                                violations += "status read not applied scope=${call.scope}"
                            }
                        }
                    }
                    is SeededBackend.ProposalsCall -> {
                        completeProposals(call)
                        runCurrent()
                        runCurrentAfterCompletion?.invoke()
                    }
                    is SeededBackend.DecisionCall -> {
                        completeDecision(call)
                        runCurrent()
                        runCurrentAfterCompletion?.invoke()
                    }
                }
                runCurrent()
                checkInvariants("step=$step after-complete")
            }
        }

        // Drain remaining in-flight calls with benign answers so no coroutine is left suspended.
        var guard = 0
        while (backend.pending.isNotEmpty() && guard++ < 300) {
            val call = backend.pending.removeAt(0)
            runCurrentAfterCompletion = null
            when (call) {
                is SeededBackend.StatusCall -> call.gate.complete(Result.success(backend.scopes.getValue(call.scope).status))
                is SeededBackend.ProposalsCall -> {
                    val data = backend.scopes.getValue(call.scope)
                    call.gate.complete(Result.success(MemoryDreamProposalsResponse(data.proposals, 3)))
                }
                is SeededBackend.DecisionCall -> {
                    call.gate.complete(Result.failure(MemoryDreamProposalConflictException(code = "conflict")))
                }
            }
            runCurrent()
            checkInvariants("drain-$guard")
        }
        runCurrent()
        jobs.forEach { it.cancel() }
        runCurrent()
        val finalState = model.state.value
        if (finalState.decidingIds.isNotEmpty()) {
            violations += "final decidingIds=${finalState.decidingIds}"
        }
        checkInvariants("final")
        return violations
    }
}

@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class MemoryDreamProposalsUiTest {
    @get:Rule val rule = createComposeRule()

    @After fun cleanup() {
        AssistantSettingsPreview.open = null
    }

    private val machines = listOf(Machine("workstation", name = "Workstation", kind = "local", online = true, home = "/home/me"))
    private val roster = ManagerRoster(listOf(HubManager("assistant", "Persona", online = true, isDefault = true)), "assistant")

    private class UiFakeManagement : TestAssistantManagement() {
        var config = AssistantConfig(
            machineId = "workstation",
            launcher = "claude",
            cwd = "/home/me/.persona/assistant",
            timezone = "UTC",
            notesEffective = "",
            main = "main",
            manager = "assistant",
            memoryDreaming = true,
            permissionDefaults = AssistantPermissionDefaults(1, "assistant", AssistantPermissionDefaults.MODES),
        )
        var dreams: MemoryDreamStatus? = waitingStatus(
            history = listOf(
                MemoryDreamRun(
                    id = MemoryDreamOperationID("sample-run"),
                    kind = MemoryDreamKind.Preferences,
                    state = MemoryDreamState.Changed,
                    startedAt = CreatedAt,
                    finishedAt = "2026-12-08T03:25:07Z",
                    change = MemoryDreamChange(after = "Updated memory", summary = "Updated memory", undo = MemoryDreamUndo.Available),
                ),
            ),
        )
        var proposalsList: MutableList<MemoryDreamProposal> = mutableListOf()
        var regressionCount = 0
        var proposalsSupported = true
        val approveCalls = mutableListOf<String>()
        val rejectCalls = mutableListOf<String>()
        var approveHandler: suspend (String) -> MemoryDreamProposalDecisionResponse? = { id ->
            val proposal = proposalsList.first { it.id.raw == id }
            proposalsList.removeAll { it.id.raw == id }
            approvedResponse(proposal, if (proposal.scope == MemoryDreamProposalScope.EntityStyle) appliedRun() else null)
        }
        var rejectHandler: suspend (String) -> MemoryDreamProposalDecisionResponse? = { id ->
            val proposal = proposalsList.first { it.id.raw == id }
            proposalsList.removeAll { it.id.raw == id }
            MemoryDreamProposalDecisionResponse(proposal.copy(status = MemoryDreamProposalStatus.Rejected))
        }

        override suspend fun config() = config
        override suspend fun updateConfig(update: AssistantConfigUpdate): AssistantConfig {
            config = config.copy(memoryDreaming = update.memoryDreaming ?: config.memoryDreaming)
            return config
        }
        override suspend fun memoryDreams() = dreams
        override suspend fun memoryDreamProposals(): MemoryDreamProposalsResponse? =
            if (proposalsSupported) MemoryDreamProposalsResponse(proposalsList.toList(), regressionCount) else null
        override suspend fun approveMemoryDreamProposal(id: String): MemoryDreamProposalDecisionResponse? {
            approveCalls += id
            return approveHandler(id)
        }
        override suspend fun rejectMemoryDreamProposal(id: String): MemoryDreamProposalDecisionResponse? {
            rejectCalls += id
            return rejectHandler(id)
        }
    }

    private fun render(management: UiFakeManagement, dark: () -> Boolean) {
        AssistantSettingsPreview.open = "memory"
        rule.setContent {
            PersonaTheme(darkTheme = dark(), reduceMotion = true, style = AppStyle.Glass) {
                CompositionLocalProvider(LocalManagerRoster provides roster) {
                    Box(Modifier.testTag("memory-proposals-shot").fillMaxSize().background(PersonaTheme.palette.background)) {
                        AssistantSettingsScreen(management, machines, onBack = {})
                    }
                }
            }
        }
        rule.waitForIdle()
    }

    private fun waitForProposals() {
        rule.waitUntil(5_000) {
            rule.onAllNodesWithTag("memory-dream-proposals").fetchSemanticsNodes().isNotEmpty()
        }
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2400dp-xhdpi")
    @Test fun rendersProposalsAboveHistoryApprovesConfirmsRejectsAndRecoversFromConflicts() {
        val entity = entityProposal()
        val boundary = boundaryProposal()
        val blocked = entityProposal(
            id = "prop-blocked",
            label = "Ops Updates",
            before = "Old blocked style.",
            after = "New blocked style.",
            regression = regressionSummary(MemoryDreamRegressionGateStatus.Failed, pass = 17, fail = 3, executable = 20, hardBlock = 1),
            sources = emptyList(),
        )
        val management = UiFakeManagement().apply {
            proposalsList = mutableListOf(entity, boundary, blocked)
            regressionCount = 3
        }
        var dark by mutableStateOf(false)
        render(management) { dark }
        waitForProposals()

        rule.onNodeWithTag("memory-dream-proposals-title").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-${entity.id.raw}").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-${boundary.id.raw}").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-${blocked.id.raw}").assertIsDisplayed()
        rule.onNodeWithText("Pending suggestions").assertIsDisplayed()
        rule.onNodeWithText("Release Chat").assertIsDisplayed()
        rule.onAllNodesWithText("Writing style").onFirst().assertIsDisplayed()
        rule.onNodeWithText("Global boundary").assertIsDisplayed()
        rule.onNodeWithText("3 factual edits kept separate from writing style.").assertIsDisplayed()
        rule.onNodeWithText("Keep replies warm and thorough.").assertIsDisplayed()
        rule.onNodeWithText("Keep replies short and direct.").assertIsDisplayed()
        // Safe source link is rendered; unsafe javascript source is filtered out.
        rule.onNodeWithText("Guide").assertIsDisplayed()
        rule.onNodeWithText("Blocked link").assertDoesNotExist()

        // Regression gate blocks approval and explains why while rejection stays enabled.
        rule.onNodeWithText("Blocked by replay check").assertIsDisplayed()
        rule.onNodeWithText("Approval is blocked", substring = true).assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-approve-${blocked.id.raw}").assertIsNotEnabled()
        rule.onNodeWithTag("memory-dream-proposal-reject-${blocked.id.raw}").assertIsDisplayed()

        // Proposals section sits above the memory organization history.
        val proposalsTop = rule.onNodeWithTag("memory-dream-proposals").getUnclippedBoundsInRoot().top
        val historyTop = rule.onNodeWithText("Organization history").getUnclippedBoundsInRoot().top
        assertTrue("proposals should be above history: $proposalsTop vs $historyTop", proposalsTop < historyTop)

        // Global boundary approval asks for confirmation before calling the hub.
        rule.onNodeWithTag("memory-dream-proposal-approve-${boundary.id.raw}").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Approve this global boundary?").assertIsDisplayed()
        assertTrue(management.approveCalls.isEmpty())
        rule.onNodeWithText("Cancel").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Approve this global boundary?").assertDoesNotExist()
        assertTrue(management.approveCalls.isEmpty())
        rule.onNodeWithTag("memory-dream-proposal-approve-${boundary.id.raw}").performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Approve boundary").performClick()
        rule.waitForIdle()
        rule.waitUntil(5_000) { management.approveCalls == listOf(boundary.id.raw) }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithTag("memory-dream-proposal-${boundary.id.raw}").fetchSemanticsNodes().isEmpty()
        }

        // Entity approval removes the card and refreshes history immediately.
        rule.onNodeWithTag("memory-dream-proposal-approve-${entity.id.raw}").performClick()
        rule.waitForIdle()
        rule.waitUntil(5_000) {
            rule.onAllNodesWithTag("memory-dream-proposal-${entity.id.raw}").fetchSemanticsNodes().isEmpty()
        }
        assertEquals(listOf(boundary.id.raw, entity.id.raw), management.approveCalls)

        // Dark theme keeps the remaining proposal readable.
        dark = true
        rule.waitForIdle()
        rule.onNodeWithTag("memory-dream-proposals").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-${blocked.id.raw}").assertIsDisplayed()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2200dp-xhdpi")
    @Test fun rejectsProposalAndShowsConflictGateConflictDeniedForbiddenAndFailedStates() {
        val rejectTarget = boundaryProposal(id = "prop-reject")
        val conflictTarget = entityProposal(id = "prop-conflict")
        val gateTarget = entityProposal(
            id = "prop-gate",
            label = "Gate Chat",
            regression = regressionSummary(MemoryDreamRegressionGateStatus.Ready, pass = 20, executable = 20),
        )
        val management = UiFakeManagement().apply {
            proposalsList = mutableListOf(rejectTarget, conflictTarget, gateTarget)
            rejectHandler = { id ->
                proposalsList.removeAll { it.id.raw == id }
                MemoryDreamProposalDecisionResponse(rejectTarget.copy(status = MemoryDreamProposalStatus.Rejected))
            }
        }
        render(management) { false }
        waitForProposals()

        rule.onNodeWithTag("memory-dream-proposal-reject-${rejectTarget.id.raw}").performClick()
        rule.waitForIdle()
        rule.waitUntil(5_000) { management.rejectCalls == listOf(rejectTarget.id.raw) }
        rule.waitUntil(5_000) {
            rule.onAllNodesWithTag("memory-dream-proposal-${rejectTarget.id.raw}").fetchSemanticsNodes().isEmpty()
        }

        // 409 conflict on an entity proposal.
        management.approveHandler = { throw MemoryDreamProposalConflictException(code = "conflict") }
        rule.onNodeWithTag("memory-dream-proposal-approve-${conflictTarget.id.raw}").performClick()
        rule.waitForIdle()
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("This memory changed before you confirmed", substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithTag("memory-dream-proposal-${conflictTarget.id.raw}").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-error-prop-conflict-conflict").assertIsDisplayed()
        rule.onNode(hasTestTag("memory-dream-proposal-error-prop-conflict-conflict") and hasAnyAncestor(hasTestTag("memory-dream-proposal-prop-conflict"))).assertExists()

        // 409 conflict on a proposal carrying a regression summary is a gate conflict.
        management.approveHandler = { throw MemoryDreamProposalConflictException(code = "gate_conflict") }
        rule.onNodeWithTag("memory-dream-proposal-approve-${gateTarget.id.raw}").performClick()
        rule.waitForIdle()
        rule.waitUntil(5_000) {
            rule.onAllNodesWithText("needs a fresh passing replay check", substring = true).fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithTag("memory-dream-proposal-error-prop-gate-gateconflict").assertIsDisplayed()
        rule.onNode(hasTestTag("memory-dream-proposal-error-prop-gate-gateconflict") and hasAnyAncestor(hasTestTag("memory-dream-proposal-prop-gate"))).assertExists()
        rule.onNodeWithTag("memory-dream-proposal-${gateTarget.id.raw}").assertIsDisplayed()

        // 422 denied, 403 forbidden and generic failure each have a distinct banner.
        management.approveHandler = { throw MemoryDreamProposalDeniedException() }
        rule.onNodeWithTag("memory-dream-proposal-approve-${conflictTarget.id.raw}").performClick()
        rule.waitForIdle()
        rule.waitUntil(5_000) {
            rule.onAllNodesWithTag("memory-dream-proposal-error-prop-conflict-denied").fetchSemanticsNodes().isNotEmpty()
        }
        management.approveHandler = { throw MemoryDreamProposalForbiddenException() }
        rule.onNodeWithTag("memory-dream-proposal-approve-${conflictTarget.id.raw}").performClick()
        rule.waitForIdle()
        rule.waitUntil(5_000) {
            rule.onAllNodesWithTag("memory-dream-proposal-error-prop-conflict-forbidden").fetchSemanticsNodes().isNotEmpty()
        }
        management.approveHandler = { throw java.io.IOException("network") }
        rule.onNodeWithTag("memory-dream-proposal-approve-${conflictTarget.id.raw}").performClick()
        rule.waitForIdle()
        rule.waitUntil(5_000) {
            rule.onAllNodesWithTag("memory-dream-proposal-error-prop-conflict-failed").fetchSemanticsNodes().isNotEmpty()
        }
        rule.onNodeWithText("This device has read-only access", substring = true).assertDoesNotExist()
        rule.onNodeWithText("Could not update this suggestion. Refresh and try again.").assertIsDisplayed()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1800dp-xhdpi")
    @Test fun doubleClickOnApproveSendsOneDecisionAndShowsLoadingState() {
        val proposal = entityProposal(id = "prop-double")
        val gate = CompletableDeferred<MemoryDreamProposalDecisionResponse?>()
        val management = UiFakeManagement().apply {
            proposalsList = mutableListOf(proposal)
            approveHandler = { id ->
                gate.await()?.also {
                    proposalsList.removeAll { it.id.raw == id }
                }
            }
        }
        render(management) { false }
        waitForProposals()
        val approveTag = "memory-dream-proposal-approve-${proposal.id.raw}"
        rule.onNodeWithTag(approveTag).performTouchInput { click() }
        rule.onNodeWithTag(approveTag).performTouchInput { click() }
        rule.waitForIdle()
        rule.waitUntil(5_000) { management.approveCalls.isNotEmpty() }
        assertEquals(listOf(proposal.id.raw), management.approveCalls)
        rule.onNodeWithTag(approveTag).assertIsNotEnabled()
        rule.onNodeWithTag("memory-dream-proposal-reject-${proposal.id.raw}").assertIsNotEnabled()
        gate.complete(approvedResponse(proposal))
        rule.waitForIdle()
        rule.waitUntil(5_000) {
            rule.onAllNodesWithTag("memory-dream-proposal-${proposal.id.raw}").fetchSemanticsNodes().isEmpty()
        }
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1800dp-xhdpi")
    @Test fun unsupportedHubHidesProposalsSectionWithoutError() {
        val management = UiFakeManagement().apply { proposalsSupported = false }
        render(management) { false }
        rule.waitForIdle()
        rule.onNodeWithText("Waiting to organize").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposals").assertDoesNotExist()
        rule.onNodeWithText("Could not update this suggestion", substring = true).assertDoesNotExist()
    }

    @Config(sdk = [35], qualifiers = "en-w320dp-h2000dp-xhdpi")
    @Test fun narrow320dpLightAndDarkLayoutKeepsProposalsUsableAndFiltersUnsafeSources() {
        val longLabel = "Release Coordination Chat With A Very Long Name"
        val longText = "This is a long before and after sentence that must wrap cleanly on a narrow 320dp screen without clipping any controls."
        val narrow = entityProposal(
            id = "prop-narrow",
            label = longLabel,
            before = longText,
            after = "$longText Updated.",
            regression = regressionSummary(MemoryDreamRegressionGateStatus.Ready, pass = 20, executable = 20),
        )
        val unknown = entityProposal(id = "prop-unknown", label = "Unknown Scope").copy(
            scope = MemoryDreamProposalScope.Unknown("future_scope"),
            status = MemoryDreamProposalStatus.Unknown("future_status"),
            sources = listOf(
                MemoryDreamSource("data:text/html,hi", MemoryDreamSourceKind.Conversation, "Blocked data link"),
            ),
        )
        val management = UiFakeManagement().apply {
            proposalsList = mutableListOf(narrow, unknown)
            regressionCount = 1
        }
        var dark by mutableStateOf(false)
        render(management) { dark }
        waitForProposals()
        rule.onNodeWithTag("memory-dream-proposal-${narrow.id.raw}").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-${unknown.id.raw}").assertIsDisplayed()
        rule.onNodeWithText(longLabel).assertIsDisplayed()
        rule.onNodeWithText("Other suggestion").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-approve-${narrow.id.raw}").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-reject-${narrow.id.raw}").assertIsDisplayed()
        rule.onNodeWithText("Guide").assertIsDisplayed()
        rule.onNodeWithText("Blocked link").assertDoesNotExist()
        val bounds = rule.onNodeWithTag("memory-dream-proposals").getUnclippedBoundsInRoot()
        assertTrue("proposals must fit 320dp width: ${bounds.left}..${bounds.right}", bounds.right <= 320.dp && bounds.left >= 0.dp)

        rule.runOnIdle { dark = true }
        rule.waitForIdle()
        rule.onNodeWithTag("memory-dream-proposals").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-${narrow.id.raw}").assertIsDisplayed()
        rule.onNodeWithText("Replay check passed").assertIsDisplayed()
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1800dp-xhdpi")
    @Test fun globalConfirmationClosesOnContentChangeStatusChangeAndDisappearance() {
        val boundary = boundaryProposal(id = "prop-confirm-ui")
        val policy = MemoryDreamProposalPolicy()
        val stateHolder = mutableStateOf(
            MemoryDreamFeedbackState(proposals = listOf(boundary), proposalsRevision = 1),
        )
        val approved = mutableListOf<MemoryDreamProposal>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    MemoryDreamProposalsSection(
                        state = stateHolder.value,
                        policy = policy,
                        onApprove = { approved += it },
                        onCancel = {},
                        onOpenSource = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        val approveTag = "memory-dream-proposal-approve-${boundary.id.raw}"

        // Same id with changed content closes the dialog.
        rule.onNodeWithTag(approveTag).performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Approve this global boundary?").assertIsDisplayed()
        rule.runOnIdle {
            stateHolder.value = MemoryDreamFeedbackState(
                proposals = listOf(boundary.copy(after = "Changed boundary text.")),
                proposalsRevision = 2,
            )
        }
        rule.waitForIdle()
        rule.onNodeWithText("Approve this global boundary?").assertDoesNotExist()
        assertTrue(approved.isEmpty())

        // Same id with changed status closes the dialog.
        rule.runOnIdle {
            stateHolder.value = MemoryDreamFeedbackState(proposals = listOf(boundary), proposalsRevision = 3)
        }
        rule.waitForIdle()
        rule.onNodeWithTag(approveTag).performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Approve this global boundary?").assertIsDisplayed()
        rule.runOnIdle {
            stateHolder.value = MemoryDreamFeedbackState(
                proposals = listOf(boundary.copy(status = MemoryDreamProposalStatus.Approved)),
                proposalsRevision = 4,
            )
        }
        rule.waitForIdle()
        rule.onNodeWithText("Approve this global boundary?").assertDoesNotExist()

        // Disappearing and reappearing the same proposal keeps the dialog closed.
        rule.runOnIdle {
            stateHolder.value = MemoryDreamFeedbackState(proposals = listOf(boundary), proposalsRevision = 5)
        }
        rule.waitForIdle()
        rule.onNodeWithTag(approveTag).performClick()
        rule.waitForIdle()
        rule.onNodeWithText("Approve this global boundary?").assertIsDisplayed()
        rule.runOnIdle {
            stateHolder.value = MemoryDreamFeedbackState(proposals = emptyList(), proposalsRevision = 6)
        }
        rule.waitForIdle()
        rule.onNodeWithText("Approve this global boundary?").assertDoesNotExist()
        rule.runOnIdle {
            stateHolder.value = MemoryDreamFeedbackState(proposals = listOf(boundary), proposalsRevision = 7)
        }
        rule.waitForIdle()
        rule.onNodeWithText("Approve this global boundary?").assertDoesNotExist()
        assertTrue(approved.isEmpty())
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h1800dp-xhdpi")
    @Test fun unknownScopePendingProposalShowsButDisablesApprove() {
        val unknown = entityProposal(id = "prop-unknown-scope-ui").copy(
            scope = MemoryDreamProposalScope.Unknown("future_scope"),
            status = MemoryDreamProposalStatus.Pending,
        )
        val stateHolder = mutableStateOf(
            MemoryDreamFeedbackState(proposals = listOf(unknown), proposalsRevision = 1),
        )
        val approved = mutableListOf<MemoryDreamProposal>()
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    MemoryDreamProposalsSection(
                        state = stateHolder.value,
                        policy = MemoryDreamProposalPolicy(),
                        onApprove = { approved += it },
                        onCancel = {},
                        onOpenSource = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        rule.onNodeWithTag("memory-dream-proposal-${unknown.id.raw}").assertIsDisplayed()
        rule.onNodeWithText("Other suggestion").assertIsDisplayed()
        rule.onNodeWithTag("memory-dream-proposal-approve-${unknown.id.raw}").assertIsNotEnabled()
        rule.onNodeWithTag("memory-dream-proposal-reject-${unknown.id.raw}").assertIsDisplayed()
        assertTrue(approved.isEmpty())
    }

    @Config(sdk = [35], qualifiers = "en-w360dp-h2200dp-xhdpi")
    @Test fun sameErrorTypeRendersInsideEachProposalCardWithUniqueTags() {
        val first = entityProposal(id = "prop-err-a", label = "Alpha Chat")
        val second = entityProposal(id = "prop-err-b", label = "Beta Chat")
        val stateHolder = mutableStateOf(
            MemoryDreamFeedbackState(
                proposals = listOf(first, second),
                proposalErrors = mapOf(
                    first.id.raw to MemoryDreamProposalError.Forbidden,
                    second.id.raw to MemoryDreamProposalError.Forbidden,
                ),
                proposalsRevision = 1,
            ),
        )
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Box(Modifier.fillMaxSize().background(PersonaTheme.palette.background)) {
                    MemoryDreamProposalsSection(
                        state = stateHolder.value,
                        policy = MemoryDreamProposalPolicy(),
                        onApprove = {},
                        onCancel = {},
                        onOpenSource = {},
                    )
                }
            }
        }
        rule.waitForIdle()
        val tagA = "memory-dream-proposal-error-prop-err-a-forbidden"
        val tagB = "memory-dream-proposal-error-prop-err-b-forbidden"
        rule.onAllNodesWithTag(tagA).assertCountEquals(1)
        rule.onAllNodesWithTag(tagB).assertCountEquals(1)
        rule.onNode(hasTestTag(tagA) and hasAnyAncestor(hasTestTag("memory-dream-proposal-prop-err-a"))).assertExists()
        rule.onNode(hasTestTag(tagB) and hasAnyAncestor(hasTestTag("memory-dream-proposal-prop-err-b"))).assertExists()
        rule.onAllNodesWithText(
            "This device has read-only access and cannot approve or reject memory suggestions.",
        ).assertCountEquals(2)

        // Once the authoritative list removes a proposal, no orphan error or empty section remains.
        rule.runOnIdle {
            stateHolder.value = MemoryDreamFeedbackState(proposals = emptyList(), proposalErrors = emptyMap(), proposalsRevision = 2)
        }
        rule.waitForIdle()
        rule.onNodeWithTag("memory-dream-proposals").assertDoesNotExist()
        rule.onNodeWithTag(tagA).assertDoesNotExist()
        rule.onNodeWithTag(tagB).assertDoesNotExist()
    }
}
