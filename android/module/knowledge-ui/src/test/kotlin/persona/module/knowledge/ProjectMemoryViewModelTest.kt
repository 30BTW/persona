package persona.module.knowledge

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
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
import persona.core.contracts.Hello
import persona.core.contracts.HubScope
import persona.core.contracts.MeetingLiveEvent
import persona.core.contracts.ServerEvent
import persona.core.contracts.api.*
import persona.core.designsystem.UiText
import java.io.IOException
import java.util.Locale
import kotlin.coroutines.resume
import kotlin.coroutines.suspendCoroutine
import kotlin.coroutines.resumeWithException
import kotlin.random.Random

@OptIn(ExperimentalCoroutinesApi::class)
class ProjectMemoryViewModelTest {
    private val mainDispatcher = StandardTestDispatcher()

    @Before fun setUp() {
        Dispatchers.setMain(mainDispatcher)
    }

    @After fun tearDown() {
        Dispatchers.resetMain()
    }

    private fun memoryConnection(
        repo: MemoryFakeRepo,
        events: MutableSharedFlow<ServerEvent> = MutableSharedFlow(extraBufferCapacity = 8),
    ): KnowledgeConnection = object : KnowledgeConnection {
        override val current = MutableStateFlow<KnowledgeRepository?>(repo)
        override val events = events
    }

    private fun TestScope.startMemoryVm(
        repo: MemoryFakeRepo,
        events: MutableSharedFlow<ServerEvent> = MutableSharedFlow(extraBufferCapacity = 8),
    ): Pair<KnowledgeDetailViewModel, kotlinx.coroutines.Job> {
        val vm = KnowledgeDetailViewModel(KnowledgeKind.Projects, "project-alpha", memoryConnection(repo, events), MemoryDummySender)
        val job = launch { vm.page.collect {} }
        advanceUntilIdle()
        vm.setPageVisible(true)
        return vm to job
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
            val vm = KnowledgeDetailViewModel(KnowledgeKind.Projects, "project-alpha", memoryConnection(repo), MemoryDummySender)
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
            val (vm, job) = startMemoryVm(repo)

            val failed = vm.projectMemory.value
            assertEquals(ProjectMemoryPhase.Error, failed.phase)
            assertTrue(failed.sectionVisible)
            assertEquals(UiText.Res(expectedRes), failed.loadError)

            vm.refreshProjectMemory()
            advanceUntilIdle()
            val recovered = vm.projectMemory.value
            assertEquals(ProjectMemoryPhase.Ready, recovered.phase)
            assertNull(recovered.loadError)
            assertEquals(listOf("decision-1", "pitfall-1"), recovered.records.map { it.id })

            // Refresh failure after Ready preserves loaded records and surfaces refreshError
            repo.nextGetFailure = failure
            vm.refreshProjectMemory()
            advanceUntilIdle()
            val refreshFailed = vm.projectMemory.value
            assertEquals(ProjectMemoryPhase.Ready, refreshFailed.phase)
            assertEquals(listOf("decision-1", "pitfall-1"), refreshFailed.records.map { it.id })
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
        val (vm, job) = startMemoryVm(repo)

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
        assertEquals("decision-1" to "Superseded by v2 spec", repo.lastRetired)
        assertNull(vm.projectMemory.value.retiring)
        assertEquals(listOf("pitfall-1"), vm.projectMemory.value.records.map { it.id })
        assertNull(vm.projectMemory.value.notice)

        // Idempotent Already status closes dialog, updates records, and shows calm notice
        repo.nextRetireOutcome = ProjectMemoryRetireResult.Retired(
            status = ProjectMemoryRetireStatus.Already,
            records = listOf(ProjectMemoryRecord("outcome-1", ProjectMemoryKind.Outcome, "Synced from server")),
        )
        vm.openRetireMemory(vm.projectMemory.value.records.single())
        vm.confirmRetireMemory()
        advanceUntilIdle()
        assertNull(vm.projectMemory.value.retiring)
        assertEquals(listOf("outcome-1"), vm.projectMemory.value.records.map { it.id })
        assertEquals(UiText.Res(R.string.knowledge_ui_memory_already_retired), vm.projectMemory.value.notice)

        // 404 NotFound closes dialog, sets notice, and reconciles via one authoritative GET
        repo.records = listOf(ProjectMemoryRecord("outcome-2", ProjectMemoryKind.Outcome, "Refreshed after 404"))
        repo.nextRetireOutcome = ProjectMemoryRetireResult.NotFound("memory record gone")
        vm.openRetireMemory(vm.projectMemory.value.records.single())
        vm.confirmRetireMemory()
        advanceUntilIdle()
        assertNull(vm.projectMemory.value.retiring)
        assertEquals(listOf("outcome-2"), vm.projectMemory.value.records.map { it.id })
        assertEquals(UiText.Res(R.string.knowledge_ui_memory_already_retired), vm.projectMemory.value.notice)
        job.cancel()
    }

    @Test fun foregroundResumeAndReconnectHelloRefreshProjectMemory() = runTest(mainDispatcher) {
        val repo = MemoryFakeRepo()
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val vm = KnowledgeDetailViewModel(KnowledgeKind.Projects, "project-alpha", memoryConnection(repo, events), MemoryDummySender)
        val job = launch { vm.page.collect {} }
        advanceUntilIdle()
        vm.setPageVisible(true)
        assertEquals(1, repo.getCalls)

        repo.records = repo.records + ProjectMemoryRecord("outcome-2", ProjectMemoryKind.Outcome, "Added on the hub")
        vm.onForegroundResume()
        advanceUntilIdle()
        assertEquals(2, repo.getCalls)
        assertEquals(listOf("decision-1", "pitfall-1", "outcome-2"), vm.projectMemory.value.records.map { it.id })

        repo.records = repo.records + ProjectMemoryRecord("decision-2", ProjectMemoryKind.Decision, "Added after reconnect")
        events.emit(Hello(protocol = 1))
        advanceUntilIdle()
        assertEquals(3, repo.getCalls)
        assertEquals(
            listOf("decision-1", "pitfall-1", "outcome-2", "decision-2"),
            vm.projectMemory.value.records.map { it.id },
        )

        // Other hub events do not trigger project memory reads.
        events.emit(MeetingLiveEvent("other", changed = listOf("room"), revs = mapOf("room" to 1)))
        advanceUntilIdle()
        assertEquals(3, repo.getCalls)
        job.cancel()
    }

