package persona.module.knowledge

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import org.junit.After
import org.junit.Assert.*
import org.junit.Before
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.api.*
import persona.core.designsystem.UiText
import java.io.IOException

@OptIn(ExperimentalCoroutinesApi::class)
class ProjectMemoryViewModelTest {
    private val mainDispatcher = StandardTestDispatcher()

    @Before fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After fun tearDown() {
        Dispatchers.resetMain()
    }

    @Test fun oldHub404And405And501AndUnsupportedSilentlyHideWithoutError() = runTest(mainDispatcher) {
        val cases: List<Exception> = listOf(
            MemoryHubFailure(404, "not_found"),
            MemoryHubFailure(405, "method_not_allowed"),
            MemoryHubFailure(501, "not_implemented"),
            UnsupportedOperationException("Project memory unavailable"),
        )
        for (failure in cases) {
            val repo = MemoryFakeRepo().apply { nextGetFailure = failure }
            val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
            val vm = KnowledgeDetailViewModel(KnowledgeKind.Projects, "weather", conn, MemoryDummySender)
            val job = launch { vm.page.collect {} }
            advanceUntilIdle()

            val state = vm.projectMemory.value
            assertEquals(ProjectMemoryPhase.Unavailable, state.phase)
            assertFalse(state.sectionVisible)
            assertNull(state.loadError)
            assertNull(state.refreshError)
            assertTrue(state.records.isEmpty())
            job.cancel()
        }
    }

    @Test fun realErrors403And5xxAndNetworkExposeErrorAndRecoverOnRetry() = runTest(mainDispatcher) {
        val cases = listOf(
            MemoryHubFailure(403, "forbidden") to R.string.knowledge_ui_forbidden,
            MemoryHubFailure(500, "internal") to R.string.knowledge_ui_unreadable,
            IOException("offline") to R.string.knowledge_ui_unreachable,
        )
        for ((failure, expectedRes) in cases) {
            val repo = MemoryFakeRepo().apply { nextGetFailure = failure }
            val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
            val vm = KnowledgeDetailViewModel(KnowledgeKind.Projects, "weather", conn, MemoryDummySender)
            val job = launch { vm.page.collect {} }
            advanceUntilIdle()

            val failed = vm.projectMemory.value
            assertEquals(ProjectMemoryPhase.Error, failed.phase)
            assertTrue(failed.sectionVisible)
            assertEquals(UiText.Res(expectedRes), failed.loadError)

            vm.refreshProjectMemory()
            advanceUntilIdle()
            val recovered = vm.projectMemory.value
            assertEquals(ProjectMemoryPhase.Ready, recovered.phase)
            assertNull(recovered.loadError)
            assertEquals(listOf("dec-1", "pit-1"), recovered.records.map { it.id })

            // Refresh failure after Ready preserves loaded records and surfaces refreshError
            repo.nextGetFailure = failure
            vm.refreshProjectMemory()
            advanceUntilIdle()
            val refreshFailed = vm.projectMemory.value
            assertEquals(ProjectMemoryPhase.Ready, refreshFailed.phase)
            assertEquals(listOf("dec-1", "pit-1"), refreshFailed.records.map { it.id })
            assertEquals(UiText.Res(expectedRes), refreshFailed.refreshError)

            // Subsequent successful refresh clears refreshError
            vm.refreshProjectMemory()
            advanceUntilIdle()
            assertNull(vm.projectMemory.value.refreshError)
            job.cancel()
        }
    }

