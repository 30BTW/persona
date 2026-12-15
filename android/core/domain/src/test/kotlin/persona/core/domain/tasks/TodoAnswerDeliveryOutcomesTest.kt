package persona.core.domain.tasks

import java.io.File
import java.time.Clock
import java.time.Instant
import java.time.ZoneOffset
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceUntilIdle
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.FeedItem
import persona.core.contracts.FeedResponse
import persona.core.contracts.Hello
import persona.core.contracts.JsonCodec
import persona.core.contracts.ServerEvent
import persona.core.contracts.TaskPlan
import persona.core.contracts.Todo
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoSendStateEvent
import persona.core.contracts.api.AskAnswer
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HubCodedFailure
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.RoutedAnswerResult
import persona.core.contracts.api.SocketHello
import persona.core.contracts.api.TaskAnswerDelivery
import persona.core.contracts.api.TaskAnswerOutcome
import persona.core.contracts.api.TasksApi
import persona.core.contracts.api.TodoAnswerDeliveryRecord
import persona.core.contracts.api.TodoAnswerDeliveryStatus
import persona.core.contracts.generated.TodoAskAnswer
import persona.core.contracts.generated.TodoAskAnswered
import persona.core.contracts.generated.TodoAskOutcome
import persona.core.contracts.generated.TodoDecisionOption

/**
 * Domain tests for `spec/fixtures/todo-writes/outcomes.json` (including `settlements`),
 * `TodoAnswerDeliveryTracker`, and `TasksStore` delivery tracking across `/asks/{ask}/answer`,
 * `/accept`, and `/conversations/{id}/route` (#25446).
 */
@OptIn(ExperimentalCoroutinesApi::class)
class TodoAnswerDeliveryOutcomesTest {
    private class CodedError(
        override val message: String,
        override val status: Int?,
        override val code: String?,
        override val delivered: String? = "none",
        override val recorded: Boolean = false,
        override val dialog: String? = null,
        override val machineId: String? = null,
        override val sessionId: String? = null,
    ) : Exception(message), HubCodedFailure

    private val fixedClock = Clock.fixed(Instant.parse("2026-12-10T09:00:00Z"), ZoneOffset.UTC)

    @Test fun replaysAllFixtureSettlementsOnceAndIgnoresUnknownProcessingAndDuplicates() {
        val fixture = findOutcomesFixture()
        val settlements = JsonCodec.parseToJsonElement(fixture.readText()).jsonObject["settlements"]!!.jsonArray
        assertEquals(3, settlements.size)

        val trusted = SocketHello(generation = 1L, hello = Hello(hubId = "h1", todoSendState = 1))

        for (element in settlements) {
            val item = element.jsonObject
            val name = item["name"]!!.jsonPrimitive.content
            val expectedState = item["expected"]!!.jsonObject["state"]!!.jsonPrimitive.content
            val tracker = TodoAnswerDeliveryTracker(fixedClock)

            val pending = tracker.trackPending(
                todoId = "todo-kyoto",
                round = "2026-12-10T09:00:00Z",
                operationId = "OP-$name",
                chosen = "Ryokan Hanami",
                deliveryRef = "todo-kyoto@ref",
            )
            assertEquals(TodoAnswerDeliveryStatus.Pending, pending.status)

            // processing and unknown keep Pending (non-terminal).
            assertNull(
                tracker.onEvent(
                    TodoSendStateEvent("todo-kyoto", "op-${name.lowercase()}", "processing", "2026-12-10T09:00:01Z", socketGeneration = 1L),
                    trusted,
                ),
            )
            assertNull(
                tracker.onEvent(
                    TodoSendStateEvent("todo-kyoto", "op-${name.lowercase()}", "unknown", "2026-12-10T09:00:02Z", socketGeneration = 1L),
                    trusted,
                ),
            )
            assertEquals(TodoAnswerDeliveryStatus.Pending, tracker.deliveryFor("todo-kyoto", "2026-12-10T09:00:00Z")?.status)

            // Final settlement arrives once.
            val settled = tracker.onEvent(
                TodoSendStateEvent("todo-kyoto", "op-${name.lowercase()}", expectedState, "2026-12-10T09:00:05Z", socketGeneration = 1L),
                trusted,
            )
            assertNotNull("Settlement $name must settle", settled)
            val expectedStatus = if (expectedState == "delivered") {
                TodoAnswerDeliveryStatus.Delivered
            } else {
                TodoAnswerDeliveryStatus.RecordedRefused
            }
            assertEquals("Settlement $name status", expectedStatus, settled!!.status)
            assertEquals(expectedStatus, tracker.deliveryFor("todo-kyoto", "2026-12-10T09:00:00Z")?.status)

            // Telling it again changes nothing ("Settled later, once").
            val opposite = if (expectedState == "delivered") "failed" else "delivered"
            assertNull(
                tracker.onEvent(
                    TodoSendStateEvent("todo-kyoto", "op-${name.lowercase()}", opposite, "2026-12-10T09:00:09Z", socketGeneration = 1L),
                    trusted,
                ),
            )
            assertEquals(expectedStatus, tracker.deliveryFor("todo-kyoto", "2026-12-10T09:00:00Z")?.status)
        }
    }