    @Test fun hiddenBackStackPageIgnoresSharedHelloWhileVisiblePageRefreshesOnce() = runTest(mainDispatcher) {
        val sharedEvents = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val repoA = MemoryFakeRepo()
        val repoB = MemoryFakeRepo(
            initialRecords = listOf(ProjectMemoryRecord("beta-1", ProjectMemoryKind.Outcome, "Beta memory record.")),
        )
        val hidden = KnowledgeDetailViewModel(
            KnowledgeKind.Projects,
            "project-alpha",
            memoryConnection(repoA, sharedEvents),
            MemoryDummySender,
        )
        val visible = KnowledgeDetailViewModel(
            KnowledgeKind.Projects,
            "project-beta",
            memoryConnection(repoB, sharedEvents),
            MemoryDummySender,
        )
        val hiddenJob = launch { hidden.page.collect {} }
        val visibleJob = launch { visible.page.collect {} }
        advanceUntilIdle()
        hidden.setPageVisible(true)
        hidden.setPageVisible(false)
        visible.setPageVisible(true)
        val hiddenBefore = repoA.getCalls
        val visibleBefore = repoB.getCalls

        // A hidden back-stack page stays quiet for foreground and shared Hello triggers alike.
        repoA.records = repoA.records + ProjectMemoryRecord("alpha-2", ProjectMemoryKind.Outcome, "Hidden page write")
        repoB.records = repoB.records + ProjectMemoryRecord("beta-2", ProjectMemoryKind.Decision, "Visible page write")
        hidden.onForegroundResume()
        sharedEvents.emit(Hello(protocol = 1))
        advanceUntilIdle()
        assertEquals(hiddenBefore, repoA.getCalls)
        assertEquals(listOf("decision-1", "pitfall-1"), hidden.projectMemory.value.records.map { it.id })
        assertEquals(visibleBefore + 1, repoB.getCalls)
        assertEquals(listOf("beta-1", "beta-2"), visible.projectMemory.value.records.map { it.id })

        // Returning the hidden page to the resumed foreground catches up once without another Hello.
        hidden.setPageVisible(true)
        advanceUntilIdle()
        assertEquals(hiddenBefore + 1, repoA.getCalls)
        assertEquals(listOf("decision-1", "pitfall-1", "alpha-2"), hidden.projectMemory.value.records.map { it.id })
        hiddenJob.cancel()
        visibleJob.cancel()
    }

    @Test fun hiddenDisposedPageRecomposedCatchesUpOnReturnWithoutNewHello() = runTest(mainDispatcher) {
        for (helloWhileHidden in listOf(false, true)) {
            val repo = MemoryFakeRepo()
            val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
            val vm = KnowledgeDetailViewModel(
                KnowledgeKind.Projects,
                "project-alpha",
                memoryConnection(repo, events),
                MemoryDummySender,
            )
            val job = launch { vm.page.collect {} }
            advanceUntilIdle()
            // First entry and first resumed binding must not double-fetch.
            vm.setPageVisible(true)
            advanceUntilIdle()
            assertEquals(1, repo.getCalls)
            assertEquals(listOf("decision-1", "pitfall-1"), vm.projectMemory.value.records.map { it.id })

            // Hide and leave composition; the catch-up flag must survive in the gate/view model.
            vm.setPageVisible(false)
            advanceUntilIdle()
            repo.records = repo.records + ProjectMemoryRecord("outcome-2", ProjectMemoryKind.Outcome, "Written while hidden")
            if (helloWhileHidden) {
                events.emit(Hello(protocol = 1))
                advanceUntilIdle()
            }
            assertEquals(1, repo.getCalls)

            // Recompose and become visible again: one catch-up read runs without another Hello.
            vm.setPageVisible(true)
            advanceUntilIdle()
            assertEquals(2, repo.getCalls)
            assertEquals(
                listOf("decision-1", "pitfall-1", "outcome-2"),
                vm.projectMemory.value.records.map { it.id },
            )
            job.cancel()
        }
    }

    @Test fun foregroundResumeAndHelloOverlapCoalescesIntoSingleInFlightReadAndTailRefresh() = runTest(mainDispatcher) {
        val repo = MemoryFakeRepo()
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val vm = KnowledgeDetailViewModel(
            KnowledgeKind.Projects,
            "project-alpha",
            memoryConnection(repo, events),
            MemoryDummySender,
        )
        val job = launch { vm.page.collect {} }
        advanceUntilIdle()
        vm.setPageVisible(true)
        assertEquals(1, repo.getCalls)

        // The slow GET pins the old snapshot before the hub gains a new write.
        val staleSnapshot = repo.records
        val slowGate = CompletableDeferred<ProjectMemoryList>()
        repo.slowGetResult = slowGate
        vm.onForegroundResume()
        advanceUntilIdle()
        assertEquals(2, repo.getCalls)

        repo.records = repo.records + ProjectMemoryRecord("outcome-2", ProjectMemoryKind.Outcome, "Visible overlap write")
        // Reconnect Hello and another foreground refresh arrive while the first GET is still in flight.
        events.emit(Hello(protocol = 1))
        vm.onForegroundResume()
        vm.refreshProjectMemory()
        advanceUntilIdle()
        assertEquals(2, repo.getCalls)

        // Settling the old GET must run exactly one serial tail refresh and deliver the new write.
        slowGate.complete(ProjectMemoryList(records = staleSnapshot))
        advanceUntilIdle()
        assertEquals(3, repo.getCalls)
        assertEquals(listOf("decision-1", "pitfall-1", "outcome-2"), vm.projectMemory.value.records.map { it.id })
        job.cancel()
    }

    @Test fun visibilityAndCoalesceGateMutantsAreKilledByRegressionScenarios() = runTest(mainDispatcher) {
        val hiddenEvents = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val hiddenRepo = MemoryFakeRepo()
        val hiddenVm = KnowledgeDetailViewModel(
            KnowledgeKind.Projects,
            "project-alpha",
            memoryConnection(hiddenRepo, hiddenEvents),
            MemoryDummySender,
            memoryGate = IgnorePageVisibilityGate(),
        )
        val hiddenJob = launch { hiddenVm.page.collect {} }
        advanceUntilIdle()
        hiddenVm.setPageVisible(false)
        val hiddenBefore = hiddenRepo.getCalls
        hiddenEvents.emit(Hello(protocol = 1))
        advanceUntilIdle()
        assertEquals(hiddenBefore + 1, hiddenRepo.getCalls)
        hiddenJob.cancel()

        val overlapEvents = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val overlapRepo = MemoryFakeRepo()
        val overlapVm = KnowledgeDetailViewModel(
            KnowledgeKind.Projects,
            "project-alpha",
            memoryConnection(overlapRepo, overlapEvents),
            MemoryDummySender,
            memoryGate = NoCoalesceGate(),
        )
        val overlapJob = launch { overlapVm.page.collect {} }
        advanceUntilIdle()
        overlapVm.setPageVisible(true)
        val slowGate = CompletableDeferred<ProjectMemoryList>()
        overlapRepo.slowGetResult = slowGate
        overlapVm.onForegroundResume()
        advanceUntilIdle()
        val overlapBefore = overlapRepo.getCalls
        overlapEvents.emit(Hello(protocol = 1))
        advanceUntilIdle()
        assertEquals(overlapBefore + 1, overlapRepo.getCalls)
        slowGate.complete(ProjectMemoryList(records = overlapRepo.records))
        advanceUntilIdle()
        overlapJob.cancel()
    }

