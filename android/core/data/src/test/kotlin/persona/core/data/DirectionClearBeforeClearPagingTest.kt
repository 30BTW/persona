package persona.core.data

import java.util.concurrent.ConcurrentLinkedQueue
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicReference
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Fold
import persona.core.contracts.Item
import persona.core.contracts.ItemsEvent
import persona.core.contracts.ItemsResponse
import persona.core.contracts.SessionKey
import persona.core.contracts.api.ChatSnapshot
import persona.core.contracts.api.ItemsQuery
import persona.core.rustcore.RustCore

/**
 * Verifies direction-clear boundary handling and explicit `include_before_clear=1` upward paging (#48782):
 * - Default `/items` reads and pre-opt-in `loadOlder` never send `include_before_clear=1`.
 * - Explicit `loadBeforeClearHistory` starts at `before_seq = clear_floor_seq + 1` with `include_before_clear=1`.
 * - Subsequent `loadOlder` calls preserve `include_before_clear=1` until pre-clear history is exhausted.
 * - Pre-clear items stay memory-only and are never persisted into the default disk cache.
 * - `applyDirectionClear` resets pre-clear paging state and ignores stale events from the retired history.
 */
class DirectionClearBeforeClearPagingTest {
    private val key = SessionKey("computer-a", "dir-clear-1")

    private enum class Adapter { Kotlin, Rust }

    private class Frames : ContinuityFrameScheduler {
        private val frames = ConcurrentLinkedQueue<() -> Unit>()
        override fun afterFirstFrame(start: () -> Unit) = start()
        override fun schedule(frame: () -> Unit) { frames.add(frame) }
        override suspend fun submitted(core: RustCore) { check(core.flush(5_000)) }
        fun run() {
            val count = frames.size
            repeat(count) { frames.poll()?.invoke() }
        }
    }

    private inner class Fixture(
        val repository: HubChatRepository,
        val connection: FakeConnection,
        val cache: FakeItemsCache,
        val scope: CoroutineScope,
        val frames: Frames?,
        val queries: ConcurrentLinkedQueue<ItemsQuery>,
        val snapshot: AtomicReference<ChatSnapshot>,
    ) {
        suspend fun pump(done: () -> Boolean) = withTimeout(5_000) {
            while (!done()) {
                frames?.run()
                delay(1)
            }
        }

        suspend fun loadBeforeClear() {
            val job = scope.async { repository.loadBeforeClearHistory(key) }
            pump { job.isCompleted }
            job.await()
        }

        suspend fun loadOlder() {
            val job = scope.async { repository.loadOlder(key) }
            pump { job.isCompleted }
            job.await()
        }

        suspend fun applyClear(history: String, floor: Int) {
            val job = scope.async { repository.applyDirectionClear(key, history, floor) }
            pump { job.isCompleted }
            job.await()
        }

        suspend fun expandFold(fromSeq: Int, toSeq: Int): List<Item> {
            val job = scope.async { repository.expandFold(key, fromSeq, toSeq) }
            pump { job.isCompleted }
            return job.await()
        }
    }

    private suspend fun fixture(
        adapter: Adapter,
        transport: FakeChatTransport,
        queries: ConcurrentLinkedQueue<ItemsQuery>,
        test: suspend Fixture.() -> Unit,
    ) {
        val frames = if (adapter == Adapter.Rust) Frames() else null
        val driver = frames?.let(::RustContinuityDriver)
        val job = SupervisorJob()
        val scope = CoroutineScope(job + Dispatchers.Unconfined)
        val connection = FakeConnection()
        val cache = FakeItemsCache(CachedChat())
        val repository = HubChatRepository(
            transport,
            connection,
            cache,
            FakeSessions(),
            scope,
            continuityFactory = { chat, applied ->
                if (driver == null) KotlinContinuityAdapter(chat) else RustContinuityAdapter(chat, driver, applied)
            },
        )
        val snapshot = AtomicReference(ChatSnapshot())
        val observer = scope.launch { repository.observe(key).collect { snapshot.set(it) } }
        try {
            Fixture(repository, connection, cache, scope, frames, queries, snapshot).test()
        } finally {
            observer.cancelAndJoin()
            job.cancelAndJoin()
            driver?.close()
        }
    }

    private fun item(seq: Int) = Item("$seq#0", seq, role = "assistant", kind = "text", text = "Message $seq")

