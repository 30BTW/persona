package persona.feature.assistant.overview

import java.time.ZonedDateTime
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.*
import persona.core.contracts.api.KnowledgeEntry
import persona.core.contracts.api.PersonalTodoCalendar
import persona.core.contracts.api.Run
import persona.core.contracts.api.ScheduledRunPhase
import persona.core.contracts.api.ScheduledTask
import persona.core.contracts.generated.TaskManagerID
import persona.core.contracts.generated.TodoID
import persona.core.hub.HttpKnowledgeRepository

class MorningDataTest {
    private val now = ZonedDateTime.parse("2026-12-22T09:30:00+08:00")

    @Test fun offlineAndStaleMetricsAreNotCurrentAndComputersAreWeightedByCoresAndBytes() {
        val machines = listOf(Machine("a", online = true), Machine("b", online = true), Machine("c"), Machine("d", online = true))
        fun reading(id: String, cores: Int, cpu: Double, used: Long, total: Long, age: Long = 0) =
            MachineMetrics(id, online = true, system = MachineSystem(cores = cores),
                latest = MetricSample(now.toEpochSecond() - age, cpu, memUsed = used, memTotal = total))
        val dashboard = MetricsDashboard(listOf(
            reading("a", 4, 80.0, 20, 40), reading("b", 12, 40.0, 40, 160),
            reading("c", 8, 100.0, 10, 10), reading("d", 8, 100.0, 10, 10, 31),
        ))
        assertEquals(ComputerSummary(3, 4, 50.0, 30.0, machines[2]), computerSummary(machines, dashboard, now.toInstant()))
        assertNull(computerSummary(machines, null, now.toInstant()).cpu)
    }

    @Test fun agendaUsesTheDayBoundaryAndThePersonalCalendarOwnsAnOverlappingItem() {
        val meetings = dayMeetings(listOf(
            FeedItem("m", kind = "today", body = JsonCodec.parseToJsonElement("""
                {"date":"2026-12-22","meetings":[{"title":"Review","start":"2026-12-22T01:00:00Z","end":"2026-12-22T02:00:00Z"}]}
            """.trimIndent())),
        ), now, synced = null, checking = false, failed = false).items
        val entries = todayAgenda(now, meetings, listOf(
            Todo(id = "a", title = "Mirror", dueDate = "2026-12-22"),
            Todo(id = "b", title = "Tomorrow", dueAt = "2026-12-22T16:00:00Z"),
            Todo(id = "c", title = "Report", dueAt = "2026-12-22T15:59:00Z"),
            Todo(id = "d", title = "Finished", dueDate = "2026-12-22", doneAt = "2026-12-22T01:00:00Z"),
        ), PersonalTodoCalendar("UTC", listOf(
            PersonalTodoCalendar.Entry(TodoID("a"), "Call", "2026-12-22", allDay = true, done = false, reminding = false),
        )), listOf(
            ScheduledTask("one", "Weather", enabled = true, nextRuns = listOf(
                "2026-12-22T08:00:00Z", "2026-12-22T09:00:00Z", "2026-12-22T09:00:00Z",
            ), skipNextAt = "2026-12-22T08:00:00Z"),
            ScheduledTask("off", "Disabled", nextRun = "2026-12-22T14:00:00Z"),
        ), listOf(Run(refId = "one", at = "2026-12-21T23:00:00Z", phase = "failed", machineId = "desk", sessionId = "chat")))
        assertEquals(listOf("Call", "Weather", "Review", "Weather", "Report"), entries.map { it.title })
        assertEquals(AgendaKind.Personal, entries.first().kind)
        assertEquals(ScheduledRunPhase.Failed, entries[1].phase)
        assertEquals(SessionKey("desk", "chat"), entries[1].chat)
        assertTrue(entries[2].ongoing(now.toInstant()))
    }

    @Test fun coldOverviewReadsOnlySelectedAssistantsEventsAndClearsRefusedData() = runBlocking {
        MockWebServer().use { server ->
            val repository = HttpKnowledgeRepository(HubScope("demo", "generation"), server.url("/").toString(),
                "fixture-token", OkHttpClient(), { true })
            val read = MorningRead<DayMeetings>()
            suspend fun load(code: Int, body: String) {
                server.enqueue(MockResponse().setResponseCode(code).setBody(body))
                read.load { syncedMeetings(repository, TaskManagerID("second"), now) }
                val request = server.takeRequest()
                assertEquals("GET", request.method)
                assertEquals("/api/v1/kb/events?manager=second", request.path)
            }
            load(200, """{"items":[{"kind":"events","id":"one","name":"Review","start_at":"2026-12-22T02:00:00Z","end_at":"2026-12-22T02:45:00Z"}]}""")
            val day = dayMeetings(emptyList(), now, read.value, checking = false, failed = read.failed)
            assertEquals(CalendarStatus.Synced, day.status)
            assertEquals("one", nextMeeting(day.items, now.toInstant())?.eventId)
            load(503, """{"code":"offline"}""")
            assertEquals(day, read.value)
            assertEquals(CalendarStatus.Unavailable, dayMeetings(emptyList(), now, read.value, false, read.failed).status)
            load(403, """{"code":"forbidden"}""")
            assertNull(read.value)
            assertTrue(read.failed)
            assertTrue(read.denied)
            load(200, """{"items":[{"kind":"events","id":"old","name":"Undated","updated":"2026-12-22T01:00:00Z"}]}""")
            assertEquals(DayMeetings(CalendarStatus.Incomplete, emptyList()), read.value)
            assertFalse(read.failed)
            assertFalse(read.denied)
            load(200, """{"items":[]}""")
            assertEquals(DayMeetings(CalendarStatus.Synced, emptyList()), read.value)
            assertFalse(read.failed)
            assertFalse(read.denied)
            assertEquals(5, server.requestCount)
        }
    }