    @Test fun refreshDuringRetireIsQueuedAndRunsOneAuthoritativeRefreshAfterSettle() = runTest(mainDispatcher) {
        val repo = MemoryFakeRepo()
        val (vm, job) = startMemoryVm(repo)
        assertEquals(listOf("decision-1", "pitfall-1"), vm.projectMemory.value.records.map { it.id })

        val retireGate = CompletableDeferred<ProjectMemoryRetireResult>()
        repo.retireGate = retireGate
        vm.openRetireMemory(vm.projectMemory.value.records.first())
        vm.confirmRetireMemory()
        advanceUntilIdle()
        assertTrue(vm.projectMemory.value.retireBusy)
        assertEquals(listOf("pitfall-1"), vm.projectMemory.value.records.map { it.id })
        val getsBefore = repo.getCalls

        // Multiple refresh triggers while busy are coalesced into one queued catch-up read.
        vm.refreshProjectMemory()
        vm.refreshProjectMemory()
        vm.onForegroundResume()
        advanceUntilIdle()
        assertEquals(getsBefore, repo.getCalls)
        assertTrue(vm.projectMemory.value.retireBusy)

        // The hub gains an external write while the DELETE is in flight; the DELETE answer is the older snapshot.
        val surviving = repo.records.first { it.id == "pitfall-1" }
        repo.records = listOf(surviving, ProjectMemoryRecord("outcome-2", ProjectMemoryKind.Outcome, "External write during retire"))
        retireGate.complete(
            ProjectMemoryRetireResult.Retired(
                status = ProjectMemoryRetireStatus.Created,
                records = listOf(surviving),
            ),
        )
        advanceUntilIdle()
        assertFalse(vm.projectMemory.value.retireBusy)
        assertNull(vm.projectMemory.value.retiring)
        assertEquals(getsBefore + 1, repo.getCalls)
        assertEquals(listOf("pitfall-1", "outcome-2"), vm.projectMemory.value.records.map { it.id })
        job.cancel()
    }

    @Test fun inFlightGetIsCancelledAndFencedSoRetiredRecordCannotResurrect() = runTest(mainDispatcher) {
        val repo = MemoryFakeRepo()
        val (vm, job) = startMemoryVm(repo)
        assertEquals(listOf("decision-1", "pitfall-1"), vm.projectMemory.value.records.map { it.id })

        // Start a slow GET that ignores cancellation to prove BOTH coroutine cancellation AND epoch fencing hold.
        val slowGetGate = CompletableDeferred<ProjectMemoryList>()
        repo.slowGetResult = slowGetGate
        vm.refreshProjectMemory()
        advanceUntilIdle()

        // While slow GET is in flight, start retiring decision-1 with a gated DELETE.
        val retireGate = CompletableDeferred<ProjectMemoryRetireResult>()
        repo.retireGate = retireGate
        vm.openRetireMemory(vm.projectMemory.value.records.first())
        vm.confirmRetireMemory()
        advanceUntilIdle()
        assertTrue(vm.projectMemory.value.retireBusy)
        assertEquals(listOf("pitfall-1"), vm.projectMemory.value.records.map { it.id })

        // Slow GET resolves mid-DELETE with stale [decision-1, pitfall-1] -> must NOT resurrect decision-1.
        slowGetGate.complete(ProjectMemoryList(records = repo.records))
        advanceUntilIdle()
        assertEquals(listOf("pitfall-1"), vm.projectMemory.value.records.map { it.id })
        assertTrue(vm.projectMemory.value.retireBusy)

        // Refresh while busy is remembered and NOT executed while the DELETE owns the section.
        val getCountBefore = repo.getCalls
        vm.refreshProjectMemory()
        advanceUntilIdle()
        assertEquals(getCountBefore, repo.getCalls)

        // Complete DELETE with authoritative [pitfall-1]; one queued catch-up GET runs after settle.
        repo.records = listOf(repo.records[1])
        retireGate.complete(
            ProjectMemoryRetireResult.Retired(
                status = ProjectMemoryRetireStatus.Created,
                records = listOf(repo.records.single()),
            ),
        )
        advanceUntilIdle()
        assertFalse(vm.projectMemory.value.retireBusy)
        assertNull(vm.projectMemory.value.retiring)
        assertEquals(getCountBefore + 1, repo.getCalls)
        assertEquals(listOf("pitfall-1"), vm.projectMemory.value.records.map { it.id })
        job.cancel()
    }

    @Test fun slowGetSettlingAfterDeleteFailureCannotOverwriteRollbackOrError() = runTest(mainDispatcher) {
        val repo = MemoryFakeRepo()
        val (vm, job) = startMemoryVm(repo)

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

        // Rollback preserves [decision-1, pitfall-1], keeps dialog open, and surfaces read-only failure.
        assertEquals(listOf("decision-1", "pitfall-1"), vm.projectMemory.value.records.map { it.id })
        assertNotNull(vm.projectMemory.value.retiring)
        assertFalse(vm.projectMemory.value.retireBusy)
        assertNotNull(vm.projectMemory.value.retireError)

        // Late slow GET resolves AFTER failure -> must be discarded by sequence fence.
        slowGetGate.complete(ProjectMemoryList(records = listOf(ProjectMemoryRecord("stale-0", ProjectMemoryKind.Outcome, "Stale"))))
        advanceUntilIdle()
        assertEquals(listOf("decision-1", "pitfall-1"), vm.projectMemory.value.records.map { it.id })
        assertNotNull(vm.projectMemory.value.retiring)
        assertNotNull(vm.projectMemory.value.retireError)
        job.cancel()
    }

    @Test fun lastRecordRetireKeepsDialogAndSectionMountedWhileBusyAndRecoversAfterFailure() = runTest(mainDispatcher) {
        val onlyRecord = ProjectMemoryRecord(
            id = "pitfall-only",
            type = ProjectMemoryKind.Pitfall,
            text = "Only active memory record.",
            recordedAt = "2026-12-27T05:00:00Z",
        )
        val repo = MemoryFakeRepo(initialRecords = listOf(onlyRecord))
        val (vm, job) = startMemoryVm(repo)
        assertEquals(listOf("pitfall-only"), vm.projectMemory.value.records.map { it.id })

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

        // Failure rolls back to [pitfall-only] and keeps dialog mounted with error for retry.
        gate.completeExceptionally(MemoryHubFailure(500, "internal"))
        advanceUntilIdle()
        val failed = vm.projectMemory.value
        assertEquals(listOf("pitfall-only"), failed.records.map { it.id })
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

    @Test fun projectSwitchAndSameRepositoryReconnectFenceStaleMemoryResponses() = runTest(mainDispatcher) {
        val repoA = MemoryFakeRepo()
        val repoB = MemoryFakeRepo(
            initialRecords = listOf(ProjectMemoryRecord("beta-1", ProjectMemoryKind.Outcome, "Beta memory record.")),
        )
        val current = MutableStateFlow<KnowledgeRepository?>(repoA)
        val connection = object : KnowledgeConnection { override val current = current }
        val vm = KnowledgeDetailViewModel(KnowledgeKind.Projects, "project-alpha", connection, MemoryDummySender)
        val job = launch { vm.page.collect {} }
        advanceUntilIdle()
        assertEquals(listOf("decision-1", "pitfall-1"), vm.projectMemory.value.records.map { it.id })

        // A slow GET from project A is still in flight when the connection switches to project B.
        val staleGate = CompletableDeferred<ProjectMemoryList>()
        repoA.slowGetResult = staleGate
        vm.refreshProjectMemory()
        advanceUntilIdle()
        vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.Pitfall)
        vm.updateMemoryQuery("legacy")
        vm.openMemoryRecord(vm.projectMemory.value.records.first())

        current.value = repoB
        advanceUntilIdle()
        assertEquals(listOf("beta-1"), vm.projectMemory.value.records.map { it.id })
        assertEquals(ProjectMemoryTypeFilter.All, vm.projectMemory.value.typeFilter)
        assertEquals("", vm.projectMemory.value.query)
        assertNull(vm.projectMemory.value.selectedId)

        staleGate.complete(ProjectMemoryList(records = listOf(ProjectMemoryRecord("alpha-stale", ProjectMemoryKind.Outcome, "Stale A"))))
        advanceUntilIdle()
        assertEquals(listOf("beta-1"), vm.projectMemory.value.records.map { it.id })

        // Same repository re-emitted (disconnect + reconnect) starts a new scope generation; the older GET is fenced.
        val reconnectGate = CompletableDeferred<ProjectMemoryList>()
        repoB.slowGetResult = reconnectGate
        vm.refreshProjectMemory()
        advanceUntilIdle()
        repoB.records = repoB.records + ProjectMemoryRecord("beta-2", ProjectMemoryKind.Decision, "Fresh after reconnect")
        current.value = null
        advanceUntilIdle()
        current.value = repoB
        advanceUntilIdle()
        assertEquals(listOf("beta-1", "beta-2"), vm.projectMemory.value.records.map { it.id })

        reconnectGate.complete(ProjectMemoryList(records = listOf(ProjectMemoryRecord("beta-stale", ProjectMemoryKind.Outcome, "Stale B"))))
        advanceUntilIdle()
        assertEquals(listOf("beta-1", "beta-2"), vm.projectMemory.value.records.map { it.id })
        job.cancel()
    }