    @Test fun earlyWebSocketSettlementBeforeHttpReplyAndLegacyHubUntrustedEventsAreHandled() {
        val tracker = TodoAnswerDeliveryTracker(fixedClock)
        val legacyHello = SocketHello(generation = 1L, hello = Hello(hubId = "old", features = listOf("todo_send_state")))
        val modernHello = SocketHello(generation = 2L, hello = Hello(hubId = "new", todoSendState = 1))

        // Untrusted legacy hub event is ignored.
        tracker.trackPending("todo-old", "r1", "op-old", "Hanami")
        assertNull(
            tracker.onEvent(
                TodoSendStateEvent("todo-old", "op-old", "delivered", "2026-12-10T09:00:02Z", socketGeneration = 1L),
                legacyHello,
            ),
        )
        assertEquals(TodoAnswerDeliveryStatus.Pending, tracker.deliveryFor("todo-old", "r1")?.status)

        // Wrong socket generation is rejected even on a modern hub.
        assertNull(
            tracker.onEvent(
                TodoSendStateEvent("todo-old", "op-old", "delivered", "2026-12-10T09:00:03Z", socketGeneration = 1L),
                modernHello,
            ),
        )
        assertEquals(TodoAnswerDeliveryStatus.Pending, tracker.deliveryFor("todo-old", "r1")?.status)

        // Early WS final event arrives before trackPending() registers the op id.
        assertNull(
            tracker.onEvent(
                TodoSendStateEvent("todo-fast", "op-fast", "delivered", "2026-12-10T09:00:04Z", socketGeneration = 2L),
                modernHello,
            ),
        )
        val immediatelySettled = tracker.trackPending("todo-fast", "r2", "OP-FAST", "Kaede", "ref-fast")
        assertEquals(TodoAnswerDeliveryStatus.Delivered, immediatelySettled.status)
    }

    @Test fun staleConflictDoesNotSwallowRecordedTrue409AndExtractsReadableReason() {
        val recorded409 = CodedError(
            message = "Unsent draft in input box",
            status = 409,
            code = "conflict",
            delivered = "none",
            recorded = true,
        )
        assertFalse(isStaleAskConflict(recorded409))
        assertTrue(isRecordedDeliveryRefusal(recorded409))
        assertEquals("Unsent draft in input box", recordedDeliveryRefusalReason(recorded409))

        val plainStale409 = CodedError(
            message = "Already handled",
            status = 409,
            code = "ask_stale",
            delivered = "none",
            recorded = false,
        )
        assertTrue(isStaleAskConflict(plainStale409))
        assertFalse(isRecordedDeliveryRefusal(plainStale409))
    }

