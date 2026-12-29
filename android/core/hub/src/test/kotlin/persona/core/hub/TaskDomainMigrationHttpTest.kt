package persona.core.hub

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonObject
import okhttp3.mockwebserver.Dispatcher
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import persona.core.contracts.TodoDue
import persona.core.contracts.api.AssistantManagerChoice
import persona.core.contracts.api.TodoHistoryCursor
import persona.core.domain.tasks.buildOverviewSnapshot
import okhttp3.mockwebserver.MockWebServer
import java.time.Instant
import java.time.LocalDate
import java.util.Collections

class TaskDomainMigrationHttpTest {
    private data class Seen(val method: String, val path: String, val body: JsonObject?, val manager: String?)

    @Before fun resetManagers() {
        AssistantManagerChoice.reset()
        AssistantManagerChoice.forgetItems()
    }

    @After fun clearManagers() = resetManagers()

    private fun apiFor(
        server: MockWebServer,
        features: MutableStateFlow<Set<String>> = MutableStateFlow(emptySet()),
    ): HttpTasksApi {
        val http = OkHttpClient.Builder().retryOnConnectionFailure(false).build()
        return HttpTasksApi({ path, method, body, options ->
            val requestBody = body?.toString()?.toRequestBody("application/json".toMediaType())
            val request = Request.Builder().url(server.url(path)).method(method, requestBody).apply {
                options.headers.forEach { (key, value) -> header(key, value) }
            }.build()
            http.newCall(request).execute()
        }, features)
    }