    @Test fun filtersCountsCaseInsensitiveSearchUnknownTypeAndClearFilters() = runTest(mainDispatcher) {
        val repo = MemoryFakeRepo(
            initialRecords = listOf(
                ProjectMemoryRecord("decision-1", ProjectMemoryKind.Decision, "Keep API backwards compatible."),
                ProjectMemoryRecord("outcome-1", ProjectMemoryKind.Outcome, "Owner routes merged for API clients."),
                ProjectMemoryRecord("pitfall-1", ProjectMemoryKind.Pitfall, "Encode legacy record ids with colons."),
                ProjectMemoryRecord("unknown-1", ProjectMemoryKind.Unknown, "Future record type stays neutral."),
            ),
        )
        val (vm, job) = startMemoryVm(repo)

        val ready = vm.projectMemory.value
        assertEquals(4, ready.typeCount(ProjectMemoryTypeFilter.All))
        assertEquals(1, ready.typeCount(ProjectMemoryTypeFilter.Decision))
        assertEquals(1, ready.typeCount(ProjectMemoryTypeFilter.Outcome))
        assertEquals(1, ready.typeCount(ProjectMemoryTypeFilter.Pitfall))

        vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.Decision)
        assertEquals(listOf("decision-1"), vm.projectMemory.value.filteredRecords.map { it.id })
        vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.Outcome)
        assertEquals(listOf("outcome-1"), vm.projectMemory.value.filteredRecords.map { it.id })
        vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.Pitfall)
        assertEquals(listOf("pitfall-1"), vm.projectMemory.value.filteredRecords.map { it.id })

        // Multi-word search is case-insensitive and requires every token in the record text.
        vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.All)
        vm.updateMemoryQuery("KEEP api")
        assertEquals(listOf("decision-1"), vm.projectMemory.value.filteredRecords.map { it.id })
        vm.updateMemoryQuery("api CLIENTS")
        assertEquals(listOf("outcome-1"), vm.projectMemory.value.filteredRecords.map { it.id })
        // Unknown kinds are searchable under All and render neutrally, never under a typed filter.
        vm.updateMemoryQuery("future neutral")
        assertEquals(listOf("unknown-1"), vm.projectMemory.value.filteredRecords.map { it.id })
        vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.Decision)
        assertTrue(vm.projectMemory.value.filteredRecords.isEmpty())

        vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.All)
        vm.updateMemoryQuery("no such words")
        assertTrue(vm.projectMemory.value.filteredRecords.isEmpty())
        assertTrue(vm.projectMemory.value.hasFilters)

        vm.clearMemoryFilters()
        assertEquals(ProjectMemoryTypeFilter.All, vm.projectMemory.value.typeFilter)
        assertEquals("", vm.projectMemory.value.query)
        assertEquals(4, vm.projectMemory.value.filteredRecords.size)
        job.cancel()
    }

    @Test fun refreshAndRetirePreserveFiltersWhileSelectionAlignsByIdAndEmptyListResets() = runTest(mainDispatcher) {
        val repo = MemoryFakeRepo(
            initialRecords = listOf(
                ProjectMemoryRecord("decision-1", ProjectMemoryKind.Decision, "Keep API backwards compatible."),
                ProjectMemoryRecord("pitfall-1", ProjectMemoryKind.Pitfall, "Encode legacy ids with colons."),
                ProjectMemoryRecord("outcome-1", ProjectMemoryKind.Outcome, "Owner routes merged."),
            ),
        )
        val (vm, job) = startMemoryVm(repo)
        vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.Pitfall)
        vm.updateMemoryQuery("legacy")
        vm.openMemoryRecord(vm.projectMemory.value.records.first { it.id == "pitfall-1" })
        assertEquals("pitfall-1", vm.projectMemory.value.selectedRecord?.id)

        // Refresh updates the selected record by id and preserves filters.
        repo.records = listOf(
            ProjectMemoryRecord("decision-1", ProjectMemoryKind.Decision, "Keep API backwards compatible."),
            ProjectMemoryRecord("pitfall-1", ProjectMemoryKind.Pitfall, "Encode legacy ids safely."),
            ProjectMemoryRecord("outcome-1", ProjectMemoryKind.Outcome, "Owner routes merged."),
        )
        vm.refreshProjectMemory()
        advanceUntilIdle()
        assertEquals(ProjectMemoryTypeFilter.Pitfall, vm.projectMemory.value.typeFilter)
        assertEquals("legacy", vm.projectMemory.value.query)
        assertEquals("Encode legacy ids safely.", vm.projectMemory.value.selectedRecord?.text)
        assertEquals(listOf("pitfall-1"), vm.projectMemory.value.filteredRecords.map { it.id })

        // Refresh removing the selected record clears the selection while keeping filters.
        repo.records = repo.records.filterNot { it.id == "pitfall-1" }
        vm.refreshProjectMemory()
        advanceUntilIdle()
        assertNull(vm.projectMemory.value.selectedId)
        assertNull(vm.projectMemory.value.selectedRecord)
        assertEquals(ProjectMemoryTypeFilter.Pitfall, vm.projectMemory.value.typeFilter)
        assertEquals("legacy", vm.projectMemory.value.query)

        // Retire from the reading layer clears the selection for the retired target and preserves filters.
        vm.clearMemoryFilters()
        vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.Decision)
        vm.updateMemoryQuery("api")
        vm.openMemoryRecord(vm.projectMemory.value.records.first { it.id == "decision-1" })
        vm.openRetireMemory(vm.projectMemory.value.records.first { it.id == "decision-1" })
        vm.confirmRetireMemory()
        advanceUntilIdle()
        assertNull(vm.projectMemory.value.selectedId)
        assertEquals(ProjectMemoryTypeFilter.Decision, vm.projectMemory.value.typeFilter)
        assertEquals("api", vm.projectMemory.value.query)

        // An empty authoritative list resets filters, query and selection.
        repo.records = emptyList()
        vm.refreshProjectMemory()
        advanceUntilIdle()
        val empty = vm.projectMemory.value
        assertTrue(empty.records.isEmpty())
        assertEquals(ProjectMemoryTypeFilter.All, empty.typeFilter)
        assertEquals("", empty.query)
        assertNull(empty.selectedId)
        job.cancel()
    }

    // -- Bounded seeded model / property verification (REVIEW.md "New-FSM anti-rot") --

    @Test fun seededRandomInterleavingsMatchIndependentSpecOracle() = runTest(mainDispatcher) {
        val seeds = 32
        val steps = 28
        val coverage = MemoryCoverage()
        for (seed in 0 until seeds) {
            val violations = runMemorySeed(seed, steps, coverage) { ProjectMemorySyncGate() }
            assertTrue("seed=$seed violations=$violations", violations.isEmpty())
        }
        // Non-vacuity: every operation and race class must actually occur across the seeds.
        assertTrue("refresh", coverage.refresh > 0)
        assertTrue("foreground", coverage.foreground > 0)
        assertTrue("hello", coverage.hello > 0)
        assertTrue("retireSuccess", coverage.retireSuccess > 0)
        assertTrue("retire404", coverage.retire404 > 0)
        assertTrue("retireFailure", coverage.retireFailure > 0)
        assertTrue("externalWrite", coverage.externalWrite > 0)
        assertTrue("switchProject", coverage.switchProject > 0)
        assertTrue("staleSwitchResponse", coverage.staleSwitchResponse > 0)
        assertTrue("sameRepoReconnect", coverage.sameRepoReconnect > 0)
        assertTrue("queuedDuringRetire", coverage.queuedDuringRetire > 0)
        assertTrue("tailRefresh", coverage.tailRefresh > 0)
        assertTrue("filterChange", coverage.filterChange > 0)
        assertTrue("queryChange", coverage.queryChange > 0)
        assertTrue("clearFilters", coverage.clearFilters > 0)
        assertTrue("select", coverage.select > 0)
        assertTrue("closeReader", coverage.closeReader > 0)
        assertTrue("openRetire", coverage.openRetire > 0)
        assertTrue("closeRetire", coverage.closeRetire > 0)
    }

    @Test fun seededModelOracleKillsProductionLogicMutants() = runTest(mainDispatcher) {
        // One-rule mutant of the real production sync gate: a refresh arriving while retirement is busy is dropped
        // instead of queued, so the external write during retirement is lost.
        val queueViolations = runMemorySeed(seed = 3, steps = 16, coverage = MemoryCoverage()) { DropQueuedRefreshGate() }
        assertTrue(
            "queued-refresh mutant survived: $queueViolations",
            queueViolations.any { it.contains("queued-refresh") },
        )

        // One-rule mutant of the same production gate: fencing a pending load at retire start does not queue a
        // catch-up read, so an external write that landed during the retire is lost.
        val pendingViolations = runMemorySeed(seed = 3, steps = 16, coverage = MemoryCoverage()) { DropPendingLoadCatchupGate() }
        assertTrue(
            "pending-load catch-up mutant survived: $pendingViolations",
            pendingViolations.any { it.contains("pending-load-catchup") },
        )

        // One-rule mutant: an overlapping refresh is absorbed without remembering a trailing read, so the old
        // snapshot settles and the external write is lost.
        val tailViolations = runMemorySeed(seed = 3, steps = 16, coverage = MemoryCoverage()) { DropTailRefreshGate() }
        assertTrue(
            "tail-refresh mutant survived: $tailViolations",
            tailViolations.any { it.contains("tail-refresh") },
        )

        // One-rule mutant: an overlapping refresh starts a second concurrent GET instead of single-flight.
        val singleFlightViolations = runMemorySeed(seed = 3, steps = 16, coverage = MemoryCoverage()) { NoCoalesceGate() }
        assertTrue(
            "single-flight mutant survived: $singleFlightViolations",
            singleFlightViolations.any { it.contains("tail single-flight") },
        )
    }
}