    @Test fun retireValidatesReasonLimitAdoptsAuthoritativeListAndHandlesIdempotentAnd404() = runTest(mainDispatcher) {
        val repo = MemoryFakeRepo()
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val vm = KnowledgeDetailViewModel(KnowledgeKind.Projects, "weather", conn, MemoryDummySender)
        val job = launch { vm.page.collect {} }
        advanceUntilIdle()

        val first = vm.projectMemory.value.records.first()
        vm.openRetireMemory(first)
        assertTrue(vm.projectMemory.value.canConfirmRetire)

        vm.updateRetireMemoryReason("a".repeat(MEMORY_REASON_MAX + 1))
        assertTrue(vm.projectMemory.value.reasonOverLimit)
        assertFalse(vm.projectMemory.value.canConfirmRetire)

        vm.updateRetireMemoryReason("Superseded by v2 spec")
        assertFalse(vm.projectMemory.value.reasonOverLimit)
        assertTrue(vm.projectMemory.value.canConfirmRetire)

        vm.confirmRetireMemory()
        advanceUntilIdle()
        assertEquals("dec-1" to "Superseded by v2 spec", repo.lastRetired)
        assertNull(vm.projectMemory.value.retiring)
        assertEquals(listOf("pit-1"), vm.projectMemory.value.records.map { it.id })
        assertNull(vm.projectMemory.value.notice)

        // Idempotent Already status closes dialog, updates records, and shows calm notice
        repo.nextRetireOutcome = ProjectMemoryRetireResult.Retired(
            status = ProjectMemoryRetireStatus.Already,
            records = listOf(ProjectMemoryRecord("out-3", ProjectMemoryKind.Outcome, "Synced from server")),
        )
        vm.openRetireMemory(vm.projectMemory.value.records.single())
        vm.confirmRetireMemory()
        advanceUntilIdle()
        assertNull(vm.projectMemory.value.retiring)
        assertEquals(listOf("out-3"), vm.projectMemory.value.records.map { it.id })
        assertEquals(UiText.Res(R.string.knowledge_ui_memory_already_retired), vm.projectMemory.value.notice)

        // 404 NotFound closes dialog, sets notice, and reconciles via GET
        repo.records = listOf(ProjectMemoryRecord("out-4", ProjectMemoryKind.Outcome, "Refreshed after 404"))
        repo.nextRetireOutcome = ProjectMemoryRetireResult.NotFound("memory record gone")
        vm.openRetireMemory(vm.projectMemory.value.records.single())
        vm.confirmRetireMemory()
        advanceUntilIdle()
        assertNull(vm.projectMemory.value.retiring)
        assertEquals(listOf("out-4"), vm.projectMemory.value.records.map { it.id })
        assertEquals(UiText.Res(R.string.knowledge_ui_memory_already_retired), vm.projectMemory.value.notice)
        job.cancel()
    }

    @Test fun inFlightGetIsCancelledAndFencedSoRetiredRecordCannotResurrect() = runTest(mainDispatcher) {
        val repo = MemoryFakeRepo()
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val vm = KnowledgeDetailViewModel(KnowledgeKind.Projects, "weather", conn, MemoryDummySender)
        val job = launch { vm.page.collect {} }
        advanceUntilIdle()
        assertEquals(listOf("dec-1", "pit-1"), vm.projectMemory.value.records.map { it.id })

        // Start a slow GET that ignores cancellation to prove BOTH coroutine cancellation AND epoch fencing hold.
        val slowGetGate = CompletableDeferred<ProjectMemoryList>()
        repo.slowGetResult = slowGetGate
        vm.refreshProjectMemory()
        advanceUntilIdle()

        // While slow GET is in flight, start retiring dec-1 with a gated DELETE.
        val retireGate = CompletableDeferred<ProjectMemoryRetireResult>()
        repo.retireGate = retireGate
        vm.openRetireMemory(vm.projectMemory.value.records.first())
        vm.confirmRetireMemory()
        advanceUntilIdle()
        assertTrue(vm.projectMemory.value.retireBusy)
        assertEquals(listOf("pit-1"), vm.projectMemory.value.records.map { it.id })

        // Slow GET resolves mid-DELETE with stale [dec-1, pit-1] -> must NOT resurrect dec-1.
        slowGetGate.complete(ProjectMemoryList(records = repo.records))
        advanceUntilIdle()
        assertEquals(listOf("pit-1"), vm.projectMemory.value.records.map { it.id })
        assertTrue(vm.projectMemory.value.retireBusy)

        // Concurrent refreshProjectMemory() while retireBusy is true is ignored.
        val getCountBefore = repo.getCalls
        vm.refreshProjectMemory()
        advanceUntilIdle()
        assertEquals(getCountBefore, repo.getCalls)

        // Complete DELETE with authoritative [pit-1].
        retireGate.complete(
            ProjectMemoryRetireResult.Retired(
                status = ProjectMemoryRetireStatus.Created,
                records = listOf(repo.records[1]),
            ),
        )
        advanceUntilIdle()
        assertFalse(vm.projectMemory.value.retireBusy)
        assertNull(vm.projectMemory.value.retiring)
        assertEquals(listOf("pit-1"), vm.projectMemory.value.records.map { it.id })
        job.cancel()
    }