    private fun workFold(fromSeq: Int, throughSeq: Int) = Item(
        id = "fold:$fromSeq#$throughSeq",
        seq = fromSeq,
        role = "assistant",
        kind = "fold",
        fold = Fold(items = throughSeq - fromSeq + 1, throughSeq = throughSeq),
    )

    private fun backgroundFold(fromSeq: Int, throughSeq: Int) = Item(
        id = "bgfold:$fromSeq#$throughSeq",
        seq = fromSeq,
        role = "assistant",
        kind = "fold",
        fold = Fold(items = throughSeq - fromSeq + 1, throughSeq = throughSeq, scope = "background", rounds = 1),
    )

    private suspend fun verifyBeforeClearPagingLifecycle(adapter: Adapter) {
        val queries = ConcurrentLinkedQueue<ItemsQuery>()
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                when {
                    !query.includeBeforeClear && query.beforeSeq == null -> ItemsResponse(
                        items = emptyList(),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 41,
                        toSeq = 41,
                        clearFloorSeq = 41,
                    )
                    query.includeBeforeClear && query.beforeSeq == 42 -> ItemsResponse(
                        items = listOf(item(20)),
                        hasMore = true,
                        history = "hist-2",
                        fromSeq = 19,
                        toSeq = 41,
                        clearFloorSeq = 41,
                    )
                    query.includeBeforeClear && query.beforeSeq == 20 -> ItemsResponse(
                        items = listOf(item(1)),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 0,
                        toSeq = 19,
                        clearFloorSeq = 41,
                    )
                    else -> error("Unexpected query: $query")
                }
            }
        }
        fixture(adapter, transport, queries) {
            pump { snapshot.get().verified && snapshot.get().clearFloorSeq == 41 }
            assertTrue("cleared conversation starts empty", snapshot.get().items.isEmpty())
            assertFalse("default boundary does not auto-page before clear", snapshot.get().hasOlder)
            assertFalse("before-clear mode is inactive by default", snapshot.get().showingBeforeClear)
            assertTrue("default reads never set include_before_clear", queries.none { it.includeBeforeClear })

            // Calling loadOlder before opting in must not cross the clear floor.
            loadOlder()
            assertTrue("pre-opt-in loadOlder must not request include_before_clear", queries.none { it.includeBeforeClear })

            // Explicit opt-in sends include_before_clear=1&before_seq=42.
            loadBeforeClear()
            pump { snapshot.get().showingBeforeClear && snapshot.get().items.map { it.seq } == listOf(20) }
            assertEquals(20, snapshot.get().beforeClearNextSeq)
            assertTrue("more pre-clear pages remain", snapshot.get().hasOlder)
            val firstBeforeClear = queries.last()
            assertTrue(firstBeforeClear.includeBeforeClear)
            assertEquals(42, firstBeforeClear.beforeSeq)
            assertTrue("pre-clear items must never be written to default disk cache", cache.saved.items.isEmpty())

            // Continuation via loadOlder preserves include_before_clear=1 with before_seq=20.
            loadOlder()
            pump { snapshot.get().items.map { it.seq } == listOf(1, 20) && !snapshot.get().hasOlder }
            assertNull(snapshot.get().beforeClearNextSeq)
            assertTrue(snapshot.get().showingBeforeClear)
            val secondBeforeClear = queries.last()
            assertTrue(secondBeforeClear.includeBeforeClear)
            assertEquals(20, secondBeforeClear.beforeSeq)
            assertTrue("default disk cache remains free of pre-clear items", cache.saved.items.isEmpty())
        }
    }

    private suspend fun verifyApplyDirectionClearResetsBeforeClearAndIgnoresRetiredHistory(adapter: Adapter) {
        val queries = ConcurrentLinkedQueue<ItemsQuery>()
        var currentHistory = "hist-2"
        var currentFloor = 41
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                when {
                    query.includeBeforeClear && query.beforeSeq == 42 -> ItemsResponse(
                        items = listOf(item(20)),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 0,
                        toSeq = 41,
                        clearFloorSeq = 41,
                    )
                    query.beforeSeq == null -> ItemsResponse(
                        items = emptyList(),
                        hasMore = false,
                        history = currentHistory,
                        fromSeq = currentFloor,
                        toSeq = currentFloor,
                        clearFloorSeq = currentFloor,
                    )
                    else -> error("Unexpected query: $query")
                }
            }
        }
        fixture(adapter, transport, queries) {
            pump { snapshot.get().verified && snapshot.get().clearFloorSeq == 41 }
            loadBeforeClear()
            pump { snapshot.get().showingBeforeClear && snapshot.get().items.map { it.seq } == listOf(20) }

            // A second direction clear commits hist-3 at floor 55.
            currentHistory = "hist-3"
            currentFloor = 55
            applyClear("hist-3", 55)
            pump {
                snapshot.get().history == "hist-3" &&
                    snapshot.get().clearFloorSeq == 55 &&
                    !snapshot.get().showingBeforeClear &&
                    snapshot.get().items.isEmpty()
            }

            // Late frame from retired hist-2 must be ignored.
            connection.events.emit(
                ItemsEvent(
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    items = listOf(item(30)),
                    history = "hist-2",
                    fromSeq = 29,
                    toSeq = 30,
                    backlog = false,
                    hasMore = false,
                    clearFloorSeq = 41,
                ),
            )
            // Follow with a fresh post-clear item on hist-3 to prove the socket pipeline is still live.
            connection.events.emit(
                ItemsEvent(
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    items = listOf(item(56)),
                    history = "hist-3",
                    fromSeq = 55,
                    toSeq = 56,
                    backlog = false,
                    hasMore = false,
                    clearFloorSeq = 55,
                ),
            )
            pump { snapshot.get().items.map { it.seq } == listOf(56) }
            assertEquals("hist-3", snapshot.get().history)
            assertEquals(55, snapshot.get().clearFloorSeq)
            assertFalse(snapshot.get().showingBeforeClear)
            assertEquals(listOf(56), snapshot.get().items.map { it.seq })
        }
    }

    private suspend fun verifyRejectsStaleLowerClearFloorAfterMultipleClears(adapter: Adapter) {
        val queries = ConcurrentLinkedQueue<ItemsQuery>()
        val latestCalls = AtomicInteger(0)
        val injectStaleLowerRead = AtomicBoolean(false)
        val staleInFlightStarted = CompletableDeferred<Unit>()
        val releaseStaleInFlight = CompletableDeferred<Unit>()
        var currentHistory = "hist-1"
        var currentFloor = 20
        var currentItems: List<Item> = emptyList()
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                if (query.beforeSeq == null && query.fromSeq == null && query.afterSeq == null) {
                    latestCalls.incrementAndGet()
                    if (injectStaleLowerRead.compareAndSet(true, false)) {
                        staleInFlightStarted.complete(Unit)
                        releaseStaleInFlight.await()
                        // Stale in-flight response carrying an unseen lower clear floor (hist-0@10, not even in
                        // retiredClearHistories). Must be rejected monotonically without rolling back
                        // clearFloorSeq=55 or retiring hist-3 into a FetchLatest loop.
                        ItemsResponse(
                            items = listOf(item(11)),
                            hasMore = false,
                            history = "hist-0",
                            fromSeq = 10,
                            toSeq = 11,
                            clearFloorSeq = 10,
                        )
                    } else {
                        ItemsResponse(
                            items = currentItems,
                            hasMore = false,
                            history = currentHistory,
                            fromSeq = currentFloor,
                            toSeq = currentItems.lastOrNull()?.seq ?: currentFloor,
                            clearFloorSeq = currentFloor,
                        )
                    }
                } else {
                    error("Unexpected query: $query")
                }
            }
        }
        fixture(adapter, transport, queries) {
            pump { snapshot.get().verified && snapshot.get().clearFloorSeq == 20 }

            // Start an in-flight latest read that will resolve late with hist-1@20.
            injectStaleLowerRead.set(true)
            val staleReadJob = scope.launch { repository.retryLatest(key) }
            pump { staleInFlightStarted.isCompleted }

            // Two consecutive clears commit while the hist-1@20 read is still in flight: hist-1 -> hist-2@41 -> hist-3@55.
            currentHistory = "hist-2"
            currentFloor = 41
            val clear1 = scope.launch { repository.applyDirectionClear(key, "hist-2", 41) }
            pump { snapshot.get().history == "hist-2" && snapshot.get().clearFloorSeq == 41 }

            currentHistory = "hist-3"
            currentFloor = 55
            currentItems = listOf(item(56))
            val clear2 = scope.launch { repository.applyDirectionClear(key, "hist-3", 55) }
            pump { snapshot.get().history == "hist-3" && snapshot.get().clearFloorSeq == 55 }

            // Release the stale hist-1@20 response; it must be rejected cleanly and the retry must converge on hist-3@55.
            releaseStaleInFlight.complete(Unit)
            pump {
                staleReadJob.isCompleted && clear1.isCompleted && clear2.isCompleted &&
                    snapshot.get().history == "hist-3" &&
                    snapshot.get().clearFloorSeq == 55 &&
                    snapshot.get().items.map { it.seq } == listOf(56)
            }

            // Also verify late WS pushes from retired hist-1 (even with same floor 55), retired hist-2@41,
            // unseen lower floor (hist-0@10), and missing floor are all dropped without corrupting hist-3@55.
            connection.events.emit(
                ItemsEvent(
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    items = listOf(item(21)),
                    history = "hist-1",
                    fromSeq = 20,
                    toSeq = 21,
                    backlog = false,
                    hasMore = false,
                    clearFloorSeq = 55,
                ),
            )
            connection.events.emit(
                ItemsEvent(
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    items = listOf(item(11)),
                    history = "hist-0",
                    fromSeq = 10,
                    toSeq = 11,
                    backlog = false,
                    hasMore = false,
                    clearFloorSeq = 10,
                ),
            )
            connection.events.emit(
                ItemsEvent(
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    items = listOf(item(15)),
                    history = "hist-preclear",
                    fromSeq = 14,
                    toSeq = 15,
                    backlog = false,
                    hasMore = false,
                    clearFloorSeq = null,
                ),
            )
            connection.events.emit(
                ItemsEvent(
                    machineId = key.machineId,
                    sessionId = key.sessionId,
                    items = listOf(item(57)),
                    history = "hist-3",
                    fromSeq = 56,
                    toSeq = 57,
                    backlog = false,
                    hasMore = false,
                    clearFloorSeq = 55,
                ),
            )
            pump { snapshot.get().items.map { it.seq } == listOf(56, 57) }
            assertEquals("hist-3", snapshot.get().history)
            assertEquals(55, snapshot.get().clearFloorSeq)
            assertEquals(listOf(56, 57), snapshot.get().items.map { it.seq })
            // No FetchLatest retry loop: initial load + stale read + clear1/clear2/recovery refreshes stay small.
            assertTrue("expected bounded latest reads without FetchLatest loop, got ${latestCalls.get()}", latestCalls.get() <= 6)
        }
    }

    private suspend fun verifyPreClearFoldsAndRangesCarryIncludeBeforeClear(adapter: Adapter) {
        val queries = ConcurrentLinkedQueue<ItemsQuery>()
        val transport = FakeChatTransport().apply {
            fetch = { query ->
                queries += query
                when {
                    query.beforeSeq == null && query.fromSeq == null && query.afterSeq == null -> ItemsResponse(
                        items = listOf(item(45)),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 41,
                        toSeq = 45,
                        clearFloorSeq = 41,
                    )
                    query.includeBeforeClear && query.beforeSeq == 42 -> ItemsResponse(
                        items = listOf(backgroundFold(5, 8), workFold(10, 12)),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 0,
                        toSeq = 41,
                        clearFloorSeq = 41,
                    )
                    query.fromSeq == 10 && query.throughSeq == 12 -> ItemsResponse(
                        items = listOf(item(10), item(11), item(12)),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 10,
                        toSeq = 12,
                        clearFloorSeq = 41,
                    )
                    query.fromSeq == 5 && query.throughSeq == 8 && query.foldWork -> ItemsResponse(
                        items = listOf(workFold(6, 7), item(8)),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 5,
                        toSeq = 8,
                        clearFloorSeq = 41,
                    )
                    query.fromSeq == 6 && query.throughSeq == 7 -> ItemsResponse(
                        items = listOf(item(6), item(7)),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 6,
                        toSeq = 7,
                        clearFloorSeq = 41,
                    )
                    query.fromSeq == 45 && query.throughSeq == 50 -> ItemsResponse(
                        items = listOf(item(45)),
                        hasMore = false,
                        history = "hist-2",
                        fromSeq = 45,
                        toSeq = 50,
                        clearFloorSeq = 41,
                    )
                    else -> error("Unexpected query: $query")
                }
            }
        }
        fixture(adapter, transport, queries) {
            pump { snapshot.get().verified && snapshot.get().clearFloorSeq == 41 }

            // Before opting into before-clear history, range and background-fold reads never set include_before_clear.
            repository.loadBackgroundFoldPage(key, 5, 8)
            assertFalse(queries.last().includeBeforeClear)
            assertTrue(queries.last().foldWork)
            repository.loadRange(key, 10, 12)
            assertFalse(queries.last().includeBeforeClear)

            // Opt into before-clear history containing both a background fold (5..8) and an ordinary work fold (10..12).
            loadBeforeClear()
            pump {
                snapshot.get().showingBeforeClear &&
                    snapshot.get().items.map { it.id } == listOf("bgfold:5#8", "fold:10#12", "45#0")
            }

            // Expanding an ordinary pre-clear fold carries include_before_clear=1, splices into memory-only snapshot,
            // and never persists pre-clear items into the default disk cache.
            val expanded = expandFold(10, 12)
            assertEquals(listOf(10, 11, 12), expanded.map { it.seq })
            val ordinaryFoldQuery = queries.last()
            assertEquals(10, ordinaryFoldQuery.fromSeq)
            assertEquals(12, ordinaryFoldQuery.throughSeq)
            assertTrue(ordinaryFoldQuery.includeBeforeClear)
            assertFalse(ordinaryFoldQuery.foldWork)
            pump { snapshot.get().items.map { it.id } == listOf("bgfold:5#8", "10#0", "11#0", "12#0", "45#0") }
            assertEquals(listOf(45), cache.saved.items.map { it.seq })

            // Pre-clear background fold page carries both fold_work=1 and include_before_clear=1.
            val bgPage = repository.loadBackgroundFoldPage(key, 5, 8)
            assertEquals(listOf("fold:6#7", "8#0"), bgPage.items.map { it.id })
            val bgQuery = queries.last()
            assertTrue(bgQuery.foldWork)
            assertTrue(bgQuery.includeBeforeClear)

            // Expanding an inner work fold inside the pre-clear background fold also carries include_before_clear=1
            // and keeps the outer background fold row intact in memory while keeping disk cache clean.
            val innerExpanded = expandFold(6, 7)
            assertEquals(listOf(6, 7), innerExpanded.map { it.seq })
            val innerQuery = queries.last()
            assertEquals(6, innerQuery.fromSeq)
            assertEquals(7, innerQuery.throughSeq)
            assertTrue(innerQuery.includeBeforeClear)
            assertEquals(listOf(45), cache.saved.items.map { it.seq })

            // Direct pre-clear loadRange carries include_before_clear=1.
            val preRange = repository.loadRange(key, 10, 12)
            assertEquals(listOf(10, 11, 12), preRange.map { it.seq })
            assertTrue(queries.last().includeBeforeClear)

            // Post-clear ranges (> clear_floor_seq) keep include_before_clear=false even while showingBeforeClear=true.
            repository.loadBackgroundFoldPage(key, 45, 50)
            assertFalse(queries.last().includeBeforeClear)
            repository.loadRange(key, 45, 50)
            assertFalse(queries.last().includeBeforeClear)
        }
    }

    @Test fun kotlinBeforeClearPagingLifecycle() = runBlocking {
        verifyBeforeClearPagingLifecycle(Adapter.Kotlin)
    }

    @Test fun rustBeforeClearPagingLifecycle() = runBlocking {
        verifyBeforeClearPagingLifecycle(Adapter.Rust)
    }

    @Test fun kotlinApplyDirectionClearResetsBeforeClearAndIgnoresRetiredHistory() = runBlocking {
        verifyApplyDirectionClearResetsBeforeClearAndIgnoresRetiredHistory(Adapter.Kotlin)
    }

    @Test fun rustApplyDirectionClearResetsBeforeClearAndIgnoresRetiredHistory() = runBlocking {
        verifyApplyDirectionClearResetsBeforeClearAndIgnoresRetiredHistory(Adapter.Rust)
    }

    @Test fun kotlinRejectsStaleLowerClearFloorAfterMultipleClearsWithoutLooping() = runBlocking {
        verifyRejectsStaleLowerClearFloorAfterMultipleClears(Adapter.Kotlin)
    }

    @Test fun rustRejectsStaleLowerClearFloorAfterMultipleClearsWithoutLooping() = runBlocking {
        verifyRejectsStaleLowerClearFloorAfterMultipleClears(Adapter.Rust)
    }

    @Test fun kotlinPreClearFoldsAndRangesCarryIncludeBeforeClear() = runBlocking {
        verifyPreClearFoldsAndRangesCarryIncludeBeforeClear(Adapter.Kotlin)
    }

    @Test fun rustPreClearFoldsAndRangesCarryIncludeBeforeClear() = runBlocking {
        verifyPreClearFoldsAndRangesCarryIncludeBeforeClear(Adapter.Rust)
    }
}