private class MemoryCoverage {
    var refresh = 0
    var foreground = 0
    var hello = 0
    var retireSuccess = 0
    var retire404 = 0
    var retireFailure = 0
    var externalWrite = 0
    var switchProject = 0
    var staleSwitchResponse = 0
    var sameRepoReconnect = 0
    var queuedDuringRetire = 0
    var tailRefresh = 0
    var filterChange = 0
    var queryChange = 0
    var clearFilters = 0
    var select = 0
    var closeReader = 0
    var openRetire = 0
    var closeRetire = 0
}

/** Test-only single-rule mutants of the production [ProjectMemorySyncGate], used to prove the oracle is not vacuous. */
private class DropQueuedRefreshGate : ProjectMemorySyncGate() {
    override fun shouldQueueRefresh(retireBusy: Boolean): Boolean = false
}

private class DropPendingLoadCatchupGate : ProjectMemorySyncGate() {
    override fun retireStarted(hadPendingLoad: Boolean) {
        if (!hadPendingLoad) super.retireStarted(false) else invalidateLoads()
    }
}

private class IgnorePageVisibilityGate : ProjectMemorySyncGate() {
    override fun allowsVisibleRefresh(): Boolean = true
}

private class NoCoalesceGate : ProjectMemorySyncGate() {
    override fun shouldCoalesceLoad(loadInFlight: Boolean): Boolean = false
}

private class DropTailRefreshGate : ProjectMemorySyncGate() {
    override fun queueTailRefresh() = Unit
}

private class SeededGetCall(
    val hub: SeededHub,
    val snapshot: List<ProjectMemoryRecord>,
    val deferred: CompletableDeferred<ProjectMemoryList> = CompletableDeferred(),
)

private class SeededRetireCall(
    val hub: SeededHub,
    val targetId: String,
    val reason: String,
    val snapshot: List<ProjectMemoryRecord>,
    val deferred: CompletableDeferred<ProjectMemoryRetireResult> = CompletableDeferred(),
)

private class SeededHubFailure(override val status: Int?, override val code: String? = null) :
    Exception("hub answered $status"), HubCodedFailure

/** Suspends without registering coroutine cancellation so a late response really arrives and must be fenced. */
@OptIn(ExperimentalCoroutinesApi::class)
private suspend fun <T> awaitResponse(deferred: CompletableDeferred<T>): T = suspendCoroutine { continuation ->
    deferred.invokeOnCompletion { cause ->
        if (cause == null) continuation.resume(deferred.getCompleted())
        else continuation.resumeWithException(cause)
    }
}

private class SeededHub(val prefix: String) : KnowledgeRepository {
    override val scope = HubScope("hub-$prefix", "scope-$prefix")
    val records = mutableListOf<ProjectMemoryRecord>()
    val gets = mutableListOf<SeededGetCall>()
    val retires = mutableListOf<SeededRetireCall>()
    private var nextId = 1

    fun add(type: ProjectMemoryKind, text: String): ProjectMemoryRecord {
        val record = ProjectMemoryRecord("$prefix-${nextId++}", type, text, "2026-12-27T06:00:00Z")
        records += record
        return record
    }

    fun pendingGets(): List<SeededGetCall> = gets.filter { !it.deferred.isCompleted }
    fun pendingRetires(): List<SeededRetireCall> = retires.filter { !it.deferred.isCompleted }

    override suspend fun list(kind: KnowledgeKind, tag: String?): KnowledgeList = KnowledgeList()

    override suspend fun detail(kind: KnowledgeKind, id: String): KnowledgeDetail = entry(kind, id).detail

    override suspend fun entry(kind: KnowledgeKind, id: String): KnowledgeDetailResponse = KnowledgeDetailResponse(
        detail = KnowledgeDetail(
            kind = kind.wire,
            id = id,
            path = "data/${kind.wire}/$id",
            meta = buildJsonObject {
                put("id", id)
                put("name", "Project Alpha")
            },
        ),
    )

    override suspend fun search(query: String): List<KnowledgeHit> = emptyList()

