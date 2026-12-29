package persona.feature.inbox

import java.io.IOException
import java.time.Clock
import java.time.Instant
import java.time.ZoneOffset
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantNotificationAck
import persona.core.contracts.AssistantNotificationRecord
import persona.core.contracts.AssistantNotificationsResponse
import persona.core.contracts.PushInterceptsResponse
import persona.core.contracts.api.InboxHistoryApi
import persona.core.contracts.api.InboxHistoryFetchResult

@OptIn(ExperimentalCoroutinesApi::class)
class InboxHistoryControllerTest {
    private val fixedClock = Clock.fixed(Instant.parse("2026-12-05T12:00:00Z"), ZoneOffset.UTC)

    @Test fun failedConcurrentAckRevertsOnlyFailedEntryWithoutClobberingSibling() = runTest {
        val recA = AssistantNotificationRecord(
            id = "ntf-a",
            title = "First alert",
            at = "2026-12-05T11:30:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val recB = AssistantNotificationRecord(
            id = "ntf-b",
            title = "Second alert",
            at = "2026-12-05T11:00:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val deferredA = CompletableDeferred<AssistantNotificationRecord>()
        val deferredB = CompletableDeferred<AssistantNotificationRecord>()
        val api = ControlledHistoryApi(
            initialRecords = listOf(recA, recB),
            ackHandler = { id, _ ->
                when (id) {
                    "ntf-a" -> deferredA.await()
                    "ntf-b" -> deferredB.await()
                    else -> error("unexpected id $id")
                }
            },
        )

        val controller = InboxHistoryController(api = api, scope = this, clock = fixedClock)
        controller.loadIfNeeded()
        advanceUntilIdle()

        val entryA = controller.entries.first { it.id == "ntf-a" }
        val entryB = controller.entries.first { it.id == "ntf-b" }

        // Trigger both toggles concurrently.
        controller.toggleAck(entryA)
        controller.toggleAck(entryB)
        assertTrue(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertTrue(controller.entries.first { it.id == "ntf-b" }.isHandled)

        // Second notification succeeds on the hub first.
        deferredB.complete(
            recB.copy(ack = AssistantNotificationAck(state = AssistantNotificationAck.HANDLED, at = "2026-12-05T12:00:05Z")),
        )
        advanceUntilIdle()
        assertTrue(controller.entries.first { it.id == "ntf-b" }.isHandled)

        // First notification fails: only ntf-a rolls back; ntf-b stays handled with server ack timestamp.
        deferredA.completeExceptionally(IOException("network down"))
        advanceUntilIdle()

        val afterA = controller.entries.first { it.id == "ntf-a" }
        val afterB = controller.entries.first { it.id == "ntf-b" }
        assertFalse(afterA.isHandled)
        assertNull(afterA.record?.ack?.at)
        assertTrue(afterB.isHandled)
        assertEquals("2026-12-05T12:00:05Z", afterB.record?.ack?.at)
        assertTrue(controller.ackError)
        assertTrue(controller.busyIds.isEmpty())
    }

    @Test fun failedAckAfterInFlightRefreshPreservesNewlyFetchedRecordsAndRestoresPriorAck() = runTest {
        val originalHandledAt = "2026-12-05T10:15:00Z"
        val recA = AssistantNotificationRecord(
            id = "ntf-a",
            title = "Handled briefing",
            at = "2026-12-05T10:00:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.HANDLED, at = originalHandledAt),
        )
        val recNew = AssistantNotificationRecord(
            id = "ntf-new",
            title = "Fresh alert from websocket refresh",
            at = "2026-12-05T11:55:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val ackDeferred = CompletableDeferred<AssistantNotificationRecord>()
        val api = ControlledHistoryApi(
            initialRecords = listOf(recA),
            ackHandler = { _, _ -> ackDeferred.await() },
        )

        val controller = InboxHistoryController(api = api, scope = this, clock = fixedClock)
        controller.loadIfNeeded()
        advanceUntilIdle()

        // User taps Reopen on ntf-a (handled -> unhandled optimistically).
        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        assertFalse(controller.entries.first { it.id == "ntf-a" }.isHandled)

        // While Reopen is in flight, a WebSocket refresh fetches a new record ntf-new.
        api.records = listOf(recNew, recA)
        controller.refresh(pull = false)
        advanceUntilIdle()
        assertEquals(listOf("ntf-new", "ntf-a"), controller.entries.map { it.id })

        // Reopen then fails: ntf-new must remain in the list and ntf-a must retain its prior handled ack.
        ackDeferred.completeExceptionally(IOException("timeout"))
        advanceUntilIdle()

        assertEquals(listOf("ntf-new", "ntf-a"), controller.entries.map { it.id })
        val afterA = controller.entries.first { it.id == "ntf-a" }
        assertTrue(afterA.isHandled)
        assertEquals(originalHandledAt, afterA.record?.ack?.at)
        assertFalse(controller.entries.first { it.id == "ntf-new" }.isHandled)
        assertTrue(controller.ackError)
        assertTrue(controller.busyIds.isEmpty())
    }

    @Test fun staleRefreshReturningAfterSuccessfulAckPreservesHandledStateAndFilterVisibility() = runTest {
        val recA = AssistantNotificationRecord(
            id = "ntf-a",
            title = "Initial title",
            at = "2026-12-05T11:30:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val recNew = AssistantNotificationRecord(
            id = "ntf-new",
            title = "Fresh alert",
            at = "2026-12-05T11:45:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val serverAckAt = "2026-12-05T12:00:05Z"
        val refreshGate = CompletableDeferred<InboxHistoryFetchResult<AssistantNotificationsResponse>>()
        var fetchCount = 0
        val api = ControlledHistoryApi(
            initialRecords = listOf(recA),
            notificationsHandler = { _, _ ->
                fetchCount += 1
                if (fetchCount == 1) {
                    InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(recA)))
                } else {
                    refreshGate.await()
                }
            },
            ackHandler = { _, _ ->
                recA.copy(ack = AssistantNotificationAck(state = AssistantNotificationAck.HANDLED, at = serverAckAt))
            },
        )

        val controller = InboxHistoryController(api = api, scope = this, clock = fixedClock)
        controller.loadIfNeeded()
        advanceUntilIdle()
        controller.selectFilter(InboxHistoryFilter.Unhandled)
        assertEquals(listOf("ntf-a"), controller.visibleEntries.map { it.id })

        // Start a slow refresh first.
        controller.refresh(pull = true)
        runCurrent()
        assertTrue(controller.refreshing)

        // While the refresh is in flight, mark ntf-a handled and let the ack finish.
        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        runCurrent()
        assertTrue(controller.busyIds.isEmpty())
        assertTrue(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertTrue(controller.visibleEntries.isEmpty())

        // The older refresh now completes with a stale unhandled snapshot of ntf-a and a newer metadata/record.
        refreshGate.complete(
            InboxHistoryFetchResult.Ok(
                AssistantNotificationsResponse(
                    notifications = listOf(
                        recNew,
                        recA.copy(title = "Updated title"),
                    ),
                ),
            ),
        )
        advanceUntilIdle()

        val afterA = controller.entries.first { it.id == "ntf-a" }
        assertTrue(afterA.isHandled)
        assertEquals(serverAckAt, afterA.record?.ack?.at)
        assertEquals("Updated title", afterA.title)
        assertEquals(listOf("ntf-new"), controller.visibleEntries.map { it.id })

        controller.selectFilter(InboxHistoryFilter.Handled)
        assertEquals(listOf("ntf-a"), controller.visibleEntries.map { it.id })
    }

    @Test fun staleRefreshReturningAfterSuccessfulReopenDoesNotResurfaceUnderHandledFilter() = runTest {
        val originalHandledAt = "2026-12-05T10:00:00Z"
        val recA = AssistantNotificationRecord(
            id = "ntf-a",
            title = "Handled briefing",
            at = "2026-12-05T10:00:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.HANDLED, at = originalHandledAt),
        )
        val refreshGate = CompletableDeferred<InboxHistoryFetchResult<AssistantNotificationsResponse>>()
        var fetchCount = 0
        val api = ControlledHistoryApi(
            initialRecords = listOf(recA),
            notificationsHandler = { _, _ ->
                fetchCount += 1
                if (fetchCount == 1) {
                    InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(recA)))
                } else {
                    refreshGate.await()
                }
            },
            ackHandler = { _, _ ->
                recA.copy(ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED, at = null))
            },
        )

        val controller = InboxHistoryController(api = api, scope = this, clock = fixedClock)
        controller.loadIfNeeded()
        advanceUntilIdle()
        controller.selectFilter(InboxHistoryFilter.Handled)
        assertEquals(listOf("ntf-a"), controller.visibleEntries.map { it.id })

        controller.refresh(pull = true)
        runCurrent()

        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        runCurrent()
        assertFalse(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertTrue(controller.visibleEntries.isEmpty())

        // Stale refresh returns the old handled record.
        refreshGate.complete(InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(recA))))
        advanceUntilIdle()