    @Test fun tasksStoreTracksPendingAnswersThroughTodoSendStateAndHandlesBriefAndRoutedOutcomes() = runTest {
        val dispatcher = StandardTestDispatcher(testScheduler)
        val scope = TestScope(dispatcher)
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 16)
        val hello = MutableStateFlow<SocketHello?>(SocketHello(1L, Hello(hubId = "hub", todoSendState = 1)))
        val connection = object : HubConnection {
            override val state = MutableStateFlow<ConnectionState>(ConnectionState.Online)
            override val currentHello = hello
            override val events = events
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val askedAt = "2026-12-10T09:00:00Z"
        val todo = Todo(
            id = "todo-kyoto",
            title = "Book Kyoto ryokan",
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Which ryokan?",
                askedAt = askedAt,
                recommend = "Ryokan Hanami",
                options = listOf(TodoDecisionOption(label = "Ryokan Hanami"), TodoDecisionOption(label = "Kaede")),
            ),
        )
        val recordedOpIds = mutableListOf<String>()
        var acceptOutcome: () -> TaskAnswerOutcome = { TaskAnswerOutcome(TaskAnswerDelivery.Pending, "ref-brief") }
        var routeBehavior: () -> RoutedAnswerResult = {
            RoutedAnswerResult(
                item = FeedItem(id = "f-1", conversation = "conv-1", at = askedAt, kind = "routed"),
                delivery = TaskAnswerDelivery.Pending,
                deliveryRef = "ref-route",
            )
        }
        val api = object : TasksApi {
            override val features = MutableStateFlow(setOf("todo_asks"))
            override suspend fun todos() = listOf(todo)
            override suspend fun acceptTaskWithDelivery(todoId: String, askedAt: String) = acceptOutcome()
            override suspend fun answerAsk(
                todoId: String,
                askId: String,
                answer: TodoAskAnswer,
                operationId: String?,
            ): TodoAskAnswered {
                recordedOpIds += operationId.orEmpty()
                return TodoAskAnswered(ask = askId, outcome = TodoAskOutcome.ANSWERED, delivered = "pending", deliveryRef = "ref-ask")
            }
            override suspend fun routeWithDelivery(
                conversation: String,
                todoId: String,
                text: String,
                askedAt: String?,
                operationId: String?,
            ): RoutedAnswerResult {
                recordedOpIds += operationId.orEmpty()
                return routeBehavior()
            }
            override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList())
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("unused")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String? = null
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        }

        val store = TasksStore(api, connection, scope, clock = fixedClock)
        scope.advanceUntilIdle()

        // 1. answerTaskWithDelivery uses asks route with X-Persona-Op-Id when todo_asks is enabled -> Pending -> settled via todo_send_state.
        var gotDelivery: TaskAnswerDelivery? = null
        store.answerTaskWithDelivery(
            todo = todo,
            answer = AskAnswer.Option("Ryokan Hanami"),
            onError = { fail("Unexpected error: $it") },
            onChanged = { fail("Unexpected changed") },
            onDone = { taken, delivery ->
                assertTrue(taken)
                gotDelivery = delivery
            },
        )
        scope.advanceUntilIdle()
        assertEquals(TaskAnswerDelivery.Pending, gotDelivery)
        val opId = recordedOpIds.single()
        assertTrue(opId.isNotBlank())
        assertEquals(TodoAnswerDeliveryStatus.Pending, store.answerDeliveryFor("todo-kyoto", askedAt)?.status)

        // unknown keeps Pending.
        events.tryEmit(TodoSendStateEvent("todo-kyoto", opId.lowercase(), "unknown", "2026-12-10T09:00:02Z", socketGeneration = 1L))
        scope.advanceUntilIdle()
        assertEquals(TodoAnswerDeliveryStatus.Pending, store.answerDeliveryFor("todo-kyoto", askedAt)?.status)

        // failed settles Pending -> RecordedRefused.
        events.tryEmit(TodoSendStateEvent("todo-kyoto", opId.lowercase(), "failed", "2026-12-10T09:00:04Z", socketGeneration = 1L))
        scope.advanceUntilIdle()
        assertEquals(TodoAnswerDeliveryStatus.RecordedRefused, store.answerDeliveryFor("todo-kyoto", askedAt)?.status)

        // 2. acceptBrief: 202 pending -> BriefOutcome.Pending; 423 recorded:true -> BriefOutcome.RecordedRefused (no onError!) -> retry succeeds.
        val briefErrors = mutableListOf<Throwable>()
        store.acceptBrief("todo-brief-1", askedAt, { briefErrors += it })
        scope.advanceUntilIdle()
        assertTrue(briefErrors.isEmpty())
        assertEquals(BriefOutcome.Pending, store.briefOutcomes.value[briefAcceptOutcomeKey("todo-brief-1", askedAt)])

        acceptOutcome = { throw CodedError("Dialog open", 423, "dialog_open", "none", recorded = true, dialog = "Trust?") }
        store.acceptBrief("todo-brief-2", askedAt, { briefErrors += it })
        scope.advanceUntilIdle()
        assertTrue("423 recorded:true must not report a generic error", briefErrors.isEmpty())
        assertEquals(BriefOutcome.RecordedRefused, store.briefOutcomes.value[briefAcceptOutcomeKey("todo-brief-2", askedAt)])
        assertEquals(TodoAnswerDeliveryStatus.RecordedRefused, store.answerDeliveryFor("todo-brief-2", askedAt)?.status)

        acceptOutcome = { TaskAnswerOutcome(TaskAnswerDelivery.RecordedForSupervisor) }
        store.acceptBrief("todo-brief-2", askedAt, { briefErrors += it }, allowRetry = true)
        scope.advanceUntilIdle()
        assertEquals(BriefOutcome.RecordedForSupervisor, store.briefOutcomes.value[briefAcceptOutcomeKey("todo-brief-2", askedAt)])

        // 3. sendRoutedAnswer: 200 pending -> settles to Delivered on todo_send_state; 409 recorded:true -> records RecordedRefused & preserves exception.
        val routedRes = store.sendRoutedAnswer("conv-1", "Ryokan Hanami, please", "todo-route-1", askedAt, operationId = "op-route-settle")
        assertEquals(TaskAnswerDelivery.Pending, routedRes.delivery)
        assertEquals(TodoAnswerDeliveryStatus.Pending, store.answerDeliveryFor("todo-route-1", askedAt)?.status)
        events.tryEmit(TodoSendStateEvent("todo-route-1", "op-route-settle", "delivered", "2026-12-10T09:00:06Z", socketGeneration = 1L))
        scope.advanceUntilIdle()
        assertEquals(TodoAnswerDeliveryStatus.Delivered, store.answerDeliveryFor("todo-route-1", askedAt)?.status)

        routeBehavior = { throw CodedError("Input draft", 409, "input_draft", "none", recorded = true) }
        try {
            store.sendRoutedAnswer("conv-1", "Ryokan Hanami, please", "todo-route-2", askedAt, operationId = "op-route-refused")
            fail("Expected 409 recorded:true to be thrown")
        } catch (err: Throwable) {
            assertTrue(isRecordedDeliveryRefusal(err))
        }
        assertEquals(TodoAnswerDeliveryStatus.RecordedRefused, store.answerDeliveryFor("todo-route-2", askedAt)?.status)
    }

    @Test fun clockSkewOnEventTimestampDoesNotEvictFreshSettlement() {
        val deviceClock = Clock.fixed(Instant.parse("2026-12-15T00:00:00Z"), ZoneOffset.UTC)
        val tracker = TodoAnswerDeliveryTracker(clock = deviceClock)
        val trustedHello = SocketHello(1L, Hello(hubId = "hub", todoSendState = 1))

        tracker.trackPending(
            todoId = "todo-skew",
            round = "2026-12-15T00:00:00Z",
            operationId = "op-skew",
            chosen = "Ryokan Hanami",
        )
        // Server timestamp lags 4 days behind device clock; fresh settlement must still be retained.
        val settled = tracker.onEvent(
            TodoSendStateEvent(
                todoId = "todo-skew",
                clientOpId = "op-skew",
                state = "failed",
                at = "2026-12-10T09:00:03Z",
                socketGeneration = 1L,
            ),
            trustedHello = trustedHello,
        )
        assertNotNull(settled)
        assertEquals(TodoAnswerDeliveryStatus.RecordedRefused, settled?.status)
        assertEquals(
            TodoAnswerDeliveryStatus.RecordedRefused,
            tracker.deliveryFor("todo-skew", "2026-12-15T00:00:00Z")?.status,
        )
    }

    @Test fun earlyFailedSettlementMapsToRecordedRefusedAndSendRoutedUsesRouteWithDelivery() {
        val scope = TestScope()
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 16)
        val trustedHello = SocketHello(1L, Hello(hubId = "hub", todoSendState = 1))
        val hello = MutableStateFlow<SocketHello?>(trustedHello)
        val connection = object : HubConnection {
            override val state = MutableStateFlow<ConnectionState>(ConnectionState.Online)
            override val currentHello = hello
            override val events = events
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val askedAt = "2026-12-10T09:00:00Z"
        val todo = Todo(
            id = "todo-race",
            title = "Race task",
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Pick one",
                askedAt = askedAt,
                options = listOf(TodoDecisionOption(label = "Alpha")),
            ),
        )
        val todo2 = Todo(
            id = "todo-race-2",
            title = "Route refusal task",
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Confirm deploy",
                askedAt = askedAt,
                options = listOf(TodoDecisionOption(label = "Ship")),
            ),
        )
        val routedCalls = mutableListOf<Triple<String, String?, String?>>()
        var failRouteRefusal = false
        val sharedTracker = TodoAnswerDeliveryTracker(clock = fixedClock)
        val externalSettlements = MutableSharedFlow<TodoAnswerDeliveryRecord>(extraBufferCapacity = 16)

        val api = object : TasksApi {
            override val features = MutableStateFlow(setOf("todo_asks"))
            override suspend fun todos() = listOf(todo, todo2)
            override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList())
            override suspend fun answerAsk(
                todoId: String,
                askId: String,
                answer: TodoAskAnswer,
                operationId: String?,
            ): TodoAskAnswered {
                // Simulate WS todo_send_state: failed beating HTTP 200 delivered:"pending" via shared tracker!
                val op = operationId.orEmpty().lowercase()
                sharedTracker.onEvent(
                    TodoSendStateEvent(todoId, op, "failed", "2026-12-10T09:00:01Z", socketGeneration = 1L),
                    trustedHello,
                )
                return TodoAskAnswered(ask = askId, outcome = TodoAskOutcome.ANSWERED, delivered = "pending", deliveryRef = "ref-race")
            }
            override suspend fun routeWithDelivery(
                conversation: String,
                todoId: String,
                text: String,
                askedAt: String?,
                operationId: String?,
            ): RoutedAnswerResult {
                routedCalls += Triple(todoId, askedAt, operationId)
                if (failRouteRefusal) {
                    throw CodedError("Input draft", 409, "input_draft", "none", recorded = true)
                }
                return RoutedAnswerResult(
                    item = FeedItem("f-r", conversation, "2026-12-10T09:00:02Z", "routed", todoId, body = JsonObject(emptyMap())),
                    delivery = TaskAnswerDelivery.Pending,
                    deliveryRef = "ref-route",
                )
            }
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem = error("should use routeWithDelivery")
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String? = null
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        }

        val store = TasksStore(
            api = api,
            connection = connection,
            scope = scope,
            clock = fixedClock,
            answerDeliveryTracker = sharedTracker,
            externalTodoSendSettlements = externalSettlements,
        )
        store.reloadTodos()
        scope.advanceUntilIdle()

        // 1. Early WS failed before HTTP 200 pending must report RecordedRefused (never Pending) and keep ask.
        var gotDelivery: TaskAnswerDelivery? = null
        store.answerTaskWithDelivery(
            todo = todo,
            answer = AskAnswer.Option("Alpha"),
            onError = { fail("Unexpected error: $it") },
            onChanged = { fail("Unexpected changed") },
            onDone = { taken, delivery ->
                assertTrue(taken)
                gotDelivery = delivery
            },
        )
        scope.advanceUntilIdle()
        assertEquals(TaskAnswerDelivery.RecordedRefused, gotDelivery)
        assertEquals(TodoAnswerDeliveryStatus.RecordedRefused, store.answerDeliveryFor("todo-race", askedAt)?.status)
        assertNotNull("Early failed must not clear todo.ask", store.todos.value.first().ask)

        // 2. TasksStore.sendRouted delegates active round to routeWithDelivery(asked_at, opId) and consumes route.
        store.setRoute("conv-1", "todo-race")
        val sent = kotlinx.coroutines.runBlocking { store.sendRouted("conv-1", "Please use Alpha") }
        assertTrue(sent)
        assertEquals(1, routedCalls.size)
        assertEquals("todo-race", routedCalls.single().first)
        assertEquals(askedAt, routedCalls.single().second)
        assertFalse(routedCalls.single().third.isNullOrBlank())
        assertFalse("conv-1" in store.routes.value)
        assertEquals(TodoAnswerDeliveryStatus.Pending, store.answerDeliveryFor("todo-race", askedAt)?.status)

        // 3. Shared external settlement settles Pending -> Delivered without double-handling connection.events.
        val routedOp = routedCalls.single().third!!.lowercase()
        val settled = sharedTracker.onEvent(
            TodoSendStateEvent("todo-race", routedOp, "delivered", "2026-12-10T09:00:05Z", socketGeneration = 1L),
            trustedHello,
        )
        assertNotNull(settled)
        externalSettlements.tryEmit(settled!!)
        scope.advanceUntilIdle()
        assertEquals(TodoAnswerDeliveryStatus.Delivered, store.answerDeliveryFor("todo-race", askedAt)?.status)

        // 4. sendRouted 409 recorded:true records RecordedRefused, consumes route, and preserves refusal error.
        failRouteRefusal = true
        store.setRoute("conv-1", "todo-race-2")
        val refusalErr = runCatching {
            kotlinx.coroutines.runBlocking { store.sendRouted("conv-1", "Retry Ship") }
        }.exceptionOrNull()
        assertNotNull(refusalErr)
        assertTrue(isRecordedDeliveryRefusal(refusalErr!!))
        assertFalse("conv-1" in store.routes.value)
        assertEquals(TodoAnswerDeliveryStatus.RecordedRefused, store.answerDeliveryFor("todo-race-2", askedAt)?.status)
    }

    @Test fun sendRoutedUsesPlainRouteForNonDecideAskAndPendingZeroFeedItemDoesNotPolluteFeeds() {
        val scope = TestScope()
        val events = MutableSharedFlow<ServerEvent>(extraBufferCapacity = 8)
        val connection = object : HubConnection {
            override val state = MutableStateFlow<ConnectionState>(ConnectionState.Online)
            override val currentHello = MutableStateFlow<SocketHello?>(SocketHello(1L, Hello(hubId = "hub", todoSendState = 1)))
            override val events = events
            override fun reconnect() = Unit
            override fun send(message: JsonObject) = true
        }
        val verifyTodo = Todo(
            id = "todo-verify",
            title = "Verify PR",
            ask = TodoAsk(
                outcome = "verify",
                verdict = "Ready to verify?",
                askedAt = "2026-12-10T09:00:00Z",
            ),
        )
        val decideTodo = Todo(
            id = "todo-decide-empty-item",
            title = "Pick cluster",
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Which cluster?",
                askedAt = "2026-12-10T09:05:00Z",
            ),
        )
        val plainRouted = mutableListOf<Triple<String, String, String>>()
        val decisionRouted = mutableListOf<Triple<String, String?, String?>>()
        val api = object : TasksApi {
            override suspend fun todos() = listOf(verifyTodo, decideTodo)
            override suspend fun feed(conversation: String, since: String?) = FeedResponse(emptyList())
            override suspend fun route(conversation: String, todoId: String, text: String): FeedItem {
                plainRouted += Triple(conversation, todoId, text)
                return FeedItem("f-plain", conversation, "2026-12-10T09:00:01Z", "routed", todoId, body = JsonObject(emptyMap()))
            }
            override suspend fun routeWithDelivery(
                conversation: String,
                todoId: String,
                text: String,
                askedAt: String?,
                operationId: String?,
            ): RoutedAnswerResult {
                decisionRouted += Triple(todoId, askedAt, operationId)
                // Mirror server tasks.go:1775-1776 returning a zero-value FeedItem{} when delivered == "pending".
                return RoutedAnswerResult(
                    item = FeedItem(id = "", conversation = "", at = "", kind = "", ref = ""),
                    delivery = TaskAnswerDelivery.Pending,
                    deliveryRef = "ref-empty-item",
                )
            }
            override suspend fun startPlan(id: String, remember: Boolean): TaskPlan = error("unused")
            override suspend fun dismissPlan(id: String): TaskPlan = error("unused")
            override suspend fun retryTask(todoId: String): Todo = error("unused")
            override suspend fun removeTask(todoId: String) = Unit
            override suspend fun today(conversation: String): FeedItem = error("unused")
            override suspend fun mainConversation(): String? = null
            override suspend fun inboxReply(itemId: String, text: String, card: String?) = Unit
        }

        val store = TasksStore(api, connection, scope, clock = fixedClock)
        store.reloadTodos()
        scope.advanceUntilIdle()

        // 1. Non-decide ask (outcome = "verify") must use plain api.route without asked_at.
        store.setRoute("conv-verify", "todo-verify")
        val sentVerify = kotlinx.coroutines.runBlocking { store.sendRouted("conv-verify", "Looks good") }
        assertTrue(sentVerify)
        assertEquals(listOf(Triple("conv-verify", "todo-verify", "Looks good")), plainRouted)
        assertTrue(decisionRouted.isEmpty())
        assertEquals(listOf("f-plain"), store.feeds.value["conv-verify"]?.map { it.id })

        // 2. Decision route returning delivered:"pending" with zero-value FeedItem{} must NOT pollute feeds[""].
        store.setRoute("conv-decide", "todo-decide-empty-item")
        val sentDecide = kotlinx.coroutines.runBlocking { store.sendRouted("conv-decide", "Use staging") }
        assertTrue(sentDecide)
        assertEquals(1, decisionRouted.size)
        assertEquals("2026-12-10T09:05:00Z", decisionRouted.single().second)
        assertFalse(store.feeds.value.containsKey(""))
        assertFalse(store.feeds.value.containsKey("conv-decide"))
        assertEquals(TodoAnswerDeliveryStatus.Pending, store.answerDeliveryFor("todo-decide-empty-item", "2026-12-10T09:05:00Z")?.status)
    }

    private fun findOutcomesFixture(): File {
        var dir: File? = File(System.getProperty("user.dir") ?: ".").absoluteFile
        repeat(6) {
            val candidate = File(dir, "spec/fixtures/todo-writes/outcomes.json")
            if (candidate.isFile) return candidate
            dir = dir?.parentFile
        }
        error("Could not locate spec/fixtures/todo-writes/outcomes.json from ${System.getProperty("user.dir")}")
    }
}