    override suspend fun projectLessons(projectId: String): ProjectLessonsList = ProjectLessonsList()

    override suspend fun projectMemory(projectId: String): ProjectMemoryList {
        val call = SeededGetCall(this, records.toList())
        gets += call
        return awaitResponse(call.deferred)
    }

    override suspend fun retireProjectMemory(
        projectId: String,
        recordId: String,
        reason: String,
    ): ProjectMemoryRetireResult {
        val call = SeededRetireCall(this, recordId, reason, records.toList())
        retires += call
        return awaitResponse(call.deferred)
    }

    fun completeGet(call: SeededGetCall, failure: Exception? = null) {
        if (failure != null) call.deferred.completeExceptionally(failure)
        else call.deferred.complete(ProjectMemoryList(call.snapshot))
    }

    fun completeRetireRetired(call: SeededRetireCall) {
        records.removeAll { it.id == call.targetId }
        call.deferred.complete(
            ProjectMemoryRetireResult.Retired(
                status = ProjectMemoryRetireStatus.Created,
                records = call.snapshot.filterNot { it.id == call.targetId },
            ),
        )
    }

    fun completeRetireNotFound(call: SeededRetireCall) {
        records.removeAll { it.id == call.targetId }
        call.deferred.complete(ProjectMemoryRetireResult.NotFound("memory record gone"))
    }

    fun completeRetireFailure(call: SeededRetireCall, error: Exception = SeededHubFailure(403, "kb_read_only")) {
        call.deferred.completeExceptionally(error)
    }
}

private fun oracleTokens(query: String): List<String> =
    query.trim().lowercase(Locale.ROOT).split(Regex("\\s+")).filter { it.isNotEmpty() }

private fun oracleFilteredIds(records: List<ProjectMemoryRecord>, filterWire: String, query: String): List<String> {
    val tokens = oracleTokens(query)
    return records.filter { record ->
        val typeOk = filterWire == "all" || record.type.wire == filterWire
        val text = record.text.lowercase(Locale.ROOT)
        typeOk && tokens.all { token -> text.contains(token) }
    }.map { it.id }
}

private fun oracleCount(records: List<ProjectMemoryRecord>, filterWire: String): Int =
    if (filterWire == "all") records.size else records.count { it.type.wire == filterWire }