    private fun RecordingServer(respond: (RecordedRequest) -> MockResponse): Pair<MockWebServer, MutableList<Seen>> {
        val seen = Collections.synchronizedList(mutableListOf<Seen>())
        val server = MockWebServer()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val text = request.body.readUtf8()
                seen += Seen(
                    method = request.method.orEmpty(),
                    path = request.path.orEmpty(),
                    body = text.takeIf(String::isNotBlank)?.let {
                        persona.core.contracts.JsonCodec.parseToJsonElement(it).jsonObject
                    },
                    manager = request.getHeader("X-Persona-Manager"),
                )
                return respond(request)
            }
        }
        return server to seen
    }

    private fun json(body: String, status: Int = 200, ownerRows: Boolean = false, vararg headers: Pair<String, String>) =
        MockResponse().setResponseCode(status).setBody(body).apply {
            if (ownerRows) setHeader(TASKS_OWNER_ROWS_HEADER, "1")
            headers.forEach { (key, value) -> setHeader(key, value) }
        }

    private fun error(status: Int, code: String, message: String) =
        json("""{"error":${quote(message)},"code":${quote(code)}}""", status)

    private fun quote(value: String) = kotlinx.serialization.json.JsonPrimitive(value).toString()

    private fun path(request: RecordedRequest) = request.path?.substringBefore('?').orEmpty()

    @Test fun overviewReceiptsSurviveColdLoadsRefreshAndUndoWithoutAnActivityChange() = runBlocking {
        val now = Instant.parse("2026-12-03T10:00:00Z").toEpochMilli()
        val done = "2026-12-03T09:00:00Z"
        val seenAt = "2026-12-03T09:30:00Z"
        var seen = true
        var oldSummary = false
        fun row(includeMark: Boolean = true): String {
            val mark = if (includeMark && seen) ",\"seen_at\":\"$seenAt\"" else ""
            return """{"id":"t1","title":"Check the booking","phase":"done","done_at":"$done","updated_at":"$done"$mark}"""
        }
        val (server, requests) = RecordingServer { request ->
            when (path(request)) {
                "/api/v1/tasks" -> json(
                    if (request.requestUrl?.queryParameter("filter") == "closed") {
                        """{"tasks":[${row(includeMark = !oldSummary)}]}"""
                    } else """{"tasks":[]}""",
                    ownerRows = true,
                )
                "/api/v1/tasks/t1" -> json("""{"task":${row()}}""")
                "/api/v1/tasks/t1/seen" -> {
                    seen = request.method == "PUT"
                    json("""{"task":${row()}}""")
                }
                "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            suspend fun unread(): List<String> {
                val todos = api.todoList().todos
                assertEquals(if (seen) seenAt else null, todos.single().seenAt)
                return buildOverviewSnapshot(todos, emptyList(), emptyList(), nowMs = now).unread.map { row -> row.key }
            }
            assertEquals(emptyList<String>(), unread())
            assertTrue(requests.none { call -> call.path == "/api/v1/tasks/t1" })
            oldSummary = true
            assertEquals(emptyList<String>(), unread())
            oldSummary = false
            seen = false
            assertEquals(listOf("unread-todo:t1"), unread())
            seen = true
            assertEquals(emptyList<String>(), unread())
            assertEquals(null, api.setTodoSeen("t1", false).seenAt)
            assertEquals(listOf("unread-todo:t1"), unread())
            assertEquals(seenAt, api.setTodoSeen("t1", true).seenAt)
            assertEquals(emptyList<String>(), unread())
        }
    }

    @Test fun activePage304StillRefreshesSeenOnClosedRowsUntilWholeRevisionMatches() = runBlocking {
        var callsToClosed = 0
        val activeTag = "\"active\""
        val original = "\"before\""
        val updated = "\"after\""
        val (server, calls) = RecordingServer { request ->
            val validator = request.getHeader("If-None-Match")
            when (path(request)) {
                "/api/v1/tasks/revision" ->
                    json("", if (validator == updated) 304 else 200).setHeader(TASKS_REVISION_HEADER, updated)
                "/api/v1/tasks" -> when {
                    request.requestUrl?.queryParameter("filter") == "closed" -> {
                        val receipt = if (callsToClosed++ == 0) "" else ",\"seen_at\":\"2026-12-03T09:30:00Z\""
                        json("""{"tasks":[{"id":"closed","phase":"done","done_at":"2026-12-03T09:00:00Z"$receipt}]}""", ownerRows = true)
                    }
                    validator == activeTag -> json("", 304, ownerRows = true).setHeader(TASKS_REVISION_HEADER, updated)
                    else -> json("""{"tasks":[{"id":"active","phase":"working"}]}""", ownerRows = true)
                        .setHeader("ETag", activeTag).setHeader(TASKS_REVISION_HEADER, original)
                }
                "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(null, api.todoList().todos.last().seenAt)
            val refreshed = api.todoList().todos
            assertEquals(listOf("active", "closed"), refreshed.map { row -> row.id })
            assertEquals("2026-12-03T09:30:00Z", refreshed.last().seenAt)
            assertEquals(refreshed, api.todoList().todos)
            assertEquals(2, callsToClosed)
            assertEquals(2, calls.count { call -> call.path.contains("filter=active") })
            assertEquals(2, calls.count { call -> call.path == "/api/v1/tasks/revision" })
        }
    }

    @Test fun coreListFollowsEveryCursorAndRepeatsOwnerRows() = runBlocking {
        val (server, seen) = RecordingServer { request ->
            when {
                path(request) == "/api/v1/tasks" && request.path?.contains("cursor=c2") == true ->
                    json("""{"tasks":[{"id":"t2","title":"Two","phase":"done"}]}""", ownerRows = true)
                path(request) == "/api/v1/tasks" && request.path?.contains("filter=closed") == true &&
                    request.path?.contains("cursor=older") == true ->
                    json("""{"tasks":[{"id":"t4","title":"Older","phase":"done"}]}""", ownerRows = true)
                path(request) == "/api/v1/tasks" && request.path?.contains("filter=closed") == true ->
                    json(
                        """{"tasks":[{"id":"t3","title":"Three","phase":"done"}],"next_cursor":"older"}""",
                        ownerRows = true,
                    )
                path(request) == "/api/v1/tasks" ->
                    json(
                        """{"tasks":[{"id":"t1","title":"One","phase":"working"}],"next_cursor":"c2"}""",
                        ownerRows = true,
                    )
                path(request) == "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            val snapshot = api.todoList()
            assertEquals(listOf("t1", "t2", "t3"), snapshot.todos.map { row -> row.id })
            assertEquals("older", snapshot.closedCursors.single().cursor)
            val taskReads = seen.filter { it.path.startsWith("/api/v1/tasks?") && it.path.contains("filter=active") }
            assertEquals(2, taskReads.size)
            assertTrue(taskReads.all { it.path.contains("include=owner_rows") })
            assertFalse(taskReads.first().path.contains("cursor="))
            assertTrue(taskReads[1].path.contains("cursor=c2"))

            val history = api.todoHistory(
                persona.core.contracts.api.TodoHistoryCursor(null, "older"),
            )
            assertEquals(listOf("t4"), history.todos.map { row -> row.id })
            val historyRead = seen.last { it.path.contains("cursor=older") }
            assertTrue(historyRead.path.contains("filter=closed"))
            assertTrue(historyRead.path.contains("include=owner_rows"))
        }
    }

    @Test fun repeatedCursorIsRejectedInsteadOfLooping() = runBlocking {
        val (server, seen) = RecordingServer { request ->
            when (path(request)) {
                "/api/v1/tasks" -> json(
                    """{"tasks":[{"id":"t1","title":"One"}],"next_cursor":"same"}""",
                    ownerRows = true,
                )
                else -> json("""{"items":[]}""")
            }
        }
        server.use {
            val failure = runCatching { apiFor(it).todoList() }.exceptionOrNull()
            assertNotNull(failure)
            assertEquals(2, seen.count { it.path.startsWith("/api/v1/tasks?") })
        }
    }

    @Test fun missingOwnerRowMarkerDiscardsPartialPageAndUsesCompleteLegacyList() = runBlocking {
        val (server, seen) = RecordingServer { request ->
            when (path(request)) {
                "/api/v1/tasks" -> json("""{"tasks":[{"id":"partial","title":"Partial"}]}""")
                "/api/v1/todos" -> json(
                    """{"todos":[{"id":"legacy","title":"Complete"}]}""",
                )
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val snapshot = apiFor(it).todoList()
            assertEquals(listOf("legacy"), snapshot.todos.map { row -> row.id })
            assertEquals(1, seen.count { it.path.startsWith("/api/v1/tasks?") })
            assertEquals(1, seen.count { it.path.startsWith("/api/v1/todos?") })
            assertTrue(seen.none { it.path.contains("personal-todos") })
        }
    }

    @Test fun businessWriteFailuresNeverReplayLegacyTwin() = runBlocking {
        val failures = listOf(
            403 to """{"error":"forbidden","code":"forbidden"}""",
            404 to """{"error":"task is gone","code":"task_not_found"}""",
            404 to """{"error":"this to-do is not available"}""",
            405 to """{"error":"PATCH is not accepted for this item","code":"method_not_allowed"}""",
            409 to """{"error":"conflict","code":"conflict"}""",
            500 to """{"error":"internal","code":"internal"}""",
        )
        for ((index, pair) in failures.withIndex()) {
            val (status, raw) = pair
            val id = "t$index"
            val (server, seen) = RecordingServer { request ->
                when {
                    request.method == "GET" && path(request) == "/api/v1/tasks/$id" ->
                        json("""{"task":{"id":${quote(id)},"title":"Known"}}""")
                    request.method == "PATCH" && path(request) == "/api/v1/tasks/$id" -> json(raw, status)
                    else -> error(404, "unexpected_route", request.path.orEmpty())
                }
            }
            server.use {
                val failure = runCatching { apiFor(it).patchTodo(id, title = "new") }.exceptionOrNull()
                assertNotNull("status $status should fail", failure)
                assertEquals(
                    "status $status must not replay a write",
                    0,
                    seen.count { it.method == "PATCH" && it.path.startsWith("/api/v1/todos/") },
                )
            }
        }
    }

    @Test fun routerAbsenceRetriesAWriteExactlyOnceOnLegacyRoute() = runBlocking {
        val (server, seen) = RecordingServer { request ->
            when {
                request.method == "GET" && path(request) == "/api/v1/tasks/t1" ->
                    json("""{"task":{"id":"t1","title":"Known"}}""")
                request.method == "PATCH" && path(request) == "/api/v1/tasks/t1" ->
                    error(404, "not_found", "Not Found")
                request.method == "PATCH" && path(request) == "/api/v1/todos/t1" ->
                    json("""{"todo":{"id":"t1","title":"new"}}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val made = apiFor(it).patchTodo("t1", title = "new")
            assertEquals("new", made.title)
            assertEquals(1, seen.count { it.method == "PATCH" && it.path.startsWith("/api/v1/tasks/t1") })
            assertEquals(1, seen.count { it.method == "PATCH" && it.path.startsWith("/api/v1/todos/t1") })
        }
    }

    @Test fun personalIdIsResolvedAndPatchedOnlyInPersonalModule() = runBlocking {
        val (server, seen) = RecordingServer { request ->
            when {
                request.method == "GET" && path(request) == "/api/v1/tasks/p1" ->
                    error(404, "task_not_found", "not a task")
                request.method == "GET" && path(request) == "/api/v1/modules/personal-todos/items/p1" ->
                    json("""{"item":{"id":"p1","title":"Milk"}}""")
                request.method == "PATCH" && path(request) == "/api/v1/modules/personal-todos/items/p1" ->
                    json("""{"item":{"id":"p1","title":"Milk","due_date":"2026-12-24"}}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val made = apiFor(it).setTodoDue(
                "p1",
                TodoDue.Day(LocalDate.parse("2026-12-24")),
                java.time.ZoneOffset.UTC,
            )
            assertEquals("2026-12-24", made.dueDate)
            val write = seen.single { it.method == "PATCH" }
            assertEquals("/api/v1/modules/personal-todos/items/p1", write.path)
            assertEquals("2026-12-24", write.body?.get("due_date")?.toString()?.trim('"'))
            assertTrue(seen.none { it.method == "PATCH" && it.path.startsWith("/api/v1/tasks/") })
            assertTrue(seen.none { it.path.startsWith("/api/v1/todos/") })
        }
    }

    @Test fun personalFailureAndModuleAbsenceDoNotEraseCachedRows() = runBlocking {
        var personalReads = 0
        val (server, seen) = RecordingServer { request ->
            when (path(request)) {
                "/api/v1/tasks" -> if (request.path?.contains("filter=closed") == true) {
                    json("""{"tasks":[]}""", ownerRows = true)
                } else {
                    json(
                        """{"tasks":[{"id":"t1","title":"Task","phase":"working"}]}""",
                        ownerRows = true,
                    )
                }
                "/api/v1/modules/personal-todos/items" -> when (++personalReads) {
                    1 -> json("""{"items":[{"id":"p1","title":"Milk"}]}""")
                    2 -> error(500, "internal", "temporary")
                    else -> error(404, "not_found", "Not Found")
                }
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertEquals(
                listOf("t1", "p1"),
                api.todoList().todos.map { row -> row.id },
            )

            assertNotNull(runCatching { api.todoList() }.exceptionOrNull())

            val afterAbsence = api.todoList()
            assertEquals(
                listOf("t1", "p1"),
                afterAbsence.todos.map { row -> row.id },
            )
            assertEquals(3, personalReads)
        }
    }

    @Test fun legacyListCacheIsRetiredAfterContractsAreAnnounced() = runBlocking {
        val features = MutableStateFlow(setOf("todo_revision"))
        var upgraded = false
        var closedCalls = 0
        val (server, seen) = RecordingServer { request ->
            when (path(request)) {
                "/api/v1/tasks" -> when {
                    upgraded && request.requestUrl?.queryParameter("filter") == "closed" -> {
                        closedCalls++
                        when (closedCalls) {
                            1 -> json(
                                """{"tasks":[{"id":"hist1","done_at":"2026-12-01T00:00:00Z"}],"next_cursor":"new-next"}""",
                                ownerRows = true,
                            )
                            2 -> json(
                                """{"tasks":[{"id":"hist2","done_at":"2026-11-30T00:00:00Z"}]}""",
                                ownerRows = true,
                            )
                            else -> json("""{"tasks":[]}""", ownerRows = true)
                        }
                    }
                    upgraded -> json("""{"tasks":[]}""", ownerRows = true)
                    else -> json("""{"tasks":[]}""") // no owner_rows marker: older Hub
                }
                "/api/v1/todos" -> json(
                    """{"todos":[{"id":"old1","title":"Old"}],"closed_next_cursor":"old-cursor","closed_has_more":true}""",
                ).setHeader("X-Persona-Todos-Revision", "rev-old")
                "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, features)
            assertEquals(listOf("old1"), api.todoList().todos.map { row -> row.id })
            assertEquals("old-cursor", api.todoList().closedCursors.singleOrNull()?.cursor)

            // The hub upgrades and now advertises Core Task contracts on its next hello.
            upgraded = true
            features.value = setOf("todo_revision", "tasks_contracts_v1")
            val requestsBeforeUpgrade = seen.size

            // The legacy cursor must not be replayed against the task history endpoint: the first page restarts
            // from scratch and issues a new cursor.
            val firstPage = api.todoHistory(TodoHistoryCursor(null, "old-cursor"))
            assertEquals(listOf("hist1"), firstPage.todos.map { row -> row.id })
            assertEquals("new-next", firstPage.nextCursor)
            val firstHistoryRequest = seen.last { it.path.startsWith("/api/v1/tasks") }
            assertEquals("closed", firstHistoryRequest.path.substringAfter("filter=", "").substringBefore("&"))
            assertFalse(firstHistoryRequest.path.contains("cursor="))

            // The Core-issued cursor is honored on the next page even though the cached ledger is still legacy:
            // otherwise the first page would be re-read and its cursor repeated, dropping older history.
            val secondPage = api.todoHistory(TodoHistoryCursor(null, requireNotNull(firstPage.nextCursor)))
            assertEquals(listOf("hist2"), secondPage.todos.map { row -> row.id })
            assertNull(secondPage.nextCursor)
            val secondHistoryRequest = seen.last {
                it.path.startsWith("/api/v1/tasks") && it.path.contains("cursor=new-next")
            }
            assertEquals("new-next", secondHistoryRequest.path.substringAfter("cursor=", "").substringBefore("&"))
            assertEquals(
                listOf("hist1", "hist2"),
                (firstPage.todos + secondPage.todos).map { it.id },
            )
            assertTrue(
                seen.drop(requestsBeforeUpgrade).none { it.path.startsWith("/api/v1/todos") },
            )

            val refreshed = api.todoList()
            assertTrue(refreshed.todos.none { row -> row.id == "old1" })
            assertTrue(seen.drop(requestsBeforeUpgrade).none { it.path == "/api/v1/todos/revision" })
            assertTrue(seen.drop(requestsBeforeUpgrade).none { it.path.startsWith("/api/v1/todos?") })
        }
    }

    @Test fun legacyMarkedDetailIsReadFromTasksAfterContractsAnnounced() = runBlocking {
        val features = MutableStateFlow(setOf("todo_revision"))
        var upgraded = false
        val (server, seen) = RecordingServer { request ->
            when {
                path(request) == "/api/v1/tasks" -> json("""{"tasks":[]}""")
                path(request) == "/api/v1/todos" -> json(
                    """{"todos":[{"id":"old1","title":"Old","done_at":"2026-12-01T00:00:00Z"}]}""",
                ).setHeader("X-Persona-Todos-Revision", "rev-old")
                upgraded && path(request) == "/api/v1/tasks/old1" ->
                    json("""{"task":{"id":"old1","title":"New"}}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, features)
            api.todoList()
            upgraded = true
            features.value = setOf("tasks_contracts_v1")
            val row = api.todo("old1")
            assertEquals("New", row?.title)
            assertTrue(seen.any { it.method == "GET" && it.path == "/api/v1/tasks/old1" })
            assertTrue(seen.none { it.path == "/api/v1/todos/old1" })
        }
    }

    @Test fun legacyMarkedWriteIsResolvedAndSentToTasksAfterContractsAnnounced() = runBlocking {
        val features = MutableStateFlow(setOf("todo_revision"))
        var upgraded = false
        val (server, seen) = RecordingServer { request ->
            when {
                path(request) == "/api/v1/tasks" -> json("""{"tasks":[]}""")
                path(request) == "/api/v1/todos" -> json(
                    """{"todos":[{"id":"old1","title":"Old"}]}""",
                ).setHeader("X-Persona-Todos-Revision", "rev-old")
                upgraded && request.method == "GET" && path(request) == "/api/v1/tasks/old1" ->
                    json("""{"task":{"id":"old1","title":"Old"}}""")
                upgraded && request.method == "PATCH" && path(request) == "/api/v1/tasks/old1" ->
                    json("""{"task":{"id":"old1","title":"Renamed"}}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, features)
            api.todoList()
            upgraded = true
            features.value = setOf("tasks_contracts_v1")
            val updated = api.patchTodo("old1", title = "Renamed")
            assertEquals("Renamed", updated.title)
            assertTrue(seen.any { it.method == "GET" && it.path == "/api/v1/tasks/old1" })
            assertTrue(seen.any { it.method == "PATCH" && it.path == "/api/v1/tasks/old1" })
            assertTrue(seen.none { it.path.startsWith("/api/v1/todos/") })
        }
    }

    @Test fun staleLegacyCursorAfterCoreListRestartsHistory() = runBlocking {
        // The cache already holds a Core list, but the caller still passes a position issued by the legacy ledger
        // (e.g. the history screen had not reloaded). Provenance, not cache state, decides: restart from page one
        // instead of sending the old cursor to /tasks.
        val features = MutableStateFlow(setOf("todo_revision", "tasks_contracts_v1"))
        var closedCalls = 0
        val (server, seen) = RecordingServer { request ->
            when (path(request)) {
                "/api/v1/tasks" -> if (request.requestUrl?.queryParameter("filter") == "closed") {
                    closedCalls++
                    json(
                        """{"tasks":[{"id":"closed1","done_at":"2026-12-01T00:00:00Z"}]}""",
                        ownerRows = true,
                    )
                } else {
                    json("""{"tasks":[{"id":"open1"}]}""", ownerRows = true)
                }
                "/api/v1/modules/personal-todos/items" -> json("""{"items":[]}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, features)
            val snapshot = api.todoList()
            assertTrue(snapshot.todos.any { row -> row.id == "open1" })

            val page = api.todoHistory(TodoHistoryCursor(null, "legacy-cursor"))
            assertEquals(listOf("closed1"), page.todos.map { row -> row.id })
            val historyRequest = seen.last { it.path.startsWith("/api/v1/tasks") }
            assertFalse(historyRequest.path.contains("cursor="))
            assertEquals("closed", historyRequest.path.substringAfter("filter=", "").substringBefore("&"))
        }
    }

    @Test fun declaredContractsWithoutOwnerRowsKeepsLegacyRevisionValidation() = runBlocking {
        // v0.18-v0.22 advertise tasks_contracts_v1 but never honor include=owner_rows, so the list falls back to
        // the legacy ledger. That post-declaration fallback is authoritative and must keep revision/304 behavior.
        val features = MutableStateFlow(setOf("todo_revision", "tasks_contracts_v1"))
        var legacyListCalls = 0
        val (server, seen) = RecordingServer { request ->
            when (path(request)) {
                "/api/v1/tasks" -> json("""{"tasks":[]}""") // no owner_rows marker
                "/api/v1/todos" -> {
                    legacyListCalls++
                    json("""{"todos":[{"id":"old1","title":"Old"}]}""")
                        .setHeader("X-Persona-Todos-Revision", "rev-old")
                }
                "/api/v1/todos/revision" -> {
                    val response = MockResponse().setHeader("X-Persona-Todos-Revision", "rev-old")
                    if (request.getHeader("If-None-Match") == "rev-old") response.setResponseCode(304)
                    else response.setBody("""{"revision":"rev-new"}""")
                    response
                }
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, features)
            api.todoList()
            assertEquals(1, legacyListCalls)

            val beforeSecond = seen.size
            api.todoList()

            assertEquals("the legacy ledger must not be refetched wholesale", 1, legacyListCalls)
            val secondRound = seen.drop(beforeSecond)
            assertEquals(1, secondRound.size)
            assertEquals("/api/v1/todos/revision", secondRound.single().path)
            assertTrue(secondRound.none { it.path.startsWith("/api/v1/tasks") })
            assertTrue(secondRound.none { it.path.startsWith("/api/v1/todos?") })
        }
    }

    @Test fun staleLegacyMarkProbesOnceThenWritesLegacyWithoutReProbing() = runBlocking {
        // The legacy mark was read before the contracts hello. The first write reads the new detail once; a real
        // router miss confirms the legacy home, and later writes reuse that confirmation instead of probing again.
        val features = MutableStateFlow(setOf("todo_revision"))
        var upgraded = false
        val (server, seen) = RecordingServer { request ->
            when {
                path(request) == "/api/v1/tasks" -> json("""{"tasks":[]}""")
                path(request) == "/api/v1/todos" -> json(
                    """{"todos":[{"id":"old1","title":"Old"}]}""",
                ).setHeader("X-Persona-Todos-Revision", "rev-old")
                upgraded && request.method == "GET" && path(request) == "/api/v1/tasks/old1" ->
                    error(404, "not_found", "Not Found")
                path(request) == "/api/v1/todos/old1" && request.method == "PATCH" ->
                    json("""{"todo":{"id":"old1","title":"Renamed"}}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, features)
            api.todoList()
            upgraded = true
            features.value = setOf("todo_revision", "tasks_contracts_v1")

            assertEquals("Renamed", api.patchTodo("old1", title = "Renamed").title)
            assertEquals("Renamed", api.patchTodo("old1", title = "Renamed").title)

            assertEquals(1, seen.count { it.method == "GET" && it.path == "/api/v1/tasks/old1" })
            assertEquals(2, seen.count { it.method == "PATCH" && it.path == "/api/v1/todos/old1" })
            assertTrue(seen.none { it.method == "PATCH" && it.path.startsWith("/api/v1/tasks/") })
        }
    }

    @Test fun transitionedTaskScheduleFieldsStayOnLegacyRoute() = runBlocking {
        // A stale legacy mark that resolves to a Core task after the declaration: the task boundary rejects
        // due_date/remind_at with a non-replayable 400, so schedule edits keep the legacy route; priority edits
        // still use /tasks.
        val features = MutableStateFlow(setOf("todo_revision"))
        var upgraded = false
        val (server, seen) = RecordingServer { request ->
            val bodyText = request.body.readUtf8()
            when {
                path(request) == "/api/v1/tasks" -> json("""{"tasks":[]}""")
                path(request) == "/api/v1/todos" -> json(
                    """{"todos":[{"id":"old1","title":"Old"}]}""",
                ).setHeader("X-Persona-Todos-Revision", "rev-old")
                upgraded && request.method == "GET" && path(request) == "/api/v1/tasks/old1" ->
                    json("""{"task":{"id":"old1","title":"Old"}}""")
                request.method == "PATCH" && path(request) == "/api/v1/tasks/old1" ->
                    if (bodyText.contains("due_date") || bodyText.contains("remind_at")) {
                        error(400, "invalid_argument", "due_date is available only for personal to-dos")
                    } else {
                        json("""{"task":{"id":"old1","title":"Old","priority":"high"}}""")
                    }
                request.method == "PATCH" && path(request) == "/api/v1/todos/old1" ->
                    json("""{"todo":{"id":"old1","title":"Renamed"}}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, features)
            api.todoList()
            upgraded = true
            features.value = setOf("todo_revision", "tasks_contracts_v1")

            api.setTodoDue(
                "old1",
                TodoDue.Day(LocalDate.parse("2026-12-24")),
                java.time.ZoneOffset.UTC,
            )
            assertEquals(
                1,
                seen.count { it.method == "PATCH" && it.path == "/api/v1/todos/old1" },
            )
            assertTrue(seen.none { it.method == "PATCH" && it.path == "/api/v1/tasks/old1" })

            // A non-personal-field edit on the same transitioned id still goes to the task route.
            api.setTodoPriority("old1", "high")
            assertEquals(
                1,
                seen.count { it.method == "PATCH" && it.path == "/api/v1/tasks/old1" },
            )
            assertEquals(1, seen.count { it.method == "GET" && it.path == "/api/v1/tasks/old1" })
        }
    }

    @Test fun knownOlderServerKeepsLegacyRevisionHistoryDetailAndWriteRoutes() = runBlocking {
        val features = MutableStateFlow(setOf("todo_revision"))
        val (server, seen) = RecordingServer { request ->
            when (path(request)) {
                "/api/v1/tasks" -> json("""{"tasks":[]}""")
                "/api/v1/todos" -> json(
                    """{"todos":[{"id":"old1","title":"Old"}]}""",
                ).setHeader("X-Persona-Todos-Revision", "rev-old")
                "/api/v1/todos/old1" -> when (request.method) {
                    "GET" -> json("""{"todo":{"id":"old1","title":"Old"}}""")
                    "PATCH" -> json("""{"todo":{"id":"old1","title":"Renamed"}}""")
                    else -> error(404, "unexpected_route", request.path.orEmpty())
                }
                "/api/v1/todos/revision" -> json("", 200)
                    .setHeader("X-Persona-Todos-Revision", "rev-new")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it, features)
            api.todoList()
            assertEquals("Old", api.todo("old1")?.title)
            assertTrue(seen.none { it.path == "/api/v1/tasks/old1" })
            assertEquals("Renamed", api.patchTodo("old1", title = "Renamed").title)
            assertTrue(seen.any { it.method == "PATCH" && it.path == "/api/v1/todos/old1" })
            assertTrue(seen.none { it.method == "PATCH" && it.path.startsWith("/api/v1/tasks/") })
        }
    }

    @Test fun personalWriteReceiptWithoutChangedFieldsStillAppliesLocalTransform() = runBlocking {
        // The write transform must run on the personal route even when the receipt omits priority/done/view.
        val (server, _) = RecordingServer { request ->
            val body = request.body.readUtf8()
            when {
                request.method == "GET" && path(request) == "/api/v1/tasks/p1" ->
                    error(404, "task_not_found", "not a task")
                request.method == "GET" && path(request) == "/api/v1/modules/personal-todos/items/p1" ->
                    json("""{"item":{"id":"p1","title":"Milk","priority":"low","done_at":"2026-12-01T00:00:00Z"}}""")
                request.method == "PATCH" && path(request) == "/api/v1/modules/personal-todos/items/p1" &&
                    body.contains("priority") ->
                    json("""{"item":{"id":"p1","title":"Milk"}}""")
                request.method == "PATCH" && path(request) == "/api/v1/modules/personal-todos/items/p1" ->
                    json("""{"item":{"id":"p1","title":"Milk","view":{"phase":"done","section":"done"}}}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            val priority = api.setTodoPriorityChecked("p1", "high").todo
            assertEquals("high", priority.priority)
            val reopened = api.patchTodo("p1", title = null, notes = null, done = false)
            assertNull(reopened.doneAt)
            assertEquals("todo", reopened.view?.phase?.raw)
            assertEquals("todo", reopened.view?.section?.raw)
        }
    }

    @Test fun legacyWriteReceiptWithoutChangedFieldsStillAppliesLocalTransform() = runBlocking {
        // The write transform must run on the legacy /todos route even when the receipt omits priority and an
        // old-style row leaves a stale view that a reopen has to move back to the To-do section.
        val (server, _) = RecordingServer { request ->
            val body = request.body.readUtf8()
            when {
                request.method == "GET" && path(request) == "/api/v1/tasks/old1" ->
                    error(404, "not_found", "Not Found")
                request.method == "GET" && path(request) == "/api/v1/todos/old1" ->
                    json(
                        """{"todo":{"id":"old1","title":"Old","priority":"low","done_at":"2026-12-01T00:00:00Z","view":{"phase":"done","section":"done"}}}""",
                    )
                request.method == "PATCH" && path(request) == "/api/v1/todos/old1" && body.contains("priority") ->
                    json("""{"todo":{"id":"old1","title":"Old"}}""")
                request.method == "PATCH" && path(request) == "/api/v1/todos/old1" ->
                    json("""{"todo":{"id":"old1","title":"Old","view":{"phase":"done","section":"done"}}}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            assertNotNull(api.todo("old1"))
            val priority = api.setTodoPriorityChecked("old1", "high").todo
            assertEquals("high", priority.priority)
            val reopened = api.patchTodo("old1", title = null, notes = null, done = false)
            assertNull(reopened.doneAt)
            assertEquals("todo", reopened.view?.phase?.raw)
            assertEquals("todo", reopened.view?.section?.raw)
        }
    }

    @Test fun createOnOldServerRetriesLegacyOnceWithoutDuplicating() = runBlocking {
        val (server, seen) = RecordingServer { request ->
            when {
                path(request) == "/api/v1/tasks" ->
                    error(404, "not_found", "Not Found")
                path(request) == "/api/v1/todos" ->
                    json("""{"todo":{"id":"old-new","title":"Milk"}}""")
                else -> error(404, "unexpected_route", request.path.orEmpty())
            }
        }
        server.use {
            val api = apiFor(it)
            val created = api.createTodo("Milk", "", null)
            assertEquals("old-new", created.id)
            assertEquals(1, seen.count { it.method == "POST" && it.path == "/api/v1/tasks" })
            assertEquals(1, seen.count { it.method == "POST" && it.path == "/api/v1/todos" })
        }
    }
}