    @Test fun slowGetSettlingAfterDeleteFailureCannotOverwriteRollbackOrError() = runTest(mainDispatcher) {
        val repo = MemoryFakeRepo()
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val vm = KnowledgeDetailViewModel(KnowledgeKind.Projects, "weather", conn, MemoryDummySender)
        val job = launch { vm.page.collect {} }
        advanceUntilIdle()

        // Launch a slow GET returning an outdated single-item list.
        val slowGetGate = CompletableDeferred<ProjectMemoryList>()
        repo.slowGetResult = slowGetGate
        vm.refreshProjectMemory()
        advanceUntilIdle()

        // Attempt retire that fails with 403 kb_read_only.
        repo.nextRetireFailure = MemoryHubFailure(403, "kb_read_only")
        vm.openRetireMemory(vm.projectMemory.value.records.first())
        vm.confirmRetireMemory()
        advanceUntilIdle()

        // Rollback preserves [dec-1, pit-1], keeps dialog open, and surfaces read-only failure.
        assertEquals(listOf("dec-1", "pit-1"), vm.projectMemory.value.records.map { it.id })
        assertNotNull(vm.projectMemory.value.retiring)
        assertFalse(vm.projectMemory.value.retireBusy)
        assertNotNull(vm.projectMemory.value.retireError)

        // Late slow GET resolves AFTER failure -> must be discarded by sequence fence.
        slowGetGate.complete(ProjectMemoryList(records = listOf(ProjectMemoryRecord("stale-0", ProjectMemoryKind.Outcome, "Stale"))))
        advanceUntilIdle()
        assertEquals(listOf("dec-1", "pit-1"), vm.projectMemory.value.records.map { it.id })
        assertNotNull(vm.projectMemory.value.retiring)
        assertNotNull(vm.projectMemory.value.retireError)
        job.cancel()
    }

    @Test fun lastRecordRetireKeepsDialogAndSectionMountedWhileBusyAndRecoversAfterFailure() = runTest(mainDispatcher) {
        val onlyRecord = ProjectMemoryRecord(
            id = "pit-only",
            type = ProjectMemoryKind.Pitfall,
            text = "Only active memory record.",
            recordedAt = "2026-12-27T05:00:00Z",
        )
        val repo = MemoryFakeRepo(initialRecords = listOf(onlyRecord))
        val conn = object : KnowledgeConnection { override val current = MutableStateFlow<KnowledgeRepository?>(repo) }
        val vm = KnowledgeDetailViewModel(KnowledgeKind.Projects, "weather", conn, MemoryDummySender)
        val job = launch { vm.page.collect {} }
        advanceUntilIdle()
        assertEquals(listOf("pit-only"), vm.projectMemory.value.records.map { it.id })

        val gate = CompletableDeferred<ProjectMemoryRetireResult>()
        repo.retireGate = gate
        vm.openRetireMemory(onlyRecord)
        vm.confirmRetireMemory()
        advanceUntilIdle()

        // Optimistically empty, yet section and dialog MUST stay mounted in busy state.
        val busy = vm.projectMemory.value
        assertTrue(busy.records.isEmpty())
        assertEquals(onlyRecord, busy.retiring)
        assertTrue(busy.retireBusy)
        assertTrue(busy.sectionVisible)

        // Attempting to close while busy is ignored.
        vm.closeRetireMemory()
        assertEquals(onlyRecord, vm.projectMemory.value.retiring)

        // Failure rolls back to [pit-only] and keeps dialog mounted with error for retry.
        gate.completeExceptionally(MemoryHubFailure(500, "internal"))
        advanceUntilIdle()
        val failed = vm.projectMemory.value
        assertEquals(listOf("pit-only"), failed.records.map { it.id })
        assertEquals(onlyRecord, failed.retiring)
        assertFalse(failed.retireBusy)
        assertNotNull(failed.retireError)
        assertTrue(failed.sectionVisible)

        // Retry succeeds -> closes dialog and hides empty section cleanly.
        repo.retireGate = null
        vm.confirmRetireMemory()
        advanceUntilIdle()
        val done = vm.projectMemory.value
        assertNull(done.retiring)
        assertFalse(done.retireBusy)
        assertNull(done.retireError)
        assertTrue(done.records.isEmpty())
        assertFalse(done.sectionVisible)
        job.cancel()
    }
}