private suspend fun TestScope.runMemorySeed(
    seed: Int,
    steps: Int,
    coverage: MemoryCoverage,
    gateFactory: () -> ProjectMemorySyncGate,
): List<String> {
    val rng = Random(seed.toLong())
    val alpha = SeededHub("alpha").apply {
        add(ProjectMemoryKind.Decision, "Keep API backwards compatible.")
        add(ProjectMemoryKind.Pitfall, "Encode legacy ids with colons.")
        add(ProjectMemoryKind.Outcome, "Owner routes merged for clients.")
    }
    val beta = SeededHub("beta").apply {
        add(ProjectMemoryKind.Decision, "Beta keeps the same contract.")
    }
    val current = MutableStateFlow<KnowledgeRepository?>(alpha)
    val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 16)
    val connection = object : KnowledgeConnection {
        override val current = current
        override val events = events
    }
    val vm = KnowledgeDetailViewModel(
        KnowledgeKind.Projects,
        "project-alpha",
        connection,
        MemoryDummySender,
        memoryGate = gateFactory(),
    )
    val pageJob = launch { vm.page.collect {} }
    vm.setPageVisible(true)
    val violations = mutableListOf<String>()
    var active: SeededHub = alpha
    val retiredIds = mutableSetOf<String>()
    var activeRetire: SeededRetireCall? = null
    var queuedDuringActiveRetire = false
    var externalWriteDuringActiveRetire = false

    fun settle() {
        testScheduler.advanceUntilIdle()
    }

    fun drainHubGets(hub: SeededHub, shuffle: Boolean) {
        val pending = hub.pendingGets().toMutableList()
        if (shuffle) pending.shuffle(rng)
        for (call in pending) {
            hub.completeGet(call)
            settle()
        }
    }

    fun check() {
        val state = vm.projectMemory.value
        if (state.records.any { !it.id.startsWith("${active.prefix}-") }) {
            violations += "seed=$seed wrong-scope records=${state.records.map { it.id }} active=${active.prefix}"
        }
        val resurrected = state.records.map { it.id }.filter { it in retiredIds }
        if (resurrected.isNotEmpty()) violations += "seed=$seed retired-resurrected=$resurrected"
        val expectedIds = oracleFilteredIds(state.records, state.typeFilter.wire, state.query)
        if (state.filteredRecords.map { it.id } != expectedIds) {
            violations += "seed=$seed filtered mismatch expected=$expectedIds got=${state.filteredRecords.map { it.id }}"
        }
        for (filter in ProjectMemoryTypeFilter.entries) {
            val expected = oracleCount(state.records, filter.wire)
            if (state.typeCount(filter) != expected) {
                violations += "seed=$seed count mismatch filter=${filter.wire} expected=$expected got=${state.typeCount(filter)}"
            }
        }
        if (!state.retireBusy && state.records.isEmpty() &&
            (state.typeFilter != ProjectMemoryTypeFilter.All || state.query.isNotEmpty() || state.selectedId != null)
        ) {
            violations += "seed=$seed empty list did not reset filters/selection"
        }
        if (!state.retireBusy && state.selectedId != null && state.records.none { it.id == state.selectedId }) {
            violations += "seed=$seed selection not aligned selected=${state.selectedId} records=${state.records.map { it.id }}"
        }
        if (state.selectedRecord != null && state.selectedRecord?.id != state.selectedId) {
            violations += "seed=$seed selectedRecord mismatch selected=${state.selectedId}"
        }
        if ((activeRetire != null) != state.retireBusy) {
            violations += "seed=$seed retireBusy mismatch pending=${activeRetire != null} busy=${state.retireBusy}"
        }
    }

    try {
        // 1. Initial load settles to the hub truth.
        settle()
        val initialCall = alpha.pendingGets().singleOrNull()
            ?: return listOf("seed=$seed initial GET was not started")
        alpha.completeGet(initialCall)
        settle()
        check()
        assertEqualsForOracle("seed=$seed initial records", alpha.records.map { it.id }, vm.projectMemory.value.records.map { it.id })

        // 2. Forced queued-refresh race: select a record, set filters, start a retire, add an external write, trigger
        //    refresh/foreground/Hello while busy, then settle the retire. One catch-up read must deliver the write.
        val first = vm.projectMemory.value.records.first()
        vm.openMemoryRecord(first)
        vm.updateMemoryQuery("API")
        vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.Decision)
        coverage.select++
        coverage.queryChange++
        coverage.filterChange++
        settle()
        check()

        val target = vm.projectMemory.value.records.first { it.id != first.id }
        vm.openRetireMemory(target)
        coverage.openRetire++
        vm.updateRetireMemoryReason("superseded")
        vm.confirmRetireMemory()
        settle()
        val retireCall = active.pendingRetires().lastOrNull()
        if (retireCall == null) {
            violations += "seed=$seed forced retire call was not started"
        } else {
            activeRetire = retireCall
            active.add(ProjectMemoryKind.Decision, "External decision while retiring")
            coverage.externalWrite++
            externalWriteDuringActiveRetire = true
            vm.refreshProjectMemory()
            coverage.refresh++
            coverage.queuedDuringRetire++
            queuedDuringActiveRetire = true
            vm.onForegroundResume()
            coverage.foreground++
            events.emit(Hello(protocol = 1))
            coverage.hello++
            settle()
            check()

            active.completeRetireRetired(retireCall)
            retiredIds += target.id
            coverage.retireSuccess++
            settle()
            activeRetire = null
            check()

            drainHubGets(active, shuffle = true)
            check()
            val afterCatchup = vm.projectMemory.value
            if (afterCatchup.records.map { it.id }.toSet() != active.records.map { it.id }.toSet()) {
                violations += "seed=$seed queued-refresh lost external write expected=${active.records.map { it.id }} got=${afterCatchup.records.map { it.id }}"
            }
            if (afterCatchup.typeFilter != ProjectMemoryTypeFilter.Decision || afterCatchup.query != "API") {
                violations += "seed=$seed filters lost across queued refresh filter=${afterCatchup.typeFilter} query=${afterCatchup.query}"
            }
            if (afterCatchup.selectedId != first.id) {
                violations += "seed=$seed selection lost across queued refresh selected=${afterCatchup.selectedId}"
            }
            queuedDuringActiveRetire = false
            externalWriteDuringActiveRetire = false
        }

        // 2b. Pending-load-at-retire-start race: a GET is in flight when the retire begins; the hub gains an
        //     external write while the retire runs; the retire answer is the older snapshot. The fenced pending
        //     load must cause one catch-up read that delivers the external write.
        vm.refreshProjectMemory()
        coverage.refresh++
        settle()
        val pendingAtRetireStart = active.pendingGets().lastOrNull()
        if (pendingAtRetireStart == null) {
            violations += "seed=$seed pending-load retire GET was not started"
        } else {
            val pendingTarget = active.records.firstOrNull { it.id != pendingAtRetireStart.snapshot.firstOrNull()?.id }
                ?: active.records.last()
            vm.openRetireMemory(pendingTarget)
            coverage.openRetire++
            vm.confirmRetireMemory()
            settle()
            val pendingRetireCall = active.pendingRetires().lastOrNull()
            if (pendingRetireCall == null) {
                violations += "seed=$seed pending-load retire call was not started"
            } else {
                activeRetire = pendingRetireCall
                active.add(ProjectMemoryKind.Outcome, "External write during pending-load retire")
                coverage.externalWrite++
                active.completeRetireRetired(pendingRetireCall)
                retiredIds += pendingTarget.id
                coverage.retireSuccess++
                settle()
                activeRetire = null
                check()
                drainHubGets(active, shuffle = true)
                check()
                val afterPendingCatchup = vm.projectMemory.value
                if (afterPendingCatchup.records.map { it.id }.toSet() != active.records.map { it.id }.toSet()) {
                    violations += "seed=$seed pending-load-catchup lost external write expected=${active.records.map { it.id }} got=${afterPendingCatchup.records.map { it.id }}"
                }
            }
        }

        // 2c. In-flight refresh overlap: the hub gains an external write while a visible refresh overlaps an
        //     already in-flight GET. Single-flight must hold while the old GET is pending; when it settles, one
        //     serial tail refresh must deliver the new write.
        vm.refreshProjectMemory()
        coverage.refresh++
        settle()
        val tailBaseCall = active.pendingGets().lastOrNull()
        if (tailBaseCall == null) {
            violations += "seed=$seed tail-base GET was not started"
        } else {
            active.add(ProjectMemoryKind.Decision, "External write during in-flight refresh")
            coverage.externalWrite++
            vm.onForegroundResume()
            coverage.foreground++
            settle()
            if (active.pendingGets().size != 1) {
                violations += "seed=$seed tail single-flight violated pending=${active.pendingGets().size}"
            }
            active.completeGet(tailBaseCall)
            settle()
            val tailCall = active.pendingGets().singleOrNull { it !== tailBaseCall }
            if (tailCall == null) {
                violations += "seed=$seed tail-refresh did not start"
            } else {
                active.completeGet(tailCall)
                coverage.tailRefresh++
                settle()
            }
            val afterTail = vm.projectMemory.value
            if (afterTail.records.map { it.id }.toSet() != active.records.map { it.id }.toSet()) {
                violations += "seed=$seed tail-refresh lost external write expected=${active.records.map { it.id }} got=${afterTail.records.map { it.id }}"
            }
            check()
        }

        // 3. Same-repository reconnect: an old GET is in flight when the connection resets and reconnects; the new
        //    read answers first with fresh truth, then the older response arrives late and must not overwrite it.
        vm.refreshProjectMemory()
        coverage.refresh++
        settle()
        val oldReconnectCall = active.pendingGets().lastOrNull()
        if (oldReconnectCall == null) {
            violations += "seed=$seed reconnect GET was not started"
        } else {
            active.add(ProjectMemoryKind.Outcome, "Fresh after reconnect")
            coverage.externalWrite++
            current.value = null
            settle()
            current.value = active
            settle()
            val newReconnectCall = active.pendingGets().lastOrNull { it !== oldReconnectCall }
            if (newReconnectCall == null) {
                violations += "seed=$seed new reconnect GET was not started"
            } else {
                active.completeGet(newReconnectCall)
                settle()
                if (!oldReconnectCall.deferred.isCompleted) {
                    active.completeGet(oldReconnectCall)
                    coverage.sameRepoReconnect++
                    settle()
                }
                val afterReconnect = vm.projectMemory.value
                if (afterReconnect.records.map { it.id }.toSet() != active.records.map { it.id }.toSet()) {
                    violations += "seed=$seed stale-scope same-repo-reconnect expected=${active.records.map { it.id }} got=${afterReconnect.records.map { it.id }}"
                }
            }
        }
        check()

        // 4. Project switch: a stale GET from the previous project is left in flight, the connection switches to the
        //    other project, its fresh list loads, then the old project's response arrives late.
        vm.refreshProjectMemory()
        coverage.refresh++
        settle()
        val staleProjectCall = active.pendingGets().lastOrNull()
        val previous = active
        val next = if (active === alpha) beta else alpha
        active = next
        current.value = next
        coverage.switchProject++
        activeRetire = null
        queuedDuringActiveRetire = false
        externalWriteDuringActiveRetire = false
        settle()
        val switched = vm.projectMemory.value
        if (switched.records.isNotEmpty() ||
            switched.typeFilter != ProjectMemoryTypeFilter.All ||
            switched.query.isNotEmpty() ||
            switched.selectedId != null
        ) {
            violations += "seed=$seed project switch did not reset desk state"
        }
        drainHubGets(next, shuffle = true)
        if (staleProjectCall != null && !staleProjectCall.deferred.isCompleted) {
            previous.completeGet(staleProjectCall)
            coverage.staleSwitchResponse++
            settle()
        }
        if (vm.projectMemory.value.records.map { it.id }.toSet() != next.records.map { it.id }.toSet()) {
            violations += "seed=$seed project-switch lost truth expected=${next.records.map { it.id }} got=${vm.projectMemory.value.records.map { it.id }}"
        }
        check()

        // 5. Bounded random interleavings of every operation.
        repeat(steps) {
            when (rng.nextInt(100)) {
                in 0..13 -> {
                    when (rng.nextInt(3)) {
                        0 -> { vm.refreshProjectMemory(); coverage.refresh++ }
                        1 -> { vm.onForegroundResume(); coverage.foreground++ }
                        else -> { events.emit(Hello(protocol = 1)); coverage.hello++ }
                    }
                    if (vm.projectMemory.value.retireBusy && activeRetire != null) {
                        coverage.queuedDuringRetire++
                        queuedDuringActiveRetire = true
                    }
                }
                in 14..27 -> {
                    val pending = (alpha.pendingGets() + beta.pendingGets())
                    if (pending.isNotEmpty()) {
                        val call = pending[rng.nextInt(pending.size)]
                        val failure = if (rng.nextInt(100) < 12) {
                            if (rng.nextBoolean()) SeededHubFailure(404, "not_found") else SeededHubFailure(500, "internal")
                        } else null
                        call.hub.completeGet(call, failure)
                    }
                }
                in 28..41 -> {
                    val state = vm.projectMemory.value
                    when {
                        state.retireBusy -> Unit
                        state.retiring != null && rng.nextInt(100) < 35 -> {
                            vm.closeRetireMemory()
                            coverage.closeRetire++
                        }
                        state.retiring != null -> {
                            vm.confirmRetireMemory()
                            settle()
                            active.pendingRetires().lastOrNull { !it.deferred.isCompleted }?.let { activeRetire = it }
                        }
                        state.records.isNotEmpty() -> {
                            val picked = state.records[rng.nextInt(state.records.size)]
                            vm.openRetireMemory(picked)
                            coverage.openRetire++
                            if (rng.nextInt(100) < 80) {
                                vm.updateRetireMemoryReason(if (rng.nextBoolean()) "superseded" else "")
                                vm.confirmRetireMemory()
                                settle()
                                active.pendingRetires().lastOrNull { !it.deferred.isCompleted }?.let { activeRetire = it }
                            }
                        }
                    }
                }
                in 42..55 -> {
                    val call = activeRetire
                    if (call != null && !call.deferred.isCompleted) {
                        val roll = rng.nextInt(100)
                        val notFound = roll in 55..74
                        val wasQueued = queuedDuringActiveRetire && call.hub === active
                        val hadExternal = externalWriteDuringActiveRetire && call.hub === active
                        when {
                            roll < 55 -> {
                                call.hub.completeRetireRetired(call)
                                retiredIds += call.targetId
                                coverage.retireSuccess++
                            }
                            roll < 75 -> {
                                call.hub.completeRetireNotFound(call)
                                retiredIds += call.targetId
                                coverage.retire404++
                            }
                            else -> {
                                call.hub.completeRetireFailure(call)
                                coverage.retireFailure++
                            }
                        }
                        settle()
                        if (activeRetire === call) activeRetire = null
                        check()
                        if (call.hub === active && (notFound || wasQueued)) {
                            drainHubGets(active, shuffle = true)
                            if (vm.projectMemory.value.records.map { it.id }.toSet() != active.records.map { it.id }.toSet()) {
                                violations += "seed=$seed retire-catchup lost truth outcome=$roll expected=${active.records.map { it.id }} got=${vm.projectMemory.value.records.map { it.id }}"
                            }
                            check()
                        } else if (call.hub === active && !hadExternal && roll < 55) {
                            val expected = call.snapshot.filterNot { it.id == call.targetId }.map { it.id }.toSet()
                            if (vm.projectMemory.value.records.map { it.id }.toSet() != expected) {
                                violations += "seed=$seed retire list mismatch expected=$expected got=${vm.projectMemory.value.records.map { it.id }}"
                            }
                        }
                        if (call.hub === active) {
                            queuedDuringActiveRetire = false
                            externalWriteDuringActiveRetire = false
                        }
                    }
                }
                in 56..69 -> {
                    val next = if (active === alpha) beta else alpha
                    val previous = active
                    val stale = previous.pendingGets().lastOrNull { !it.deferred.isCompleted }
                    active = next
                    current.value = next
                    coverage.switchProject++
                    activeRetire = null
                    queuedDuringActiveRetire = false
                    externalWriteDuringActiveRetire = false
                    settle()
                    drainHubGets(next, shuffle = true)
                    if (stale != null && !stale.deferred.isCompleted) {
                        previous.completeGet(stale)
                        coverage.staleSwitchResponse++
                        settle()
                    }
                    if (vm.projectMemory.value.records.map { it.id }.toSet() != next.records.map { it.id }.toSet()) {
                        violations += "seed=$seed random-switch lost truth expected=${next.records.map { it.id }} got=${vm.projectMemory.value.records.map { it.id }}"
                    }
                }
                in 70..83 -> {
                    val recs = vm.projectMemory.value.records
                    when (rng.nextInt(5)) {
                        0 -> if (recs.isNotEmpty()) {
                            vm.updateMemoryTypeFilter(ProjectMemoryTypeFilter.entries[rng.nextInt(4)])
                            coverage.filterChange++
                        }
                        1 -> if (recs.isNotEmpty()) {
                            vm.updateMemoryQuery(listOf("", "api", "KEEP api", "legacy", "missing", "  ")[rng.nextInt(6)])
                            coverage.queryChange++
                        }
                        2 -> { vm.clearMemoryFilters(); coverage.clearFilters++ }
                        3 -> if (recs.isNotEmpty()) {
                            vm.openMemoryRecord(recs[rng.nextInt(recs.size)])
                            coverage.select++
                        }
                        else -> { vm.closeMemoryRecord(); coverage.closeReader++ }
                    }
                }
                in 84..93 -> {
                    val types = listOf(
                        ProjectMemoryKind.Decision,
                        ProjectMemoryKind.Outcome,
                        ProjectMemoryKind.Pitfall,
                        ProjectMemoryKind.Unknown,
                    )
                    val texts = listOf("Keep API stable.", "Legacy ids need encoding.", "New outcome landed.", "Neutral unknown record.")
                    active.add(types[rng.nextInt(types.size)], texts[rng.nextInt(texts.size)])
                    coverage.externalWrite++
                    if (vm.projectMemory.value.retireBusy && activeRetire?.hub === active) {
                        externalWriteDuringActiveRetire = true
                    }
                }
                else -> Unit
            }
            settle()
            check()
        }

        // Settle any retire still in flight and drain the final reads before leaving the seed.
        activeRetire?.takeIf { !it.deferred.isCompleted }?.let { call ->
            call.hub.completeRetireRetired(call)
            retiredIds += call.targetId
            coverage.retireSuccess++
            settle()
            activeRetire = null
        }
        drainHubGets(active, shuffle = true)
        check()
    } finally {
        pageJob.cancel()
    }
    return violations
}

private fun assertEqualsForOracle(label: String, expected: List<String>, actual: List<String>) {
    if (expected != actual) throw AssertionError("$label expected=$expected got=$actual")
}

private class MemoryHubFailure(override val status: Int?, override val code: String? = null) :
    Exception("hub answered $status"), HubCodedFailure

private object MemoryDummySender : MainConversationSender {
    override val outbox = MutableStateFlow(emptyList<OutboxMessage>())
    override suspend fun sendToMain(text: String, clientMessageId: String, draft: DraftSnapshot?) = Unit
}

private class MemoryFakeRepo(
    initialRecords: List<ProjectMemoryRecord> = listOf(
        ProjectMemoryRecord("decision-1", ProjectMemoryKind.Decision, "Keep API backwards compatible.", "2026-12-27T06:00:00Z"),
        ProjectMemoryRecord("pitfall-1", ProjectMemoryKind.Pitfall, "Check URL encoding on legacy ids.", "2026-12-26T08:00:00Z"),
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
                put("name", "Project Alpha")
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