        val afterA = controller.entries.first { it.id == "ntf-a" }
        assertFalse(afterA.isHandled)
        assertNull(afterA.record?.ack?.at)
        assertTrue(controller.visibleEntries.isEmpty())

        controller.selectFilter(InboxHistoryFilter.Unhandled)
        assertEquals(listOf("ntf-a"), controller.visibleEntries.map { it.id })
    }

    @Test fun refreshCompletingWhileAckInFlightPreservesOptimisticAckUntilAckCompletes() = runTest {
        val recA = AssistantNotificationRecord(
            id = "ntf-a",
            title = "Pending alert",
            at = "2026-12-05T11:30:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val recNew = AssistantNotificationRecord(
            id = "ntf-new",
            title = "New alert",
            at = "2026-12-05T11:45:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val ackDeferred = CompletableDeferred<AssistantNotificationRecord>()
        val api = ControlledHistoryApi(
            initialRecords = listOf(recA),
            ackHandler = { _, _ -> ackDeferred.await() },
        )

        val controller = InboxHistoryController(api = api, scope = this, clock = fixedClock)
        controller.loadIfNeeded()
        advanceUntilIdle()

        // Start ack first; it stays in flight while a refresh starts and finishes with stale state.
        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        assertTrue(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertTrue("ntf-a" in controller.busyIds)

        api.records = listOf(recNew, recA)
        controller.refresh(pull = false)
        runCurrent()

        // The stale refresh must not flip ntf-a back while the ack is still in flight.
        assertEquals(listOf("ntf-new", "ntf-a"), controller.entries.map { it.id })
        assertTrue(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertEquals("2026-12-05T12:00:00Z", controller.entries.first { it.id == "ntf-a" }.record?.ack?.at)
        assertFalse(controller.entries.first { it.id == "ntf-new" }.isHandled)

        val confirmedAt = "2026-12-05T12:00:08Z"
        ackDeferred.complete(
            recA.copy(ack = AssistantNotificationAck(state = AssistantNotificationAck.HANDLED, at = confirmedAt)),
        )
        advanceUntilIdle()

        val afterA = controller.entries.first { it.id == "ntf-a" }
        assertTrue(afterA.isHandled)
        assertEquals(confirmedAt, afterA.record?.ack?.at)
        assertTrue(controller.busyIds.isEmpty())
    }

    @Test fun inFlightAckCompletingBeforeInFlightRefreshPreservesConfirmedAck() = runTest {
        val recA = AssistantNotificationRecord(
            id = "ntf-a",
            title = "Pending alert",
            at = "2026-12-05T11:30:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val ackDeferred = CompletableDeferred<AssistantNotificationRecord>()
        val refreshGate = CompletableDeferred<InboxHistoryFetchResult<AssistantNotificationsResponse>>()
        var fetchCount = 0
        val api = ControlledHistoryApi(
            initialRecords = listOf(recA),
            notificationsHandler = { _, _ ->
                fetchCount += 1
                if (fetchCount == 1) {
                    InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(recA)))
                } else {
                    refreshGate.await()
                }
            },
            ackHandler = { _, _ -> ackDeferred.await() },
        )

        val controller = InboxHistoryController(api = api, scope = this, clock = fixedClock)
        controller.loadIfNeeded()
        advanceUntilIdle()

        // 1) Ack starts first and stays in flight.
        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        runCurrent()
        assertTrue("ntf-a" in controller.busyIds)

        // 2) Refresh starts while ack is still in flight.
        controller.refresh(pull = true)
        runCurrent()

        // 3) Ack succeeds and clears busyIds before the refresh returns.
        val confirmedAt = "2026-12-05T12:00:09Z"
        ackDeferred.complete(
            recA.copy(ack = AssistantNotificationAck(state = AssistantNotificationAck.HANDLED, at = confirmedAt)),
        )
        runCurrent()
        assertTrue(controller.busyIds.isEmpty())

        // 4) The refresh returns a stale unhandled snapshot; confirmed ack must stay intact.
        refreshGate.complete(InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(recA))))
        advanceUntilIdle()

        val afterA = controller.entries.first { it.id == "ntf-a" }
        assertTrue(afterA.isHandled)
        assertEquals(confirmedAt, afterA.record?.ack?.at)
    }

    @Test fun failedAckDoesNotPinLocalStateAgainstRemoteRefresh() = runTest {
        val recA = AssistantNotificationRecord(
            id = "ntf-a",
            title = "Alert",
            at = "2026-12-05T11:30:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val firstAckDeferred = CompletableDeferred<AssistantNotificationRecord>()
        val refreshGate1 = CompletableDeferred<InboxHistoryFetchResult<AssistantNotificationsResponse>>()
        val refreshGate2 = CompletableDeferred<InboxHistoryFetchResult<AssistantNotificationsResponse>>()
        var fetchCount = 0
        var ackCount = 0
        val api = ControlledHistoryApi(
            initialRecords = listOf(recA),
            notificationsHandler = { _, _ ->
                fetchCount += 1
                when (fetchCount) {
                    1 -> InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(recA)))
                    2 -> refreshGate1.await()
                    3 -> refreshGate2.await()
                    else -> InboxHistoryFetchResult.Ok(
                        AssistantNotificationsResponse(
                            notifications = listOf(
                                recA.copy(
                                    ack = AssistantNotificationAck(
                                        state = AssistantNotificationAck.HANDLED,
                                        at = "2026-12-05T12:03:00Z",
                                    ),
                                ),
                            ),
                        ),
                    )
                }
            },
            ackHandler = { _, handled ->
                ackCount += 1
                when (ackCount) {
                    1 -> firstAckDeferred.await()
                    2 -> recA.copy(
                        ack = AssistantNotificationAck(
                            state = if (handled) AssistantNotificationAck.HANDLED else AssistantNotificationAck.UNHANDLED,
                            at = "2026-12-05T12:00:10Z",
                        ),
                    )
                    else -> throw IOException("reopen failed")
                }
            },
        )

        val controller = InboxHistoryController(api = api, scope = this, clock = fixedClock)
        controller.loadIfNeeded()
        advanceUntilIdle()

        // Part 1: ack starts, refresh starts, ack fails and rolls back, then refresh returns remote handled state.
        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        runCurrent()
        controller.refresh(pull = false)
        runCurrent()

        firstAckDeferred.completeExceptionally(IOException("network error"))
        runCurrent()
        assertFalse(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertTrue(controller.ackError)
        assertTrue(controller.busyIds.isEmpty())

        val remoteAckAt = "2026-12-05T12:00:07Z"
        refreshGate1.complete(
            InboxHistoryFetchResult.Ok(
                AssistantNotificationsResponse(
                    notifications = listOf(
                        recA.copy(ack = AssistantNotificationAck(state = AssistantNotificationAck.HANDLED, at = remoteAckAt)),
                    ),
                ),
            ),
        )
        advanceUntilIdle()
        assertTrue(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertEquals(remoteAckAt, controller.entries.first { it.id == "ntf-a" }.record?.ack?.at)

        // Part 2: refresh starts -> local reopen succeeds -> subsequent ack fails -> stale refresh still preserves
        // the earlier confirmed local reopen, and a later fresh refresh can update from server.
        controller.refresh(pull = false)
        runCurrent()

        // Reopen succeeds (ackCount == 2) -> unhandled.
        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        runCurrent()
        assertFalse(controller.entries.first { it.id == "ntf-a" }.isHandled)

        // Next mark-handled fails (ackCount == 3) -> rolls back to unhandled.
        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        runCurrent()
        assertFalse(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertTrue(controller.ackError)

        // Stale refresh2 returns old handled snapshot; earlier confirmed reopen still wins.
        refreshGate2.complete(
            InboxHistoryFetchResult.Ok(
                AssistantNotificationsResponse(
                    notifications = listOf(
                        recA.copy(ack = AssistantNotificationAck(state = AssistantNotificationAck.HANDLED, at = remoteAckAt)),
                    ),
                ),
            ),
        )
        advanceUntilIdle()
        assertFalse(controller.entries.first { it.id == "ntf-a" }.isHandled)

        // A new refresh after all local acks finished accepts remote state freely.
        controller.refresh(pull = false)
        advanceUntilIdle()
        assertTrue(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertEquals("2026-12-05T12:03:00Z", controller.entries.first { it.id == "ntf-a" }.record?.ack?.at)
    }

    @Test fun concurrentAckAndUnackPreserveLatestLocalStateAndAllowLaterRemoteUpdate() = runTest {
        val recA = AssistantNotificationRecord(
            id = "ntf-a",
            title = "First alert",
            at = "2026-12-05T11:30:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val recB = AssistantNotificationRecord(
            id = "ntf-b",
            title = "Second alert",
            at = "2026-12-05T11:00:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val refreshGate = CompletableDeferred<InboxHistoryFetchResult<AssistantNotificationsResponse>>()
        var fetchCount = 0
        val api = ControlledHistoryApi(
            initialRecords = listOf(recA, recB),
            notificationsHandler = { _, _ ->
                fetchCount += 1
                when (fetchCount) {
                    1 -> InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(recA, recB)))
                    2 -> refreshGate.await()
                    else -> InboxHistoryFetchResult.Ok(
                        AssistantNotificationsResponse(
                            notifications = listOf(
                                recA.copy(
                                    ack = AssistantNotificationAck(
                                        state = AssistantNotificationAck.HANDLED,
                                        at = "2026-12-05T12:05:00Z",
                                    ),
                                ),
                                recB.copy(
                                    ack = AssistantNotificationAck(
                                        state = AssistantNotificationAck.UNHANDLED,
                                        at = null,
                                    ),
                                ),
                            ),
                        ),
                    )
                }
            },
            ackHandler = { id, handled ->
                val base = if (id == "ntf-a") recA else recB
                base.copy(
                    ack = AssistantNotificationAck(
                        state = if (handled) AssistantNotificationAck.HANDLED else AssistantNotificationAck.UNHANDLED,
                        at = if (handled) "2026-12-05T12:00:05Z" else null,
                    ),
                )
            },
        )

        val controller = InboxHistoryController(api = api, scope = this, clock = fixedClock)
        controller.loadIfNeeded()
        advanceUntilIdle()

        // Start refresh2 and keep it in flight.
        controller.refresh(pull = true)
        runCurrent()

        // Toggle A handled -> unhandled, and toggle B handled while refresh2 is in flight.
        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        controller.toggleAck(controller.entries.first { it.id == "ntf-b" })
        runCurrent()
        assertTrue(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertTrue(controller.entries.first { it.id == "ntf-b" }.isHandled)

        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        runCurrent()
        assertFalse(controller.entries.first { it.id == "ntf-a" }.isHandled)

        // Stale refresh2 returns intermediate/old states (A handled, B unhandled).
        refreshGate.complete(
            InboxHistoryFetchResult.Ok(
                AssistantNotificationsResponse(
                    notifications = listOf(
                        recA.copy(
                            ack = AssistantNotificationAck(
                                state = AssistantNotificationAck.HANDLED,
                                at = "2026-12-05T11:59:00Z",
                            ),
                        ),
                        recB,
                    ),
                ),
            ),
        )
        advanceUntilIdle()

        assertFalse(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertTrue(controller.entries.first { it.id == "ntf-b" }.isHandled)
        assertEquals("2026-12-05T12:00:05Z", controller.entries.first { it.id == "ntf-b" }.record?.ack?.at)

        // Subsequent refresh with no concurrent local ack must apply remote updates cleanly.
        controller.refresh(pull = false)
        advanceUntilIdle()

        assertTrue(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertEquals("2026-12-05T12:05:00Z", controller.entries.first { it.id == "ntf-a" }.record?.ack?.at)
        assertFalse(controller.entries.first { it.id == "ntf-b" }.isHandled)
    }

    @Test fun slowHeldPushesAfterNotificationsStillProtectsAckCompletedMidRefresh() = runTest {
        val recA = AssistantNotificationRecord(
            id = "ntf-a",
            title = "Alert",
            at = "2026-12-05T11:30:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val heldPushesGate = CompletableDeferred<PushInterceptsResponse?>()
        var heldCalls = 0
        val api = ControlledHistoryApi(
            initialRecords = listOf(recA),
            gradingEnabled = true,
            heldPushesHandler = {
                heldCalls += 1
                if (heldCalls == 1) {
                    PushInterceptsResponse(intercepts = emptyList())
                } else {
                    heldPushesGate.await()
                }
            },
            ackHandler = { _, _ ->
                recA.copy(
                    ack = AssistantNotificationAck(
                        state = AssistantNotificationAck.HANDLED,
                        at = "2026-12-05T12:00:12Z",
                    ),
                )
            },
        )

        val controller = InboxHistoryController(api = api, scope = this, clock = fixedClock)
        controller.loadIfNeeded()
        advanceUntilIdle()

        // Start refresh: notifications() resolves immediately with stale unhandled recA, then suspends on heldPushes().
        controller.refresh(pull = true)
        runCurrent()
        assertTrue(controller.refreshing)

        // Ack completes while loadOnce is suspended on heldPushes().
        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        runCurrent()
        assertTrue(controller.entries.first { it.id == "ntf-a" }.isHandled)

        heldPushesGate.complete(PushInterceptsResponse(intercepts = emptyList()))
        advanceUntilIdle()

        assertTrue(controller.entries.first { it.id == "ntf-a" }.isHandled)
        assertEquals("2026-12-05T12:00:12Z", controller.entries.first { it.id == "ntf-a" }.record?.ack?.at)
    }

    @Test fun separateManagerControllersAndUnsupportedResetDoNotLeakAckTracking() = runTest {
        val sharedRec = AssistantNotificationRecord(
            id = "ntf-shared",
            title = "Shared id",
            at = "2026-12-05T11:30:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val refreshGateMgrB = CompletableDeferred<InboxHistoryFetchResult<AssistantNotificationsResponse>>()
        var mgrBFetches = 0
        var mgrAFetches = 0
        val api = ControlledHistoryApi(
            initialRecords = listOf(sharedRec),
            notificationsHandler = { _, manager ->
                when (manager) {
                    "mgr-a" -> {
                        mgrAFetches += 1
                        when (mgrAFetches) {
                            1 -> InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(sharedRec)))
                            2 -> InboxHistoryFetchResult.Unsupported
                            else -> InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(sharedRec)))
                        }
                    }
                    "mgr-b" -> {
                        mgrBFetches += 1
                        if (mgrBFetches == 1) {
                            InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(sharedRec)))
                        } else {
                            refreshGateMgrB.await()
                        }
                    }
                    else -> InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = listOf(sharedRec)))
                }
            },
            ackHandler = { _, _ ->
                sharedRec.copy(
                    ack = AssistantNotificationAck(
                        state = AssistantNotificationAck.HANDLED,
                        at = "2026-12-05T12:00:15Z",
                    ),
                )
            },
        )

        val controllerA = InboxHistoryController(api = api, scope = this, manager = "mgr-a", clock = fixedClock)
        val controllerB = InboxHistoryController(api = api, scope = this, manager = "mgr-b", clock = fixedClock)
        controllerA.loadIfNeeded()
        controllerB.loadIfNeeded()
        advanceUntilIdle()

        // Start refresh on controllerB, then ack same notification id on controllerA.
        controllerB.refresh(pull = true)
        runCurrent()
        controllerA.toggleAck(controllerA.entries.first { it.id == "ntf-shared" })
        runCurrent()
        assertTrue(controllerA.entries.first { it.id == "ntf-shared" }.isHandled)

        // controllerB receives remote handled update cleanly without interference from controllerA.
        refreshGateMgrB.complete(
            InboxHistoryFetchResult.Ok(
                AssistantNotificationsResponse(
                    notifications = listOf(
                        sharedRec.copy(
                            ack = AssistantNotificationAck(
                                state = AssistantNotificationAck.HANDLED,
                                at = "2026-12-05T12:01:00Z",
                            ),
                        ),
                    ),
                ),
            ),
        )
        advanceUntilIdle()
        assertTrue(controllerB.entries.first { it.id == "ntf-shared" }.isHandled)
        assertEquals("2026-12-05T12:01:00Z", controllerB.entries.first { it.id == "ntf-shared" }.record?.ack?.at)

        // controllerA transitions through Unsupported (clearing records and ack tracking), then back to Ok.
        controllerA.refresh(pull = false)
        advanceUntilIdle()
        assertEquals(InboxHistoryLoadState.Unsupported, controllerA.loadState)
        assertTrue(controllerA.entries.isEmpty())

        controllerA.refresh(pull = false)
        advanceUntilIdle()
        assertEquals(InboxHistoryLoadState.Ready, controllerA.loadState)
        assertFalse(controllerA.entries.first { it.id == "ntf-shared" }.isHandled)
    }

    @Test fun cancelledAckRethrowsCancellationAndClearsBusyWithoutPoisoningRefresh() = runTest {
        val recA = AssistantNotificationRecord(
            id = "ntf-a",
            title = "Cancellable alert",
            at = "2026-12-05T11:30:00Z",
            ack = AssistantNotificationAck(state = AssistantNotificationAck.UNHANDLED),
        )
        val api = ControlledHistoryApi(
            initialRecords = listOf(recA),
            ackHandler = { _, _ -> throw CancellationException("ack cancelled") },
        )

        val controller = InboxHistoryController(api = api, scope = this, clock = fixedClock)
        controller.loadIfNeeded()
        advanceUntilIdle()

        controller.toggleAck(controller.entries.first { it.id == "ntf-a" })
        advanceUntilIdle()

        assertTrue(controller.busyIds.isEmpty())
        assertFalse(controller.ackError)

        // A subsequent refresh restores the authoritative remote state cleanly.
        controller.refresh(pull = false)
        advanceUntilIdle()
        assertFalse(controller.entries.first { it.id == "ntf-a" }.isHandled)
    }

    private class ControlledHistoryApi(
        initialRecords: List<AssistantNotificationRecord>,
        private val gradingEnabled: Boolean = false,
        private val notificationsHandler: (suspend (Int, String?) -> InboxHistoryFetchResult<AssistantNotificationsResponse>)? = null,
        private val heldPushesHandler: (suspend () -> PushInterceptsResponse?)? = null,
        private val ackHandler: suspend (String, Boolean) -> AssistantNotificationRecord,
    ) : InboxHistoryApi {
        var records: List<AssistantNotificationRecord> = initialRecords

        override suspend fun notifications(
            limit: Int,
            manager: String?,
        ): InboxHistoryFetchResult<AssistantNotificationsResponse> =
            notificationsHandler?.invoke(limit, manager)
                ?: InboxHistoryFetchResult.Ok(AssistantNotificationsResponse(notifications = records))

        override suspend fun setNotificationAck(
            id: String,
            handled: Boolean,
            manager: String?,
        ): AssistantNotificationRecord = ackHandler(id, handled)

        override suspend fun pushGradingEnabled(): Boolean? = gradingEnabled

        override suspend fun heldPushes(): PushInterceptsResponse? =
            heldPushesHandler?.invoke()
    }
}