private class MemoryHubFailure(override val status: Int?, override val code: String? = null) :
    Exception("hub answered $status"), HubCodedFailure

private object MemoryDummySender : MainConversationSender {
    override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
    override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
}

private class MemoryFakeRepo(
    initialRecords: List<ProjectMemoryRecord> = listOf(
        ProjectMemoryRecord("dec-1", ProjectMemoryKind.Decision, "Keep API backwards compatible.", "2026-12-27T06:00:00Z"),
        ProjectMemoryRecord("pit-1", ProjectMemoryKind.Pitfall, "Check URL encoding on legacy ids.", "2026-12-26T08:00:00Z"),
    ),
) : KnowledgeRepository {
    override val scope = HubScope("demo", "memory")
    var records: List<ProjectMemoryRecord> = initialRecords
    var getCalls = 0
    var nextGetFailure: Exception? = null
    var slowGetResult: CompletableDeferred<ProjectMemoryList>? = null
    var retireGate: CompletableDeferred<ProjectMemoryRetireResult>? = null
    var nextRetireOutcome: ProjectMemoryRetireResult? = null
    var nextRetireFailure: Exception? = null
    var lastRetired: Pair<String, String>? = null

    override suspend fun list(kind: KnowledgeKind, tag: String?): KnowledgeList = KnowledgeList()

    override suspend fun detail(kind: KnowledgeKind, id: String): KnowledgeDetail = entry(kind, id).detail

    override suspend fun entry(kind: KnowledgeKind, id: String): KnowledgeDetailResponse = KnowledgeDetailResponse(
        detail = KnowledgeDetail(
            kind = kind.wire,
            id = id,
            path = "data/${kind.wire}/$id",
            meta = buildJsonObject {
                put("id", id)
                put("name", "Weather Release")
            },
        ),
    )

    override suspend fun search(query: String): List<KnowledgeHit> = emptyList()

    override suspend fun projectLessons(projectId: String): ProjectLessonsList = ProjectLessonsList()

    override suspend fun projectMemory(projectId: String): ProjectMemoryList {
        getCalls++
        slowGetResult?.let { gate ->
            slowGetResult = null
            // Simulate a slow network callback that returns even if cancellation racing occurs.
            return gate.await()
        }
        nextGetFailure?.let { err ->
            nextGetFailure = null
            throw err
        }
        return ProjectMemoryList(records = records)
    }

    override suspend fun retireProjectMemory(
        projectId: String,
        recordId: String,
        reason: String,
    ): ProjectMemoryRetireResult {
        lastRetired = recordId to reason
        retireGate?.let { gate ->
            return gate.await()
        }
        nextRetireFailure?.let { err ->
            nextRetireFailure = null
            throw err
        }
        nextRetireOutcome?.let { outcome ->
            nextRetireOutcome = null
            if (outcome is ProjectMemoryRetireResult.Retired) {
                records = outcome.records
            }
            return outcome
        }
        records = records.filterNot { it.id == recordId }
        return ProjectMemoryRetireResult.Retired(
            status = ProjectMemoryRetireStatus.Created,
            record = ProjectMemoryTombstone(id = "memory-retired-1", supersedesId = recordId, reason = reason),
            records = records,
        )
    }
}