    @Test fun calendarDayUsesLocalOverlapAndDoesNotPromoteDeadlinesOrRoutines() {
        fun event(id: String, at: String, end: String? = null) =
            KnowledgeEntry("events", id, id, startAt = at, endAt = end)
        val data = listOf(
            event("ended", "2026-12-21T15:00:00Z", "2026-12-21T16:00:00Z"),
            event("overnight", "2026-12-21T15:00:00Z", "2026-12-22T02:00:00Z"),
            event("late", "2026-12-22T15:59:59Z"),
            event("tomorrow", "2026-12-22T16:00:00Z"),
            KnowledgeEntry("recordings", "other", "Recording", startAt = "2026-12-22T01:00:00Z"),
        )
        val events = calendarEntries(data, now).items
        assertEquals(listOf("overnight", "late"), events.map { it.eventId })
        assertEquals("tomorrow", calendarEntries(data, now.plusDays(1)).items.single().eventId)
        val tasks = listOf(AgendaItem(AgendaKind.Personal, "all-day", "Due", null),
            AgendaItem(AgendaKind.Routine, "routine", "Briefing", now.plusMinutes(1).toInstant()))
        assertNull(nextMeeting(tasks, now.toInstant()))
        assertEquals("overnight", nextMeeting(tasks + events, now.toInstant())?.eventId)
        assertEquals("late", nextMeeting(tasks + events, now.plusMinutes(30).toInstant())?.eventId)
    }

    @Test fun missingDatesAreDistinctFromAnEmptyDayAndLeaveTimedEventsIntact() {
        val undated = KnowledgeEntry("events", "old", "Date unknown", updated = "2026-12-22T01:00:00Z")
        val dated = KnowledgeEntry("events", "new", "Review", startAt = "2026-12-22T02:00:00Z")
        val unknown = DayMeetings(CalendarStatus.Incomplete, emptyList())
        assertEquals(unknown, calendarEntries(listOf(undated), now))
        val mixed = calendarEntries(listOf(undated, dated), now)
        assertEquals(CalendarStatus.Incomplete, mixed.status)
        assertEquals("new", mixed.items.single().eventId)
        assertEquals(unknown, calendarEntries(listOf(undated, dated), now.plusDays(1)))
        assertEquals(DayMeetings(CalendarStatus.Synced, emptyList()), calendarEntries(listOf(dated), now.plusDays(1)))
    }

    @Test fun todayStatusIsIndependentAndAStoredEventOwnsOverlappingRows() {
        fun card(date: String, status: String, rows: String = "[]") = FeedItem("card", kind = "today",
            body = JsonCodec.parseToJsonElement("""{"date":"$date","calendar":"$status","meetings":$rows}"""))
        fun day(status: String) = dayMeetings(listOf(card("2026-12-22", status)), now, null, false, false)
        assertEquals(CalendarStatus.Unavailable, day("unavailable").status)
        assertEquals(CalendarStatus.Unavailable, day("unknown").status)
        assertEquals(CalendarStatus.Ready, day("ready").status)
        assertEquals(CalendarStatus.Checking, day("reading").status)
        val rows = """[{"title":"Review","start":"2026-12-22T02:00:00Z","end":"2026-12-22T03:00:00Z"}]"""
        val feed = listOf(card("2026-12-22", "ready", rows), card("2026-12-21", "unavailable"))
        val saved = calendarEntries(listOf(KnowledgeEntry("events", "first", "Review",
            startAt = "2026-12-22T10:00:00+08:00", endAt = "2026-12-22T11:00:00+08:00")), now)
        assertEquals(saved, dayMeetings(feed, now, saved, false, false))
        val empty = calendarEntries(emptyList(), now)
        val undated = calendarEntries(listOf(KnowledgeEntry("events", "old", "Undated")), now)
        for (state in listOf("unavailable", "ready", "reading")) {
            val cached = listOf(card("2026-12-22", state))
            assertEquals(saved, dayMeetings(cached, now, saved, false, false))
            assertEquals(empty, dayMeetings(cached, now, empty, false, false))
            assertEquals(undated, dayMeetings(cached, now, undated, false, false))
            assertEquals(saved.copy(status = CalendarStatus.Unavailable), dayMeetings(cached, now, saved, false, true))
        }
        val fallback = dayMeetings(feed, now, undated, false, false)
        assertEquals(CalendarStatus.Incomplete, fallback.status)
        assertEquals("Review", fallback.items.single().title)
        assertNull(fallback.items.single().eventId)
        assertTrue(dayMeetings(feed, now, saved, false, true, denied = true).items.isEmpty())
        assertTrue(dayMeetings(feed, now.plusDays(1), null, false, false).items.isEmpty())
    }

    @Test fun failedRefreshKeepsGoodDataAndCancellationIsNotAFailure() = runBlocking {
        val read = MorningRead<Int>()
        read.load { 2 }
        read.load { error("offline") }
        assertTrue(read.failed)
        assertEquals(2, read.value)
        read.load { 0 }
        assertFalse(read.failed)
        try {
            read.load { throw CancellationException() }
            fail("Cancellation must propagate")
        } catch (_: CancellationException) {
            assertFalse(read.failed)
            assertEquals(0, read.value)
        }
    }
}
